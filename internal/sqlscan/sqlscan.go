// Package sqlscan 负责读取 SQL 输入、清理语句末尾内容，并基于方言相关的
// 词法分析执行默认的只读检查。
//
// 只读检查用于阻止常见的 DML、DDL 等写语句，但不能阻止查询调用的函数或
// 存储过程产生副作用，也无法识别服务器非默认 SQL 模式带来的差异。需要强
// 隔离时应使用只读数据库账号。
package sqlscan

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// allowWriteHint 用于需要显式放开写权限的拒绝错误。
const allowWriteHint = "如需执行请添加 --allow-write"

// Dialect 表示 SQL 扫描使用的数据库方言。
type Dialect string

const (
	// DialectGeneric 是标准 SQL 方言，主要用于不依赖具体驱动的测试和回退。
	DialectGeneric   Dialect = "generic"
	DialectPostgres  Dialect = "postgres"
	DialectMySQL     Dialect = "mysql"
	DialectMariaDB   Dialect = "mariadb"
	DialectSQLite    Dialect = "sqlite"
	DialectSQLServer Dialect = "sqlserver"
	DialectOracle    Dialect = "oracle"
)

// dialectRules 保存不同数据库方言的词法差异。
type dialectRules struct {
	hashLineComment         bool
	dashCommentNeedsSpace   bool
	nestedBlockComments     bool
	mysqlExecutableComments bool
	backslashEscapes        bool
	backtickQuote           bool
	bracketQuote            bool
	dollarQuote             bool
	escapeStringPrefix      bool
	oracleQQuote            bool
	sqlServerBoundaryCheck  bool
	wordStartExtra          string
	wordContinueExtra       string
}

var dialectRuleMap = map[Dialect]dialectRules{
	DialectGeneric: {},
	DialectPostgres: {
		nestedBlockComments: true,
		dollarQuote:         true,
		escapeStringPrefix:  true,
		wordContinueExtra:   "$",
	},
	DialectMySQL: {
		hashLineComment:         true,
		dashCommentNeedsSpace:   true,
		mysqlExecutableComments: true,
		backslashEscapes:        true,
		backtickQuote:           true,
		wordContinueExtra:       "$",
	},
	DialectMariaDB: {
		hashLineComment:         true,
		dashCommentNeedsSpace:   true,
		mysqlExecutableComments: true,
		backslashEscapes:        true,
		backtickQuote:           true,
		wordContinueExtra:       "$",
	},
	DialectSQLite: {
		backtickQuote:     true,
		bracketQuote:      true,
		wordContinueExtra: "$",
	},
	DialectSQLServer: {
		nestedBlockComments:    true,
		bracketQuote:           true,
		sqlServerBoundaryCheck: true,
		wordStartExtra:         "#@",
		wordContinueExtra:      "#@$",
	},
	DialectOracle: {
		oracleQQuote:      true,
		wordContinueExtra: "$#",
	},
}

// Scanner 是绑定到特定数据库方言的 SQL 扫描器。所有 SQL 规范化、完整性
// 判断、关键字分析与只读检查都应通过对应驱动的 Scanner 完成。
type Scanner struct {
	rules dialectRules
}

// NewScanner 创建指定方言的扫描器。
func NewScanner(dialect Dialect) (*Scanner, error) {
	rules, ok := dialectRuleMap[dialect]
	if !ok {
		return nil, fmt.Errorf("不支持的 SQL 方言 %q", dialect)
	}
	return &Scanner{rules: rules}, nil
}

// ReadOnlyOptions 提供生成只读检查提示所需的运行上下文。
type ReadOnlyOptions struct {
	// Interactive 表示语句来自交互会话，提示优先给出对应的元命令。
	Interactive bool
}

// Read 根据路径读取 SQL。path 为 "-" 时从 stdin 读取，否则读取对应文件。
// 返回值已经过去除 BOM、首尾空白、末尾分号与注释等规范化处理。
func (s *Scanner) Read(path string, stdin io.Reader) (string, error) {
	return s.ReadWithParams(path, stdin, nil)
}

// ReadWithParams 读取 SQL 并替换其中的 ${name} 参数，再完成规范化。
func (s *Scanner) ReadWithParams(path string, stdin io.Reader, params map[string]string) (string, error) {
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

	rendered, err := s.Substitute(string(data), params)
	if err != nil {
		if path == "-" {
			return "", fmt.Errorf("标准输入中的 SQL 参数替换失败：%w", err)
		}
		return "", fmt.Errorf("%s 中的 SQL 参数替换失败：%w", path, err)
	}
	if !utf8.ValidString(rendered) {
		if path == "-" {
			return "", fmt.Errorf("标准输入中的 SQL 不是有效的 UTF-8")
		}
		return "", fmt.Errorf("SQL 文件 %s 不是有效的 UTF-8", path)
	}

	sql, err := s.Normalize(rendered)
	if err != nil {
		if path == "-" {
			return "", fmt.Errorf("标准输入中的 SQL 无效：%w", err)
		}
		return "", fmt.Errorf("%s 中的 SQL 无效：%w", path, err)
	}
	return sql, nil
}

// NormalizeInline 规范化命令行直接传入的 SQL。
func (s *Scanner) NormalizeInline(raw string) (string, error) {
	return s.NormalizeInlineWithParams(raw, nil)
}

// NormalizeInlineWithParams 替换命令行 SQL 中的 ${name} 参数并完成规范化。
func (s *Scanner) NormalizeInlineWithParams(raw string, params map[string]string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("命令行指定的 SQL 不是有效的 UTF-8")
	}
	rendered, err := s.Substitute(raw, params)
	if err != nil {
		return "", fmt.Errorf("命令行指定的 SQL 参数替换失败：%w", err)
	}
	if !utf8.ValidString(rendered) {
		return "", fmt.Errorf("命令行指定的 SQL 不是有效的 UTF-8")
	}
	sql, err := s.Normalize(rendered)
	if err != nil {
		return "", fmt.Errorf("命令行指定的 SQL 无效：%w", err)
	}
	return sql, nil
}

// Normalize 规范化 SQL 文本：
//
//   - 去除开头的 UTF-8 BOM；
//   - 按方言识别字符串字面量、带引号标识符、dollar-quoted 字符串、行注释和
//     块注释，去除末尾的空白、分号与注释；
//   - 拒绝空输入、仅含注释的输入以及包含多条语句的输入。
//
// 语句开头的注释和优化器提示会保留。
func (s *Scanner) Normalize(raw string) (string, error) {
	text := strings.TrimPrefix(raw, "\uFEFF")
	end, ok := s.trailingCodeEnd(text)
	if !ok {
		return "", fmt.Errorf("SQL 为空或仅包含注释")
	}

	normalized := strings.TrimSpace(text[:end])
	if normalized == "" {
		return "", fmt.Errorf("SQL 为空或仅包含注释")
	}

	// 末尾的分号已经被截断；如果词法 token 中仍出现分号，说明它是前导分号，
	// 或者两条语句之间还有后续语句。
	for _, tok := range s.lexTokens(normalized) {
		if tok.kind == tokenSymbol && tok.value == ";" {
			return "", fmt.Errorf("一次只能执行一条 SQL 语句")
		}
	}
	return normalized, nil
}

// IsComplete 判断交互输入缓冲是否已经构成一条以分号结束的完整语句。
// 未闭合的引号、方括号、dollar-quote、Oracle q-quote 或块注释均视为尚未输入完成。
func (s *Scanner) IsComplete(raw string) bool {
	text := strings.TrimPrefix(raw, "\uFEFF")
	complete, lastCodeWasSemicolon := s.isCompleteState([]byte(text))
	return complete && lastCodeWasSemicolon
}

// isCompleteState 扫描字节片段，返回是否全部正常闭合以及最后一个有效字符
// 是否为分号。可执行注释的内容会递归按同一方言扫描。
func (s *Scanner) isCompleteState(bytes []byte) (bool, bool) {
	length := len(bytes)
	lastCodeWasSemicolon := false

	for i := 0; i < length; {
		b := bytes[i]
		if isASCIIWhitespace(b) {
			i++
			continue
		}
		if end, ok := s.lineCommentEnd(bytes, i); ok {
			i = end
			continue
		}
		if b == '/' && i+1 < length && bytes[i+1] == '*' {
			if s.rules.mysqlExecutableComments {
				if bodyStart, end, closed, executable := s.scanExecutableComment(bytes, i); executable {
					if !closed {
						return false, false
					}
					bodyComplete, bodyLast := s.isCompleteState(bytes[bodyStart : end-2])
					if !bodyComplete {
						return false, false
					}
					lastCodeWasSemicolon = bodyLast
					i = end
					continue
				}
			}
			end, closed := s.scanBlockComment(bytes, i)
			if !closed {
				return false, false
			}
			i = end
			continue
		}
		if end, closed, handled := s.scanPrefixedLiteral(bytes, i); handled {
			if !closed {
				return false, false
			}
			i = end
			lastCodeWasSemicolon = false
			continue
		}
		if b == '\'' || b == '"' || (b == '`' && s.rules.backtickQuote) {
			end, closed := s.scanQuoted(bytes, i, b)
			if !closed {
				return false, false
			}
			i = end
			lastCodeWasSemicolon = false
			continue
		}
		if b == '[' && s.rules.bracketQuote {
			end, closed := scanBracketed(bytes, i)
			if !closed {
				return false, false
			}
			i = end
			lastCodeWasSemicolon = false
			continue
		}
		if b == '$' && s.rules.dollarQuote {
			if end, recognized, closed := scanDollarQuoted(bytes, i); recognized {
				if !closed {
					return false, false
				}
				i = end
				lastCodeWasSemicolon = false
				continue
			}
		}

		lastCodeWasSemicolon = b == ';'
		i++
	}

	return true, lastCodeWasSemicolon
}

// EnsureReadOnly 按单次执行模式检查语句。
func (s *Scanner) EnsureReadOnly(sql string) error {
	return s.CheckReadOnly(sql, ReadOnlyOptions{})
}

// CheckReadOnly 检查语句是否属于允许的只读查询。写语句提示添加
// --allow-write；不支持的语句按类型和运行模式给出简短建议。
func (s *Scanner) CheckReadOnly(sql string, opts ReadOnlyOptions) error {
	statements := splitStatements(s.lexTokens(sql))
	switch len(statements) {
	case 0:
		return fmt.Errorf("SQL 为空或仅包含注释")
	case 1:
		// 继续检查唯一语句。
	default:
		return fmt.Errorf("一次只能执行一条 SQL 语句")
	}
	return s.checkReadOnlyStatement(statements[0], opts)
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
func (s *Scanner) Analyze(sql string) StatementInfo {
	tokens := s.lexTokens(sql)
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
// 标识符、注释和 dollar-quoted 字符串中的内容不参与关键字匹配。可执行注释
// 的内容按代码处理。
func (s *Scanner) lexTokens(sql string) []token {
	bytes := []byte(sql)
	length := len(bytes)
	tokens := make([]token, 0, 16)

	for i := 0; i < length; {
		b := bytes[i]

		if isASCIIWhitespace(b) {
			i++
			continue
		}
		if end, ok := s.lineCommentEnd(bytes, i); ok {
			i = end
			continue
		}
		if b == '/' && i+1 < length && bytes[i+1] == '*' {
			if s.rules.mysqlExecutableComments {
				if bodyStart, end, closed, executable := s.scanExecutableComment(bytes, i); executable {
					bodyEnd := end
					if closed {
						bodyEnd = end - 2
					}
					if bodyEnd > bodyStart {
						tokens = append(tokens, s.lexTokens(string(bytes[bodyStart:bodyEnd]))...)
					}
					i = end
					continue
				}
			}
			end, _ := s.scanBlockComment(bytes, i)
			i = end
			continue
		}
		if end, _, handled := s.scanPrefixedLiteral(bytes, i); handled {
			i = end
			continue
		}
		if b == '\'' || b == '"' || (b == '`' && s.rules.backtickQuote) {
			end, _ := s.scanQuoted(bytes, i, b)
			i = end
			continue
		}
		if b == '[' && s.rules.bracketQuote {
			end, _ := scanBracketed(bytes, i)
			i = end
			continue
		}
		if b == '$' && s.rules.dollarQuote {
			if end, ok, _ := scanDollarQuoted(bytes, i); ok {
				i = end
				continue
			}
		}

		if s.isWordStart(b) {
			start := i
			i = advanceWordChar(bytes, i)
			for i < length {
				if bytes[i] >= utf8.RuneSelf {
					i = advanceWordChar(bytes, i)
					continue
				}
				if !s.isWordContinue(bytes[i]) {
					break
				}
				i++
			}
			tokens = append(tokens, token{kind: tokenWord, value: asciiUpper(string(bytes[start:i]))})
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

func (s *Scanner) isWordStart(b byte) bool {
	return isASCIIAlpha(b) || b == '_' || b >= utf8.RuneSelf ||
		strings.IndexByte(s.rules.wordStartExtra, b) >= 0
}

func (s *Scanner) isWordContinue(b byte) bool {
	return isASCIIAlphaNumeric(b) || b == '_' || b >= utf8.RuneSelf ||
		strings.IndexByte(s.rules.wordContinueExtra, b) >= 0
}

// advanceWordChar 返回跳过 offset 处一个标识符词法字符后的偏移量。非 ASCII
// 字符按完整 UTF-8 字符前进；非法字节也至少前进 1 字节，避免扫描停滞。
func advanceWordChar(bytes []byte, offset int) int {
	if bytes[offset] < utf8.RuneSelf {
		return offset + 1
	}
	_, size := utf8.DecodeRune(bytes[offset:])
	if size <= 0 {
		return offset + 1
	}
	return offset + size
}

// asciiUpper 只把 ASCII 小写字母转换为大写。非 ASCII 字符保持原样，避免把
// 其他语言字符折叠成 ASCII 关键字。
func asciiUpper(text string) string {
	bytes := []byte(text)
	changed := false
	for i, b := range bytes {
		if b >= 'a' && b <= 'z' {
			bytes[i] = b - ('a' - 'A')
			changed = true
		}
	}
	if !changed {
		return text
	}
	return string(bytes)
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

// connectionPragmas 是 SQLite 中只影响当前连接、不写入文件的 PRAGMA。
// 它们仍受只读检查限制，但会与写文件的 PRAGMA 使用不同的提示。
var connectionPragmas = map[string]struct{}{
	"ANALYSIS_LIMIT":            {},
	"AUTOMATIC_INDEX":           {},
	"BUSY_TIMEOUT":              {},
	"CACHE_SIZE":                {},
	"CACHE_SPILL":               {},
	"CASE_SENSITIVE_LIKE":       {},
	"CELL_SIZE_CHECK":           {},
	"CHECKPOINT_FULLFSYNC":      {},
	"COUNT_CHANGES":             {},
	"DEFER_FOREIGN_KEYS":        {},
	"FOREIGN_KEYS":              {},
	"FULLFSYNC":                 {},
	"HARD_HEAP_LIMIT":           {},
	"IGNORE_CHECK_CONSTRAINTS":  {},
	"LEGACY_ALTER_TABLE":        {},
	"LOCKING_MODE":              {},
	"MAX_PAGE_COUNT":            {},
	"MMAP_SIZE":                 {},
	"QUERY_ONLY":                {},
	"READ_UNCOMMITTED":          {},
	"RECURSIVE_TRIGGERS":        {},
	"REVERSE_UNORDERED_SELECTS": {},
	"SECURE_DELETE":             {},
	"SHORT_COLUMN_NAMES":        {},
	"SOFT_HEAP_LIMIT":           {},
	"SYNCHRONOUS":               {},
	"TEMP_STORE":                {},
	"THREADS":                   {},
	"TRUSTED_SCHEMA":            {},
	"WAL_AUTOCHECKPOINT":        {},
}

// persistentPragmas 是 SQLite 中赋值后会修改数据库文件或文件头的 PRAGMA。
var persistentPragmas = map[string]struct{}{
	"APPLICATION_ID":     {},
	"AUTO_VACUUM":        {},
	"ENCODING":           {},
	"JOURNAL_MODE":       {},
	"LEGACY_FILE_FORMAT": {},
	"PAGE_SIZE":          {},
	"SCHEMA_VERSION":     {},
	"USER_VERSION":       {},
	"WRITABLE_SCHEMA":    {},
}

// transactionKeywords 是事务控制语句的首关键字。sql-x 每条语句自动提交，
// 不支持跨语句事务。
var transactionKeywords = map[string]struct{}{
	"BEGIN":     {},
	"COMMIT":    {},
	"ROLLBACK":  {},
	"ABORT":     {},
	"SAVEPOINT": {},
	"RELEASE":   {},
	"SAVE":      {},
	"END":       {},
}

// sessionUtilityKeywords 是依赖会话状态的管理类语句。sql-x 不跟踪这类状态，
// 因此统一给出提示。
var sessionUtilityKeywords = map[string]struct{}{
	"RESET":      {},
	"DISCARD":    {},
	"LOCK":       {},
	"UNLOCK":     {},
	"DECLARE":    {},
	"OPEN":       {},
	"FETCH":      {},
	"MOVE":       {},
	"CLOSE":      {},
	"LISTEN":     {},
	"UNLISTEN":   {},
	"NOTIFY":     {},
	"DEALLOCATE": {},
	"HANDLER":    {},
	"DETACH":     {},
}

// readOnlyDiagnosticKeywords 是以只读诊断为主的语句首关键字，例如 MySQL 的
// CHECK TABLE 和 CHECKSUM TABLE。
var readOnlyDiagnosticKeywords = map[string]struct{}{
	"CHECK":    {},
	"CHECKSUM": {},
}

// firstWriteKeywords 是作为语句首关键字时确定为写操作的词。没有复用
// writeKeywords，因为 REPLACE 在查询中可能是函数名。
var firstWriteKeywords = map[string]struct{}{
	"INSERT":     {},
	"UPDATE":     {},
	"DELETE":     {},
	"MERGE":      {},
	"REPLACE":    {},
	"CREATE":     {},
	"DROP":       {},
	"TRUNCATE":   {},
	"GRANT":      {},
	"REVOKE":     {},
	"VACUUM":     {},
	"REINDEX":    {},
	"CLUSTER":    {},
	"ANALYZE":    {},
	"OPTIMIZE":   {},
	"REPAIR":     {},
	"COMMENT":    {},
	"REFRESH":    {},
	"RENAME":     {},
	"FLUSH":      {},
	"CHECKPOINT": {},
}

// writeDenied 构造确定会写数据的拒绝错误。
func writeDenied(detail string) error {
	return fmt.Errorf("%s。%s", detail, allowWriteHint)
}

// allowWriteDenied 构造不支持、但可显式跳过只读检查的语句提示。
func allowWriteDenied(detail string) error {
	return fmt.Errorf("%s，%s", detail, allowWriteHint)
}

// transactionDenied 构造事务控制语句的拒绝错误。sql-x 不支持显式事务，
// 因此不提示 --allow-write。
func transactionDenied(name string) error {
	return fmt.Errorf("默认不支持事务控制语句（%s），sql-x 每条语句自动提交", name)
}

func (s *Scanner) checkReadOnlyStatement(statement []token, opts ReadOnlyOptions) error {
	if len(statement) == 0 || !isWord(statement[0]) {
		return fmt.Errorf("无法识别的语句，请检查拼写")
	}
	first := statement[0].value

	switch first {
	case "SELECT", "WITH", "VALUES", "TABLE":
		if err := rejectWriteKeywords(statement, false); err != nil {
			return err
		}
		if s.rules.sqlServerBoundaryCheck {
			return rejectSQLServerExtraStatements(statement)
		}
		return nil
	case "EXPLAIN":
		// Oracle 的 EXPLAIN PLAN FOR 会向计划表写入执行计划。
		if len(statement) > 1 && isWord(statement[1]) && statement[1].value == "PLAN" {
			return writeDenied("检测到写操作（EXPLAIN PLAN）")
		}
		// EXPLAIN ANALYZE 会真实执行语句，普通 EXPLAIN 也能包裹写语句。
		// REPLACE 在 SELECT 中是函数名，只在 EXPLAIN 场景下按写关键字处理。
		return rejectWriteKeywords(statement, true)
	case "SHOW", "DESCRIBE", "DESC":
		return nil
	case "PRAGMA":
		return checkPragma(statement)
	case "USE":
		if opts.Interactive {
			return fmt.Errorf("USE 不受支持，请使用 \\use <数据库|路径> 切换目标")
		}
		return fmt.Errorf("USE 不受支持，请使用 --database 指定数据库")
	case "ALTER":
		if len(statement) > 1 && isWord(statement[1]) && statement[1].value == "SESSION" {
			return allowWriteDenied("ALTER SESSION 默认不允许")
		}
		return writeDenied("检测到写操作（ALTER）")
	case "COPY":
		return checkCopy(statement)
	case "SET":
		return checkSet(statement)
	case "START":
		if len(statement) > 1 && isWord(statement[1]) && statement[1].value == "TRANSACTION" {
			return transactionDenied("START TRANSACTION")
		}
		return fmt.Errorf("无法识别的语句（START），请检查拼写")
	case "CALL", "EXEC", "EXECUTE", "DO", "PREPARE":
		if first == "PREPARE" && len(statement) > 1 && isWord(statement[1]) && statement[1].value == "TRANSACTION" {
			return transactionDenied("PREPARE TRANSACTION")
		}
		return fmt.Errorf("%s 可能包含写操作，%s", first, allowWriteHint)
	case "KILL":
		return allowWriteDenied("KILL 会终止其他会话")
	case "LOAD":
		return allowWriteDenied("LOAD 会在服务器加载共享库或文件")
	case "ATTACH":
		return allowWriteDenied("ATTACH 会打开或创建附加数据库文件")
	case "DBCC":
		return allowWriteDenied("DBCC 默认不允许")
	}

	if _, ok := transactionKeywords[first]; ok {
		return transactionDenied(first)
	}
	if _, ok := sessionUtilityKeywords[first]; ok {
		return allowWriteDenied(fmt.Sprintf("%s 默认不允许", first))
	}
	if _, ok := readOnlyDiagnosticKeywords[first]; ok {
		return allowWriteDenied(fmt.Sprintf("%s 默认不允许", first))
	}
	if _, ok := firstWriteKeywords[first]; ok {
		return writeDenied(fmt.Sprintf("检测到写操作（%s）", first))
	}

	return fmt.Errorf("无法识别的语句（%s），请检查拼写", first)
}

// checkSet 区分修改服务器配置的 SET GLOBAL/PERSIST 和普通会话 SET。
func checkSet(statement []token) error {
	if scope := setServerScope(statement); scope != "" {
		return writeDenied(fmt.Sprintf("检测到写操作（SET %s）", scope))
	}
	return allowWriteDenied("SET 默认不允许")
}

// setServerScope 返回 SET 后的服务器作用域关键字。只检查作用域位置，
// 避免把 MySQL 用户变量名（如 @global）误判为 GLOBAL。
func setServerScope(statement []token) string {
	if len(statement) < 2 {
		return ""
	}
	if isWord(statement[1]) {
		switch statement[1].value {
		case "GLOBAL", "PERSIST", "PERSIST_ONLY":
			return statement[1].value
		}
	}
	if len(statement) > 3 && isSymbol(statement[1], "@") && isSymbol(statement[2], "@") && isWord(statement[3]) {
		switch statement[3].value {
		case "GLOBAL", "PERSIST", "PERSIST_ONLY":
			return statement[3].value
		}
	}
	return ""
}

// checkCopy 根据数据方向区分 COPY。只有 COPY ... TO STDOUT 是只读导出，
// COPY FROM 和 COPY TO 文件或 PROGRAM 都会拒绝。列清单和查询会改变括号深度，
// 因此只在顶层查找 FROM/TO。
func checkCopy(statement []token) error {
	depth := 0
	for i := 1; i < len(statement); i++ {
		tok := statement[i]
		if isSymbol(tok, "(") {
			depth++
			continue
		}
		if isSymbol(tok, ")") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || !isWord(tok) {
			continue
		}
		switch tok.value {
		case "FROM":
			return writeDenied("检测到写操作（COPY FROM）")
		case "TO":
			if i+1 < len(statement) && isWord(statement[i+1]) {
				switch statement[i+1].value {
				case "STDOUT":
					return fmt.Errorf("COPY 不受支持，请改用 SELECT 导出结果")
				case "PROGRAM":
					return allowWriteDenied("COPY TO PROGRAM 会在服务器执行程序")
				}
			}
			return writeDenied("检测到写操作（COPY TO 文件）")
		}
	}
	return fmt.Errorf("无法识别的 COPY 语句，请检查拼写")
}

// sqlServerStatementStartKeywords 是 SQL Server 中不依赖分号即可开始新语句的
// 关键字。只读查询在括号深度为 0 的位置遇到这些词时拒绝，避免无分号批处理
// 把写操作隐藏在 SELECT 后面。SELECT 单独处理，以允许 UNION 等查询运算。
var sqlServerStatementStartKeywords = map[string]struct{}{
	"EXEC":        {},
	"EXECUTE":     {},
	"INSERT":      {},
	"UPDATE":      {},
	"DELETE":      {},
	"MERGE":       {},
	"DECLARE":     {},
	"SET":         {},
	"USE":         {},
	"CREATE":      {},
	"ALTER":       {},
	"DROP":        {},
	"TRUNCATE":    {},
	"GRANT":       {},
	"REVOKE":      {},
	"DENY":        {},
	"BACKUP":      {},
	"RESTORE":     {},
	"DBCC":        {},
	"KILL":        {},
	"WAITFOR":     {},
	"RAISERROR":   {},
	"PRINT":       {},
	"BEGIN":       {},
	"COMMIT":      {},
	"ROLLBACK":    {},
	"IF":          {},
	"ELSE":        {},
	"WHILE":       {},
	"GOTO":        {},
	"RETURN":      {},
	"BULK":        {},
	"SHUTDOWN":    {},
	"CHECKPOINT":  {},
	"RECONFIGURE": {},
	"ENABLE":      {},
	"DISABLE":     {},
}

// rejectSQLServerExtraStatements 检查 SQL Server 只读查询中是否存在省略分号
// 的后续语句。括号内的子查询允许出现任何关键字；CASE 表达式中的 ELSE 以及
// END 不视为语句起始；UNION、EXCEPT、INTERSECT 后的 SELECT 属于同一查询。
func rejectSQLServerExtraStatements(statement []token) error {
	depth := 0
	caseDepth := 0
	seenTopLevelSelect := false
	prevWord := ""
	prevPrevWord := ""

	for _, tok := range statement {
		if isSymbol(tok, "(") {
			depth++
			continue
		}
		if isSymbol(tok, ")") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || tok.kind != tokenWord {
			continue
		}

		keyword := tok.value
		if keyword == "CASE" {
			caseDepth++
		} else if keyword == "END" && caseDepth > 0 {
			caseDepth--
		}

		inCaseElse := keyword == "ELSE" && caseDepth > 0
		if !inCaseElse {
			if _, ok := sqlServerStatementStartKeywords[keyword]; ok {
				return sqlServerExtraStatementDenied(keyword)
			}
			if keyword == "SELECT" {
				if seenTopLevelSelect && !isUnionContinuation(prevWord, prevPrevWord) {
					return sqlServerExtraStatementDenied(keyword)
				}
				seenTopLevelSelect = true
			}
		}

		prevPrevWord = prevWord
		prevWord = keyword
	}
	return nil
}

// isUnionContinuation 判断当前 SELECT 是否紧跟在集合运算之后。
func isUnionContinuation(prevWord, prevPrevWord string) bool {
	switch prevWord {
	case "UNION", "EXCEPT", "INTERSECT":
		return true
	case "ALL":
		return prevPrevWord == "UNION" || prevPrevWord == "EXCEPT" || prevPrevWord == "INTERSECT"
	default:
		return false
	}
}

// sqlServerExtraStatementDenied 沿用只读检查的错误风格，说明命中的关键字。
func sqlServerExtraStatementDenied(keyword string) error {
	if _, ok := writeKeywords[keyword]; ok {
		return writeDenied(fmt.Sprintf("检测到写操作（%s）", keyword))
	}
	switch keyword {
	case "EXEC", "EXECUTE":
		return allowWriteDenied(fmt.Sprintf("%s 可能包含写操作，且 SQL Server 语句之间不能省略分号", keyword))
	case "DECLARE", "SET", "USE", "PRINT", "RAISERROR", "WAITFOR", "IF", "ELSE", "WHILE", "GOTO", "RETURN", "BEGIN", "COMMIT", "ROLLBACK", "SELECT":
		return allowWriteDenied(fmt.Sprintf("检测到额外的 SQL Server 语句（%s），语句之间不能省略分号", keyword))
	default:
		return allowWriteDenied(fmt.Sprintf("%s 默认不允许，且语句之间不能省略分号", keyword))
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
			return writeDenied(fmt.Sprintf("检测到写操作（%s）", tok.value))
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
		return fmt.Errorf("无法识别的 PRAGMA，请检查拼写")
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
	if _, mutating := mutatingPragmas[name]; mutating {
		return writeDenied(fmt.Sprintf("检测到写操作（PRAGMA %s）", name))
	}
	if hasAssignment || hasCall {
		// 查询参数型 PRAGMA 的括号形式（如 table_info(t)）是只读调用。
		if hasCall && !hasAssignment {
			if _, allowedArg := readOnlyArgPragmas[name]; allowedArg {
				return nil
			}
		}
		if _, persistent := persistentPragmas[name]; persistent {
			return writeDenied(fmt.Sprintf("检测到写操作（PRAGMA %s）", name))
		}
		if _, connection := connectionPragmas[name]; connection {
			return allowWriteDenied("PRAGMA 赋值默认不允许")
		}
		return allowWriteDenied(fmt.Sprintf("无法确认 PRAGMA %s 是否只读", name))
	}
	return nil
}

// trailingCodeEnd 返回最后一个非空白、非注释、非分号内容结束后的字节偏移量。
func (s *Scanner) trailingCodeEnd(sql string) (int, bool) {
	bytes := []byte(sql)
	length := len(bytes)
	last := -1

	for i := 0; i < length; {
		b := bytes[i]
		if isASCIIWhitespace(b) {
			i++
			continue
		}
		if end, ok := s.lineCommentEnd(bytes, i); ok {
			i = end
			continue
		}
		if b == '/' && i+1 < length && bytes[i+1] == '*' {
			if s.rules.mysqlExecutableComments {
				if _, end, closed, executable := s.scanExecutableComment(bytes, i); executable {
					i = end
					if !closed {
						last = length
					} else {
						last = end
					}
					continue
				}
			}
			end, _ := s.scanBlockComment(bytes, i)
			i = end
			continue
		}
		if end, _, handled := s.scanPrefixedLiteral(bytes, i); handled {
			i = end
			last = i
			continue
		}
		if b == '\'' || b == '"' || (b == '`' && s.rules.backtickQuote) {
			end, _ := s.scanQuoted(bytes, i, b)
			i = end
			last = i
			continue
		}
		if b == '[' && s.rules.bracketQuote {
			end, _ := scanBracketed(bytes, i)
			i = end
			last = i
			continue
		}
		if b == '$' && s.rules.dollarQuote {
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

// lineCommentEnd 判断 start 处是否开始一条行注释，返回注释结束位置。
func (s *Scanner) lineCommentEnd(bytes []byte, start int) (int, bool) {
	b := bytes[start]
	if b == '#' && s.rules.hashLineComment {
		return skipLineComment(bytes, start), true
	}
	if b == '-' && start+1 < len(bytes) && bytes[start+1] == '-' {
		if s.rules.dashCommentNeedsSpace && start+2 < len(bytes) {
			next := bytes[start+2]
			if next > ' ' && next != 0x7f {
				return 0, false
			}
		}
		return skipLineComment(bytes, start), true
	}
	return 0, false
}

func skipLineComment(bytes []byte, start int) int {
	i := start
	for i < len(bytes) && bytes[i] != '\n' && bytes[i] != '\r' {
		i++
	}
	return i
}

// scanBlockComment 按方言跳过块注释，第二个返回值表示注释是否正常闭合。
func (s *Scanner) scanBlockComment(bytes []byte, start int) (int, bool) {
	i := start + 2
	depth := 1
	for i < len(bytes) {
		switch {
		case s.rules.nestedBlockComments && bytes[i] == '/' && i+1 < len(bytes) && bytes[i+1] == '*':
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
	return len(bytes), false
}

// scanExecutableComment 识别 MySQL 或 MariaDB 的可执行注释。返回正文起点、
// 注释整体结束位置（未闭合时为输入末尾）、是否闭合以及是否为可执行注释。
func (s *Scanner) scanExecutableComment(bytes []byte, start int) (int, int, bool, bool) {
	if start+2 >= len(bytes) || bytes[start] != '/' || bytes[start+1] != '*' {
		return 0, 0, false, false
	}
	prefixLen := 0
	switch {
	case bytes[start+2] == '!':
		prefixLen = 3
	case start+3 < len(bytes) && bytes[start+2] == 'M' && bytes[start+3] == '!':
		prefixLen = 4
	default:
		return 0, 0, false, false
	}
	bodyStart := start + prefixLen
	for bodyStart < len(bytes) && bytes[bodyStart] >= '0' && bytes[bodyStart] <= '9' {
		bodyStart++
	}
	for i := bodyStart; i+1 < len(bytes); i++ {
		if bytes[i] == '*' && bytes[i+1] == '/' {
			return bodyStart, i + 2, true, true
		}
	}
	return bodyStart, len(bytes), false, true
}

// scanPrefixedLiteral 识别带前缀的字面量，当前支持 PostgreSQL 的 E'...'
// 和 Oracle 的 q'...' 系列引用。
func (s *Scanner) scanPrefixedLiteral(bytes []byte, start int) (int, bool, bool) {
	if !hasLiteralBoundary(bytes, start) {
		return 0, false, false
	}
	if s.rules.escapeStringPrefix && start+1 < len(bytes) &&
		(bytes[start] == 'E' || bytes[start] == 'e') && bytes[start+1] == '\'' {
		end, closed := scanQuoted(bytes, start+1, '\'', true)
		return end, closed, true
	}
	if s.rules.oracleQQuote {
		prefixLen := 0
		switch {
		case (bytes[start] == 'q' || bytes[start] == 'Q') && start+1 < len(bytes) && bytes[start+1] == '\'':
			prefixLen = 1
		case start+2 < len(bytes) && (bytes[start] == 'n' || bytes[start] == 'N') &&
			(bytes[start+1] == 'q' || bytes[start+1] == 'Q') && bytes[start+2] == '\'':
			prefixLen = 2
		}
		if prefixLen > 0 {
			quotePos := start + prefixLen
			openPos := quotePos + 1
			if openPos >= len(bytes) {
				return len(bytes), false, true
			}
			open, openSize := utf8.DecodeRune(bytes[openPos:])
			if openSize <= 0 {
				open, openSize = rune(bytes[openPos]), 1
			}
			if unicode.IsSpace(open) {
				return 0, false, false
			}
			var closeDelim []byte
			switch open {
			case '[':
				closeDelim = []byte{']'}
			case '{':
				closeDelim = []byte{'}'}
			case '(':
				closeDelim = []byte{')'}
			case '<':
				closeDelim = []byte{'>'}
			default:
				closeDelim = bytes[openPos : openPos+openSize]
			}
			bodyStart := openPos + openSize
			for i := bodyStart; i+len(closeDelim) < len(bytes); i++ {
				if !matchBytesAt(bytes, i, closeDelim) {
					continue
				}
				if bytes[i+len(closeDelim)] == '\'' {
					return i + len(closeDelim) + 1, true, true
				}
			}
			return len(bytes), false, true
		}
	}
	return 0, false, false
}

// matchBytesAt 判断 bytes[offset:] 是否以 pattern 开头。
func matchBytesAt(bytes []byte, offset int, pattern []byte) bool {
	if offset+len(pattern) > len(bytes) {
		return false
	}
	for i := range pattern {
		if bytes[offset+i] != pattern[i] {
			return false
		}
	}
	return true
}

func hasLiteralBoundary(bytes []byte, start int) bool {
	if start == 0 {
		return true
	}
	prev := bytes[start-1]
	return !isASCIIAlphaNumeric(prev) && prev != '_' && prev != '$' && prev != '#'
}

// scanQuoted 按方言扫描从 start（指向起始引号）开始的字符串或带引号标识符。
func (s *Scanner) scanQuoted(bytes []byte, start int, quote byte) (int, bool) {
	backslash := s.rules.backslashEscapes && (quote == '\'' || quote == '"')
	return scanQuoted(bytes, start, quote, backslash)
}

func scanQuoted(bytes []byte, start int, quote byte, backslashEscapes bool) (int, bool) {
	i := start + 1
	for i < len(bytes) {
		b := bytes[i]
		if backslashEscapes && b == '\\' {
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

// scanBracketed 跳过方括号标识符。第二个返回值表示标识符是否正常闭合。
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

// scanDollarQuoted 识别 PostgreSQL 的 dollar-quoted 字符串（$$...$$ 或
// $tag$...$tag$）。第二个返回值表示 start 处是否确实是一个 dollar-quote，
// 第三个返回值表示该字符串是否闭合；未闭合时把剩余输入整体视为同一个
// token。类似 $1 的占位符不会被识别。
func scanDollarQuoted(bytes []byte, start int) (int, bool, bool) {
	tagEnd := start + 1
	if tagEnd < len(bytes) && isDollarTagStart(bytes[tagEnd]) {
		tagEnd++
		for tagEnd < len(bytes) && isDollarTagContinue(bytes[tagEnd]) {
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

// isDollarTagStart 判断字节是否可以作为 PostgreSQL dollar-quote 标签的首
// 字符。PostgreSQL 允许未加引号标识符使用非 ASCII 字符，这里按字节 >= 0x80
// 接受非 ASCII 字符并保持既有 UTF-8 单字节扫描方式。
func isDollarTagStart(b byte) bool {
	return isASCIIAlpha(b) || b == '_' || b >= utf8.RuneSelf
}

// isDollarTagContinue 判断字节是否可以作为 dollar-quote 标签的后续字符。
// 标签内不允许出现 $。
func isDollarTagContinue(b byte) bool {
	return isASCIIAlphaNumeric(b) || b == '_' || b >= utf8.RuneSelf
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
