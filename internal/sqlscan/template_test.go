package sqlscan

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubstituteRawOutsideLiterals(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectGeneric)
	got, err := scanner.Substitute(
		`SELECT * FROM users WHERE id = ${id} AND id = ${id} LIMIT ${limit}`,
		map[string]string{"id": "1", "limit": "10"},
	)
	if err != nil {
		t.Fatalf("Substitute() 返回错误：%v", err)
	}
	want := `SELECT * FROM users WHERE id = 1 AND id = 1 LIMIT 10`
	if got != want {
		t.Fatalf("Substitute() = %q，期望 %q", got, want)
	}
}

func TestSubstituteEscapesQuotedContexts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		dialect Dialect
		sql     string
		value   string
		want    string
	}{
		{
			name:    "普通单引号字符串",
			dialect: DialectGeneric,
			sql:     `SELECT '${name}'`,
			value:   `O'Brien`,
			want:    `SELECT 'O''Brien'`,
		},
		{
			name:    "字符串中已有的转义引号保留",
			dialect: DialectGeneric,
			sql:     `SELECT 'it''s ${name}'`,
			value:   `O'Brien`,
			want:    `SELECT 'it''s O''Brien'`,
		},
		{
			name:    "PostgreSQL 普通字符串不转义反斜杠",
			dialect: DialectPostgres,
			sql:     `SELECT '${name}'`,
			value:   `a\b'c`,
			want:    `SELECT 'a\b''c'`,
		},
		{
			name:    "PostgreSQL E 字符串",
			dialect: DialectPostgres,
			sql:     `SELECT E'${name}'`,
			value:   `a\b'c`,
			want:    `SELECT E'a\\b''c'`,
		},
		{
			name:    "MySQL 字符串同时转义反斜杠",
			dialect: DialectMySQL,
			sql:     `SELECT '${name}'`,
			value:   `a\b'c`,
			want:    `SELECT 'a\\b''c'`,
		},
		{
			name:    "双引号标识符",
			dialect: DialectPostgres,
			sql:     `SELECT "${col}" FROM t`,
			value:   `a"b`,
			want:    `SELECT "a""b" FROM t`,
		},
		{
			name:    "MySQL 反引号标识符",
			dialect: DialectMySQL,
			sql:     "SELECT `${col}` FROM t",
			value:   "a`b",
			want:    "SELECT `a``b` FROM t",
		},
		{
			name:    "SQL Server 方括号标识符",
			dialect: DialectSQLServer,
			sql:     `SELECT [${col}] FROM t`,
			value:   `a]b`,
			want:    `SELECT [a]]b] FROM t`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			param := "name"
			if strings.Contains(tt.sql, "${col}") {
				param = "col"
			}
			got, err := newTestScanner(t, tt.dialect).Substitute(tt.sql, map[string]string{param: tt.value})
			if err != nil {
				t.Fatalf("Substitute() 返回错误：%v", err)
			}
			if got != tt.want {
				t.Fatalf("Substitute() = %q，期望 %q", got, tt.want)
			}
		})
	}
}

func TestSubstituteSkipsCommentsAndSpecialLiterals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		dialect Dialect
		sql     string
	}{
		{"行注释", DialectGeneric, "SELECT 1 -- ${x}\n"},
		{"块注释", DialectGeneric, "SELECT /* ${x} */ 1"},
		{"MySQL 井号注释", DialectMySQL, "SELECT 1 # ${x}\n"},
		{"PostgreSQL dollar-quoted", DialectPostgres, "SELECT $$ ${x} $$"},
		{"PostgreSQL 带标签 dollar-quoted", DialectPostgres, "SELECT $tag$ ${x} $tag$"},
		{"Oracle q 引用", DialectOracle, "SELECT q'[${x}]' FROM dual"},
		{"Oracle nq 引用", DialectOracle, "SELECT nq'[${x}]' FROM dual"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := newTestScanner(t, tt.dialect).Substitute(tt.sql, nil)
			if err != nil {
				t.Fatalf("跳过区域中的占位符不应要求提供参数：%v", err)
			}
			if got != tt.sql {
				t.Fatalf("跳过区域不应被改写：got=%q want=%q", got, tt.sql)
			}
		})
	}

	// 跳过区域中的占位符不算已使用参数。
	_, err := newTestScanner(t, DialectPostgres).Substitute("SELECT $$ ${x} $$", map[string]string{"x": "1"})
	if err == nil || !strings.Contains(err.Error(), "未在 SQL 中使用") || !strings.Contains(err.Error(), "x") {
		t.Fatalf("跳过区域中的占位符不应计为已使用：%v", err)
	}
}

func TestSubstituteSkipsNonASCIIDollarAndOracleQQuote(t *testing.T) {
	t.Parallel()

	postgres := newTestScanner(t, DialectPostgres)
	got, err := postgres.Substitute("SELECT $标签$ ${inside} $标签$, ${outside}", map[string]string{"outside": "1"})
	if err != nil {
		t.Fatalf("Substitute() 返回错误：%v", err)
	}
	if got != "SELECT $标签$ ${inside} $标签$, 1" {
		t.Fatalf("Substitute() = %q", got)
	}
	if _, err = postgres.Substitute("SELECT $标签$ ${inside} $标签$", map[string]string{"inside": "1"}); err == nil || !strings.Contains(err.Error(), "未在 SQL 中使用") {
		t.Fatalf("dollar quote 内的占位符不应计为已使用：%v", err)
	}

	oracle := newTestScanner(t, DialectOracle)
	got, err = oracle.Substitute("SELECT q'€${inside}€', q'«${alsoInside}«', ${outside} FROM dual", map[string]string{"outside": "1"})
	if err != nil {
		t.Fatalf("Substitute() 返回错误：%v", err)
	}
	if got != "SELECT q'€${inside}€', q'«${alsoInside}«', 1 FROM dual" {
		t.Fatalf("Substitute() = %q", got)
	}
	if _, err = oracle.Substitute("SELECT q'€${inside}€' FROM dual", map[string]string{"inside": "1"}); err == nil || !strings.Contains(err.Error(), "未在 SQL 中使用") {
		t.Fatalf("Oracle q 引用内的占位符不应计为已使用：%v", err)
	}
}

func TestSubstituteMySQLExecutableComment(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectMySQL)
	got, err := scanner.Substitute(`/*! SELECT ${x} */`, map[string]string{"x": "1"})
	if err != nil {
		t.Fatalf("Substitute() 返回错误：%v", err)
	}
	if got != `/*! SELECT 1 */` {
		t.Fatalf("Substitute() = %q", got)
	}
}

func TestSubstituteDoesNotTouchSQLSyntax(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectPostgres)
	got, err := scanner.Substitute(`SELECT $1::int, ${x}::text`, map[string]string{"x": "1"})
	if err != nil {
		t.Fatalf("Substitute() 返回错误：%v", err)
	}
	want := `SELECT $1::int, 1::text`
	if got != want {
		t.Fatalf("Substitute() = %q，期望 %q", got, want)
	}
}

func TestSubstituteValueIsNotRescanned(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectGeneric)
	got, err := scanner.Substitute(`SELECT ${x}`, map[string]string{"x": "${y}"})
	if err != nil {
		t.Fatalf("Substitute() 返回错误：%v", err)
	}
	if got != `SELECT ${y}` {
		t.Fatalf("参数值不应递归展开：%q", got)
	}
}

func TestSubstituteErrors(t *testing.T) {
	t.Parallel()

	scanner := newTestScanner(t, DialectGeneric)
	invalidPlaceholders := []string{
		`SELECT ${}`,
		`SELECT ${1abc}`,
		`SELECT ${a-b}`,
		`SELECT ${a b}`,
		`SELECT ${name`,
		`SELECT '${名}'`,
	}
	for _, sql := range invalidPlaceholders {
		if _, err := scanner.Substitute(sql, nil); err == nil || !strings.Contains(err.Error(), "占位符格式无效") {
			t.Errorf("Substitute(%q) 应报告占位符格式无效，实际：%v", sql, err)
		}
	}

	// 缺失参数应包含名称、位置和补充参数的提示。
	_, err := scanner.Substitute("SELECT 1\nWHERE id = ${id}", nil)
	if err == nil {
		t.Fatal("缺少参数应报错")
	}
	for _, want := range []string{"第 2 行第 12 列", "${id}", "--param id=<值>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("缺少参数错误信息应包含 %q，实际：%v", want, err)
		}
	}

	// 未使用参数按名称排序输出。
	_, err = scanner.Substitute("SELECT 1", map[string]string{"b": "2", "a": "1"})
	if err == nil || !strings.Contains(err.Error(), "未在 SQL 中使用") || !strings.Contains(err.Error(), "a、b") {
		t.Fatalf("未使用参数错误信息不符合预期：%v", err)
	}
}

func TestIsValidParamName(t *testing.T) {
	t.Parallel()

	valid := []string{"id", "_id", "user_name", "A1", "参数"}
	// “参数”不是 ASCII 名称，不应被接受。
	for i, name := range valid {
		got := IsValidParamName(name)
		want := i != len(valid)-1
		if got != want {
			t.Errorf("IsValidParamName(%q) = %v，期望 %v", name, got, want)
		}
	}
	for _, name := range []string{"", "1id", "a-b", "a b", "a.b"} {
		if IsValidParamName(name) {
			t.Errorf("IsValidParamName(%q) 应为 false", name)
		}
	}
}

func TestParamsRejectInvalidUTF8(t *testing.T) {
	t.Parallel()

	invalid := string([]byte{0xff})
	scanner := newTestScanner(t, DialectGeneric)

	if _, err := scanner.NormalizeInlineWithParams("SELECT '${x}' AS v", map[string]string{"x": invalid}); err == nil ||
		!strings.Contains(err.Error(), "命令行指定的 SQL 不是有效的 UTF-8") {
		t.Fatalf("命令行参数值含非法 UTF-8 应报错，实际：%v", err)
	}

	if _, err := scanner.ReadWithParams("-", bytes.NewBufferString("SELECT '${x}' AS v"), map[string]string{"x": invalid}); err == nil ||
		!strings.Contains(err.Error(), "标准输入中的 SQL 不是有效的 UTF-8") {
		t.Fatalf("标准输入参数值含非法 UTF-8 应报错，实际：%v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(path, []byte("SELECT '${x}' AS v"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ReadWithParams(path, nil, map[string]string{"x": invalid}); err == nil ||
		!strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "不是有效的 UTF-8") {
		t.Fatalf("SQL 文件参数值含非法 UTF-8 应报错，实际：%v", err)
	}

	got, err := scanner.NormalizeInlineWithParams("SELECT '${x}' AS v", map[string]string{"x": "正常值"})
	if err != nil || got != "SELECT '正常值' AS v" {
		t.Fatalf("合法 UTF-8 参数不应回归：got=%q err=%v", got, err)
	}
}

func TestReadAndNormalizeInlineWithParams(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(path, []byte("SELECT '${name}';"), 0o600); err != nil {
		t.Fatal(err)
	}
	scanner := newTestScanner(t, DialectGeneric)

	got, err := scanner.ReadWithParams(path, nil, map[string]string{"name": "Alice"})
	if err != nil {
		t.Fatalf("ReadWithParams() 返回错误：%v", err)
	}
	if got != "SELECT 'Alice'" {
		t.Fatalf("ReadWithParams() = %q", got)
	}

	got, err = scanner.ReadWithParams("-", bytes.NewBufferString("SELECT '${name}'"), map[string]string{"name": "Alice"})
	if err != nil || got != "SELECT 'Alice'" {
		t.Fatalf("ReadWithParams(stdin) = %q, %v", got, err)
	}

	_, err = scanner.ReadWithParams(path, nil, nil)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "参数替换失败") {
		t.Fatalf("读取文件时缺少参数应指出文件路径：%v", err)
	}

	got, err = scanner.NormalizeInlineWithParams("SELECT '${name}';", map[string]string{"name": "Bob"})
	if err != nil || got != "SELECT 'Bob'" {
		t.Fatalf("NormalizeInlineWithParams() = %q, %v", got, err)
	}
	_, err = scanner.NormalizeInlineWithParams("SELECT '${name}'", nil)
	if err == nil || !strings.Contains(err.Error(), "命令行指定的 SQL 参数替换失败") {
		t.Fatalf("命令行 SQL 缺少参数应报错：%v", err)
	}
}
