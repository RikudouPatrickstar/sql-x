package db

import (
	"strings"
	"testing"
	"time"

	"sql-x/internal/sqlscan"
)

func mysqlTestConfig() Config {
	return Config{
		Driver:         DriverMySQL,
		Host:           "db.local",
		Port:           3307,
		User:           "app",
		Password:       "p@ss word",
		Database:       "appdb",
		TLSMode:        "disable",
		ConnectTimeout: 6 * time.Second,
	}
}

func TestMySQLConnectorConfig(t *testing.T) {
	t.Parallel()

	cfg := mysqlTestConfig()
	mysqlConfig, err := mysqlConnectorConfig(cfg)
	if err != nil {
		t.Fatalf("mysqlConnectorConfig() 返回错误：%v", err)
	}
	if mysqlConfig.User != "app" || mysqlConfig.Passwd != "p@ss word" || mysqlConfig.Addr != "db.local:3307" ||
		mysqlConfig.DBName != "appdb" || mysqlConfig.Timeout != 6*time.Second {
		t.Fatalf("MySQL 驱动配置不符合预期：%+v", mysqlConfig)
	}
	if mysqlConfig.TLS != nil || mysqlConfig.AllowFallbackToPlaintext {
		t.Fatalf("disable 模式不应启用 TLS：%+v", mysqlConfig.TLS)
	}
	if mysqlConfig.ParseTime || mysqlConfig.InterpolateParams || mysqlConfig.MultiStatements {
		t.Fatalf("应使用文本协议且不解析时间：parseTime=%v interpolate=%v multiStatements=%v",
			mysqlConfig.ParseTime, mysqlConfig.InterpolateParams, mysqlConfig.MultiStatements)
	}

	preferCfg := cfg
	preferCfg.TLSMode = "prefer"
	mysqlConfig, err = mysqlConnectorConfig(preferCfg)
	if err != nil {
		t.Fatalf("prefer 配置失败：%v", err)
	}
	if mysqlConfig.TLS == nil || !mysqlConfig.TLS.InsecureSkipVerify || !mysqlConfig.AllowFallbackToPlaintext {
		t.Fatalf("prefer 应加密但不校验证书，并允许回退明文：%+v", mysqlConfig.TLS)
	}
	if mysqlConfig.TLS.ServerName != "db.local" {
		t.Fatalf("prefer 的 ServerName = %q", mysqlConfig.TLS.ServerName)
	}

	requireCfg := cfg
	requireCfg.TLSMode = "require"
	mysqlConfig, err = mysqlConnectorConfig(requireCfg)
	if err != nil {
		t.Fatalf("require 配置失败：%v", err)
	}
	if mysqlConfig.TLS == nil || !mysqlConfig.TLS.InsecureSkipVerify || mysqlConfig.AllowFallbackToPlaintext {
		t.Fatalf("require 应加密、不校验证书且不回退：tls=%+v fallback=%v", mysqlConfig.TLS, mysqlConfig.AllowFallbackToPlaintext)
	}

	for _, mode := range []string{"verify-ca", "verify-full"} {
		verifyCfg := cfg
		verifyCfg.TLSMode = mode
		mysqlConfig, err = mysqlConnectorConfig(verifyCfg)
		if err != nil {
			t.Fatalf("%s 配置失败：%v", mode, err)
		}
		if mysqlConfig.TLS == nil || mysqlConfig.AllowFallbackToPlaintext {
			t.Fatalf("%s 应启用 TLS 且不回退", mode)
		}
		if mode == "verify-ca" {
			if !mysqlConfig.TLS.InsecureSkipVerify || mysqlConfig.TLS.VerifyPeerCertificate == nil {
				t.Fatalf("verify-ca 应使用自定义证书链校验：%+v", mysqlConfig.TLS)
			}
		} else if mysqlConfig.TLS.InsecureSkipVerify || mysqlConfig.TLS.RootCAs == nil {
			t.Fatalf("verify-full 应使用标准完整校验：%+v", mysqlConfig.TLS)
		}
	}

	badCA := cfg
	badCA.TLSMode = "verify-full"
	badCA.TLSCAFile = "/definitely/missing/ca.pem"
	if _, err := mysqlConnectorConfig(badCA); err == nil || !strings.Contains(err.Error(), "读取 CA 证书文件") {
		t.Fatalf("不存在的 CA 文件应报错，实际：%v", err)
	}

	unsupported := cfg
	unsupported.TLSMode = "allow"
	if _, err := mysqlConnectorConfig(unsupported); err == nil || !strings.Contains(err.Error(), "不支持 TLS 模式") {
		t.Fatalf("MySQL 不应接受 allow 模式，实际：%v", err)
	}
}

func TestMySQLBinaryTypes(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"BINARY", "VARBINARY", "TINYBLOB", "BLOB", "MEDIUMBLOB", "LONGBLOB", "BIT", "GEOMETRY", "VECTOR", "blob"} {
		if !isMySQLBinaryType(name) {
			t.Errorf("%s 应识别为二进制类型", name)
		}
	}
	for _, name := range []string{"VARCHAR", "TEXT", "LONGTEXT", "INT", "DECIMAL", "JSON", "DATETIME", "UNSIGNED BIGINT", "ENUM", "SET", ""} {
		if isMySQLBinaryType(name) {
			t.Errorf("%s 不应识别为二进制类型", name)
		}
	}
}

func TestMySQLStatementClassification(t *testing.T) {
	t.Parallel()

	rows := []struct {
		sql  string
		want bool
	}{
		{"SELECT 1", true},
		{"VALUES ROW(1)", true},
		{"TABLE t", true},
		{"SHOW TABLES", true},
		{"DESCRIBE t", true},
		{"DESC t", true},
		{"EXPLAIN SELECT 1", true},
		{"CALL p()", true},
		{"WITH c AS (SELECT 1) SELECT * FROM c", true},
		{"INSERT INTO t VALUES (1)", false},
		{"UPDATE t SET x = 1", false},
		{"DELETE FROM t", false},
		{"REPLACE INTO t VALUES (1)", false},
		{"INSERT INTO t VALUES (1) RETURNING id", true},
		{"DELETE FROM t RETURNING id", true},
		{"WITH c AS (SELECT 1) UPDATE t SET x = 1", false},
		{"WITH c AS (SELECT 1) DELETE FROM t", false},
		{"CREATE TABLE t (id INT)", false},
		{"ALTER TABLE t ADD x INT", false},
		{"SET @a = 1", false},
	}
	for _, tt := range rows {
		info := sqlscan.Analyze(tt.sql)
		if got := mysqlReturnsRows(info); got != tt.want {
			t.Errorf("mysqlReturnsRows(%q) = %v，期望 %v", tt.sql, got, tt.want)
		}
	}

	affected := []struct {
		sql  string
		want bool
	}{
		{"INSERT INTO t VALUES (1)", true},
		{"UPDATE t SET x = 1", true},
		{"DELETE FROM t", true},
		{"REPLACE INTO t VALUES (1)", true},
		{"WITH c AS (SELECT 1) UPDATE t SET x = 1", true},
		{"INSERT INTO t VALUES (1) RETURNING id", false},
		{"CREATE TABLE t (id INT)", false},
		{"CALL p()", false},
		{"SHOW TABLES", false},
	}
	for _, tt := range affected {
		info := sqlscan.Analyze(tt.sql)
		if got := mysqlReportsAffected(info); got != tt.want {
			t.Errorf("mysqlReportsAffected(%q) = %v，期望 %v", tt.sql, got, tt.want)
		}
	}
}
