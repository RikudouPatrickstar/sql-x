package db

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"sql-x/internal/sqlscan"
)

func oracleTestConfig() Config {
	return Config{
		Driver:         DriverOracle,
		Host:           "db.local",
		Port:           1522,
		User:           "app",
		Password:       "p@ss word:/?#",
		Database:       "FREEPDB1",
		TLSMode:        "disable",
		ConnectTimeout: 9 * time.Second,
	}
}

func TestOracleConnConfig(t *testing.T) {
	t.Parallel()

	parsedURL := func(t *testing.T, dsn string) (*url.URL, url.Values) {
		t.Helper()
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("连接串不是合法 URL：%v", err)
		}
		return u, u.Query()
	}

	cfg := oracleTestConfig()
	dsn, tlsConfig, err := oracleConnConfig(cfg)
	if err != nil {
		t.Fatalf("oracleConnConfig() 返回错误：%v", err)
	}
	if tlsConfig != nil {
		t.Fatal("disable 模式不应返回 TLS 配置")
	}
	u, query := parsedURL(t, dsn)
	password, _ := u.User.Password()
	if u.User.Username() != "app" || password != "p@ss word:/?#" || u.Host != "db.local:1522" || strings.TrimPrefix(u.Path, "/") != "FREEPDB1" {
		t.Fatalf("连接串目标不符合预期：user=%q host=%q path=%q", u.User.Username(), u.Host, u.Path)
	}
	if query.Get("SSL") != "" || query.Get("CONNECT TIMEOUT") != "9" {
		t.Fatalf("disable 模式的选项不符合预期：%v", query)
	}

	requireCfg := cfg
	requireCfg.TLSMode = "require"
	dsn, tlsConfig, err = oracleConnConfig(requireCfg)
	if err != nil {
		t.Fatalf("require 配置失败：%v", err)
	}
	_, query = parsedURL(t, dsn)
	if query.Get("SSL") != "enable" || query.Get("SSL VERIFY") != "false" {
		t.Fatalf("require 的 SSL 选项不符合预期：%v", query)
	}
	if tlsConfig == nil || !tlsConfig.InsecureSkipVerify || tlsConfig.ServerName != "db.local" {
		t.Fatalf("require 的 TLS 配置不符合预期：%+v", tlsConfig)
	}

	verifyCfg := cfg
	verifyCfg.TLSMode = "verify-full"
	dsn, tlsConfig, err = oracleConnConfig(verifyCfg)
	if err != nil {
		t.Fatalf("verify-full 配置失败：%v", err)
	}
	_, query = parsedURL(t, dsn)
	if query.Get("SSL") != "enable" || query.Get("SSL VERIFY") != "true" {
		t.Fatalf("verify-full 的 SSL 选项不符合预期：%v", query)
	}
	if tlsConfig == nil || tlsConfig.InsecureSkipVerify || tlsConfig.RootCAs == nil {
		t.Fatalf("verify-full 的 TLS 配置不符合预期：%+v", tlsConfig)
	}

	badCA := verifyCfg
	badCA.TLSCAFile = "/definitely/missing/ca.pem"
	if _, _, err := oracleConnConfig(badCA); err == nil || !strings.Contains(err.Error(), "读取 CA 证书文件") {
		t.Fatalf("不存在的 CA 文件应报错，实际：%v", err)
	}

	for _, mode := range []string{"allow", "prefer", "verify-ca", "bogus"} {
		unsupported := cfg
		unsupported.TLSMode = mode
		if _, _, err := oracleConnConfig(unsupported); err == nil || !strings.Contains(err.Error(), "不支持 TLS 模式") {
			t.Errorf("Oracle 不应接受 TLS 模式 %q，实际：%v", mode, err)
		}
	}
}

func TestOracleStatementClassification(t *testing.T) {
	t.Parallel()

	for _, sql := range []string{
		"SELECT 1 FROM DUAL",
		"WITH c AS (SELECT 1 AS x FROM DUAL) SELECT * FROM c",
		"TABLE(CAST(MULTISET(SELECT 1 FROM DUAL) AS SYS.ODCINUMBERLIST))",
		"VALUES (1)",
	} {
		if !oracleReturnsRows(sqlscan.Analyze(sql)) {
			t.Errorf("%q 应走查询路径", sql)
		}
	}
	for _, sql := range []string{
		"INSERT INTO t VALUES (1)",
		"UPDATE t SET x = 1",
		"DELETE FROM t",
		"MERGE INTO t USING s ON (t.id = s.id) WHEN MATCHED THEN UPDATE SET x = 1",
		"WITH c AS (SELECT 1 AS x FROM DUAL) UPDATE t SET x = 1",
		"CREATE TABLE t (id NUMBER)",
		"DROP TABLE t",
		"CALL p()",
		"BEGIN NULL; END;",
	} {
		if oracleReturnsRows(sqlscan.Analyze(sql)) {
			t.Errorf("%q 不应走查询路径", sql)
		}
	}

	for sql, want := range map[string]bool{
		"INSERT INTO t VALUES (1)":                     true,
		"UPDATE t SET x = 1":                           true,
		"DELETE FROM t":                                true,
		"MERGE INTO t USING s ON 1=1":                  true,
		"WITH c AS (SELECT 1 FROM DUAL) DELETE FROM t": true,
		"CREATE TABLE t (id NUMBER)":                   false,
		"SELECT 1 FROM DUAL":                           false,
		"CALL p()":                                     false,
	} {
		if got := oracleReportsAffected(sqlscan.Analyze(sql)); got != want {
			t.Errorf("oracleReportsAffected(%q) = %v，期望 %v", sql, got, want)
		}
	}
}

func TestOracleTypeHelpers(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"RAW", "LongRaw", "LONG RAW", "OCIBlobLocator", "BLOB"} {
		if !isOracleBinaryType(name) {
			t.Errorf("%s 应识别为二进制类型", name)
		}
	}
	for _, name := range []string{"VARCHAR", "CHAR", "NUMBER", "CLOB", "LongVarChar", "DATE", "TIMESTAMP", ""} {
		if isOracleBinaryType(name) {
			t.Errorf("%s 不应识别为二进制类型", name)
		}
	}

	value := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.UTC)
	if got := formatOracleTimeByType(value, "DATE"); got != "2025-01-02 03:04:05" {
		t.Fatalf("DATE 格式化 = %q", got)
	}
	if got := formatOracleTimeByType(value, "TimeStampDTY"); got != "2025-01-02 03:04:05.123456" {
		t.Fatalf("TimeStampDTY 格式化 = %q", got)
	}
	if got := formatOracleTimeByType(value, "TIMESTAMP"); got != "2025-01-02 03:04:05.123456" {
		t.Fatalf("TIMESTAMP 格式化 = %q", got)
	}
	shanghai := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.FixedZone("+08:00", 8*3600))
	if got := formatOracleTimeByType(shanghai, "TimeStampTZ_DTY"); got != "2025-01-02 03:04:05.123456+08:00" {
		t.Fatalf("TimeStampTZ_DTY 格式化 = %q", got)
	}
	if got := formatOracleTimeByType(shanghai, "TIMESTAMPTZ"); got != "2025-01-02 03:04:05.123456+08:00" {
		t.Fatalf("TIMESTAMPTZ 格式化 = %q", got)
	}
	if got := formatOracleTimeByType(value, "TimeStampLTZ_DTY"); got != "2025-01-02 03:04:05.123456" {
		t.Fatalf("TimeStampLTZ_DTY 格式化 = %q", got)
	}
}

func TestDecodeValueFloat32(t *testing.T) {
	t.Parallel()

	if got := decodeValue(float32(1.5), nil, decodeOptions{}); got.Kind != KindText || got.Text != "1.5" {
		t.Fatalf("float32 转换不符合预期：%+v", got)
	}
	if got := decodeValue(float32(0.1), nil, decodeOptions{}); got.Kind != KindText || got.Text != "0.1" {
		t.Fatalf("float32 应使用 32 位精度格式化：%+v", got)
	}
}
