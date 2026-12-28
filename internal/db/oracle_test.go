package db

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestOracleDriverConfig(t *testing.T) {
	t.Parallel()

	cfg := oracleTestConfig()
	driverConfig, walletDir, err := oracleDriverConfig(cfg)
	if err != nil {
		t.Fatalf("oracleDriverConfig() 返回错误：%v", err)
	}
	if walletDir != "" {
		t.Fatalf("disable 模式不应创建 wallet 目录：%q", walletDir)
	}
	wantDescriptor := "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=db.local)(PORT=1522))(CONNECT_DATA=(SERVICE_NAME=FREEPDB1)))"
	if driverConfig.ConnectDescriptor != wantDescriptor {
		t.Fatalf("ConnectDescriptor = %q，期望 %q", driverConfig.ConnectDescriptor, wantDescriptor)
	}
	if driverConfig.Credentials.User != "app" || driverConfig.Credentials.Password != "p@ss word:/?#" {
		t.Fatalf("凭据配置不符合预期：user=%q password=%q",
			driverConfig.Credentials.User, driverConfig.Credentials.Password)
	}
	if driverConfig.ConnectionProperties.ConnectTimeout != 9 ||
		driverConfig.ConnectionProperties.TransportConnectTimeout != 9 {
		t.Fatalf("连接超时配置不符合预期：%+v", driverConfig.ConnectionProperties)
	}
	if driverConfig.ConnectionProperties.WalletLocation != "" {
		t.Fatalf("disable 模式不应设置 WalletLocation：%q", driverConfig.ConnectionProperties.WalletLocation)
	}

	requireCfg := cfg
	requireCfg.TLSMode = "require"
	requireConfig, requireWallet, err := oracleDriverConfig(requireCfg)
	if err != nil {
		t.Fatalf("require 配置失败：%v", err)
	}
	if requireWallet != "" {
		t.Fatalf("require 模式不应创建 wallet 目录：%q", requireWallet)
	}
	if !strings.Contains(requireConfig.ConnectDescriptor, "(PROTOCOL=TCPS)") ||
		!strings.Contains(requireConfig.ConnectDescriptor, "(SSL_SERVER_DN_MATCH=NO)") {
		t.Fatalf("require 模式应使用 TCPS 并关闭 DN 匹配：%s", requireConfig.ConnectDescriptor)
	}

	verifyCfg := cfg
	verifyCfg.TLSMode = "verify-full"
	verifyConfig, verifyWallet, err := oracleDriverConfig(verifyCfg)
	if err != nil {
		t.Fatalf("verify-full 配置失败：%v", err)
	}
	if verifyWallet != "" {
		t.Fatalf("未配置 CA 时不应创建 wallet 目录：%q", verifyWallet)
	}
	if !strings.Contains(verifyConfig.ConnectDescriptor, "(PROTOCOL=TCPS)") ||
		!strings.Contains(verifyConfig.ConnectDescriptor, "(SSL_SERVER_DN_MATCH=YES)") {
		t.Fatalf("verify-full 模式应使用 TCPS 并开启 DN 匹配：%s", verifyConfig.ConnectDescriptor)
	}
	if verifyConfig.ConnectionProperties.WalletLocation != "" {
		t.Fatalf("未配置 CA 时应使用系统根证书，实际 WalletLocation=%q",
			verifyConfig.ConnectionProperties.WalletLocation)
	}

	ca := newTestCA(t, "oracle ca")
	caFile := writePEMFile(t, ca.pem)
	verifyCA := verifyCfg
	verifyCA.TLSCAFile = caFile
	verifyCAConfig, caWalletDir, err := oracleDriverConfig(verifyCA)
	if err != nil {
		t.Fatalf("带 CA 的 verify-full 配置失败：%v", err)
	}
	if caWalletDir == "" {
		t.Fatal("配置 CA 时应创建临时 wallet 目录")
	}
	t.Cleanup(func() { _ = os.RemoveAll(caWalletDir) })
	if verifyCAConfig.ConnectionProperties.WalletLocation != caWalletDir {
		t.Fatalf("WalletLocation = %q，期望 %q", verifyCAConfig.ConnectionProperties.WalletLocation, caWalletDir)
	}
	walletPEM, err := os.ReadFile(filepath.Join(caWalletDir, "ewallet.pem"))
	if err != nil {
		t.Fatalf("读取临时 wallet 文件失败：%v", err)
	}
	if string(walletPEM) != string(ca.pem) {
		t.Fatal("临时 wallet 中的 ewallet.pem 内容应与 CA 文件一致")
	}

	badCA := verifyCfg
	badCA.TLSCAFile = "/definitely/missing/ca.pem"
	if _, _, err := oracleDriverConfig(badCA); err == nil || !strings.Contains(err.Error(), "读取 CA 证书文件") {
		t.Fatalf("不存在的 CA 文件应报错，实际：%v", err)
	}

	for _, mode := range []string{"allow", "prefer", "verify-ca", "bogus"} {
		unsupported := cfg
		unsupported.TLSMode = mode
		if _, _, err := oracleDriverConfig(unsupported); err == nil || !strings.Contains(err.Error(), "不支持 TLS 模式") {
			t.Errorf("Oracle 不应接受 TLS 模式 %q，实际：%v", mode, err)
		}
	}
}

func TestOracleDoesNotParseSQLXCommandLineFlags(t *testing.T) {
	if os.Getenv("SQLX_ORACLE_FLAG_HELPER") == "1" {
		// 模拟 sql-x 二进制启动时标准库 flag 尚未解析、os.Args 中带有 pflag 选项
		// 的场景。Oracle 驱动若调用 flag.Parse() 会因未知的 -i 直接退出进程。
		flag.CommandLine = flag.NewFlagSet("sql-x", flag.ExitOnError)
		os.Args = []string{"sql-x", "-i", "--driver", "oracle"}
		cfg := oracleTestConfig()
		cfg.Host = "127.0.0.1"
		cfg.Port = 1
		cfg.ConnectTimeout = time.Second
		if _, err := openOracle(context.Background(), cfg); err == nil {
			t.Fatal("连接未监听端口不应成功")
		}
		fmt.Println("SQLX_ORACLE_FLAG_OK")
		return
	}

	t.Parallel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestOracleDoesNotParseSQLXCommandLineFlags$")
	cmd.Env = append(os.Environ(), "SQLX_ORACLE_FLAG_HELPER=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("子进程启动 Oracle 连接失败（可能被 Oracle 驱动的 flag.Parse 终止）：%v\n%s", err, output)
	}
	if !strings.Contains(string(output), "SQLX_ORACLE_FLAG_OK") {
		t.Fatalf("子进程输出不符合预期：%s", output)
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
		if !oracleReturnsRows(oracleSQLScanner.Analyze(sql)) {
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
		if oracleReturnsRows(oracleSQLScanner.Analyze(sql)) {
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
		if got := oracleReportsAffected(oracleSQLScanner.Analyze(sql)); got != want {
			t.Errorf("oracleReportsAffected(%q) = %v，期望 %v", sql, got, want)
		}
	}
}

func TestOracleTypeHelpers(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"RAW", "LONG RAW", "BLOB"} {
		if !isOracleBinaryType(name) {
			t.Errorf("%s 应识别为二进制类型", name)
		}
	}
	for _, name := range []string{"VARCHAR2", "CHAR", "NUMBER", "CLOB", "JSON", "DATE", "TIMESTAMP", ""} {
		if isOracleBinaryType(name) {
			t.Errorf("%s 不应识别为二进制类型", name)
		}
	}

	value := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.UTC)
	if got := formatOracleTimeByType(value, "DATE"); got != "2025-01-02 03:04:05" {
		t.Fatalf("DATE 格式化 = %q", got)
	}
	if got := formatOracleTimeByType(value, "TIMESTAMP"); got != "2025-01-02 03:04:05.123456" {
		t.Fatalf("TIMESTAMP 格式化 = %q", got)
	}
	shanghai := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.FixedZone("+08:00", 8*3600))
	if got := formatOracleTimeByType(shanghai, "TIMESTAMP WITH TIME ZONE"); got != "2025-01-02 03:04:05.123456+08:00" {
		t.Fatalf("TIMESTAMP WITH TIME ZONE 格式化 = %q", got)
	}
	if got := formatOracleTimeByType(shanghai, "TIMESTAMP WITH LOCAL TIME ZONE"); got != "2025-01-01 19:04:05.123456" {
		t.Fatalf("TIMESTAMP WITH LOCAL TIME ZONE 格式化 = %q", got)
	}
}

func TestFormatOracleTypeNUMBER(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		dataType     string
		hasPrecision bool
		precision    int
		hasScale     bool
		scale        int
		want         string
	}{
		{"负小数位", "NUMBER", true, 5, true, -2, "NUMBER(5,-2)"},
		{"正小数位", "NUMBER", true, 10, true, 2, "NUMBER(10,2)"},
		{"零小数位", "NUMBER", true, 10, true, 0, "NUMBER(10)"},
		{"无小数位信息", "NUMBER", true, 10, false, 0, "NUMBER(10)"},
		{"无精度", "NUMBER", false, 0, false, 0, "NUMBER"},
		{"小写类型名", "number", true, 5, true, -2, "NUMBER(5,-2)"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := formatOracleType(tt.dataType, 0, 0, tt.hasPrecision, tt.precision, tt.hasScale, tt.scale)
			if got != tt.want {
				t.Fatalf("formatOracleType(%q, precision=%d/%v, scale=%d/%v) = %q，期望 %q",
					tt.dataType, tt.precision, tt.hasPrecision, tt.scale, tt.hasScale, got, tt.want)
			}
		})
	}
}

func TestDecodeValueFloat32(t *testing.T) {
	t.Parallel()

	if got, err := decodeValue(float32(1.5), nil, decodeOptions{}); err != nil || got.Kind != KindText || got.Text != "1.5" {
		t.Fatalf("float32 转换不符合预期：%+v err=%v", got, err)
	}
	if got, err := decodeValue(float32(0.1), nil, decodeOptions{}); err != nil || got.Kind != KindText || got.Text != "0.1" {
		t.Fatalf("float32 应使用 32 位精度格式化：%+v err=%v", got, err)
	}
}
