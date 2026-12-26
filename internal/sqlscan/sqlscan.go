// Package sqlscan 负责读取 SQL 输入、清理语句末尾内容，并基于词法分析执行
// 默认的只读检查。
//
// 只读检查用于阻止常见的 DML、DDL 等写语句，不能阻止查询中调用的函数或
// 存储过程产生副作用；需要强隔离时应使用只读数据库账号。
package sqlscan

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const allowWriteHint = "如需执行任意语句，请添加 --allow-write"

// Read 根据路径读取 SQL。path 为 "-" 时从 stdin 读取，否则读取对应文件。
// 返回值已经过去除 BOM、首尾空白、末尾分号与注释等规范化处理。
func Read(path string, stdin io.Reader) (string, error) {
	var (
		data []byte
		err  error
	)
	if path == "-" {
		data, err = io.ReadAll(stdin)
		if err != nil {
			return "", fmt.Errorf("从标准输入读取 SQL 失败：%w", err)
		}
		if !utf8.Valid(data) {
			return "", fmt.Errorf("标准输入中的 SQL 不是有效的 UTF-8")
		}
	} else {
		data, err = os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("读取 SQL 文件 %s 失败：%w", path, err)
		}
		if !utf8.Valid(data) {
			return "", fmt.Errorf("SQL 文件 %s 不是有效的 UTF-8", path)
		}
	}

	sql, err := Normalize(string(data))
	if err != nil {
		if path == "-" {
			return "", fmt.Errorf("标准输入中的 SQL 无效：%w", err)
		}
		return "", fmt.Errorf("%s 中的 SQL 无效：%w", path, err)
	}
	return sql, nil
}

// NormalizeInline 规范化命令行直接传入的 SQL。
func NormalizeInline(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("命令行指定的 SQL 不是有效的 UTF-8")
	}
	sql, err := Normalize(raw)
	if err != nil {
		return "", fmt.Errorf("命令行指定的 SQL 无效：%w", err)
	}
	return sql, nil
}

// Normalize 规范化 SQL 文本：
//
//   - 去除开头的 UTF-8 BOM；
//   - 使用能够识别字符串字面量、带引号标识符、dollar-quoted 字符串、行注释和
//     嵌套块注释的词法扫描器，去除末尾的空白、分号与注释；
//   - 拒绝空输入、仅含注释的输入以及包含多条语句的输入。
//
// 语句开头的注释和优化器提示会保留。
func Normalize(raw string) (string, error) {
	text := strings.TrimPrefix(raw, "\uFEFF")
	end, ok := trailingCodeEnd(text)
	if !ok {
		return "", fmt.Errorf("SQL 为空或仅包含注释")
	}

	normalized := strings.TrimSpace(text[:end])
	if normalized == "" {
		return "", fmt.Errorf("SQL 为空或仅包含注释")
	}

	// 末尾的分号已经被截断；如果词法 token 中仍出现分号，说明它是前导分号，
	// 或者两条语句之间还有后续语句。
	for _, tok := range lexTokens(normalized) {
		if tok.kind == tokenSymbol && tok.value == ";" {
			return "", fmt.Errorf("一次只能执行一条 SQL 语句")
		}
	}
	return normalized, nil
}

// IsComplete 判断交互输入缓冲是否已经构成一条以分号结束的完整语句。
// 扫描过程会识别字符串字面量、带引号标识符、方括号标识符、dollar-quoted
// 字符串以及行注释和嵌套块注释；如果存在未闭合的引号、方括号、dollar-quote
// 或块注释，则视为尚未输入完成。末尾的空白和注释不影响判断。
func IsComplete(raw string) bool {
	text := strings.TrimPrefix(raw, "\uFEFF")
	bytes := []byte(text)
	length := len(bytes)
	lastCodeWasSemicolon := false

	for i := 0; i < length; {
		b := bytes[i]
		if isASCIIWhitespace(b) {
			i++
			continue
		}
		if b == '-' && i+1 < length && bytes[i+1] == '-' {
			i = skipLineComment(bytes, i)
			continue
		}
		if b == '#' {
			i = skipLineComment(bytes, i)
			continue
		}
		if b == '/' && i+1 < length && bytes[i+1] == '*' {
			end, closed := scanBlockComment(bytes, i)
			if !closed {
				return false
			}
			i = end
			continue
		}
		if b == '\'' || b == '"' || b == '`' {
			if !quotedClosed(bytes, i, b) {
				return false
			}
			i = skipQuoted(bytes, i, b)
			lastCodeWasSemicolon = false
			continue
		}
		if b == '[' {
			end, closed := scanBracketed(bytes, i)
			if !closed {
				return false
			}
			i = end
			lastCodeWasSemicolon = false
			continue
		}
		if b == '$' {
			if end, recognized, closed := scanDollarQuoted(bytes, i); recognized {
				if !closed {
					return false
				}
				i = end
				lastCodeWasSemicolon = false
				continue
			}
		}

		lastCodeWasSemicolon = b == ';'
		i++
	}

	return lastCodeWasSemicolon
}

// EnsureReadOnly 检查语句是否属于允许的只读查询。写语句和无法识别的语句
// 会返回带有 --allow-write 提示的错误。
func EnsureReadOnly(sql string) error {
	statements := splitStatements(lexTokens(sql))
	switch len(statements) {
	case 0:
		return fmt.Errorf("SQL 为空或仅包含注释")
	case 1:
		// 继续检查唯一语句。
	default:
		return fmt.Errorf("一次只能执行一条 SQL 语句")
	}
	return checkReadOnlyStatement(statements[0])
}

// StatementInfo 概括一条 SQL 的首个关键字和主语句关键字，供数据库适配器选择
// 查询或执行路径。
type StatementInfo struct {
	// FirstKeyword 是跳过注释和空白后的首个关键字，大写形式；无法识别时为空。
	FirstKeyword string
	// MainKeyword 是 WITH 语句排除 CTE 定义后的顶层主语句关键字；非 WITH
	// 语句与 FirstKeyword 相同。
	MainKeyword string
	// HasReturning 报告语句中是否出现 RETURNING 关键字。它只用于判断语句
	// 是否可能返回行集，不构成安全边界。
	HasReturning bool
}

// withMainKeywords 是 WITH 语句的 CTE 定义之后可能出现的主语句关键字。
var withMainKeywords = map[string]struct{}{
	"SELECT":  {},
	"VALUES":  {},
	"TABLE":   {},
	"INSERT":  {},
	"UPDATE":  {},
	"DELETE":  {},
	"MERGE":   {},
	"REPLACE": {},
}

// Analyze 对 SQL 做轻量词法分析，返回首个关键字、WITH 语句的主语句关键字以及
// 是否包含 RETURNING。注释、字符串字面量和带引号标识符中的内容不参与判断。
func Analyze(sql string) StatementInfo {
	tokens := lexTokens(sql)
	filtered := tokens[:0]
	for _, tok := range tokens {
		if !isSymbol(tok, ";") {
			filtered = append(filtered, tok)
		}
	}
	info := StatementInfo{}
	if len(filtered) == 0 {
		return info
	}
	if isWord(filtered[0]) {
		info.FirstKeyword = filtered[0].value
	}
	for _, tok := range filtered {
		if tok.kind == tokenWord && tok.value == "RETURNING" {
			info.HasReturning = true
			break
		}
	}

	info.MainKeyword = info.FirstKeyword
	if info.FirstKeyword != "WITH" {
		return info
	}

	// 在括号深度为 0 的位置查找 CTE 定义之后的第一个主语句关键字。CTE 定义
	// 至少包含一个括号包围的查询体，因此必须先看到一个顶层右括号。
	depth := 0
	bodyClosed := false
	for _, tok := range filtered[1:] {
		if isSymbol(tok, "(") {
			depth++
			continue
		}
		if isSymbol(tok, ")") {
			if depth > 0 {
				depth--
				if depth == 0 {
					bodyClosed = true
				}
			}
			continue
		}
		if depth == 0 && bodyClosed && tok.kind == tokenWord {
			if _, ok := withMainKeywords[tok.value]; ok {
				info.MainKeyword = tok.value
				return info
			}
		}
	}
	return info
}

type tokenKind uint8

const (
	tokenWord tokenKind = iota
	tokenSymbol
)

// token 是只读检查关心的最小词法单元：关键字或标识符单词，以及标点符号。
// 注释、字符串字面量和带引号标识符不会生成 token。
type token struct {
	kind  tokenKind
	value string
}

func isWord(tok token) bool {
	return tok.kind == tokenWord
}

func isSymbol(tok token, symbol string) bool {
	return tok.kind == tokenSymbol && tok.value == symbol
}

func splitStatements(tokens []token) [][]token {
	var (
		statements [][]token
		current    []token
	)
	for _, tok := range tokens {
		if isSymbol(tok, ";") {
			if len(current) > 0 {
				statements = append(statements, current)
				current = nil
			}
			continue
		}
		current = append(current, tok)
	}
	if len(current) > 0 {
		statements = append(statements, current)
	}
	return statements
}

// lexTokens 扫描 SQL 并返回关键字/标识符单词及结构性符号。字符串、带引号
// 标识符、注释和 dollar-quoted 字符串中的内容不参与关键字匹配。
func lexTokens(sql string) []token {
	bytes := []byte(sql)
	length := len(bytes)
	tokens := make([]token, 0, 16)

	for i := 0; i < length; {
		b := bytes[i]

		if isASCIIWhitespace(b) {
			i++
			continue
		}
		if b == '-' && i+1 < length && bytes[i+1] == '-' {
			i = skipLineComment(bytes, i)
			continue
		}
		if b == '#' {
			i = skipLineComment(bytes, i)
			continue
		}
		if b == '/' && i+1 < length && bytes[i+1] == '*' {
			i = skipBlockComment(bytes, i)
			continue
		}
		if b == '\'' || b == '"' || b == '`' {
			i = skipQuoted(bytes, i, b)
			continue
		}
		if b == '[' {
			i = skipBracketed(bytes, i)
			continue
		}
		if b == '$' {
			if end, ok, _ := scanDollarQuoted(bytes, i); ok {
				i = end
				continue
			}
		}

		if isASCIIAlpha(b) || b == '_' {
			start := i
			i++
			for i < length && (isASCIIAlphaNumeric(bytes[i]) || bytes[i] == '_' || bytes[i] == '$' || bytes[i] == '#') {
				i++
			}
			tokens = append(tokens, token{kind: tokenWord, value: strings.ToUpper(string(bytes[start:i]))})
			continue
		}

		if b >= '0' && b <= '9' {
			i++
			for i < length && (isASCIIAlphaNumeric(bytes[i]) || bytes[i] == '.') {
				i++
			}
			continue
		}

		if b < utf8.RuneSelf {
			tokens = append(tokens, token{kind: tokenSymbol, value: string(b)})
		}
		i++
	}

	return tokens
}

// writeKeywords 是查询类语句中不允许出现的关键字。它们可能来自数据修改 CTE、
// SELECT INTO、FOR UPDATE 或被 EXPLAIN 包裹的写操作。
var writeKeywords = map[string]struct{}{
	"INSERT":   {},
	"UPDATE":   {},
	"DELETE":   {},
	"MERGE":    {},
	"INTO":     {},
	"CREATE":   {},
	"ALTER":    {},
	"DROP":     {},
	"TRUNCATE": {},
	"GRANT":    {},
	"REVOKE":   {},
	"COPY":     {},
	"VACUUM":   {},
	"REINDEX":  {},
	"CLUSTER":  {},
}

// readOnlyArgPragmas 是 SQLite 中需要参数但不会修改数据库状态的 PRAGMA。
var readOnlyArgPragmas = map[string]struct{}{
	"TABLE_INFO":        {},
	"TABLE_XINFO":       {},
	"INDEX_LIST":        {},
	"INDEX_INFO":        {},
	"INDEX_XINFO":       {},
	"FOREIGN_KEY_LIST":  {},
	"FOREIGN_KEY_CHECK": {},
	"DATABASE_LIST":     {},
	"TABLE_LIST":        {},
	"COLLATION_LIST":    {},
	"FUNCTION_LIST":     {},
	"MODULE_LIST":       {},
	"PRAGMA_LIST":       {},
	"COMPILE_OPTIONS":   {},
	"INTEGRITY_CHECK":   {},
	"QUICK_CHECK":       {},
}

// mutatingPragmas 是即使不写 "=" 也会修改数据库或文件状态的 PRAGMA。
var mutatingPragmas = map[string]struct{}{
	"OPTIMIZE":           {},
	"WAL_CHECKPOINT":     {},
	"SHRINK_MEMORY":      {},
	"INCREMENTAL_VACUUM": {},
}

func checkReadOnlyStatement(statement []token) error {
	if len(statement) == 0 || !isWord(statement[0]) {
		return fmt.Errorf("默认只允许执行查询语句，无法识别的语句；%s", allowWriteHint)
	}
	first := statement[0].value

	switch first {
	case "SELECT", "WITH", "VALUES", "TABLE":
		return rejectWriteKeywords(statement, false)
	case "EXPLAIN":
		// EXPLAIN ANALYZE 会真实执行语句，普通 EXPLAIN 也能包裹写语句。
		// REPLACE 在 SELECT 中是函数名，只在 EXPLAIN 场景下按写关键字处理。
		return rejectWriteKeywords(statement, true)
	case "SHOW", "DESCRIBE", "DESC":
		return nil
	case "PRAGMA":
		return checkPragma(statement)
	default:
		return fmt.Errorf("默认只允许执行查询语句，检测到非查询语句（%s）；%s", first, allowWriteHint)
	}
}

func rejectWriteKeywords(statement []token, includeReplace bool) error {
	for _, tok := range statement {
		if tok.kind != tokenWord {
			continue
		}
		_, write := writeKeywords[tok.value]
		if includeReplace && tok.value == "REPLACE" {
			write = true
		}
		if write {
			return fmt.Errorf("默认只允许执行查询语句，检测到写操作（%s）；%s", tok.value, allowWriteHint)
		}
	}
	return nil
}

func checkPragma(statement []token) error {
	nameIndex := 1
	if len(statement) > 2 && isSymbol(statement[2], ".") {
		nameIndex = 3
	}
	if nameIndex >= len(statement) || !isWord(statement[nameIndex]) {
		return fmt.Errorf("默认只允许执行查询语句，无法识别的 PRAGMA；%s", allowWriteHint)
	}
	name := statement[nameIndex].value

	hasAssignment := false
	hasCall := false
	for _, tok := range statement {
		if isSymbol(tok, "=") {
			hasAssignment = true
		}
		if isSymbol(tok, "(") {
			hasCall = true
		}
	}
	_, mutating := mutatingPragmas[name]
	_, allowedArg := readOnlyArgPragmas[name]
	if hasAssignment || mutating || (hasCall && !allowedArg) {
		return fmt.Errorf("默认只允许执行查询语句，检测到写操作（PRAGMA %s）；%s", name, allowWriteHint)
	}
	return nil
}

// trailingCodeEnd 返回最后一个非空白、非注释、非分号内容结束后的字节偏移量。
func trailingCodeEnd(sql string) (int, bool) {
	bytes := []byte(sql)
	length := len(bytes)
	last := -1

	for i := 0; i < length; {
		b := bytes[i]
		if isASCIIWhitespace(b) {
			i++
			continue
		}
		if b == '-' && i+1 < length && bytes[i+1] == '-' {
			i = skipLineComment(bytes, i)
			continue
		}
		if b == '#' {
			i = skipLineComment(bytes, i)
			continue
		}
		if b == '/' && i+1 < length && bytes[i+1] == '*' {
			i = skipBlockComment(bytes, i)
			continue
		}
		if b == '\'' || b == '"' || b == '`' {
			i = skipQuoted(bytes, i, b)
			last = i
			continue
		}
		if b == '[' {
			i = skipBracketed(bytes, i)
			last = i
			continue
		}
		if b == '$' {
			if end, ok, _ := scanDollarQuoted(bytes, i); ok {
				i = end
				last = i
				continue
			}
		}
		if b != ';' {
			last = i + 1
		}
		i++
	}

	if last < 0 {
		return 0, false
	}
	return last, true
}

func skipLineComment(bytes []byte, start int) int {
	i := start
	for i < len(bytes) && bytes[i] != '\n' && bytes[i] != '\r' {
		i++
	}
	return i
}

// scanBlockComment 跳过嵌套块注释。第二个返回值表示注释是否正常闭合。
func scanBlockComment(bytes []byte, start int) (int, bool) {
	// start 指向 "/*" 中的 '/'。
	i := start + 2
	depth := 1
	for i < len(bytes) {
		switch {
		case bytes[i] == '/' && i+1 < len(bytes) && bytes[i+1] == '*':
			depth++
			i += 2
		case bytes[i] == '*' && i+1 < len(bytes) && bytes[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i, true
			}
		default:
			i++
		}
	}
	return i, false
}

func skipBlockComment(bytes []byte, start int) int {
	end, _ := scanBlockComment(bytes, start)
	return end
}

// skipQuoted 跳过从 start（指向起始引号）开始的字符串字面量或带引号标识符。
// 同时兼容双写引号和反斜杠转义；如果按反斜杠转义扫描到输入末尾仍无法闭合，
// 则退回为不把反斜杠当转义的方式重新扫描，以兼容把反斜杠视为普通字符的
// PostgreSQL 标准字符串。
func skipQuoted(bytes []byte, start int, quote byte) int {
	if end, ok := scanQuoted(bytes, start, quote, true); ok {
		return end
	}
	if end, ok := scanQuoted(bytes, start, quote, false); ok {
		return end
	}
	return len(bytes)
}

// quotedClosed 判断从 start 开始的引号内容是否能够闭合，兼容双写引号和
// 反斜杠转义两种写法。
func quotedClosed(bytes []byte, start int, quote byte) bool {
	if _, ok := scanQuoted(bytes, start, quote, true); ok {
		return true
	}
	_, ok := scanQuoted(bytes, start, quote, false)
	return ok
}

func scanQuoted(bytes []byte, start int, quote byte, backslashEscapes bool) (int, bool) {
	i := start + 1
	for i < len(bytes) {
		b := bytes[i]
		if backslashEscapes && b == '\\' && quote != '`' {
			i += 2
			if i > len(bytes) {
				i = len(bytes)
			}
			continue
		}
		if b == quote {
			if i+1 < len(bytes) && bytes[i+1] == quote {
				i += 2
				continue
			}
			return i + 1, true
		}
		i++
	}
	return len(bytes), false
}

// scanBracketed 跳过 SQL Server 风格的 [方括号标识符]。第二个返回值表示
// 方括号标识符是否正常闭合。
func scanBracketed(bytes []byte, start int) (int, bool) {
	i := start + 1
	for i < len(bytes) {
		if bytes[i] == ']' {
			if i+1 < len(bytes) && bytes[i+1] == ']' {
				i += 2
				continue
			}
			return i + 1, true
		}
		i++
	}
	return len(bytes), false
}

func skipBracketed(bytes []byte, start int) int {
	end, _ := scanBracketed(bytes, start)
	return end
}

// scanDollarQuoted 识别 PostgreSQL 的 dollar-quoted 字符串（$$...$$ 或
// $tag$...$tag$）。第二个返回值表示 start 处是否确实是一个 dollar-quote，
// 第三个返回值表示该字符串是否闭合；未闭合时把剩余输入整体视为同一个
// token。类似 $1 的占位符不会被识别。
func scanDollarQuoted(bytes []byte, start int) (int, bool, bool) {
	tagEnd := start + 1
	if tagEnd < len(bytes) && (isASCIIAlpha(bytes[tagEnd]) || bytes[tagEnd] == '_') {
		tagEnd++
		for tagEnd < len(bytes) && (isASCIIAlphaNumeric(bytes[tagEnd]) || bytes[tagEnd] == '_') {
			tagEnd++
		}
	}
	if tagEnd >= len(bytes) || bytes[tagEnd] != '$' {
		return 0, false, false
	}

	delimiter := bytes[start : tagEnd+1]
	bodyStart := tagEnd + 1
	for i := bodyStart; i+len(delimiter) <= len(bytes); i++ {
		if string(bytes[i:i+len(delimiter)]) == string(delimiter) {
			return i + len(delimiter), true, true
		}
	}
	return len(bytes), true, false
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIAlphaNumeric(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9')
}
