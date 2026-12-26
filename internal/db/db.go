package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"sql-x/internal/sqlscan"
)

// mustSQLScanner 创建适配指定方言的扫描器。方言常量来自本包的固定集合，
// 创建失败说明代码常量有误，直接触发 panic。
func mustSQLScanner(dialect sqlscan.Dialect) *sqlscan.Scanner {
	scanner, err := sqlscan.NewScanner(dialect)
	if err != nil {
		panic(err)
	}
	return scanner
}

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
// Query 返回逐行游标供交互分页器按需读取；Execute 是读完游标并返回完整结果
// 的兼容封装。
type Connection interface {
	Execute(ctx context.Context, sql string) (*Result, error)
	Query(ctx context.Context, sql string) (Cursor, error)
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
	return &safeConnection{inner: inner, password: cfg.Password}, nil
}

// safeConnection 移除底层连接返回错误中的密码，不额外包装执行错误，便于调用方
// 直接向用户展示数据库驱动的原始错误。
type safeConnection struct {
	inner    Connection
	password string
}

func (c *safeConnection) Execute(ctx context.Context, sql string) (*Result, error) {
	result, err := c.inner.Execute(ctx, sql)
	if err != nil {
		return nil, redactError(err, c.password)
	}
	return result, nil
}

func (c *safeConnection) Query(ctx context.Context, sql string) (Cursor, error) {
	cursor, err := c.inner.Query(ctx, sql)
	if err != nil {
		return nil, redactError(err, c.password)
	}
	return &safeCursor{inner: cursor, password: c.password}, nil
}

func (c *safeConnection) Close() error {
	return c.inner.Close()
}

// inspector 返回底层连接的元数据查询能力。所有内置驱动都实现了 Inspector；
// 保留类型断言是为了让未来只实现 Connection 的驱动仍能正常建立连接。
func (c *safeConnection) inspector() (Inspector, error) {
	inspector, ok := c.inner.(Inspector)
	if !ok {
		return nil, ErrUnsupported
	}
	return inspector, nil
}

// Databases 转发数据库列表查询，并移除错误中可能出现的密码。
func (c *safeConnection) Databases(ctx context.Context) ([]DatabaseInfo, error) {
	inspector, err := c.inspector()
	if err != nil {
		return nil, err
	}
	infos, err := inspector.Databases(ctx)
	return infos, redactError(err, c.password)
}

// Schemas 转发 schema 列表查询，并移除错误中可能出现的密码。
func (c *safeConnection) Schemas(ctx context.Context) ([]SchemaInfo, error) {
	inspector, err := c.inspector()
	if err != nil {
		return nil, err
	}
	infos, err := inspector.Schemas(ctx)
	return infos, redactError(err, c.password)
}

// CurrentSchema 转发当前 schema 查询，并移除错误中可能出现的密码。
func (c *safeConnection) CurrentSchema(ctx context.Context) (string, error) {
	inspector, err := c.inspector()
	if err != nil {
		return "", err
	}
	schema, err := inspector.CurrentSchema(ctx)
	return schema, redactError(err, c.password)
}

// Relations 转发表或视图列表查询，并移除错误中可能出现的密码。
func (c *safeConnection) Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error) {
	inspector, err := c.inspector()
	if err != nil {
		return nil, err
	}
	infos, err := inspector.Relations(ctx, kind)
	return infos, redactError(err, c.password)
}

// Describe 转发列结构查询，并移除错误中可能出现的密码。
func (c *safeConnection) Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	inspector, err := c.inspector()
	if err != nil {
		return nil, err
	}
	infos, err := inspector.Describe(ctx, schema, table)
	return infos, redactError(err, c.password)
}

// Indexes 转发索引查询，并移除错误中可能出现的密码。
func (c *safeConnection) Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	inspector, err := c.inspector()
	if err != nil {
		return nil, err
	}
	infos, err := inspector.Indexes(ctx, schema, table)
	return infos, redactError(err, c.password)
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
