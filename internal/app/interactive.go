package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/mattn/go-isatty"

	"sql-x/internal/cli"
	"sql-x/internal/config"
	"sql-x/internal/db"
	"sql-x/internal/output"
	"sql-x/internal/repl"
	"sql-x/internal/sqlscan"
)

// interactivePrompt 生成包含连接标识的主提示符。优先显示配置文件中的命名
// 连接；未使用命名连接时显示数据库名（网络数据库）或路径（SQLite）。提示符
// 中不包含用户名、密码等凭据。
func interactivePrompt(settings *config.Settings) string {
	if settings == nil {
		return repl.PrimaryPrompt
	}
	var label string
	switch {
	case settings.ConnectionName != "":
		label = settings.ConnectionName
	case settings.Driver.IsSQLite():
		label = settings.Describe()
	case settings.Database != "":
		label = fmt.Sprintf("%s:%s", settings.Driver, settings.Database)
	default:
		label = settings.Describe()
	}
	return "sql-x[" + label + "]> "
}

// stdinIsTerminal 判断标准输入是否连接到交互式终端。测试注入的普通
// io.Reader 视为非终端。
func stdinIsTerminal(stdin io.Reader) bool {
	file, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	fd := file.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

// runInteractive 建立一次数据库连接，并在整个交互会话中复用它。单条 SQL
// 的错误只输出到 stderr，不退出会话也不改变最终退出码。
func runInteractive(
	ctx context.Context,
	opts *cli.Options,
	plan output.Plan,
	stdin io.Reader,
	stdout, stderr io.Writer,
	getenv func(string) string,
	autoCandidates []string,
) int {
	conn, settings, err := openConnection(ctx, opts, getenv, autoCandidates)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	defer func() { _ = conn.Close() }()

	session := repl.NewSession(repl.Config{
		Stdin:       stdin,
		Stderr:      stderr,
		UseReadline: stdinIsTerminal(stdin),
		HistoryFile: repl.DefaultHistoryFile(),
		Prompt:      interactivePrompt(settings),
	})
	err = session.Run(ctx, func(stmtCtx context.Context, rawSQL string) {
		handleInteractiveStatement(stmtCtx, conn, rawSQL, plan, stdout, stderr, opts.AllowWrite)
	})
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	return ExitSuccess
}

// handleInteractiveStatement 规范化并检查一条交互输入的 SQL，然后带取消能力
// 执行、输出结果。任何单条语句的错误都只记录到 stderr。
func handleInteractiveStatement(
	ctx context.Context,
	conn db.Connection,
	rawSQL string,
	plan output.Plan,
	stdout, stderr io.Writer,
	allowWrite bool,
) {
	sqlText, err := sqlscan.Normalize(rawSQL)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return
	}
	if !allowWrite {
		if err := sqlscan.EnsureReadOnly(sqlText); err != nil {
			fmt.Fprintf(stderr, "错误：%v\n", err)
			return
		}
	}

	// 只在当前语句执行期间监听 Ctrl+C，避免影响 readline 在输入阶段对
	// Ctrl+C 的处理。
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)

	var result *db.Result
	canceled, err := executeWithCancel(ctx, signals, func(stmtCtx context.Context) error {
		var execErr error
		result, execErr = conn.Execute(stmtCtx, sqlText)
		return execErr
	})
	if canceled {
		fmt.Fprintln(stderr, "查询已取消")
		return
	}
	if err != nil {
		// 数据库驱动返回的原始错误直接输出，不加 sql-x 的“错误：”前缀，
		// 方便用户区分数据库报错和 sql-x 自身的校验、配置等错误。
		fmt.Fprintln(stderr, err)
		return
	}
	if err := writeResult(result, plan, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
	}
}

// executeWithCancel 调用 fn 执行语句，并在 signals 收到中断信号时取消传给
// fn 的上下文。第一个返回值表示 fn 是否因中断信号而取消（父上下文未取消）；
// 如果 fn 已经成功返回，即使信号同时到达也保留结果并返回 false。
func executeWithCancel(
	ctx context.Context,
	signals <-chan os.Signal,
	fn func(context.Context) error,
) (bool, error) {
	stmtCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	interrupted := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-signals:
			close(interrupted)
			cancel()
		case <-stmtCtx.Done():
		}
	}()

	err := fn(stmtCtx)
	if err == nil {
		cancel()
		<-watcherDone
		return false, nil
	}

	cancel()
	<-watcherDone
	select {
	case <-interrupted:
		if ctx.Err() == nil {
			return true, err
		}
	default:
	}
	return false, err
}
