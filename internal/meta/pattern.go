package meta

import (
	"fmt"
	"regexp"
	"strings"
)

// Pattern 是编译后的标识符匹配模式。
//
// 反斜杠参数中的普通文本不区分大小写，并支持 *、? 通配符；被单引号或双引号
// 包裹的文本按原样精确匹配，通配符也作为普通字符处理，因此可以表达大小写敏感
// 或包含点、星号的真实标识符。
type Pattern struct {
	re *regexp.Regexp
}

// Match 报告 name 是否完整匹配当前模式。
func (p Pattern) Match(name string) bool {
	return p.re.MatchString(name)
}

// Reference 是省略或显式指定 schema 的对象引用。
type Reference struct {
	Schema *Pattern
	Object Pattern
}

// ParsePattern 编译一个标识符模式。allowWildcards 为 false 时 * 和 ? 也按
// 字面字符处理，用于只接受确定表名的 \describe 和 \indexes。
func ParsePattern(raw string, allowWildcards bool) (Pattern, error) {
	parts, err := parsePatternParts(raw)
	if err != nil {
		return Pattern{}, err
	}
	var expression strings.Builder
	expression.WriteString("^")
	for _, part := range parts {
		switch {
		case part.quoted:
			expression.WriteString(regexp.QuoteMeta(part.text))
		case allowWildcards:
			expression.WriteString("(?i:")
			expression.WriteString(globExpression(part.text))
			expression.WriteString(")")
		default:
			expression.WriteString("(?i:")
			expression.WriteString(regexp.QuoteMeta(part.text))
			expression.WriteString(")")
		}
	}
	expression.WriteString("$")
	compiled, err := regexp.Compile(expression.String())
	if err != nil {
		return Pattern{}, fmt.Errorf("无效的匹配模式 %q：%w", raw, err)
	}
	return Pattern{re: compiled}, nil
}

// ParseReference 从 "[schema.]对象" 中拆出 schema 和对象模式。只有引号外的
// 第一个点才作为分隔符，因此 "My.Schema"."My.Table" 会得到两个完整的标识符。
func ParseReference(raw string, allowWildcards bool) (Reference, error) {
	schemaRaw, objectRaw, hasSchema, err := splitReference(raw)
	if err != nil {
		return Reference{}, err
	}
	object, err := ParsePattern(objectRaw, allowWildcards)
	if err != nil {
		return Reference{}, err
	}
	if strings.TrimSpace(objectRaw) == "" {
		return Reference{}, fmt.Errorf("对象名不能为空")
	}
	if !hasSchema {
		return Reference{Object: object}, nil
	}
	if strings.TrimSpace(schemaRaw) == "" {
		return Reference{}, fmt.Errorf("schema 名不能为空")
	}
	schema, err := ParsePattern(schemaRaw, allowWildcards)
	if err != nil {
		return Reference{}, err
	}
	return Reference{Schema: &schema, Object: object}, nil
}

// splitReference 按引号外的第一个点拆分 schema 和对象，保留原始引号供模式
// 编译阶段区分字面量与通配符。
func splitReference(raw string) (schema, object string, hasSchema bool, err error) {
	var quote byte
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case quote == '"':
			if c == '\\' && i+1 < len(raw) && (raw[i+1] == '"' || raw[i+1] == '\\') {
				i++
				continue
			}
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '.':
			return raw[:i], raw[i+1:], true, nil
		}
	}
	if quote != 0 {
		return "", "", false, fmt.Errorf("标识符引号未闭合")
	}
	return "", raw, false, nil
}

type patternPart struct {
	text   string
	quoted bool
}

// parsePatternParts 把带引号的原始标识符拆成未加引号和加引号的片段。相邻片段
// 会直接拼接，因此 foo"Bar" 可以表达前段不区分大小写、后段精确匹配。
func parsePatternParts(raw string) ([]patternPart, error) {
	var parts []patternPart
	for i := 0; i < len(raw); {
		switch raw[i] {
		case '\'':
			end := i + 1
			for end < len(raw) && raw[end] != '\'' {
				end++
			}
			if end >= len(raw) {
				return nil, fmt.Errorf("标识符单引号未闭合")
			}
			parts = append(parts, patternPart{text: raw[i+1 : end], quoted: true})
			i = end + 1
		case '"':
			var text strings.Builder
			end := i + 1
			closed := false
			for end < len(raw) {
				if raw[end] == '\\' && end+1 < len(raw) && (raw[end+1] == '"' || raw[end+1] == '\\') {
					text.WriteByte(raw[end+1])
					end += 2
					continue
				}
				if raw[end] == '"' {
					closed = true
					break
				}
				text.WriteByte(raw[end])
				end++
			}
			if !closed {
				return nil, fmt.Errorf("标识符双引号未闭合")
			}
			parts = append(parts, patternPart{text: text.String(), quoted: true})
			i = end + 1
		default:
			start := i
			for i < len(raw) && raw[i] != '\'' && raw[i] != '"' {
				i++
			}
			parts = append(parts, patternPart{text: raw[start:i]})
		}
	}
	return parts, nil
}

// globExpression 把未加引号的文本转换为正则片段。文本已经处于不区分大小写的
// 分组中，这里只处理通配符并转义其他元字符。
func globExpression(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	return b.String()
}
