package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sql-x/internal/config"
)

// runSQLSetup 用非交互模式准备测试数据库，失败时直接终止当前测试。
func runSQLSetup(t *testing.T, args []string, sqlText string) {
	t.Helper()
	got := runTest(t, append([]string{"--allow-write", "-e", sqlText}, args...), "", nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("准备测试数据库失败：code=%d stderr=%q", got.code, got.stderr)
	}
}

func prepareSQLiteDatabase(t *testing.T, path string, statements ...string) {
	t.Helper()
	createDatabaseFile(t, path)
	for _, statement := range statements {
		runSQLSetup(t, []string{"--driver", "sqlite", "--path", path}, statement)
	}
}

func TestInteractiveMetaSQLiteCatalogAndFormat(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "app.db")
	prepareSQLiteDatabase(t, dbPath,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT 'x', email TEXT UNIQUE)`,
		`CREATE TABLE logs (id INTEGER)`,
		`CREATE INDEX idx_users_name ON users(name)`,
		`CREATE VIEW user_names AS SELECT name FROM users`,
	)

	input := "\\tables\n" +
		"\\views\n" +
		"\\schemas\n" +
		"\\databases\n" +
		"\\describe users\n" +
		"\\describe user_names\n" +
		"\\indexes users\n" +
		"\\indexes\n" +
		"\\format json\n" +
		"\\tables user*\n" +
		"\\format\n" +
		"\\format yaml\n" +
		"\\tables\n" +
		"\\describe missing\n" +
		"SELECT 7 AS still_alive;\n"
	got := runTest(t, []string{
		"-i", "--format", "csv", "--driver", "sqlite", "--path", dbPath,
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("交互模式退出码 = %d，stderr=%q", got.code, got.stderr)
	}

	for _, want := range []string{
		"schema,name\nmain,logs\nmain,users\n",
		"schema,name\nmain,user_names\n",
		"name,owner\nmain,\n",
		"name,current\nmain,true\n",
		"position,column,type,nullable,default,primary_key\n1,id,INTEGER,true,,true\n2,name,TEXT,false,'x',false\n3,email,TEXT,true,,false\n",
		"position,column,type,nullable,default,primary_key\n1,name,TEXT,true,,false\n",
		"schema,table,name,unique,primary,columns\nmain,users,idx_users_name,false,false,name\nmain,users,sqlite_autoindex_users_1,true,false,email\n",
		`[{"schema":"main","name":"users"}]`,
		`"still_alive"`,
	} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("stdout 缺少片段 %q：\n%s", want, got.stdout)
		}
	}
	for _, want := range []string{
		"输出格式已切换为 json",
		"当前输出格式：json",
		"未知的输出格式",
		"未找到匹配的表或视图：missing",
	} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr 缺少 %q：\n%s", want, got.stderr)
		}
	}
}

func TestSwitchTargetMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		settings *config.Settings
		want     string
	}{
		{
			name:     "PostgreSQL 使用数据库名",
			settings: &config.Settings{Driver: config.DriverPostgres, Host: "127.0.0.1", Port: 55432, Database: "appdb"},
			want:     "已切换到数据库 appdb",
		},
		{
			name:     "SQLite 使用文件路径",
			settings: &config.Settings{Driver: config.DriverSQLite, Path: "./app.db"},
			want:     "已切换到文件 ./app.db",
		},
		{
			name:     "Oracle 使用服务名",
			settings: &config.Settings{Driver: config.DriverOracle, Database: "FREEPDB1"},
			want:     "已切换到服务 FREEPDB1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := switchTargetMessage(tt.settings)
			if got != tt.want {
				t.Fatalf("switchTargetMessage() = %q，期望 %q", got, tt.want)
			}
			if strings.Contains(got, "://") {
				t.Fatalf("切换提示不应包含连接串：%q", got)
			}
		})
	}
}

func TestInteractiveMetaUseReconnectAndRollback(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbA := filepath.Join(dir, "a.db")
	dbB := filepath.Join(dir, "b.db")
	missing := filepath.Join(dir, "missing.db")
	prepareSQLiteDatabase(t, dbA, `CREATE TABLE alpha (id INTEGER)`)
	prepareSQLiteDatabase(t, dbB, `CREATE TABLE beta (id INTEGER)`)

	input := "\\tables\n" +
		"\\use \"" + dbB + "\"\n" +
		"\\tables\n" +
		"DELETE FROM beta;\n" +
		"\\use \"" + missing + "\"\n" +
		"\\tables\n" +
		"\\conninfo\n" +
		"\\use :memory:\n" +
		"\\tables\n"
	got := runTest(t, []string{
		"-i", "--format", "csv", "--driver", "sqlite", "--path", dbA,
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("交互模式退出码 = %d，stderr=%q", got.code, got.stderr)
	}

	alphaAt := strings.Index(got.stdout, "main,alpha")
	betaAt := strings.Index(got.stdout, "main,beta")
	if alphaAt < 0 || betaAt < 0 || alphaAt >= betaAt {
		t.Fatalf("切换前后的表列表不符合预期：%q", got.stdout)
	}
	if strings.Count(got.stdout, "main,beta") != 2 {
		t.Fatalf("切换成功及后续失败后都应保留 beta 数据库：%q", got.stdout)
	}
	if strings.Contains(got.stdout, "main,missing") {
		t.Fatalf("不存在的文件不应被打开：%q", got.stdout)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("\\use 不应创建不存在的 SQLite 文件，stat 错误：%v", err)
	}
	for _, want := range []string{"已切换到文件 " + dbB, "文件：" + dbB, "连接 sqlite:" + missing} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr 缺少 %q：\n%s", want, got.stderr)
		}
	}
	if !strings.Contains(got.stderr, "--allow-write") {
		t.Errorf("切换数据库后应保持只读限制：%q", got.stderr)
	}
}

func TestInteractiveMetaConnectionsAndConnect(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbA := filepath.Join(dir, "a.db")
	dbB := filepath.Join(dir, "b.db")
	prepareSQLiteDatabase(t, dbA, `CREATE TABLE alpha_table (id INTEGER)`)
	prepareSQLiteDatabase(t, dbB, `CREATE TABLE beta_table (id INTEGER)`)
	configPath := filepath.Join(dir, "sql-x.yaml")
	configData := `default_connection: alpha
connections:
  alpha:
    driver: sqlite
    path: ` + dbA + `
  beta:
    driver: sqlite
    path: ` + dbB + `
  broken:
    driver: mysql
    host: 127.0.0.1
    port: 3306
    user: app
`
	if err := os.WriteFile(configPath, []byte(configData), 0o600); err != nil {
		t.Fatalf("写入测试配置失败：%v", err)
	}

	input := "\\connections\n" +
		"\\tables\n" +
		"\\connect beta\n" +
		"\\conninfo\n" +
		"\\tables\n" +
		"\\connect missing\n" +
		"\\tables\n" +
		"\\connect alpha\n" +
		"\\tables\n" +
		"\\connections\n"
	got := runTest(t, []string{
		"-i", "--config", configPath, "--connection", "alpha", "--format", "csv",
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("交互模式退出码 = %d，stderr=%q", got.code, got.stderr)
	}
	for _, want := range []string{
		"name,current,target\nalpha,true,sqlite:" + dbA + "\nbeta,false,sqlite:" + dbB + "\nbroken,false,（配置无效）\n",
		"main,alpha_table",
		"main,beta_table",
		"连接名：beta\n",
		"文件：" + dbB,
		"已切换到连接 beta",
		"已切换到连接 alpha",
		"name,current,target\nalpha,true,",
	} {
		if !strings.Contains(got.stdout+got.stderr, want) {
			t.Errorf("输出缺少片段 %q：\nstdout=%s\nstderr=%s", want, got.stdout, got.stderr)
		}
	}
	if strings.Contains(got.stderr, "已切换到连接 beta（") || strings.Contains(got.stderr, "已切换到连接 alpha（") {
		t.Errorf("切换连接提示不应附带连接串：%q", got.stderr)
	}
	if !strings.Contains(got.stderr, `未找到连接 "missing"`) {
		t.Errorf("切换到不存在的连接应报错：%q", got.stderr)
	}
	if strings.Count(got.stdout, "main,beta_table") != 2 {
		t.Errorf("连接失败前后都应保留 beta 数据库：%q", got.stdout)
	}
}

func TestInteractiveMetaWithoutConfigFile(t *testing.T) {
	t.Parallel()

	got := runTest(t, []string{
		"-i", "--format", "csv", "--driver", "sqlite", "--path", ":memory:",
	}, "\\connections\n\\connect other\nSELECT 1 AS ok;\n", nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("无配置文件时交互会话应继续运行：%+v", got)
	}
	if !strings.Contains(got.stdout, "name,current,target\n") || !strings.Contains(got.stdout, "ok\n1\n") {
		t.Fatalf("无配置文件时连接列表应为空且后续 SQL 应执行：%q", got.stdout)
	}
	if !strings.Contains(got.stderr, "未加载配置文件") {
		t.Errorf("\\connect 在无配置文件时应给出明确提示：%q", got.stderr)
	}
}

func TestInteractiveLegacyCommandsAreNotAliases(t *testing.T) {
	t.Parallel()

	input := "\\q\n" +
		"\\help describe\n" +
		"SELECT 1 AS n;\n"
	got := runTest(t, []string{
		"-i", "--driver", "sqlite", "--path", ":memory:",
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("旧命令提示后应继续运行：%+v", got)
	}
	if !strings.Contains(got.stdout, "| n |") || !strings.Contains(got.stdout, "| 1 |") {
		t.Fatalf(`\q 不应再退出交互模式：%q`, got.stdout)
	}
	for _, want := range []string{`未知元命令 \q`, `\quit`, `\describe [schema.]表`, "表名必填"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr 缺少 %q：%q", want, got.stderr)
		}
	}
}
