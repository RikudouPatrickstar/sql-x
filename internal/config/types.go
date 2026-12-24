// Package config 定义 sql-x 的 YAML 配置结构、配置发现规则以及命令行覆盖与
// 连接配置的合并逻辑。
package config

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Driver 表示受支持的数据库驱动。
type Driver string

const (
	DriverPostgres  Driver = "postgres"
	DriverMySQL     Driver = "mysql"
	DriverMariaDB   Driver = "mariadb"
	DriverSQLite    Driver = "sqlite"
	DriverSQLServer Driver = "sqlserver"
	DriverOracle    Driver = "oracle"
)

// 网络数据库的默认服务器地址和端口。
const (
	DefaultHost = "127.0.0.1"

	DefaultPostgresPort  = 5432
	DefaultMySQLPort     = 3306
	DefaultSQLServerPort = 1433
	DefaultOraclePort    = 1521
)

// 连接超时的默认值与允许范围。
const (
	DefaultConnectTimeout = 10 * time.Second
	MinConnectTimeout     = time.Second
	MaxConnectTimeout     = time.Hour
)

var canonicalDrivers = []Driver{
	DriverPostgres,
	DriverMySQL,
	DriverMariaDB,
	DriverSQLite,
	DriverSQLServer,
	DriverOracle,
}

// AllDrivers 返回全部受支持驱动的规范名称，顺序固定，便于生成帮助信息和错误信息。
func AllDrivers() []Driver {
	return append([]Driver(nil), canonicalDrivers...)
}

// ParseDriver 将用户输入或配置值规范化为受支持的 Driver，并接受常见别名。
func ParseDriver(raw string) (Driver, error) {
	normalized := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(raw, "_", "-")))
	switch normalized {
	case "postgres", "postgresql", "pg", "pgsql":
		return DriverPostgres, nil
	case "mysql":
		return DriverMySQL, nil
	case "mariadb", "maria-db":
		return DriverMariaDB, nil
	case "sqlite", "sqlite3":
		return DriverSQLite, nil
	case "sqlserver", "mssql", "sql-server", "azuresql", "azure-sql":
		return DriverSQLServer, nil
	case "oracle", "oracledb", "oracle-db", "ora":
		return DriverOracle, nil
	default:
		return "", fmt.Errorf("未知的数据库驱动 %q（可选值：%s）", raw, joinDrivers(canonicalDrivers))
	}
}

// UnmarshalYAML 使 YAML 中的 driver 字段直接解析并校验为 Driver。
func (d *Driver) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("driver 必须是字符串")
	}
	parsed, err := ParseDriver(node.Value)
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

// IsSQLite 报告驱动是否为 SQLite。
func (d Driver) IsSQLite() bool {
	return d == DriverSQLite
}

// DefaultPort 返回网络数据库的默认端口；SQLite 返回 0。
func (d Driver) DefaultPort() int {
	switch d {
	case DriverPostgres:
		return DefaultPostgresPort
	case DriverMySQL, DriverMariaDB:
		return DefaultMySQLPort
	case DriverSQLServer:
		return DefaultSQLServerPort
	case DriverOracle:
		return DefaultOraclePort
	default:
		return 0
	}
}

// defaultTLSMode 返回驱动的默认 TLS 模式。
func (d Driver) defaultTLSMode() TLSMode {
	if d == DriverOracle {
		return TLSDisable
	}
	return TLSPrefer
}

// supportedTLSModes 返回驱动支持的 TLS 模式。
func (d Driver) supportedTLSModes() []TLSMode {
	switch d {
	case DriverPostgres:
		return []TLSMode{TLSDisable, TLSAllow, TLSPrefer, TLSRequire, TLSVerifyCA, TLSVerifyFull}
	case DriverMySQL, DriverMariaDB, DriverSQLServer:
		return []TLSMode{TLSDisable, TLSPrefer, TLSRequire, TLSVerifyCA, TLSVerifyFull}
	case DriverOracle:
		return []TLSMode{TLSDisable, TLSRequire, TLSVerifyFull}
	default:
		return nil
	}
}

func (d Driver) supportsTLSMode(mode TLSMode) bool {
	for _, supported := range d.supportedTLSModes() {
		if supported == mode {
			return true
		}
	}
	return false
}

func joinDrivers(drivers []Driver) string {
	names := make([]string, len(drivers))
	for i, driver := range drivers {
		names[i] = string(driver)
	}
	return strings.Join(names, "、")
}

// TLSMode 表示数据库连接的 TLS 行为。
type TLSMode string

const (
	TLSDisable    TLSMode = "disable"
	TLSAllow      TLSMode = "allow"
	TLSPrefer     TLSMode = "prefer"
	TLSRequire    TLSMode = "require"
	TLSVerifyCA   TLSMode = "verify-ca"
	TLSVerifyFull TLSMode = "verify-full"
)

var canonicalTLSModes = []TLSMode{
	TLSDisable,
	TLSAllow,
	TLSPrefer,
	TLSRequire,
	TLSVerifyCA,
	TLSVerifyFull,
}

// ParseTLSMode 将用户输入或配置值规范化为 TLSMode，并接受少量常见别名。
func ParseTLSMode(raw string) (TLSMode, error) {
	normalized := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(raw, "_", "-")))
	switch normalized {
	case "disable", "disabled", "off":
		return TLSDisable, nil
	case "allow":
		return TLSAllow, nil
	case "prefer", "preferred":
		return TLSPrefer, nil
	case "require", "required":
		return TLSRequire, nil
	case "verify-ca":
		return TLSVerifyCA, nil
	case "verify-full", "verify-identity":
		return TLSVerifyFull, nil
	default:
		return "", fmt.Errorf("未知的 TLS 模式 %q（可选值：%s）", raw, joinTLSModes(canonicalTLSModes))
	}
}

// UnmarshalYAML 使 YAML 中的 tls.mode 字段直接解析并校验为 TLSMode。
func (m *TLSMode) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("tls.mode 必须是字符串")
	}
	parsed, err := ParseTLSMode(node.Value)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// VerifiesCertificate 报告该模式是否要求校验证书。
func (m TLSMode) VerifiesCertificate() bool {
	return m == TLSVerifyCA || m == TLSVerifyFull
}

func joinTLSModes(modes []TLSMode) string {
	names := make([]string, len(modes))
	for i, mode := range modes {
		names[i] = string(mode)
	}
	return strings.Join(names, "、")
}

func joinTLSModeList(modes []TLSMode) string {
	if len(modes) == 0 {
		return "无"
	}
	return joinTLSModes(modes)
}

// Duration 是 YAML 配置中使用的时长类型，格式与 time.ParseDuration 一致，
// 例如 "10s"、"1m30s"。裸数字会被拒绝，避免单位歧义。
type Duration time.Duration

// UnmarshalYAML 按 time.ParseDuration 解析带单位的时长字符串。
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("connect_timeout 必须是带单位的时长字符串，例如 10s 或 1m")
	}
	parsed, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("无效的 connect_timeout %q：应为带单位的时长，例如 10s 或 1m", node.Value)
	}
	*d = Duration(parsed)
	return nil
}

// fileConfig 是 YAML 配置文件的顶层结构。
// 使用指针字段区分“未配置”和“配置了零值”，以便合并命令行覆盖并做严格校验。
type fileConfig struct {
	DefaultConnection string                      `yaml:"default_connection"`
	Connections       map[string]connectionConfig `yaml:"connections"`
}

// connectionConfig 是单个命名连接的配置。
type connectionConfig struct {
	Driver         *Driver    `yaml:"driver"`
	Host           *string    `yaml:"host"`
	Port           *int       `yaml:"port"`
	User           *string    `yaml:"user"`
	Password       *string    `yaml:"password"`
	Database       *string    `yaml:"database"`
	Path           *string    `yaml:"path"`
	ConnectTimeout *Duration  `yaml:"connect_timeout"`
	TLS            *tlsConfig `yaml:"tls"`
}

// tlsConfig 是单个连接的 TLS 配置分组。
type tlsConfig struct {
	Mode   *TLSMode `yaml:"mode"`
	CAFile *string  `yaml:"ca_file"`
}

// TLSConfig 是解析后的 TLS 配置。
type TLSConfig struct {
	Mode   TLSMode
	CAFile string
}

// Settings 是合并命令行参数、连接配置和内置默认值之后的最终连接设置。
type Settings struct {
	Driver         Driver
	Host           string
	Port           int
	User           string
	Password       string
	Database       string
	Path           string
	TLS            TLSConfig
	ConnectTimeout time.Duration

	// ConnectionName 和 ConfigPath 仅用于说明配置来源，不参与连接。
	ConnectionName string
	ConfigPath     string
}

// Describe 返回不包含凭据的连接目标描述，用于错误信息和状态提示。
func (s Settings) Describe() string {
	if s.Driver.IsSQLite() {
		return "sqlite:" + s.Path
	}
	host := s.Host
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("%s://%s:%d/%s", s.Driver, host, s.Port, s.Database)
}
