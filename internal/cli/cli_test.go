package cli

import (
	"errors"
	"flag"
	"strings"
	"testing"
	"time"
)

func TestParseDefaultsAndSQLSource(t *testing.T) {
	t.Parallel()

	opts, err := Parse([]string{"query.sql"})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if !opts.HasSQLFile || opts.SQLFile != "query.sql" || opts.ExecuteSet {
		t.Fatalf("SQL 文件参数解析不符合预期：%+v", opts)
	}
	if opts.AllowWrite || opts.Interactive || opts.ConfigPathSet || opts.ConnectionSet || opts.DriverSet || opts.FormatSet || opts.OutputSet || opts.NoHeader || opts.MaxRowsSet || opts.InsertTableSet || opts.InsertBatchSet {
		t.Fatalf("默认选项不应被标记为已设置：%+v", opts)
	}
	if opts.InsertBatch != 1 {
		t.Fatalf("--insert-batch 默认值应为 1：%+v", opts)
	}

	opts, err = Parse([]string{"-e", "SELECT 1"})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if opts.HasSQLFile || !opts.ExecuteSet || opts.Execute != "SELECT 1" {
		t.Fatalf("-e 参数解析不符合预期：%+v", opts)
	}

	opts, err = Parse([]string{"--execute=-- 注释开头\nSELECT 1"})
	if err != nil {
		t.Fatalf("--execute= 形式应支持以 -- 开头的 SQL：%v", err)
	}
	if !opts.ExecuteSet || opts.Execute != "-- 注释开头\nSELECT 1" {
		t.Fatalf("--execute= 参数解析不符合预期：%+v", opts)
	}

	opts, err = Parse([]string{"-"})
	if err != nil {
		t.Fatalf("标准输入占位符 - 应被接受：%v", err)
	}
	if !opts.HasSQLFile || opts.SQLFile != "-" {
		t.Fatalf("标准输入占位符解析不符合预期：%+v", opts)
	}

	opts, err = Parse([]string{"--", "-weird.sql"})
	if err != nil || !opts.HasSQLFile || opts.SQLFile != "-weird.sql" {
		t.Fatalf("-- 后的文件参数应原样解析：opts=%+v err=%v", opts, err)
	}

	// 位置参数之后的选项仍然按 GNU 风格解析。
	opts, err = Parse([]string{"query.sql", "--driver", "sqlite", "--path", "./app.db", "--format", "json"})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if opts.Driver != "sqlite" || !opts.DriverSet || opts.Path != "./app.db" || opts.Format != "json" {
		t.Fatalf("位置参数后的选项解析不符合预期：%+v", opts)
	}

	for _, args := range [][]string{{"-i"}, {"--interactive"}} {
		opts, err = Parse(args)
		if err != nil {
			t.Fatalf("Parse(%v) 返回错误：%v", args, err)
		}
		if !opts.Interactive || opts.HasSQLFile || opts.ExecuteSet {
			t.Fatalf("交互模式参数解析不符合预期：%+v", opts)
		}
	}

	// 交互模式也可以与连接选项组合使用。
	opts, err = Parse([]string{"-i", "--connection", "prod", "--format", "csv"})
	if err != nil || !opts.Interactive || !opts.ConnectionSet || !opts.FormatSet {
		t.Fatalf("交互模式组合选项解析不符合预期：opts=%+v err=%v", opts, err)
	}

	opts, err = Parse([]string{"-e", "SELECT 1", "--max-rows", "10"})
	if err != nil || !opts.MaxRowsSet || opts.MaxRows != 10 {
		t.Fatalf("--max-rows 解析不符合预期：opts=%+v err=%v", opts, err)
	}

	opts, err = Parse([]string{
		"-e", "SELECT 1", "--format", "insert",
		"--insert-table", "public.users", "--insert-batch", "5",
	})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if !opts.FormatSet || opts.Format != "insert" ||
		!opts.InsertTableSet || opts.InsertTable != "public.users" ||
		!opts.InsertBatchSet || opts.InsertBatch != 5 {
		t.Fatalf("insert 选项解析不符合预期：%+v", opts)
	}
}

func TestParseNoSQLSourceIsDeferredToApp(t *testing.T) {
	t.Parallel()

	// Parse 不要求必须提供 SQL 输入，由 app 根据 stdin 是否为终端决定交互模式
	// 或用法错误。
	opts, err := Parse(nil)
	if err != nil {
		t.Fatalf("无 SQL 输入时 Parse 不应报错：%v", err)
	}
	if opts.HasSQLFile || opts.ExecuteSet || opts.Interactive {
		t.Fatalf("无 SQL 输入时不应标记任何输入来源：%+v", opts)
	}
}

func TestParseParams(t *testing.T) {
	t.Parallel()

	opts, err := Parse([]string{
		"-e", "SELECT 1",
		"--param", "id=1",
		"--param", "name=O'Brien=Jr",
		"--param=list=a,b",
		"--param", "empty=",
	})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	want := map[string]string{"id": "1", "name": "O'Brien=Jr", "list": "a,b", "empty": ""}
	if len(opts.Params) != len(want) {
		t.Fatalf("参数数量不符合预期：%+v", opts.Params)
	}
	for name, value := range want {
		if got, ok := opts.Params[name]; !ok || got != value {
			t.Fatalf("参数 %q = %q（存在=%v），期望 %q", name, got, ok, value)
		}
	}

	opts, err = Parse([]string{"-e", "SELECT 1"})
	if err != nil || len(opts.Params) != 0 {
		t.Fatalf("未传 --param 时 Params 应为空：opts=%+v err=%v", opts, err)
	}
}

func TestParseParamErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		args     []string
		contains string
	}{
		{"缺少等号", []string{"-e", "SELECT 1", "--param", "id"}, "--param 的值格式无效"},
		{"空参数名", []string{"-e", "SELECT 1", "--param", "=1"}, "--param 的值格式无效"},
		{"参数名以数字开头", []string{"-e", "SELECT 1", "--param", "1id=1"}, "--param 的参数名无效"},
		{"参数名含连字符", []string{"-e", "SELECT 1", "--param", "user-id=1"}, "--param 的参数名无效"},
		{"参数名含空格", []string{"-e", "SELECT 1", "--param", "user id=1"}, "--param 的参数名无效"},
		{"重复参数名", []string{"-e", "SELECT 1", "--param", "id=1", "--param", "id=2"}, "--param 重复指定了参数"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.contains) {
				t.Fatalf("错误信息应包含 %q，实际：%v", tt.contains, err)
			}
		})
	}
}

func TestParseSQLSourceConflicts(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		args     []string
		contains string
	}{
		{"文件和执行参数同时提供", []string{"query.sql", "-e", "SELECT 1"}, "只能提供一个"},
		{"执行参数在前文件在后", []string{"-e", "SELECT 1", "query.sql"}, "只能提供一个"},
		{"文件和交互模式同时提供", []string{"query.sql", "-i"}, "--interactive 不能"},
		{"执行参数和交互模式同时提供", []string{"-e", "SELECT 1", "-i"}, "--interactive 不能"},
		{"多个 SQL 文件", []string{"a.sql", "b.sql"}, "只能提供一个 SQL 文件"},
		{"空执行参数也属于已提供", []string{"-e", ""}, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts, err := Parse(tt.args)
			if tt.contains == "" {
				if err != nil {
					t.Fatalf("不应报错：%v", err)
				}
				if !opts.ExecuteSet || opts.Execute != "" {
					t.Fatalf("-e 空字符串应被记录为已提供：%+v", opts)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.contains) {
				t.Fatalf("错误信息应包含 %q，实际：%v", tt.contains, err)
			}
		})
	}
}

func TestParseAllConnectionOverrides(t *testing.T) {
	t.Parallel()

	args := []string{
		"query.sql",
		"--allow-write",
		"-c", "config.yaml",
		"-n", "prod",
		"-t", "postgres",
		"-H", "db.local",
		"-P", "5433",
		"-u", "app",
		"-p", "secret",
		"-d", "appdb",
		"--tls-mode", "verify-full",
		"--tls-ca", "/etc/ssl/ca.pem",
		"--connect-timeout", "15s",
		"-f", "jsonl",
		"-o", "result.jsonl",
		"--no-header",
	}
	opts, err := Parse(args)
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if !opts.AllowWrite || opts.ConfigPath != "config.yaml" || !opts.ConfigPathSet ||
		opts.Connection != "prod" || !opts.ConnectionSet ||
		opts.Driver != "postgres" || !opts.DriverSet ||
		opts.Host != "db.local" || !opts.HostSet ||
		opts.Port != 5433 || !opts.PortSet ||
		opts.User != "app" || !opts.UserSet ||
		opts.Password != "secret" || !opts.PasswordSet ||
		opts.Database != "appdb" || !opts.DatabaseSet ||
		opts.TLSMode != "verify-full" || !opts.TLSModeSet ||
		opts.TLSCAFile != "/etc/ssl/ca.pem" || !opts.TLSCAFileSet ||
		opts.ConnectTimeout != 15*time.Second || !opts.TimeoutSet ||
		opts.Format != "jsonl" || !opts.FormatSet ||
		opts.Output != "result.jsonl" || !opts.OutputSet ||
		!opts.NoHeader {
		t.Fatalf("完整选项解析不符合预期：%+v", opts)
	}

	overrides := opts.Overrides()
	if overrides.Host != "db.local" || !overrides.HostSet || overrides.Password != "secret" || !overrides.PasswordSet ||
		overrides.ConnectTimeout != 15*time.Second || !overrides.TimeoutSet || overrides.Connection != "prod" || !overrides.ConnectionSet {
		t.Fatalf("Overrides() 转换不符合预期：%+v", overrides)
	}

	// 显式传入零值/空值也应被标记为已设置。
	opts, err = Parse([]string{"-e", "SELECT 1", "-p", "", "--path", "", "--tls-ca", ""})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if !opts.PasswordSet || opts.Password != "" || !opts.PathSet || opts.Path != "" || !opts.TLSCAFileSet || opts.TLSCAFile != "" {
		t.Fatalf("显式空值应保留 Set 标记：%+v", opts)
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		args     []string
		contains string
	}{
		{"未知长选项", []string{"-e", "SELECT 1", "--unknown"}, "unknown flag"},
		{"端口不是整数", []string{"-e", "SELECT 1", "--port", "abc"}, "invalid argument"},
		{"超时缺少单位", []string{"-e", "SELECT 1", "--connect-timeout", "15"}, "--connect-timeout"},
		{"超时格式错误", []string{"-e", "SELECT 1", "--connect-timeout=abc"}, "--connect-timeout"},
		{"空超时", []string{"-e", "SELECT 1", "--connect-timeout="}, "--connect-timeout"},
		{"超时小于下限", []string{"-e", "SELECT 1", "--connect-timeout", "500ms"}, "连接超时必须在"},
		{"超时大于上限", []string{"-e", "SELECT 1", "--connect-timeout", "2h"}, "连接超时必须在"},
		{"超时为负值", []string{"-e", "SELECT 1", "--connect-timeout", "-1s"}, "连接超时必须在"},
		{"未知驱动", []string{"-e", "SELECT 1", "--driver", "nope"}, "--driver 的值无效"},
		{"端口大于 65535", []string{"-e", "SELECT 1", "--driver", "postgres", "--port", "70000"}, "--port 的值无效"},
		{"端口为负数", []string{"-e", "SELECT 1", "--driver", "postgres", "--port", "-1"}, "--port 的值无效"},
		{"未知 TLS 模式", []string{"-e", "SELECT 1", "--driver", "postgres", "--tls-mode", "sometimes"}, "--tls-mode 的值无效"},
		{"config 缺少 connection", []string{"-e", "SELECT 1", "--config", "x.yaml"}, "--config 只能与 --connection 同时使用"},
		{"max-rows 为 0", []string{"-e", "SELECT 1", "--max-rows", "0"}, "--max-rows"},
		{"max-rows 为负数", []string{"-e", "SELECT 1", "--max-rows", "-1"}, "--max-rows"},
		{"max-rows 不是整数", []string{"-e", "SELECT 1", "--max-rows", "abc"}, "invalid argument"},
		{"insert-batch 为 0", []string{"-e", "SELECT 1", "--insert-batch", "0"}, "--insert-batch"},
		{"insert-batch 为负数", []string{"-e", "SELECT 1", "--insert-batch", "-2"}, "--insert-batch"},
		{"insert-batch 不是整数", []string{"-e", "SELECT 1", "--insert-batch", "abc"}, "invalid argument"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.contains) {
				t.Fatalf("错误信息应包含 %q，实际：%v", tt.contains, err)
			}
		})
	}
}

func TestParseAcceptsDriverAliasesAndClearValues(t *testing.T) {
	t.Parallel()

	for _, driver := range []string{"postgres", "postgresql", "pg", "pgsql", "mysql", "mariadb", "maria-db", "sqlite", "sqlite3", "sqlserver", "mssql", "sql-server", "azuresql", "azure-sql", "oracle", "oracledb", "oracle-db", "ora"} {
		if _, err := Parse([]string{"-e", "SELECT 1", "--driver", driver}); err != nil {
			t.Errorf("--driver %q 应被接受：%v", driver, err)
		}
	}
	for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"} {
		if _, err := Parse([]string{"-e", "SELECT 1", "--driver", "postgres", "--tls-mode", mode}); err != nil {
			t.Errorf("--tls-mode %q 应被接受：%v", mode, err)
		}
	}

	// 空 TLS 模式、端口 0 和超时 0 用于清除从配置继承的值，不能被当作非法值。
	opts, err := Parse([]string{
		"-e", "SELECT 1", "--driver", "postgres",
		"--port", "0", "--tls-mode", "", "--connect-timeout", "0",
	})
	if err != nil {
		t.Fatalf("清除继承值的选项应被接受：%v", err)
	}
	if !opts.PortSet || opts.Port != 0 || !opts.TLSModeSet || opts.TLSMode != "" || !opts.TimeoutSet || opts.ConnectTimeout != 0 {
		t.Fatalf("清除继承值的选项解析不符合预期：%+v", opts)
	}

	// 范围边界值应被接受。
	for _, args := range [][]string{
		{"-e", "SELECT 1", "--driver", "postgres", "--port", "1"},
		{"-e", "SELECT 1", "--driver", "postgres", "--port", "65535"},
		{"-e", "SELECT 1", "--driver", "postgres", "--connect-timeout", "1s"},
		{"-e", "SELECT 1", "--driver", "postgres", "--connect-timeout", "1h"},
	} {
		if _, err := Parse(args); err != nil {
			t.Errorf("参数 %v 应被接受：%v", args, err)
		}
	}
}

func TestHelpAndVersion(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--help"}, {"-h"}, {"--version"}} {
		opts, err := Parse(args)
		if err != nil {
			t.Fatalf("Parse(%v) 返回错误：%v", args, err)
		}
		if !opts.Help && !opts.Version {
			t.Fatalf("Parse(%v) 应标记帮助或版本：%+v", args, opts)
		}
		if opts.HasSQLFile || opts.ExecuteSet {
			t.Fatalf("帮助或版本模式不应要求 SQL 输入：%+v", opts)
		}
	}

	help := HelpText()
	for _, flagName := range []string{
		"--execute", "--interactive", "--allow-write", "--param", "--config", "--connection", "--driver", "--host", "--port",
		"--user", "--password", "--database", "--path", "--tls-mode", "--tls-ca", "--connect-timeout",
		"--format", "--output", "--no-header", "--max-rows", "--insert-table", "--insert-batch",
		"--help", "--version", "SQL_X_CONFIG",
	} {
		if !strings.Contains(help, flagName) {
			t.Errorf("帮助文本缺少 %s", flagName)
		}
	}
	for _, want := range []string{"交互模式", `\quit`, `\tables`, "~/.sql-x_history", "不支持 --output", "参数替换", "${NAME}", "INSERT 输出", "NO_BACKSLASH_ESCAPES"} {
		if !strings.Contains(help, want) {
			t.Errorf("帮助文本缺少交互模式说明 %q", want)
		}
	}
}

func TestNoUnexpectedPflagErrorWrapping(t *testing.T) {
	t.Parallel()

	_, err := Parse([]string{"-e", "SELECT 1", "--unknown"})
	if err == nil {
		t.Fatal("未知选项应报错")
	}
	// pflag 返回的错误必须被包装为中文上下文，而不是直接暴露给用户。
	if !strings.Contains(err.Error(), "解析命令行参数失败") {
		t.Fatalf("错误应包含解析上下文：%v", err)
	}
	if errors.Is(err, flag.ErrHelp) {
		t.Fatal("自定义 --help 不应返回 flag.ErrHelp")
	}
}
