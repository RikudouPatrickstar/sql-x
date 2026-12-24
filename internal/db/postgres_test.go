package db

import (
	"bytes"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDecodeBytea(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     string
		want    []byte
		wantErr bool
	}{
		{name: "空 bytea", raw: `\x`, want: []byte{}},
		{name: "十六进制", raw: `\xdeadBEEF`, want: []byte{0xde, 0xad, 0xbe, 0xef}},
		{name: "十六进制零字节", raw: `\x00ff`, want: []byte{0x00, 0xff}},
		{name: "旧式纯文本", raw: `hello`, want: []byte("hello")},
		{name: "旧式双反斜杠", raw: `a\\b`, want: []byte(`a\b`)},
		{name: "旧式八进制", raw: `a\000b\377c`, want: []byte{'a', 0x00, 'b', 0xff, 'c'}},
		{name: "奇数十六进制", raw: `\xabc`, wantErr: true},
		{name: "非法十六进制", raw: `\xzz`, wantErr: true},
		{name: "非法转义", raw: `a\q`, wantErr: true},
		{name: "八进制超出范围", raw: `\400`, wantErr: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeBytea([]byte(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("decodeBytea(%q) 应返回错误，实际得到 %v", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeBytea(%q) 返回错误：%v", tt.raw, err)
			}
			if !bytes.Equal(got, tt.want) {
				t.Fatalf("decodeBytea(%q) = %v，期望 %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestPostgresValue(t *testing.T) {
	t.Parallel()

	nullValue, err := postgresValue(nil, 25)
	if err != nil || nullValue.Kind != KindNull {
		t.Fatalf("NULL 转换不符合预期：value=%+v err=%v", nullValue, err)
	}

	text, err := postgresValue([]byte("123.4500"), 1700)
	if err != nil || text.Kind != KindText || text.Text != "123.4500" {
		t.Fatalf("数值文本应原样保留：value=%+v err=%v", text, err)
	}

	binary, err := postgresValue([]byte(`\x0102`), postgresByteaOID)
	if err != nil || binary.Kind != KindBinary || !bytes.Equal(binary.Bytes, []byte{1, 2}) {
		t.Fatalf("bytea 转换不符合预期：value=%+v err=%v", binary, err)
	}

	if _, err := postgresValue([]byte(`\xzz`), postgresByteaOID); err == nil {
		t.Fatal("非法 bytea 应返回错误")
	}

	// 数组中的 bytea（OID 1001）按服务端文本保留。
	array, err := postgresValue([]byte(`{"\\x0102"}`), 1001)
	if err != nil || array.Kind != KindText {
		t.Fatalf("bytea 数组应按文本处理：value=%+v err=%v", array, err)
	}
}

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
		t.Fatalf("pgconn 配置不符合预期：host=%q port=%d db=%q user=%q tls=%v",
			pgConfig.Host, pgConfig.Port, pgConfig.Database, pgConfig.User, pgConfig.TLSConfig)
	}
	if pgConfig.ConnectTimeout != 7*time.Second {
		t.Fatalf("ConnectTimeout = %s", pgConfig.ConnectTimeout)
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

func TestPostgresReportsAffected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		sql  string
		tag  string
		want bool
	}{
		{"INSERT INTO t VALUES (1)", "INSERT 0 1", true},
		{"UPDATE t SET x = 1", "UPDATE 0", true},
		{"DELETE FROM t", "DELETE 3", true},
		{"WITH x AS (SELECT 1) DELETE FROM t", "DELETE 1", true},
		{"MERGE INTO t USING s ON (t.id = s.id) WHEN MATCHED THEN UPDATE SET x = 1", "MERGE 2", true},
		{"CREATE TABLE t (id INT)", "CREATE TABLE", false},
		{"DROP TABLE t", "DROP TABLE", false},
		{"SET client_encoding = 'UTF8'", "SET", false},
	}
	for _, tt := range cases {
		if got := postgresReportsAffected(tt.sql, pgconn.NewCommandTag(tt.tag)); got != tt.want {
			t.Errorf("postgresReportsAffected(%q, %q) = %v，期望 %v", tt.sql, tt.tag, got, tt.want)
		}
	}
}
