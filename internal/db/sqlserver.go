package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"sql-x/internal/sqlscan"
)

// sqlServerConnection 通过 microsoft/go-mssqldb 访问 SQL Server。
type sqlServerConnection struct {
	db *sql.DB
}

func openSQLServer(ctx context.Context, cfg Config) (Connection, error) {
	primary, fallback, err := sqlServerConnConfigs(cfg)
	if err != nil {
		return nil, err
	}

	database, primaryErr := openSQLServerDB(ctx, primary)
	if primaryErr == nil {
		return &sqlServerConnection{db: database}, nil
	}

	// prefer 模式先尝试完整加密；服务器不支持加密等情况下回退到仅登录包加密。
	if fallback != nil {
		database, fallbackErr := openSQLServerDB(ctx, *fallback)
		if fallbackErr == nil {
			return &sqlServerConnection{db: database}, nil
		}
		return nil, errors.Join(
			fmt.Errorf("TLS 连接失败：%w", primaryErr),
			fmt.Errorf("回退连接失败：%w", fallbackErr),
		)
	}
	return nil, primaryErr
}

func openSQLServerDB(ctx context.Context, config msdsn.Config) (*sql.DB, error) {
	connector := mssql.NewConnectorConfig(config)
	database := sql.OpenDB(connector)
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, err
	}
	return database, nil
}

// sqlServerConnConfigs 构造 SQL Server 驱动配置。prefer 模式返回一个非 nil 的
// fallback 配置，表示完整加密失败时回退到仅登录包加密（EncryptionOff）。
func sqlServerConnConfigs(cfg Config) (msdsn.Config, *msdsn.Config, error) {
	base := msdsn.Config{
		Host:        cfg.Host,
		Port:        uint64(cfg.Port),
		Database:    cfg.Database,
		User:        cfg.User,
		Password:    cfg.Password,
		DialTimeout: cfg.ConnectTimeout,
		ConnTimeout: cfg.ConnectTimeout,
		AppName:     "sql-x",
		Protocols:   []string{"tcp"},
		// GuidConversion 把 UNIQUEIDENTIFIER 的 SQL Server 混合字节序转换为标准
		// RFC 字节序，便于直接输出规范的 UUID 字符串。
		Encoding: msdsn.EncodeParameters{Timezone: time.UTC, GuidConversion: true},
	}

	switch cfg.TLSMode {
	case "disable":
		base.Encryption = msdsn.EncryptionDisabled
		return base, nil, nil

	case "prefer":
		base.Encryption = msdsn.EncryptionRequired
		base.TLSConfig = insecureTLSConfig(cfg.Host)

		fallback := base
		fallback.Encryption = msdsn.EncryptionOff
		// EncryptionOff 仍会加密登录包，因此同样配置不校验证书的 TLS。
		fallback.TLSConfig = insecureTLSConfig(cfg.Host)
		return base, &fallback, nil

	case "require", "verify-ca", "verify-full":
		tlsConfig, err := standardTLSConfig(cfg.Host, cfg.TLSMode, cfg.TLSCAFile)
		if err != nil {
			return msdsn.Config{}, nil, err
		}
		base.Encryption = msdsn.EncryptionRequired
		base.TLSConfig = tlsConfig
		return base, nil, nil

	default:
		return msdsn.Config{}, nil, fmt.Errorf("sqlserver 不支持 TLS 模式 %q", cfg.TLSMode)
	}
}

func (c *sqlServerConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	return executeCursor(ctx, c.Query, sqlText)
}

var sqlServerSQLScanner = mustSQLScanner(sqlscan.DialectSQLServer)

func (c *sqlServerConnection) Query(ctx context.Context, sqlText string) (Cursor, error) {
	info := sqlServerSQLScanner.Analyze(sqlText)
	if sqlServerIsDML(info) {
		// 常见 DML 走 Exec 以获取受影响行数；该路径不保留 OUTPUT 子句等返回的行集。
		execResult, err := c.db.ExecContext(ctx, sqlText)
		if err != nil {
			return nil, err
		}
		return newExecCursor(resultFromExec(execResult, true)), nil
	}

	// 其余语句走查询路径，保留结果集（包括零行结果集）以及列元数据。
	rows, err := c.db.QueryContext(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return newRowsCursor(rows, sqlServerDecodeOptions)
}

func (c *sqlServerConnection) Close() error {
	return c.db.Close()
}

// sqlServerIsDML 判断语句是否属于常见的数据修改语句。
func sqlServerIsDML(info sqlscan.StatementInfo) bool {
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "MERGE", "TRUNCATE":
		return true
	default:
		return false
	}
}

var sqlServerDecodeOptions = decodeOptions{
	// 驱动把 DECIMAL、MONEY、UNIQUEIDENTIFIER 等也返回为 []byte 文本，因此不能
	// 仅凭 []byte 判断二进制，需要根据列类型名区分。
	isBinary: func(_ []byte, columnType *sql.ColumnType) bool {
		return isSQLServerBinaryType(databaseTypeName(columnType))
	},
	formatBytes: func(raw []byte, columnType *sql.ColumnType) (Value, bool, error) {
		if strings.ToUpper(databaseTypeName(columnType)) == "UNIQUEIDENTIFIER" && len(raw) == 16 {
			return TextValue(formatUUIDBytes(raw)), true, nil
		}
		return Value{}, false, nil
	},
	formatTime: formatSQLServerTime,
}

// formatUUIDBytes 把 16 字节的标准顺序 UUID 格式化为小写带连字符的字符串。
func formatUUIDBytes(raw []byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

func isSQLServerBinaryType(typeName string) bool {
	switch strings.ToUpper(typeName) {
	case "BINARY", "VARBINARY", "IMAGE":
		return true
	default:
		return false
	}
}

// formatSQLServerTime 把 go-mssqldb 返回的 time.Time 格式化为常见 SQL 文本形式。
func formatSQLServerTime(value time.Time, columnType *sql.ColumnType) string {
	return formatSQLServerTimeByType(value, databaseTypeName(columnType))
}

func formatSQLServerTimeByType(value time.Time, typeName string) string {
	switch strings.ToUpper(typeName) {
	case "DATE":
		return value.Format("2006-01-02")
	case "TIME":
		return value.Format("15:04:05.9999999")
	case "DATETIMEOFFSET":
		_, offsetSeconds := value.Zone()
		sign := "+"
		if offsetSeconds < 0 {
			sign = "-"
			offsetSeconds = -offsetSeconds
		}
		return fmt.Sprintf("%s%s%02d:%02d",
			value.Format("2006-01-02 15:04:05.9999999"),
			sign, offsetSeconds/3600, (offsetSeconds%3600)/60,
		)
	default:
		return value.Format("2006-01-02 15:04:05.9999999")
	}
}
