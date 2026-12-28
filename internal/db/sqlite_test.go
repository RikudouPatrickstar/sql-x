package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openMemorySQLite(t *testing.T) Connection {
	t.Helper()
	ctx := context.Background()
	conn, err := Open(ctx, Config{Driver: DriverSQLite, Path: ":memory:", ConnectTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("打开内存 SQLite 失败：%v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func execSQL(t *testing.T, conn Connection, sql string) *Result {
	t.Helper()
	result, err := conn.Execute(context.Background(), sql)
	if err != nil {
		t.Fatalf("执行 SQL 失败：%v\nSQL：%s", err, sql)
	}
	return result
}

func TestSQLiteExecuteAndScan(t *testing.T) {
	conn := openMemorySQLite(t)

	create := execSQL(t, conn, `CREATE TABLE items (
		id INTEGER PRIMARY KEY,
		name TEXT,
		data BLOB,
		price REAL,
		created DATE,
		ts DATETIME,
		note TEXT
	)`)
	if create.HasRowSet() || create.HasRowsAffected {
		t.Fatalf("CREATE TABLE 不应返回行集或受影响行数：%+v", create)
	}

	insert := execSQL(t, conn, `INSERT INTO items (id, name, data, price, created, ts, note) VALUES
		(1, 'Alice', x'00ff10', 1.5, '2025-01-02', '2025-01-02 03:04:05', 'line1
line2'),
		(2, NULL, NULL, 2.25, NULL, NULL, NULL)`)
	if !insert.HasRowsAffected || insert.RowsAffected != 2 {
		t.Fatalf("INSERT 受影响行数不符合预期：%+v", insert)
	}
	if insert.Summary() != "执行成功，影响 2 行" {
		t.Fatalf("INSERT 摘要不符合预期：%q", insert.Summary())
	}

	result := execSQL(t, conn, `SELECT id, name, data, price, created, ts, note FROM items ORDER BY id`)
	if !result.HasRowSet() {
		t.Fatal("SELECT 应返回行集")
	}
	wantColumns := []string{"id", "name", "data", "price", "created", "ts", "note"}
	if len(result.Columns) != len(wantColumns) {
		t.Fatalf("列 = %v，期望 %v", result.Columns, wantColumns)
	}
	for i := range wantColumns {
		if result.Columns[i] != wantColumns[i] {
			t.Fatalf("列 = %v，期望 %v", result.Columns, wantColumns)
		}
	}
	if len(result.Rows) != 2 {
		t.Fatalf("行数 = %d，期望 2", len(result.Rows))
	}

	first := result.Rows[0]
	if first[0].Kind != KindText || first[0].Text != "1" {
		t.Errorf("id 单元格不符合预期：%+v", first[0])
	}
	if first[1].Kind != KindText || first[1].Text != "Alice" {
		t.Errorf("name 单元格不符合预期：%+v", first[1])
	}
	if first[2].Kind != KindBinary || string(first[2].Bytes) != string([]byte{0x00, 0xff, 0x10}) {
		t.Errorf("BLOB 单元格不符合预期：%+v", first[2])
	}
	if first[3].Kind != KindText || first[3].Text != "1.5" {
		t.Errorf("REAL 单元格不符合预期：%+v", first[3])
	}
	if first[4].Kind != KindText || first[4].Text != "2025-01-02" {
		t.Errorf("DATE 单元格不符合预期：%+v", first[4])
	}
	if first[5].Kind != KindText || first[5].Text != "2025-01-02 03:04:05" {
		t.Errorf("DATETIME 单元格不符合预期：%+v", first[5])
	}
	if first[6].Kind != KindText || first[6].Text != "line1\nline2" {
		t.Errorf("含换行文本单元格不符合预期：%+v", first[6])
	}

	second := result.Rows[1]
	for _, index := range []int{1, 2, 4, 5, 6} {
		if second[index].Kind != KindNull {
			t.Errorf("第 %d 列应为 NULL，实际：%+v", index, second[index])
		}
	}
	if second[3].Kind != KindText || second[3].Text != "2.25" {
		t.Errorf("REAL 单元格不符合预期：%+v", second[3])
	}

	update := execSQL(t, conn, `UPDATE items SET name = 'Bob' WHERE id = 999`)
	if !update.HasRowsAffected || update.RowsAffected != 0 {
		t.Fatalf("UPDATE 影响 0 行也应报告：%+v", update)
	}
	if update.Summary() != "执行成功，影响 0 行" {
		t.Fatalf("UPDATE 摘要不符合预期：%q", update.Summary())
	}
}

func TestSQLiteEmptyRowSetAndReturning(t *testing.T) {
	conn := openMemorySQLite(t)

	execSQL(t, conn, `CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)`)
	execSQL(t, conn, `INSERT INTO t (name) VALUES ('a'), ('b')`)

	empty := execSQL(t, conn, `SELECT id, name FROM t WHERE 0`)
	if !empty.HasRowSet() || len(empty.Rows) != 0 || len(empty.Columns) != 2 {
		t.Fatalf("空结果集应保留列结构：%+v", empty)
	}
	if empty.Summary() != "返回 0 行" {
		t.Fatalf("空结果集摘要不符合预期：%q", empty.Summary())
	}

	returning := execSQL(t, conn, `INSERT INTO t (name) VALUES ('c') RETURNING id, name`)
	if !returning.HasRowSet() || len(returning.Rows) != 1 || returning.HasRowsAffected {
		t.Fatalf("INSERT RETURNING 应返回行集：%+v", returning)
	}
	if returning.Rows[0][0].Text != "3" || returning.Rows[0][1].Text != "c" {
		t.Fatalf("RETURNING 数据不符合预期：%+v", returning.Rows[0])
	}

	deleted := execSQL(t, conn, `DELETE FROM t WHERE id = 2`)
	if !deleted.HasRowsAffected || deleted.RowsAffected != 1 || deleted.HasRowSet() {
		t.Fatalf("DELETE 应报告受影响行数：%+v", deleted)
	}

	withSelect := execSQL(t, conn, `WITH picked AS (SELECT name FROM t) SELECT name FROM picked ORDER BY name`)
	if !withSelect.HasRowSet() || len(withSelect.Rows) != 2 {
		t.Fatalf("WITH SELECT 应返回行集：%+v", withSelect)
	}

	withUpdate := execSQL(t, conn, `WITH picked AS (SELECT id FROM t) UPDATE t SET name = upper(name) WHERE id IN (SELECT id FROM picked)`)
	if !withUpdate.HasRowsAffected || withUpdate.RowsAffected != 2 {
		t.Fatalf("WITH UPDATE 应报告受影响行数：%+v", withUpdate)
	}

	pragma := execSQL(t, conn, `PRAGMA table_info(t)`)
	if !pragma.HasRowSet() || len(pragma.Columns) == 0 || len(pragma.Rows) != 2 {
		t.Fatalf("PRAGMA table_info 应返回行集：%+v", pragma)
	}

	// 查询表达式列、重复列名和零列结果。
	expr := execSQL(t, conn, `SELECT 1 + 1, 'x', NULL, 2.5`)
	if !expr.HasRowSet() || len(expr.Rows[0]) != 4 {
		t.Fatalf("表达式查询结果不符合预期：%+v", expr)
	}
	if expr.Rows[0][0].Text != "2" || expr.Rows[0][1].Text != "x" || expr.Rows[0][2].Kind != KindNull || expr.Rows[0][3].Text != "2.5" {
		t.Fatalf("表达式单元格不符合预期：%+v", expr.Rows[0])
	}
	for i := range 4 {
		if expr.ColumnTypes[i] != "" {
			t.Fatalf("表达式第 %d 列类型应为空，实际：%q", i, expr.ColumnTypes[i])
		}
	}
}

func TestSQLiteOpenValidation(t *testing.T) {
	ctx := context.Background()

	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	_, err := Open(ctx, Config{Driver: DriverSQLite, Path: missing, ConnectTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "无法访问 SQLite 数据库文件") {
		t.Fatalf("不存在的数据库文件应报错，实际：%v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("错误应保留底层 os.ErrNotExist：%v", err)
	}

	_, err = Open(ctx, Config{Driver: DriverSQLite, Path: dir, ConnectTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "是目录") {
		t.Fatalf("目录不应被当作数据库文件，实际：%v", err)
	}

	// 已存在的文件可以使用，即使文件为空。
	path := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := Open(ctx, Config{Driver: DriverSQLite, Path: path, ConnectTimeout: time.Second})
	if err != nil {
		t.Fatalf("打开已存在的空数据库失败：%v", err)
	}
	defer conn.Close()
	result := execSQL(t, conn, `SELECT 1 AS value`)
	if len(result.Rows) != 1 || result.Rows[0][0].Text != "1" {
		t.Fatalf("文件数据库查询结果不符合预期：%+v", result)
	}

	// 非 SQL 内容在真正执行时报告错误。
	bad := filepath.Join(dir, "bad.db")
	if err := os.WriteFile(bad, []byte("not a sqlite database, just some text"), 0o600); err != nil {
		t.Fatal(err)
	}
	badConn, err := Open(ctx, Config{Driver: DriverSQLite, Path: bad, ConnectTimeout: time.Second})
	if err == nil {
		defer badConn.Close()
		if _, err := badConn.Execute(ctx, `SELECT * FROM nonexistent`); err == nil {
			t.Fatal("损坏的数据库文件执行查询应报错")
		}
	}
}

func TestSQLiteExecutionError(t *testing.T) {
	conn := openMemorySQLite(t)

	_, err := conn.Execute(context.Background(), `SELECT * FROM missing_table`)
	if err == nil || !strings.Contains(err.Error(), "no such table: missing_table") {
		t.Fatalf("执行错误应保留数据库驱动原文，实际：%v", err)
	}
	if strings.Contains(err.Error(), "执行 SQL 失败") || strings.Contains(err.Error(), "sqlite::memory:") {
		t.Fatalf("执行错误不应包含额外包装前缀，实际：%v", err)
	}

	// 测试用连接由 Open 包装，Close 应可正常调用且不返回错误。
	if err := conn.Close(); err != nil {
		t.Fatalf("关闭 SQLite 连接失败：%v", err)
	}
}

func TestSQLiteReturnsRowsClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		sql  string
		want bool
	}{
		{"SELECT 1", true},
		{"VALUES (1)", true},
		{"EXPLAIN SELECT 1", true},
		{"PRAGMA table_info(t)", true},
		{"WITH c AS (SELECT 1) SELECT * FROM c", true},
		{"INSERT INTO t VALUES (1)", false},
		{"INSERT INTO t VALUES (1) RETURNING id", true},
		{"WITH c AS (SELECT 1) UPDATE t SET x = 1", false},
		{"WITH c AS (SELECT 1) DELETE FROM t WHERE id IN (SELECT * FROM c) RETURNING id", true},
		{"CREATE TABLE t (id INT)", false},
		{"DROP TABLE t", false},
	}
	for _, tt := range cases {
		info := sqliteSQLScanner.Analyze(tt.sql)
		if got := sqliteReturnsRows(info); got != tt.want {
			t.Errorf("sqliteReturnsRows(%q) = %v，期望 %v", tt.sql, got, tt.want)
		}
	}
}

func TestRedactError(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("底层错误")
	original := fmt.Errorf("postgres://user:p%%40ss@example.com/db?password=p@ss failed: %w", sentinel)
	redacted := redactError(original, "p@ss")
	if redacted == nil {
		t.Fatal("redactError 不应返回 nil")
	}
	for _, secret := range []string{"p@ss", "p%40ss"} {
		if strings.Contains(redacted.Error(), secret) {
			t.Fatalf("脱敏后的错误仍包含密码 %q：%v", secret, redacted)
		}
	}
	if !strings.Contains(redacted.Error(), "***") {
		t.Fatalf("脱敏后的错误应包含 ***：%v", redacted)
	}

	withoutSecret := fmt.Errorf("连接失败：%w", sentinel)
	same := redactError(withoutSecret, "secret")
	if !errors.Is(same, sentinel) {
		t.Fatalf("不含密码的错误应保持原样并保留错误链：%v", same)
	}
	if redactError(withoutSecret, "") != withoutSecret {
		t.Fatal("空密码不应改写错误")
	}
	if redactError(nil, "secret") != nil {
		t.Fatal("nil 错误应返回 nil")
	}

	withSpace := errors.New("password=my secret")
	noSpace := redactError(withSpace, "my secret")
	if strings.Contains(noSpace.Error(), "my secret") {
		t.Fatalf("含空格的密码也应脱敏：%v", noSpace)
	}
}

func TestDescribeConfig(t *testing.T) {
	t.Parallel()

	if got := (Config{Driver: DriverSQLite, Path: "./app.db"}).Describe(); got != "sqlite:./app.db" {
		t.Fatalf("SQLite 描述 = %q", got)
	}
	if got := (Config{Driver: DriverPostgres, Host: "::1", Port: 5432, Database: "app"}).Describe(); got != "postgres://[::1]:5432/app" {
		t.Fatalf("IPv6 描述 = %q", got)
	}
	if got := (Config{Driver: DriverMySQL, Host: "db.local", Port: 3306, Database: "app"}).Describe(); got != "mysql://db.local:3306/app" {
		t.Fatalf("MySQL 描述 = %q", got)
	}
}
