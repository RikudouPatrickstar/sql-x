package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	modernsqlite "modernc.org/sqlite"

	"sql-x/internal/config"
	"sql-x/internal/db"
	"sql-x/internal/output"
)

type cliResult struct {
	code   int
	stdout string
	stderr string
}

func runTest(t *testing.T, args []string, stdin string, env map[string]string, candidates []string) cliResult {
	t.Helper()
	return runTestWithTTY(t, true, args, stdin, env, candidates)
}

func runTestWithTTY(t *testing.T, stdoutTTY bool, args []string, stdin string, env map[string]string, candidates []string) cliResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	getter := func(key string) string { return env[key] }
	code := run(context.Background(), args, strings.NewReader(stdin), &stdout, &stderr, "1.2.3", getter, candidates, stdoutTTY)
	return cliResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func createDatabaseFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("创建测试数据库文件失败：%v", err)
	}
}

func TestHelpVersionAndUsageErrors(t *testing.T) {
	t.Parallel()

	help := runTest(t, []string{"--help"}, "", nil, nil)
	if help.code != ExitSuccess || !strings.Contains(help.stdout, "sql-x 对数据库执行") || !strings.Contains(help.stdout, "--connection") {
		t.Fatalf("--help 输出不符合预期：%+v", help)
	}
	if help.stderr != "" {
		t.Fatalf("--help 不应写 stderr：%q", help.stderr)
	}

	version := runTest(t, []string{"--version"}, "", nil, nil)
	if version.code != ExitSuccess || version.stdout != "sql-x version 1.2.3\n" || version.stderr != "" {
		t.Fatalf("--version 输出不符合预期：%+v", version)
	}

	usageCases := []struct {
		args     []string
		contains string
	}{
		{nil, "必须提供一个 SQL 文件"},
		{[]string{"a.sql", "-e", "SELECT 1"}, "只能提供一个"},
		{[]string{"-e", "SELECT 1", "--format", "yaml"}, "--format"},
		{[]string{"-e", "SELECT 1", "--driver", "sqlite", "--path", "./x.db", "--no-header"}, "--no-header"},
		{[]string{"-e", "SELECT 1", "--unknown"}, "解析命令行参数失败"},
		{[]string{"-e", "SELECT 1"}, "必须指定数据库连接"},
		{[]string{"-e", "SELECT 1", "--config", "x.yaml"}, "--config 只能与 --connection 同时使用"},
		{[]string{"-e", "SELECT 1", "--driver", "nope"}, "--driver 的值无效"},
		{[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--port", "70000"}, "--port 的值无效"},
		{[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--tls-mode", "sometimes"}, "--tls-mode 的值无效"},
		{[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--connect-timeout", "500ms"}, "--connect-timeout 的值无效"},
		{[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--connect-timeout", "2h"}, "--connect-timeout 的值无效"},
	}
	for _, tt := range usageCases {
		got := runTest(t, tt.args, "", nil, nil)
		if got.code != ExitUsage {
			t.Errorf("参数 %v 的退出码 = %d，期望 %d（stderr=%q）", tt.args, got.code, ExitUsage, got.stderr)
		}
		if got.stdout != "" || !strings.Contains(got.stderr, "错误：") || !strings.Contains(got.stderr, tt.contains) || !strings.Contains(got.stderr, "sql-x --help") {
			t.Errorf("参数 %v 的错误输出不符合预期：%+v", tt.args, got)
		}
	}
}

func TestCLIOptionValueErrorsAndConfigErrorsHaveDistinctExitCodes(t *testing.T) {
	t.Parallel()

	// 命令行取值非法返回退出码 2，stderr 包含错误文案和帮助提示。
	cliCases := []struct {
		args     []string
		contains []string
	}{
		{
			[]string{"-e", "SELECT 1", "--driver", "nope"},
			[]string{"--driver 的值无效", "未知的数据库驱动"},
		},
		{
			[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--port", "70000"},
			[]string{"--port 的值无效", "端口必须在 1 到 65535 之间"},
		},
		{
			[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--tls-mode", "sometimes"},
			[]string{"--tls-mode 的值无效", "未知的 TLS 模式"},
		},
		{
			[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--connect-timeout", "500ms"},
			[]string{"--connect-timeout 的值无效", "连接超时必须在"},
		},
		{
			[]string{"-e", "SELECT 1", "--driver", "postgres", "--user", "x", "--database", "x", "--connect-timeout", "2h"},
			[]string{"--connect-timeout 的值无效", "连接超时必须在"},
		},
	}
	for _, tt := range cliCases {
		got := runTest(t, tt.args, "", nil, nil)
		if got.code != ExitUsage || got.stdout != "" {
			t.Errorf("参数 %v 应返回用法错误：%+v", tt.args, got)
			continue
		}
		if !strings.HasPrefix(got.stderr, "错误：") || !strings.Contains(got.stderr, "使用 sql-x --help 查看用法。") {
			t.Errorf("参数 %v 的错误输出缺少前缀或帮助提示：%q", tt.args, got.stderr)
		}
		for _, want := range tt.contains {
			if !strings.Contains(got.stderr, want) {
				t.Errorf("参数 %v 的错误输出缺少 %q：%q", tt.args, want, got.stderr)
			}
		}
	}

	// TLS 模式取值合法但驱动不支持时仍属于配置或语义错误，返回退出码 1。
	semanticCases := []struct {
		args     []string
		contains string
	}{
		{
			[]string{"-e", "SELECT 1", "--driver", "sqlite", "--path", ":memory:", "--tls-mode", "disable"},
			"sqlite 不支持",
		},
		{
			[]string{"-e", "SELECT 1", "--driver", "sqlserver", "--user", "x", "--database", "x", "--tls-mode", "allow"},
			"不支持 tls.mode",
		},
	}
	for _, tt := range semanticCases {
		got := runTest(t, tt.args, "", nil, nil)
		if got.code != ExitFailure || got.stdout != "" || !strings.Contains(got.stderr, tt.contains) {
			t.Errorf("参数 %v 应返回运行时错误且包含 %q：%+v", tt.args, tt.contains, got)
		}
		if strings.Contains(got.stderr, "使用 sql-x --help 查看用法。") {
			t.Errorf("语义错误不应附带用法帮助提示：%q", got.stderr)
		}
	}

	// 配置文件中的非法值、缺失必填项仍返回退出码 1。
	dir := t.TempDir()
	configCases := []struct {
		name     string
		content  string
		contains string
	}{
		{
			"未知驱动",
			"connections:\n  dev:\n    driver: nope\n",
			"解析配置文件",
		},
		{
			"未知 TLS 模式",
			"connections:\n  dev:\n    driver: postgres\n    user: u\n    database: d\n    tls:\n      mode: sometimes\n",
			"解析配置文件",
		},
		{
			"端口超范围",
			"connections:\n  dev:\n    driver: postgres\n    user: u\n    database: d\n    port: 70000\n",
			"端口必须在 1 到 65535 之间",
		},
		{
			"超时超范围",
			"connections:\n  dev:\n    driver: postgres\n    user: u\n    database: d\n    connect_timeout: 2h\n",
			"连接超时必须在",
		},
		{
			"缺少必填项",
			"connections:\n  dev:\n    driver: postgres\n    database: d\n",
			"缺少必填项 user",
		},
	}
	for _, tt := range configCases {
		configPath := filepath.Join(dir, tt.name+".yaml")
		if err := os.WriteFile(configPath, []byte(tt.content), 0o600); err != nil {
			t.Fatal(err)
		}
		got := runTest(t, []string{"-e", "SELECT 1", "--config", configPath, "--connection", "dev"}, "", nil, nil)
		if got.code != ExitFailure || got.stdout != "" || !strings.Contains(got.stderr, tt.contains) {
			t.Errorf("配置 %s 应返回退出码 1 且包含 %q：%+v", tt.name, tt.contains, got)
		}
	}

	// 命令行传 0 清除从配置继承的端口和超时，仍保持文档语义。
	// 配置中的 70000 和 2h 本身非法，若未被清除会在 SQL 只读检查前报配置错误。
	clearConfig := filepath.Join(dir, "clear.yaml")
	if err := os.WriteFile(clearConfig, []byte("connections:\n  dev:\n    driver: postgres\n    host: 127.0.0.1\n    port: 70000\n    user: u\n    database: d\n    connect_timeout: 2h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleared := runTest(t, []string{
		"-e", "DELETE FROM t", "--config", clearConfig, "--connection", "dev",
		"--port", "0", "--connect-timeout", "0",
	}, "", nil, nil)
	if cleared.code != ExitFailure || !strings.Contains(cleared.stderr, "检测到写操作") {
		t.Fatalf("命令行传 0 应清除继承的非法端口和超时并继续执行检查：%+v", cleared)
	}
	if strings.Contains(cleared.stderr, "端口必须") || strings.Contains(cleared.stderr, "连接超时必须") {
		t.Fatalf("命令行传 0 后不应再报告继承值的范围错误：%q", cleared.stderr)
	}
}

func TestSQLiteEndToEnd(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	createDatabaseFile(t, dbPath)

	// 建表：写操作需要 --allow-write；没有结果集时 stdout 为空。
	create := runTest(t, []string{
		"-e", `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)`,
		"--allow-write", "--driver", "sqlite", "--path", dbPath,
	}, "", nil, nil)
	if create.code != ExitSuccess || create.stdout != "" || create.stderr != "执行成功\n" {
		t.Fatalf("建表结果不符合预期：%+v", create)
	}

	insert := runTest(t, []string{
		"-e", `INSERT INTO users (id, name) VALUES (1, 'Alice'), (2, '张三')`,
		"--allow-write", "--driver", "sqlite", "--path", dbPath,
	}, "", nil, nil)
	if insert.code != ExitSuccess || insert.stdout != "" || insert.stderr != "执行成功，影响 2 行\n" {
		t.Fatalf("插入结果不符合预期：%+v", insert)
	}

	// 文件输入 + 默认表格输出到 stdout，状态信息写入 stderr。
	queryPath := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(queryPath, []byte("SELECT id, name, NULL AS note, x'00ff' AS data FROM users ORDER BY id; -- 注释\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	table := runTest(t, []string{queryPath, "--driver", "sqlite", "--path", dbPath}, "", nil, nil)
	if table.code != ExitSuccess || table.stderr != "返回 2 行\n" {
		t.Fatalf("表格查询结果不符合预期：%+v", table)
	}
	for _, want := range []string{"| id | name  | note | data      |", "| 1  | Alice | NULL | <2 bytes> |", "| 2  | 张三  | NULL | <2 bytes> |"} {
		if !strings.Contains(table.stdout, want) {
			t.Errorf("表格输出缺少 %q：\n%s", want, table.stdout)
		}
	}

	// 标准输入输入。
	stdinQuery := runTest(t, []string{"-", "--driver", "sqlite", "--path", dbPath}, "SELECT COUNT(*) AS total FROM users", nil, nil)
	if stdinQuery.code != ExitSuccess || !strings.Contains(stdinQuery.stdout, "| total |") || !strings.Contains(stdinQuery.stdout, "| 2     |") || stdinQuery.stderr != "返回 1 行\n" {
		t.Fatalf("标准输入查询结果不符合预期：%+v", stdinQuery)
	}
}

func TestSQLiteParamSubstitution(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	createDatabaseFile(t, dbPath)
	baseArgs := []string{"--driver", "sqlite", "--path", dbPath}

	create := runTest(t, append([]string{
		"-e", "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)",
		"--allow-write",
	}, baseArgs...), "", nil, nil)
	if create.code != ExitSuccess {
		t.Fatalf("建表失败：%+v", create)
	}

	// 字符串内参数按 SQL 字面量转义，写操作仍需显式允许。
	insert := runTest(t, append([]string{
		"-e", "INSERT INTO users (id, name) VALUES (${id}, '${name}')",
		"--param", "id=1",
		"--param", "name=O'Brien",
		"--allow-write",
	}, baseArgs...), "", nil, nil)
	if insert.code != ExitSuccess || insert.stderr != "执行成功，影响 1 行\n" {
		t.Fatalf("带参数插入不符合预期：%+v", insert)
	}

	// SQL 文件输入。
	queryPath := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(queryPath, []byte("SELECT id, name FROM users WHERE id = ${id};"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileRun := runTest(t, append([]string{
		queryPath,
		"--param", "id=1",
		"--format", "csv",
	}, baseArgs...), "", nil, nil)
	if fileRun.code != ExitSuccess || fileRun.stdout != "id,name\n1,O'Brien\n" || fileRun.stderr != "返回 1 行\n" {
		t.Fatalf("文件参数替换结果不符合预期：%+v", fileRun)
	}

	// 标准输入。
	stdinRun := runTest(t, append([]string{
		"-",
		"--param", "name=O'Brien",
		"--format", "csv",
	}, baseArgs...), "SELECT id, name FROM users WHERE name = '${name}'", nil, nil)
	if stdinRun.code != ExitSuccess || stdinRun.stdout != "id,name\n1,O'Brien\n" {
		t.Fatalf("标准输入参数替换结果不符合预期：%+v", stdinRun)
	}

	// 缺少参数。
	missing := runTest(t, append([]string{
		"-e", "SELECT * FROM users WHERE id = ${id}",
	}, baseArgs...), "", nil, nil)
	if missing.code != ExitFailure || !strings.Contains(missing.stderr, "参数替换失败") ||
		!strings.Contains(missing.stderr, "${id}") || !strings.Contains(missing.stderr, "--param id=<值>") {
		t.Fatalf("缺少参数错误输出不符合预期：%+v", missing)
	}

	// 未使用参数。
	unused := runTest(t, append([]string{
		"-e", "SELECT 1",
		"--param", "x=1",
	}, baseArgs...), "", nil, nil)
	if unused.code != ExitFailure || !strings.Contains(unused.stderr, "未在 SQL 中使用") {
		t.Fatalf("未使用参数错误输出不符合预期：%+v", unused)
	}

	// 参数格式错误属于用法错误。
	malformed := runTest(t, append([]string{
		"-e", "SELECT 1",
		"--param", "id",
	}, baseArgs...), "", nil, nil)
	if malformed.code != ExitUsage || !strings.Contains(malformed.stderr, "--param 的值格式无效") {
		t.Fatalf("参数格式错误输出不符合预期：%+v", malformed)
	}

	// 交互模式不支持 --param。
	interactive := runTest(t, append([]string{
		"-i",
		"--param", "id=1",
	}, baseArgs...), "", nil, nil)
	if interactive.code != ExitUsage || !strings.Contains(interactive.stderr, "交互模式不支持 --param") {
		t.Fatalf("交互模式参数错误输出不符合预期：%+v", interactive)
	}

	// 参数不能用来注入多条语句。
	inject := runTest(t, append([]string{
		"-e", "${stmt}",
		"--param", "stmt=SELECT 1; DROP TABLE users",
		"--format", "csv",
	}, baseArgs...), "", nil, nil)
	if inject.code != ExitFailure || !strings.Contains(inject.stderr, "一次只能执行一条 SQL 语句") {
		t.Fatalf("参数注入多条语句应被拒绝：%+v", inject)
	}

	// 参数不能绕过只读检查。
	bypass := runTest(t, append([]string{
		"-e", "${stmt}",
		"--param", "stmt=DROP TABLE users",
	}, baseArgs...), "", nil, nil)
	if bypass.code != ExitFailure || !strings.Contains(bypass.stderr, "检测到写操作") || !strings.Contains(bypass.stderr, "--allow-write") {
		t.Fatalf("参数中的写语句应被只读检查拒绝：%+v", bypass)
	}

	// 参数值中的非法 UTF-8 不能进入最终 SQL。
	invalidUTF8 := runTest(t, append([]string{
		"-e", "SELECT '${x}' AS v",
		"--param", "x=" + string([]byte{0xff}),
		"--format", "csv",
	}, baseArgs...), "", nil, nil)
	if invalidUTF8.code != ExitFailure || !strings.Contains(invalidUTF8.stderr, "不是有效的 UTF-8") {
		t.Fatalf("参数值含非法 UTF-8 应被拒绝：%+v", invalidUTF8)
	}

	// 确认前面的写操作均未执行，表和数据仍然存在。
	check := runTest(t, append([]string{
		"-e", "SELECT COUNT(*) AS total FROM users",
		"--format", "csv",
	}, baseArgs...), "", nil, nil)
	if check.code != ExitSuccess || check.stdout != "total\n1\n" {
		t.Fatalf("参数注入后表数据不应被修改：%+v", check)
	}
}

func TestSQLiteOutputFormatsAndFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	createDatabaseFile(t, dbPath)
	setup := runTest(t, []string{
		"-e", "CREATE TABLE t (id INTEGER, name TEXT); INSERT INTO t VALUES (1, 'a'), (2, 'b')",
		"--allow-write", "--driver", "sqlite", "--path", dbPath,
	}, "", nil, nil)
	// 一次只能执行一条 SQL，上面的语句必须在连接前被拒绝。
	if setup.code != ExitFailure || !strings.Contains(setup.stderr, "一次只能执行一条") {
		t.Fatalf("多条语句应被拒绝：%+v", setup)
	}
	if got := runTest(t, []string{"-e", "CREATE TABLE t (id INTEGER, name TEXT)", "--allow-write", "--driver", "sqlite", "--path", dbPath}, "", nil, nil); got.code != ExitSuccess {
		t.Fatalf("建表失败：%+v", got)
	}
	if got := runTest(t, []string{"-e", "INSERT INTO t VALUES (1, 'a'), (2, 'b')", "--allow-write", "--driver", "sqlite", "--path", dbPath}, "", nil, nil); got.code != ExitSuccess {
		t.Fatalf("插入失败：%+v", got)
	}

	// --output 省略 --format 时默认 CSV 写入文件，并覆盖已有内容。
	outputPath := filepath.Join(dir, "out.csv")
	if err := os.WriteFile(outputPath, []byte(strings.Repeat("旧内容", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	csvRun := runTest(t, []string{"-e", "SELECT id, name FROM t ORDER BY id", "--driver", "sqlite", "--path", dbPath, "--output", outputPath}, "", nil, nil)
	if csvRun.code != ExitSuccess || csvRun.stdout != "" || csvRun.stderr != "返回 2 行\n" {
		t.Fatalf("CSV 文件输出不符合预期：%+v", csvRun)
	}
	csvData, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(csvData) != "id,name\n1,a\n2,b\n" {
		t.Fatalf("CSV 文件内容不符合预期：%q", string(csvData))
	}

	// --output - 且没有 --format 时按 CSV 写到 stdout。
	dash := runTest(t, []string{"-e", "SELECT id, name FROM t ORDER BY id", "--driver", "sqlite", "--path", dbPath, "--output", "-"}, "", nil, nil)
	if dash.code != ExitSuccess || dash.stdout != "id,name\n1,a\n2,b\n" {
		t.Fatalf("--output - 输出不符合预期：%+v", dash)
	}

	// JSON 输出到 stdout，数值和文本统一为字符串。
	jsonRun := runTest(t, []string{"-e", "SELECT id, name FROM t ORDER BY id", "--driver", "sqlite", "--path", dbPath, "--format", "json"}, "", nil, nil)
	if jsonRun.code != ExitSuccess || jsonRun.stderr != "返回 2 行\n" {
		t.Fatalf("JSON 输出不符合预期：%+v", jsonRun)
	}
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(jsonRun.stdout), &decoded); err != nil {
		t.Fatalf("JSON 输出不是合法 JSON：%v\n%s", err, jsonRun.stdout)
	}
	if len(decoded) != 2 || decoded[0]["id"] != "1" || decoded[1]["name"] != "b" {
		t.Fatalf("JSON 内容不符合预期：%#v", decoded)
	}

	// ndjson 别名 + Markdown 写入文件。
	jsonlRun := runTest(t, []string{"-e", "SELECT id, name FROM t ORDER BY id", "--driver", "sqlite", "--path", dbPath, "--format", "ndjson"}, "", nil, nil)
	if jsonlRun.code != ExitSuccess || len(strings.Split(strings.TrimSpace(jsonlRun.stdout), "\n")) != 2 {
		t.Fatalf("ndjson 输出不符合预期：%+v", jsonlRun)
	}
	markdownPath := filepath.Join(dir, "report.md")
	mdRun := runTest(t, []string{"-e", "SELECT id, name FROM t ORDER BY id", "--driver", "sqlite", "--path", dbPath, "--format", "markdown", "--output", markdownPath}, "", nil, nil)
	if mdRun.code != ExitSuccess || mdRun.stdout != "" || mdRun.stderr != "返回 2 行\n" {
		t.Fatalf("Markdown 文件输出不符合预期：%+v", mdRun)
	}
	mdData, err := os.ReadFile(markdownPath)
	if err != nil {
		t.Fatal(err)
	}
	wantMD := "| id | name |\n| --- | --- |\n| 1 | a |\n| 2 | b |\n"
	if string(mdData) != wantMD {
		t.Fatalf("Markdown 文件内容不符合预期：%q", string(mdData))
	}

	// --no-header 仅改变 CSV/TSV 表头。
	noHeader := runTest(t, []string{"-e", "SELECT id, name FROM t ORDER BY id", "--driver", "sqlite", "--path", dbPath, "--output", "-", "--no-header"}, "", nil, nil)
	if noHeader.code != ExitSuccess || noHeader.stdout != "1,a\n2,b\n" || noHeader.stderr != "返回 2 行\n" {
		t.Fatalf("--no-header 输出不符合预期：%+v", noHeader)
	}

	// 空结果集仍按格式输出结构。
	emptyJSON := runTest(t, []string{"-e", "SELECT id FROM t WHERE 0", "--driver", "sqlite", "--path", dbPath, "--format", "json"}, "", nil, nil)
	if emptyJSON.code != ExitSuccess || emptyJSON.stdout != "[]\n" || emptyJSON.stderr != "返回 0 行\n" {
		t.Fatalf("空结果集 JSON 不符合预期：%+v", emptyJSON)
	}
	emptyJSONL := runTest(t, []string{"-e", "SELECT id FROM t WHERE 0", "--driver", "sqlite", "--path", dbPath, "--format", "jsonl"}, "", nil, nil)
	if emptyJSONL.code != ExitSuccess || emptyJSONL.stdout != "" || emptyJSONL.stderr != "返回 0 行\n" {
		t.Fatalf("空结果集 JSONL 不符合预期：%+v", emptyJSONL)
	}

	// 写语句即使指定 JSON 格式也不产生 stdout。
	writeJSON := runTest(t, []string{"-e", "UPDATE t SET name = 'x'", "--allow-write", "--driver", "sqlite", "--path", dbPath, "--format", "json"}, "", nil, nil)
	if writeJSON.code != ExitSuccess || writeJSON.stdout != "" || writeJSON.stderr != "执行成功，影响 2 行\n" {
		t.Fatalf("写语句 JSON 输出不符合预期：%+v", writeJSON)
	}

	// 输出文件无法创建时报告错误且不打印成功摘要。
	badOutput := runTest(t, []string{"-e", "SELECT 1", "--driver", "sqlite", "--path", dbPath, "--output", filepath.Join(dir, "missing", "out.csv")}, "", nil, nil)
	if badOutput.code != ExitFailure || !strings.Contains(badOutput.stderr, "创建输出文件") || strings.Contains(badOutput.stderr, "返回 1 行") {
		t.Fatalf("输出文件创建失败的处理不符合预期：%+v", badOutput)
	}
}

func TestInsertOptionValidation(t *testing.T) {
	t.Parallel()

	base := []string{"-e", "SELECT 1", "--driver", "sqlite", "--path", ":memory:"}
	cases := []struct {
		name     string
		extra    []string
		contains string
	}{
		{"insert 缺少目标表", []string{"--format", "insert"}, "insert 格式必须通过 --insert-table"},
		{"insert 目标表为空白", []string{"--format", "insert", "--insert-table", "  "}, "insert 格式必须通过 --insert-table"},
		{"csv 传 insert-table", []string{"--format", "csv", "--insert-table", "t"}, "--insert-table 只能与 --format insert"},
		{"默认 table 传 insert-table", []string{"--insert-table", "t"}, "--insert-table 只能与 --format insert"},
		{"json 传 insert-batch", []string{"--format", "json", "--insert-batch", "2"}, "--insert-batch 只能与 --format insert"},
		{"csv 传 insert-batch", []string{"--format", "csv", "--insert-batch", "2"}, "--insert-batch 只能与 --format insert"},
		{"insert 配 no-header", []string{"--format", "insert", "--insert-table", "t", "--no-header"}, "--no-header"},
		{"insert-batch 为 0", []string{"--format", "insert", "--insert-table", "t", "--insert-batch", "0"}, "--insert-batch 的值无效"},
		{"insert-batch 为负数", []string{"--insert-batch", "-1"}, "--insert-batch 的值无效"},
		{"交互模式不支持 insert", []string{"-i", "--format", "insert", "--insert-table", "t"}, "交互模式只支持 table"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			args := append(append([]string{}, base...), tt.extra...)
			// 交互模式与 -e 冲突，单独构造参数。
			if strings.Contains(tt.name, "交互模式") {
				args = append([]string{"--driver", "sqlite", "--path", ":memory:"}, tt.extra...)
			}
			got := runTest(t, args, "", nil, nil)
			if got.code != ExitUsage {
				t.Fatalf("退出码 = %d，期望 %d（stderr=%q）", got.code, ExitUsage, got.stderr)
			}
			if got.stdout != "" || !strings.Contains(got.stderr, "错误：") || !strings.Contains(got.stderr, tt.contains) || !strings.Contains(got.stderr, "sql-x --help") {
				t.Fatalf("错误输出不符合预期：%+v", got)
			}
		})
	}
}

func TestSQLiteInsertEndToEnd(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	createDatabaseFile(t, dbPath)
	base := []string{"--driver", "sqlite", "--path", dbPath}

	if got := runTest(t, append([]string{
		"-e", "CREATE TABLE source_users (id INTEGER, name TEXT, note TEXT, price REAL, data BLOB)",
		"--allow-write",
	}, base...), "", nil, nil); got.code != ExitSuccess {
		t.Fatalf("创建源表失败：%+v", got)
	}
	if got := runTest(t, append([]string{
		"-e", `INSERT INTO source_users (id, name, note, price, data) VALUES
			(1, 'Alice', 'O''Brien', 12.5, x'deadbeef'),
			(2, '张三', 'line1' || char(10) || 'line2', 0.25, NULL),
			(3, 'back\slash', NULL, NULL, x'00ff')`,
		"--allow-write",
	}, base...), "", nil, nil); got.code != ExitSuccess {
		t.Fatalf("写入源表失败：%+v", got)
	}
	if got := runTest(t, append([]string{
		"-e", "CREATE TABLE target_users (id INTEGER, name TEXT, note TEXT, price REAL, data BLOB)",
		"--allow-write",
	}, base...), "", nil, nil); got.code != ExitSuccess {
		t.Fatalf("创建目标表失败：%+v", got)
	}

	outPath := filepath.Join(dir, "export.sql")
	exported := runTest(t, append([]string{
		"-e", "SELECT id, name, note, price, data FROM source_users ORDER BY id",
		"--format", "insert", "--insert-table", "target_users", "--insert-batch", "2",
		"--output", outPath,
	}, base...), "", nil, nil)
	if exported.code != ExitSuccess || exported.stdout != "" || exported.stderr != "返回 3 行\n" {
		t.Fatalf("导出 INSERT 失败：%+v", exported)
	}
	contentBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(contentBytes)
	if strings.Count(content, `INSERT INTO "target_users"`) != 2 || !strings.HasSuffix(content, ";\n") {
		t.Fatalf("导出的 INSERT 语句不符合预期：\n%s", content)
	}
	if !strings.Contains(content, "(1, 'Alice', 'O''Brien', 12.5, X'DEADBEEF')") {
		t.Fatalf("导出的数值、文本或二进制字面量不符合预期：\n%s", content)
	}

	connector, err := modernsqlite.NewConnector(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	database := sql.OpenDB(connector)
	defer func() { _ = database.Close() }()
	if _, err := database.ExecContext(context.Background(), content); err != nil {
		t.Fatalf("执行导出的 SQL 失败：%v\n%s", err, content)
	}

	query := func(table string) [][]string {
		rows, err := database.QueryContext(context.Background(),
			"SELECT CAST(id AS TEXT), COALESCE(name, '<NULL>'), COALESCE(note, '<NULL>'), COALESCE(CAST(price AS TEXT), '<NULL>'), COALESCE(hex(data), '<NULL>') FROM "+table+" ORDER BY id")
		if err != nil {
			t.Fatalf("查询 %s 失败：%v", table, err)
		}
		defer rows.Close()
		var result [][]string
		for rows.Next() {
			var id, name, note, price, data string
			if err := rows.Scan(&id, &name, &note, &price, &data); err != nil {
				t.Fatalf("读取 %s 失败：%v", table, err)
			}
			result = append(result, []string{id, name, note, price, data})
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("遍历 %s 失败：%v", table, err)
		}
		return result
	}
	sourceRows := query("source_users")
	targetRows := query("target_users")
	if !reflect.DeepEqual(sourceRows, targetRows) {
		t.Fatalf("目标表数据与源表不一致：\nsource=%q\ntarget=%q", sourceRows, targetRows)
	}
	if len(sourceRows) != 3 || sourceRows[2][1] != `back\slash` || sourceRows[1][2] != "line1\nline2" {
		t.Fatalf("测试数据未按预期写入源表：%q", sourceRows)
	}

	// --output - 与 --max-rows 对 insert 正常生效。
	limited := runTest(t, append([]string{
		"-e", "SELECT id, name FROM source_users ORDER BY id",
		"--format", "insert", "--insert-table", "target_users",
		"--output", "-", "--max-rows", "2", "--insert-batch", "2",
	}, base...), "", nil, nil)
	wantLimited := "INSERT INTO \"target_users\" (\"id\", \"name\") VALUES (1, 'Alice'), (2, '张三');\n"
	if limited.code != ExitSuccess || limited.stdout != wantLimited ||
		limited.stderr != "返回前 2 行（已达到 --max-rows 上限）\n" {
		t.Fatalf("insert 的 --output - 或 --max-rows 输出不符合预期：%+v", limited)
	}

	empty := runTest(t, append([]string{
		"-e", "SELECT id, name FROM source_users WHERE 0",
		"--format", "insert", "--insert-table", "target_users",
	}, base...), "", nil, nil)
	if empty.code != ExitSuccess || empty.stdout != "" || empty.stderr != "返回 0 行\n" {
		t.Fatalf("insert 空结果集不应输出内容：%+v", empty)
	}
}

func TestRunCursorOutputInsertUsesColumnTypes(t *testing.T) {
	t.Parallel()

	cursor := &fakeCursor{
		columns:     []string{"id", "name", "active"},
		columnTypes: []string{"INTEGER", "TEXT", "BOOLEAN"},
		rows: [][]db.Value{
			{db.TextValue("1"), db.TextValue("Alice"), db.TextValue("t")},
			{db.TextValue("2"), db.TextValue("Bob"), db.TextValue("f")},
		},
	}
	var stdout bytes.Buffer
	rows, truncated, dbErr, writeErr := runCursorOutput(cursor, output.Plan{
		Format:      output.FormatInsert,
		Dialect:     "postgres",
		InsertTable: "users",
		InsertBatch: 2,
	}, 0, false, &stdout)
	if dbErr != nil || writeErr != nil || rows != 2 || truncated {
		t.Fatalf("流式 INSERT 输出失败：rows=%d truncated=%v dbErr=%v writeErr=%v", rows, truncated, dbErr, writeErr)
	}
	want := "INSERT INTO \"users\" (\"id\", \"name\", \"active\") VALUES (1, 'Alice', TRUE), (2, 'Bob', FALSE);\n"
	if stdout.String() != want {
		t.Fatalf("流式 INSERT 未按列类型输出：实际 %q，期望 %q", stdout.String(), want)
	}
}

func TestConfigFileAndEnvironment(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	createDatabaseFile(t, dbPath)
	configPath := filepath.Join(dir, "sql-x.yaml")
	configContent := "connections:\n" +
		"  local:\n" +
		"    driver: sqlite\n" +
		"    path: " + dbPath + "\n" +
		"  missing:\n" +
		"    driver: sqlite\n" +
		"    path: " + filepath.Join(dir, "missing.db") + "\n"
	if err := os.WriteFile(configPath, []byte(configContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 显式 --config 与 --connection 选择命名连接。
	viaExplicit := runTest(t, []string{"-e", "SELECT 41 + 1 AS answer", "--config", configPath, "--connection", "local"}, "", nil, nil)
	if viaExplicit.code != ExitSuccess || !strings.Contains(viaExplicit.stdout, "| 42") {
		t.Fatalf("使用显式命名连接失败：%+v", viaExplicit)
	}

	// 显式选择另一个连接会失败并指出连接目标。
	missingConn := runTest(t, []string{"-e", "SELECT 1", "--config", configPath, "--connection", "missing"}, "", nil, nil)
	if missingConn.code != ExitFailure || !strings.Contains(missingConn.stderr, "连接 sqlite:") || !strings.Contains(missingConn.stderr, "无法访问 SQLite 数据库文件") {
		t.Fatalf("不存在的 SQLite 文件应连接失败：%+v", missingConn)
	}

	// 命令行 --path 覆盖连接配置中的 path。
	override := runTest(t, []string{"-e", "SELECT 7 AS n", "--config", configPath, "--connection", "missing", "--path", dbPath}, "", nil, nil)
	if override.code != ExitSuccess || !strings.Contains(override.stdout, "| 7") {
		t.Fatalf("命令行覆盖 path 失败：%+v", override)
	}

	// 环境变量 SQL_X_CONFIG 指定配置路径。
	viaEnv := runTest(t, []string{"-e", "SELECT 1", "--connection", "local"}, "", map[string]string{"SQL_X_CONFIG": configPath}, nil)
	if viaEnv.code != ExitSuccess || !strings.Contains(viaEnv.stdout, "1") {
		t.Fatalf("SQL_X_CONFIG 未生效：%+v", viaEnv)
	}

	// 自动候选路径。
	viaAuto := runTest(t, []string{"-e", "SELECT 1", "--connection", "local"}, "", nil, []string{filepath.Join(dir, "not-there.yaml"), configPath})
	if viaAuto.code != ExitSuccess || !strings.Contains(viaAuto.stdout, "1") {
		t.Fatalf("自动候选配置未生效：%+v", viaAuto)
	}

	// 只有 SQL_X_CONFIG 生效，其他环境变量不会改变连接行为。
	ignoredEnv := map[string]string{
		"SQL_X_CONFIG":     configPath,
		"SQL_X_HOST":       "127.0.0.1",
		"SQL_X_PORT":       "1",
		"SQL_X_PASSWORD":   "wrong",
		"SQL_X_PROFILE":    "missing",
		"SQL_X_CONNECTION": "missing",
	}
	viaIgnored := runTest(t, []string{"-e", "SELECT 1", "--connection", "local"}, "", ignoredEnv, nil)
	if viaIgnored.code != ExitSuccess {
		t.Fatalf("其他环境变量不应生效：%+v", viaIgnored)
	}

	// 配置文件损坏时直接报错并标明路径。
	badConfig := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badConfig, []byte("connections: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := runTest(t, []string{"-e", "SELECT 1", "--config", badConfig, "--connection", "local"}, "", nil, nil)
	if bad.code != ExitFailure || bad.stdout != "" || !strings.Contains(bad.stderr, "解析配置文件") || !strings.Contains(bad.stderr, badConfig) {
		t.Fatalf("损坏配置的错误处理不符合预期：%+v", bad)
	}
}

func TestCLIDriverIgnoresConflictingAutoConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "sql-x.yaml")
	configContent := "connections:\n" +
		"  local-postgres:\n" +
		"    driver: postgres\n" +
		"    host: 127.0.0.1\n" +
		"    port: 1\n" +
		"    user: app\n" +
		"    password: secret\n" +
		"    database: appdb\n" +
		"    tls:\n" +
		"      mode: verify-full\n" +
		"      ca_file: /missing/ca.pem\n"
	if err := os.WriteFile(configPath, []byte(configContent), 0o600); err != nil {
		t.Fatal(err)
	}

	got := runTest(t, []string{
		"-e", "SELECT 1 AS n", "--driver", "sqlite", "--path", ":memory:",
	}, "", nil, []string{configPath})
	if got.code != ExitSuccess || !strings.Contains(got.stdout, "| 1") {
		t.Fatalf("命令行 SQLite 连接不应受自动配置影响：%+v", got)
	}

	// 显式 --connection 与命令行驱动冲突时报错。
	conflict := runTest(t, []string{
		"-e", "SELECT 1", "--connection", "local-postgres",
		"--driver", "sqlite", "--path", ":memory:",
	}, "", nil, []string{configPath})
	if conflict.code != ExitFailure || !strings.Contains(conflict.stderr, "冲突") {
		t.Fatalf("显式连接与驱动冲突应报错：%+v", conflict)
	}

	// 未传 --connection 时不读取配置，即使自动配置损坏且 SQL_X_CONFIG 指向它。
	badConfig := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badConfig, []byte("connections: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ignored := runTest(t, []string{
		"-e", "SELECT 2 AS n", "--driver", "sqlite", "--path", ":memory:",
	}, "", map[string]string{"SQL_X_CONFIG": badConfig}, []string{badConfig})
	if ignored.code != ExitSuccess || !strings.Contains(ignored.stdout, "| 2") {
		t.Fatalf("临时命令行连接应忽略配置：%+v", ignored)
	}
}

func TestScannerForDriverCoversAllDrivers(t *testing.T) {
	t.Parallel()

	for _, driver := range config.AllDrivers() {
		scanner, err := scannerForDriver(driver)
		if err != nil || scanner == nil {
			t.Errorf("驱动 %q 应能创建扫描器：scanner=%v err=%v", driver, scanner, err)
		}
	}
	if _, err := scannerForDriver(config.Driver("unknown")); err == nil {
		t.Fatal("未知驱动应返回错误")
	}
}

func TestReadOnlyCheckUsesDriverDialectBeforeConnecting(t *testing.T) {
	t.Parallel()

	// PostgreSQL 中 # 不是注释，井号后的第二条语句应被多语句检查拦截。
	got := runTest(t, []string{
		"-e", "SELECT 1 # 2; DELETE FROM users",
		"--driver", "postgres", "--host", "127.0.0.1", "--port", "1",
		"--user", "u", "--database", "d", "--connect-timeout", "1s",
	}, "", nil, nil)
	if got.code != ExitFailure || !strings.Contains(got.stderr, "一次只能执行一条") {
		t.Fatalf("PostgreSQL 方言应在连接前识别出第二条语句：%+v", got)
	}
	if strings.Contains(got.stderr, "连接 postgres://") {
		t.Fatalf("只读检查应发生在建立连接之前：%q", got.stderr)
	}
}

func TestDatabaseErrorOutputHasNoSQLXPrefix(t *testing.T) {
	t.Parallel()

	// 单次执行时，数据库驱动返回的错误直接输出，不加“错误：”和连接前缀。
	got := runTest(t, []string{
		"-e", "SELECT * FROM missing_table", "--driver", "sqlite", "--path", ":memory:",
	}, "", nil, nil)
	if got.code != ExitFailure || got.stdout != "" {
		t.Fatalf("数据库执行错误应返回失败且不写 stdout：%+v", got)
	}
	if !strings.Contains(got.stderr, "no such table: missing_table") {
		t.Fatalf("stderr 应保留数据库驱动原文：%q", got.stderr)
	}
	if strings.Contains(got.stderr, "错误：") || strings.Contains(got.stderr, "执行 SQL 失败") || strings.Contains(got.stderr, "sqlite::memory:") {
		t.Fatalf("数据库错误不应包含 sql-x 前缀或连接包装：%q", got.stderr)
	}

	// sql-x 自身的错误仍以“错误：”开头。
	sqlxErr := runTest(t, []string{"-e", "DELETE FROM users", "--driver", "sqlite", "--path", ":memory:"}, "", nil, nil)
	if sqlxErr.code != ExitFailure || !strings.HasPrefix(sqlxErr.stderr, "错误：") {
		t.Fatalf("sql-x 校验错误应带“错误：”前缀：%+v", sqlxErr)
	}
}

func TestSQLValidationHappensBeforeConnecting(t *testing.T) {
	t.Parallel()

	missingDB := filepath.Join(t.TempDir(), "missing.db")

	writeBlocked := runTest(t, []string{"-e", "DELETE FROM users", "--driver", "sqlite", "--path", missingDB}, "", nil, nil)
	if writeBlocked.code != ExitFailure || !strings.Contains(writeBlocked.stderr, "--allow-write") {
		t.Fatalf("写语句应在连接前被拒绝：%+v", writeBlocked)
	}
	if strings.Contains(writeBlocked.stderr, "连接 sqlite:") || strings.Contains(writeBlocked.stderr, "无法访问 SQLite") {
		t.Fatalf("只读检查应发生在建立连接之前：%q", writeBlocked.stderr)
	}

	empty := runTest(t, []string{"-e", "   ", "--driver", "sqlite", "--path", missingDB}, "", nil, nil)
	if empty.code != ExitFailure || !strings.Contains(empty.stderr, "命令行指定的 SQL 无效") {
		t.Fatalf("空 SQL 应报输入错误：%+v", empty)
	}
	if strings.Contains(empty.stderr, "无法访问 SQLite") {
		t.Fatalf("空 SQL 应在建立连接之前被拒绝：%q", empty.stderr)
	}

	multiple := runTest(t, []string{"-e", "SELECT 1; SELECT 2", "--driver", "sqlite", "--path", missingDB}, "", nil, nil)
	if multiple.code != ExitFailure || !strings.Contains(multiple.stderr, "一次只能执行一条") {
		t.Fatalf("多条语句应被拒绝：%+v", multiple)
	}

	// 允许写操作后才会尝试连接，此时文件不存在应报告连接失败。
	writeAllowed := runTest(t, []string{"-e", "DELETE FROM users", "--allow-write", "--driver", "sqlite", "--path", missingDB}, "", nil, nil)
	if writeAllowed.code != ExitFailure || !strings.Contains(writeAllowed.stderr, "连接 sqlite:") || !strings.Contains(writeAllowed.stderr, "无法访问 SQLite 数据库文件") {
		t.Fatalf("--allow-write 后应继续尝试连接：%+v", writeAllowed)
	}

	// 配置文件错误发生在连接前。
	badConfig := filepath.Join(t.TempDir(), "sql-x.yaml")
	if err := os.WriteFile(badConfig, []byte("unknown_field: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badCfgRun := runTest(t, []string{"-e", "SELECT 1", "--config", badConfig, "--connection", "dev", "--driver", "sqlite", "--path", missingDB}, "", nil, nil)
	if badCfgRun.code != ExitFailure || !strings.Contains(badCfgRun.stderr, "解析配置文件") {
		t.Fatalf("配置错误应先于连接报出：%+v", badCfgRun)
	}
	// 显式指定连接时，损坏的配置文件不能被忽略。
	if strings.Contains(badCfgRun.stderr, "无法访问 SQLite") {
		t.Fatalf("损坏配置应先于连接报出：%q", badCfgRun.stderr)
	}
}

func TestWriteOutputToFailingWriter(t *testing.T) {
	// 通过 app 的 run 入口验证 stdout 写入错误会映射为退出码 1。
	// 这里使用已经建好的 SQLite 内存库不可跨调用共享，因此使用临时数据库文件。
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	createDatabaseFile(t, dbPath)
	setup := runTest(t, []string{"-e", "CREATE TABLE logs (x INT)", "--allow-write", "--driver", "sqlite", "--path", dbPath}, "", nil, nil)
	if setup.code != ExitSuccess {
		t.Fatalf("建表失败：%+v", setup)
	}

	var stderr bytes.Buffer
	code := run(context.Background(), []string{"-e", "SELECT 1", "--driver", "sqlite", "--path", dbPath, "--format", "csv"}, strings.NewReader(""), errWriter{}, &stderr, "test", nil, nil, false)
	if code != ExitFailure || !strings.Contains(stderr.String(), "标准输出失败") || strings.Contains(stderr.String(), "返回 1 行") {
		t.Fatalf("标准输出写入失败的处理不符合预期：code=%d stderr=%q", code, stderr.String())
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) {
	return 0, errBrokenPipe
}

var errBrokenPipe = &writeError{message: "模拟写入失败"}

type writeError struct{ message string }

func (e *writeError) Error() string { return e.message }

func TestNonInteractiveDefaultFormatByTerminal(t *testing.T) {
	t.Parallel()

	base := []string{"-e", "SELECT 1 AS n", "--driver", "sqlite", "--path", ":memory:"}

	tty := runTestWithTTY(t, true, base, "", nil, nil)
	if tty.code != ExitSuccess || !strings.Contains(tty.stdout, "| 1 |") || tty.stderr != "返回 1 行\n" {
		t.Fatalf("终端默认应输出 table：%+v", tty)
	}

	pipe := runTestWithTTY(t, false, base, "", nil, nil)
	if pipe.code != ExitSuccess || pipe.stdout != "n\n1\n" || pipe.stderr != "返回 1 行\n" {
		t.Fatalf("非终端默认应输出 CSV：%+v", pipe)
	}

	noHeader := runTestWithTTY(t, false, append(append([]string{}, base...), "--no-header"), "", nil, nil)
	if noHeader.code != ExitSuccess || noHeader.stdout != "1\n" {
		t.Fatalf("非终端 CSV 应支持 --no-header：%+v", noHeader)
	}

	explicitTable := runTestWithTTY(t, false, append(append([]string{}, base...), "--format", "table"), "", nil, nil)
	if explicitTable.code != ExitUsage || !strings.Contains(explicitTable.stderr, "table 格式仅用于终端展示") {
		t.Fatalf("非终端显式 table 应报用法错误：%+v", explicitTable)
	}

	tableOutput := runTestWithTTY(t, true, append(append([]string{}, base...), "--format", "table", "--output", "out.txt"), "", nil, nil)
	if tableOutput.code != ExitUsage || !strings.Contains(tableOutput.stderr, "--output") {
		t.Fatalf("table 与 --output 组合应报用法错误：%+v", tableOutput)
	}
}

func TestMaxRowsStreamingAndTable(t *testing.T) {
	t.Parallel()

	sql := "WITH RECURSIVE nums(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM nums WHERE n < 5) SELECT n FROM nums"
	base := []string{"-e", sql, "--driver", "sqlite", "--path", ":memory:"}
	with := func(extra ...string) []string {
		return append(append([]string{}, base...), extra...)
	}

	truncated := runTestWithTTY(t, false, with("--format", "csv", "--max-rows", "3"), "", nil, nil)
	if truncated.code != ExitSuccess || truncated.stdout != "n\n1\n2\n3\n" || truncated.stderr != "返回前 3 行（已达到 --max-rows 上限）\n" {
		t.Fatalf("CSV 截断输出不符合预期：%+v", truncated)
	}

	exact := runTestWithTTY(t, false, with("--format", "csv", "--max-rows", "5"), "", nil, nil)
	if exact.code != ExitSuccess || !strings.HasSuffix(exact.stdout, "5\n") || exact.stderr != "返回 5 行\n" {
		t.Fatalf("CSV 恰好达到上限不应标记截断：%+v", exact)
	}

	jsonRows := runTestWithTTY(t, false, with("--format", "json", "--max-rows", "2"), "", nil, nil)
	if jsonRows.code != ExitSuccess || jsonRows.stdout != `[{"n":"1"},{"n":"2"}]`+"\n" || !strings.Contains(jsonRows.stderr, "返回前 2 行") {
		t.Fatalf("JSON 流式截断输出不符合预期：%+v", jsonRows)
	}

	tableRows := runTestWithTTY(t, true, with("--max-rows", "2"), "", nil, nil)
	if tableRows.code != ExitSuccess || !strings.Contains(tableRows.stdout, "| 1 |") || strings.Contains(tableRows.stdout, "| 3 |") || tableRows.stderr != "返回前 2 行（已达到 --max-rows 上限）\n" {
		t.Fatalf("table 截断输出不符合预期：%+v", tableRows)
	}

	interactive := runTest(t, []string{"-i", "--max-rows", "2", "--driver", "sqlite", "--path", ":memory:"}, "", nil, nil)
	if interactive.code != ExitUsage || !strings.Contains(interactive.stderr, "交互模式不支持 --max-rows") {
		t.Fatalf("交互模式应拒绝 --max-rows：%+v", interactive)
	}
}

func TestOutputStreamingToFileReplacesAtomically(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outPath := filepath.Join(dir, "result.jsonl")
	if err := os.WriteFile(outPath, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runTestWithTTY(t, false, []string{
		"-e", "SELECT 1 AS n UNION ALL SELECT 2",
		"--driver", "sqlite", "--path", ":memory:",
		"--format", "jsonl", "--output", outPath,
	}, "", nil, nil)
	if got.code != ExitSuccess || got.stdout != "" || got.stderr != "返回 2 行\n" {
		t.Fatalf("写入输出文件失败：%+v", got)
	}
	content, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "{\"n\":\"1\"}\n{\"n\":\"2\"}\n" {
		t.Fatalf("输出文件内容不符合预期：%q", content)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "result.jsonl" {
		t.Fatalf("不应残留临时文件：%v", entries)
	}
}

type fakeCursor struct {
	columns     []string
	columnTypes []string
	rows        [][]db.Value
	affected    int64
	hasAffected bool
	index       int
	errAt       int
	err         error
}

func (c *fakeCursor) Columns() []string           { return c.columns }
func (c *fakeCursor) ColumnTypes() []string       { return c.columnTypes }
func (c *fakeCursor) HasRowSet() bool             { return len(c.columns) > 0 }
func (c *fakeCursor) RowsAffected() (int64, bool) { return c.affected, c.hasAffected }
func (c *fakeCursor) Close() error                { return nil }
func (c *fakeCursor) Next() ([]db.Value, bool, error) {
	if c.err != nil && c.index == c.errAt {
		return nil, false, c.err
	}
	if c.index >= len(c.rows) {
		return nil, false, nil
	}
	row := c.rows[c.index]
	c.index++
	return row, true, nil
}

func TestRunCursorOutputHandlesStreamErrorsAndMaxRows(t *testing.T) {
	t.Parallel()

	rows := [][]db.Value{
		{db.TextValue("1")},
		{db.TextValue("2")},
	}
	cursor := &fakeCursor{columns: []string{"n"}, rows: rows, errAt: 1, err: errors.New("读取失败")}
	var stdout bytes.Buffer
	rowsWritten, truncated, dbErr, writeErr := runCursorOutput(cursor, output.Plan{Format: output.FormatCSV, IncludeHeader: true}, 0, false, &stdout)
	if dbErr == nil || writeErr != nil || rowsWritten != 1 || truncated || stdout.String() != "n\n1\n" {
		t.Fatalf("流式读取错误处理不符合预期：rows=%d truncated=%v dbErr=%v writeErr=%v stdout=%q", rowsWritten, truncated, dbErr, writeErr, stdout.String())
	}

	// 文件输出中途失败时保留原文件并清理临时文件。
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.csv")
	if err := os.WriteFile(outPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	cursor = &fakeCursor{columns: []string{"n"}, rows: rows, errAt: 1, err: errors.New("读取失败")}
	_, _, dbErr, writeErr = runCursorOutput(cursor, output.Plan{Format: output.FormatCSV, IncludeHeader: true, OutputPath: outPath, WriteToFile: true}, 0, false, &bytes.Buffer{})
	if dbErr == nil || writeErr != nil {
		t.Fatalf("文件流式读取错误分类不符合预期：dbErr=%v writeErr=%v", dbErr, writeErr)
	}
	content, err := os.ReadFile(outPath)
	if err != nil || string(content) != "old" {
		t.Fatalf("失败时不应破坏原输出文件：content=%q err=%v", content, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("失败后应清理临时文件：entries=%v err=%v", entries, err)
	}

	// 恰好等于上限与超过上限的截断标记不同。
	cursor = &fakeCursor{columns: []string{"n"}, rows: rows}
	stdout.Reset()
	rowsWritten, truncated, dbErr, writeErr = runCursorOutput(cursor, output.Plan{Format: output.FormatCSV, IncludeHeader: true}, 2, true, &stdout)
	if dbErr != nil || writeErr != nil || rowsWritten != 2 || truncated || stdout.String() != "n\n1\n2\n" {
		t.Fatalf("恰好达到上限不应截断：rows=%d truncated=%v dbErr=%v writeErr=%v stdout=%q", rowsWritten, truncated, dbErr, writeErr, stdout.String())
	}
	cursor = &fakeCursor{columns: []string{"n"}, rows: rows}
	stdout.Reset()
	rowsWritten, truncated, dbErr, writeErr = runCursorOutput(cursor, output.Plan{Format: output.FormatCSV, IncludeHeader: true}, 1, true, &stdout)
	if dbErr != nil || writeErr != nil || rowsWritten != 1 || !truncated || stdout.String() != "n\n1\n" {
		t.Fatalf("超过上限应标记截断：rows=%d truncated=%v dbErr=%v writeErr=%v stdout=%q", rowsWritten, truncated, dbErr, writeErr, stdout.String())
	}
}
