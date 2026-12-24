package db

import (
	"strings"
	"testing"
	"time"

	"github.com/microsoft/go-mssqldb/msdsn"

	"sql-x/internal/sqlscan"
)

func sqlServerTestConfig() Config {
	return Config{
		Driver:         DriverSQLServer,
		Host:           "db.local",
		Port:           1434,
		User:           "sa",
		Password:       "p@ss word",
		Database:       "appdb",
		TLSMode:        "disable",
		ConnectTimeout: 8 * time.Second,
	}
}

func TestSQLServerConnConfigs(t *testing.T) {
	t.Parallel()

	cfg := sqlServerTestConfig()
	primary, fallback, err := sqlServerConnConfigs(cfg)
	if err != nil {
		t.Fatalf("sqlServerConnConfigs() 返回错误：%v", err)
	}
	if fallback != nil {
		t.Fatal("disable 模式不应有回退配置")
	}
	if primary.Encryption != msdsn.EncryptionDisabled || primary.TLSConfig != nil {
		t.Fatalf("disable 配置不符合预期：encryption=%v tls=%v", primary.Encryption, primary.TLSConfig)
	}
	if primary.Host != "db.local" || primary.Port != 1434 || primary.Database != "appdb" ||
		primary.User != "sa" || primary.Password != "p@ss word" ||
		primary.DialTimeout != 8*time.Second || primary.ConnTimeout != 8*time.Second {
		t.Fatalf("基础配置不符合预期：%+v", primary)
	}
	if len(primary.Protocols) != 1 || primary.Protocols[0] != "tcp" {
		t.Fatalf("应显式配置 tcp 协议：%v", primary.Protocols)
	}
	if !primary.Encoding.GuidConversion || primary.Encoding.Timezone != time.UTC {
		t.Fatalf("编码选项不符合预期：%+v", primary.Encoding)
	}

	prefer := cfg
	prefer.TLSMode = "prefer"
	primary, fallback, err = sqlServerConnConfigs(prefer)
	if err != nil {
		t.Fatalf("prefer 配置失败：%v", err)
	}
	if primary.Encryption != msdsn.EncryptionRequired || primary.TLSConfig == nil || !primary.TLSConfig.InsecureSkipVerify {
		t.Fatalf("prefer 主配置应是加密但不校验证书：encryption=%v tls=%+v", primary.Encryption, primary.TLSConfig)
	}
	if fallback == nil || fallback.Encryption != msdsn.EncryptionOff || fallback.TLSConfig == nil || !fallback.TLSConfig.InsecureSkipVerify {
		t.Fatalf("prefer 回退配置应是仅登录包加密且不校验证书：%+v", fallback)
	}

	require := cfg
	require.TLSMode = "require"
	primary, fallback, err = sqlServerConnConfigs(require)
	if err != nil {
		t.Fatalf("require 配置失败：%v", err)
	}
	if fallback != nil || primary.Encryption != msdsn.EncryptionRequired || primary.TLSConfig == nil || !primary.TLSConfig.InsecureSkipVerify {
		t.Fatalf("require 配置不符合预期：primary=%+v fallback=%v", primary, fallback)
	}

	verifyCA := cfg
	verifyCA.TLSMode = "verify-ca"
	primary, fallback, err = sqlServerConnConfigs(verifyCA)
	if err != nil {
		t.Fatalf("verify-ca 配置失败：%v", err)
	}
	if fallback != nil || primary.TLSConfig == nil || !primary.TLSConfig.InsecureSkipVerify || primary.TLSConfig.VerifyPeerCertificate == nil {
		t.Fatalf("verify-ca 应使用自定义链校验：%+v", primary.TLSConfig)
	}

	verifyFull := cfg
	verifyFull.TLSMode = "verify-full"
	primary, fallback, err = sqlServerConnConfigs(verifyFull)
	if err != nil {
		t.Fatalf("verify-full 配置失败：%v", err)
	}
	if fallback != nil || primary.TLSConfig == nil || primary.TLSConfig.InsecureSkipVerify || primary.TLSConfig.RootCAs == nil {
		t.Fatalf("verify-full 应使用标准完整校验：%+v", primary.TLSConfig)
	}

	badCA := verifyFull
	badCA.TLSCAFile = "/definitely/missing/ca.pem"
	if _, _, err := sqlServerConnConfigs(badCA); err == nil || !strings.Contains(err.Error(), "读取 CA 证书文件") {
		t.Fatalf("不存在的 CA 文件应报错，实际：%v", err)
	}

	unsupported := cfg
	unsupported.TLSMode = "allow"
	if _, _, err := sqlServerConnConfigs(unsupported); err == nil || !strings.Contains(err.Error(), "不支持 TLS 模式") {
		t.Fatalf("SQL Server 不应接受 allow 模式，实际：%v", err)
	}
}

func TestSQLServerStatementClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		sql  string
		want bool
	}{
		{"INSERT INTO t VALUES (1)", true},
		{"UPDATE t SET x = 1", true},
		{"DELETE FROM t", true},
		{"MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE", true},
		{"TRUNCATE TABLE t", true},
		{"INSERT INTO t OUTPUT inserted.id VALUES (1)", true},
		{"WITH c AS (SELECT 1 AS x) UPDATE t SET x = 1", true},
		{"SELECT 1", false},
		{"WITH c AS (SELECT 1 AS x) SELECT * FROM c", false},
		{"EXEC p", false},
		{"CREATE TABLE t (id INT)", false},
		{"SET NOCOUNT ON", false},
	}
	for _, tt := range cases {
		if got := sqlServerIsDML(sqlscan.Analyze(tt.sql)); got != tt.want {
			t.Errorf("sqlServerIsDML(%q) = %v，期望 %v", tt.sql, got, tt.want)
		}
	}
}

func TestSQLServerTypeHelpers(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"BINARY", "VARBINARY", "IMAGE", "varbinary"} {
		if !isSQLServerBinaryType(name) {
			t.Errorf("%s 应识别为二进制类型", name)
		}
	}
	for _, name := range []string{"DECIMAL", "MONEY", "UNIQUEIDENTIFIER", "VARCHAR", "NVARCHAR", "XML", ""} {
		if isSQLServerBinaryType(name) {
			t.Errorf("%s 不应识别为二进制类型", name)
		}
	}

	if got := formatUUIDBytes([]byte{0x12, 0x3e, 0x45, 0x67, 0xe8, 0x9b, 0x12, 0xd3, 0xa4, 0x56, 0x42, 0x66, 0x14, 0x17, 0x40, 0x00}); got != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("formatUUIDBytes() = %q", got)
	}

	shanghai := time.FixedZone("", 8*3600)
	datetime := time.Date(2025, 1, 2, 3, 4, 5, 123456700, time.UTC)
	if got := formatSQLServerTimeByType(datetime, "DATETIME2"); got != "2025-01-02 03:04:05.1234567" {
		t.Fatalf("DATETIME2 格式化 = %q", got)
	}
	if got := formatSQLServerTimeByType(datetime, "DATE"); got != "2025-01-02" {
		t.Fatalf("DATE 格式化 = %q", got)
	}
	if got := formatSQLServerTimeByType(datetime, "TIME"); got != "03:04:05.1234567" {
		t.Fatalf("TIME 格式化 = %q", got)
	}
	if got := formatSQLServerTimeByType(time.Date(2025, 1, 2, 3, 4, 5, 0, shanghai), "DATETIMEOFFSET"); got != "2025-01-02 03:04:05+08:00" {
		t.Fatalf("DATETIMEOFFSET 格式化 = %q", got)
	}
	if got := formatSQLServerTimeByType(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC), "DATETIMEOFFSET"); got != "2025-01-02 03:04:05+00:00" {
		t.Fatalf("UTC DATETIMEOFFSET 格式化 = %q", got)
	}
	if got := formatSQLServerTimeByType(datetime, "DATETIME"); got != "2025-01-02 03:04:05.1234567" {
		t.Fatalf("DATETIME 格式化 = %q", got)
	}
}
