package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// 受支持的驱动标识，与 config.Driver 的规范名称保持一致。
const (
	DriverPostgres  = "postgres"
	DriverMySQL     = "mysql"
	DriverMariaDB   = "mariadb"
	DriverSQLite    = "sqlite"
	DriverSQLServer = "sqlserver"
	DriverOracle    = "oracle"
)

// Config 是建立数据库连接所需的参数。密码只用于建立连接，不会出现在连接描述中。
type Config struct {
	Driver         string
	Host           string
	Port           int
	User           string
	Password       string
	Database       string
	Path           string
	TLSMode        string
	TLSCAFile      string
	ConnectTimeout time.Duration
}

// Describe 返回不包含凭据的连接目标描述。
func (c Config) Describe() string {
	if c.Driver == DriverSQLite {
		return "sqlite:" + c.Path
	}
	host := c.Host
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("%s://%s:%d/%s", c.Driver, host, c.Port, c.Database)
}

// Connection 是一次已经建立的数据库连接，支持执行一条 SQL 并返回统一结果。
type Connection interface {
	Execute(ctx context.Context, sql string) (*Result, error)
	Close() error
}

// Open 按驱动类型建立连接，并把连接过程限制在 cfg.ConnectTimeout 内。
// 返回的错误已经移除密码等敏感信息。
func Open(ctx context.Context, cfg Config) (Connection, error) {
	connectCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout)
	defer cancel()

	var (
		inner Connection
		err   error
	)
	switch cfg.Driver {
	case DriverSQLite:
		inner, err = openSQLite(connectCtx, cfg)
	case DriverPostgres:
		inner, err = openPostgres(connectCtx, cfg)
	case DriverMySQL, DriverMariaDB:
		inner, err = openMySQL(connectCtx, cfg)
	case DriverSQLServer:
		inner, err = openSQLServer(connectCtx, cfg)
	case DriverOracle:
		inner, err = openOracle(connectCtx, cfg)
	default:
		err = fmt.Errorf("不支持的数据库驱动 %q", cfg.Driver)
	}
	if err != nil {
		return nil, redactError(fmt.Errorf("连接 %s 失败：%w", cfg.Describe(), err), cfg.Password)
	}
	return &safeConnection{inner: inner, label: cfg.Describe(), password: cfg.Password}, nil
}

// safeConnection 为底层连接返回的错误补充上下文并移除密码。
type safeConnection struct {
	inner    Connection
	label    string
	password string
}

func (c *safeConnection) Execute(ctx context.Context, sql string) (*Result, error) {
	result, err := c.inner.Execute(ctx, sql)
	if err != nil {
		return nil, redactError(fmt.Errorf("在 %s 上执行 SQL 失败：%w", c.label, err), c.password)
	}
	return result, nil
}

func (c *safeConnection) Close() error {
	return c.inner.Close()
}

// redactError 把错误文本中可能出现的密码替换为 ***。除了原始密码，还会处理
// 拼接到连接字符串时常见的 URL 转义形式。错误不包含密码时保持原样，以便上层
// 继续使用 errors.Is 判断错误类型。
func redactError(err error, password string) error {
	if err == nil || password == "" {
		return err
	}
	message := err.Error()
	changed := false
	for _, secret := range passwordVariants(password) {
		if secret != "" && strings.Contains(message, secret) {
			message = strings.ReplaceAll(message, secret, "***")
			changed = true
		}
	}
	if !changed {
		return err
	}
	return errors.New(message)
}

func passwordVariants(password string) []string {
	// 密码可能以原始形式或 URL 转义形式出现在驱动返回的错误里。
	candidates := []string{password, url.QueryEscape(password), url.PathEscape(password)}
	userinfo := url.UserPassword("user", password).String()
	if index := strings.IndexByte(userinfo, ':'); index >= 0 {
		candidates = append(candidates, userinfo[index+1:])
	}

	variants := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		variants = append(variants, candidate)
	}
	return variants
}

// joinHostPort 拼接主机和端口，正确处理 IPv6 字面量。
func joinHostPort(host string, port int) string {
	return net.JoinHostPort(host, fmt.Sprintf("%d", port))
}
