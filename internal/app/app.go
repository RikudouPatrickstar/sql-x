// Package app 负责串联命令行解析、SQL 检查、配置解析、数据库执行和结果输出。
package app

import (
	"bufio"
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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
	return run(ctx, args, stdin, stdout, stderr, version, nil, config.DefaultCandidates(), stdoutIsTerminal(stdout))
}

// run 允许测试注入环境变量读取函数、自动配置候选路径和标准输出终端标记。
func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	version string,
	getenv func(string) string,
	autoCandidates []string,
	stdoutTTY bool,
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
		fmt.Fprint(stderr, "错误：交互模式不支持 --output，结果固定使用 table 格式\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}
	if interactive && opts.MaxRowsSet {
		fmt.Fprint(stderr, "错误：交互模式不支持 --max-rows\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}
	if interactive && len(opts.Params) > 0 {
		fmt.Fprint(stderr, "错误：交互模式不支持 --param\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}

	defaultFormat := output.FormatCSV
	if interactive || stdoutTTY {
		defaultFormat = output.FormatTable
	}
	plan, err := output.NewPlanWithDefault(opts.Format, opts.FormatSet, opts.Output, opts.OutputSet, opts.NoHeader, defaultFormat)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n使用 sql-x --help 查看用法。\n", err)
		return ExitUsage
	}
	if interactive && plan.Format != output.FormatTable {
		fmt.Fprint(stderr, "错误：交互模式只支持 table 输出格式，其他格式请使用非交互模式\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}
	if !interactive && plan.Format == output.FormatTable && !stdoutTTY {
		fmt.Fprint(stderr, "错误：table 格式仅用于终端展示，当前标准输出不是终端，请使用 --format csv、tsv、json、jsonl（别名 ndjson）、markdown 或 insert\n使用 sql-x --help 查看用法。\n")
		return ExitUsage
	}
	if plan.Format == output.FormatInsert {
		if strings.TrimSpace(opts.InsertTable) == "" {
			fmt.Fprint(stderr, "错误：insert 格式必须通过 --insert-table <TABLE> 指定目标表\n使用 sql-x --help 查看用法。\n")
			return ExitUsage
		}
		plan.InsertTable = opts.InsertTable
		plan.InsertBatch = opts.InsertBatch
	} else {
		if opts.InsertTableSet {
			fmt.Fprint(stderr, "错误：--insert-table 只能与 --format insert 一起使用\n使用 sql-x --help 查看用法。\n")
			return ExitUsage
		}
		if opts.InsertBatchSet {
			fmt.Fprint(stderr, "错误：--insert-batch 只能与 --format insert 一起使用\n使用 sql-x --help 查看用法。\n")
			return ExitUsage
		}
	}
	if !opts.ConnectionSet && !opts.DriverSet {
		fmt.Fprint(stderr, "错误：必须指定数据库连接：请使用 --connection <NAME> 或 --driver <DRIVER>\n使用 sql-x --help 查看用法。\n")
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
	dialect, err := dialectForDriver(settings.Driver)
	if err != nil {
		fmt.Fprintf(stderr, "错误：%v\n", err)
		return ExitFailure
	}
	plan.Dialect = dialect
	scanner, err := sqlscan.NewScanner(dialect)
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

	cursor, err := conn.Query(ctx, sqlText)
	if err != nil {
		// 数据库驱动返回的原始错误直接输出，不加 sql-x 的“错误：”前缀。
		fmt.Fprintln(stderr, err)
		return ExitFailure
	}
	defer func() { _ = cursor.Close() }()

	rows, truncated, dbErr, writeErr := runCursorOutput(cursor, plan, opts.MaxRows, opts.MaxRowsSet, stdout)
	if dbErr != nil {
		fmt.Fprintln(stderr, dbErr)
		return ExitFailure
	}
	if writeErr != nil {
		fmt.Fprintf(stderr, "错误：%v\n", writeErr)
		return ExitFailure
	}
	fmt.Fprintln(stderr, resultSummary(cursor, rows, truncated))
	return ExitSuccess
}

// resultSummary 根据游标类型和已输出行数生成状态摘要。
func resultSummary(cursor db.Cursor, rows int, truncated bool) string {
	if cursor.HasRowSet() {
		if truncated {
			return fmt.Sprintf("返回前 %d 行（已达到 --max-rows 上限）", rows)
		}
		return fmt.Sprintf("返回 %d 行", rows)
	}
	result := &db.Result{}
	if affected, ok := cursor.RowsAffected(); ok {
		result.RowsAffected = affected
		result.HasRowsAffected = true
	}
	return result.Summary()
}

// runCursorOutput 读取游标并写出结果。table 格式先收集完整结果再渲染，其余
// 格式逐行流式写出。文件输出使用同目录临时文件，全部成功后再替换目标文件。
// 返回值分别区分数据库读取错误和输出写入错误。
func runCursorOutput(cursor db.Cursor, plan output.Plan, maxRows int, maxRowsSet bool, stdout io.Writer) (rows int, truncated bool, dbErr, writeErr error) {
	if !cursor.HasRowSet() {
		return 0, false, nil, nil
	}

	if !plan.WriteToFile {
		buffered := bufio.NewWriter(stdout)
		if plan.Format == output.FormatTable {
			result, trunc, err := collectTableResult(cursor, maxRows, maxRowsSet)
			if err != nil {
				return 0, false, err, nil
			}
			rows, truncated = len(result.Rows), trunc
			if err := output.WriteResult(buffered, result, plan); err != nil {
				return rows, truncated, nil, fmt.Errorf("写入标准输出失败：%w", err)
			}
		} else {
			rows, truncated, dbErr, writeErr = streamCursorTo(cursor, plan, maxRows, maxRowsSet, buffered)
			if dbErr != nil {
				_ = buffered.Flush()
				return rows, truncated, dbErr, nil
			}
			if writeErr != nil {
				return rows, truncated, nil, fmt.Errorf("写入标准输出失败：%w", writeErr)
			}
		}
		if err := buffered.Flush(); err != nil {
			return rows, truncated, nil, fmt.Errorf("刷新标准输出失败：%w", err)
		}
		return rows, truncated, nil, nil
	}

	file, tempPath, err := createTempOutputFile(plan.OutputPath)
	if err != nil {
		return 0, false, nil, fmt.Errorf("创建输出文件 %s 失败：%w", plan.OutputPath, err)
	}
	removeTemp := func() {
		_ = file.Close()
		_ = os.Remove(tempPath)
	}
	buffered := bufio.NewWriter(file)
	switch {
	case plan.Format == output.FormatTable:
		result, trunc, err := collectTableResult(cursor, maxRows, maxRowsSet)
		if err != nil {
			removeTemp()
			return 0, false, err, nil
		}
		rows, truncated = len(result.Rows), trunc
		if err := output.WriteResult(buffered, result, plan); err != nil {
			removeTemp()
			return rows, truncated, nil, fmt.Errorf("写入输出文件 %s 失败：%w", plan.OutputPath, err)
		}
	default:
		rows, truncated, dbErr, writeErr = streamCursorTo(cursor, plan, maxRows, maxRowsSet, buffered)
		if dbErr != nil {
			removeTemp()
			return rows, truncated, dbErr, nil
		}
		if writeErr != nil {
			removeTemp()
			return rows, truncated, nil, fmt.Errorf("写入输出文件 %s 失败：%w", plan.OutputPath, writeErr)
		}
	}
	if err := buffered.Flush(); err != nil {
		removeTemp()
		return rows, truncated, nil, fmt.Errorf("写入输出文件 %s 失败：%w", plan.OutputPath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return rows, truncated, nil, fmt.Errorf("关闭输出文件 %s 失败：%w", plan.OutputPath, err)
	}
	if err := renameOutputFile(tempPath, plan.OutputPath); err != nil {
		_ = os.Remove(tempPath)
		return rows, truncated, nil, fmt.Errorf("替换输出文件 %s 失败：%w", plan.OutputPath, err)
	}
	return rows, truncated, nil, nil
}

// createTempOutputFile 在目标文件同目录创建临时文件，沿用目标文件已有权限，
// 目标不存在时按默认 umask 创建。临时文件名包含随机后缀，避免与现有文件冲突。
func createTempOutputFile(outputPath string) (*os.File, string, error) {
	dir := filepath.Dir(outputPath)
	base := filepath.Base(outputPath)
	var random [8]byte
	for attempt := 0; attempt < 100; attempt++ {
		if _, err := cryptorand.Read(random[:]); err != nil {
			return nil, "", err
		}
		tempPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%x", base, random[:]))
		file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err == nil {
			if info, statErr := os.Stat(outputPath); statErr == nil && info.Mode().IsRegular() {
				_ = file.Chmod(info.Mode().Perm())
			}
			return file, tempPath, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("无法生成唯一的临时文件名")
}

// renameOutputFile 在 Windows 上目标文件已存在时先移除目标再重命名，保证覆盖
// 输出能够成功。其他平台直接使用原子重命名。
func renameOutputFile(tempPath, outputPath string) error {
	err := os.Rename(tempPath, outputPath)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	if removeErr := os.Remove(outputPath); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
		return err
	}
	return os.Rename(tempPath, outputPath)
}

// collectTableResult 读取全部行供 table 渲染，并在达到 --max-rows 上限时
// 再读取一行判断结果是否被截断。
func collectTableResult(cursor db.Cursor, maxRows int, maxRowsSet bool) (*db.Result, bool, error) {
	result := &db.Result{Columns: append([]string(nil), cursor.Columns()...)}
	for {
		row, ok, err := cursor.Next()
		if err != nil {
			return nil, false, err
		}
		if !ok {
			return result, false, nil
		}
		if maxRowsSet && len(result.Rows) >= maxRows {
			return result, true, nil
		}
		result.Rows = append(result.Rows, row)
	}
}

// streamCursorTo 使用流式写入器逐行输出结果。返回值区分数据库读取错误和
// 输出写入错误，并报告是否因达到 --max-rows 上限而提前停止。
func streamCursorTo(cursor db.Cursor, plan output.Plan, maxRows int, maxRowsSet bool, w io.Writer) (rows int, truncated bool, dbErr, writeErr error) {
	writer, err := output.NewStreamWriter(w, plan)
	if err != nil {
		return 0, false, nil, err
	}
	if err := writer.Begin(cursor.Columns(), cursor.ColumnTypes()); err != nil {
		return 0, false, nil, err
	}
	for {
		row, ok, err := cursor.Next()
		if err != nil {
			return rows, false, err, nil
		}
		if !ok {
			break
		}
		if maxRowsSet && rows >= maxRows {
			truncated = true
			break
		}
		if err := writer.WriteRow(row); err != nil {
			return rows, truncated, nil, err
		}
		rows++
	}
	if err := writer.End(); err != nil {
		return rows, truncated, nil, err
	}
	return rows, truncated, nil, nil
}

// resolveSettings 解析命令行选项、配置文件和默认值，不建立数据库连接。
func resolveSettings(
	opts *cli.Options,
	getenv func(string) string,
	autoCandidates []string,
) (*config.Settings, error) {
	return config.Resolve(opts.Overrides(), getenv, autoCandidates)
}

// dialectForDriver 把配置中的驱动映射为 SQL 方言，供扫描器和输出格式复用。
func dialectForDriver(driver config.Driver) (sqlscan.Dialect, error) {
	switch driver {
	case config.DriverPostgres:
		return sqlscan.DialectPostgres, nil
	case config.DriverMySQL:
		return sqlscan.DialectMySQL, nil
	case config.DriverMariaDB:
		return sqlscan.DialectMariaDB, nil
	case config.DriverSQLite:
		return sqlscan.DialectSQLite, nil
	case config.DriverSQLServer:
		return sqlscan.DialectSQLServer, nil
	case config.DriverOracle:
		return sqlscan.DialectOracle, nil
	default:
		return "", fmt.Errorf("不支持的数据库驱动 %q", driver)
	}
}

// scannerForDriver 返回驱动对应的 SQL 方言扫描器。
func scannerForDriver(driver config.Driver) (*sqlscan.Scanner, error) {
	dialect, err := dialectForDriver(driver)
	if err != nil {
		return nil, err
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

// loadSQL 根据输入来源读取、替换参数并按目标方言规范化 SQL。
func loadSQL(opts *cli.Options, stdin io.Reader, scanner *sqlscan.Scanner) (string, error) {
	if opts.ExecuteSet {
		return scanner.NormalizeInlineWithParams(opts.Execute, opts.Params)
	}
	return scanner.ReadWithParams(opts.SQLFile, stdin, opts.Params)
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
