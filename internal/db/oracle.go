package db

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	go_ora "github.com/sijms/go-ora/v2"

	"sql-x/internal/sqlscan"
)

// oracleConnection 通过纯 Go 的 go-ora 驱动访问 Oracle。
type oracleConnection struct {
	db *sql.DB
}

func openOracle(ctx context.Context, cfg Config) (Connection, error) {
	dsn, tlsConfig, err := oracleConnConfig(cfg)
	if err != nil {
		return nil, err
	}

	connector := go_ora.NewConnector(dsn)
	if tlsConfig != nil {
		tlsConnector, ok := connector.(interface{ WithTLSConfig(*tls.Config) })
		if !ok {
			return nil, fmt.Errorf("当前 Oracle 驱动不支持自定义 TLS 配置")
		}
		tlsConnector.WithTLSConfig(tlsConfig)
	}

	database := sql.OpenDB(connector)
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, err
	}
	return &oracleConnection{db: database}, nil
}

// oracleConnConfig 构造 Oracle 连接串和可选的 TLS 配置。
//
// go-ora 的 ssl/ssl verify 选项负责决定是否使用 TCPS 以及内置校验行为；
// 自定义 TLSConfig 用于实现 sql-x 的最低 TLS 版本要求和使用自定义 CA。
func oracleConnConfig(cfg Config) (string, *tls.Config, error) {
	options := map[string]string{
		"CONNECT TIMEOUT": strconv.Itoa(int(cfg.ConnectTimeout.Seconds())),
	}
	var tlsConfig *tls.Config

	switch cfg.TLSMode {
	case "disable":
		// 不设置 SSL 选项。
	case "require":
		tlsConfig = insecureTLSConfig(cfg.Host)
		options["SSL"] = "enable"
		options["SSL VERIFY"] = "false"
	case "verify-full":
		var err error
		tlsConfig, err = verifyFullTLSConfig(cfg.Host, cfg.TLSCAFile)
		if err != nil {
			return "", nil, err
		}
		options["SSL"] = "enable"
		options["SSL VERIFY"] = "true"
	default:
		return "", nil, fmt.Errorf("oracle 不支持 TLS 模式 %q", cfg.TLSMode)
	}

	dsn := go_ora.BuildUrl(cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password, options)
	return dsn, tlsConfig, nil
}

func (c *oracleConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	info := sqlscan.Analyze(sqlText)
	if oracleReturnsRows(info) {
		rows, err := c.db.QueryContext(ctx, sqlText)
		if err != nil {
			return nil, err
		}
		return scanRows(rows, oracleDecodeOptions)
	}

	// go-ora 新建连接默认开启自动提交，DML 与匿名 PL/SQL 块会立即生效。
	execResult, err := c.db.ExecContext(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return resultFromExec(execResult, oracleReportsAffected(info)), nil
}

func (c *oracleConnection) Close() error {
	return c.db.Close()
}

// oracleReturnsRows 判断语句是否应通过 QueryContext 执行。Oracle 的
// SELECT、WITH ... SELECT、TABLE(...) 和 VALUES 可以返回行集；DML 即使带有
// RETURNING INTO 也不会通过普通查询返回行集，因此走 Exec 路径。
func oracleReturnsRows(info sqlscan.StatementInfo) bool {
	switch info.MainKeyword {
	case "SELECT", "VALUES", "TABLE":
		return true
	default:
		return false
	}
}

func oracleReportsAffected(info sqlscan.StatementInfo) bool {
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return true
	default:
		return false
	}
}

var oracleDecodeOptions = decodeOptions{
	// go-ora 用 []byte 表示 RAW、LONG RAW，以及内联预取后的 BLOB。
	isBinary: func(_ []byte, columnType *sql.ColumnType) bool {
		return isOracleBinaryType(databaseTypeName(columnType))
	},
	formatTime: formatOracleTime,
}

func isOracleBinaryType(typeName string) bool {
	switch strings.ToUpper(typeName) {
	case "RAW", "LONGRAW", "LONG RAW", "OCIBLOBLOCATOR", "BLOB":
		return true
	default:
		return false
	}
}

// formatOracleTime 把 go-ora 返回的 time.Time 格式化为常见 SQL 文本形式。
// Oracle 的 DATE 类型包含时分秒，TIMESTAMP 类型保留小数秒，带时区的 TIMESTAMP
// 还会附带 UTC 偏移量。
func formatOracleTime(value time.Time, columnType *sql.ColumnType) string {
	return formatOracleTimeByType(value, databaseTypeName(columnType))
}

func formatOracleTimeByType(value time.Time, typeName string) string {
	switch strings.ToUpper(typeName) {
	case "DATE":
		return value.Format("2006-01-02 15:04:05")
	case "TIMESTAMPTZ", "TIMESTAMPTZ_DTY":
		_, offsetSeconds := value.Zone()
		sign := "+"
		if offsetSeconds < 0 {
			sign = "-"
			offsetSeconds = -offsetSeconds
		}
		return fmt.Sprintf("%s%s%02d:%02d",
			value.Format("2006-01-02 15:04:05.999999999"),
			sign, offsetSeconds/3600, (offsetSeconds%3600)/60,
		)
	default:
		// TIMESTAMP、TimeStampDTY、TIMESTAMP WITH LOCAL TIME ZONE 等不带原始
		// 偏移量的类型。
		return value.Format("2006-01-02 15:04:05.999999999")
	}
}
