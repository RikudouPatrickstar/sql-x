// Package meta 定义 sql-x 交互模式的统一元命令语法、命令说明和参数解析。
//
// 元命令只使用反斜杠前缀和完整命令名，不提供缩写、别名或点命令。该包不直接
// 执行命令，也不依赖数据库驱动，方便单独测试解析与帮助文本。
package meta

import (
	"fmt"
	"strings"
)

// Command 描述一个元命令的规范名称、用法和帮助信息。
type Command struct {
	Name    string
	Usage   string
	Summary string
	Details string
}

// commands 的顺序同时决定 \help 中命令的展示顺序，保持稳定便于阅读和测试。
var commands = []Command{
	{
		Name:    "help",
		Usage:   `\help [命令]`,
		Summary: "显示全部帮助或某个命令的用法",
		Details: "不带参数时列出全部元命令。带命令名时显示该命令的详细说明，例如 \\help tables。",
	},
	{
		Name:    "quit",
		Usage:   `\quit`,
		Summary: "退出交互模式",
		Details: "直接结束当前交互会话，不执行后续输入。",
	},
	{
		Name:    "conninfo",
		Usage:   `\conninfo`,
		Summary: "显示当前连接信息（不含密码）",
		Details: "显示当前命名连接、驱动、主机、端口、数据库或文件以及用户。PostgreSQL 显示当前模式，SQL Server 显示当前架构，Oracle 显示当前方案，不含密码。",
	},
	{
		Name:    "connections",
		Usage:   `\connections`,
		Summary: "列出配置中的命名连接",
		Details: "列出配置文件中的全部命名连接，结果为 name、current、target。current 标记当前使用的命名连接，target 显示不含密码的连接目标。",
	},
	{
		Name:    "connect",
		Usage:   `\connect <连接名>`,
		Summary: "切换到配置中的另一个命名连接",
		Details: "使用配置文件中的完整连接设置重新连接，连接失败时保留原连接。会清除此前通过 \\use 临时指定的数据库或路径。",
	},
	{
		Name:    "use",
		Usage:   `\use <数据库|路径>`,
		Summary: "在当前连接上切换数据库或 SQLite 文件",
		Details: "通过重新连接切换数据库或 SQLite 文件。SQLite 只打开已存在的文件（:memory: 除外），Oracle 使用服务名。失败时保留原连接。切换会清除服务器端会话状态，但不修改配置文件或只读设置。",
	},
	{
		Name:    "databases",
		Usage:   `\databases [模式]`,
		Summary: "列出可切换的数据库",
		Details: "支持 * 和 ? 通配符，默认不区分大小写。用双引号或单引号包裹的部分按原样匹配。Oracle 无法枚举数据库，会报错并提示使用 \\use 或 \\connect。",
	},
	{
		Name:    "schemas",
		Usage:   `\schemas [模式]`,
		Summary: "列出 schema",
		Details: "支持 * 和 ? 通配符，默认不区分大小写。用双引号或单引号包裹的部分按原样匹配。MySQL 中 schema 与数据库同名，SQLite 中为 main、temp 和已附加的数据库，Oracle 中为可访问的用户。",
	},
	{
		Name:    "tables",
		Usage:   `\tables [schema.]模式`,
		Summary: "列出表",
		Details: "省略 schema 时排除各驱动的系统 schema，显式指定时只查该 schema。表和 schema 支持 *、? 通配符。标识符含点或需区分大小写时使用双引号。",
	},
	{
		Name:    "views",
		Usage:   `\views [schema.]模式`,
		Summary: "列出视图",
		Details: "匹配规则与 \\tables 相同，只是列出视图。",
	},
	{
		Name:    "indexes",
		Usage:   `\indexes` + "\n         " + `\indexes [schema.]表`,
		Summary: "列出索引",
		Details: "不带参数时列出用户 schema 下的全部索引，指定表时只列出该表的索引。表名必须能唯一确定一张表，通配符按字面字符处理。标识符含点或需区分大小写时使用双引号。",
	},
	{
		Name:    "describe",
		Usage:   `\describe [schema.]表`,
		Summary: "查看表或视图的列结构",
		Details: "表名必填。省略 schema 时在用户 schema 中查找，匹配到多个对象时会要求显式指定 schema。通配符按字面字符处理，标识符含点或需区分大小写时使用双引号。Oracle 官方驱动无法读取 LONG 类型的 data_default，因此 default 列显示为 NULL。",
	},
	{
		Name:    "format",
		Usage:   `\format [格式]`,
		Summary: "查看或切换当前会话的输出格式",
		Details: "可选值与 --format 相同：table、csv、tsv、json、jsonl（别名 ndjson）、markdown。切换只影响本次交互会话，不会改动启动参数。",
	},
	{
		Name:    "pager",
		Usage:   `\pager [auto|on|off]`,
		Summary: "查看或切换交互模式的分页查看器",
		Details: "auto 与 on 在终端交互模式下启用内置全屏查看器，已读完且能完整显示的小结果直接输出。off 或启动参数 --no-pager 始终直接输出到终端。切换只影响本次交互会话。",
	},
}

// Commands 返回全部元命令定义的副本。
func Commands() []Command {
	return append([]Command(nil), commands...)
}

// Lookup 按规范名称查找命令。命令名不区分大小写，但不接受任何缩写或别名。
func Lookup(name string) (Command, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, command := range commands {
		if command.Name == name {
			return command, true
		}
	}
	return Command{}, false
}

// helpUsage 返回命令帮助中展示的单行用法，多个写法用“或”连接。
func helpUsage(command Command) string {
	parts := strings.Split(command.Usage, "\n")
	if len(parts) == 1 {
		return strings.TrimSpace(command.Usage)
	}
	usages := make([]string, len(parts))
	for i, part := range parts {
		usages[i] = strings.TrimSpace(part)
	}
	return strings.Join(usages, " 或 ")
}

// FormatUsage 把命令的多行用法格式化为单行，供错误提示复用。
func FormatUsage(command Command) string {
	return helpUsage(command)
}

// HelpText 返回不带主题的全部元命令帮助。
func HelpText() string {
	text := "交互模式元命令：\n"
	for _, command := range commands {
		text += fmt.Sprintf("  %s — %s\n", helpUsage(command), command.Summary)
	}
	text += "\n输入以分号结束一条 SQL 语句。元命令只在行首且没有未完成 SQL 时识别。\n" +
		"只支持以上完整反斜杠命令，不提供缩写或点命令。使用 \\help <命令> 查看详细说明。\n"
	return text
}

// TopicHelp 返回单个命令的帮助。topic 可以带或不带前导反斜杠。
func TopicHelp(topic string) (string, error) {
	name, err := normalizeTopic(topic)
	if err != nil {
		return "", err
	}
	command, ok := Lookup(name)
	if !ok {
		return "", fmt.Errorf("未知元命令 %s。使用 \\help 查看全部命令", displayName(name))
	}
	usage := strings.ReplaceAll(helpUsage(command), " 或 ", "\n     或 ")
	return fmt.Sprintf("用法：%s\n说明：%s\n%s\n", usage, command.Summary, command.Details), nil
}
