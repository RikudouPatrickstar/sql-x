// Package app 负责串联命令行解析、SQL 检查、配置解析、数据库执行和结果输出。
package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"

	"sql-x/internal/cli"
	"sql-x/internal/config"
	"sql-x/internal/db"
	"sql-x/internal/output"
	"sql-x/internal/sqlscan"
)

// 进程退出码。
const (
	ExitSuccess = 0
	ExitFailure = 1
	ExitUsage   = 2
)

// Run 是命令行入口的实际执行函数。version 由构建时的 -ldflags 注入。
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, version string) int {
	return run(ctx, args, stdin, stdout, stderr, version, nil, config.DefaultCandidates())
}

// run 允许测试注入环境变量读取函数和自动配置候选路径。
func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	version string,
	getenv func(string) string,
	autoCandidates []string,
) int {
	opts, err := cli.Parse(args)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n使用 sql-x --help 查看用法。\n", err)
		return ExitUsage
	}
	if opts.Help {
		fmt.Fprint(stdout, cli.HelpText())
		return ExitSuccess
	}
	if opts.Version {
		fmt.Fprintf(stdout, "sql-x version %s\n", version)
		return ExitSuccess
	}

	interactive := opts.Interactive
	if !interactive && !opts.HasSQLFile && !opts.ExecuteSet {
		if stdinIsTerminal(stdin) {
			// 未提供 SQL 输入且标准输入是终端时自动进入交互模式。
			interactive = true
		} else {
			fmt.Fprint(stderr, "错误：必须提供一个 SQL 文件（- 表示标准输入）、--execute <SQL> 或 --interactive 中的一项\n使用 sql-x --help 查看用法。\n")
			return ExitUsage
		}
	}
	if interactive && opts.OutputSet {
		fmt.Fprint(stderr, "错误：交互模式不支持 --output，查询结果会直接输出到屏幕\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}

	plan, err := output.NewPlan(opts.Format, opts.FormatSet, opts.Output, opts.OutputSet, opts.NoHeader)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n使用 sql-x --help 查看用法。\n", err)
		return ExitUsage
	}
	if interactive && plan.Format != output.FormatTable {
		fmt.Fprint(stderr, "错误：交互模式只支持 table 输出格式，其他格式请使用非交互模式\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}
	if interactive {
		return runInteractive(ctx, opts, stdin, stdout, stderr, getenv, autoCandidates)
	}

	// 先解析连接设置以获得数据库方言，再完成 SQL 规范化与只读检查。
	// 整个校验过程都在建立数据库连接之前完成。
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
	sqlText, err := loadSQL(opts, stdin, scanner)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	if !opts.AllowWrite {
		if err := scanner.EnsureReadOnly(sqlText); err != nil {
			fmt.Fprintf(stderr, "错误：%v\n", err)
			return ExitFailure
		}
	}

	conn, err := openSettings(ctx, settings)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	defer func() { _ = conn.Close() }()

	result, err := conn.Execute(ctx, sqlText)
	if err != nil {
		// 数据库驱动返回的原始错误直接输出，不加 sql-x 的“错误：”前缀。
		fmt.Fprintln(stderr, err)
		return ExitFailure
	}
	if err := writeResult(result, plan, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	return ExitSuccess
}

// resolveSettings 解析命令行选项、配置文件和默认值，不建立数据库连接。
func resolveSettings(
	opts *cli.Options,
	getenv func(string) string,
	autoCandidates []string,
) (*config.Settings, error) {
	return config.Resolve(opts.Overrides(), getenv, autoCandidates)
}

// scannerForDriver 返回驱动对应的 SQL 方言扫描器。
func scannerForDriver(driver config.Driver) (*sqlscan.Scanner, error) {
	var dialect sqlscan.Dialect
	switch driver {
	case config.DriverPostgres:
		dialect = sqlscan.DialectPostgres
	case config.DriverMySQL:
		dialect = sqlscan.DialectMySQL
	case config.DriverMariaDB:
		dialect = sqlscan.DialectMariaDB
	case config.DriverSQLite:
		dialect = sqlscan.DialectSQLite
	case config.DriverSQLServer:
		dialect = sqlscan.DialectSQLServer
	case config.DriverOracle:
		dialect = sqlscan.DialectOracle
	default:
		return nil, fmt.Errorf("不支持的数据库驱动 %q", driver)
	}
	return sqlscan.NewScanner(dialect)
}

// openSettings 按已经解析完成的连接设置建立连接。交互模式切换数据库或命名
// 连接时复用同一路径，确保 TLS、超时等驱动参数的处理保持一致。
func openSettings(ctx context.Context, settings *config.Settings) (db.Connection, error) {
	return db.Open(ctx, db.Config{
		Driver:         string(settings.Driver),
		Host:           settings.Host,
		Port:           settings.Port,
		User:           settings.User,
		Password:       settings.Password,
		Database:       settings.Database,
		Path:           settings.Path,
		TLSMode:        string(settings.TLS.Mode),
		TLSCAFile:      settings.TLS.CAFile,
		ConnectTimeout: settings.ConnectTimeout,
	})
}

// writeResult 写出单条语句的结果并把状态摘要写入 stderr。
func writeResult(result *db.Result, plan output.Plan, stdout, stderr io.Writer) error {
	if err := writeOutput(result, plan, stdout); err != nil {
		return err
	}
	fmt.Fprintln(stderr, result.Summary())
	return nil
}

// loadSQL 根据输入来源读取并按目标方言规范化 SQL。
func loadSQL(opts *cli.Options, stdin io.Reader, scanner *sqlscan.Scanner) (string, error) {
	if opts.ExecuteSet {
		return scanner.NormalizeInline(opts.Execute)
	}
	return scanner.Read(opts.SQLFile, stdin)
}

// writeOutput 把结果写入标准输出或文件；文件已存在时会被覆盖。
func writeOutput(result *db.Result, plan output.Plan, stdout io.Writer) error {
	if !plan.WriteToFile {
		buffered := bufio.NewWriter(stdout)
		if err := output.WriteResult(buffered, result, plan); err != nil {
			return fmt.Errorf("写入标准输出失败：%w", err)
		}
		if err := buffered.Flush(); err != nil {
			return fmt.Errorf("刷新标准输出失败：%w", err)
		}
		return nil
	}

	file, err := os.Create(plan.OutputPath)
	if err != nil {
		return fmt.Errorf("创建输出文件 %s 失败：%w", plan.OutputPath, err)
	}

	buffered := bufio.NewWriter(file)
	writeErr := output.WriteResult(buffered, result, plan)
	if writeErr == nil {
		writeErr = buffered.Flush()
	}
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("写入输出文件 %s 失败：%w", plan.OutputPath, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("关闭输出文件 %s 失败：%w", plan.OutputPath, closeErr)
	}
	return nil
}
