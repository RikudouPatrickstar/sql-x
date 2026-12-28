package db

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgproto3"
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

// postgresConnConfig 把 sql-x 的连接设置显式转换为 pgx 连接配置。这里不经过
// pgx.ParseConfig，避免合并 libpq 的 PG* 环境变量、~/.postgresql/root.crt、
// .pgpass 和 service 文件；连接参数只来自 sql-x 自身配置。
func postgresConnConfig(cfg Config) (*pgx.ConnConfig, error) {
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, fmt.Errorf("无效的 PostgreSQL 连接设置：端口 %d 超出范围", cfg.Port)
	}
	tlsConfig, fallbacks, err := postgresTLSConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("无效的 PostgreSQL 连接设置：%w", err)
	}

	dialer := &net.Dialer{Timeout: cfg.ConnectTimeout}
	pgConfig := &pgx.ConnConfig{
		Config: pgconn.Config{
			Host:           cfg.Host,
			Port:           uint16(cfg.Port),
			Database:       cfg.Database,
			User:           cfg.User,
			Password:       cfg.Password,
			TLSConfig:      tlsConfig,
			ConnectTimeout: cfg.ConnectTimeout,
			DialFunc:       dialer.DialContext,
			LookupFunc:     net.DefaultResolver.LookupHost,
			BuildFrontend:  pgproto3.NewFrontend,
			BuildContextWatcherHandler: func(pgConn *pgconn.PgConn) ctxwatch.Handler {
				return &pgconn.DeadlineContextWatcherHandler{Conn: pgConn.Conn()}
			},
			RuntimeParams:      map[string]string{},
			Fallbacks:          fallbacks,
			SSLCertMode:        "allow",
			MinProtocolVersion: "3.0",
			MaxProtocolVersion: "3.0",
			ChannelBinding:     "prefer",
			OnPgError: func(_ *pgconn.PgConn, pgErr *pgconn.PgError) bool {
				return !strings.EqualFold(pgErr.Severity, "FATAL")
			},
		},
		StatementCacheCapacity:   512,
		DescriptionCacheCapacity: 512,
		// 使用扩展查询协议，让服务端协议层拒绝一次执行多条语句，作为只读检查
		// 之外的纵深防御。QueryExecModeExec 使用未命名预编译语句，不保留缓存。
		DefaultQueryExecMode: pgx.QueryExecModeExec,
	}
	if err := markParseConfigCreated(pgConfig); err != nil {
		return nil, fmt.Errorf("无效的 PostgreSQL 连接设置：%w", err)
	}
	return pgConfig, nil
}

// postgresTLSConfig 按 sql-x 的 TLS 模式构造 pgx 所需的 TLS 配置和回退配置。
// allow 先尝试明文再回退 TLS，prefer 先尝试 TLS 再回退明文，其余模式只使用
// 主配置；未配置 ca_file 时 verify-ca 和 verify-full 使用系统根证书。
func postgresTLSConfig(cfg Config) (*tls.Config, []*pgconn.FallbackConfig, error) {
	port := uint16(cfg.Port)
	switch cfg.TLSMode {
	case "disable":
		return nil, nil, nil
	case "allow":
		tlsConfig := insecureTLSConfig(cfg.Host)
		return nil, []*pgconn.FallbackConfig{{
			Host:      cfg.Host,
			Port:      port,
			TLSConfig: tlsConfig,
		}}, nil
	case "prefer":
		tlsConfig := insecureTLSConfig(cfg.Host)
		return tlsConfig, []*pgconn.FallbackConfig{{
			Host:      cfg.Host,
			Port:      port,
			TLSConfig: nil,
		}}, nil
	case "require":
		return insecureTLSConfig(cfg.Host), nil, nil
	case "verify-ca":
		tlsConfig, err := verifyCATLSConfig(cfg.Host, cfg.TLSCAFile)
		if err != nil {
			return nil, nil, err
		}
		return tlsConfig, nil, nil
	case "verify-full":
		tlsConfig, err := verifyFullTLSConfig(cfg.Host, cfg.TLSCAFile)
		if err != nil {
			return nil, nil, err
		}
		return tlsConfig, nil, nil
	default:
		return nil, nil, fmt.Errorf("%s 不支持 TLS 模式 %q", DriverPostgres, cfg.TLSMode)
	}
}

// markParseConfigCreated 设置 pgx 和 pgconn 的未导出标记，满足驱动对配置必须
// 由 ParseConfig 创建的内部检查。pgx v5 没有公开的显式构造入口，这里只写入
// 固定版本结构体中的布尔标记，其余字段均由 sql-x 显式填充。
func markParseConfigCreated(pgConfig *pgx.ConnConfig) error {
	if err := setUnexportedBool(&pgConfig.Config, "createdByParseConfig"); err != nil {
		return err
	}
	return setUnexportedBool(pgConfig, "createdByParseConfig")
}

func setUnexportedBool(target any, fieldName string) error {
	value := reflect.ValueOf(target)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("内部错误：配置目标不是结构体指针")
	}
	field := value.Elem().FieldByName(fieldName)
	if !field.IsValid() || field.Kind() != reflect.Bool {
		return fmt.Errorf("当前 pgx 版本缺少 %s 字段", fieldName)
	}
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().SetBool(true)
	return nil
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
