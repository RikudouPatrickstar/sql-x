package output

import (
	"bytes"
	"strings"
	"testing"

	"sql-x/internal/db"
	"sql-x/internal/sqlscan"
)

func renderInsert(t *testing.T, result *db.Result, dialect sqlscan.Dialect, table string, batch int) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := WriteResult(&out, result, Plan{
		Format:      FormatInsert,
		Dialect:     dialect,
		InsertTable: table,
		InsertBatch: batch,
	})
	return out.String(), err
}

func TestInsertIdentifierQuoting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		dialect sqlscan.Dialect
		input   string
		want    string
	}{
		{sqlscan.DialectPostgres, `a"b`, `"a""b"`},
		{sqlscan.DialectSQLite, `a"b`, `"a""b"`},
		{sqlscan.DialectOracle, `a"b`, `"a""b"`},
		{sqlscan.DialectMySQL, "a`b", "`a``b`"},
		{sqlscan.DialectMariaDB, "a`b", "`a``b`"},
		{sqlscan.DialectSQLServer, "a]b", "[a]]b]"},
		{sqlscan.DialectGeneric, `a"b`, `"a""b"`},
	}
	for _, tt := range cases {
		got, err := quoteIdentifier(tt.dialect, tt.input)
		if err != nil {
			t.Errorf("quoteIdentifier(%s, %q) 返回错误：%v", tt.dialect, tt.input, err)
			continue
		}
		if got != tt.want {
			t.Errorf("quoteIdentifier(%s, %q) = %s，期望 %s", tt.dialect, tt.input, got, tt.want)
		}
	}
}

func TestInsertTableNameParsingAndRequoting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		dialect sqlscan.Dialect
		raw     string
		want    string
	}{
		{"普通表名", sqlscan.DialectPostgres, "users", `"users"`},
		{"普通 schema", sqlscan.DialectPostgres, "public.users", `"public"."users"`},
		{"双引号段", sqlscan.DialectPostgres, `public."My.Users"`, `"public"."My.Users"`},
		{"双引号内转义", sqlscan.DialectPostgres, `"a""b".users`, `"a""b"."users"`},
		{"反引号带空格", sqlscan.DialectPostgres, "`my schema`.users", `"my schema"."users"`},
		{"反引号内点", sqlscan.DialectMySQL, "`my.schema`.`my``table`", "`my.schema`.`my``table`"},
		{"方括号内点", sqlscan.DialectSQLServer, "[my.schema].[dbo].[a]]b]", `[my.schema].[dbo].[a]]b]`},
		{"MySQL 重引双引号段", sqlscan.DialectMySQL, `"weird""name".t`, "`weird\"name`.`t`"},
		{"SQL Server 重引双引号段", sqlscan.DialectSQLServer, `public."my.table"`, `[public].[my.table]`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			segments, err := parseQualifiedIdentifier(tt.raw)
			if err != nil {
				t.Fatalf("解析表名 %q 失败：%v", tt.raw, err)
			}
			got, err := quoteQualifiedIdentifier(tt.dialect, segments)
			if err != nil {
				t.Fatalf("引用表名失败：%v", err)
			}
			if got != tt.want {
				t.Fatalf("表名 %q 引用结果 = %s，期望 %s", tt.raw, got, tt.want)
			}
		})
	}

	for _, raw := range []string{"", "  ", ".users", "users.", `public."open`, "public.my table", "[open"} {
		if _, err := parseQualifiedIdentifier(raw); err == nil {
			t.Errorf("非法表名 %q 应报错", raw)
		}
	}
}

func TestInsertTextEscaping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		dialect sqlscan.Dialect
		value   string
		want    string
	}{
		{"postgres 单引号", sqlscan.DialectPostgres, "O'Brien", `'O''Brien'`},
		{"postgres 反斜杠", sqlscan.DialectPostgres, `a\b`, `E'a\\b'`},
		{"postgres 反斜杠和单引号", sqlscan.DialectPostgres, `a\'b`, `E'a\\''b'`},
		{"postgres 反斜杠和控制字符", sqlscan.DialectPostgres, "a\\b\tc\nd\r\x01", `E'a\\b\tc\nd\r\x01'`},
		{"postgres 换行保留原样", sqlscan.DialectPostgres, "line1\nline2", "'line1\nline2'"},
		{"postgres Unicode", sqlscan.DialectPostgres, "张三", `'张三'`},
		{"mysql 单引号", sqlscan.DialectMySQL, "O'Brien", `'O''Brien'`},
		{"mysql 反斜杠", sqlscan.DialectMySQL, `a\b`, `'a\\b'`},
		{"mysql 控制字符", sqlscan.DialectMySQL, "a\nb\rc\td\be\x00f\x1ag", `'a\nb\rc\td\be\0f\Zg'`},
		{"mysql Unicode", sqlscan.DialectMySQL, "张三", `'张三'`},
		{"mariadb 反斜杠", sqlscan.DialectMariaDB, `a\b`, `'a\\b'`},
		{"sqlite 只转义单引号", sqlscan.DialectSQLite, "a\\b\nc'd", "'a\\b\nc''d'"},
		{"oracle 只转义单引号", sqlscan.DialectOracle, "a\\b\nc'd", "'a\\b\nc''d'"},
		{"sqlserver ASCII", sqlscan.DialectSQLServer, "O'Brien\nline", "'O''Brien\nline'"},
		{"sqlserver 非 ASCII", sqlscan.DialectSQLServer, "张三", `N'张三'`},
		{"sqlserver Unicode 与单引号", sqlscan.DialectSQLServer, "张'三", `N'张''三'`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := insertTextLiteral(tt.dialect, tt.value, "col", 1)
			if err != nil {
				t.Fatalf("格式化文本失败：%v", err)
			}
			if got != tt.want {
				t.Fatalf(" (%s) %q = %s，期望 %s", tt.dialect, tt.value, got, tt.want)
			}
		})
	}
}

func TestInsertNullAndBinaryLiterals(t *testing.T) {
	t.Parallel()

	data := []byte{0xde, 0xad, 0xbe, 0xef}
	binaryCases := map[sqlscan.Dialect]string{
		sqlscan.DialectPostgres:  `'\xdeadbeef'::bytea`,
		sqlscan.DialectMySQL:     `X'DEADBEEF'`,
		sqlscan.DialectMariaDB:   `X'DEADBEEF'`,
		sqlscan.DialectSQLite:    `X'DEADBEEF'`,
		sqlscan.DialectSQLServer: `0xDEADBEEF`,
		sqlscan.DialectOracle:    `HEXTORAW('DEADBEEF')`,
	}
	for dialect, want := range binaryCases {
		got, err := insertLiteral(dialect, db.BinaryValue(data), "data", 1)
		if err != nil {
			t.Errorf("(%s) 二进制格式化失败：%v", dialect, err)
			continue
		}
		if got != want {
			t.Errorf("(%s) 二进制字面量 = %s，期望 %s", dialect, got, want)
		}
	}

	for _, dialect := range []sqlscan.Dialect{
		sqlscan.DialectPostgres, sqlscan.DialectMySQL, sqlscan.DialectMariaDB,
		sqlscan.DialectSQLite, sqlscan.DialectSQLServer, sqlscan.DialectOracle,
	} {
		got, err := insertLiteral(dialect, db.NullValue(), "col", 1)
		if err != nil || got != "NULL" {
			t.Errorf("(%s) NULL 字面量 = %q err=%v，期望 NULL", dialect, got, err)
		}
	}
}

func TestInsertOutputShapeAndNullAndBinary(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"id", "name", "data"},
		Rows: [][]db.Value{
			{db.TextValue("1"), db.TextValue("Alice"), db.BinaryValue([]byte{0xde, 0xad})},
			{db.TextValue("2"), db.NullValue(), db.TextValue("line1\nline2")},
		},
	}

	got, err := renderInsert(t, result, sqlscan.DialectPostgres, "public.users", 1)
	if err != nil {
		t.Fatalf("生成 INSERT 失败：%v", err)
	}
	want := "INSERT INTO \"public\".\"users\" (\"id\", \"name\", \"data\") VALUES ('1', 'Alice', '\\xdead'::bytea);\n" +
		"INSERT INTO \"public\".\"users\" (\"id\", \"name\", \"data\") VALUES ('2', NULL, 'line1\nline2');\n"
	if got != want {
		t.Fatalf("INSERT 输出不符合预期。\n实际：%q\n期望：%q", got, want)
	}
}

func TestInsertBatchMergingAndSplitting(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"id", "name"},
		Rows: [][]db.Value{
			{db.TextValue("1"), db.TextValue("a")},
			{db.TextValue("2"), db.TextValue("b")},
			{db.TextValue("3"), db.TextValue("c")},
			{db.TextValue("4"), db.TextValue("d")},
			{db.TextValue("5"), db.TextValue("e")},
		},
	}
	got, err := renderInsert(t, result, sqlscan.DialectSQLite, "items", 2)
	if err != nil {
		t.Fatalf("生成批量 INSERT 失败：%v", err)
	}
	want := "INSERT INTO \"items\" (\"id\", \"name\") VALUES ('1', 'a'), ('2', 'b');\n" +
		"INSERT INTO \"items\" (\"id\", \"name\") VALUES ('3', 'c'), ('4', 'd');\n" +
		"INSERT INTO \"items\" (\"id\", \"name\") VALUES ('5', 'e');\n"
	if got != want {
		t.Fatalf("批量 INSERT 输出不符合预期。\n实际：%q\n期望：%q", got, want)
	}

	// 默认批大小为 0 或负数时按 1 处理。
	gotDefault, err := renderInsert(t, result, sqlscan.DialectSQLite, "items", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(gotDefault, "INSERT INTO") != 5 {
		t.Fatalf("批大小缺省应每行一条语句，实际：%q", gotDefault)
	}
}

func TestInsertMissingCellsUseNull(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"id", "name", "note"},
		Rows:    [][]db.Value{{db.TextValue("1")}},
	}
	got, err := renderInsert(t, result, sqlscan.DialectSQLite, "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := "INSERT INTO \"t\" (\"id\", \"name\", \"note\") VALUES ('1', NULL, NULL);\n"
	if got != want {
		t.Fatalf("缺失单元格应按 NULL 输出：实际 %q，期望 %q", got, want)
	}
}

func TestInsertEmptyAndNoRowSet(t *testing.T) {
	t.Parallel()

	empty := &db.Result{Columns: []string{"id", "name"}}
	got, err := renderInsert(t, empty, sqlscan.DialectSQLite, "t", 2)
	if err != nil || got != "" {
		t.Fatalf("空结果集不应输出内容：got=%q err=%v", got, err)
	}

	noRowSet := &db.Result{RowsAffected: 2, HasRowsAffected: true}
	got, err = renderInsert(t, noRowSet, sqlscan.DialectSQLite, "t", 2)
	if err != nil || got != "" {
		t.Fatalf("无行集不应输出内容：got=%q err=%v", got, err)
	}
}

func TestInsertDuplicateColumnsAndPostgresNul(t *testing.T) {
	t.Parallel()

	duplicate := &db.Result{
		Columns: []string{"id", "id"},
		Rows:    [][]db.Value{{db.TextValue("1"), db.TextValue("2")}},
	}
	if _, err := renderInsert(t, duplicate, sqlscan.DialectSQLite, "t", 1); err == nil ||
		!strings.Contains(err.Error(), "重复列名") || !strings.Contains(err.Error(), "AS") {
		t.Fatalf("重复列名应提示使用 AS 起别名，实际：%v", err)
	}

	nul := &db.Result{
		Columns: []string{"id", "name"},
		Rows: [][]db.Value{
			{db.TextValue("1"), db.TextValue("ok")},
			{db.TextValue("2"), db.TextValue("bad\x00value")},
		},
	}
	out, err := renderInsert(t, nul, sqlscan.DialectPostgres, "users", 2)
	if err == nil || !strings.Contains(err.Error(), "NUL") || !strings.Contains(err.Error(), "name") || !strings.Contains(err.Error(), "2") {
		t.Fatalf("PostgreSQL NUL 应返回包含列名或行号的错误，实际：%v", err)
	}
	if strings.Contains(out, "bad") || strings.Contains(out, "\x00") {
		t.Fatalf("报错时不应输出损坏的 SQL：%q", out)
	}
}

func TestInsertStreamWriterErrors(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	writer, err := NewStreamWriter(&out, Plan{
		Format:      FormatInsert,
		Dialect:     sqlscan.DialectSQLite,
		InsertTable: "public.users",
		InsertBatch: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Begin([]string{"id", "name"}, []string{"INTEGER", "TEXT"}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteRow([]db.Value{db.TextValue("1"), db.TextValue("a")}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("未达到批大小时不应提前写出：%q", out.String())
	}
	if err := writer.WriteRow([]db.Value{db.TextValue("2"), db.NullValue()}); err != nil {
		t.Fatal(err)
	}
	if err := writer.End(); err != nil {
		t.Fatal(err)
	}
	want := "INSERT INTO \"public\".\"users\" (\"id\", \"name\") VALUES ('1', 'a'), ('2', NULL);\n"
	if out.String() != want {
		t.Fatalf("流式 INSERT 输出不符合预期：%q，期望 %q", out.String(), want)
	}
}
