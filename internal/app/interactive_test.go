package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sql-x/internal/config"
	"sql-x/internal/sqlscan"
)

func TestInteractivePrompt(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		settings *config.Settings
		want     string
	}{
		{
			name: "使用命名连接",
			settings: &config.Settings{
				Driver:         config.DriverPostgres,
				Host:           "127.0.0.1",
				Port:           55432,
				User:           "app",
				Password:       "secret-password",
				Database:       "appdb",
				ConnectionName: "local-postgres",
			},
			want: "sql-x[local-postgres:appdb]> ",
		},
		{
			name: "网络数据库直连显示驱动和库名",
			settings: &config.Settings{
				Driver:   config.DriverMySQL,
				Host:     "127.0.0.1",
				Port:     53306,
				User:     "app",
				Password: "secret-password",
				Database: "appdb",
			},
			want: "sql-x[mysql:appdb]> ",
		},
		{
			name: "SQLite 内存库显示路径",
			settings: &config.Settings{
				Driver: config.DriverSQLite,
				Path:   ":memory:",
			},
			want: "sql-x[sqlite::memory:]> ",
		},
		{
			name: "SQLite 文件显示路径",
			settings: &config.Settings{
				Driver: config.DriverSQLite,
				Path:   "./app.db",
			},
			want: "sql-x[sqlite:./app.db]> ",
		},
		{
			name:     "空设置回退默认提示符",
			settings: nil,
			want:     "sql-x> ",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := interactivePrompt(tt.settings)
			if got != tt.want {
				t.Fatalf("interactivePrompt() = %q，期望 %q", got, tt.want)
			}
			if strings.Contains(got, "secret-password") || strings.Contains(got, "app_pass") {
				t.Fatalf("提示符不应包含凭据：%q", got)
			}
		})
	}
}

func TestInteractiveSQLiteReusesConnection(t *testing.T) {
	t.Parallel()

	input := "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);\n" +
		"INSERT INTO users (id, name) VALUES (1, 'Alice');\n" +
		"SELECT id, name FROM users;\n" +
		`\quit` + "\n" +
		"SELECT 999 AS after_quit;\n"

	got := runTest(t, []string{
		"-i", "--allow-write", "--driver", "sqlite", "--path", ":memory:",
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("交互模式退出码 = %d，期望 %d（stderr=%q）", got.code, ExitSuccess, got.stderr)
	}
	if !strings.Contains(got.stdout, "| id | name  |") || !strings.Contains(got.stdout, "| 1  | Alice |") {
		t.Fatalf("交互模式下应能查询到同一内存数据库中的插入结果：%q", got.stdout)
	}
	if strings.Contains(got.stdout, "999") {
		t.Fatalf(`\quit 之后不应继续执行语句：%q`, got.stdout)
	}
	if got.stderr != "执行成功\n执行成功，影响 1 行\n返回 1 行\n" {
		t.Fatalf("交互模式状态摘要不符合预期：%q", got.stderr)
	}
}

func TestInteractiveContinuesAfterErrors(t *testing.T) {
	t.Parallel()

	input := "SELECT\n" +
		"  1\n" +
		"  + 1 AS answer;\n" +
		"DELETE FROM users;\n" +
		"SELECT * FROM missing_table;\n" +
		"SELECT 1; SELECT 2;\n" +
		"SELECT 'still works' AS msg;\n"

	got := runTest(t, []string{
		"-i", "--driver", "sqlite", "--path", ":memory:",
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("单条语句错误不应改变最终退出码：code=%d stderr=%q", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "| answer |") || !strings.Contains(got.stdout, "| 2      |") {
		t.Fatalf("多行查询结果不符合预期：%q", got.stdout)
	}
	if !strings.Contains(got.stdout, "| still works |") {
		t.Fatalf("出错后应继续执行后续语句：%q", got.stdout)
	}
	for _, want := range []string{"--allow-write", "missing_table", "一次只能执行一条"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr 应包含 %q：%q", want, got.stderr)
		}
	}
	// sql-x 自身产生的错误统一带“错误：”前缀。
	for _, line := range strings.Split(strings.TrimRight(got.stderr, "\n"), "\n") {
		switch {
		case strings.Contains(line, "--allow-write"), strings.Contains(line, "一次只能执行一条"):
			if !strings.HasPrefix(line, "错误：") {
				t.Errorf("sql-x 错误应以“错误：”开头，实际行：%q", line)
			}
		case strings.Contains(line, "missing_table"):
			// 数据库驱动返回的错误直接输出，不能带 sql-x 的包装前缀。
			if strings.HasPrefix(line, "错误：") || strings.Contains(line, "执行 SQL 失败") {
				t.Errorf("数据库错误应直接输出，实际行：%q", line)
			}
		}
	}
	if count := strings.Count(got.stderr, "返回 1 行"); count < 2 {
		t.Errorf("成功语句都应打印状态摘要，实际 %q", got.stderr)
	}
}

// TestInteractiveNonWriteHints 校验交互模式中 USE、事务控制等非写语句不会
// 被误导为需要 --allow-write，并且会话仍能继续执行后续查询。
func TestInteractiveNonWriteHints(t *testing.T) {
	t.Parallel()

	input := "USE appdb;\n" +
		"BEGIN;\n" +
		"SELEC 1;\n" +
		"SELECT 1 AS ok;\n"
	got := runTest(t, []string{
		"-i", "--driver", "sqlite", "--path", ":memory:",
	}, input, nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("交互模式退出码 = %d，期望 %d（stderr=%q）", got.code, ExitSuccess, got.stderr)
	}
	if !strings.Contains(got.stdout, "| ok |") {
		t.Fatalf("出错后应继续执行后续查询：%q", got.stdout)
	}
	for _, want := range []string{`\use`, "不支持事务控制语句（BEGIN）", "无法识别的语句（SELEC），请检查拼写"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr 应包含 %q：%q", want, got.stderr)
		}
	}
	if strings.Contains(got.stderr, "--allow-write") {
		t.Fatalf("非写语句和无法识别语句不应提示 --allow-write：%q", got.stderr)
	}
}

func TestInteractiveSubmitsPendingStatementAtEOF(t *testing.T) {
	t.Parallel()

	got := runTest(t, []string{
		"-i", "--driver", "sqlite", "--path", ":memory:",
	}, "SELECT 7 AS n", nil, nil)
	if got.code != ExitSuccess || !strings.Contains(got.stdout, "| 7 |") || got.stderr != "返回 1 行\n" {
		t.Fatalf("EOF 应提交剩余语句：%+v", got)
	}
}

func TestInteractiveHelpAndUnknownCommand(t *testing.T) {
	t.Parallel()

	input := "\\help\n\\h\n\\unknown\nSELECT 1 AS n;\n"
	got := runTest(t, []string{
		"-i", "--driver", "sqlite", "--path", ":memory:",
	}, input, nil, nil)
	if got.code != ExitSuccess || !strings.Contains(got.stdout, "| 1 |") {
		t.Fatalf("帮助和未知命令后应继续执行：%+v", got)
	}
	for _, want := range []string{"交互模式元命令", "未知元命令 \\h", `\quit`, "未知元命令 \\unknown", "返回 1 行"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("帮助或未知命令输出缺少 %q：%q", want, got.stderr)
		}
	}
}

func TestInteractiveRejectsOutputOption(t *testing.T) {
	t.Parallel()

	missingDB := t.TempDir() + "/missing.db"
	cases := [][]string{
		{"-i", "--driver", "sqlite", "--path", missingDB, "--output", "out.csv"},
		{"-i", "--driver", "sqlite", "--path", missingDB, "--output", "-"},
	}
	for _, args := range cases {
		got := runTest(t, args, "SELECT 1;\n", nil, nil)
		if got.code != ExitUsage {
			t.Errorf("参数 %v 的退出码 = %d，期望 %d（stderr=%q）", args, got.code, ExitUsage, got.stderr)
		}
		if got.stdout != "" || !strings.Contains(got.stderr, "交互模式不支持 --output") || !strings.Contains(got.stderr, "sql-x --help") {
			t.Errorf("参数 %v 的错误输出不符合预期：%+v", args, got)
		}
		if strings.Contains(got.stderr, "连接 sqlite:") {
			t.Errorf("--output 错误应在建立连接前报告：%q", got.stderr)
		}
	}

}

func TestInteractiveOnlySupportsTableFormat(t *testing.T) {
	t.Parallel()

	for _, format := range []string{"csv", "tsv", "json", "jsonl", "markdown"} {
		got := runTest(t, []string{
			"-i", "--format", format, "--driver", "sqlite", "--path", ":memory:",
		}, "SELECT 1 AS a;\n", nil, nil)
		if got.code != ExitUsage || got.stdout != "" || !strings.Contains(got.stderr, "交互模式只支持 table") || !strings.Contains(got.stderr, "sql-x --help") {
			t.Errorf("--format %s 应被交互模式拒绝：%+v", format, got)
		}
	}

	table := runTest(t, []string{
		"-i", "--format", "table", "--driver", "sqlite", "--path", ":memory:",
	}, "SELECT 1 AS a, 2 AS b;\n", nil, nil)
	if table.code != ExitSuccess || !strings.Contains(table.stdout, "| a | b |") || !strings.Contains(table.stdout, "| 1 | 2 |") || table.stderr != "返回 1 行\n" {
		t.Fatalf("交互模式 table 输出不符合预期：%+v", table)
	}
}

func TestExecuteWithCancelInterruptsRunningQuery(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, 1)
	started := make(chan struct{})
	done := make(chan struct{})
	var (
		canceled bool
		err      error
	)
	go func() {
		defer close(done)
		canceled, err = executeWithCancel(context.Background(), signals, func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("查询函数未启动")
	}
	signals <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("executeWithCancel 未在收到中断后返回")
	}
	if !canceled {
		t.Fatal("收到中断信号后应报告已取消")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 context.Canceled，实际：%v", err)
	}
}

func TestExecuteWithCancelNormalCompletionAndErrors(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, 1)
	canceled, err := executeWithCancel(context.Background(), signals, func(ctx context.Context) error {
		if ctx.Err() != nil {
			t.Fatalf("正常执行时上下文不应被取消：%v", ctx.Err())
		}
		return nil
	})
	if canceled || err != nil {
		t.Fatalf("正常完成不应报告取消或错误：canceled=%v err=%v", canceled, err)
	}

	wantErr := errors.New("模拟执行错误")
	canceled, err = executeWithCancel(context.Background(), signals, func(context.Context) error {
		return wantErr
	})
	if canceled || !errors.Is(err, wantErr) {
		t.Fatalf("普通执行错误不应被当成取消：canceled=%v err=%v", canceled, err)
	}

	// 父上下文被取消时不算用户中断，避免误报“查询已取消”。
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	canceled, err = executeWithCancel(parent, signals, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if canceled || !errors.Is(err, context.Canceled) {
		t.Fatalf("父上下文取消不应报告为用户中断：canceled=%v err=%v", canceled, err)
	}
}

func TestExecuteWithCancelSuccessWinsConcurrentSignal(t *testing.T) {
	t.Parallel()

	// 执行函数成功返回时，即使信号通道中已经有待处理信号，也应保留执行结果。
	signals := make(chan os.Signal, 1)
	signals <- os.Interrupt
	canceled, err := executeWithCancel(context.Background(), signals, func(context.Context) error {
		return nil
	})
	if canceled || err != nil {
		t.Fatalf("执行成功时不应丢弃结果：canceled=%v err=%v", canceled, err)
	}
}

func TestExecuteWithCancelParentCancelWithSignalChannel(t *testing.T) {
	t.Parallel()

	// 同一信号通道被多次使用时不应残留状态干扰下一次调用。
	signals := make(chan os.Signal, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		signals <- os.Interrupt
	}()
	canceled, _ := executeWithCancel(context.Background(), signals, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	wg.Wait()
	if !canceled {
		t.Fatal("第一次调用应报告取消")
	}
	canceled, err := executeWithCancel(context.Background(), signals, func(context.Context) error {
		return nil
	})
	if canceled || err != nil {
		t.Fatalf("后续正常调用不应受旧信号影响：canceled=%v err=%v", canceled, err)
	}
}

func TestApplySettingsUpdatesScanner(t *testing.T) {
	t.Parallel()

	state := &interactiveSession{}
	state.applySettings(&config.Settings{Driver: config.DriverMySQL})
	sql := "SELECT 1 # 注释; DELETE FROM users"
	if err := state.scanner.CheckReadOnly(sql, sqlscan.ReadOnlyOptions{Interactive: true}); err != nil {
		t.Fatalf("MySQL 会话应把井号后内容视为注释：%v", err)
	}
	state.applySettings(&config.Settings{Driver: config.DriverPostgres})
	if err := state.scanner.CheckReadOnly(sql, sqlscan.ReadOnlyOptions{Interactive: true}); err == nil {
		t.Fatal("切换到 PostgreSQL 后应按新方言拒绝多语句")
	}
}
