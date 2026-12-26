package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"

	"modernc.org/sqlite"

	"sql-x/internal/sqlscan"
)

// sqliteConnection 封装纯 Go 的 modernc.org/sqlite 驱动。
type sqliteConnection struct {
	db *sql.DB
}

// openSQLite 打开已经存在的 SQLite 数据库文件；":memory:" 创建私有内存数据库。
func openSQLite(ctx context.Context, cfg Config) (Connection, error) {
	if cfg.Path != ":memory:" {
		info, err := os.Stat(cfg.Path)
		if err != nil {
			return nil, fmt.Errorf("无法访问 SQLite 数据库文件 %s：%w", cfg.Path, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("SQLite 数据库路径 %s 是目录，不是数据库文件", cfg.Path)
		}
	}

	connector, err := sqlite.NewConnector(cfg.Path)
	if err != nil {
		return nil, err
	}
	database := sql.OpenDB(connector)
	// 单次调用只执行一条语句；限制为单个连接，确保 ":memory:" 数据库在
	// Ping 与执行语句之间保持同一个内存实例。
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, err
	}
	return &sqliteConnection{db: database}, nil
}

func (c *sqliteConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	return executeCursor(ctx, c.Query, sqlText)
}

var sqliteSQLScanner = mustSQLScanner(sqlscan.DialectSQLite)

func (c *sqliteConnection) Query(ctx context.Context, sqlText string) (Cursor, error) {
	info := sqliteSQLScanner.Analyze(sqlText)
	if sqliteReturnsRows(info) {
		rows, err := c.db.QueryContext(ctx, sqlText)
		if err != nil {
			return nil, err
		}
		return newRowsCursor(rows, sqliteDecodeOptions)
	}

	execResult, err := c.db.ExecContext(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return newExecCursor(resultFromExec(execResult, sqliteReportsAffected(info))), nil
}

func (c *sqliteConnection) Close() error {
	return c.db.Close()
}

// sqliteReturnsRows 判断语句是否应通过 QueryContext 执行，以保留结果集（包括
// 零行结果集）。带 RETURNING 的写语句也会返回行集。
func sqliteReturnsRows(info sqlscan.StatementInfo) bool {
	switch info.FirstKeyword {
	case "SELECT", "VALUES", "TABLE", "EXPLAIN", "PRAGMA":
		return true
	}
	switch info.MainKeyword {
	case "SELECT":
		return true
	case "INSERT", "UPDATE", "DELETE", "REPLACE":
		return info.HasReturning
	default:
		return false
	}
}

// sqliteReportsAffected 判断不返回行集的写语句是否需要报告受影响行数。
func sqliteReportsAffected(info sqlscan.StatementInfo) bool {
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "REPLACE":
		return !info.HasReturning
	default:
		return false
	}
}

var sqliteDecodeOptions = decodeOptions{
	// SQLite 驱动用 string 表示 TEXT，用 []byte 表示 BLOB，因此按扫描后的
	// Go 类型即可区分文本与二进制。
	isBinary: func(_ []byte, _ *sql.ColumnType) bool {
		return true
	},
	formatTime: formatSQLiteTime,
}

// formatSQLiteTime 把驱动对 DATE、TIME、DATETIME 等列解析出的 time.Time
// 还原为常见的 SQL 文本格式。
func formatSQLiteTime(value time.Time, columnType *sql.ColumnType) string {
	switch databaseTypeName(columnType) {
	case "DATE":
		return value.Format("2006-01-02")
	case "TIME":
		return value.Format("15:04:05.999999999")
	default:
		return value.Format("2006-01-02 15:04:05.999999999")
	}
}
