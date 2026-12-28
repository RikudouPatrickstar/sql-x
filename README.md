# sql-x

`sql-x` 是一个用于对数据库执行单条 SQL 或进入交互式会话的命令行工具。终端默认显示表格，导出支持 CSV、TSV、JSON、JSONL、Markdown 和 INSERT 语句。默认只允许只读查询。数据库连接可来自 YAML 配置中的命名连接，也可以用命令行参数直接创建临时连接。

## 特性

- 纯 Go 实现，可用 `CGO_ENABLED=0` 构建单二进制。SQLite 和 Oracle 不依赖外部客户端库。
- 支持 `postgres`、`mysql`、`mariadb`、`sqlite`、`sqlserver`、`oracle` 六种驱动。
- SQL 可来自文件、标准输入（`-`）、`-e/--execute`，或通过 `-i/--interactive` 进入交互式会话（未提供 SQL 且标准输入是终端时自动进入）。
- 支持用 `--param NAME=VALUE` 替换 SQL 中的 `${NAME}` 占位符（仅非交互模式）。
- 默认只读，`INSERT`、`UPDATE`、`DELETE`、DDL 等写操作必须显式传入 `--allow-write`。
- 终端默认显示 `table` 表格，交互模式固定使用 `table`；导出支持 `csv`、`tsv`、`json`、`jsonl`（别名 `ndjson`）、`markdown` 和 `insert`。非交互导出逐行流式输出，可用 `--max-rows` 限制行数。
- 状态摘要写入 stderr，stdout 只包含查询结果，便于管道处理。
- YAML 配置支持多个命名连接，连接必须显式选择，不提供默认连接。配置文件路径可由 `SQL_X_CONFIG` 指定。

## 下载与发布

推送 `v*` 标签会触发 [`.github/workflows/build.yml`](.github/workflows/build.yml)：先检查代码格式、运行 `go vet` 和测试，再交叉编译并发布 GitHub Release。手动触发该工作流时会运行测试、交叉编译并上传 Actions 产物，不发布 Release。

发布包命名为 `sql-x_<版本>_<系统>_<架构>.tar.gz`，Windows 使用 `.zip`。包内包含二进制、`README.md` 和 `sql-x.example.yaml`，仓库存在 `LICENSE` 时也会一并包含。Release 同时附带 `SHA256SUMS` 校验文件。

支持的平台：

- Linux：`amd64`、`arm64`、`ppc64le`
- macOS：`amd64`、`arm64`
- Windows：`amd64`、`arm64`
- FreeBSD：`amd64`

标签 `v0.1.0` 构建出的二进制版本为 `0.1.0`，手动触发时版本为 `dev-<提交前 7 位>`。

## 构建

需要 Go 1.26.9 或更高版本：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=0.1.0" -o sql-x ./cmd/sql-x
```

不传 `-X main.version=...` 时，`sql-x --version` 输出 `sql-x version dev`。

## 快速开始

```bash
# 不使用配置文件，直接连接 SQLite 内存数据库
sql-x -e "SELECT 1 AS n" --driver sqlite --path :memory:

# 使用配置文件中的命名连接，并传入 SQL 参数
sql-x report.sql --connection prod --param id=1 --format csv > result.csv

# 从标准输入读取 SQL
cat query.sql | sql-x - --connection prod --format jsonl

# 导出为 INSERT 语句，每两行合并为一条语句
sql-x -e "SELECT id, name FROM users ORDER BY id" --connection prod --format insert --insert-table public.users --insert-batch 2

# 进入交互模式（未传 SQL 且 stdin 是终端时也可自动进入）
sql-x -i --connection prod

# 交互模式连接 SQLite 内存数据库并允许写操作
sql-x -i --driver sqlite --path :memory: --allow-write

# 写操作需要显式允许
sql-x update.sql --allow-write --connection prod

# 临时覆盖连接地址
sql-x -e "SELECT 1" --connection prod --host 10.0.0.8
```

SQLite 的 `path` 除 `:memory:` 外必须是已存在的数据库文件，不会自动创建新文件。

## 常用参数组合

本节用 `prod` 表示配置文件中的网络数据库连接名，实际使用时替换为自己的连接名。连接必须显式指定：使用 `--connection` 时从配置文件加载命名连接，只使用 `--driver` 等命令行连接选项时不读取任何配置文件和 `SQL_X_CONFIG`，直接创建临时连接，例如：

```bash
sql-x -e "SELECT 1 AS n" --driver sqlite --path :memory:
```

### 输入来源

```bash
# 直接执行 SQL
sql-x -e "SELECT 1" --connection prod

# 执行 SQL 文件
sql-x report.sql --connection prod

# 从标准输入读取 SQL，必须显式写 -
cat query.sql | sql-x - --connection prod

# 进入交互模式
sql-x -i --connection prod
```

### SQL 参数替换

SQL 文件中可使用 `${NAME}` 占位符，通过可重复的 `--param NAME=VALUE` 传入参数，支持 SQL 文件、标准输入和 `-e`。

```bash
# 字符串外原样插入，适合数值、SQL 片段或列名
sql-x report.sql --connection prod --param id=1 --param limit=10

# 字符串内按方言转义，参数值为 O'Brien 时生成 'O''Brien'
sql-x -e "SELECT * FROM users WHERE name = '${name}'" --connection prod --param "name=O'Brien"

# 带引号标识符内同样转义
sql-x -e 'SELECT "${col}" FROM t' --connection prod --param 'col=user"name'

# 标准输入同样支持
cat query.sql | sql-x - --connection prod --param id=1
```

- 参数名区分大小写，只能包含 ASCII 字母、数字和下划线，且不能以数字开头。
- 参数值只替换一次，不会对插入的值递归展开。
- 字符串外的 `${NAME}` 原样替换为参数值。单引号、双引号、反引号（MySQL、MariaDB、SQLite）和方括号（SQL Server、SQLite）内会按当前方言转义：引号或右侧定界符重复一次，MySQL/MariaDB 字符串和 PostgreSQL `E'...'` 中的反斜杠也会重复。
- 注释、PostgreSQL dollar-quoted 字符串和 Oracle `q'...'` 引用内的 `${...}` 不替换，也不计入已使用参数。
- 每个占位符都必须提供参数；传入但未在 SQL 中使用的 `--param` 会报错。缺少参数、占位符格式错误和重复参数名都会报错。
- 参数替换在单语句校验和只读检查之前完成，替换后的最终 SQL 必须是合法 UTF-8，并仍须满足这些限制。参数是文本替换，不会作为数据库绑定参数提交；请只传入可信值，需要强隔离时仍应使用只读数据库账号。
- 交互模式不支持 `--param`。

### 输出与文件

```bash
# 标准输出是终端时默认显示表格，否则默认输出 CSV
sql-x -e "SELECT 1 AS n" --connection prod
sql-x -e "SELECT 1 AS n" --connection prod | cat

# 显式指定导出格式
sql-x -e "SELECT 1 AS n" --connection prod --format json

# 写入文件，省略格式时默认 CSV，扩展名不会决定格式
sql-x -e "SELECT 1 AS n" --connection prod --output result.csv
sql-x -e "SELECT 1 AS n" --connection prod --output result.json --format json

# 省略 CSV 或 TSV 表头
sql-x -e "SELECT 1 AS n" --connection prod --format csv --no-header

# 最多输出 5 行
sql-x -e "SELECT * FROM big_table" --connection prod --format csv --max-rows 5

# 导出 INSERT 语句到文件，批量合并与限制行数同样生效
sql-x -e "SELECT id, name FROM users ORDER BY id" --connection prod --format insert --insert-table public.users --insert-batch 2 --output restore.sql
sql-x -e "SELECT id, name FROM users ORDER BY id" --connection prod --format insert --insert-table public.users --max-rows 10 --output -
```

### 连接与配置

```bash
# 指定配置文件并选择命名连接
sql-x -e "SELECT 1" --config ./sql-x.yaml --connection prod

# 在同驱动连接上覆盖单个字段
sql-x -e "SELECT 1" --connection prod --password other

# 清空继承的 CA 文件后切换 TLS 模式
sql-x -e "SELECT 1" --connection prod --tls-mode require --tls-ca ""

# 清除继承的 host 和端口，回到默认值
sql-x -e "SELECT 1" --connection prod --host "" --port 0

# 不读取任何配置文件，只用命令行参数创建临时连接
sql-x -e "SELECT 1" --driver sqlite --path :memory:
```

### 只读与写操作

```bash
# 默认只读，写语句会被拒绝并提示添加 --allow-write
sql-x -e "CREATE TABLE t (id INT)" --driver sqlite --path :memory:

# 显式允许写操作
sql-x -e "CREATE TABLE t (id INT)" --driver sqlite --path :memory: --allow-write
```

### 交互模式

```bash
# 未提供 SQL 且标准输入是终端时自动进入交互模式
sql-x --connection prod

# 交互模式也可以读取管道输入
printf 'SELECT 1;\n\\quit\n' | sql-x -i --connection prod

# 禁用内置全屏分页查看器
sql-x -i --no-pager --connection prod
```

交互模式中切换数据库使用 `\use`，切换命名连接使用 `\connect`。SQL 语句 `USE` 不受支持，非交互模式请使用 `--database` 或选择对应连接。

### 常见错误组合

**输入来源**

- `sql-x query.sql -e "SELECT 1"`：SQL 文件和 `-e` 只能提供一个。
- `sql-x -e "SELECT 1" -i`：`-e` 和 `-i` 不能同时使用。
- `cat query.sql | sql-x`：非终端输入没有指定 SQL 来源，需要写成 `sql-x -`。

**输出与格式**

- `sql-x -e "SELECT 1" --format table | cat`：非终端不能使用 `table`。
- `sql-x -e "SELECT 1" --format table --output out.txt`：`table` 不能与 `--output` 同时使用。
- `sql-x -e "SELECT 1" --format table --output -`：`table` 同样不能与 `--output -` 同时使用。
- `sql-x -e "SELECT 1" --format json --no-header`：`--no-header` 只适用于 CSV 和 TSV。
- `sql-x -e "SELECT 1" --no-header`：终端默认使用 `table`，需要显式指定 `--format csv --no-header`。
- `sql-x -e "SELECT 1" --max-rows 0`：`--max-rows` 必须为正整数。
- `sql-x -e "SELECT 1" --format insert`：`insert` 格式必须通过 `--insert-table <TABLE>` 指定目标表。
- `sql-x -e "SELECT 1" --format csv --insert-table users`：`--insert-table` 只能与 `--format insert` 一起使用。
- `sql-x -e "SELECT 1" --format json --insert-batch 2`：`--insert-batch` 只能与 `--format insert` 一起使用。
- `sql-x -e "SELECT 1" --format insert --insert-table users --insert-batch 0`：`--insert-batch` 必须为正整数。
- `sql-x -e "SELECT 1" --format insert --insert-table users --no-header`：`--no-header` 只适用于 CSV 和 TSV。
- `sql-x -e "SELECT 1" --format insert --insert-table users -i`：交互模式只支持 `table`，不支持 `insert`。

**连接与配置**

- `sql-x -e "SELECT 1"`：必须使用 `--connection` 或 `--driver` 指定连接。
- `sql-x --config sql-x.yaml -e "SELECT 1"`：`--config` 需要与 `--connection` 同时使用。
- `sql-x --connection prod --driver sqlite --path :memory: -e "SELECT 1"`：`prod` 的驱动与 `--driver sqlite` 冲突。
- `sql-x -e "SELECT 1" --connect-timeout 15`：连接超时必须带单位，如 `15s`。

**交互模式**

- `sql-x -i --format csv --connection prod`：交互模式只支持 `table`。
- `sql-x -i --output out.txt --connection prod`：交互模式不支持 `--output`。
- `sql-x -i --max-rows 10 --connection prod`：交互模式不支持 `--max-rows`。

**SQL 参数**

- `sql-x -e "SELECT ${id}" --param id`：`--param` 必须是 `NAME=VALUE` 格式。
- `sql-x -e "SELECT ${id}" --connection prod`：占位符缺少参数会报错。
- `sql-x -e "SELECT 1" --connection prod --param x=1`：传入未使用的参数会报错。
- `sql-x -i --connection prod --param id=1`：交互模式不支持 `--param`。

**只读与语句**

- `sql-x -e "CREATE TABLE t (id INT)" --connection prod`：默认只读，写操作需要 `--allow-write`。
- `sql-x -e "USE other_db" --connection prod`：非交互模式不支持 `USE`，请使用 `--database` 或选择对应连接。

## 用法

```text
sql-x [选项] <SQL_FILE>
sql-x [选项] -e <SQL>
sql-x [选项] -i
```

`<SQL_FILE>`、`-e/--execute` 与 `-i/--interactive` 最多只能提供一个。三者都未提供时，如果标准输入是终端则自动进入交互模式，否则报告用法错误。

| 选项 | 说明 |
| --- | --- |
| `<SQL_FILE>` | SQL 文件路径，使用 `-` 从标准输入读取 |
| `-e, --execute <SQL>` | 直接执行命令行 SQL |
| `-i, --interactive` | 进入交互模式，逐条读取并执行 SQL |
| `--allow-write` | 允许执行写操作并跳过只读检查 |
| `--param <NAME=VALUE>` | 替换 SQL 中的 `${NAME}` 占位符，可重复指定（仅非交互模式） |
| `-c, --config <FILE>` | 指定配置文件，需与 `--connection` 同时使用 |
| `-n, --connection <NAME>` | 使用配置中的命名连接 |
| `-t, --driver <DRIVER>` | 数据库驱动：`postgres`、`mysql`、`mariadb`、`sqlite`、`sqlserver`、`oracle`，支持 `pg`、`sqlite3`、`mssql` 等别名 |
| `-H, --host <HOST>` | 数据库服务器地址 |
| `-P, --port <PORT>` | 数据库端口 |
| `-u, --user <USER>` | 数据库用户名 |
| `-p, --password <PASSWORD>` | 数据库密码 |
| `-d, --database <NAME>` | 数据库名，Oracle 为服务名 |
| `--path <PATH>` | SQLite 数据库文件路径或 `:memory:` |
| `--tls-mode <MODE>` | TLS 模式，可用值取决于驱动，见下文 TLS 章节 |
| `--tls-ca <FILE>` | 用于校验证书的 CA 文件 |
| `--connect-timeout <DURATION>` | 连接超时，如 `10s`、`1m`，默认 `10s`，范围 `1s` 到 `1h` |
| `-f, --format <FORMAT>` | 输出格式，交互模式仅支持 `table` |
| `-o, --output <FILE>` | 输出文件，`-` 表示标准输出（交互模式不支持） |
| `--no-header` | 省略 CSV 或 TSV 表头 |
| `--max-rows <N>` | 最多输出 N 行，N 必须为正整数（仅非交互模式） |
| `--insert-table <TABLE>` | `insert` 格式的目标表，支持 `schema.table` 和带引号段（仅 `insert` 格式必填） |
| `--insert-batch <N>` | `insert` 格式每条语句合并的行数，默认 `1`，N 必须为正整数（仅 `insert` 格式可用） |
| `--no-pager` | 启动时禁用交互模式的内置全屏分页查看器，会话中可用 `\pager` 切换 |
| `-h, --help` | 显示完整帮助 |
| `--version` | 显示版本 |

退出码 `0` 表示成功、显示帮助或版本，以及交互模式正常退出（单条语句执行失败不会改变交互模式的最终退出码）。退出码 `1` 表示运行时错误（SQL、配置、连接、执行或写入失败），`2` 表示命令行用法错误（包括命令行选项取值非法，例如未知驱动、端口超出范围、未知 TLS 模式或连接超时超出范围）。配置文件中的非法值和缺少必填项仍属于配置错误，返回退出码 `1`。

## 配置文件

配置文件按以下顺序查找，只加载第一个存在的文件，不合并多个文件：

1. `-c, --config <FILE>`
2. 环境变量 `SQL_X_CONFIG`（空值视为未设置）
3. 可执行文件同级的 `sql-x.yaml`
4. 用户主目录的 `.sql-x.yaml`
5. Unix 系统级 `/etc/sql-x/config.yaml`

当前工作目录下的 `sql-x.yaml` **不会**被自动加载。显式指定或由 `SQL_X_CONFIG` 指定的文件不存在时直接报错，不回退。自动查找命中的文件如果解析失败也会直接报错。

上述查找和 `SQL_X_CONFIG` 只在传入 `--connection` 时生效。未传入 `--connection` 时只接受 `--driver` 等命令行连接选项并创建临时连接，完全不读取配置文件，也不继承配置中的连接字段。`--config` 必须与 `--connection` 同时使用，单独传入会报用法错误。

`sql-x` 的连接配置只读取 `SQL_X_CONFIG`，不通过环境变量提供数据库连接参数。PostgreSQL 连接按配置显式构造，不读取 `PG*` 环境变量，也不读取 `~/.postgresql/root.crt`、`.pgpass` 或 service 文件；`tls.ca_file` 为空时使用系统根证书，`disable` 模式不加载任何 TLS 材料。其他库或运行环境可能读取自身环境变量，例如 Oracle 官方驱动运行时会读取 `ORACLE_GO_*` 等变量，它们不属于 `sql-x` 配置。

配置示例（完整示例见 [`sql-x.example.yaml`](sql-x.example.yaml)）：

```yaml
connections:
  local:
    driver: sqlite
    path: ./app.db

  prod:
    driver: postgres
    host: db.example.com
    port: 5432
    user: reporting
    password: change-me
    database: appdb
    connect_timeout: 15s
    tls:
      mode: verify-full
      ca_file: /etc/ssl/certs/db-ca.pem

  report:
    driver: sqlserver
    host: 127.0.0.1
    port: 1433
    user: sa
    password: change-me
    database: appdb
    tls:
      mode: require
```

### 字段说明

| 字段 | 说明 |
| --- | --- |
| `driver` | `postgres`、`mysql`、`mariadb`、`sqlite`、`sqlserver`、`oracle`，支持 `pg`、`sqlite3`、`mssql` 等别名 |
| `host` | 网络数据库地址，默认 `127.0.0.1` |
| `port` | 端口，默认：PostgreSQL `5432`、MySQL/MariaDB `3306`、SQL Server `1433`、Oracle `1521` |
| `user` | 网络数据库必填 |
| `password` | 密码，默认空 |
| `database` | 网络数据库必填，Oracle 为服务名 |
| `path` | 仅 SQLite：数据库文件路径或 `:memory:`，必填 |
| `connect_timeout` | Go duration 字符串，如 `15s`、`1m`，不接受裸数字，默认 `10s`，范围 `1s` 到 `1h` |
| `tls.mode` | TLS 模式，默认 `prefer`，Oracle 默认 `disable` |
| `tls.ca_file` | 自定义 CA 文件，只允许与 `verify-ca` 或 `verify-full` 一起使用，省略时使用系统根证书 |

YAML 严格解析：未知字段、重复键、多个 YAML 文档、类型错误和非法枚举值都会报错。SQLite 连接只接受 `driver`、`path` 和可选的 `connect_timeout`，出现网络连接字段或 `tls` 会报错。网络数据库不接受 `path`。

### 连接选择与优先级

配置文件不保存默认连接，也没有名为 `default` 或唯一连接的隐式选择规则。连接必须显式指定：

- 传入 `--connection <NAME>` 时加载配置文件，选择该命名连接。没有加载配置文件或配置中不存在该连接时会报错。
- 未传入 `--connection` 时只使用 `--driver` 等命令行连接选项创建临时连接，不读取配置文件和环境变量 `SQL_X_CONFIG`，也不继承配置中的连接字段。
- 两者都未传入时报用法错误。

连接参数优先级：**命令行连接选项 > 选中的命名连接 > 内置默认值**。命令行选项可以只覆盖部分字段。

- 显式指定 `--connection` 时，如果该连接配置了驱动，必须与 `--driver` 一致，否则报错。
- `--host`、`--user`、`--password`、`--database`、`--path`、`--tls-mode`、`--tls-ca` 显式传入空字符串，或 `--port`、`--connect-timeout` 显式传入 0，会清除从配置继承的值。清除后按默认值处理，必填项缺失时仍会报错。

### TLS

各驱动支持的 `tls.mode`：

| 驱动 | 支持的模式 |
| --- | --- |
| `postgres` | `disable`、`allow`、`prefer`、`require`、`verify-ca`、`verify-full` |
| `mysql`、`mariadb`、`sqlserver` | `disable`、`prefer`、`require`、`verify-ca`、`verify-full` |
| `oracle` | `disable`、`require`、`verify-full` |
| `sqlite` | 不支持 TLS |

模式含义：

- `disable`：禁用 TLS。
- `allow`（仅 PostgreSQL）：先尝试明文，失败后再尝试 TLS。
- `prefer`：优先使用 TLS 但不校验证书。服务器不支持 TLS 时回退：PostgreSQL、MySQL、MariaDB 回退到明文，SQL Server 回退到仅加密登录包。
- `require`：非 Oracle 驱动使用 TLS 加密但不校验证书，适合自签名证书的测试环境。Oracle 的语义见下文。
- `verify-ca`：校验证书链，不校验服务器主机名。
- `verify-full`：同时校验证书链和服务器主机名。

命令行可用 `--tls-mode`、`--tls-ca` 覆盖配置。将 `--tls-ca` 设为空字符串可以清除从配置继承的 CA 文件。

Oracle 使用官方驱动，TCPS 连接始终校验证书链。`require` 只关闭服务器主机名/DN 匹配，证书仍须由系统根证书信任。`verify-full` 同时校验证书链与服务器主机名：配置 `tls.ca_file` 时会作为临时 `ewallet.pem` 交给官方驱动加载，未配置时使用系统根证书。

## SQL 输入与只读限制

- 输入必须是合法 UTF-8，开头的 UTF-8 BOM 会被忽略。
- 词法扫描按目标数据库方言进行：
  - 注释：`#` 行注释仅用于 MySQL 和 MariaDB，`--` 后必须是空白的要求仅用于 MySQL 和 MariaDB；块注释嵌套用于 PostgreSQL 和 SQL Server。
  - MySQL 和 MariaDB：`/*! ... */`、`/*M! ... */` 可执行注释按代码处理，支持反引号标识符，字符串支持反斜杠转义。
  - 其他方言：PostgreSQL 仅 `E'...'` 使用反斜杠转义并支持 dollar-quoted 字符串；Oracle 支持 `q'...'` 引用；SQL Server 和 SQLite 支持方括号标识符，SQLite 还支持反引号标识符。
- 末尾的空白、分号和注释会被移除。开头的注释和优化器提示会保留。扫描器能识别字符串字面量、带引号标识符等结构，不会误删其中的内容。
- 非交互模式下，SQL 参数替换在规范化和只读检查之前完成，详见“SQL 参数替换”章节。
- 单次执行（文件、`-e`、标准输入或交互模式一次提交）只允许一条 SQL 语句。空输入、仅含注释的输入以及包含多条语句的输入会被拒绝。非交互模式下这些校验在建立连接前完成。
- SQL Server 允许语句之间省略分号。只读检查会在括号深度为 0 的位置检测新的语句起始关键字（例如 `EXEC`、`DECLARE`、`SET`、`CREATE` 等）并拒绝，括号内的子查询、`CASE ... END` 以及 `UNION`、`EXCEPT`、`INTERSECT` 后的 `SELECT` 不受影响。
- 默认只允许只读查询：`SELECT`、只读的 `WITH`、`VALUES`、`TABLE`、`SHOW`、`DESCRIBE`/`DESC`、`EXPLAIN` 以及只读的 `PRAGMA`。写语句会被拒绝并提示添加 `--allow-write`；非交互模式在建立连接前检查，交互模式在每条语句执行前检查。
- 不在白名单内的语句给出简短建议：
  - `USE`：交互模式提示使用 `\use <数据库|路径>`，非交互模式提示使用 `--database`。
  - 事务控制语句：提示 sql-x 默认不支持显式事务，每条语句自动提交。
  - `SET`、`ALTER SESSION`、SQLite `PRAGMA` 赋值等：默认不允许，提示可添加 `--allow-write` 执行。
  - `COPY ... TO STDOUT`：提示改用 `SELECT` 导出。
  - 无法识别的语句：提示检查拼写。
- `--allow-write` 允许写操作并跳过只读检查。SQL Server 的 DML 走执行路径，只报告受影响行数，不输出 `OUTPUT` 子句返回的行。
- 只读检查基于词法分析，无法阻止查询调用的函数或存储过程产生副作用。它按各数据库默认 SQL 模式扫描，无法感知 MySQL 的 `ANSI_QUOTES`、`NO_BACKSLASH_ESCAPES` 或 PostgreSQL 的 `standard_conforming_strings` 等非默认会话设置。需要强隔离时应使用只读数据库账号。

## 交互模式

- 触发方式：传入 `-i/--interactive`，或不传任何 SQL 输入且标准输入是终端时自动进入。`-i` 也可用于管道输入，此时按普通逐行输入处理，不显示提示符也不写历史。
- 主提示符会显示当前连接名和实际生效的数据库或文件，方便确认当前连接。使用命名连接时显示 `连接名:库名` 或 `连接名:文件路径`（如 `sql-x[local-postgres:appdb]> `、`sql-x[local-sqlite:./app.db]> `）。未使用命名连接时仍显示 `驱动:库名` 或 `sqlite:路径`。提示符不包含用户名或密码等凭据，多行续行提示符为 `...> `。
- 输入以分号结束一条 SQL 语句，支持多行输入。未闭合的字符串、带引号/方括号标识符、dollar-quoted 字符串或块注释会自动等待后续行。分号后仅有空白或注释时也视为语句结束。EOF 时如果还有未以分号结束的内容，会先作为一条 SQL 提交执行再退出。
- 一次提交的缓冲仍只允许一条 SQL 语句。同一缓冲中包含多条语句时会报错并清空缓冲，但会话继续。
- 元命令只在 `-i` 交互模式中识别，且必须位于缓冲区为空时的独立整行。只支持以下完整反斜杠命令，不提供短写别名、点命令或各数据库原生客户端的其他元命令。未使用 `-i` 时的 `-e`、SQL 文件和管道输入始终只识别 SQL。

  | 命令 | 作用 |
  | --- | --- |
  | `\help [命令]` | 显示全部帮助或某个命令的详细说明 |
  | `\quit` | 退出交互模式 |
  | `\conninfo` | 显示当前连接名、驱动、主机、端口、数据库或文件、用户，以及 PostgreSQL 模式、SQL Server 架构或 Oracle 方案，不含密码 |
  | `\connections` | 列出配置中的命名连接，结果列为 `name`、`current`、`target`，不含密码 |
  | `\connect <连接名>` | 切换到配置文件中的另一个命名连接 |
  | `\use <数据库\|路径>` | 在当前连接上切换数据库或 SQLite 文件，Oracle 的目标为服务名 |
  | `\databases [模式]` | 列出可切换数据库，结果列为 `name`、`current` |
  | `\schemas [模式]` | 列出 schema，结果列为 `name`、`owner` |
  | `\tables [schema.]模式` | 列出表，结果列为 `schema`、`name` |
  | `\views [schema.]模式` | 列出视图，结果列为 `schema`、`name` |
  | `\indexes`、`\indexes [schema.]表` | 列出全部用户索引或指定表的索引，结果列为 `schema`、`table`、`name`、`unique`、`primary`、`columns` |
  | `\describe [schema.]表` | 查看表或视图的列结构，结果列为 `position`、`column`、`type`、`nullable`、`default`、`primary_key` |
  | `\pager [auto\|on\|off]` | 查看或切换本次会话的分页查看器，默认 `auto`，使用 `--no-pager` 启动时初始为 `off` |

- 模式匹配默认不区分大小写，支持 `*` 和 `?`。用双引号或单引号包裹的部分按原样精确匹配，可表达大小写敏感、含点或含通配符的标识符，例如 `\describe "MySchema"."My.Table"`。
  - `\describe` 和 `\indexes` 的表名会把 `*` 和 `?` 按字面字符处理，不展开为通配符。
  - 查询表、视图、索引和列结构时，省略 schema 会排除各驱动的系统 schema，显式指定时可以查询系统 schema。匹配到多个同名表或视图时会要求显式指定 schema。
  - Oracle 的 `all_tab_columns.data_default` 是 LONG 类型，当前官方驱动读取时会产生协议错误，因此 Oracle 的 `\describe` 在 `default` 列显示 `NULL`。
- `\conninfo` 按数据库原生称呼显示当前模式（PostgreSQL）、架构（SQL Server）或方案（Oracle）。MySQL、MariaDB 的 schema 与数据库同名，SQLite 没有独立 schema，均不显示这一行。
- `\use` 和 `\connect` 都通过重新连接完成，成功建立新连接后才替换旧连接并更新提示符，失败时保留原连接。重连不会保留服务器端临时表、会话变量等会话状态。
  - `\use` 只修改本次会话的有效目标，不改配置文件，也不改变 `--allow-write` 设置。
  - `\connect` 总是使用配置文件中的完整目标，并清除此前 `\use` 的临时覆盖。
- `--allow-write` 作用于整个会话，切换连接不会改变该设置；未启用时每条 SQL 都会重新执行只读检查。`\tables`、`\describe` 等元命令不需要 `--allow-write`。
- 查询类元命令的结果同样使用 `table` 格式；终端分页开启时进入查看器。状态摘要、`\conninfo`、`\help`、`\pager` 及切换提示写到 stderr。`\pager` 只影响本次会话，不改变启动参数。
- 未知元命令会提示错误并继续，不会发送给数据库。以 `.` 开头的行不是元命令，仍按普通 SQL 输入处理。已识别的旧写法（如 `\q`、`\h`、`\l`、`\dt`）会报告“未知元命令”，并提示对应的完整命令。
- 交互会话会复用当前连接。在 SQLite `:memory:` 中建表后，后续语句可以继续访问同一内存数据库。`\use` 切换到另一个 SQLite 文件时只打开已存在的文件（`:memory:` 除外），不会因路径拼错创建空库。
- 单条语句的语法/执行错误或只读限制错误只输出到 stderr，不退出会话。正常退出（`\quit` 或 EOF）返回退出码 `0`，即使会话中出现过单条语句错误。
- 查询结果固定使用 `table` 格式输出到标准输出。交互模式**不支持 `--output`**（包括 `--output -`）和 `--max-rows`，传入非 `table` 的 `--format` 也会报用法错误。需要其他格式时请使用非交互模式。提示符、行编辑回显、错误和状态摘要都写入 stderr，因此 `sql-x -i > out.txt` 时 stdout 文件只包含查询结果。输出被重定向时不会启动全屏查看器。
- 标准输入输出都是终端时，交互模式默认使用内置的全屏分页查看器（纯 Go 实现，不依赖外部 `less`/`more`，兼容 Windows 终端和旧版控制台）。查看器使用备用屏幕，退出后恢复原来的终端画面，不保留全屏结果。需要保存结果时请使用非交互模式重定向或 `--output`。
  - 表格固定表头，`↑/↓`、`PgUp/PgDn`/空格、`Home`/`End`、`G`（读完全部并跳到末尾）、`←/→`（按整列横向滚动）控制浏览，`q`/`Esc`/`Ctrl+C` 退出。
  - 全屏查看器按需流式读取结果：只在向下浏览接近已加载末尾时继续向游标要行，提前退出会取消查询并等待游标关闭。已读行超过内存上限（默认 1000 行）后写入临时文件，退出时删除。因此浏览大结果时查询、游标和临时磁盘空间会持续存在，直到退出或读完。
  - 表格列宽在首屏出现前用表头和前 100 行采样确定，每列最大 60 个显示宽度单位，后续超宽单元格截断并显示 `…`。表头和所有数据行共用同一份列宽和横向偏移，始终严格对齐。读完并显示最后一行时在下方显示底边框。
  - 状态栏在未读完时显示“至少 N 行”，按 `G` 读取全部时显示“正在读取全部结果… 已读 N 行”，读到末尾才显示“共 N 行”。中途出错时保留已读行并在状态栏提示，退出后再把完整错误写到 stderr。
  - 采样阶段已经读完且能在当前终端内完整显示的小结果会直接按普通表格输出，不进入全屏查看器。完整的表格包含底部边框。
  - `--no-pager` 让分页模式初始为 `off`，会话中可用 `\pager auto|on|off` 切换。标准输入或标准输出不是终端，或分页模式为 `off` 时，直接输出完整 `table` 表格，不进入查看器。
- 输入阶段按 `Ctrl+C` 清空当前已输入的多行内容并回到主提示符。查询或元命令执行期间按 `Ctrl+C` 取消当前操作：查询取消后打印 `查询已取消`，元命令取消后打印 `操作已取消`，随后返回提示符，不退出会话。取消依赖各数据库驱动对上下文取消的支持。如果驱动不响应取消，可能需要等待操作自然结束。
- 终端下使用行编辑和历史记录，默认历史文件为 `~/.sql-x_history`。历史文件以 `0600` 权限创建，已有历史文件加载时会收紧为 `0600`，历史读写失败不影响会话启动。无法确定用户主目录时禁用历史。`Ctrl+D` 在输入行为空时退出会话。

## 输出

| 输出选项 | 结果 |
| --- | --- |
| 无 | 非交互模式且未指定 `--format`/`--output` 时，标准输出是终端用 `table`，否则用 `csv` |
| `--format FORMAT` | 指定格式输出到标准输出，`table` 仅允许在终端使用（交互模式只能使用 `table`） |
| `--output FILE` | 省略 `--format` 时按 `csv` 写入文件 |
| `--format FORMAT --output FILE` | 指定格式写入文件，不能使用 `table` |
| `--output -` | 写入标准输出，省略 `--format` 时同样按 `csv` 输出 |
| `--no-header` | 仅 `csv` 和 `tsv` 可用，省略表头行 |
| `--max-rows N` | 最多输出 N 行，达到上限时在状态摘要中提示结果可能被截断 |
| `--insert-table TABLE` | `insert` 格式的目标表，必填，支持 `schema.table` 和带引号段 |
| `--insert-batch N` | `insert` 格式每条语句合并的行数，默认 `1`，仅 `insert` 格式可用 |

- `table` 只用于终端展示，不能与 `--output` 同时使用（包括 `--output -`）。交互模式固定使用 `table` 格式，禁止 `--output` 和 `--max-rows`，结果直接写到标准输出。
- 非交互模式下 `csv`、`tsv`、`json`、`jsonl`、`markdown` 和 `insert` 按游标逐行写出，sql-x 不额外缓存全部结果。`table` 需要先计算列宽，会收集完整结果后再输出。
- `--output FILE` 会先写入同目录临时文件，全部成功后再替换目标文件，中途失败会清理临时文件；非 Windows 平台会保留原文件，Windows 替换阶段极端失败时旧文件可能无法保留。
- `--max-rows` 达到上限后会再读取一行判断是否截断，摘要显示 `返回前 N 行（已达到 --max-rows 上限）`。结果恰好为 N 行时仍显示 `返回 N 行`。
- 中途发生数据库读取错误或写入错误时，标准输出可能已有部分内容，`json` 等格式可能不是完整文档。文件输出不会提交未完成的内容。
- 成功执行后的状态摘要写入 stderr，例如 `返回 2 行`、`执行成功，影响 3 行`、`执行成功`。
- `table` 和 `markdown` 中，`NULL` 显示为 `NULL`，二进制值显示为 `<N bytes>`，换行、制表符和其他控制字符会被转义。Markdown 还会转义 `|` 和 `\`。
- `csv` 和 `tsv` 中，`NULL` 写为空字段，二进制值写为小写并带 `0x` 前缀的十六进制字符串。字段需要时按 CSV 规则加引号，记录之间用 `\n` 换行（字段内的换行保留在带引号字段中）。
- `json` 输出紧凑 JSON 数组，`jsonl` 每行输出一个对象。`NULL` 为 `null`，二进制值为 `"0x..."` 字符串。普通值统一按文本保存，因此数字和日期在 JSON 中也是字符串。重复列名的后续列追加 `_2`、`_3` 等后缀。
- 空结果集仍保留结构：`table`、`csv`、`tsv`、`markdown` 保留表头，`json` 输出 `[]`，`jsonl` 和 `insert` 不输出内容。不返回行集的语句（如 `INSERT`、`UPDATE`、DDL）不产生 stdout 输出，只在 stderr 报告状态及受影响行数（若有）。

### INSERT 输出格式

`--format insert --insert-table <TABLE>` 按查询结果生成 INSERT 语句，始终显式写出列清单，每条语句以分号加换行结束。`--insert-batch N` 默认是 `1`，大于 `1` 时每 N 行合并为一条多行 VALUES 语句，最后不足 N 行的部分单独成条：

```sql
INSERT INTO "public"."users" ("id", "name") VALUES (1, 'Alice');
INSERT INTO "public"."users" ("id", "name") VALUES (1, 'Alice'), (2, 'Bob');
```

- 目标表名由 `--insert-table` 指定，按点拆分为多个段，支持 `public.users`、`` `my schema`.users ``、`public."my.table"`、`[dbo].[users]` 等写法。带双引号、反引号或方括号包裹的段内可以包含点和成对转义引号，去掉原有引号后按目标方言重新引用。未加引号的段按方言的标识符规则折叠大小写：`postgres` 折叠为小写，`oracle` 折叠为大写，其他方言保持原样；加引号的段保留原大小写。
- 标识符按目标方言引用：`postgres`、`sqlite`、`oracle` 使用双引号并双写内部双引号；`mysql`、`mariadb` 使用反引号并双写内部反引号；`sqlserver` 使用方括号并把内部 `]` 写成 `]]`。列名同样按此规则引用。
- 非 NULL 普通值（`KindText`）按查询结果的列类型元数据决定字面量形式。`NULL` 输出 `NULL`，行的单元格少于列数时缺失列按 `NULL` 处理。
- 数值列和布尔列按目标方言与源结果列的数据库类型名输出不带引号的字面量：
  - 数值类型按方言识别：`postgres` 支持 `SMALLINT`、`INTEGER`、`INT`、`INT2`、`INT4`、`INT8`、`BIGINT`、`SERIAL` 系列（`SERIAL`、`BIGSERIAL`、`SMALLSERIAL`、`SERIAL2`、`SERIAL4`、`SERIAL8`）、`NUMERIC`、`DECIMAL`、`REAL`、`FLOAT4`、`FLOAT8`、`DOUBLE PRECISION`、`MONEY`；`mysql`、`mariadb` 支持 `TINYINT`、`SMALLINT`、`MEDIUMINT`、`INT`、`INTEGER`、`BIGINT`、`DECIMAL`、`NUMERIC`、`FLOAT`、`DOUBLE`、`REAL`；`sqlite` 支持声明类型 `INTEGER`、`INT`、`SMALLINT`、`BIGINT`、`TINYINT`、`MEDIUMINT`、`REAL`、`DOUBLE`、`FLOAT`、`NUMERIC`、`DECIMAL`；`sqlserver` 支持 `BIGINT`、`INT`、`SMALLINT`、`TINYINT`、`DECIMAL`、`NUMERIC`、`MONEY`、`SMALLMONEY`、`FLOAT`、`REAL`；`oracle` 支持 `NUMBER`、`DECIMAL`、`FLOAT`、`BINARY_FLOAT`、`BINARY_DOUBLE`、`INTEGER`。
  - 数值文本需符合可选正负号、整数或小数、科学计数法，才输出为不带引号的数字；空串、`NaN`、`Infinity` 或包含其他字符时回退为字符串字面量。
  - 布尔类型：`postgres`、`mysql`、`mariadb` 的 `BOOL`、`BOOLEAN` 按 `true`/`TRUE`/`t`/`1` 和 `false`/`FALSE`/`f`/`0` 识别，输出 `TRUE` 或 `FALSE`；`sqlserver` 的 `BIT` 按同样规则识别，输出 `1` 或 `0`；无法识别时回退为字符串字面量。`sqlite` 和 `oracle` 暂不按布尔类型处理。
  - 其他类型（文本、日期时间、UUID、JSON 等）或类型名为空（例如表达式列、驱动未提供类型名）时保持字符串字面量，数值文本也会加引号。字符串回退依赖目标列的隐式转换，仍可用于跨库导入。
- 文本转义规则：

  | 驱动/方言 | 文本字面量规则 |
  | --- | --- |
  | `postgres` | 单引号双写；值含反斜杠时改用 `E'...'`，并转义反斜杠和控制字符，不依赖 `standard_conforming_strings` |
  | `mysql`、`mariadb` | 单引号双写，反斜杠转义为 `\\`，控制字符转义为 `\n`、`\r`、`\0`、`\Z`、`\t`、`\b` 等 |
  | `sqlite`、`oracle` | 只把单引号双写 |
  | `sqlserver` | 单引号双写；值含非 ASCII 字符时加 `N` 前缀 |

- 文本值含 NUL 字节（`0x00`）时，`mysql`、`mariadb` 转义为 `\0`，其他方言返回带行号和列名的错误，不输出坏 SQL。
- 二进制值（`KindBinary`）按方言输出：`postgres` 为 `'\x<小写十六进制>'::bytea`，`mysql`、`mariadb` 和 `sqlite` 为 `X'<大写十六进制>'`，`sqlserver` 为 `0x<大写十六进制>`，`oracle` 为 `HEXTORAW('<大写十六进制>')`。
- 结果集中存在重复列名时开始写出前报错，并提示在查询中使用 `AS` 为列起别名。MySQL、MariaDB、SQLite 和 SQL Server 的列名不区分大小写，仅大小写不同的列名也会被视为重复；PostgreSQL 和 Oracle 的带引号列名区分大小写。空结果集和无行集不写任何输出。`--output`、`--output -` 和 `--max-rows` 对 `insert` 正常生效，`--no-header` 不能与 `insert` 一起使用，交互模式也不支持 `insert`。
- 已知限制：
  - 列类型元数据由数据库驱动按查询结果提供。类型名为空（如表达式列）或不在上述数值、布尔列表中的类型按字符串字面量输出，依赖目标列类型转换回原值；例如 `Oracle` 的 `DATE` 文本转换受 `NLS_DATE_FORMAT` 等 NLS 参数影响。
  - 部分数据库会把别名类型归一化为底层类型，例如 MySQL/MariaDB 的 `BOOL`/`BOOLEAN` 通常由驱动报告为 `TINYINT`，此时按数值列输出 `1`/`0`，目标列仍可正常还原。
  - MySQL/MariaDB 在服务器启用 `NO_BACKSLASH_ESCAPES` 时，生成的反斜杠转义可能被按字面处理，导致数据与预期不一致。

## 实现说明与限制

- PostgreSQL 使用 `database/sql` 与 `pgx/v5/stdlib` 驱动（扩展查询协议，服务端不允许一次执行多条语句）。`bytea` 解码为二进制，`boolean` 输出为 `true`/`false`，`timestamptz` 统一格式化为 UTC。
- MySQL 与 MariaDB 使用 `go-sql-driver/mysql` 文本协议，二进制列按列类型识别。MariaDB 的 `RETURNING` 结果会作为行集输出。
- SQLite 使用纯 Go 的 `modernc.org/sqlite`。SQL Server 使用微软官方驱动 `microsoft/go-mssqldb`。Oracle 使用 Oracle 官方纯 Go 驱动 `github.com/oracle/go-oracledb/v26`。
- Oracle 的 DML 自动提交。受“一次只执行一条语句”约束，Oracle 匿名 PL/SQL 块以及 SQL Server 多语句批处理不受支持。Oracle 官方驱动未支持的类型（如 `XMLTYPE`、`ROWID`、`BFILE` 等）不在支持范围内。
- 非交互模式的 `csv`、`tsv`、`json`、`jsonl`、`markdown` 和 `insert` 逐行流式输出。终端默认的 `table` 需要收集完整结果计算列宽，超大结果集可用 `--max-rows` 限制行数或改用流式格式。交互模式的全屏查看器按需流式读取，并把已浏览的大结果缓存到临时文件。

## 开发与测试

```bash
gofmt -l .
go vet ./...
go test ./...
```

默认测试不依赖外部服务，覆盖按方言扫描 SQL 与只读检查、流式输出与 `--max-rows`、输出文件替换、游标提前关闭、YAML 配置与查找、命令行解析、输出格式、SQLite 端到端与交互复用，以及各驱动连接配置、标准 TLS 证书链握手和 Oracle 临时 wallet 配置。交互相关测试还覆盖输入会话与查询取消，以及全屏分页查看器的按键滚动、固定表头、表格底边框、横向对齐、小结果直出、按需读取、临时文件缓存、列宽截断和提前退出取消等。CI 流水线在推送 `v*` 标签或手动触发时运行格式检查、`go vet` 和这些测试，并交叉编译全部发布平台。

如需验证真实网络数据库，可运行：

```bash
./scripts/integration-test.sh
```

脚本会通过 Docker 启动 PostgreSQL、MySQL、MariaDB、SQL Server 和 Oracle Free，并运行 `internal/db` 中的 `TestIntegration*` 集成测试，未设置 `SQL_X_TEST_*` 时这些测试会自动跳过。首次运行需要拉取镜像，且 Docker 环境需有足够内存。集成测试中 MySQL 和 SQL Server 使用 `prefer` 走不校验证书的加密连接，其余使用普通 TCP，不包含自定义 CA 校验和 Oracle TCPS 的真实握手测试。

如需验证常见字段类型的解码与输出格式，可运行字段类型覆盖测试：

```bash
./scripts/type-coverage-test.sh            # 测试全部六类数据库
./scripts/type-coverage-test.sh sqlite postgres
```

测试数据位于 `scripts/type-fixtures/`，每类数据库包含常规值、全 `NULL` 和空值/边界值三行数据。测试按各数据库支持情况覆盖数值、布尔、字符串、二进制、日期时间、JSON 等常见类型，以及部分数据库特有类型（如 PostgreSQL 的数组/枚举、MariaDB 的 UUID/INET6、SQL Server 的 `UNIQUEIDENTIFIER` 等）。Oracle 测试数据不包含官方驱动未支持的 `XMLTYPE` 等类型。脚本会逐个启动容器、加载数据并运行 `internal/db` 与 `internal/app` 中的 `TestTypeCoverage`，每个数据库测试完成后立即释放容器。SQLite 使用本地临时数据库文件。设置 `SQL_X_TYPE_DEBUG=1` 可在测试前额外打印查询结果的 JSON。

## 开源协议

本项目采用 [GNU General Public License v3.0 only](LICENSE) 授权（SPDX 标识：`GPL-3.0-only`）。
