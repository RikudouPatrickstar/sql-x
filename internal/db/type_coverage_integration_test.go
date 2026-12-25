package db

import (
	"context"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"
)

// 类型覆盖集成测试读取 scripts/type-fixtures/ 下由脚本加载的 sqlx_type_matrix 表。
// 测试数据包含三行：常规值、全 NULL、空值/边界值。

type typeCoverageResult struct {
	t       *testing.T
	result  *Result
	index   map[string]int
	columns []string
}

func loadTypeCoverageResult(t *testing.T, conn Connection) *typeCoverageResult {
	t.Helper()
	result := mustExecuteIntegration(t, conn, "SELECT * FROM sqlx_type_matrix ORDER BY id")
	if !result.HasRowSet() {
		t.Fatalf("类型覆盖表查询未返回行集：%+v", result)
	}
	if len(result.Rows) != 3 {
		t.Fatalf("类型覆盖表行数 = %d，期望 3", len(result.Rows))
	}
	index := make(map[string]int, len(result.Columns))
	for i, column := range result.Columns {
		index[strings.ToUpper(column)] = i
	}
	return &typeCoverageResult{t: t, result: result, index: index, columns: result.Columns}
}

func (c *typeCoverageResult) cell(row int, column string) (Value, bool) {
	idx, ok := c.index[strings.ToUpper(column)]
	if !ok {
		c.t.Errorf("结果中不存在列 %s", column)
		return Value{}, false
	}
	return c.result.Rows[row][idx], true
}

func (c *typeCoverageResult) requireText(row int, column, want string) {
	c.t.Helper()
	got, ok := c.cell(row, column)
	if !ok {
		return
	}
	if got.Kind != KindText || got.Text != want {
		c.t.Errorf("第 %d 行列 %s = %+v，期望文本 %q", row+1, column, got, want)
	}
}

func (c *typeCoverageResult) requireBinary(row int, column string, want []byte) {
	c.t.Helper()
	got, ok := c.cell(row, column)
	if !ok {
		return
	}
	if got.Kind != KindBinary || string(got.Bytes) != string(want) {
		c.t.Errorf("第 %d 行列 %s = %+v，期望二进制 %x", row+1, column, got, want)
	}
}

func (c *typeCoverageResult) requireNull(row int, column string) {
	c.t.Helper()
	got, ok := c.cell(row, column)
	if !ok {
		return
	}
	if got.Kind != KindNull {
		c.t.Errorf("第 %d 行列 %s = %+v，期望 NULL", row+1, column, got)
	}
}

// checkFullRow 要求 texts 与 binaries 覆盖结果的所有列，避免新增列后遗漏断言。
func (c *typeCoverageResult) checkFullRow(row int, texts map[string]string, binaries map[string][]byte) {
	c.t.Helper()
	covered := make(map[string]bool, len(c.columns))
	for column, want := range texts {
		key := strings.ToUpper(column)
		if covered[key] {
			c.t.Errorf("列 %s 被重复断言", column)
		}
		covered[key] = true
		c.requireText(row, column, want)
	}
	for column, want := range binaries {
		key := strings.ToUpper(column)
		if covered[key] {
			c.t.Errorf("列 %s 被重复断言", column)
		}
		covered[key] = true
		c.requireBinary(row, column, want)
	}
	for _, column := range c.columns {
		if !covered[strings.ToUpper(column)] {
			c.t.Errorf("第 %d 行列 %s 缺少断言", row+1, column)
		}
	}
}

func (c *typeCoverageResult) checkNullRow(row int) {
	c.t.Helper()
	for i, column := range c.columns {
		if strings.EqualFold(column, "id") {
			c.requireText(row, column, "2")
			continue
		}
		if c.result.Rows[row][i].Kind != KindNull {
			c.t.Errorf("第 %d 行列 %s = %+v，期望 NULL", row+1, column, c.result.Rows[row][i])
		}
	}
}

func (c *typeCoverageResult) requireTexts(row int, texts map[string]string) {
	c.t.Helper()
	for column, want := range texts {
		c.requireText(row, column, want)
	}
}

func mustDecodeHex(t *testing.T, value string) []byte {
	t.Helper()
	decoded, err := hex.DecodeString(value)
	if err != nil {
		t.Fatalf("无效十六进制常量 %q：%v", value, err)
	}
	return decoded
}

// TestIntegrationTypeCoverage 验证各驱动把常见字段类型解码为统一的文本或二进制单元格。
func TestIntegrationTypeCoverage(t *testing.T) {
	if path := os.Getenv("SQL_X_TEST_SQLITE_PATH"); path != "" {
		t.Run("sqlite", func(t *testing.T) {
			conn, err := Open(context.Background(), Config{
				Driver:         DriverSQLite,
				Path:           path,
				ConnectTimeout: 20 * time.Second,
			})
			if err != nil {
				t.Fatalf("打开 SQLite 类型覆盖数据库失败：%v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			checkSQLiteTypeCoverage(t, loadTypeCoverageResult(t, conn))
		})
	}

	network := []struct {
		name   string
		prefix string
		driver string
		port   int
		check  func(*testing.T, *typeCoverageResult)
	}{
		{"postgres", "SQL_X_TEST_POSTGRES", DriverPostgres, 5432, checkPostgresTypeCoverage},
		{"mysql", "SQL_X_TEST_MYSQL", DriverMySQL, 3306, func(t *testing.T, c *typeCoverageResult) {
			checkMySQLTypeCoverage(t, c, false)
		}},
		{"mariadb", "SQL_X_TEST_MARIADB", DriverMariaDB, 3306, func(t *testing.T, c *typeCoverageResult) {
			checkMySQLTypeCoverage(t, c, true)
		}},
		{"sqlserver", "SQL_X_TEST_SQLSERVER", DriverSQLServer, 1433, checkSQLServerTypeCoverage},
		{"oracle", "SQL_X_TEST_ORACLE", DriverOracle, 1521, checkOracleTypeCoverage},
	}
	for _, target := range network {
		if os.Getenv(target.prefix+"_HOST") == "" {
			continue
		}
		t.Run(target.name, func(t *testing.T) {
			conn := openIntegration(t, target.prefix, target.driver, target.port)
			target.check(t, loadTypeCoverageResult(t, conn))
		})
	}
}

func checkSQLiteTypeCoverage(t *testing.T, c *typeCoverageResult) {
	c.t.Helper()
	c.checkFullRow(0, map[string]string{
		"id":             "1",
		"c_integer":      "2147483647",
		"c_bigint":       "9223372036854775807",
		"c_real":         "3.141592653589793",
		"c_numeric":      "12345.6789",
		"c_decimal_text": "12345678901234567890.1234567890",
		"c_boolean":      "1",
		"c_char":         "ab",
		"c_varchar":      "张三 😀 O'Reilly",
		"c_text":         "line1\nline2\ttab|pipe\\slash",
		"c_date":         "2025-01-02",
		"c_time":         "03:04:05.123456",
		"c_datetime":     "2025-01-02 03:04:05.123456",
		"c_json":         `{"a":1,"name":"张三"}`,
	}, map[string][]byte{
		"c_blob": mustDecodeHex(t, "00ff10deadbeef"),
	})
	c.checkNullRow(1)
	c.requireTexts(2, map[string]string{
		"id":             "3",
		"c_integer":      "0",
		"c_bigint":       "-9223372036854775808",
		"c_real":         "-0.5",
		"c_numeric":      "-0.5",
		"c_decimal_text": "",
		"c_boolean":      "0",
		"c_char":         "",
		"c_varchar":      "",
		"c_text":         "",
		"c_date":         "1970-01-01",
		"c_time":         "00:00:00",
		"c_datetime":     "1970-01-01 00:00:00",
		"c_json":         "null",
	})
	c.requireBinary(2, "c_blob", []byte{})
}

func checkPostgresTypeCoverage(t *testing.T, c *typeCoverageResult) {
	c.t.Helper()
	c.checkFullRow(0, map[string]string{
		"id":            "1",
		"c_smallint":    "-32768",
		"c_int":         "2147483647",
		"c_bigint":      "9223372036854775807",
		"c_numeric":     "12345678901234567890.1234567890",
		"c_real":        "3.1415925",
		"c_double":      "3.141592653589793",
		"c_bool":        "t",
		"c_char":        "ab   ",
		"c_varchar":     "张三 😀 O'Reilly",
		"c_text":        "line1\nline2\ttab|pipe\\slash",
		"c_date":        "2025-01-02",
		"c_time":        "03:04:05.123456",
		"c_timetz":      "03:04:05.123456+08",
		"c_timestamp":   "2025-01-02 03:04:05.123456",
		"c_timestamptz": "2025-01-01 19:04:05.123456+00",
		"c_interval":    "1 year 2 mons 3 days 04:05:06",
		"c_uuid":        "123e4567-e89b-12d3-a456-426614174000",
		"c_json":        `{"a":1,"name":"张三"}`,
		"c_jsonb":       `{"b": [1, 2, 3], "ok": true}`,
		"c_inet":        "192.168.1.10",
		"c_cidr":        "192.168.1.0/24",
		"c_macaddr":     "08:00:2b:01:02:03",
		"c_bit":         "10101010",
		"c_varbit":      "101",
		"c_money":       "$1,234.56",
		"c_int_array":   "{1,2,3}",
		"c_text_array":  "{hello,世界}",
		"c_enum":        "happy",
		"c_xml":         "<root>值</root>",
	}, map[string][]byte{
		"c_bytea": mustDecodeHex(t, "00ff10deadbeef"),
	})
	c.checkNullRow(1)
	c.requireTexts(2, map[string]string{
		"id":            "3",
		"c_smallint":    "0",
		"c_int":         "-1",
		"c_bigint":      "-9223372036854775808",
		"c_numeric":     "-0.0000000001",
		"c_real":        "-0.5",
		"c_double":      "1e+100",
		"c_bool":        "f",
		"c_char":        "     ",
		"c_varchar":     "",
		"c_text":        "",
		"c_date":        "1970-01-01",
		"c_time":        "00:00:00",
		"c_timetz":      "00:00:00+00",
		"c_timestamp":   "1970-01-01 00:00:00",
		"c_timestamptz": "1970-01-01 00:00:00+00",
		"c_interval":    "00:00:00",
		"c_uuid":        "00000000-0000-0000-0000-000000000000",
		"c_json":        "null",
		"c_jsonb":       "{}",
		"c_inet":        "0.0.0.0",
		"c_cidr":        "0.0.0.0/0",
		"c_macaddr":     "00:00:00:00:00:00",
		"c_bit":         "00000000",
		"c_varbit":      "",
		"c_money":       "$0.00",
		"c_int_array":   "{}",
		"c_text_array":  "{}",
		"c_enum":        "sad",
		"c_xml":         "<empty/>",
	})
	c.requireBinary(2, "c_bytea", []byte{})
}

func checkMySQLTypeCoverage(t *testing.T, c *typeCoverageResult, mariadb bool) {
	c.t.Helper()
	expected := map[string]string{
		"id":          "1",
		"c_tinyint":   "-128",
		"c_unsigned":  "255",
		"c_smallint":  "-32768",
		"c_int":       "2147483647",
		"c_bigint":    "9223372036854775807",
		"c_decimal":   "12345678901234567890.1234567890",
		"c_float":     "3.14159",
		"c_double":    "3.141592653589793",
		"c_bool":      "1",
		"c_year":      "2025",
		"c_char":      "ab",
		"c_varchar":   "张三 😀 O'Reilly",
		"c_text":      "line1\nline2\ttab|pipe\\slash",
		"c_date":      "2025-01-02",
		"c_time":      "03:04:05.123456",
		"c_datetime":  "2025-01-02 03:04:05.123456",
		"c_timestamp": "2025-01-02 03:04:05.123456",
		"c_enum":      "happy",
		"c_set":       "a,c",
	}
	if mariadb {
		expected["c_json"] = `{"a":1,"name":"张三"}`
		expected["c_uuid"] = "123e4567-e89b-12d3-a456-426614174000"
		expected["c_inet6"] = "2001:db8::1"
	} else {
		expected["c_json"] = `{"a": 1, "name": "张三"}`
	}
	binaries := map[string][]byte{
		"c_bit":       {0xaa},
		"c_binary":    mustDecodeHex(t, "00ff10ab"),
		"c_varbinary": mustDecodeHex(t, "00ff10"),
		"c_blob":      mustDecodeHex(t, "00ff10deadbeef"),
		"c_longblob":  []byte("abc"),
		"c_geometry":  mustDecodeHex(t, "000000000101000000000000000000f03f0000000000000040"),
	}
	c.checkFullRow(0, expected, binaries)
	c.checkNullRow(1)

	edge := map[string]string{
		"id":          "3",
		"c_tinyint":   "0",
		"c_unsigned":  "0",
		"c_smallint":  "0",
		"c_int":       "0",
		"c_bigint":    "-9223372036854775808",
		"c_decimal":   "-0.0000000001",
		"c_float":     "-0.5",
		"c_double":    "-0.5",
		"c_bool":      "0",
		"c_year":      "1970",
		"c_char":      "",
		"c_varchar":   "",
		"c_text":      "",
		"c_date":      "1970-01-01",
		"c_time":      "00:00:00.000000",
		"c_datetime":  "1970-01-01 00:00:00.000000",
		"c_timestamp": "1970-01-01 00:00:01.000000",
		"c_enum":      "sad",
		"c_set":       "",
	}
	if mariadb {
		edge["c_json"] = "null"
		edge["c_uuid"] = "00000000-0000-0000-0000-000000000000"
		edge["c_inet6"] = "::1"
	} else {
		edge["c_json"] = "null"
	}
	c.requireTexts(2, edge)
	for column, want := range map[string][]byte{
		"c_bit":       {0x00},
		"c_binary":    {0, 0, 0, 0},
		"c_varbinary": {},
		"c_blob":      {},
		"c_longblob":  {},
		"c_geometry":  mustDecodeHex(t, "00000000010100000000000000000000000000000000000000"),
	} {
		c.requireBinary(2, column, want)
	}
}

func checkSQLServerTypeCoverage(t *testing.T, c *typeCoverageResult) {
	c.t.Helper()
	c.checkFullRow(0, map[string]string{
		"id":               "1",
		"c_tinyint":        "255",
		"c_smallint":       "-32768",
		"c_int":            "2147483647",
		"c_bigint":         "9223372036854775807",
		"c_decimal":        "12345678901234567890.1234567890",
		"c_money":          "1234.5678",
		"c_float":          "3.141592653589793",
		"c_real":           "3.140000104904175",
		"c_bit":            "true",
		"c_char":           "ab   ",
		"c_varchar":        "O'Reilly,line1",
		"c_nvarchar":       "张三 😀 O'Reilly",
		"c_text":           "line1\nline2\ttab|pipe\\slash",
		"c_date":           "2025-01-02",
		"c_time":           "03:04:05.1234567",
		"c_datetime":       "2025-01-02 03:04:05.123",
		"c_datetime2":      "2025-01-02 03:04:05.1234567",
		"c_smalldatetime":  "2025-01-02 03:04:00",
		"c_datetimeoffset": "2025-01-02 03:04:05.1234567+08:00",
		"c_uuid":           "123e4567-e89b-12d3-a456-426614174000",
		"c_xml":            "<root>值</root>",
		"c_variant":        "12345",
	}, map[string][]byte{
		"c_binary":    mustDecodeHex(t, "00ff10ab"),
		"c_varbinary": mustDecodeHex(t, "00ff10deadbeef"),
	})
	c.checkNullRow(1)
	c.requireTexts(2, map[string]string{
		"id":               "3",
		"c_tinyint":        "0",
		"c_smallint":       "0",
		"c_int":            "0",
		"c_bigint":         "-9223372036854775808",
		"c_decimal":        "-0.0000000001",
		"c_money":          "0.0000",
		"c_float":          "-0.5",
		"c_real":           "-0.5",
		"c_bit":            "false",
		"c_char":           "     ",
		"c_varchar":        "",
		"c_nvarchar":       "",
		"c_text":           "",
		"c_date":           "1970-01-01",
		"c_time":           "00:00:00",
		"c_datetime":       "1970-01-01 00:00:00",
		"c_datetime2":      "1970-01-01 00:00:00",
		"c_smalldatetime":  "1970-01-01 00:00:00",
		"c_datetimeoffset": "1970-01-01 00:00:00+00:00",
		"c_uuid":           "00000000-0000-0000-0000-000000000000",
		"c_xml":            "<empty/>",
		"c_variant":        "",
	})
	c.requireBinary(2, "c_binary", []byte{0, 0, 0, 0})
	c.requireBinary(2, "c_varbinary", []byte{})
}

func checkOracleTypeCoverage(t *testing.T, c *typeCoverageResult) {
	c.t.Helper()
	// 已知问题：go-ora v2.9.0 把 Oracle 原生 JSON 列描述为 OCIBlobLocator，sql-x 当前
	// 会将其按二进制输出为十六进制，因此这里断言的是当前行为，后续修复时需改为文本 JSON。
	c.checkFullRow(0, map[string]string{
		"id":              "1",
		"c_int":           "2147483647",
		"c_bigint":        "9223372036854775807",
		"c_smallint":      "-32768",
		"c_number":        "12345678901234567890.123456789",
		"c_binary_float":  "3.14159",
		"c_binary_double": "3.141592653589793",
		"c_bool":          "1",
		"c_char":          "ab   ",
		"c_varchar":       "张三 😀 O'Reilly",
		"c_nvarchar":      "张三 😀",
		"c_clob":          "line1\nline2\ttab|pipe\\slash",
		"c_nclob":         "中文 clob",
		"c_date":          "2025-01-02 03:04:05",
		"c_timestamp":     "2025-01-02 03:04:05.123456",
		"c_tstz":          "2025-01-02 03:04:05.123456+08:00",
		"c_tsltz":         "2025-01-01 19:04:05.123456",
		"c_interval_ym":   "+01-02",
		"c_interval_ds":   "+03 04:05:06.123456",
	}, map[string][]byte{
		"c_raw":  mustDecodeHex(t, "00ff10deadbeef"),
		"c_blob": mustDecodeHex(t, "00ff10deadbeef"),
		"c_json": mustDecodeHex(t, "7b2261223a312c226e616d65223a22e5bca0e4b889227d"),
	})
	c.checkNullRow(1)

	c.requireTexts(2, map[string]string{
		"id":              "3",
		"c_int":           "0",
		"c_bigint":        "-9223372036854775808",
		"c_smallint":      "0",
		"c_number":        "-0.0000000001",
		"c_binary_float":  "0",
		"c_binary_double": "-0.5",
		"c_bool":          "0",
		"c_date":          "1970-01-01 00:00:00",
		"c_timestamp":     "1970-01-01 00:00:00",
		"c_tstz":          "1970-01-01 00:00:00+00:00",
		"c_tsltz":         "1970-01-01 00:00:00",
		"c_interval_ym":   "+00-00",
		"c_interval_ds":   "+00 00:00:00.000000",
	})
	// Oracle 中空字符串等价于 NULL；EMPTY_CLOB()/EMPTY_BLOB() 经 go-ora 返回也为 NULL。
	for _, column := range []string{
		"c_char", "c_varchar", "c_nvarchar", "c_clob", "c_nclob", "c_blob",
	} {
		c.requireNull(2, column)
	}
	c.requireBinary(2, "c_raw", []byte{0x00})
	c.requireBinary(2, "c_json", mustDecodeHex(t, "6e756c6c"))
}
