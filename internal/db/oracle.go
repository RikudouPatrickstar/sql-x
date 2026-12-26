package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	oracle "github.com/oracle/go-oracledb/v26/oracle"
	oracleconfig "github.com/oracle/go-oracledb/v26/oracle/config"
	ojson "github.com/oracle/go-oracledb/v26/oracle/datatype/json"

	"sql-x/internal/sqlscan"
)

// oracleConnection 通过 Oracle 官方纯 Go 驱动 go-oracledb 访问 Oracle。
type oracleConnection struct {
	db        *sql.DB
	walletDir string
}

func openOracle(ctx context.Context, cfg Config) (Connection, error) {
	driverConfig, walletDir, err := oracleDriverConfig(cfg)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		if walletDir != "" {
			_ = os.RemoveAll(walletDir)
		}
	}

	ensureStandardFlagsParsed()
	connector, err := oracle.NewOracleConnector(driverConfig)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("创建 Oracle 连接器失败：%w", err)
	}

	database := sql.OpenDB(connector)
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		cleanup()
		return nil, err
	}
	return &oracleConnection{db: database, walletDir: walletDir}, nil
}

// standardFlagsOnce 确保只对标准库全局 flag 做一次“标记已解析”处理。
var standardFlagsOnce sync.Once

// ensureStandardFlagsParsed 阻止 Oracle 官方驱动在首次创建连接器时调用
// flag.Parse() 解析 os.Args。sql-x 使用 pflag 自行解析命令行参数，如果不提前
// 标记标准 flag 已解析，驱动会把 sql-x 的选项（如 -i、--driver 等）当作自己
// 的未知 flag 并直接终止进程。
func ensureStandardFlagsParsed() {
	standardFlagsOnce.Do(func() {
		if !flag.Parsed() {
			_ = flag.CommandLine.Parse([]string{})
		}
	})
}

// oracleDriverConfig 把 sql-x 的连接设置转换为 Oracle 官方驱动配置。
//
// 官方驱动没有直接暴露自定义 tls.Config 的入口：TCPS 始终校验证书链，信任来源
// 为系统根证书或 WalletLocation 目录下的 ewallet.pem。因此：
//   - disable：使用 TCP；
//   - require：使用 TCPS 并关闭服务器 DN 匹配，但证书链仍由系统根证书校验；
//   - verify-full：使用 TCPS 并开启服务器 DN 匹配；配置了 tls.ca_file 时把 CA
//     文件放入临时 wallet 目录作为 ewallet.pem，否则使用系统根证书。
//
// 返回的 walletDir 非空时由调用方在连接关闭后清理。
func oracleDriverConfig(cfg Config) (*oracleconfig.OracleDriverConfig, string, error) {
	protocol := "TCP"
	security := ""
	var walletDir string

	switch cfg.TLSMode {
	case "disable":
	case "require":
		protocol = "TCPS"
		security = "(SECURITY=(SSL_SERVER_DN_MATCH=NO))"
	case "verify-full":
		protocol = "TCPS"
		security = "(SECURITY=(SSL_SERVER_DN_MATCH=YES))"
		if cfg.TLSCAFile != "" {
			dir, err := stageOracleWallet(cfg.TLSCAFile)
			if err != nil {
				return nil, "", err
			}
			walletDir = dir
		}
	default:
		return nil, "", fmt.Errorf("oracle 不支持 TLS 模式 %q", cfg.TLSMode)
	}

	connectTimeout := int(cfg.ConnectTimeout / time.Second)
	if connectTimeout < 1 {
		connectTimeout = 1
	}

	driverConfig := oracle.NewOracleDriverConfig()
	driverConfig.ConnectDescriptor = fmt.Sprintf(
		"(DESCRIPTION=(ADDRESS=(PROTOCOL=%s)(HOST=%s)(PORT=%d))(CONNECT_DATA=(SERVICE_NAME=%s))%s)",
		protocol, cfg.Host, cfg.Port, cfg.Database, security,
	)
	driverConfig.Credentials.User = cfg.User
	driverConfig.Credentials.Password = cfg.Password
	driverConfig.ConnectionProperties.ConnectTimeout = connectTimeout
	driverConfig.ConnectionProperties.TransportConnectTimeout = connectTimeout
	if walletDir != "" {
		driverConfig.ConnectionProperties.WalletLocation = walletDir
	}
	return driverConfig, walletDir, nil
}

// stageOracleWallet 将单个 PEM CA 文件复制为官方驱动可识别的 ewallet.pem。
func stageOracleWallet(caFile string) (string, error) {
	// 复用公共 CA 加载逻辑，保证错误信息与 PEM 校验行为一致。
	if _, err := loadRootCAs(caFile); err != nil {
		return "", err
	}
	pemData, err := os.ReadFile(caFile)
	if err != nil {
		return "", fmt.Errorf("读取 CA 证书文件 %s 失败：%w", caFile, err)
	}
	dir, err := os.MkdirTemp("", "sql-x-oracle-wallet-")
	if err != nil {
		return "", fmt.Errorf("创建 Oracle 临时 wallet 目录失败：%w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ewallet.pem"), pemData, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("写入 Oracle 临时 wallet 失败：%w", err)
	}
	return dir, nil
}

func (c *oracleConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	return executeCursor(ctx, c.Query, sqlText)
}

var oracleSQLScanner = mustSQLScanner(sqlscan.DialectOracle)

func (c *oracleConnection) Query(ctx context.Context, sqlText string) (Cursor, error) {
	info := oracleSQLScanner.Analyze(sqlText)
	if oracleReturnsRows(info) {
		rows, err := c.db.QueryContext(ctx, sqlText)
		if err != nil {
			return nil, err
		}
		return newRowsCursor(rows, oracleDecodeOptions)
	}

	execResult, err := c.db.ExecContext(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return newExecCursor(resultFromExec(execResult, oracleReportsAffected(info))), nil
}

func (c *oracleConnection) Close() error {
	err := c.db.Close()
	if c.walletDir != "" {
		if removeErr := os.RemoveAll(c.walletDir); err == nil {
			err = removeErr
		}
	}
	return err
}

// oracleReturnsRows 判断语句是否应使用 QueryContext 执行。Oracle 的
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
	// 官方驱动按列类型把 RAW、LONG RAW、BLOB 返回为 []byte；JSON 列同样返回
	// []byte，但内容是 OSON 二进制，需要单独转换为 JSON 文本。
	isBinary: func(_ []byte, columnType *sql.ColumnType) bool {
		return isOracleBinaryType(databaseTypeName(columnType))
	},
	formatBytes: func(raw []byte, columnType *sql.ColumnType) (Value, bool, error) {
		if strings.EqualFold(databaseTypeName(columnType), "JSON") {
			var document ojson.JSON
			if err := document.Scan(raw); err != nil {
				return Value{}, false, fmt.Errorf("解析 Oracle JSON 值失败：%w", err)
			}
			text, err := json.Marshal(document)
			if err != nil {
				return Value{}, false, fmt.Errorf("格式化 Oracle JSON 值失败：%w", err)
			}
			return TextValue(string(text)), true, nil
		}
		return Value{}, false, nil
	},
	formatTime: formatOracleTime,
}

// isOracleBinaryType 判断官方驱动返回的数据库类型名是否属于二进制列。
func isOracleBinaryType(typeName string) bool {
	switch strings.ToUpper(typeName) {
	case "RAW", "LONG RAW", "BLOB":
		return true
	default:
		return false
	}
}

// formatOracleTime 把官方驱动返回的 time.Time 格式化为常见 SQL 文本形式。
// Oracle 的 DATE 类型包含时分秒，TIMESTAMP 类型保留小数秒，带时区的 TIMESTAMP
// 还会附带 UTC 偏移量。
func formatOracleTime(value time.Time, columnType *sql.ColumnType) string {
	return formatOracleTimeByType(value, databaseTypeName(columnType))
}

func formatOracleTimeByType(value time.Time, typeName string) string {
	switch strings.ToUpper(typeName) {
	case "DATE":
		return value.Format("2006-01-02 15:04:05")
	case "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ", "TIMESTAMPTZ_DTY":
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
	case "TIMESTAMP WITH LOCAL TIME ZONE":
		// 官方驱动会按 Go 本地时区返回该类型的瞬时时间；统一转成 UTC 输出，
		// 避免同一份数据在不同时区的机器上显示不同。
		return value.UTC().Format("2006-01-02 15:04:05.999999999")
	default:
		// TIMESTAMP 等不带时区的类型直接保留墙上时间。
		return value.Format("2006-01-02 15:04:05.999999999")
	}
}
