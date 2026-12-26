package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建目录失败：%v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}
	return path
}

func envGetter(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestParseDriverAliases(t *testing.T) {
	t.Parallel()

	tests := map[string]Driver{
		"postgres":   DriverPostgres,
		"postgresql": DriverPostgres,
		" PG ":       DriverPostgres,
		"pgsql":      DriverPostgres,
		"mysql":      DriverMySQL,
		"mariadb":    DriverMariaDB,
		"maria_db":   DriverMariaDB,
		"maria-db":   DriverMariaDB,
		"sqlite":     DriverSQLite,
		"SQLITE3":    DriverSQLite,
		"mssql":      DriverSQLServer,
		"sqlserver":  DriverSQLServer,
		"sql-server": DriverSQLServer,
		"azure-sql":  DriverSQLServer,
		"oracle":     DriverOracle,
		"ora":        DriverOracle,
		"ORACLE_DB":  DriverOracle,
		"oracledb":   DriverOracle,
	}
	for raw, want := range tests {
		got, err := ParseDriver(raw)
		if err != nil {
			t.Errorf("ParseDriver(%q) 返回错误：%v", raw, err)
			continue
		}
		if got != want {
			t.Errorf("ParseDriver(%q) = %q，期望 %q", raw, got, want)
		}
	}

	if _, err := ParseDriver("mongodb"); err == nil || !strings.Contains(err.Error(), "未知的数据库驱动") {
		t.Fatalf("未知驱动应报错，实际：%v", err)
	}
	if _, err := ParseDriver(""); err == nil {
		t.Fatal("空驱动应报错")
	}
}

func TestParseTLSModeAliases(t *testing.T) {
	t.Parallel()

	tests := map[string]TLSMode{
		"disable":         TLSDisable,
		"disabled":        TLSDisable,
		"OFF":             TLSDisable,
		"allow":           TLSAllow,
		"prefer":          TLSPrefer,
		"preferred":       TLSPrefer,
		"require":         TLSRequire,
		"required":        TLSRequire,
		"verify-ca":       TLSVerifyCA,
		"verify_ca":       TLSVerifyCA,
		"verify-full":     TLSVerifyFull,
		"verify_identity": TLSVerifyFull,
	}
	for raw, want := range tests {
		got, err := ParseTLSMode(raw)
		if err != nil {
			t.Errorf("ParseTLSMode(%q) 返回错误：%v", raw, err)
			continue
		}
		if got != want {
			t.Errorf("ParseTLSMode(%q) = %q，期望 %q", raw, got, want)
		}
	}

	if _, err := ParseTLSMode("sometimes"); err == nil || !strings.Contains(err.Error(), "未知的 TLS 模式") {
		t.Fatalf("未知 TLS 模式应报错，实际：%v", err)
	}
}

func TestCandidates(t *testing.T) {
	t.Parallel()

	got := Candidates("/opt/sql-x/bin/sql-x", "/home/tester", "linux")
	want := []string{
		filepath.Join("/opt/sql-x/bin", "sql-x.yaml"),
		filepath.Join("/home/tester", ".sql-x.yaml"),
		"/etc/sql-x/config.yaml",
	}
	if len(got) != len(want) {
		t.Fatalf("Candidates() = %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Candidates()[%d] = %q，期望 %q", i, got[i], want[i])
		}
	}

	windows := Candidates("/opt/sql-x/bin/sql-x", "/home/tester", "windows")
	if len(windows) != 2 {
		t.Fatalf("Windows 不应包含系统级配置，候选路径应为 2 个，实际：%v", windows)
	}

	// 相对可执行文件路径不能把当前工作目录变成隐式配置来源。
	relative := Candidates("sql-x", "/home/tester", "linux")
	if len(relative) != (len(want) - 1) {
		t.Fatalf("相对可执行文件路径应被忽略，实际：%v", relative)
	}
	for _, path := range relative {
		if strings.HasPrefix(path, "sql-x") || path == filepath.Join(".", "sql-x.yaml") {
			t.Fatalf("不应包含当前目录候选：%v", relative)
		}
	}

	if onlySystem := Candidates("", "", "linux"); len(onlySystem) != 1 || onlySystem[0] != "/etc/sql-x/config.yaml" {
		t.Fatalf("无主目录时的候选路径不符合预期：%v", onlySystem)
	}
}

func TestExampleConfigParses(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", "sql-x.example.yaml"))
	if err != nil {
		t.Fatalf("读取示例配置失败：%v", err)
	}
	cfg, err := parseConfig(data)
	if err != nil {
		t.Fatalf("示例配置解析失败：%v", err)
	}
	if cfg.DefaultConnection != "local" {
		t.Fatalf("示例配置的 default_connection = %q", cfg.DefaultConnection)
	}
	if len(cfg.Connections) != 6 {
		t.Fatalf("示例配置应包含 6 个连接，实际 %d 个", len(cfg.Connections))
	}
	for _, name := range []string{"local", "postgres", "mysql", "mariadb", "sqlserver", "oracle"} {
		if _, exists := cfg.Connections[name]; !exists {
			t.Errorf("示例配置缺少连接 %q", name)
		}
	}
}

func TestParseConfigStrict(t *testing.T) {
	t.Parallel()

	valid := `
default_connection: local
connections:
  local:
    driver: sqlite
    path: ./app.db
    connect_timeout: 15s
`
	cfg, err := parseConfig([]byte(valid))
	if err != nil {
		t.Fatalf("合法配置解析失败：%v", err)
	}
	if cfg.DefaultConnection != "local" {
		t.Fatalf("default_connection = %q", cfg.DefaultConnection)
	}
	conn := cfg.Connections["local"]
	if conn.Driver == nil || *conn.Driver != DriverSQLite {
		t.Fatalf("driver 解析不符合预期：%v", conn.Driver)
	}
	if conn.ConnectTimeout == nil || time.Duration(*conn.ConnectTimeout) != 15*time.Second {
		t.Fatalf("connect_timeout 解析不符合预期：%v", conn.ConnectTimeout)
	}

	empty, err := parseConfig(nil)
	if err != nil {
		t.Fatalf("空配置应被接受：%v", err)
	}
	if empty.Connections == nil || len(empty.Connections) != 0 {
		t.Fatalf("空配置应得到空连接表：%#v", empty.Connections)
	}

	badConfigs := []struct {
		name     string
		content  string
		contains string
	}{
		{
			name:     "未知顶层字段",
			content:  "profiles: {}\n",
			contains: "field profiles not found",
		},
		{
			name: "未知连接字段",
			content: `
connections:
  dev:
    driver: sqlite
    path: ./app.db
    pasword: oops
`,
			contains: "field pasword not found",
		},
		{
			name: "未知 TLS 字段",
			content: `
connections:
  dev:
    driver: postgres
    tls:
      mode: require
      root_cert: /tmp/ca.pem
`,
			contains: "field root_cert not found",
		},
		{
			name: "端口类型错误",
			content: `
connections:
  dev:
    driver: postgres
    port: "5432"
`,
			contains: "cannot unmarshal",
		},
		{
			name: "时长使用裸数字",
			content: `
connections:
  dev:
    driver: postgres
    connect_timeout: 15
`,
			contains: "带单位的时长",
		},
		{
			name: "时长格式错误",
			content: `
connections:
  dev:
    driver: postgres
    connect_timeout: 15 秒
`,
			contains: "connect_timeout",
		},
		{
			name: "非法驱动",
			content: `
connections:
  dev:
    driver: mongodb
`,
			contains: "未知的数据库驱动",
		},
		{
			name: "非法 TLS 模式",
			content: `
connections:
  dev:
    driver: postgres
    tls:
      mode: sometimes
`,
			contains: "未知的 TLS 模式",
		},
		{
			name: "重复键",
			content: `
connections:
  dev:
    driver: sqlite
    path: ./one.db
    path: ./two.db
`,
			contains: "already defined",
		},
		{
			name: "多个文档",
			content: `
connections: {}
---
connections: {}
`,
			contains: "只能包含一个 YAML 文档",
		},
	}

	for _, tt := range badConfigs {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseConfig([]byte(tt.content))
			if err == nil {
				t.Fatalf("应拒绝非法配置：%s", tt.content)
			}
			if !strings.Contains(err.Error(), tt.contains) {
				t.Fatalf("错误信息 %q 未包含 %q", err.Error(), tt.contains)
			}
		})
	}
}

func TestResolvePrecedence(t *testing.T) {
	t.Parallel()

	configPath := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
default_connection: dev
connections:
  dev:
    driver: postgres
    host: config-host
    port: 5433
    user: config-user
    password: config-pass
    database: config-db
    connect_timeout: 20s
    tls:
      mode: verify-full
      ca_file: /config/ca.pem
  prod:
    driver: mysql
    host: prod-host
    port: 3307
    user: prod-user
    password: prod-pass
    database: prod-db
`)

	got, err := Resolve(Overrides{
		ConfigPath:     configPath,
		ConfigPathSet:  true,
		Host:           "cli-host",
		HostSet:        true,
		Port:           5434,
		PortSet:        true,
		Password:       "cli-pass",
		PasswordSet:    true,
		ConnectTimeout: 30 * time.Second,
		TimeoutSet:     true,
	}, nil, []string{"/should/not/be/used/sql-x.yaml"})
	if err != nil {
		t.Fatalf("Resolve() 返回错误：%v", err)
	}

	if got.Driver != DriverPostgres || got.Host != "cli-host" || got.Port != 5434 {
		t.Fatalf("命令行覆盖未生效：%+v", got)
	}
	if got.User != "config-user" || got.Password != "cli-pass" || got.Database != "config-db" {
		t.Fatalf("配置字段或密码覆盖不符合预期：%+v", got)
	}
	if got.TLS.Mode != TLSVerifyFull || got.TLS.CAFile != "/config/ca.pem" {
		t.Fatalf("TLS 配置不符合预期：%+v", got.TLS)
	}
	if got.ConnectTimeout != 30*time.Second {
		t.Fatalf("超时 = %s，期望 30s", got.ConnectTimeout)
	}
	if got.ConnectionName != "dev" || got.ConfigPath != configPath {
		t.Fatalf("配置来源不符合预期：connection=%q path=%q", got.ConnectionName, got.ConfigPath)
	}
	if strings.Contains(got.Describe(), "cli-pass") || strings.Contains(got.Describe(), "config-pass") {
		t.Fatalf("Describe() 不应包含密码：%s", got.Describe())
	}
	if got.Describe() != "postgres://cli-host:5434/config-db" {
		t.Fatalf("Describe() = %q", got.Describe())
	}

	// 显式选择另一个连接。
	prod, err := Resolve(Overrides{
		ConfigPath:    configPath,
		ConfigPathSet: true,
		Connection:    "prod",
		ConnectionSet: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("选择 prod 失败：%v", err)
	}
	if prod.Driver != DriverMySQL || prod.Host != "prod-host" || prod.Port != 3307 || prod.TLS.Mode != TLSPrefer {
		t.Fatalf("prod 配置解析不符合预期：%+v", prod)
	}
}

func TestResolveWithoutConfig(t *testing.T) {
	t.Parallel()

	sqlite, err := Resolve(Overrides{
		Driver:    "sqlite",
		DriverSet: true,
		Path:      ":memory:",
		PathSet:   true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("纯命令行 SQLite 配置失败：%v", err)
	}
	if sqlite.Driver != DriverSQLite || sqlite.Path != ":memory:" || sqlite.ConnectTimeout != DefaultConnectTimeout {
		t.Fatalf("SQLite 设置不符合预期：%+v", sqlite)
	}

	pg, err := Resolve(Overrides{
		Driver:      "pg",
		DriverSet:   true,
		User:        "app",
		UserSet:     true,
		Database:    "appdb",
		DatabaseSet: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("纯命令行 PostgreSQL 配置失败：%v", err)
	}
	if pg.Host != DefaultHost || pg.Port != 5432 || pg.TLS.Mode != TLSPrefer || pg.Password != "" {
		t.Fatalf("PostgreSQL 默认值不符合预期：%+v", pg)
	}

	oracle, err := Resolve(Overrides{
		Driver:      "oracle",
		DriverSet:   true,
		User:        "app",
		UserSet:     true,
		Database:    "FREEPDB1",
		DatabaseSet: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("纯命令行 Oracle 配置失败：%v", err)
	}
	if oracle.Port != 1521 || oracle.TLS.Mode != TLSDisable {
		t.Fatalf("Oracle 默认值不符合预期：%+v", oracle)
	}
}

func TestResolveDefaultsFromConnection(t *testing.T) {
	t.Parallel()

	cases := []struct {
		driver   string
		port     int
		tlsMode  TLSMode
		describe string
	}{
		{"postgres", 5432, TLSPrefer, "postgres://127.0.0.1:5432/appdb"},
		{"mysql", 3306, TLSPrefer, "mysql://127.0.0.1:3306/appdb"},
		{"mariadb", 3306, TLSPrefer, "mariadb://127.0.0.1:3306/appdb"},
		{"sqlserver", 1433, TLSPrefer, "sqlserver://127.0.0.1:1433/appdb"},
		{"oracle", 1521, TLSDisable, "oracle://127.0.0.1:1521/appdb"},
	}
	for _, tt := range cases {
		t.Run(tt.driver, func(t *testing.T) {
			t.Parallel()
			path := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), "connections:\n  only:\n    driver: "+tt.driver+"\n    user: app\n    database: appdb\n")
			got, err := Resolve(Overrides{ConfigPath: path, ConfigPathSet: true}, nil, nil)
			if err != nil {
				t.Fatalf("Resolve() 返回错误：%v", err)
			}
			if got.Port != tt.port || got.TLS.Mode != tt.tlsMode || got.ConnectionName != "only" {
				t.Fatalf("默认值不符合预期：%+v", got)
			}
			if got.Describe() != tt.describe {
				t.Fatalf("Describe() = %q，期望 %q", got.Describe(), tt.describe)
			}
			if got.ConnectTimeout != 10*time.Second {
				t.Fatalf("默认连接超时 = %s", got.ConnectTimeout)
			}
		})
	}
}

func TestSelectConnectionRules(t *testing.T) {
	t.Parallel()

	multiple := `
connections:
  one:
    driver: sqlite
    path: ./one.db
  two:
    driver: sqlite
    path: ./two.db
`
	path := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), multiple)

	// 多个连接且没有默认选择时报错，并列出可用连接。
	_, err := Resolve(Overrides{ConfigPath: path, ConfigPathSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "多个连接") || !strings.Contains(err.Error(), "one、two") {
		t.Fatalf("多个连接应报歧义错误，实际：%v", err)
	}

	got, err := Resolve(Overrides{ConfigPath: path, ConfigPathSet: true, Connection: "two", ConnectionSet: true}, nil, nil)
	if err != nil || got.Path != "./two.db" || got.ConnectionName != "two" {
		t.Fatalf("显式选择失败：settings=%+v err=%v", got, err)
	}

	_, err = Resolve(Overrides{ConfigPath: path, ConfigPathSet: true, Connection: "missing", ConnectionSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), `未找到连接 "missing"`) || !strings.Contains(err.Error(), "one、two") {
		t.Fatalf("未知连接错误不符合预期：%v", err)
	}

	// default_connection 优先于名为 default 的连接。
	withDefault := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
default_connection: chosen
connections:
  default:
    driver: sqlite
    path: ./default.db
  chosen:
    driver: sqlite
    path: ./chosen.db
`)
	got, err = Resolve(Overrides{ConfigPath: withDefault, ConfigPathSet: true}, nil, nil)
	if err != nil || got.Path != "./chosen.db" || got.ConnectionName != "chosen" {
		t.Fatalf("default_connection 未生效：settings=%+v err=%v", got, err)
	}

	// 未设置 default_connection 时选择名为 default 的连接。
	namedDefault := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  default:
    driver: sqlite
    path: ./default.db
  other:
    driver: sqlite
    path: ./other.db
`)
	got, err = Resolve(Overrides{ConfigPath: namedDefault, ConfigPathSet: true}, nil, nil)
	if err != nil || got.Path != "./default.db" || got.ConnectionName != "default" {
		t.Fatalf("默认连接 default 未生效：settings=%+v err=%v", got, err)
	}

	// default_connection 指向不存在的连接时报错。
	badDefault := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
default_connection: missing
connections:
  one:
    driver: sqlite
    path: ./one.db
`)
	_, err = Resolve(Overrides{ConfigPath: badDefault, ConfigPathSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "未定义 default_connection") {
		t.Fatalf("错误的 default_connection 应报错，实际：%v", err)
	}

	// 空连接表且指定了 default_connection 也报错。
	emptyWithDefault := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), "default_connection: missing\nconnections: {}\n")
	_, err = Resolve(Overrides{ConfigPath: emptyWithDefault, ConfigPathSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "未定义 default_connection") {
		t.Fatalf("空连接表的 default_connection 应报错，实际：%v", err)
	}

	// 空连接表、没有默认连接时，可以完全依靠命令行参数。
	emptyPath := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), "connections: {}\n")
	got, err = Resolve(Overrides{
		ConfigPath: emptyPath, ConfigPathSet: true,
		Driver: "sqlite", DriverSet: true,
		Path: "./cli.db", PathSet: true,
	}, nil, nil)
	if err != nil || got.Path != "./cli.db" || got.ConnectionName != "" {
		t.Fatalf("空配置下使用命令行参数失败：settings=%+v err=%v", got, err)
	}

	// 空连接表下请求连接会报未找到。
	_, err = Resolve(Overrides{ConfigPath: emptyPath, ConfigPathSet: true, Connection: "x", ConnectionSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "可用连接：<无>") {
		t.Fatalf("空连接表请求连接应报错，实际：%v", err)
	}

	// 未加载配置文件时请求连接，错误信息会列出查找过的路径。
	searched := []string{"/a/sql-x.yaml", "/b/.sql-x.yaml"}
	_, err = Resolve(Overrides{Connection: "prod", ConnectionSet: true}, nil, searched)
	if err == nil || !strings.Contains(err.Error(), "未加载配置文件") || !strings.Contains(err.Error(), "/a/sql-x.yaml") || !strings.Contains(err.Error(), "/b/.sql-x.yaml") {
		t.Fatalf("未加载配置文件的连接请求错误不符合预期：%v", err)
	}
}

func TestConfigDiscoveryAndErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	auto1 := filepath.Join(dir, "bin", "sql-x.yaml")
	auto2 := filepath.Join(dir, "home", ".sql-x.yaml")
	auto3 := filepath.Join(dir, "etc", "config.yaml")
	writeConfig(t, auto1, "connections:\n  auto1:\n    driver: sqlite\n    path: ./auto1.db\n")
	writeConfig(t, auto2, "connections:\n  auto2:\n    driver: sqlite\n    path: ./auto2.db\n")
	writeConfig(t, auto3, "connections:\n  auto3:\n    driver: sqlite\n    path: ./auto3.db\n")
	candidates := []string{auto1, auto2, auto3}

	got, err := Resolve(Overrides{}, nil, candidates)
	if err != nil || got.Path != "./auto1.db" || got.ConfigPath != auto1 {
		t.Fatalf("应优先加载第一个候选：settings=%+v err=%v", got, err)
	}

	if err := os.Remove(auto1); err != nil {
		t.Fatal(err)
	}
	got, err = Resolve(Overrides{}, nil, candidates)
	if err != nil || got.Path != "./auto2.db" || got.ConfigPath != auto2 {
		t.Fatalf("应加载第二个候选：settings=%+v err=%v", got, err)
	}

	if err := os.Remove(auto2); err != nil {
		t.Fatal(err)
	}
	got, err = Resolve(Overrides{}, nil, candidates)
	if err != nil || got.Path != "./auto3.db" || got.ConfigPath != auto3 {
		t.Fatalf("应加载第三个候选：settings=%+v err=%v", got, err)
	}

	if err := os.Remove(auto3); err != nil {
		t.Fatal(err)
	}
	got, err = Resolve(Overrides{
		Driver: "sqlite", DriverSet: true,
		Path: "./cli.db", PathSet: true,
	}, nil, candidates)
	if err != nil || got.Path != "./cli.db" || got.ConfigPath != "" {
		t.Fatalf("候选都不存在时应回退到命令行参数：settings=%+v err=%v", got, err)
	}

	// 环境变量指定配置路径优先于自动候选，命令行又优先于环境变量。
	envPath := writeConfig(t, filepath.Join(dir, "env.yaml"), "connections:\n  env:\n    driver: sqlite\n    path: ./env.db\n")
	cliPath := writeConfig(t, filepath.Join(dir, "cli.yaml"), "connections:\n  cli:\n    driver: sqlite\n    path: ./cli.db\n")
	got, err = Resolve(Overrides{}, envGetter(map[string]string{EnvConfig: envPath}), candidates)
	if err != nil || got.Path != "./env.db" || got.ConfigPath != envPath {
		t.Fatalf("环境变量指定的配置应优先：settings=%+v err=%v", got, err)
	}
	got, err = Resolve(Overrides{ConfigPath: cliPath, ConfigPathSet: true}, envGetter(map[string]string{EnvConfig: envPath}), candidates)
	if err != nil || got.Path != "./cli.db" || got.ConfigPath != cliPath {
		t.Fatalf("--config 应优先于环境变量：settings=%+v err=%v", got, err)
	}
	// 空的环境变量视为未设置；此时自动候选均不存在，应继续使用命令行参数。
	got, err = Resolve(Overrides{
		Driver: "sqlite", DriverSet: true,
		Path: "./cli.db", PathSet: true,
	}, envGetter(map[string]string{EnvConfig: ""}), candidates)
	if err != nil || got.ConfigPath != "" || got.Path != "./cli.db" {
		t.Fatalf("空 SQL_X_CONFIG 应被忽略：settings=%+v err=%v", got, err)
	}

	// 重新放回一个自动候选，验证空 SQL_X_CONFIG 会回退到自动查找。
	writeConfig(t, auto1, "connections:\n  auto1:\n    driver: sqlite\n    path: ./auto1.db\n")
	got, err = Resolve(Overrides{}, envGetter(map[string]string{EnvConfig: ""}), candidates)
	if err != nil || got.ConfigPath != auto1 || got.Path != "./auto1.db" {
		t.Fatalf("空 SQL_X_CONFIG 应回退到自动候选：settings=%+v err=%v", got, err)
	}

	// 显式指定的文件不存在时直接报错，不回退到候选中存在的文件。
	missing := filepath.Join(dir, "missing.yaml")
	_, err = Resolve(Overrides{ConfigPath: missing, ConfigPathSet: true}, nil, candidates)
	if err == nil || !strings.Contains(err.Error(), "读取配置文件") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("显式配置不存在应直接报错，实际：%v", err)
	}
	_, err = Resolve(Overrides{}, envGetter(map[string]string{EnvConfig: missing}), candidates)
	if err == nil || !strings.Contains(err.Error(), "读取配置文件") {
		t.Fatalf("环境变量指定配置不存在应直接报错，实际：%v", err)
	}

	// 高优先级自动候选解析失败时不回退到低优先级候选。
	if err := os.WriteFile(auto1, []byte("connections: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Resolve(Overrides{}, nil, candidates)
	if err == nil || !strings.Contains(err.Error(), "解析配置文件") || !strings.Contains(err.Error(), auto1) {
		t.Fatalf("损坏的自动配置应报错且标明路径，实际：%v", err)
	}

	if _, err := Resolve(Overrides{ConfigPath: "", ConfigPathSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "配置文件路径不能为空") {
		t.Fatalf("空配置路径应报错，实际：%v", err)
	}
	if _, err := Resolve(Overrides{Connection: " ", ConnectionSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "连接名称不能为空") {
		t.Fatalf("空连接名应报错，实际：%v", err)
	}
}

func TestOnlySQLXConfigEnvironmentVariableIsRead(t *testing.T) {
	// 不使用 t.Parallel，避免闭包记录与并行测试混淆。
	configPath := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  local:
    driver: sqlite
    path: ./local.db
`)
	env := map[string]string{
		EnvConfig:          configPath,
		"SQL_X_HOST":       "env-host",
		"SQL_X_PORT":       "9999",
		"SQL_X_USER":       "env-user",
		"SQL_X_DATABASE":   "env-db",
		"SQL_X_DRIVER":     "postgres",
		"SQL_X_CONNECTION": "other",
		"SQL_X_PROFILE":    "other",
	}
	var readKeys []string
	getter := func(key string) string {
		readKeys = append(readKeys, key)
		return env[key]
	}

	got, err := Resolve(Overrides{}, getter, nil)
	if err != nil {
		t.Fatalf("Resolve() 返回错误：%v", err)
	}
	if got.Driver != DriverSQLite || got.Path != "./local.db" {
		t.Fatalf("非 SQL_X_CONFIG 环境变量不应影响连接设置：%+v", got)
	}
	if len(readKeys) != 1 || readKeys[0] != EnvConfig {
		t.Fatalf("Resolve() 只应读取 %s，实际读取：%v", EnvConfig, readKeys)
	}
}

func TestSQLiteValidation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	badConnections := map[string]string{
		"host":     "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    host: localhost\n",
		"port":     "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    port: 1234\n",
		"user":     "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    user: app\n",
		"password": "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    password: secret\n",
		"database": "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    database: appdb\n",
		"tls":      "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    tls:\n      mode: require\n",
	}
	for field, content := range badConnections {
		field, content := field, content
		t.Run("配置包含_"+field, func(t *testing.T) {
			t.Parallel()
			path := writeConfig(t, filepath.Join(dir, field+".yaml"), content)
			_, err := Resolve(Overrides{ConfigPath: path, ConfigPathSet: true}, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "sqlite 不支持以下选项："+field) {
				t.Fatalf("应拒绝 SQLite 的 %s 选项，实际：%v", field, err)
			}
		})
	}

	// SQLite 配置的空 tls 分组也应被拒绝。
	emptyTLS := writeConfig(t, filepath.Join(dir, "empty-tls.yaml"), "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    tls: {}\n")
	if _, err := Resolve(Overrides{ConfigPath: emptyTLS, ConfigPathSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "tls") {
		t.Fatalf("SQLite 的空 tls 分组应被拒绝，实际：%v", err)
	}

	// 命令行传入的 SQLite 不支持选项。
	cliCases := []struct {
		name string
		o    Overrides
		want string
	}{
		{"host", Overrides{Host: "localhost", HostSet: true}, "host"},
		{"port", Overrides{Port: 1, PortSet: true}, "port"},
		{"user", Overrides{User: "u", UserSet: true}, "user"},
		{"password", Overrides{Password: "secret", PasswordSet: true}, "password"},
		{"database", Overrides{Database: "d", DatabaseSet: true}, "database"},
		{"tls-mode", Overrides{TLSMode: "require", TLSModeSet: true}, "tls"},
		{"tls-ca", Overrides{TLSCAFile: "/ca.pem", TLSCAFileSet: true}, "tls"},
	}
	for _, tt := range cliCases {
		o := tt.o
		o.Driver, o.DriverSet = "sqlite", true
		o.Path, o.PathSet = "./app.db", true
		_, err := Resolve(o, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "sqlite 不支持以下选项："+tt.want) {
			t.Errorf("%s：应拒绝 SQLite 不支持的选项，实际：%v", tt.name, err)
		}
	}

	// 允许使用 SQLite 超时设置。
	got, err := Resolve(Overrides{
		Driver: "sqlite", DriverSet: true,
		Path: "./app.db", PathSet: true,
		ConnectTimeout: 3 * time.Second, TimeoutSet: true,
	}, nil, nil)
	if err != nil || got.ConnectTimeout != 3*time.Second {
		t.Fatalf("SQLite 应允许 connect_timeout：settings=%+v err=%v", got, err)
	}

	// 缺少 path 或 path 为空。
	_, err = Resolve(Overrides{Driver: "sqlite", DriverSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "缺少必填项 path") {
		t.Fatalf("缺少 path 应报错，实际：%v", err)
	}
	_, err = Resolve(Overrides{Driver: "sqlite", DriverSet: true, Path: "  ", PathSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "path 不能为空") {
		t.Fatalf("空 path 应报错，实际：%v", err)
	}

	// 网络数据库拒绝 path。
	_, err = Resolve(Overrides{
		Driver: "postgres", DriverSet: true,
		User: "u", UserSet: true,
		Database: "d", DatabaseSet: true,
		Path: "./app.db", PathSet: true,
	}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "不支持 path") {
		t.Fatalf("网络数据库应拒绝 path，实际：%v", err)
	}
}

func TestTLSValidationAndOverrides(t *testing.T) {
	t.Parallel()

	base := Overrides{
		Driver: "postgres", DriverSet: true,
		User: "u", UserSet: true,
		Database: "d", DatabaseSet: true,
	}
	with := func(change func(*Overrides)) Overrides {
		o := base
		change(&o)
		return o
	}

	got, err := Resolve(with(func(o *Overrides) { o.TLSMode, o.TLSModeSet = "disable", true }), nil, nil)
	if err != nil || got.TLS.Mode != TLSDisable {
		t.Fatalf("PostgreSQL 应支持 disable：settings=%+v err=%v", got, err)
	}
	got, err = Resolve(with(func(o *Overrides) {
		o.TLSMode, o.TLSModeSet = "verify-ca", true
		o.TLSCAFile, o.TLSCAFileSet = "/tmp/ca.pem", true
	}), nil, nil)
	if err != nil || got.TLS.Mode != TLSVerifyCA || got.TLS.CAFile != "/tmp/ca.pem" {
		t.Fatalf("verify-ca 与 CA 文件应被接受：settings=%+v err=%v", got, err)
	}

	if _, err := Resolve(with(func(o *Overrides) { o.TLSMode, o.TLSModeSet = "allow", true }), nil, nil); err == nil {
		// PostgreSQL 支持 allow。
	} else {
		t.Fatalf("PostgreSQL 应支持 allow，实际：%v", err)
	}

	for _, tt := range []struct {
		driver string
		mode   string
	}{
		{"postgres", "sometimes"},
		{"oracle", "prefer"},
		{"oracle", "allow"},
		{"oracle", "verify-ca"},
		{"mysql", "allow"},
		{"mariadb", "allow"},
		{"sqlserver", "allow"},
	} {
		o := Overrides{
			Driver: tt.driver, DriverSet: true,
			User: "u", UserSet: true,
			Database: "d", DatabaseSet: true,
			TLSMode: tt.mode, TLSModeSet: true,
		}
		_, err := Resolve(o, nil, nil)
		if err == nil {
			t.Errorf("%s 不应支持 TLS 模式 %q", tt.driver, tt.mode)
			continue
		}
		if tt.mode != "sometimes" && !strings.Contains(err.Error(), "不支持 tls.mode") {
			t.Errorf("%s/%s 错误信息不符合预期：%v", tt.driver, tt.mode, err)
		}
		if tt.mode == "sometimes" && !strings.Contains(err.Error(), "--tls-mode") {
			t.Errorf("未知 TLS 模式的错误信息应指明 --tls-mode：%v", err)
		}
	}

	// 默认 prefer 不允许附带 CA 文件。
	_, err = Resolve(with(func(o *Overrides) { o.TLSCAFile, o.TLSCAFileSet = "/tmp/ca.pem", true }), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "只能与 verify-ca 或 verify-full") {
		t.Fatalf("prefer 与 CA 文件应冲突，实际：%v", err)
	}

	// 配置文件带 verify-full 与 CA 时，可用 --tls-mode require 并通过空 --tls-ca 清除 CA。
	path := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  secure:
    driver: postgres
    user: u
    database: d
    tls:
      mode: verify-full
      ca_file: /config/ca.pem
`)
	_, err = Resolve(Overrides{ConfigPath: path, ConfigPathSet: true, TLSMode: "require", TLSModeSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "只能与 verify-ca 或 verify-full") {
		t.Fatalf("继承的 CA 与 require 应冲突，实际：%v", err)
	}
	got, err = Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		TLSMode: "require", TLSModeSet: true,
		TLSCAFile: "", TLSCAFileSet: true,
	}, nil, nil)
	if err != nil || got.TLS.Mode != TLSRequire || got.TLS.CAFile != "" {
		t.Fatalf("空 --tls-ca 应清除继承的 CA：settings=%+v err=%v", got, err)
	}

	// 配置文件中的空 ca_file 应报错。
	emptyCA := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  secure:
    driver: postgres
    user: u
    database: d
    tls:
      mode: verify-full
      ca_file: "  "
`)
	if _, err := Resolve(Overrides{ConfigPath: emptyCA, ConfigPathSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "tls.ca_file 不能为空") {
		t.Fatalf("空 ca_file 应报错，实际：%v", err)
	}
}

func TestTimeoutPortAndRequiredFieldValidation(t *testing.T) {
	t.Parallel()

	base := Overrides{
		Driver: "postgres", DriverSet: true,
		User: "u", UserSet: true,
		Database: "d", DatabaseSet: true,
	}
	with := func(change func(*Overrides)) Overrides {
		o := base
		change(&o)
		return o
	}

	for _, d := range []time.Duration{MinConnectTimeout, MaxConnectTimeout} {
		if _, err := Resolve(with(func(o *Overrides) { o.ConnectTimeout, o.TimeoutSet = d, true }), nil, nil); err != nil {
			t.Errorf("超时 %s 应被接受，实际：%v", d, err)
		}
	}
	for _, d := range []time.Duration{-time.Second, MaxConnectTimeout + time.Second} {
		if _, err := Resolve(with(func(o *Overrides) { o.ConnectTimeout, o.TimeoutSet = d, true }), nil, nil); err == nil || !strings.Contains(err.Error(), "连接超时必须在") {
			t.Errorf("超时 %s 应被拒绝，实际：%v", d, err)
		}
	}
	gotDefault, err := Resolve(with(func(o *Overrides) { o.ConnectTimeout, o.TimeoutSet = 0, true }), nil, nil)
	if err != nil || gotDefault.ConnectTimeout != DefaultConnectTimeout {
		t.Errorf("显式 0 超时应回落到默认值，settings=%+v err=%v", gotDefault, err)
	}

	badTimeout := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  dev:
    driver: postgres
    user: u
    database: d
    connect_timeout: 2h
`)
	if _, err := Resolve(Overrides{ConfigPath: badTimeout, ConfigPathSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "连接超时必须在") {
		t.Fatalf("配置中的超时超出范围应报错，实际：%v", err)
	}

	for _, p := range []int{1, 65535} {
		got, err := Resolve(with(func(o *Overrides) { o.Port, o.PortSet = p, true }), nil, nil)
		if err != nil || got.Port != p {
			t.Errorf("端口 %d 应被接受，实际：settings=%+v err=%v", p, got, err)
		}
	}
	for _, p := range []int{-1, 65536} {
		if _, err := Resolve(with(func(o *Overrides) { o.Port, o.PortSet = p, true }), nil, nil); err == nil || !strings.Contains(err.Error(), "端口必须在") {
			t.Errorf("端口 %d 应被拒绝，实际：%v", p, err)
		}
	}
	gotDefaultPort, err := Resolve(with(func(o *Overrides) { o.Port, o.PortSet = 0, true }), nil, nil)
	if err != nil || gotDefaultPort.Port != 5432 {
		t.Errorf("显式 0 端口应回落到驱动默认端口，settings=%+v err=%v", gotDefaultPort, err)
	}
	badPort := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  dev:
    driver: postgres
    user: u
    database: d
    port: 0
`)
	if _, err := Resolve(Overrides{ConfigPath: badPort, ConfigPathSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "端口必须在") {
		t.Fatalf("配置中的端口 0 应报错，实际：%v", err)
	}

	_, err = Resolve(Overrides{}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "必须指定数据库驱动") {
		t.Fatalf("缺少驱动应报错，实际：%v", err)
	}
	_, err = Resolve(Overrides{Driver: "mysql", DriverSet: true, Database: "d", DatabaseSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "缺少必填项 user") {
		t.Fatalf("缺少 user 应报错，实际：%v", err)
	}
	_, err = Resolve(Overrides{Driver: "mysql", DriverSet: true, User: "u", UserSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "缺少必填项 database") {
		t.Fatalf("缺少 database 应报错，实际：%v", err)
	}
	_, err = Resolve(Overrides{Driver: "mysql", DriverSet: true, User: "u", UserSet: true, Database: "d", DatabaseSet: true, Host: "  ", HostSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "host 不能为空") {
		t.Fatalf("空 host 应报错，实际：%v", err)
	}
	_, err = Resolve(Overrides{Driver: "mysql", DriverSet: true, User: " ", UserSet: true, Database: "d", DatabaseSet: true}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "缺少必填项 user") {
		t.Fatalf("空白 user 应报错，实际：%v", err)
	}
}

func TestNoConfigIgnoresConfigAndEnvironment(t *testing.T) {
	t.Parallel()

	configPath := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), "connections:\n  bad:\n    driver: postgres\n    user: u\n    database: d\n")
	envRead := false
	getter := func(string) string {
		envRead = true
		return configPath
	}
	got, err := Resolve(Overrides{
		NoConfig:  true,
		Driver:    "sqlite",
		DriverSet: true,
		Path:      ":memory:",
		PathSet:   true,
	}, getter, []string{configPath})
	if err != nil {
		t.Fatalf("--no-config 应忽略配置文件：%v", err)
	}
	if envRead {
		t.Fatalf("--no-config 不应读取环境变量")
	}
	if got.Driver != DriverSQLite || got.Path != ":memory:" || got.ConfigPath != "" || got.ConnectionName != "" {
		t.Fatalf("--no-config 设置不符合预期：%+v", got)
	}

	if _, err := Resolve(Overrides{NoConfig: true, ConfigPath: configPath, ConfigPathSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "--no-config") {
		t.Fatalf("--no-config 与 --config 冲突应报错，实际：%v", err)
	}
	if _, err := Resolve(Overrides{NoConfig: true, Connection: "bad", ConnectionSet: true}, nil, nil); err == nil || !strings.Contains(err.Error(), "--no-config") {
		t.Fatalf("--no-config 与 --connection 冲突应报错，实际：%v", err)
	}
}

func TestCLIDriverSelectionAndAdHocConnection(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
default_connection: dev
connections:
  dev:
    driver: postgres
    host: config-host
    port: 5433
    user: config-user
    password: config-pass
    database: config-db
    connect_timeout: 20s
    tls:
      mode: verify-full
      ca_file: /config/ca.pem
`)
	// 显式驱动的驱动与默认连接不同，使用临时连接且不继承连接字段。
	got, err := Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		Driver: "sqlite", DriverSet: true,
		Path: ":memory:", PathSet: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("驱动不同的命令行连接应成功：%v", err)
	}
	if got.Driver != DriverSQLite || got.Path != ":memory:" || got.ConnectionName != "" {
		t.Fatalf("应使用临时 SQLite 连接：%+v", got)
	}
	if got.Host != "" || got.Port != 0 || got.TLS.Mode != "" || got.ConnectTimeout != DefaultConnectTimeout {
		t.Fatalf("临时连接不应继承原连接字段：%+v", got)
	}

	// 驱动相同的显式驱动仍可局部覆盖并继承其他字段。
	got, err = Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		Driver: "postgres", DriverSet: true,
		Host: "cli-host", HostSet: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("同驱动覆盖应成功：%v", err)
	}
	if got.ConnectionName != "dev" || got.Host != "cli-host" || got.User != "config-user" || got.Password != "config-pass" || got.Database != "config-db" {
		t.Fatalf("同驱动合并结果不符合预期：%+v", got)
	}

	// 显式选择连接时驱动冲突应报错。
	if _, err := Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		Connection: "dev", ConnectionSet: true,
		Driver: "sqlite", DriverSet: true,
		Path: ":memory:", PathSet: true,
	}, nil, nil); err == nil || !strings.Contains(err.Error(), "冲突") || !strings.Contains(err.Error(), "--no-config") {
		t.Fatalf("显式连接驱动冲突应报错，实际：%v", err)
	}

	// 默认连接缺失或多个连接无默认选择时，显式驱动仍可创建临时连接。
	badDefault := writeConfig(t, filepath.Join(t.TempDir(), "bad-default.yaml"), "default_connection: missing\nconnections:\n  one:\n    driver: sqlite\n    path: ./one.db\n")
	for _, cfg := range []string{badDefault, path} {
		got, err := Resolve(Overrides{
			ConfigPath: cfg, ConfigPathSet: true,
			Driver: "sqlite", DriverSet: true,
			Path: ":memory:", PathSet: true,
		}, nil, nil)
		if err != nil || got.Driver != DriverSQLite || got.Path != ":memory:" {
			t.Fatalf("配置 %s 下应回退为临时连接：settings=%+v err=%v", cfg, got, err)
		}
	}
	multiple := writeConfig(t, filepath.Join(t.TempDir(), "multiple.yaml"), "connections:\n  one:\n    driver: sqlite\n    path: ./one.db\n  two:\n    driver: sqlite\n    path: ./two.db\n")
	got, err = Resolve(Overrides{
		ConfigPath: multiple, ConfigPathSet: true,
		Driver: "sqlite", DriverSet: true,
		Path: ":memory:", PathSet: true,
	}, nil, nil)
	if err != nil || got.Path != ":memory:" || got.ConnectionName != "" {
		t.Fatalf("多连接无默认值时应使用临时连接：settings=%+v err=%v", got, err)
	}
	// 默认连接为 SQLite 时显式切到网络驱动，不应继承 path。
	_, err = Resolve(Overrides{
		ConfigPath: multiple, ConfigPathSet: true,
		Connection: "one", ConnectionSet: true,
		Driver: "postgres", DriverSet: true,
		User: "u", UserSet: true,
		Database: "d", DatabaseSet: true,
	}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatalf("SQLite 连接与 postgres 驱动应报冲突，实际：%v", err)
	}
}

func TestCLIExplicitEmptyValuesClearInheritedFields(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, filepath.Join(t.TempDir(), "sql-x.yaml"), `
connections:
  dev:
    driver: postgres
    host: config-host
    port: 5433
    user: config-user
    password: config-pass
    database: config-db
    connect_timeout: 20s
    tls:
      mode: verify-full
      ca_file: /config/ca.pem
`)
	got, err := Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		Host: "", HostSet: true,
		Port: 0, PortSet: true,
		Password: "", PasswordSet: true,
		ConnectTimeout: 0, TimeoutSet: true,
		TLSMode: "", TLSModeSet: true,
		TLSCAFile: "", TLSCAFileSet: true,
		Path: "", PathSet: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("清除继承字段失败：%v", err)
	}
	if got.Host != DefaultHost || got.Port != 5432 || got.Password != "" || got.ConnectTimeout != DefaultConnectTimeout {
		t.Fatalf("清除后的默认值不符合预期：%+v", got)
	}
	if got.User != "config-user" || got.Database != "config-db" {
		t.Fatalf("未清除的字段应保持继承：%+v", got)
	}
	if got.TLS.Mode != TLSPrefer || got.TLS.CAFile != "" {
		t.Fatalf("TLS 字段应清除并回到默认模式：%+v", got.TLS)
	}

	// 必填字段被清空后按缺少必填项报错。
	if _, err := Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		User: "", UserSet: true,
	}, nil, nil); err == nil || !strings.Contains(err.Error(), "缺少必填项 user") {
		t.Fatalf("清空 user 应报缺少必填项，实际：%v", err)
	}
	if _, err := Resolve(Overrides{
		ConfigPath: path, ConfigPathSet: true,
		Database: "", DatabaseSet: true,
	}, nil, nil); err == nil || !strings.Contains(err.Error(), "缺少必填项 database") {
		t.Fatalf("清空 database 应报缺少必填项，实际：%v", err)
	}

	// SQLite 配置中的非法字段也可以通过命令行显式清空。
	sqliteWithHost := writeConfig(t, filepath.Join(t.TempDir(), "sqlite-host.yaml"), "connections:\n  dev:\n    driver: sqlite\n    path: ./app.db\n    host: localhost\n")
	got, err = Resolve(Overrides{
		ConfigPath: sqliteWithHost, ConfigPathSet: true,
		Host: "", HostSet: true,
	}, nil, nil)
	if err != nil || got.Driver != DriverSQLite || got.Path != "./app.db" {
		t.Fatalf("命令行清空 sqlite 的 host 应成功：settings=%+v err=%v", got, err)
	}
	if _, err := Resolve(Overrides{
		ConfigPath: sqliteWithHost, ConfigPathSet: true,
		Host: "", HostSet: true,
		Path: "", PathSet: true,
	}, nil, nil); err == nil || !strings.Contains(err.Error(), "缺少必填项 path") {
		t.Fatalf("清空 sqlite path 应报缺少必填项，实际：%v", err)
	}
}
