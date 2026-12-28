package db

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPostgresConnConfig(t *testing.T) {
	t.Parallel()

	base := Config{
		Driver:         DriverPostgres,
		Host:           "db.local",
		Port:           5433,
		User:           "app",
		Password:       "p@ss word",
		Database:       "appdb",
		TLSMode:        "disable",
		ConnectTimeout: 7 * time.Second,
	}
	pgConfig, err := postgresConnConfig(base)
	if err != nil {
		t.Fatalf("postgresConnConfig() 返回错误：%v", err)
	}
	if pgConfig.Host != "db.local" || pgConfig.Port != 5433 || pgConfig.Database != "appdb" ||
		pgConfig.User != "app" || pgConfig.Password != "p@ss word" || pgConfig.TLSConfig != nil {
		t.Fatalf("pgx 配置不符合预期：host=%q port=%d db=%q user=%q tls=%v",
			pgConfig.Host, pgConfig.Port, pgConfig.Database, pgConfig.User, pgConfig.TLSConfig)
	}
	if pgConfig.ConnectTimeout != 7*time.Second {
		t.Fatalf("ConnectTimeout = %s", pgConfig.ConnectTimeout)
	}
	if pgConfig.DefaultQueryExecMode != pgx.QueryExecModeExec {
		t.Fatalf("DefaultQueryExecMode = %v，期望扩展查询协议 QueryExecModeExec", pgConfig.DefaultQueryExecMode)
	}

	// prefer 在没有 CA 时应能生成 TLS 配置及明文回退。
	preferCfg := base
	preferCfg.TLSMode = "prefer"
	pgConfig, err = postgresConnConfig(preferCfg)
	if err != nil {
		t.Fatalf("prefer 配置失败：%v", err)
	}
	if pgConfig.TLSConfig == nil {
		t.Fatal("prefer 模式应配置 TLS")
	}
	if len(pgConfig.Fallbacks) == 0 {
		t.Fatal("prefer 模式应包含明文回退配置")
	}

	// require 应只使用 TLS，不验证 CA。
	requireCfg := base
	requireCfg.TLSMode = "require"
	pgConfig, err = postgresConnConfig(requireCfg)
	if err != nil {
		t.Fatalf("require 配置失败：%v", err)
	}
	if pgConfig.TLSConfig == nil || !pgConfig.TLSConfig.InsecureSkipVerify {
		t.Fatalf("require 模式应启用 TLS 且跳过证书校验：%+v", pgConfig.TLSConfig)
	}

	// verify-ca 使用系统根证书时可以成功构造配置，并保持 verify-ca 语义
	// （仅校验证书链，不校验主机名）。
	verifyCACfg := base
	verifyCACfg.TLSMode = "verify-ca"
	pgConfig, err = postgresConnConfig(verifyCACfg)
	if err != nil {
		t.Fatalf("verify-ca 配置失败：%v", err)
	}
	if pgConfig.TLSConfig == nil || !pgConfig.TLSConfig.InsecureSkipVerify {
		t.Fatalf("verify-ca 模式应由自定义校验处理证书链：%+v", pgConfig.TLSConfig)
	}

	verifyFullCfg := base
	verifyFullCfg.TLSMode = "verify-full"
	pgConfig, err = postgresConnConfig(verifyFullCfg)
	if err != nil {
		t.Fatalf("verify-full 配置失败：%v", err)
	}
	if pgConfig.TLSConfig == nil || pgConfig.TLSConfig.InsecureSkipVerify {
		t.Fatalf("verify-full 模式应执行完整校验：%+v", pgConfig.TLSConfig)
	}

	// 指定不存在的 CA 文件时应报错，且错误不包含密码。
	badCA := verifyFullCfg
	badCA.TLSCAFile = "/definitely/missing/ca.pem"
	if _, err := postgresConnConfig(badCA); err == nil {
		t.Fatal("不存在的 CA 文件应报错")
	} else if err := redactError(err, badCA.Password); err != nil && bytes.Contains([]byte(err.Error()), []byte(badCA.Password)) {
		t.Fatalf("CA 错误不应泄露密码：%v", err)
	}

	if _, err := postgresConnConfig(Config{
		Host: "127.0.0.1", Port: 5432, User: "u", Database: "d", TLSMode: "bogus", ConnectTimeout: time.Second,
	}); err == nil {
		t.Fatal("非法 sslmode 应报错")
	}
}

func TestPostgresConnConfigIgnoresLibpqEnvironmentAndFiles(t *testing.T) {
	home := t.TempDir()
	rootDir := filepath.Join(home, ".postgresql")
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		t.Fatalf("创建测试目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "root.crt"), []byte("invalid root cert"), 0o600); err != nil {
		t.Fatalf("写入无效 root.crt 失败：%v", err)
	}
	invalidCA := filepath.Join(home, "env-root.crt")
	if err := os.WriteFile(invalidCA, []byte("invalid env root cert"), 0o600); err != nil {
		t.Fatalf("写入无效环境变量 CA 失败：%v", err)
	}
	passfile := filepath.Join(home, ".pgpass")
	if err := os.WriteFile(passfile, []byte("127.0.0.1:5432:*:*:from-passfile\n"), 0o600); err != nil {
		t.Fatalf("写入测试 .pgpass 失败：%v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PGHOST", "env-host.invalid")
	t.Setenv("PGPORT", "6543")
	t.Setenv("PGUSER", "env-user")
	t.Setenv("PGPASSWORD", "env-password")
	t.Setenv("PGDATABASE", "env-db")
	t.Setenv("PGSSLMODE", "require")
	t.Setenv("PGSSLROOTCERT", invalidCA)
	t.Setenv("PGPASSFILE", passfile)
	t.Setenv("PGSERVICE", "missing-service")
	t.Setenv("PGSERVICEFILE", filepath.Join(home, "missing-service.conf"))

	base := Config{
		Driver:         DriverPostgres,
		Host:           "db.local",
		Port:           5433,
		User:           "app",
		Password:       "explicit-password",
		Database:       "appdb",
		TLSMode:        "disable",
		ConnectTimeout: 3 * time.Second,
	}
	pgConfig, err := postgresConnConfig(base)
	if err != nil {
		t.Fatalf("disable 模式不应受 PGSSLROOTCERT 或 libpq 默认文件影响：%v", err)
	}
	if pgConfig.Host != "db.local" || pgConfig.Port != 5433 || pgConfig.User != "app" ||
		pgConfig.Password != "explicit-password" || pgConfig.Database != "appdb" || pgConfig.TLSConfig != nil {
		t.Fatalf("连接配置应完全来自 sql-x 设置：host=%q port=%d user=%q password=%q db=%q tls=%v",
			pgConfig.Host, pgConfig.Port, pgConfig.User, pgConfig.Password, pgConfig.Database, pgConfig.TLSConfig)
	}
	if len(pgConfig.Fallbacks) != 0 {
		t.Fatalf("disable 模式不应有回退配置：%+v", pgConfig.Fallbacks)
	}

	emptyPassword := base
	emptyPassword.Password = ""
	emptyPassword.TLSMode = "verify-full"
	pgConfig, err = postgresConnConfig(emptyPassword)
	if err != nil {
		t.Fatalf("verify-full 不应读取无效 ~/.postgresql/root.crt 或 PGSSLROOTCERT：%v", err)
	}
	if pgConfig.Password != "" {
		t.Fatalf("空密码不应从 .pgpass 或 PGPASSWORD 继承：%q", pgConfig.Password)
	}
	if pgConfig.TLSConfig == nil || pgConfig.TLSConfig.InsecureSkipVerify || pgConfig.TLSConfig.RootCAs == nil {
		t.Fatalf("verify-full 应使用系统根证书并校验证书：%+v", pgConfig.TLSConfig)
	}
}

func TestPostgresStatementClassification(t *testing.T) {
	t.Parallel()

	for _, sql := range []string{
		"SELECT 1",
		"VALUES (1, 'a')",
		"TABLE t",
		"SHOW server_version",
		"EXPLAIN SELECT 1",
		"WITH c AS (SELECT 1) SELECT * FROM c",
		"WITH c AS (SELECT 1) VALUES (1)",
		"INSERT INTO t VALUES (1) RETURNING id",
		"UPDATE t SET x = 1 RETURNING id",
		"DELETE FROM t RETURNING id",
		"WITH c AS (SELECT 1) INSERT INTO t SELECT * FROM c RETURNING *",
	} {
		info := postgresSQLScanner.Analyze(sql)
		if !postgresReturnsRows(info) {
			t.Errorf("%q 应走查询路径", sql)
		}
	}
	for _, sql := range []string{
		"INSERT INTO t VALUES (1)",
		"UPDATE t SET x = 1",
		"DELETE FROM t",
		"WITH c AS (SELECT 1) DELETE FROM t",
		"CREATE TABLE t (id INT)",
		"DROP TABLE t",
		"SET client_encoding = 'UTF8'",
	} {
		info := postgresSQLScanner.Analyze(sql)
		if postgresReturnsRows(info) {
			t.Errorf("%q 不应走查询路径", sql)
		}
	}

	for sql, want := range map[string]bool{
		"INSERT INTO t VALUES (1)":              true,
		"UPDATE t SET x = 1":                    true,
		"DELETE FROM t":                         true,
		"WITH c AS (SELECT 1) DELETE FROM t":    true,
		"MERGE INTO t USING s ON (t.id = s.id)": true,
		"INSERT INTO t VALUES (1) RETURNING id": false,
		"CREATE TABLE t (id INT)":               false,
		"DROP TABLE t":                          false,
		"SET client_encoding = 'UTF8'":          false,
	} {
		if got := postgresReportsAffected(postgresSQLScanner.Analyze(sql)); got != want {
			t.Errorf("postgresReportsAffected(%q) = %v，期望 %v", sql, got, want)
		}
	}
}

func TestFormatPostgresTime(t *testing.T) {
	t.Parallel()

	value := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.FixedZone("+08:00", 8*3600))
	if got := formatPostgresTimeByType(value, "DATE"); got != "2025-01-02" {
		t.Fatalf("DATE 格式化 = %q", got)
	}
	if got := formatPostgresTimeByType(value, "TIMESTAMP"); got != "2025-01-02 03:04:05.123456" {
		t.Fatalf("TIMESTAMP 格式化 = %q", got)
	}
	if got := formatPostgresTimeByType(value, "TIMESTAMPTZ"); got != "2025-01-01 19:04:05.123456+00:00" {
		t.Fatalf("TIMESTAMPTZ 格式化 = %q", got)
	}
	if !strings.HasPrefix(formatPostgresTimeByType(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC), "TIMESTAMP"), "2025-01-02 03:04:05") {
		t.Fatal("无小数秒的 TIMESTAMP 格式化不符合预期")
	}
}
