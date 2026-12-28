package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-isatty"

	"sql-x/internal/cli"
	"sql-x/internal/config"
	"sql-x/internal/db"
	"sql-x/internal/output"
	"sql-x/internal/pager"
	"sql-x/internal/repl"
	"sql-x/internal/sqlscan"
)

// interactivePrompt 生成包含连接标识的主提示符。使用命名连接时同时显示
// 连接名和实际生效的数据库或文件，便于 \use 后立即看到切换结果。提示符中
// 不包含用户名、密码等凭据。
func interactivePrompt(settings *config.Settings) string {
	if settings == nil {
		return repl.PrimaryPrompt
	}
	var label string
	switch {
	case settings.ConnectionName != "" && settings.Driver.IsSQLite():
		label = fmt.Sprintf("%s:%s", settings.ConnectionName, settings.Path)
	case settings.ConnectionName != "" && settings.Database != "":
		label = fmt.Sprintf("%s:%s", settings.ConnectionName, settings.Database)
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

// interactiveSession 保存交互会话期间可变的状态。SQL 执行和元命令切换连接
// 都通过同一个实例更新，避免闭包捕获启动时的固定连接。
type interactiveSession struct {
	conn       db.Connection
	settings   *config.Settings
	scanner    *sqlscan.Scanner
	allowWrite bool
	stdout     io.Writer
	stderr     io.Writer
	setPrompt  func(string)

	pagerMode pagerMode
	stdinTTY  bool
	stdoutTTY bool

	// newPagerScreen 允许测试覆盖查看器屏幕创建失败的回退路径。
	newPagerScreen func() (tcell.Screen, error)
}

// interactivePlan 返回交互模式固定使用的表格输出计划。
func interactivePlan() output.Plan {
	return output.Plan{Format: output.FormatTable, IncludeHeader: true}
}

// applySettings 在成功切换连接后更新设置和提示符。
func (s *interactiveSession) applySettings(settings *config.Settings) {
	s.settings = settings
	if scanner, err := scannerForDriver(settings.Driver); err == nil {
		s.scanner = scanner
	}
	if s.setPrompt != nil {
		s.setPrompt(interactivePrompt(settings))
	}
}

// replaceConnection 用已经建立好的新连接替换当前连接，并关闭旧连接。关闭旧
// 连接失败只打印警告，不回滚已经成功的新连接。
func (s *interactiveSession) replaceConnection(newConn db.Connection, settings *config.Settings) {
	old := s.conn
	s.conn = newConn
	s.applySettings(settings)
	if old != nil {
		if err := old.Close(); err != nil {
			fmt.Fprintf(s.stderr, "警告：关闭旧连接失败：%v\n", err)
		}
	}
}

// runInteractive 建立初始连接并运行交互会话。单条 SQL 或元命令的错误只输出
// 到 stderr，不退出会话也不改变最终退出码。
func runInteractive(
	ctx context.Context,
	opts *cli.Options,
	stdin io.Reader,
	stdout, stderr io.Writer,
	getenv func(string) string,
	autoCandidates []string,
) int {
	settings, err := resolveSettings(opts, getenv, autoCandidates)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	scanner, err := scannerForDriver(settings.Driver)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	conn, err := openSettings(ctx, settings)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	mode := pagerAuto
	if opts.NoPager {
		mode = pagerOff
	}
	state := &interactiveSession{
		conn:       conn,
		settings:   settings,
		scanner:    scanner,
		allowWrite: opts.AllowWrite,
		stdout:     stdout,
		stderr:     stderr,
		pagerMode:  mode,
		stdinTTY:   stdinIsTerminal(stdin),
		stdoutTTY:  stdoutIsTerminal(stdout),
	}
	defer func() {
		if state.conn != nil {
			_ = state.conn.Close()
		}
	}()

	session := repl.NewSession(repl.Config{
		Stdin:       stdin,
		Stderr:      stderr,
		UseReadline: stdinIsTerminal(stdin),
		HistoryFile: repl.DefaultHistoryFile(),
		Prompt:      interactivePrompt(settings),
		MetaHandler: func(stmtCtx context.Context, line string) bool {
			return state.handleMetaLine(stmtCtx, line)
		},
		IsComplete: func(raw string) bool {
			return state.scanner.IsComplete(raw)
		},
	})
	state.setPrompt = session.SetPrompt

	err = session.Run(ctx, func(stmtCtx context.Context, rawSQL string) {
		state.handleStatement(stmtCtx, rawSQL)
	})
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	return ExitSuccess
}

// handleStatement 规范化并检查一条交互输入的 SQL，然后带取消能力执行、输出
// 结果。任何单条语句的错误都只记录到 stderr。
func (s *interactiveSession) handleStatement(ctx context.Context, rawSQL string) {
	sqlText, err := s.scanner.Normalize(rawSQL)
	if err != nil {
		fmt.Fprintf(s.stderr, "错误：%v\n", err)
		return
	}
	if !s.allowWrite {
		if err := s.scanner.CheckReadOnly(sqlText, sqlscan.ReadOnlyOptions{Interactive: true}); err != nil {
			fmt.Fprintf(s.stderr, "错误：%v\n", err)
			return
		}
	}

	// 只在当前语句执行期间监听 Ctrl+C，避免影响 readline 在输入阶段对
	// Ctrl+C 的处理。
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)

	usePager := s.pagerEnabled()
	var result *db.Result
	canceled, err := executeWithCancel(ctx, signals, func(stmtCtx context.Context) error {
		if usePager {
			return s.executePagedStatement(stmtCtx, sqlText)
		}
		var execErr error
		result, execErr = s.conn.Execute(stmtCtx, sqlText)
		return execErr
	})
	if canceled {
		fmt.Fprintln(s.stderr, "查询已取消")
		return
	}
	if err != nil {
		// 数据库驱动返回的原始错误直接输出，不加 sql-x 的“错误：”前缀，
		// 方便用户区分数据库报错和 sql-x 自身的校验、配置等错误。
		fmt.Fprintln(s.stderr, err)
		return
	}
	if usePager {
		return
	}
	if err := writeResult(result, interactivePlan(), s.stdout, s.stderr); err != nil {
		fmt.Fprintf(s.stderr, "错误：%v\n", err)
	}
}

// executePagedStatement 使用游标和全屏查看器执行一条 SQL。用户提前退出时取消
// 查询上下文并等待游标关闭。查看器初始化失败则回退到普通全量输出。
func (s *interactiveSession) executePagedStatement(stmtCtx context.Context, sqlText string) error {
	queryCtx, cancelQuery := context.WithCancel(stmtCtx)
	defer cancelQuery()

	cursor, err := s.conn.Query(queryCtx, sqlText)
	if err != nil {
		return err
	}
	if !cursor.HasRowSet() {
		result := &db.Result{}
		if affected, ok := cursor.RowsAffected(); ok {
			result.RowsAffected = affected
			result.HasRowsAffected = true
		}
		_ = cursor.Close()
		if writeErr := writeResult(result, interactivePlan(), s.stdout, s.stderr); writeErr != nil {
			fmt.Fprintf(s.stderr, "错误：%v\n", writeErr)
		}
		return nil
	}

	outcome, runErr := pager.Run(pager.Config{
		Source:    cursor,
		Context:   stmtCtx,
		Cancel:    cancelQuery,
		NewScreen: s.newPagerScreen,
	})
	if runErr != nil {
		// 屏幕初始化失败时 pager 已把采样行和游标剩余行合并为完整结果。
		if outcome.Fallback == nil {
			return runErr
		}
		if writeErr := writeResult(outcome.Fallback, interactivePlan(), s.stdout, s.stderr); writeErr != nil {
			fmt.Fprintf(s.stderr, "错误：%v\n", writeErr)
			return nil
		}
		return outcome.Error
	}
	if outcome.Interrupted {
		return stmtCtx.Err()
	}
	if outcome.Direct != nil {
		if writeErr := writeResult(outcome.Direct, interactivePlan(), s.stdout, s.stderr); writeErr != nil {
			fmt.Fprintf(s.stderr, "错误：%v\n", writeErr)
		}
		return nil
	}
	reportPagerOutcome(outcome, s.stderr)
	return nil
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
