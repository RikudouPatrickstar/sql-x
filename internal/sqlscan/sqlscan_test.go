package sqlscan

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestScanner(t *testing.T, dialect Dialect) *Scanner {
	t.Helper()
	if dialect == "" {
		dialect = DialectGeneric
	}
	scanner, err := NewScanner(dialect)
	if err != nil {
		t.Fatalf("NewScanner(%q) 返回错误：%v", dialect, err)
	}
	return scanner
}

func TestNormalize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		dialect Dialect
		raw     string
		want    string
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
			name: "去除嵌套块注释", dialect: DialectPostgres,
			raw:  "SELECT 1 /* 外层 /* 嵌套 ; */ 仍在注释中 */ ;",
			want: "SELECT 1",
		},
		{
			name: "去除井号注释", dialect: DialectMySQL,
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
			name: "保留带引号标识符中的分号", dialect: DialectSQLite,
			raw:  "SELECT \"a;b\", `c;d`, [e;f] FROM t;",
			want: "SELECT \"a;b\", `c;d`, [e;f] FROM t",
		},
		{
			name: "处理反斜杠转义引号", dialect: DialectMySQL,
			raw:  `SELECT 'it\'s; ok';`,
			want: `SELECT 'it\'s; ok'`,
		},
		{
			name: "反斜杠位于 PostgreSQL 标准字符串末尾时不吞掉后续内容", dialect: DialectPostgres,
			raw:  `SELECT 'C:\' AS path;`,
			want: `SELECT 'C:\' AS path`,
		},
		{
			name: "带标签的 dollar quote", dialect: DialectPostgres,
			raw:  "DO $body$ BEGIN PERFORM 1; END; $body$;",
			want: "DO $body$ BEGIN PERFORM 1; END; $body$",
		},
		{
			name: "无标签 dollar quote", dialect: DialectPostgres,
			raw:  "SELECT $$a;b$$;",
			want: "SELECT $$a;b$$",
		},
		{
			name: "占位符不是 dollar quote", dialect: DialectPostgres,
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
			scanner := newTestScanner(t, tt.dialect)
			got, err := scanner.Normalize(tt.raw)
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
			scanner := newTestScanner(t, dialectForCompleteCase(tt.name))
			if got := scanner.IsComplete(tt.sql); got != tt.want {
				t.Fatalf("IsComplete(%q) = %v，期望 %v", tt.sql, got, tt.want)
			}
		})
	}
}

// dialectForCompleteCase 为依赖特定词法规则的完整性用例选择方言。
func dialectForCompleteCase(name string) Dialect {
	switch name {
	case "未闭合反引号", "未闭合方括号":
		return DialectSQLite
	case "反斜杠转义":
		return DialectMySQL
	case "PostgreSQL 标准字符串末尾反斜杠", "dollar quote 内分号", "dollar quote 闭合后分号",
		"带标签 dollar quote", "未闭合 dollar quote", "占位符不是 dollar quote",
		"未闭合嵌套块注释", "嵌套块注释闭合":
		return DialectPostgres
	default:
		return DialectGeneric
	}
}

func TestPostgresNonASCIIDollarQuote(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectPostgres)

	for _, sql := range []string{
		"SELECT $标签$ DELETE $标签$",
		"SELECT $标签$; DROP TABLE pwned $标签$",
		"SELECT $标签$'$标签$ FROM t",
		"SELECT $标签$ DELETE $标签$, $$ UPDATE $$",
	} {
		if err := scanner.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
			t.Errorf("应允许只读语句 %q：%v", sql, err)
		}
		if got, err := scanner.Normalize(sql); err != nil || got != sql {
			t.Errorf("Normalize(%q) = %q, %v", sql, got, err)
		}
	}

	// 非 ASCII 标签内是完整 dollar-quoted 字符串，后续单引号不能隐藏分号和写语句。
	for _, sql := range []string{
		"SELECT $标签$'$标签$; DROP TABLE pwned; --",
		"SELECT $标签$a; b$标签$; DROP TABLE pwned",
	} {
		if err := scanner.CheckReadOnly(sql, ReadOnlyOptions{}); err == nil {
			t.Errorf("应拒绝包含第二条语句的输入 %q", sql)
		}
		if _, err := scanner.Normalize(sql); err == nil {
			t.Errorf("Normalize(%q) 应拒绝多条语句", sql)
		}
	}

	if !scanner.IsComplete("SELECT $标签$a; b$标签$;") {
		t.Fatal("闭合的非 ASCII dollar quote 应判定输入完整")
	}
	if scanner.IsComplete("SELECT $标签$a; b$标签$") {
		t.Fatal("缺少分号时不应判定输入完整")
	}
	if scanner.IsComplete("SELECT $标签$a; b") {
		t.Fatal("未闭合的非 ASCII dollar quote 不应判定输入完整")
	}
}

func TestNonASCIIIdentifiersAreNotKeywords(t *testing.T) {
	t.Parallel()

	for _, dialect := range []Dialect{DialectGeneric, DialectPostgres, DialectMySQL, DialectSQLite, DialectSQLServer, DialectOracle} {
		scanner := newTestScanner(t, dialect)
		for _, sql := range []string{
			"SELECT 1 AS 更新update",
			"SELECT 表insert FROM t",
			"SELECT 更新update, 表insert FROM t",
		} {
			if err := scanner.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
				t.Errorf("%s 不应把含非 ASCII 的标识符误判为关键字 %q：%v", dialect, sql, err)
			}
			if info := scanner.Analyze(sql); info.FirstKeyword != "SELECT" || info.MainKeyword != "SELECT" {
				t.Errorf("%s Analyze(%q) = %+v", dialect, sql, info)
			}
		}
	}
}

func TestOracleMultiByteQQuote(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectOracle)

	for _, sql := range []string{
		"SELECT q'€x€' AS v FROM t",
		"SELECT q'€ DELETE; FROM t €' AS v FROM dual",
		"SELECT q'«x«' AS v FROM dual",
		"SELECT nq'€x€' AS v FROM dual",
	} {
		if err := scanner.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
			t.Errorf("应允许只读语句 %q：%v", sql, err)
		}
		if got, err := scanner.Normalize(sql); err != nil || got != sql {
			t.Errorf("Normalize(%q) = %q, %v", sql, got, err)
		}
		if !scanner.IsComplete(sql + ";") {
			t.Errorf("IsComplete(%q) 应为 true", sql+";")
		}
		if scanner.IsComplete(sql) {
			t.Errorf("缺少分号时 IsComplete(%q) 应为 false", sql)
		}
	}

	if err := scanner.CheckReadOnly("SELECT q'€x€' AS v FROM t FOR UPDATE", ReadOnlyOptions{}); err == nil || !strings.Contains(err.Error(), "--allow-write") {
		t.Fatalf("多字节 q 引用后的 FOR UPDATE 应被拒绝，实际：%v", err)
	}
	if scanner.IsComplete("SELECT q'€x;") {
		t.Fatal("未闭合的多字节 q 引用不应判定输入完整")
	}
	// Oracle 只把 [ ] { } ( ) < > 视为成对分隔符，其他字符必须用同一字符闭合。
	if scanner.IsComplete("SELECT q'«x»' FROM dual;") {
		t.Fatal("« 和 » 不是 Oracle 成对分隔符，不应判定输入完整")
	}
	if got, err := scanner.Normalize("SELECT q'€a;b€' FROM dual;"); err != nil || got != "SELECT q'€a;b€' FROM dual" {
		t.Fatalf("多字节 q 引用规范化不符合预期：got=%q err=%v", got, err)
	}
}

func TestSQLServerRejectsSemicolonlessBatchStatements(t *testing.T) {
	t.Parallel()

	sqlserver := newTestScanner(t, DialectSQLServer)

	requiredKeywords := []string{
		"EXEC", "EXECUTE", "INSERT", "UPDATE", "DELETE", "MERGE", "DECLARE", "SET",
		"USE", "CREATE", "ALTER", "DROP", "TRUNCATE", "GRANT", "REVOKE", "DENY",
		"BACKUP", "RESTORE", "DBCC", "KILL", "WAITFOR", "RAISERROR", "PRINT",
		"BEGIN", "COMMIT", "ROLLBACK", "IF", "ELSE", "WHILE", "GOTO", "RETURN",
		"BULK", "SHUTDOWN", "CHECKPOINT", "RECONFIGURE", "ENABLE", "DISABLE",
	}
	for _, keyword := range requiredKeywords {
		sql := "SELECT 1 AS a " + keyword + " rest"
		err := sqlserver.CheckReadOnly(sql, ReadOnlyOptions{})
		if err == nil {
			t.Errorf("应拒绝省略分号的多条语句 %q", sql)
			continue
		}
		if !strings.Contains(err.Error(), "--allow-write") {
			t.Errorf("拒绝 %q 时应提示 --allow-write，实际：%v", sql, err)
		}
		if !strings.Contains(err.Error(), keyword) {
			t.Errorf("拒绝 %q 时错误信息应包含关键字，实际：%v", sql, err)
		}
	}

	rejects := []string{
		"SELECT 1 AS a EXEC('CREATE TABLE dbo.sqlx_pwned (id int)')",
		"SELECT 1 EXECUTE sp_executesql N'SELECT 1'",
		"SELECT 1 DECLARE @x int",
		"SELECT 1 SET @x = 1",
		"SELECT 1 IF 1 = 1 SELECT 2",
		"SELECT 1 ELSE SELECT 2",
		"SELECT CASE WHEN 1 = 1 THEN 1 ELSE 2 END ELSE SELECT 3",
		"SELECT 1 SELECT 2",
		"WITH cte AS (SELECT 1 AS x) SELECT * FROM cte EXEC('DROP TABLE t')",
		"SELECT CASE WHEN 1 = 1 THEN 1 ELSE 2 END EXEC('DROP TABLE t')",
	}
	for _, sql := range rejects {
		err := sqlserver.CheckReadOnly(sql, ReadOnlyOptions{})
		if err == nil {
			t.Errorf("应拒绝 SQL Server 省略分号的额外语句 %q", sql)
			continue
		}
		if !strings.Contains(err.Error(), "--allow-write") {
			t.Errorf("拒绝 %q 时应提示 --allow-write，实际：%v", sql, err)
		}
	}

	allows := []string{
		"SELECT 1 AS a",
		"SELECT CASE WHEN x = 1 THEN 'a' ELSE 'b' END FROM t",
		"SELECT CASE WHEN x = 1 THEN CASE WHEN y = 2 THEN 1 ELSE 0 END ELSE 2 END FROM t",
		"SELECT CASE WHEN x = 1 THEN 1 ELSE 2 END AS v FROM t",
		"WITH cte AS (SELECT 1 AS x) SELECT * FROM cte",
		"WITH a AS (SELECT 1 AS x), b (y) AS (SELECT 2) SELECT * FROM a, b",
		"WITH cte AS (SELECT 1 AS x) SELECT * FROM cte UNION ALL SELECT 2",
		"SELECT 1 UNION SELECT 2",
		"SELECT 1 UNION ALL SELECT 2",
		"SELECT 1 EXCEPT SELECT 2",
		"SELECT 1 INTERSECT SELECT 2",
		"SELECT 1 UNION ALL SELECT 2 EXCEPT SELECT 3",
		"SELECT * FROM (SELECT 1 AS x) AS t",
		"SELECT (SELECT 1) AS x",
		"SELECT * FROM t WHERE EXISTS (SELECT 1 FROM u)",
		"SELECT * FROM t CROSS APPLY (SELECT 1 AS x) c",
		"SELECT * FROM t OUTER APPLY (SELECT 1 AS x) c",
		"SELECT * FROM t ORDER BY id OFFSET 1 ROWS FETCH NEXT 5 ROWS ONLY",
		"SELECT SUM(x) OVER (PARTITION BY y ORDER BY z) FROM t",
		"SELECT * FROM #temp",
		"SELECT 'EXEC(''DROP TABLE t'')' AS text",
		"SELECT [EXEC] FROM t",
	}
	for _, sql := range allows {
		if err := sqlserver.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
			t.Errorf("不应误报只读查询 %q：%v", sql, err)
		}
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
		if _, err := newTestScanner(t, DialectGeneric).Normalize(raw); err == nil || !strings.Contains(err.Error(), "SQL 为空") {
			t.Errorf("Normalize(%q) 应提示 SQL 为空，实际错误：%v", raw, err)
		}
	}

	for _, raw := range []string{
		"SELECT 1; SELECT 2",
		"SELECT 1; -- 注释\nSELECT 2;",
		";SELECT 1",
	} {
		if _, err := newTestScanner(t, DialectGeneric).Normalize(raw); err == nil || !strings.Contains(err.Error(), "一次只能执行一条") {
			t.Errorf("Normalize(%q) 应提示只能执行一条语句，实际错误：%v", raw, err)
		}
	}
}

func TestEnsureReadOnlyAcceptsQueries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		sql     string
		dialect Dialect
	}{
		{"SELECT * FROM users", DialectGeneric},
		{"-- 注释中的 DELETE\nSELECT 'DELETE FROM users' AS text", DialectGeneric},
		{"SELECT \"update\", [delete] FROM t", DialectSQLite},
		{"SELECT $$DELETE FROM users$$ AS body", DialectPostgres},
		{"WITH recent AS (SELECT * FROM users) SELECT * FROM recent", DialectGeneric},
		{"VALUES (1), (2)", DialectGeneric},
		{"TABLE users", DialectGeneric},
		{"SHOW TABLES", DialectMySQL},
		{"DESCRIBE users", DialectMySQL},
		{"DESC users", DialectMySQL},
		{"EXPLAIN ANALYZE SELECT * FROM users", DialectGeneric},
		{"PRAGMA table_info(users)", DialectSQLite},
		{"PRAGMA main.table_info(users)", DialectSQLite},
		{"PRAGMA main.user_version", DialectSQLite},
		{"PRAGMA integrity_check(10)", DialectSQLite},
	}
	for _, tt := range tests {
		if err := newTestScanner(t, tt.dialect).EnsureReadOnly(tt.sql); err != nil {
			t.Errorf("应允许只读语句 %q：%v", tt.sql, err)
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
		"EXPLAIN PLAN FOR SELECT 1",
		"SET GLOBAL max_connections = 10",
		"SET @@GLOBAL.max_connections = 10",
		"SET PERSIST max_connections = 10",
		"COPY users FROM STDIN",
		"COPY users TO '/tmp/users.csv'",
		"COPY users TO PROGRAM 'cat'",
		"ATTACH DATABASE 'other.db' AS other",
		"CALL cleanup()",
		"PRAGMA user_version = 2",
		"PRAGMA journal_mode(WAL)",
		"PRAGMA optimize",
		"PRAGMA wal_checkpoint",
		"PRAGMA main.user_version = 2",
	} {
		err := newTestScanner(t, DialectGeneric).EnsureReadOnly(sql)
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

	err := newTestScanner(t, DialectGeneric).EnsureReadOnly("SELEC 1")
	if err == nil || !strings.Contains(err.Error(), "无法识别的语句（SELEC），请检查拼写") {
		t.Fatalf("未知语句错误不符合预期：%v", err)
	}
	if strings.Contains(err.Error(), "--allow-write") {
		t.Fatalf("疑似拼写错误不应提示 --allow-write，实际：%v", err)
	}

	if err := newTestScanner(t, DialectGeneric).EnsureReadOnly("SELECT 1; SELECT 2"); err == nil || !strings.Contains(err.Error(), "一次只能执行一条") {
		t.Fatalf("多条语句应被拒绝，实际：%v", err)
	}
	if err := newTestScanner(t, DialectGeneric).EnsureReadOnly("SELECT 1; DELETE FROM users"); err == nil || !strings.Contains(err.Error(), "一次只能执行一条") {
		t.Fatalf("多条语句应被拒绝，实际：%v", err)
	}
	if err := newTestScanner(t, DialectGeneric).EnsureReadOnly("-- 只有注释"); err == nil {
		t.Fatal("仅含注释的输入应被拒绝")
	}
}

// TestEnsureReadOnlyDedicatedHints 校验各类拒绝提示简短且符合运行模式。
func TestEnsureReadOnlyDedicatedHints(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		sql         string
		interactive bool
		want        []string
		forbid      []string
	}{
		{
			name:   "单次执行 USE 提示连接参数",
			sql:    "USE appdb",
			want:   []string{"USE 不受支持", "--database"},
			forbid: []string{"--allow-write", "写操作", `\use`},
		},
		{
			name:        "交互模式 USE 提示元命令",
			sql:         "USE appdb",
			interactive: true,
			want:        []string{"USE 不受支持", `\use <数据库|路径>`},
			forbid:      []string{"--allow-write", "写操作", "--database"},
		},
		{
			name:   "ALTER SESSION 不提示写操作",
			sql:    "ALTER SESSION SET CURRENT_SCHEMA = app",
			want:   []string{"ALTER SESSION 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "普通 SET 简短提示",
			sql:    "SET NAMES utf8mb4",
			want:   []string{"SET 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "MySQL 用户变量名不误判为 GLOBAL",
			sql:    "SET @global = 1",
			want:   []string{"SET 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作", "GLOBAL"},
		},
		{
			name:   "SET GLOBAL 按写操作拒绝",
			sql:    "SET GLOBAL max_connections = 10",
			want:   []string{"检测到写操作（SET GLOBAL）", "--allow-write"},
			forbid: []string{},
		},
		{
			name:   "连接级 PRAGMA 赋值简短提示",
			sql:    "PRAGMA foreign_keys = ON",
			want:   []string{"PRAGMA 赋值默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "连接级 PRAGMA 括号赋值同样提示",
			sql:    "PRAGMA busy_timeout(5000)",
			want:   []string{"PRAGMA 赋值默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "未知 PRAGMA 赋值不武断认定为写",
			sql:    "PRAGMA unknown_option = 1",
			want:   []string{"无法确认 PRAGMA UNKNOWN_OPTION 是否只读", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "COPY TO STDOUT 引导 SELECT",
			sql:    "COPY (SELECT 1) TO STDOUT",
			want:   []string{"COPY 不受支持", "SELECT"},
			forbid: []string{"检测到写操作", "--allow-write"},
		},
		{
			name:   "CHECK TABLE 简短提示",
			sql:    "CHECK TABLE users",
			want:   []string{"CHECK 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "CHECKSUM TABLE 简短提示",
			sql:    "CHECKSUM TABLE users",
			want:   []string{"CHECKSUM 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "DBCC 简短提示",
			sql:    "DBCC CHECKDB",
			want:   []string{"DBCC 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "会话级锁语句简短提示",
			sql:    "LOCK TABLES users WRITE",
			want:   []string{"LOCK 默认不允许", "--allow-write"},
			forbid: []string{"检测到写操作"},
		},
		{
			name:   "BEGIN 说明不支持显式事务",
			sql:    "BEGIN",
			want:   []string{"不支持事务控制语句（BEGIN）", "每条语句自动提交"},
			forbid: []string{"--allow-write"},
		},
		{
			name:   "START TRANSACTION 不提示 allow-write",
			sql:    "START TRANSACTION",
			want:   []string{"不支持事务控制语句（START TRANSACTION）"},
			forbid: []string{"--allow-write"},
		},
		{
			name:   "COMMIT 不提示 allow-write",
			sql:    "COMMIT",
			want:   []string{"不支持事务控制语句（COMMIT）"},
			forbid: []string{"--allow-write"},
		},
		{
			name:   "PREPARE TRANSACTION 归入事务控制",
			sql:    "PREPARE TRANSACTION 'tx1'",
			want:   []string{"不支持事务控制语句（PREPARE TRANSACTION）"},
			forbid: []string{"--allow-write"},
		},
		{
			name:   "动态 SQL 提示可能写数据",
			sql:    "CALL cleanup()",
			want:   []string{"CALL 可能包含写操作", "--allow-write"},
			forbid: []string{},
		},
		{
			name:   "EXEC 提示可能写数据",
			sql:    "EXEC sp_help",
			want:   []string{"EXEC 可能包含写操作", "--allow-write"},
			forbid: []string{},
		},
		{
			name:   "未知语句不提示 allow-write",
			sql:    "SELEC 1",
			want:   []string{"无法识别的语句（SELEC）", "请检查拼写"},
			forbid: []string{"--allow-write"},
		},
		{
			name:   "括号开头的无法识别输入不提示 allow-write",
			sql:    "(SELECT 1)",
			want:   []string{"无法识别的语句", "请检查拼写"},
			forbid: []string{"--allow-write"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := newTestScanner(t, DialectGeneric).CheckReadOnly(tt.sql, ReadOnlyOptions{Interactive: tt.interactive})
			if err == nil {
				t.Fatalf("应拒绝语句 %q", tt.sql)
			}
			message := err.Error()
			for _, want := range tt.want {
				if !strings.Contains(message, want) {
					t.Errorf("错误信息缺少 %q：%v", want, message)
				}
			}
			for _, forbid := range tt.forbid {
				if strings.Contains(message, forbid) {
					t.Errorf("错误信息不应包含 %q：%v", forbid, message)
				}
			}
		})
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
			got := newTestScanner(t, DialectGeneric).Analyze(tt.sql)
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
	got, err := newTestScanner(t, DialectGeneric).Read(validPath, nil)
	if err != nil {
		t.Fatalf("Read(文件) 返回错误：%v", err)
	}
	if got != "SELECT 1" {
		t.Fatalf("Read(文件) = %q，期望 %q", got, "SELECT 1")
	}

	got, err = newTestScanner(t, DialectGeneric).Read("-", bytes.NewBufferString("SELECT 2; -- 末尾注释"))
	if err != nil {
		t.Fatalf("Read(标准输入) 返回错误：%v", err)
	}
	if got != "SELECT 2" {
		t.Fatalf("Read(标准输入) = %q，期望 %q", got, "SELECT 2")
	}

	missing := filepath.Join(dir, "missing.sql")
	if _, err := newTestScanner(t, DialectGeneric).Read(missing, nil); err == nil || !strings.Contains(err.Error(), "读取 SQL 文件") {
		t.Fatalf("读取不存在的文件应报错，实际：%v", err)
	}

	invalidPath := filepath.Join(dir, "invalid.sql")
	if err := os.WriteFile(invalidPath, []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newTestScanner(t, DialectGeneric).Read(invalidPath, nil); err == nil || !strings.Contains(err.Error(), "有效的 UTF-8") {
		t.Fatalf("非法 UTF-8 文件应报错，实际：%v", err)
	}

	// 返回的错误应该可以通过 errors.Is 识别底层原因（文件不存在）。
	_, err = newTestScanner(t, DialectGeneric).Read(missing, nil)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("读取失败时未保留底层错误：%v", err)
	}
}

func TestNormalizeInline(t *testing.T) {
	t.Parallel()

	got, err := newTestScanner(t, DialectGeneric).NormalizeInline("  SELECT 3; ")
	if err != nil {
		t.Fatalf("NormalizeInline() 返回错误：%v", err)
	}
	if got != "SELECT 3" {
		t.Fatalf("NormalizeInline() = %q", got)
	}

	if _, err := newTestScanner(t, DialectGeneric).NormalizeInline("  ;  "); err == nil {
		t.Fatal("空 SQL 应被拒绝")
	}
	if _, err := newTestScanner(t, DialectGeneric).NormalizeInline("SELECT 1; SELECT 2"); err == nil {
		t.Fatal("多条语句应被拒绝")
	}
	if _, err := newTestScanner(t, DialectGeneric).NormalizeInline(string([]byte{0xff})); err == nil {
		t.Fatal("非法 UTF-8 应被拒绝")
	}
}

func TestNewScannerRejectsUnknownDialect(t *testing.T) {
	t.Parallel()

	if _, err := NewScanner(Dialect("unknown")); err == nil || !strings.Contains(err.Error(), "不支持的 SQL 方言") {
		t.Fatalf("未知方言应报错，实际：%v", err)
	}
}

func TestDialectLexicalDifferences(t *testing.T) {
	t.Parallel()

	postgres := newTestScanner(t, DialectPostgres)
	mysql := newTestScanner(t, DialectMySQL)
	mariadb := newTestScanner(t, DialectMariaDB)
	sqlite := newTestScanner(t, DialectSQLite)
	sqlserver := newTestScanner(t, DialectSQLServer)
	oracle := newTestScanner(t, DialectOracle)
	generic := newTestScanner(t, DialectGeneric)

	t.Run("井号注释", func(t *testing.T) {
		sql := "SELECT 1 # 2; DELETE FROM users"
		if err := mysql.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
			t.Fatalf("MySQL 应将井号后内容视为注释：%v", err)
		}
		if err := postgres.CheckReadOnly(sql, ReadOnlyOptions{}); err == nil {
			t.Fatal("PostgreSQL 不应将井号视为注释")
		}
		if got, err := mysql.Normalize("SELECT 1 # 注释\n;"); err != nil || got != "SELECT 1" {
			t.Fatalf("MySQL 应去除井号末尾注释：got=%q err=%v", got, err)
		}
		if got, err := postgres.Normalize("SELECT 1 # 2;"); err != nil || got != "SELECT 1 # 2" {
			t.Fatalf("PostgreSQL 井号是运算符，不应当注释清理：got=%q err=%v", got, err)
		}
		if err := sqlserver.CheckReadOnly("SELECT 1 # ; DELETE FROM users", ReadOnlyOptions{}); err == nil {
			t.Fatal("SQL Server 不应将井号视为注释")
		}
		if err := sqlserver.CheckReadOnly("SELECT * FROM #temp", ReadOnlyOptions{}); err != nil {
			t.Fatalf("SQL Server 应支持临时表标识符：%v", err)
		}
	})

	t.Run("双横线注释", func(t *testing.T) {
		if err := mysql.CheckReadOnly("SELECT 1--2; DELETE FROM users", ReadOnlyOptions{}); err == nil {
			t.Fatal("MySQL 的 -- 后不是空白时不应视为注释")
		}
		if err := mysql.CheckReadOnly("SELECT 1 -- 注释\n; DELETE FROM users", ReadOnlyOptions{}); err == nil {
			t.Fatal("MySQL 的 -- 后是空白时应视为注释并识别后续写语句")
		}
		if err := postgres.CheckReadOnly("SELECT 1--2; DELETE FROM users", ReadOnlyOptions{}); err != nil {
			t.Fatalf("PostgreSQL 的 -- 不要求后跟空白：%v", err)
		}
	})

	t.Run("块注释嵌套", func(t *testing.T) {
		sql := "SELECT 1 /* 外层 /* 内层 */ ; DELETE FROM users */"
		if err := postgres.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
			t.Fatalf("PostgreSQL 应嵌套跳过块注释：%v", err)
		}
		if err := mysql.CheckReadOnly(sql, ReadOnlyOptions{}); err == nil {
			t.Fatal("MySQL 块注释不嵌套，应识别出注释后的写语句")
		}
	})

	t.Run("MySQL 可执行注释", func(t *testing.T) {
		for _, sql := range []string{
			"SELECT 1 /*! DELETE FROM users */",
			"SELECT 1 /*!50000 DELETE FROM users */",
			"SELECT 1 /*M!100000 DELETE FROM users */",
		} {
			if err := mysql.CheckReadOnly(sql, ReadOnlyOptions{}); err == nil {
				t.Errorf("MySQL 应识别可执行注释中的写操作：%s", sql)
			}
			if err := mariadb.CheckReadOnly(sql, ReadOnlyOptions{}); err == nil {
				t.Errorf("MariaDB 应识别可执行注释中的写操作：%s", sql)
			}
			if err := postgres.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
				t.Errorf("PostgreSQL 应把该语法当作普通注释：%s：%v", sql, err)
			}
		}
		if got, err := mysql.Normalize("SELECT 1 /*!50000 + 1 */;"); err != nil || got != "SELECT 1 /*!50000 + 1 */" {
			t.Fatalf("可执行注释应作为代码保留：got=%q err=%v", got, err)
		}
		if err := mysql.CheckReadOnly("SELECT 1 /*! ; DELETE FROM users */", ReadOnlyOptions{}); err == nil {
			t.Fatal("可执行注释中的分号应参与多语句检查")
		}
	})

	t.Run("字符串反斜杠转义", func(t *testing.T) {
		sql := `SELECT 'it\'s; DELETE FROM users'`
		if err := mysql.CheckReadOnly(sql, ReadOnlyOptions{}); err != nil {
			t.Fatalf("MySQL 应支持反斜杠转义：%v", err)
		}
		if err := postgres.CheckReadOnly("SELECT E'it\\'s; DELETE FROM users'", ReadOnlyOptions{}); err != nil {
			t.Fatalf("PostgreSQL E 字符串应支持反斜杠转义：%v", err)
		}
		if err := postgres.CheckReadOnly(sql, ReadOnlyOptions{}); err == nil {
			t.Fatal("PostgreSQL 标准字符串不应把反斜杠当转义")
		}
	})

	t.Run("反引号与方括号标识符", func(t *testing.T) {
		if got, err := sqlite.Normalize("SELECT `a;b`, [c;d] FROM t;"); err != nil || got != "SELECT `a;b`, [c;d] FROM t" {
			t.Fatalf("SQLite 应识别反引号和方括号标识符：got=%q err=%v", got, err)
		}
		if _, err := postgres.Normalize("SELECT [a;b] FROM t;"); err == nil {
			t.Fatal("PostgreSQL 不应把方括号视为标识符引用")
		}
		if _, err := postgres.Normalize("SELECT `a;b` FROM t;"); err == nil {
			t.Fatal("PostgreSQL 不应把反引号视为引用")
		}
		if _, err := generic.Normalize("SELECT `a;b` FROM t;"); err == nil {
			t.Fatal("通用方言不应识别反引号引用")
		}
	})

	t.Run("Oracle q 引用", func(t *testing.T) {
		if err := oracle.CheckReadOnly("SELECT q'[DELETE FROM users;]' FROM dual", ReadOnlyOptions{}); err != nil {
			t.Fatalf("Oracle 应识别 q 引用：%v", err)
		}
		if err := oracle.CheckReadOnly("SELECT nq'{DELETE FROM users;}' FROM dual", ReadOnlyOptions{}); err != nil {
			t.Fatalf("Oracle 应识别 nq 引用：%v", err)
		}
		if !oracle.IsComplete("SELECT q'[a;]' FROM dual;") {
			t.Fatal("闭合的 Oracle q 引用应判定输入完整")
		}
		if oracle.IsComplete("SELECT q'[a;") {
			t.Fatal("未闭合的 Oracle q 引用不应判定输入完整")
		}
		if got, err := oracle.Normalize("SELECT q'[a;b]' FROM dual;"); err != nil || got != "SELECT q'[a;b]' FROM dual" {
			t.Fatalf("Oracle q 引用规范化不符合预期：got=%q err=%v", got, err)
		}
		if err := oracle.CheckReadOnly("SELECT q'{DELETE;}' FROM dual", ReadOnlyOptions{}); err != nil {
			t.Fatalf("Oracle 应识别花括号 q 引用：%v", err)
		}
		if err := oracle.CheckReadOnly("SELECT q'(DELETE;)' FROM dual", ReadOnlyOptions{}); err != nil {
			t.Fatalf("Oracle 应识别圆括号 q 引用：%v", err)
		}
		if err := oracle.CheckReadOnly("SELECT q'<DELETE;>' FROM dual", ReadOnlyOptions{}); err != nil {
			t.Fatalf("Oracle 应识别尖括号 q 引用：%v", err)
		}
	})
}

func FuzzScannerDoesNotPanic(f *testing.F) {
	for _, seed := range []string{
		"SELECT 1;",
		"SELECT 'it\\'s; -- x",
		"/* outer /* inner */",
		"/*!50000 DELETE FROM t */",
		"SELECT $tag$a;b$tag$;",
		"SELECT q'[a;b]' FROM dual;",
		"SELECT [a;b], `c;d` FROM t;",
		"SELECT E'\\';",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		for _, dialect := range []Dialect{
			DialectGeneric, DialectPostgres, DialectMySQL, DialectMariaDB,
			DialectSQLite, DialectSQLServer, DialectOracle,
		} {
			scanner, err := NewScanner(dialect)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = scanner.Normalize(sql)
			_ = scanner.IsComplete(sql)
			_ = scanner.CheckReadOnly(sql, ReadOnlyOptions{})
			_ = scanner.Analyze(sql)
		}
	})
}
