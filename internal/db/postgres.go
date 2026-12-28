package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"sql-x/internal/sqlscan"
)

// postgresConnection 通过标准 database/sql 与 pgx/v5/stdlib 驱动执行 SQL。
type postgresConnection struct {
	db *sql.DB
}

func openPostgres(ctx context.Context, cfg Config) (Connection, error) {
	pgConfig, err := postgresConnConfig(cfg)
	if err != nil {
		return nil, err
	}
	database := stdlib.OpenDB(*pgConfig)
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, err
	}
	return &postgresConnection{db: database}, nil
}

// postgresConnConfig 把 sql-x 的连接设置转换为 pgx 连接配置。配置通过标准
// URL 形式交给 pgx 解析，以便复用其 sslmode、sslrootcert 和多主机回退逻辑。
func postgresConnConfig(cfg Config) (*pgx.ConnConfig, error) {
	u := &url.URL{
		Scheme: "postgresql",
		Host:   joinHostPort(cfg.Host, cfg.Port),
		Path:   "/" + cfg.Database,
		User:   url.UserPassword(cfg.User, cfg.Password),
	}
	query := u.Query()
	query.Set("sslmode", cfg.TLSMode)
	if cfg.TLSCAFile != "" && (cfg.TLSMode == "verify-ca" || cfg.TLSMode == "verify-full") {
		query.Set("sslrootcert", cfg.TLSCAFile)
	}
	query.Set("connect_timeout", strconv.Itoa(int(cfg.ConnectTimeout.Seconds())))
	u.RawQuery = query.Encode()

	pgConfig, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("无效的 PostgreSQL 连接设置：%w", err)
	}
	pgConfig.ConnectTimeout = cfg.ConnectTimeout
	// 使用扩展查询协议，让服务端协议层拒绝一次执行多条语句，作为只读检查
	// 之外的纵深防御。QueryExecModeExec 使用未命名预编译语句，不保留缓存。
	pgConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	return pgConfig, nil
}

func (c *postgresConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	return executeCursor(ctx, c.Query, sqlText)
}

var postgresSQLScanner = mustSQLScanner(sqlscan.DialectPostgres)

func (c *postgresConnection) Query(ctx context.Context, sqlText string) (Cursor, error) {
	info := postgresSQLScanner.Analyze(sqlText)
	if postgresReturnsRows(info) {
		rows, err := c.db.QueryContext(ctx, sqlText)
		if err != nil {
			return nil, err
		}
		return newRowsCursor(rows, postgresDecodeOptions)
	}

	execResult, err := c.db.ExecContext(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return newExecCursor(resultFromExec(execResult, postgresReportsAffected(info))), nil
}

func (c *postgresConnection) Close() error {
	return c.db.Close()
}

// postgresReturnsRows 判断语句是否应使用 QueryContext 执行，以保留结果集
// （包括零行结果集）以及 INSERT/UPDATE/DELETE/MERGE 的 RETURNING 结果。
func postgresReturnsRows(info sqlscan.StatementInfo) bool {
	switch info.FirstKeyword {
	case "SELECT", "VALUES", "TABLE", "SHOW", "EXPLAIN", "DESCRIBE", "DESC", "CALL":
		return true
	case "WITH":
		switch info.MainKeyword {
		case "SELECT", "VALUES", "TABLE":
			return true
		}
	}
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return info.HasReturning
	default:
		return false
	}
}

// postgresReportsAffected 判断不返回行集的写语句是否需要报告受影响行数。
func postgresReportsAffected(info sqlscan.StatementInfo) bool {
	if info.HasReturning {
		return false
	}
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return true
	default:
		return false
	}
}

var postgresDecodeOptions = decodeOptions{
	// pgx stdlib 已把 bytea 解码为原始字节，按列类型名识别为二进制单元格即可。
	isBinary: func(_ []byte, columnType *sql.ColumnType) bool {
		return strings.EqualFold(databaseTypeName(columnType), "BYTEA")
	},
	formatTime: formatPostgresTime,
}

// formatPostgresTime 把 pgx stdlib 返回的 time.Time 格式化为常见 SQL 文本形式。
// timestamptz 统一转换为 UTC 输出，避免输出结果随运行机器的本地时区变化。
func formatPostgresTime(value time.Time, columnType *sql.ColumnType) string {
	return formatPostgresTimeByType(value, databaseTypeName(columnType))
}

func formatPostgresTimeByType(value time.Time, typeName string) string {
	switch strings.ToUpper(typeName) {
	case "DATE":
		return value.Format("2006-01-02")
	case "TIMESTAMPTZ":
		return value.UTC().Format("2006-01-02 15:04:05.999999999+00:00")
	default:
		return value.Format("2006-01-02 15:04:05.999999999")
	}
}
