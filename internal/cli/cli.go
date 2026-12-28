// Package cli 负责解析 sql-x 的命令行参数，并把结果转换为运行所需的结构。
package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"sql-x/internal/config"
	"sql-x/internal/sqlscan"
)

// Options 是解析后的命令行选项。各字段的 Set 标记用于区分“未传入”和“传入零值”，
// 从而正确覆盖配置文件中的连接参数。
type Options struct {
	SQLFile    string
	HasSQLFile bool

	Execute    string
	ExecuteSet bool

	Interactive bool

	AllowWrite bool
	Params     map[string]string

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

	Format         string
	FormatSet      bool
	Output         string
	OutputSet      bool
	NoHeader       bool
	NoPager        bool
	MaxRows        int
	MaxRowsSet     bool
	InsertTable    string
	InsertTableSet bool
	InsertBatch    int
	InsertBatchSet bool

	Help    bool
	Version bool
}

// HelpText 返回完整的命令行帮助文本。
func HelpText() string {
	return `sql-x 对数据库执行 SQL 或进入交互式会话。终端默认显示表格，导出支持 CSV、TSV、JSON、JSONL、Markdown 和 INSERT。

用法：
  sql-x [选项] <SQL_FILE>
  sql-x [选项] -e <SQL>
  sql-x [选项] -i

输入（三选一，都不提供且标准输入是终端时自动进入交互模式）：
  <SQL_FILE>                       SQL 文件路径，使用 - 从标准输入读取
  -e, --execute <SQL>              直接执行命令行指定的 SQL
  -i, --interactive                进入交互模式，逐条读取并执行 SQL

交互模式：
  输入以分号结束一条 SQL 语句，支持多行输入。EOF 时会先提交剩余内容再退出。
  主提示符显示当前连接名（或驱动）与数据库或文件，例如 sql-x[local-postgres:appdb]>。
  \quit 退出，\help 显示元命令帮助。\tables、\describe、\use、\connect
  等命令可查看库表或切换连接。只支持完整反斜杠命令，不提供缩写和点命令。
  输入阶段 Ctrl+C 清空当前输入并回到主提示符，查询或元命令执行期间 Ctrl+C 取消当前操作。
  查询结果固定使用 table 格式，交互模式不支持其他 --format 取值。
  交互模式不支持 --output 和 --max-rows。
  标准输入输出都是终端时，结果使用内置全屏查看器分页显示：表头固定，
  ↑/↓、PgUp/PgDn、Home/End、G 读完全部、←/→ 按列滚动，q/Esc/Ctrl+C 退出。
  退出后不保留全屏画面。已读完且能在当前终端内完整显示的小结果直接按表格输出。
  可使用 --no-pager 或在会话中用 \\pager auto|on|off 切换分页。
  终端下支持行编辑和历史记录，默认历史文件为 ~/.sql-x_history，权限为 0600。

执行选项：
      --allow-write                允许执行写操作并跳过只读检查（默认只读）
      --param <NAME=VALUE>         替换 SQL 中的 ${NAME} 参数，可重复指定

参数替换：
  非交互模式下可用 --param 替换 SQL 中的 ${NAME} 占位符。字符串外按原值
  插入，字符串和带引号标识符内会按方言转义；注释、dollar-quoted 字符串
  和 Oracle q'...' 引用内不替换。占位符缺少参数或参数未在 SQL 中使用
  都会报错。参数为文本替换，不会作为数据库绑定参数提交；替换后的 SQL
  必须是合法 UTF-8。

INSERT 输出：
  insert 格式按查询结果生成 INSERT 语句，始终显式写出列清单，每条语句以
  分号加换行结束。数值列和布尔列按目标方言输出不带引号的字面量，其他
  类型或类型名未知时按字符串字面量输出；NULL 输出 NULL。空结果集和无行集
  不输出任何内容。结果存在重复列名时会报错并提示在查询中使用 AS 起别名；
  行的单元格不足时缺失列按 NULL 处理。
  数值列：postgres、mysql、mariadb、sqlite、sqlserver、oracle 的常见
  整数、小数和浮点类型在文本符合数值格式时输出原样数字，否则回退为字符
  串字面量。布尔列：postgres、mysql、mariadb 的 BOOL/BOOLEAN 输出
  TRUE/FALSE，sqlserver 的 BIT 输出 1/0，无法识别时回退为字符串字面量；
  sqlite 和 oracle 暂不按布尔类型处理。
  标识符引用：postgres、sqlite、oracle 使用双引号，mysql、mariadb 使用
  反引号，sqlserver 使用方括号；--insert-table 支持 schema.table 和带
  引号、反引号或方括号的段，段内可以包含点。未加引号的表名段按方言折叠
  大小写：postgres 转小写，oracle 转大写，其他方言保持原样；加引号的段
  保留原大小写。
  文本字面量：postgres 双写单引号，值含反斜杠时改用 E'...' 并转义反斜杠
  和控制字符；mysql、mariadb 双写单引号并把反斜杠和控制字符转义为
  \\、\n、\r、\0、\Z、\t 等；sqlite、oracle 只双写单引号；sqlserver
  双写单引号，含非 ASCII 字符时加 N 前缀。
  二进制字面量：postgres 为 '\x...'::bytea，mysql、mariadb、sqlite 为
  X'...'，sqlserver 为 0x...，oracle 为 HEXTORAW('...')。
  已知限制：类型名为空（例如表达式列）或不在支持列表时按字符串字面量输出，
  依赖目标列隐式转换，仍可用于跨库导入；MySQL 服务器启用 NO_BACKSLASH_ESCAPES
  时反斜杠转义可能失效；Oracle DATE 的文本转换受 NLS 参数影响；除 MySQL/MariaDB
  会把 NUL 转义为 \\0 外，其他方言文本值包含 NUL 字节时会返回错误且不输出该行 SQL。

连接与配置：
  -c, --config <FILE>              配置文件路径，优先于 SQL_X_CONFIG 和自动查找（需配合 --connection）
  -n, --connection <NAME>          使用配置文件中的命名连接（连接必须显式指定）
  -t, --driver <DRIVER>            数据库驱动：postgres、mysql、mariadb、sqlite、sqlserver、oracle
  -H, --host <HOST>                数据库服务器地址
  -P, --port <PORT>                数据库端口
  -u, --user <USER>                数据库用户名
  -p, --password <PASSWORD>        数据库密码
  -d, --database <NAME>            数据库名（Oracle 为服务名）
      --path <PATH>                SQLite 数据库文件路径或 :memory:
      --tls-mode <MODE>            disable、allow、prefer、require、verify-ca、verify-full
      --tls-ca <FILE>              用于校验证书的 CA 文件
      --connect-timeout <DURATION> 连接超时，如 10s、1m（默认 10s，范围 1s 到 1h）

输出选项：
  -f, --format <FORMAT>            输出格式：table、csv、tsv、json、jsonl（别名 ndjson）、
                                   markdown、insert（table 仅终端；未指定时终端默认
                                   table，非终端或指定 --output 时默认 csv）
  -o, --output <FILE>              输出文件，使用 - 写入标准输出（交互模式不支持）
      --no-header                  省略 CSV 或 TSV 的表头行
      --max-rows <N>               最多输出 N 行（非交互模式，N 必须为正整数）
      --insert-table <TABLE>       insert 格式的目标表，支持 schema.table 和带引号段
      --insert-batch <N>           insert 格式每条语句合并的行数（默认 1，须为正整数）
      --no-pager                   启动时禁用交互模式的内置全屏分页查看器

其他：
  -h, --help                       显示帮助
      --version                    显示版本信息

退出码：
  0 成功或显示帮助、版本，1 运行时错误（SQL、配置、连接、执行或写入失败），
  2 命令行用法错误（含命令行选项取值非法）。

配置文件：
  查找顺序为 --config、环境变量 SQL_X_CONFIG、可执行文件同级 sql-x.yaml、
  用户主目录 .sql-x.yaml、Unix 系统 /etc/sql-x/config.yaml。只加载第一个
  存在的文件，不合并多个文件。sql-x 只通过 SQL_X_CONFIG 环境变量指定配置文件
  路径，不通过环境变量提供连接参数。PostgreSQL 不读取 PG* 环境变量以及
  ~/.postgresql/root.crt、.pgpass、service 文件。其他驱动库或运行环境可能读取
  自身环境变量，例如 Oracle 官方驱动的 ORACLE_GO_*。

  连接必须通过 --connection <NAME> 或 --driver <DRIVER> 显式指定。使用
  --connection 时从配置文件加载该命名连接，未指定 --connection 时只使用命令行
  连接选项创建临时连接，不读取任何配置文件，也不继承配置中的连接字段。
  优先级：命令行连接选项 > 选中的命名连接 > 内置默认值。
  --host、--user、--password、--database、--path、--tls-mode、--tls-ca 传空
  字符串，或 --port、--connect-timeout 传 0，可清除从配置继承的值。

示例：
  sql-x report.sql --connection prod --param id=1 --format csv
  sql-x -e "SELECT * FROM users WHERE id = ${id}" --driver sqlite --path ./app.db --param id=1
  sql-x --interactive --connection prod
  sql-x update.sql --allow-write --connection prod
  sql-x -e "SELECT id, name FROM users" --connection prod --format insert --insert-table public.users
  sql-x query.sql --connection prod --host 10.0.0.8 --output result.json --format json
`
}

// Parse 解析 argv（不包含程序名）。--help 与 --version 不要求提供 SQL 输入。
func Parse(args []string) (*Options, error) {
	opts := &Options{}
	fs := pflag.NewFlagSet("sql-x", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.SortFlags = false

	fs.StringVarP(&opts.Execute, "execute", "e", "", "直接执行命令行指定的 SQL")
	fs.BoolVarP(&opts.Interactive, "interactive", "i", false, "进入交互模式")
	fs.BoolVar(&opts.AllowWrite, "allow-write", false, "允许执行写操作并跳过只读检查")
	var rawParams []string
	fs.StringArrayVar(&rawParams, "param", nil, "SQL 参数，格式 NAME=VALUE，可重复")

	fs.StringVarP(&opts.ConfigPath, "config", "c", "", "配置文件路径")
	fs.StringVarP(&opts.Connection, "connection", "n", "", "配置中的命名连接")
	fs.StringVarP(&opts.Driver, "driver", "t", "", "数据库驱动")
	fs.StringVarP(&opts.Host, "host", "H", "", "数据库服务器地址")
	fs.IntVarP(&opts.Port, "port", "P", 0, "数据库端口")
	fs.StringVarP(&opts.User, "user", "u", "", "数据库用户名")
	fs.StringVarP(&opts.Password, "password", "p", "", "数据库密码")
	fs.StringVarP(&opts.Database, "database", "d", "", "数据库名")
	fs.StringVar(&opts.Path, "path", "", "SQLite 数据库文件路径")
	fs.StringVar(&opts.TLSMode, "tls-mode", "", "TLS 模式")
	fs.StringVar(&opts.TLSCAFile, "tls-ca", "", "CA 证书文件")
	var timeoutRaw string
	fs.StringVar(&timeoutRaw, "connect-timeout", "", "连接超时")

	fs.StringVarP(&opts.Format, "format", "f", "", "输出格式")
	fs.StringVarP(&opts.Output, "output", "o", "", "输出文件")
	fs.BoolVar(&opts.NoHeader, "no-header", false, "省略表头")
	fs.IntVar(&opts.MaxRows, "max-rows", 0, "最多输出 N 行")
	fs.StringVar(&opts.InsertTable, "insert-table", "", "insert 输出格式的目标表")
	fs.IntVar(&opts.InsertBatch, "insert-batch", 1, "每条 INSERT 语句合并的行数")
	fs.BoolVar(&opts.NoPager, "no-pager", false, "禁用交互模式的内置全屏分页查看器")

	fs.BoolVarP(&opts.Help, "help", "h", false, "显示帮助")
	fs.BoolVar(&opts.Version, "version", false, "显示版本")

	if err := fs.Parse(args); err != nil {
		return nil, fmt.Errorf("解析命令行参数失败：%w", err)
	}
	if opts.Help || opts.Version {
		return opts, nil
	}

	opts.ExecuteSet = fs.Changed("execute")
	opts.ConfigPathSet = fs.Changed("config")
	opts.ConnectionSet = fs.Changed("connection")
	opts.DriverSet = fs.Changed("driver")
	opts.HostSet = fs.Changed("host")
	opts.PortSet = fs.Changed("port")
	opts.UserSet = fs.Changed("user")
	opts.PasswordSet = fs.Changed("password")
	opts.DatabaseSet = fs.Changed("database")
	opts.PathSet = fs.Changed("path")
	opts.TLSModeSet = fs.Changed("tls-mode")
	opts.TLSCAFileSet = fs.Changed("tls-ca")
	opts.FormatSet = fs.Changed("format")
	opts.OutputSet = fs.Changed("output")
	opts.InsertTableSet = fs.Changed("insert-table")

	if len(rawParams) > 0 {
		params := make(map[string]string, len(rawParams))
		for _, raw := range rawParams {
			name, value, ok := strings.Cut(raw, "=")
			if !ok || name == "" {
				return nil, fmt.Errorf("--param 的值格式无效：%q，应为 NAME=VALUE", raw)
			}
			if !sqlscan.IsValidParamName(name) {
				return nil, fmt.Errorf("--param 的参数名无效：%q，只能包含字母、数字和下划线，且不能以数字开头", name)
			}
			if _, exists := params[name]; exists {
				return nil, fmt.Errorf("--param 重复指定了参数 %q", name)
			}
			params[name] = value
		}
		opts.Params = params
	}

	if fs.Changed("max-rows") {
		if opts.MaxRows <= 0 {
			return nil, fmt.Errorf("--max-rows 的值无效：必须为正整数")
		}
		opts.MaxRowsSet = true
	}

	if fs.Changed("insert-batch") {
		if opts.InsertBatch <= 0 {
			return nil, fmt.Errorf("--insert-batch 的值无效：必须为正整数")
		}
		opts.InsertBatchSet = true
	}

	if fs.Changed("connect-timeout") {
		timeout, err := time.ParseDuration(timeoutRaw)
		if err != nil {
			return nil, fmt.Errorf("--connect-timeout 的值无效：%q 应为带单位的时长，例如 10s 或 1m", timeoutRaw)
		}
		// 0 表示清除从配置继承的超时值，不按范围错误处理。
		if timeout != 0 && (timeout < config.MinConnectTimeout || timeout > config.MaxConnectTimeout) {
			return nil, fmt.Errorf(
				"--connect-timeout 的值无效：连接超时必须在 %s 到 %s 之间，当前为 %s",
				config.MinConnectTimeout, config.MaxConnectTimeout, timeout,
			)
		}
		opts.ConnectTimeout = timeout
		opts.TimeoutSet = true
	}

	// 命令行直接传入的驱动、端口、TLS 模式和连接超时属于选项取值校验，
	// 在这里报错以便由调用方归为用法错误并返回退出码 2。配置文件和驱动能力
	// 相关的语义校验仍由配置解析层负责。
	if opts.DriverSet {
		if _, err := config.ParseDriver(opts.Driver); err != nil {
			return nil, fmt.Errorf("--driver 的值无效：%w", err)
		}
	}
	if opts.PortSet && opts.Port != 0 && (opts.Port < 1 || opts.Port > 65535) {
		return nil, fmt.Errorf("--port 的值无效：端口必须在 1 到 65535 之间，当前为 %d", opts.Port)
	}
	if opts.TLSModeSet && strings.TrimSpace(opts.TLSMode) != "" {
		if _, err := config.ParseTLSMode(opts.TLSMode); err != nil {
			return nil, fmt.Errorf("--tls-mode 的值无效：%w", err)
		}
	}

	positionals := fs.Args()
	if len(positionals) > 1 {
		return nil, fmt.Errorf("只能提供一个 SQL 文件，收到了 %d 个：%s", len(positionals), strings.Join(positionals, "、"))
	}
	if len(positionals) == 1 {
		opts.SQLFile = positionals[0]
		opts.HasSQLFile = true
	}

	if opts.ConfigPathSet && !opts.ConnectionSet {
		return nil, fmt.Errorf("--config 只能与 --connection 同时使用")
	}

	switch {
	case opts.HasSQLFile && opts.ExecuteSet:
		return nil, fmt.Errorf("SQL 文件与 --execute 只能提供一个")
	case opts.Interactive && (opts.HasSQLFile || opts.ExecuteSet):
		return nil, fmt.Errorf("--interactive 不能与 SQL 文件或 --execute 同时使用")
	}

	// 三者都未提供时不在这里报错：由 app 根据标准输入是否为终端决定进入
	// 交互模式还是报告用法错误，避免破坏管道脚本的既有行为。
	return opts, nil
}

// Overrides 把命令行连接选项转换为配置解析层使用的覆盖结构。
func (o *Options) Overrides() config.Overrides {
	return config.Overrides{
		ConfigPath:     o.ConfigPath,
		ConfigPathSet:  o.ConfigPathSet,
		Connection:     o.Connection,
		ConnectionSet:  o.ConnectionSet,
		Driver:         o.Driver,
		DriverSet:      o.DriverSet,
		Host:           o.Host,
		HostSet:        o.HostSet,
		Port:           o.Port,
		PortSet:        o.PortSet,
		User:           o.User,
		UserSet:        o.UserSet,
		Password:       o.Password,
		PasswordSet:    o.PasswordSet,
		Database:       o.Database,
		DatabaseSet:    o.DatabaseSet,
		Path:           o.Path,
		PathSet:        o.PathSet,
		TLSMode:        o.TLSMode,
		TLSModeSet:     o.TLSModeSet,
		TLSCAFile:      o.TLSCAFile,
		TLSCAFileSet:   o.TLSCAFileSet,
		ConnectTimeout: o.ConnectTimeout,
		TimeoutSet:     o.TimeoutSet,
	}
}
