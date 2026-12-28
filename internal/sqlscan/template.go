package sqlscan

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// IsValidParamName 报告参数名是否合法：以字母或下划线开头，后续只能包含
// 字母、数字和下划线。参数名区分大小写，且只支持 ASCII 字符。
func IsValidParamName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if b >= utf8.RuneSelf {
			return false
		}
		if i == 0 {
			if !isASCIIAlpha(b) && b != '_' {
				return false
			}
			continue
		}
		if !isASCIIAlphaNumeric(b) && b != '_' {
			return false
		}
	}
	return true
}

// substituteState 保存一次参数替换过程中已使用的参数。
type substituteState struct {
	params map[string]string
	used   map[string]bool
}

// Substitute 按方言扫描 SQL 并替换 ${name} 占位符。
//
// 字符串外的占位符原样替换为参数值；单引号、双引号、MySQL 反引号和
// SQL Server 方括号内会按当前引号规则转义参数值。注释、PostgreSQL 的
// dollar-quoted 字符串和 Oracle 的 q'...' 引用内不替换。所有占位符必须
// 有对应参数，传入的参数也必须全部在 SQL 中使用，否则返回错误。
func (s *Scanner) Substitute(raw string, params map[string]string) (string, error) {
	state := &substituteState{
		params: params,
		used:   make(map[string]bool, len(params)),
	}
	var out strings.Builder
	out.Grow(len(raw))

	if err := s.substituteRange(&out, []byte(raw), 0, len(raw), state); err != nil {
		return "", err
	}

	var unused []string
	for name := range params {
		if !state.used[name] {
			unused = append(unused, name)
		}
	}
	if len(unused) > 0 {
		sort.Strings(unused)
		return "", fmt.Errorf("以下 --param 未在 SQL 中使用：%s", strings.Join(unused, "、"))
	}
	return out.String(), nil
}

// substituteRange 按代码上下文扫描 [start, end) 范围并写入替换后的内容。
// 范围用于递归处理 MySQL 可执行注释中的代码。
func (s *Scanner) substituteRange(out *strings.Builder, sql []byte, start, end int, state *substituteState) error {
	for i := start; i < end; {
		b := sql[i]

		if commentEnd, ok := s.lineCommentEnd(sql, i); ok {
			commentEnd = min(commentEnd, end)
			out.Write(sql[i:commentEnd])
			i = commentEnd
			continue
		}
		if b == '/' && i+1 < end && sql[i+1] == '*' {
			if s.rules.mysqlExecutableComments {
				if bodyStart, commentEnd, closed, executable := s.scanExecutableComment(sql, i); executable && bodyStart <= end {
					effectiveEnd := min(commentEnd, end)
					closedWithin := closed && commentEnd <= end
					bodyEnd := effectiveEnd
					if closedWithin {
						bodyEnd = commentEnd - 2
					}
					out.Write(sql[i:bodyStart])
					if err := s.substituteRange(out, sql, bodyStart, bodyEnd, state); err != nil {
						return err
					}
					if closedWithin {
						out.Write(sql[commentEnd-2 : commentEnd])
						i = commentEnd
					} else {
						i = effectiveEnd
					}
					continue
				}
			}
			commentEnd, _ := s.scanBlockComment(sql, i)
			commentEnd = min(commentEnd, end)
			out.Write(sql[i:commentEnd])
			i = commentEnd
			continue
		}
		if s.rules.escapeStringPrefix && hasLiteralBoundary(sql, i) &&
			(b == 'E' || b == 'e') && i+1 < end && sql[i+1] == '\'' {
			out.WriteByte(b)
			next, err := s.substituteDelimited(out, sql, i+1, end, '\'', '\'', true, state)
			if err != nil {
				return err
			}
			i = next
			continue
		}
		if s.rules.oracleQQuote {
			if literalEnd, _, handled := s.scanPrefixedLiteral(sql, i); handled {
				literalEnd = min(literalEnd, end)
				out.Write(sql[i:literalEnd])
				i = literalEnd
				continue
			}
		}
		if b == '\'' {
			next, err := s.substituteDelimited(out, sql, i, end, '\'', '\'', s.rules.backslashEscapes, state)
			if err != nil {
				return err
			}
			i = next
			continue
		}
		if b == '"' {
			next, err := s.substituteDelimited(out, sql, i, end, '"', '"', s.rules.backslashEscapes, state)
			if err != nil {
				return err
			}
			i = next
			continue
		}
		if b == '`' && s.rules.backtickQuote {
			next, err := s.substituteDelimited(out, sql, i, end, '`', '`', false, state)
			if err != nil {
				return err
			}
			i = next
			continue
		}
		if b == '[' && s.rules.bracketQuote {
			next, err := s.substituteDelimited(out, sql, i, end, '[', ']', false, state)
			if err != nil {
				return err
			}
			i = next
			continue
		}
		if b == '$' && s.rules.dollarQuote {
			if dollarEnd, recognized, _ := scanDollarQuoted(sql, i); recognized {
				dollarEnd = min(dollarEnd, end)
				out.Write(sql[i:dollarEnd])
				i = dollarEnd
				continue
			}
		}
		if b == '$' && i+1 < end && sql[i+1] == '{' {
			value, next, err := s.resolvePlaceholder(sql, i, end, state)
			if err != nil {
				return err
			}
			out.WriteString(value)
			i = next
			continue
		}
		out.WriteByte(b)
		i++
	}
	return nil
}

// substituteDelimited 处理带引号字符串或标识符中的占位符。next 返回闭合
// 定界符之后的偏移；输入未闭合时返回 end。
func (s *Scanner) substituteDelimited(
	out *strings.Builder,
	sql []byte,
	start, end int,
	open, close byte,
	backslash bool,
	state *substituteState,
) (int, error) {
	out.WriteByte(open)
	for i := start + 1; i < end; {
		b := sql[i]
		if b == '$' && i+1 < end && sql[i+1] == '{' {
			value, next, err := s.resolvePlaceholder(sql, i, end, state)
			if err != nil {
				return 0, err
			}
			writeEscapedParam(out, value, close, backslash)
			i = next
			continue
		}
		if backslash && b == '\\' {
			out.WriteByte(b)
			i++
			if i < end {
				out.WriteByte(sql[i])
				i++
			}
			continue
		}
		if b == close {
			if i+1 < end && sql[i+1] == close {
				out.WriteByte(close)
				out.WriteByte(close)
				i += 2
				continue
			}
			out.WriteByte(close)
			return i + 1, nil
		}
		out.WriteByte(b)
		i++
	}
	return end, nil
}

// resolvePlaceholder 解析从 start 开始的 ${name} 占位符并返回参数值。
func (s *Scanner) resolvePlaceholder(sql []byte, start, end int, state *substituteState) (string, int, error) {
	nameStart := start + 2
	closeIndex := -1
	for i := nameStart; i < end; i++ {
		if sql[i] == '}' {
			closeIndex = i
			break
		}
	}
	line, col := sqlLocation(sql, start)
	if closeIndex < 0 {
		return "", 0, fmt.Errorf("SQL 第 %d 行第 %d 列的参数占位符格式无效，应为 ${name}，name 只能包含字母、数字和下划线且不能以数字开头", line, col)
	}
	name := string(sql[nameStart:closeIndex])
	if !IsValidParamName(name) {
		return "", 0, fmt.Errorf("SQL 第 %d 行第 %d 列的参数占位符格式无效，应为 ${name}，name 只能包含字母、数字和下划线且不能以数字开头", line, col)
	}
	value, ok := state.params[name]
	if !ok {
		return "", 0, fmt.Errorf("SQL 第 %d 行第 %d 列的参数 ${%s} 未提供，请使用 --param %s=<值> 指定", line, col, name, name)
	}
	state.used[name] = true
	return value, closeIndex + 1, nil
}

// writeEscapedParam 按所在引号上下文转义参数值。close 为当前引号或右侧
// 定界符，出现时重复一次；backslash 为真时反斜杠也加倍。
func writeEscapedParam(out *strings.Builder, value string, close byte, backslash bool) {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if backslash && b == '\\' {
			out.WriteString(`\\`)
			continue
		}
		if b == close {
			out.WriteByte(close)
			out.WriteByte(close)
			continue
		}
		out.WriteByte(b)
	}
}

// sqlLocation 计算字节偏移 offset 对应的一基行列号，列按字符计数。
func sqlLocation(sql []byte, offset int) (int, int) {
	line, col := 1, 1
	limit := min(offset, len(sql))
	text := string(sql[:limit])
	for len(text) > 0 {
		r, size := utf8.DecodeRuneInString(text)
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
		text = text[size:]
	}
	return line, col
}
