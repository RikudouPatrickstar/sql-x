package sqlscan

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "去除末尾空白与分号",
			raw:  "  SELECT 1;  \n",
			want: "SELECT 1",
		},
		{
			name: "去除多个末尾分号",
			raw:  "SELECT 1;;;",
			want: "SELECT 1",
		},
		{
			name: "去除 UTF-8 BOM",
			raw:  "\uFEFFSELECT 1;",
			want: "SELECT 1",
		},
		{
			name: "去除末尾注释与分号",
			raw:  "SELECT 1 -- 行注释\n; -- 另一个\n",
			want: "SELECT 1",
		},
		{
			name: "去除嵌套块注释",
			raw:  "SELECT 1 /* 外层 /* 嵌套 ; */ 仍在注释中 */ ;",
			want: "SELECT 1",
		},
		{
			name: "去除井号注释",
			raw:  "SELECT 1 # MySQL 风格注释\n;",
			want: "SELECT 1",
		},
		{
			name: "保留字面量中的分号",
			raw:  "SELECT ';' AS value;",
			want: "SELECT ';' AS value",
		},
		{
			name: "保留转义单引号",
			raw:  "SELECT 'it''s; fine';",
			want: "SELECT 'it''s; fine'",
		},
		{
			name: "保留带引号标识符中的分号",
			raw:  "SELECT \"a;b\", `c;d`, [e;f] FROM t;",
			want: "SELECT \"a;b\", `c;d`, [e;f] FROM t",
		},
		{
			name: "处理反斜杠转义引号",
			raw:  `SELECT 'it\'s; ok';`,
			want: `SELECT 'it\'s; ok'`,
		},
		{
			name: "反斜杠位于 PostgreSQL 标准字符串末尾时不吞掉后续内容",
			raw:  `SELECT 'C:\' AS path;`,
			want: `SELECT 'C:\' AS path`,
		},
		{
			name: "带标签的 dollar quote",
			raw:  "DO $body$ BEGIN PERFORM 1; END; $body$;",
			want: "DO $body$ BEGIN PERFORM 1; END; $body$",
		},
		{
			name: "无标签 dollar quote",
			raw:  "SELECT $$a;b$$;",
			want: "SELECT $$a;b$$",
		},
		{
			name: "占位符不是 dollar quote",
			raw:  "SELECT $1;",
			want: "SELECT $1",
		},
		{
			name: "保留开头注释和优化器提示",
			raw:  "-- 报表\nSELECT /*+ SeqScan(t) */ * FROM t;",
			want: "-- 报表\nSELECT /*+ SeqScan(t) */ * FROM t",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Normalize(tt.raw)
			if err != nil {
				t.Fatalf("Normalize() 返回错误：%v", err)
			}
			if got != tt.want {
				t.Fatalf("Normalize() = %q，期望 %q", got, tt.want)
			}
		})
	}
}

func TestIsComplete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		sql  string
		want bool
	}{
		{"空输入", "", false},
		{"只有空白和注释", "  -- 注释\n/* 块注释 */\n", false},
		{"普通分号结束", "SELECT 1;", true},
		{"分号后带空白", "SELECT 1;  \n", true},
		{"分号后带行注释", "SELECT 1; -- 注释\n", true},
		{"分号后带已闭合块注释", "SELECT 1; /* 注释 */\n", true},
		{"缺少分号", "SELECT 1", false},
		{"多行未结束", "SELECT *\nFROM users\nWHERE id = 1", false},
		{"多行分号结束", "SELECT *\nFROM users\nWHERE id = 1;", true},
		{"末尾注释后的分号", "SELECT 1 -- 注释\n;", true},
		{"字符串内分号不算结束", "SELECT ';' AS value", false},
		{"字符串闭合后分号", "SELECT ';' AS value;", true},
		{"未闭合单引号", "SELECT 'abc;", false},
		{"未闭合双引号", "SELECT \"abc;", false},
		{"未闭合反引号", "SELECT `abc;", false},
		{"未闭合方括号", "SELECT [abc;", false},
		{"双写引号转义", "SELECT 'it''s; fine';", true},
		{"反斜杠转义", `SELECT 'it\'s; ok';`, true},
		{"PostgreSQL 标准字符串末尾反斜杠", `SELECT 'C:\' AS path;`, true},
		{"dollar quote 内分号", "SELECT $$a;b$$", false},
		{"dollar quote 闭合后分号", "SELECT $$a;b$$;", true},
		{"带标签 dollar quote", "DO $body$ BEGIN PERFORM 1; END; $body$;", true},
		{"未闭合 dollar quote", "DO $body$ BEGIN PERFORM 1; END;", false},
		{"占位符不是 dollar quote", "SELECT $1;", true},
		{"未闭合块注释", "SELECT 1; /* 注释", false},
		{"未闭合嵌套块注释", "SELECT 1; /* 外层 /* 内层 */ 仍打开", false},
		{"嵌套块注释闭合", "SELECT 1 /* 外层 /* 内层 */ 仍在注释中 */;", true},
		{"多条语句以分号结束", "SELECT 1; SELECT 2;", true},
		{"多条语句最后一条未结束", "SELECT 1; SELECT 2", false},
		{"开头 BOM", "\uFEFFSELECT 1;", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsComplete(tt.sql); got != tt.want {
				t.Fatalf("IsComplete(%q) = %v，期望 %v", tt.sql, got, tt.want)
			}
		})
	}
}

func TestNormalizeRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		"",
		"   \n\t",
		";;;",
		"-- 只有注释\n/* 另一个注释 */",
	} {
		if _, err := Normalize(raw); err == nil || !strings.Contains(err.Error(), "SQL 为空") {
			t.Errorf("Normalize(%q) 应提示 SQL 为空，实际错误：%v", raw, err)
		}
	}

	for _, raw := range []string{
		"SELECT 1; SELECT 2",
		"SELECT 1; -- 注释\nSELECT 2;",
		";SELECT 1",
	} {
		if _, err := Normalize(raw); err == nil || !strings.Contains(err.Error(), "一次只能执行一条") {
			t.Errorf("Normalize(%q) 应提示只能执行一条语句，实际错误：%v", raw, err)
		}
	}
}

func TestEnsureReadOnlyAcceptsQueries(t *testing.T) {
	t.Parallel()

	for _, sql := range []string{
		"SELECT * FROM users",
		"-- 注释中的 DELETE\nSELECT 'DELETE FROM users' AS text",
		"SELECT \"update\", [delete] FROM t",
		"SELECT $$DELETE FROM users$$ AS body",
		"WITH recent AS (SELECT * FROM users) SELECT * FROM recent",
		"VALUES (1), (2)",
		"TABLE users",
		"SHOW TABLES",
		"DESCRIBE users",
		"DESC users",
		"EXPLAIN ANALYZE SELECT * FROM users",
		"PRAGMA table_info(users)",
		"PRAGMA main.table_info(users)",
		"PRAGMA main.user_version",
		"PRAGMA integrity_check(10)",
	} {
		if err := EnsureReadOnly(sql); err != nil {
			t.Errorf("应允许只读语句 %q：%v", sql, err)
		}
	}
}

func TestEnsureReadOnlyRejectsWrites(t *testing.T) {
	t.Parallel()

	for _, sql := range []string{
		"INSERT INTO users VALUES (1)",
		"UPDATE users SET score = 0",
		"DELETE FROM users",
		"MERGE INTO target USING source ON (target.id = source.id) WHEN MATCHED THEN DELETE",
		"REPLACE INTO users VALUES (1)",
		"CREATE TABLE t (id INT)",
		"ALTER TABLE users DROP COLUMN score",
		"DROP TABLE users",
		"TRUNCATE TABLE users",
		"GRANT ALL ON users TO app",
		"WITH removed AS (DELETE FROM users RETURNING *) SELECT * FROM removed",
		"SELECT * INTO backup FROM users",
		"SELECT * FROM users FOR UPDATE",
		"EXPLAIN ANALYZE DELETE FROM users",
		"EXPLAIN REPLACE('abc', 'a', 'b')",
		"CALL cleanup()",
		"PRAGMA user_version = 2",
		"PRAGMA journal_mode(WAL)",
		"PRAGMA optimize",
		"PRAGMA wal_checkpoint",
		"PRAGMA main.user_version = 2",
	} {
		err := EnsureReadOnly(sql)
		if err == nil {
			t.Errorf("应拒绝写语句 %q", sql)
			continue
		}
		if !strings.Contains(err.Error(), "--allow-write") {
			t.Errorf("错误信息应提示 --allow-write，实际：%v", err)
		}
	}
}

func TestEnsureReadOnlyRejectsUnknownAndMultipleStatements(t *testing.T) {
	t.Parallel()

	err := EnsureReadOnly("SELEC 1")
	if err == nil || !strings.Contains(err.Error(), "非查询语句（SELEC）") {
		t.Fatalf("未知语句错误不符合预期：%v", err)
	}

	if err := EnsureReadOnly("SELECT 1; SELECT 2"); err == nil || !strings.Contains(err.Error(), "一次只能执行一条") {
		t.Fatalf("多条语句应被拒绝，实际：%v", err)
	}
	if err := EnsureReadOnly("SELECT 1; DELETE FROM users"); err == nil || !strings.Contains(err.Error(), "一次只能执行一条") {
		t.Fatalf("多条语句应被拒绝，实际：%v", err)
	}
	if err := EnsureReadOnly("-- 只有注释"); err == nil {
		t.Fatal("仅含注释的输入应被拒绝")
	}
}

func TestAnalyze(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		sql       string
		first     string
		main      string
		returning bool
	}{
		{"简单查询", "-- 注释\nSELECT * FROM users", "SELECT", "SELECT", false},
		{"普通写语句", "UPDATE users SET name = 'x'", "UPDATE", "UPDATE", false},
		{"带 RETURNING 的写语句", "DELETE FROM users RETURNING id", "DELETE", "DELETE", true},
		{"WITH 查询", "WITH recent AS (SELECT * FROM users) SELECT * FROM recent", "WITH", "SELECT", false},
		{"WITH 多个 CTE", "WITH a AS (SELECT 1), b (x) AS (SELECT 2) UPDATE t SET v = 1", "WITH", "UPDATE", false},
		{"WITH RECURSIVE", "WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 3) SELECT * FROM c", "WITH", "SELECT", false},
		{"WITH 写语句带 RETURNING", "WITH src AS (SELECT 1) DELETE FROM users WHERE id IN (SELECT * FROM src) RETURNING id", "WITH", "DELETE", true},
		{"嵌套 CTE 不干扰主语句识别", "WITH a AS (WITH b AS (SELECT 1) SELECT * FROM b) INSERT INTO t SELECT * FROM a", "WITH", "INSERT", false},
		{"EXPLAIN 包裹查询", "EXPLAIN ANALYZE SELECT 1", "EXPLAIN", "EXPLAIN", false},
		{"字面量中的关键字不算 RETURNING", "SELECT 'RETURNING' AS \"UPDATE\"", "SELECT", "SELECT", false},
		{"空输入", "  -- 只有注释", "", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Analyze(tt.sql)
			if got.FirstKeyword != tt.first || got.MainKeyword != tt.main || got.HasReturning != tt.returning {
				t.Fatalf("Analyze(%q) = %+v，期望 first=%q main=%q returning=%v", tt.sql, got, tt.first, tt.main, tt.returning)
			}
		})
	}
}

func TestReadSources(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	validPath := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(validPath, []byte("\uFEFFSELECT 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(validPath, nil)
	if err != nil {
		t.Fatalf("Read(文件) 返回错误：%v", err)
	}
	if got != "SELECT 1" {
		t.Fatalf("Read(文件) = %q，期望 %q", got, "SELECT 1")
	}

	got, err = Read("-", bytes.NewBufferString("SELECT 2; -- 末尾注释"))
	if err != nil {
		t.Fatalf("Read(标准输入) 返回错误：%v", err)
	}
	if got != "SELECT 2" {
		t.Fatalf("Read(标准输入) = %q，期望 %q", got, "SELECT 2")
	}

	missing := filepath.Join(dir, "missing.sql")
	if _, err := Read(missing, nil); err == nil || !strings.Contains(err.Error(), "读取 SQL 文件") {
		t.Fatalf("读取不存在的文件应报错，实际：%v", err)
	}

	invalidPath := filepath.Join(dir, "invalid.sql")
	if err := os.WriteFile(invalidPath, []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(invalidPath, nil); err == nil || !strings.Contains(err.Error(), "有效的 UTF-8") {
		t.Fatalf("非法 UTF-8 文件应报错，实际：%v", err)
	}

	// 返回的错误应该可以通过 errors.Is 识别底层原因（文件不存在）。
	_, err = Read(missing, nil)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("读取失败时未保留底层错误：%v", err)
	}
}

func TestNormalizeInline(t *testing.T) {
	t.Parallel()

	got, err := NormalizeInline("  SELECT 3; ")
	if err != nil {
		t.Fatalf("NormalizeInline() 返回错误：%v", err)
	}
	if got != "SELECT 3" {
		t.Fatalf("NormalizeInline() = %q", got)
	}

	if _, err := NormalizeInline("  ;  "); err == nil {
		t.Fatal("空 SQL 应被拒绝")
	}
	if _, err := NormalizeInline("SELECT 1; SELECT 2"); err == nil {
		t.Fatal("多条语句应被拒绝")
	}
	if _, err := NormalizeInline(string([]byte{0xff})); err == nil {
		t.Fatal("非法 UTF-8 应被拒绝")
	}
}
