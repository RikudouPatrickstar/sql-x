package db

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 集成测试通过 SQL_X_TEST_<DRIVER>_HOST 等环境变量启用；未设置时自动跳过。
// 可直接运行 scripts/integration-test.sh 启动容器并执行全部测试。

func integrationConfig(t *testing.T, prefix, driver string, defaultPort int) Config {
	t.Helper()
	host := os.Getenv(prefix + "_HOST")
	if host == "" {
		t.Skipf("未设置 %s_HOST，跳过 %s 集成测试", prefix, driver)
	}
	port := defaultPort
	if raw := os.Getenv(prefix + "_PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("%s_PORT 不是有效端口：%v", prefix, err)
		}
		port = parsed
	}
	tlsMode := os.Getenv(prefix + "_TLS_MODE")
	if tlsMode == "" {
		tlsMode = "disable"
	}
	return Config{
		Driver:         driver,
		Host:           host,
		Port:           port,
		User:           os.Getenv(prefix + "_USER"),
		Password:       os.Getenv(prefix + "_PASSWORD"),
		Database:       os.Getenv(prefix + "_DATABASE"),
		TLSMode:        tlsMode,
		TLSCAFile:      os.Getenv(prefix + "_TLS_CA_FILE"),
		ConnectTimeout: 20 * time.Second,
	}
}

func openIntegration(t *testing.T, prefix, driver string, defaultPort int) Connection {
	t.Helper()
	cfg := integrationConfig(t, prefix, driver, defaultPort)
	conn, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("连接 %s 集成测试数据库失败：%v", driver, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func mustExecuteIntegration(t *testing.T, conn Connection, sqlText string) *Result {
	t.Helper()
	result, err := conn.Execute(context.Background(), sqlText)
	if err != nil {
		t.Fatalf("执行 SQL 失败：%v\nSQL：%s", err, sqlText)
	}
	return result
}

func requireTextCell(t *testing.T, cell Value, want, label string) {
	t.Helper()
	if cell.Kind != KindText || cell.Text != want {
		t.Errorf("%s = %+v，期望文本 %q", label, cell, want)
	}
}

func requireBinaryCell(t *testing.T, cell Value, want []byte, label string) {
	t.Helper()
	if cell.Kind != KindBinary || !bytes.Equal(cell.Bytes, want) {
		t.Errorf("%s = %+v，期望二进制 %v", label, cell, want)
	}
}

func requireNullCell(t *testing.T, cell Value, label string) {
	t.Helper()
	if cell.Kind != KindNull {
		t.Errorf("%s = %+v，期望 NULL", label, cell)
	}
}

func requireColumns(t *testing.T, result *Result, want ...string) {
	t.Helper()
	if len(result.Columns) != len(want) {
		t.Fatalf("列 = %v，期望 %v", result.Columns, want)
	}
	for i := range want {
		if result.Columns[i] != want[i] {
			t.Fatalf("列 = %v，期望 %v", result.Columns, want)
		}
	}
}

func TestIntegrationPostgres(t *testing.T) {
	conn := openIntegration(t, "SQL_X_TEST_POSTGRES", DriverPostgres, 5432)
	table := fmt.Sprintf("sqlx_it_pg_%d", time.Now().UnixNano())
	defer func() { _, _ = conn.Execute(context.Background(), "DROP TABLE IF EXISTS "+table) }()

	create := mustExecuteIntegration(t, conn, `CREATE TABLE `+table+` (
		id INTEGER PRIMARY KEY,
		name TEXT,
		amount NUMERIC(30,4),
		payload BYTEA
	)`)
	if create.HasRowSet() || create.HasRowsAffected {
		t.Fatalf("CREATE TABLE 不应返回结果或受影响行数：%+v", create)
	}

	insert := mustExecuteIntegration(t, conn, `INSERT INTO `+table+` VALUES
		(1, '张三', 12345678901234567890.1234, '\x00ff10'),
		(2, NULL, NULL, NULL)`)
	if !insert.HasRowsAffected || insert.RowsAffected != 2 {
		t.Fatalf("INSERT 受影响行数不符合预期：%+v", insert)
	}

	selected := mustExecuteIntegration(t, conn, `SELECT id, name, amount, payload FROM `+table+` ORDER BY id`)
	requireColumns(t, selected, "id", "name", "amount", "payload")
	if len(selected.Rows) != 2 {
		t.Fatalf("行数 = %d，期望 2", len(selected.Rows))
	}
	requireTextCell(t, selected.Rows[0][0], "1", "id")
	requireTextCell(t, selected.Rows[0][1], "张三", "name")
	requireTextCell(t, selected.Rows[0][2], "12345678901234567890.1234", "amount")
	requireBinaryCell(t, selected.Rows[0][3], []byte{0x00, 0xff, 0x10}, "payload")
	requireTextCell(t, selected.Rows[1][0], "2", "id")
	requireNullCell(t, selected.Rows[1][1], "name")
	requireNullCell(t, selected.Rows[1][2], "amount")
	requireNullCell(t, selected.Rows[1][3], "payload")

	empty := mustExecuteIntegration(t, conn, `SELECT id, name FROM `+table+` WHERE false`)
	if !empty.HasRowSet() || len(empty.Rows) != 0 || len(empty.Columns) != 2 {
		t.Fatalf("空结果集应保留列结构：%+v", empty)
	}

	returning := mustExecuteIntegration(t, conn, `INSERT INTO `+table+` (id, name) VALUES (3, 'c') RETURNING id`)
	if !returning.HasRowSet() || len(returning.Rows) != 1 || returning.HasRowsAffected {
		t.Fatalf("INSERT RETURNING 应返回行集：%+v", returning)
	}
	requireTextCell(t, returning.Rows[0][0], "3", "returning id")

	update := mustExecuteIntegration(t, conn, `UPDATE `+table+` SET name = 'x' WHERE id = 999`)
	if !update.HasRowsAffected || update.RowsAffected != 0 {
		t.Fatalf("UPDATE 影响 0 行也应报告：%+v", update)
	}

	if _, err := conn.Execute(context.Background(), `SELECT * FROM `+table+`_missing`); err == nil {
		t.Fatal("查询不存在的表应返回错误")
	}
}

func TestIntegrationMySQL(t *testing.T) {
	runMySQLIntegration(t, "SQL_X_TEST_MYSQL", DriverMySQL)
}

func TestIntegrationMariaDB(t *testing.T) {
	runMySQLIntegration(t, "SQL_X_TEST_MARIADB", DriverMariaDB)
}

func runMySQLIntegration(t *testing.T, prefix, driver string) {
	conn := openIntegration(t, prefix, driver, 3306)
	table := fmt.Sprintf("sqlx_it_mysql_%d", time.Now().UnixNano())
	defer func() { _, _ = conn.Execute(context.Background(), "DROP TABLE IF EXISTS "+table) }()

	create := mustExecuteIntegration(t, conn, `CREATE TABLE `+table+` (
		id INT PRIMARY KEY,
		name VARCHAR(50),
		amount DECIMAL(30,4),
		payload VARBINARY(16),
		meta JSON
	)`)
	if create.HasRowSet() || create.HasRowsAffected {
		t.Fatalf("CREATE TABLE 不应返回结果或受影响行数：%+v", create)
	}

	insert := mustExecuteIntegration(t, conn, `INSERT INTO `+table+` VALUES
		(1, '张三', 12345678901234567890.1234, x'00ff10', '{"a": 1}'),
		(2, NULL, NULL, NULL, NULL)`)
	if !insert.HasRowsAffected || insert.RowsAffected != 2 {
		t.Fatalf("INSERT 受影响行数不符合预期：%+v", insert)
	}

	selected := mustExecuteIntegration(t, conn, `SELECT id, name, amount, payload, meta FROM `+table+` ORDER BY id`)
	requireColumns(t, selected, "id", "name", "amount", "payload", "meta")
	if len(selected.Rows) != 2 {
		t.Fatalf("行数 = %d，期望 2", len(selected.Rows))
	}
	requireTextCell(t, selected.Rows[0][0], "1", "id")
	requireTextCell(t, selected.Rows[0][1], "张三", "name")
	requireTextCell(t, selected.Rows[0][2], "12345678901234567890.1234", "amount")
	requireBinaryCell(t, selected.Rows[0][3], []byte{0x00, 0xff, 0x10}, "payload")
	if selected.Rows[0][4].Kind != KindText || !strings.Contains(selected.Rows[0][4].Text, `"a"`) {
		t.Errorf("JSON 列应按文本处理：%+v", selected.Rows[0][4])
	}
	requireNullCell(t, selected.Rows[1][1], "name")
	requireNullCell(t, selected.Rows[1][2], "amount")
	requireNullCell(t, selected.Rows[1][3], "payload")
	requireNullCell(t, selected.Rows[1][4], "meta")

	empty := mustExecuteIntegration(t, conn, `SELECT id, name FROM `+table+` WHERE 1 = 0`)
	if !empty.HasRowSet() || len(empty.Rows) != 0 || len(empty.Columns) != 2 {
		t.Fatalf("空结果集应保留列结构：%+v", empty)
	}

	update := mustExecuteIntegration(t, conn, `UPDATE `+table+` SET name = 'x' WHERE id = 999`)
	if !update.HasRowsAffected || update.RowsAffected != 0 {
		t.Fatalf("UPDATE 影响 0 行也应报告：%+v", update)
	}

	show := mustExecuteIntegration(t, conn, `SHOW TABLES`)
	if !show.HasRowSet() || len(show.Columns) != 1 {
		t.Fatalf("SHOW TABLES 应返回行集：%+v", show)
	}
}

func TestIntegrationSQLServer(t *testing.T) {
	conn := openIntegration(t, "SQL_X_TEST_SQLSERVER", DriverSQLServer, 1433)
	table := fmt.Sprintf("sqlx_it_mssql_%d", time.Now().UnixNano())
	defer func() { _, _ = conn.Execute(context.Background(), "DROP TABLE IF EXISTS "+table) }()

	create := mustExecuteIntegration(t, conn, `CREATE TABLE `+table+` (
		id INT PRIMARY KEY,
		name NVARCHAR(50),
		amount DECIMAL(30,4),
		payload VARBINARY(16),
		flag BIT,
		uid UNIQUEIDENTIFIER,
		dt DATETIME2(7),
		d DATE,
		t TIME(7),
		dto DATETIMEOFFSET(7)
	)`)
	if create.HasRowSet() || create.HasRowsAffected {
		t.Fatalf("CREATE TABLE 不应返回结果或受影响行数：%+v", create)
	}

	insert := mustExecuteIntegration(t, conn, `INSERT INTO `+table+` VALUES
		(1, N'张三', 12345678901234567890.1234, 0x00ff10, 1, '123e4567-e89b-12d3-a456-426614174000',
		 '2025-01-02 03:04:05.1234567', '2025-01-02', '03:04:05.1234567', '2025-01-02 03:04:05.1234567 +08:00'),
		(2, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL)`)
	if !insert.HasRowsAffected || insert.RowsAffected != 2 {
		t.Fatalf("INSERT 受影响行数不符合预期：%+v", insert)
	}

	selected := mustExecuteIntegration(t, conn, `SELECT id, name, amount, payload, flag, uid, dt, d, t, dto FROM `+table+` ORDER BY id`)
	requireColumns(t, selected, "id", "name", "amount", "payload", "flag", "uid", "dt", "d", "t", "dto")
	if len(selected.Rows) != 2 {
		t.Fatalf("行数 = %d，期望 2", len(selected.Rows))
	}
	row := selected.Rows[0]
	requireTextCell(t, row[0], "1", "id")
	requireTextCell(t, row[1], "张三", "name")
	requireTextCell(t, row[2], "12345678901234567890.1234", "amount")
	requireBinaryCell(t, row[3], []byte{0x00, 0xff, 0x10}, "payload")
	requireTextCell(t, row[4], "true", "flag")
	requireTextCell(t, row[5], "123e4567-e89b-12d3-a456-426614174000", "uid")
	requireTextCell(t, row[6], "2025-01-02 03:04:05.1234567", "dt")
	requireTextCell(t, row[7], "2025-01-02", "d")
	requireTextCell(t, row[8], "03:04:05.1234567", "t")
	requireTextCell(t, row[9], "2025-01-02 03:04:05.1234567+08:00", "dto")
	for i := 1; i < len(row); i++ {
		requireNullCell(t, selected.Rows[1][i], fmt.Sprintf("第二行第 %d 列", i))
	}

	empty := mustExecuteIntegration(t, conn, `SELECT id, name FROM `+table+` WHERE 1 = 0`)
	if !empty.HasRowSet() || len(empty.Rows) != 0 || len(empty.Columns) != 2 {
		t.Fatalf("空结果集应保留列结构：%+v", empty)
	}

	update := mustExecuteIntegration(t, conn, `UPDATE `+table+` SET name = N'x' WHERE id = 999`)
	if !update.HasRowsAffected || update.RowsAffected != 0 {
		t.Fatalf("UPDATE 影响 0 行也应报告：%+v", update)
	}

	procedure := mustExecuteIntegration(t, conn, `EXEC sp_executesql N'SELECT 2 AS x'`)
	if !procedure.HasRowSet() || len(procedure.Rows) != 1 {
		t.Fatalf("EXEC 返回结果集不符合预期：%+v", procedure)
	}
	requireTextCell(t, procedure.Rows[0][0], "2", "x")
}

func TestIntegrationOracle(t *testing.T) {
	conn := openIntegration(t, "SQL_X_TEST_ORACLE", DriverOracle, 1521)
	table := fmt.Sprintf("SQLX_IT_ORA_%d", time.Now().UnixNano())
	defer func() { _, _ = conn.Execute(context.Background(), "DROP TABLE "+table) }()

	create := mustExecuteIntegration(t, conn, `CREATE TABLE `+table+` (
		id NUMBER PRIMARY KEY,
		name VARCHAR2(50),
		amount NUMBER(30,4),
		payload RAW(16),
		blob_col BLOB,
		clob_col CLOB,
		d DATE,
		ts TIMESTAMP(6),
		tstz TIMESTAMP(6) WITH TIME ZONE
	)`)
	if create.HasRowSet() || create.HasRowsAffected {
		t.Fatalf("CREATE TABLE 不应返回结果或受影响行数：%+v", create)
	}

	insert := mustExecuteIntegration(t, conn, `INSERT INTO `+table+` VALUES (
		1, '张三', 12345678901234567890.1234, HEXTORAW('00FF10'),
		TO_BLOB(HEXTORAW('DEADBEEF')), TO_CLOB('hello clob'),
		TO_DATE('2025-01-02 03:04:05','YYYY-MM-DD HH24:MI:SS'),
		TO_TIMESTAMP('2025-01-02 03:04:05.123456','YYYY-MM-DD HH24:MI:SS.FF'),
		TO_TIMESTAMP_TZ('2025-01-02 03:04:05.123456 +08:00','YYYY-MM-DD HH24:MI:SS.FF TZH:TZM')
	)`)
	if !insert.HasRowsAffected || insert.RowsAffected != 1 {
		t.Fatalf("INSERT 受影响行数不符合预期：%+v", insert)
	}

	second := mustExecuteIntegration(t, conn, `INSERT INTO `+table+` (id) VALUES (2)`)
	if !second.HasRowsAffected || second.RowsAffected != 1 {
		t.Fatalf("第二条 INSERT 受影响行数不符合预期：%+v", second)
	}

	selected := mustExecuteIntegration(t, conn, `SELECT id, name, amount, payload, blob_col, clob_col, d, ts, tstz FROM `+table+` ORDER BY id`)
	requireColumns(t, selected, "ID", "NAME", "AMOUNT", "PAYLOAD", "BLOB_COL", "CLOB_COL", "D", "TS", "TSTZ")
	if len(selected.Rows) != 2 {
		t.Fatalf("行数 = %d，期望 2", len(selected.Rows))
	}
	row := selected.Rows[0]
	requireTextCell(t, row[0], "1", "ID")
	requireTextCell(t, row[1], "张三", "NAME")
	requireTextCell(t, row[2], "12345678901234567890.1234", "AMOUNT")
	requireBinaryCell(t, row[3], []byte{0x00, 0xff, 0x10}, "PAYLOAD")
	requireBinaryCell(t, row[4], []byte{0xde, 0xad, 0xbe, 0xef}, "BLOB_COL")
	requireTextCell(t, row[5], "hello clob", "CLOB_COL")
	requireTextCell(t, row[6], "2025-01-02 03:04:05", "D")
	requireTextCell(t, row[7], "2025-01-02 03:04:05.123456", "TS")
	requireTextCell(t, row[8], "2025-01-02 03:04:05.123456+08:00", "TSTZ")
	for i := 1; i < len(row); i++ {
		requireNullCell(t, selected.Rows[1][i], fmt.Sprintf("第二行第 %d 列", i))
	}

	empty := mustExecuteIntegration(t, conn, `SELECT id, name FROM `+table+` WHERE 1 = 0`)
	if !empty.HasRowSet() || len(empty.Rows) != 0 || len(empty.Columns) != 2 {
		t.Fatalf("空结果集应保留列结构：%+v", empty)
	}

	update := mustExecuteIntegration(t, conn, `UPDATE `+table+` SET name = 'x' WHERE id = 999`)
	if !update.HasRowsAffected || update.RowsAffected != 0 {
		t.Fatalf("UPDATE 影响 0 行也应报告：%+v", update)
	}

	count := mustExecuteIntegration(t, conn, `SELECT COUNT(*) AS total FROM `+table)
	if len(count.Rows) != 1 {
		t.Fatalf("COUNT 查询结果不符合预期：%+v", count)
	}
	requireTextCell(t, count.Rows[0][0], "2", "COUNT")
}
