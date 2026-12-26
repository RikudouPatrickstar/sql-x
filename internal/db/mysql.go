package db

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"strings"

	mysql "github.com/go-sql-driver/mysql"

	"sql-x/internal/sqlscan"
)

var (
	mysqlSQLScanner   = mustSQLScanner(sqlscan.DialectMySQL)
	mariadbSQLScanner = mustSQLScanner(sqlscan.DialectMariaDB)
)

// mysqlConnection 通过 go-sql-driver/mysql 访问 MySQL 与 MariaDB。
type mysqlConnection struct {
	db      *sql.DB
	driver  string
	scanner *sqlscan.Scanner
}

func openMySQL(ctx context.Context, cfg Config) (Connection, error) {
	mysqlConfig, err := mysqlConnectorConfig(cfg)
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(mysqlConfig)
	if err != nil {
		return nil, err
	}
	database := sql.OpenDB(connector)
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, err
	}
	scanner := mysqlSQLScanner
	if cfg.Driver == DriverMariaDB {
		scanner = mariadbSQLScanner
	}
	return &mysqlConnection{db: database, driver: cfg.Driver, scanner: scanner}, nil
}

// mysqlConnectorConfig 根据 sql-x 的连接设置构造驱动配置，不使用包含密码的
// DSN 字符串，避免密码出现在驱动解析错误中。
func mysqlConnectorConfig(cfg Config) (*mysql.Config, error) {
	mysqlConfig := mysql.NewConfig()
	mysqlConfig.User = cfg.User
	mysqlConfig.Passwd = cfg.Password
	mysqlConfig.Net = "tcp"
	mysqlConfig.Addr = joinHostPort(cfg.Host, cfg.Port)
	mysqlConfig.DBName = cfg.Database
	mysqlConfig.Timeout = cfg.ConnectTimeout
	mysqlConfig.ParseTime = false
	mysqlConfig.InterpolateParams = false
	mysqlConfig.MultiStatements = false
	mysqlConfig.Collation = "utf8mb4_general_ci"

	tlsConfig, allowFallback, err := mysqlTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	mysqlConfig.TLS = tlsConfig
	mysqlConfig.AllowFallbackToPlaintext = allowFallback
	return mysqlConfig, nil
}

// mysqlTLSConfig 按 sql-x 的 TLS 模式构造 go-sql-driver/mysql 所需配置。
func mysqlTLSConfig(cfg Config) (*tls.Config, bool, error) {
	switch cfg.TLSMode {
	case "disable":
		return nil, false, nil
	case "prefer":
		// 服务器支持 TLS 时加密但不校验证书；不支持时由驱动回退到明文。
		return insecureTLSConfig(cfg.Host), true, nil
	case "require", "verify-ca", "verify-full":
		tlsConfig, err := standardTLSConfig(cfg.Host, cfg.TLSMode, cfg.TLSCAFile)
		if err != nil {
			return nil, false, err
		}
		return tlsConfig, false, nil
	default:
		return nil, false, fmt.Errorf("%s 不支持 TLS 模式 %q", cfg.Driver, cfg.TLSMode)
	}
}

func (c *mysqlConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	return executeCursor(ctx, c.Query, sqlText)
}

func (c *mysqlConnection) Query(ctx context.Context, sqlText string) (Cursor, error) {
	info := c.scanner.Analyze(sqlText)
	if mysqlReturnsRows(info) {
		rows, err := c.db.QueryContext(ctx, sqlText)
		if err != nil {
			return nil, err
		}
		return newRowsCursor(rows, mysqlDecodeOptions)
	}

	execResult, err := c.db.ExecContext(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return newExecCursor(resultFromExec(execResult, mysqlReportsAffected(info))), nil
}

func (c *mysqlConnection) Close() error {
	return c.db.Close()
}

// mysqlReturnsRows 判断语句是否应使用 QueryContext 执行，以保留结果集（包括
// 零行结果集）和 MariaDB 的 RETURNING 结果。
func mysqlReturnsRows(info sqlscan.StatementInfo) bool {
	switch info.FirstKeyword {
	case "SELECT", "VALUES", "TABLE", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "CALL":
		return true
	case "WITH":
		switch info.MainKeyword {
		case "SELECT", "VALUES", "TABLE":
			return true
		}
	}
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "REPLACE":
		return info.HasReturning
	default:
		return false
	}
}

// mysqlReportsAffected 判断不返回行集的写语句是否需要报告受影响行数。
func mysqlReportsAffected(info sqlscan.StatementInfo) bool {
	if info.HasReturning {
		return false
	}
	switch info.MainKeyword {
	case "INSERT", "UPDATE", "DELETE", "REPLACE":
		return true
	default:
		return false
	}
}

var mysqlDecodeOptions = decodeOptions{
	// go-sql-driver 对文本列和二进制列都返回 []byte，需要根据列类型区分。
	// 类型名由驱动按协议中的字符集和类型给出；普通文本、数字、日期都是文本。
	isBinary: func(_ []byte, columnType *sql.ColumnType) bool {
		return isMySQLBinaryType(databaseTypeName(columnType))
	},
}

// isMySQLBinaryType 判断驱动返回的数据库类型名是否属于二进制列。
func isMySQLBinaryType(typeName string) bool {
	switch strings.ToUpper(typeName) {
	case "BINARY", "VARBINARY", "TINYBLOB", "BLOB", "MEDIUMBLOB", "LONGBLOB",
		"BIT", "GEOMETRY", "VECTOR":
		return true
	default:
		return false
	}
}
