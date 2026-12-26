package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// EnvConfig 是指定配置文件路径的环境变量。sql-x 只读取这一个环境变量，
// 数据库连接参数不通过环境变量提供。
const EnvConfig = "SQL_X_CONFIG"

const (
	binaryConfigName = "sql-x.yaml"
	homeConfigName   = ".sql-x.yaml"
	systemConfigPath = "/etc/sql-x/config.yaml"
)

// Overrides 是命令行提供的覆盖值。Set 字段用于区分“未传入”和“传入了零值”。
type Overrides struct {
	ConfigPath    string
	ConfigPathSet bool
	Connection    string
	ConnectionSet bool

	Driver         string
	DriverSet      bool
	Host           string
	HostSet        bool
	Port           int
	PortSet        bool
	User           string
	UserSet        bool
	Password       string
	PasswordSet    bool
	Database       string
	DatabaseSet    bool
	Path           string
	PathSet        bool
	TLSMode        string
	TLSModeSet     bool
	TLSCAFile      string
	TLSCAFileSet   bool
	ConnectTimeout time.Duration
	TimeoutSet     bool
}

// DefaultCandidates 返回基于当前可执行文件、用户主目录和操作系统生成的
// 配置文件自动查找候选路径。
func DefaultCandidates() []string {
	exePath, _ := os.Executable()
	homeDir, _ := os.UserHomeDir()
	return Candidates(exePath, homeDir, runtime.GOOS)
}

// Candidates 生成自动查找的候选路径，顺序为：
// 可执行文件同级 sql-x.yaml、用户主目录 .sql-x.yaml、Unix 系统级
// /etc/sql-x/config.yaml。不存在或非绝对路径的可执行文件位置会被跳过，
// 从而避免意外加载当前工作目录下的配置。
func Candidates(exePath, homeDir, goos string) []string {
	var candidates []string
	seen := make(map[string]struct{})
	add := func(path string) {
		if path == "" {
			return
		}
		if _, exists := seen[path]; exists {
			return
		}
		seen[path] = struct{}{}
		candidates = append(candidates, path)
	}

	if exePath != "" && filepath.IsAbs(exePath) {
		dir := filepath.Dir(exePath)
		if dir != "" {
			add(filepath.Join(dir, binaryConfigName))
		}
	}
	if homeDir != "" {
		add(filepath.Join(homeDir, homeConfigName))
	}
	if goos != "windows" {
		add(systemConfigPath)
	}
	return candidates
}

// Resolve 根据命令行覆盖、SQL_X_CONFIG 环境变量和自动候选路径解析最终设置。
// getenv 为 nil 时使用 os.Getenv，便于测试注入环境变量。
//
// 配置文件查找顺序：--config 或 SQL_X_CONFIG 指定的文件优先；两者均未指定时，
// 按 autoCandidates 顺序加载第一个存在的文件，不合并多个文件。
func Resolve(overrides Overrides, getenv func(string) string, autoCandidates []string) (*Settings, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if overrides.ConfigPathSet && strings.TrimSpace(overrides.ConfigPath) == "" {
		return nil, fmt.Errorf("配置文件路径不能为空")
	}
	if overrides.ConnectionSet && strings.TrimSpace(overrides.Connection) == "" {
		return nil, fmt.Errorf("连接名称不能为空")
	}

	explicitPath, hasExplicitPath := "", false
	envConfigPath := getenv(EnvConfig)
	switch {
	case overrides.ConfigPathSet:
		explicitPath, hasExplicitPath = overrides.ConfigPath, true
	case envConfigPath != "":
		explicitPath, hasExplicitPath = envConfigPath, true
	}

	var (
		cfg        *fileConfig
		configPath string
		searched   []string
	)
	if hasExplicitPath {
		searched = []string{explicitPath}
		loaded, err := loadConfigFile(explicitPath, true)
		if err != nil {
			return nil, err
		}
		cfg, configPath = loaded, explicitPath
	} else {
		searched = append([]string(nil), autoCandidates...)
		for _, candidate := range searched {
			loaded, err := loadConfigFile(candidate, false)
			if err != nil {
				return nil, err
			}
			if loaded != nil {
				cfg, configPath = loaded, candidate
				break
			}
		}
	}

	connectionName, connection, err := selectConnection(cfg, configPath, overrides.ConnectionSet, overrides.Connection, searched)
	if err != nil {
		return nil, err
	}

	// ---------- 驱动 ----------
	driver, driverSet := ptrValueField(connection, func(c *connectionConfig) *Driver { return c.Driver })
	if overrides.DriverSet {
		parsed, err := ParseDriver(overrides.Driver)
		if err != nil {
			return nil, fmt.Errorf("--driver 的值无效：%w", err)
		}
		driver, driverSet = parsed, true
	}
	if !driverSet {
		return nil, fmt.Errorf("必须指定数据库驱动：请使用 --driver <DRIVER>，或在连接配置中设置 driver")
	}

	// ---------- 连接超时（各驱动通用） ----------
	var (
		cfgTimeout    time.Duration
		cfgTimeoutSet bool
	)
	if connection != nil && connection.ConnectTimeout != nil {
		cfgTimeout, cfgTimeoutSet = time.Duration(*connection.ConnectTimeout), true
	}
	timeout, timeoutSet := pick(overrides.TimeoutSet, overrides.ConnectTimeout, cfgTimeoutSet, cfgTimeout)
	if !timeoutSet {
		timeout = DefaultConnectTimeout
	}
	if timeout < MinConnectTimeout || timeout > MaxConnectTimeout {
		return nil, fmt.Errorf("连接超时必须在 %s 到 %s 之间，当前为 %s", MinConnectTimeout, MaxConnectTimeout, timeout)
	}

	// ---------- SQLite ----------
	if driver.IsSQLite() {
		var unsupported []string
		if overrides.HostSet || (connection != nil && connection.Host != nil) {
			unsupported = append(unsupported, "host")
		}
		if overrides.PortSet || (connection != nil && connection.Port != nil) {
			unsupported = append(unsupported, "port")
		}
		if overrides.UserSet || (connection != nil && connection.User != nil) {
			unsupported = append(unsupported, "user")
		}
		if overrides.PasswordSet || (connection != nil && connection.Password != nil) {
			unsupported = append(unsupported, "password")
		}
		if overrides.DatabaseSet || (connection != nil && connection.Database != nil) {
			unsupported = append(unsupported, "database")
		}
		if overrides.TLSModeSet || overrides.TLSCAFileSet || (connection != nil && connection.TLS != nil) {
			unsupported = append(unsupported, "tls")
		}
		if len(unsupported) > 0 {
			return nil, fmt.Errorf("sqlite 不支持以下选项：%s", strings.Join(unsupported, "、"))
		}

		path, pathSet := ptrValueField(connection, func(c *connectionConfig) *string { return c.Path })
		if overrides.PathSet {
			path, pathSet = overrides.Path, true
		}
		if !pathSet {
			return nil, fmt.Errorf("sqlite 缺少必填项 path，请使用 --path <PATH> 或在连接配置中设置 path")
		}
		if strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("sqlite 的 path 不能为空")
		}

		return &Settings{
			Driver:         driver,
			Path:           path,
			ConnectTimeout: timeout,
			ConnectionName: connectionName,
			ConfigPath:     configPath,
		}, nil
	}

	// ---------- 网络数据库 ----------
	if overrides.PathSet || (connection != nil && connection.Path != nil) {
		return nil, fmt.Errorf("%s 不支持 path，请使用 database 指定数据库名（path 仅用于 SQLite）", driver)
	}

	host, hostSet := ptrValueField(connection, func(c *connectionConfig) *string { return c.Host })
	if overrides.HostSet {
		host, hostSet = overrides.Host, true
	}
	if !hostSet {
		host = DefaultHost
	}
	if strings.TrimSpace(host) == "" {
		return nil, fmt.Errorf("%s 的 host 不能为空", driver)
	}

	port, portSet := ptrValueField(connection, func(c *connectionConfig) *int { return c.Port })
	if overrides.PortSet {
		port, portSet = overrides.Port, true
	}
	if !portSet {
		port = driver.DefaultPort()
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("端口必须在 1 到 65535 之间，当前为 %d", port)
	}

	user, userSet := ptrValueField(connection, func(c *connectionConfig) *string { return c.User })
	if overrides.UserSet {
		user, userSet = overrides.User, true
	}
	if !userSet || strings.TrimSpace(user) == "" {
		return nil, fmt.Errorf("%s 缺少必填项 user，请使用 --user <USER> 或在连接配置中设置 user", driver)
	}

	password, passwordSet := ptrValueField(connection, func(c *connectionConfig) *string { return c.Password })
	if overrides.PasswordSet {
		password, passwordSet = overrides.Password, true
	}
	if !passwordSet {
		password = ""
	}

	database, databaseSet := ptrValueField(connection, func(c *connectionConfig) *string { return c.Database })
	if overrides.DatabaseSet {
		database, databaseSet = overrides.Database, true
	}
	if !databaseSet || strings.TrimSpace(database) == "" {
		return nil, fmt.Errorf("%s 缺少必填项 database，请使用 --database <NAME> 或在连接配置中设置 database", driver)
	}

	// ---------- TLS ----------
	mode, modeSet := ptrValueField(connection, func(c *connectionConfig) *TLSMode {
		if c.TLS == nil {
			return nil
		}
		return c.TLS.Mode
	})
	if overrides.TLSModeSet {
		parsed, err := ParseTLSMode(overrides.TLSMode)
		if err != nil {
			return nil, fmt.Errorf("--tls-mode 的值无效：%w", err)
		}
		mode, modeSet = parsed, true
	}
	if !modeSet {
		mode = driver.defaultTLSMode()
	}
	if !driver.supportsTLSMode(mode) {
		return nil, fmt.Errorf("%s 不支持 tls.mode %q（支持的值：%s）", driver, mode, joinTLSModeList(driver.supportedTLSModes()))
	}

	caFile, caSet := ptrValueField(connection, func(c *connectionConfig) *string {
		if c.TLS == nil {
			return nil
		}
		return c.TLS.CAFile
	})
	if overrides.TLSCAFileSet {
		// 显式传入空字符串表示清除从配置继承的 CA 文件。
		if strings.TrimSpace(overrides.TLSCAFile) == "" {
			caFile, caSet = "", false
		} else {
			caFile, caSet = overrides.TLSCAFile, true
		}
	}
	if caSet {
		if strings.TrimSpace(caFile) == "" {
			return nil, fmt.Errorf("tls.ca_file 不能为空")
		}
		if !mode.VerifiesCertificate() {
			return nil, fmt.Errorf("tls.ca_file 只能与 verify-ca 或 verify-full 一起使用。当前 tls.mode 为 %s；如该文件继承自配置，可用 --tls-ca \"\" 清除", mode)
		}
	}

	return &Settings{
		Driver:         driver,
		Host:           host,
		Port:           port,
		User:           user,
		Password:       password,
		Database:       database,
		TLS:            TLSConfig{Mode: mode, CAFile: caFile},
		ConnectTimeout: timeout,
		ConnectionName: connectionName,
		ConfigPath:     configPath,
	}, nil
}

// selectConnection 按以下规则选择命名连接：
// 显式请求的连接、default_connection、名为 default 的连接、唯一的连接。
func selectConnection(cfg *fileConfig, configPath string, requestedSet bool, requested string, searched []string) (string, *connectionConfig, error) {
	if cfg == nil {
		if requestedSet {
			return "", nil, fmt.Errorf("请求了连接 %q，但未加载配置文件（已查找：%s）", requested, displayPaths(searched))
		}
		return "", nil, nil
	}

	names := slices.Sorted(maps.Keys(cfg.Connections))
	if requestedSet {
		connection, ok := cfg.Connections[requested]
		if !ok {
			return "", nil, fmt.Errorf("在 %s 中未找到连接 %q（可用连接：%s）", configPath, requested, displayNames(names))
		}
		return requested, &connection, nil
	}

	if cfg.DefaultConnection != "" {
		name := cfg.DefaultConnection
		connection, ok := cfg.Connections[name]
		if !ok {
			return "", nil, fmt.Errorf("在 %s 中未定义 default_connection %q（可用连接：%s）", configPath, name, displayNames(names))
		}
		return name, &connection, nil
	}

	if connection, ok := cfg.Connections["default"]; ok {
		return "default", &connection, nil
	}
	if len(cfg.Connections) == 1 && len(names) == 1 {
		connection := cfg.Connections[names[0]]
		return names[0], &connection, nil
	}
	if len(cfg.Connections) == 0 {
		return "", nil, nil
	}

	return "", nil, fmt.Errorf(
		"在 %s 中找到多个连接（%s）。请使用 --connection 选择，或在配置中设置 default_connection 或只保留一个连接",
		configPath, displayNames(names),
	)
}

func displayPaths(paths []string) string {
	if len(paths) == 0 {
		return "<无>"
	}
	return strings.Join(paths, "、")
}

func displayNames(names []string) string {
	if len(names) == 0 {
		return "<无>"
	}
	return strings.Join(names, "、")
}

// loadConfigFile 读取并解析配置文件。required 为 false 且文件不存在时返回
// (nil, nil)，由调用方继续检查下一个候选；其他错误一律返回。
func loadConfigFile(path string, required bool) (*fileConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && !required {
			return nil, nil
		}
		return nil, fmt.Errorf("读取配置文件 %s 失败：%w", path, err)
	}

	cfg, err := parseConfig(data)
	if err != nil {
		return nil, fmt.Errorf("解析配置文件 %s 失败：%w", path, err)
	}
	return cfg, nil
}

// parseConfig 严格解析 YAML 配置：拒绝未知字段、重复键、多个文档和类型错误。
func parseConfig(data []byte) (*fileConfig, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var cfg fileConfig
	if err := decoder.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			// 空文件视为空配置。
			return &fileConfig{Connections: map[string]connectionConfig{}}, nil
		}
		return nil, err
	}

	var extra yaml.Node
	switch err := decoder.Decode(&extra); {
	case errors.Is(err, io.EOF):
		// 正常结束，只有一个 YAML 文档。
	case err != nil:
		return nil, err
	default:
		return nil, fmt.Errorf("配置文件只能包含一个 YAML 文档")
	}

	if cfg.Connections == nil {
		cfg.Connections = map[string]connectionConfig{}
	}
	return &cfg, nil
}

// pick 按“命令行优先于连接配置”的规则选择字段值。
func pick[T any](cliSet bool, cliValue T, cfgSet bool, cfgValue T) (T, bool) {
	if cliSet {
		return cliValue, true
	}
	if cfgSet {
		return cfgValue, true
	}
	var zero T
	return zero, false
}

// ptrValueField 从连接配置中读取可选字段；连接或字段为 nil 时返回未设置。
func ptrValueField[T any](connection *connectionConfig, field func(*connectionConfig) *T) (T, bool) {
	if connection == nil {
		var zero T
		return zero, false
	}
	ptr := field(connection)
	if ptr == nil {
		var zero T
		return zero, false
	}
	return *ptr, true
}
