package meta

import (
	"fmt"
	"strings"
	"unicode"
)

// Argument 是解析后的一个参数。Value 去掉了用于分组和转义的引号；Raw 保留
// 原始引号信息，供标识符模式解析区分“通配符”和“按原样匹配的字面量”。
type Argument struct {
	Value string
	Raw   string
}

// Invocation 是一条已经解析的元命令调用。
type Invocation struct {
	Name string
	Args []Argument
}

// legacyHints 为常见的旧写法或原生客户端写法给出完整命令提示，仅作为错误
// 提示，不会把旧写法当作别名执行。
var legacyHints = map[string]string{
	"q":  `\quit`,
	"h":  `\help`,
	"?":  `\help`,
	"l":  `\databases`,
	"dt": `\tables`,
	"dv": `\views`,
	"di": `\indexes`,
	"dn": `\schemas`,
	"d":  `\describe`,
	"c":  `\connect 或 \use`,
}

// Parse 解析一整行元命令。调用方应保证 line 是缓冲区为空时的完整输入行。
func Parse(line string) (Invocation, error) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, `\`) {
		return Invocation{}, fmt.Errorf("不是元命令")
	}
	body := strings.TrimSpace(strings.TrimPrefix(trimmed, `\`))
	if body == "" {
		return Invocation{}, fmt.Errorf(`元命令不能为空。使用 \help 查看全部命令`)
	}

	name, rest := splitFirstWord(body)
	name = strings.ToLower(name)
	if _, ok := Lookup(name); !ok {
		message := fmt.Sprintf("未知元命令 \\%s。使用 \\help 查看全部命令", name)
		if hint, exists := legacyHints[name]; exists {
			message = fmt.Sprintf("未知元命令 \\%s，是否想输入 %s？使用 \\help 查看全部命令", name, hint)
		}
		return Invocation{}, fmt.Errorf("%s", message)
	}

	args, err := tokenize(rest)
	if err != nil {
		return Invocation{}, err
	}
	return Invocation{Name: name, Args: args}, nil
}

// splitFirstWord 以空白分隔命令名和剩余参数文本。
func splitFirstWord(text string) (string, string) {
	for index, r := range text {
		if unicode.IsSpace(r) {
			return text[:index], strings.TrimSpace(text[index:])
		}
	}
	return text, ""
}

// tokenize 按空白拆分参数，支持单引号和双引号分组。
//
// 单引号内按字面保留全部内容；双引号内可用反斜杠转义双引号和反斜杠，其余
// 反斜杠按字面保留。引号外的反斜杠不做转义，避免破坏 Windows 路径。
func tokenize(text string) ([]Argument, error) {
	var (
		args         []Argument
		value        strings.Builder
		raw          strings.Builder
		tokenStarted bool
		quote        byte
	)
	flush := func() {
		if !tokenStarted {
			return
		}
		args = append(args, Argument{Value: value.String(), Raw: raw.String()})
		value.Reset()
		raw.Reset()
		tokenStarted = false
	}

	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote == '\'':
			raw.WriteByte(c)
			if c == '\'' {
				quote = 0
			} else {
				value.WriteByte(c)
			}
		case quote == '"':
			raw.WriteByte(c)
			if c == '\\' && i+1 < len(text) && (text[i+1] == '"' || text[i+1] == '\\') {
				i++
				raw.WriteByte(text[i])
				value.WriteByte(text[i])
				continue
			}
			if c == '"' {
				quote = 0
			} else {
				value.WriteByte(c)
			}
		case unicode.IsSpace(rune(c)):
			flush()
		case c == '\'' || c == '"':
			quote = c
			tokenStarted = true
			raw.WriteByte(c)
		default:
			tokenStarted = true
			raw.WriteByte(c)
			value.WriteByte(c)
		}
	}

	if quote != 0 {
		return nil, fmt.Errorf("元命令参数引号未闭合")
	}
	flush()
	return args, nil
}

// normalizeName 把用户输入的帮助主题规范为命令名。
func normalizeName(raw string) string {
	name := strings.TrimSpace(raw)
	name = strings.TrimPrefix(name, `\`)
	return strings.ToLower(strings.TrimSpace(name))
}

// normalizeTopic 校验并规范化帮助主题，返回空命令名时报告错误。
func normalizeTopic(raw string) (string, error) {
	name := normalizeName(raw)
	if name == "" {
		return "", fmt.Errorf(`\help 需要命令名，例如 \help tables`)
	}
	return name, nil
}

// displayName 返回适合展示在错误信息中的反斜杠命令名。
func displayName(raw string) string {
	return `\` + normalizeName(raw)
}
