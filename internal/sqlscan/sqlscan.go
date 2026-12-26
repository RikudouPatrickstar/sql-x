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

const (
	// allowWriteHint 用于确定是写操作的拒绝错误，引导用户显式放开写权限。
	allowWriteHint = "如需执行，请添加 --allow-write"
	// skipReadOnlyCheckHint 用于本身不一定写数据、但不在只读白名单内的语句，
	// 明确说明 --allow-write 在这里只是跳过只读检查，而不是承认语句在写数据。
	skipReadOnlyCheckHint = "如确需执行，请添加 --allow-write 跳过只读检查"
	// readOnlyWhitelistHint 用于拼写错误或无法识别的语句，不引导用户添加
	// --allow-write，因为扩大权限并不能解决语法或拼写问题。
	readOnlyWhitelistHint = "只读模式支持 SELECT、WITH、VALUES、TABLE、SHOW、DESCRIBE/DESC、EXPLAIN 以及只读 PRAGMA；请检查语句拼写"
)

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

// EnsureReadOnly 检查语句是否属于允许的只读查询。写语句会返回带有
// --allow-write 提示的错误；非写但不在白名单内的语句返回针对性的提示；
// 无法识别的语句只提示支持的语句范围，不引导放开写权限。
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

// connectionPragmas 是 SQLite 中只影响当前连接、不写入数据库文件的 PRAGMA。
// 它们仍不在只读白名单内，但错误提示会与真正写文件的 PRAGMA 区分开。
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

// transactionKeywords 是事务控制语句的首关键字。它们不写数据，但 sql-x 每次
// 提交只执行一条 SQL 并自动提交，不支持跨语句的显式事务。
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

// sessionUtilityKeywords 是依赖会话状态或管理会话的低频语句。它们不一定写数据，
// 但 sql-x 不维护对应的会话状态，因此统一给出通用提示。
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

// readOnlyDiagnosticKeywords 是以只读诊断为主的语句首关键字（例如 MySQL 的
// CHECK TABLE、CHECKSUM TABLE）。它们不改表数据，但不在只读查询白名单内。
var readOnlyDiagnosticKeywords = map[string]struct{}{
	"CHECK":    {},
	"CHECKSUM": {},
}

// firstWriteKeywords 是作为语句首关键字时确定为写操作的首关键字。这里没有直接
// 复用 writeKeywords，因为 REPLACE 在查询中可能作为函数名出现。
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

// writeDenied 构造写操作拒绝错误，保留 --allow-write 引导。
func writeDenied(detail string) error {
	return fmt.Errorf("仅允许只读查询，%s。%s", detail, allowWriteHint)
}

// transactionDenied 构造事务控制语句的拒绝错误。sql-x 没有显式事务模型，
// 因此不提示 --allow-write，避免误导用户以为加上开关就能获得事务语义。
func transactionDenied(name string) error {
	return fmt.Errorf("仅允许只读查询：%s 是事务控制语句，不修改数据，但 sql-x 每个提交只执行一条语句并自动提交，不支持跨语句的显式事务。请直接执行查询", name)
}

func checkReadOnlyStatement(statement []token) error {
	if len(statement) == 0 || !isWord(statement[0]) {
		return fmt.Errorf("仅允许只读查询，无法识别的语句。%s", readOnlyWhitelistHint)
	}
	first := statement[0].value

	switch first {
	case "SELECT", "WITH", "VALUES", "TABLE":
		return rejectWriteKeywords(statement, false)
	case "EXPLAIN":
		// Oracle 的 EXPLAIN PLAN FOR 会向计划表写入执行计划，不属于只读查询。
		if len(statement) > 1 && isWord(statement[1]) && statement[1].value == "PLAN" {
			return writeDenied("检测到写操作（EXPLAIN PLAN 会写入计划表）")
		}
		// EXPLAIN ANALYZE 会真实执行语句，普通 EXPLAIN 也能包裹写语句。
		// REPLACE 在 SELECT 中是函数名，只在 EXPLAIN 场景下按写关键字处理。
		return rejectWriteKeywords(statement, true)
	case "SHOW", "DESCRIBE", "DESC":
		return nil
	case "PRAGMA":
		return checkPragma(statement)
	case "USE":
		// USE 不写数据，但 sql-x 的提示符、\conninfo 和元命令都依赖自身跟踪的
		// 目标数据库，直接放行会话级切库会让界面与实际连接不一致。
		return fmt.Errorf("仅允许只读查询：USE 只切换当前会话的默认数据库，不修改数据，但 sql-x 不跟踪会话级切库，执行后提示符、\\conninfo 和元命令上下文会与实际连接不一致。交互模式请使用 \\use <数据库名|路径>；非交互模式请通过 --database（SQLite 使用 --path）指定目标")
	case "ALTER":
		if len(statement) > 1 && isWord(statement[1]) && statement[1].value == "SESSION" {
			return fmt.Errorf("仅允许只读查询：ALTER SESSION 只修改当前会话设置，不写入数据，但 sql-x 不跟踪会话级状态（\\use/\\connect 后会重置）。如为切换 schema，请使用 schema 限定名。%s", skipReadOnlyCheckHint)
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
		return fmt.Errorf("仅允许只读查询，无法识别的语句（START）。%s", readOnlyWhitelistHint)
	case "CALL", "EXEC", "EXECUTE", "DO", "PREPARE":
		if first == "PREPARE" && len(statement) > 1 && isWord(statement[1]) && statement[1].value == "TRANSACTION" {
			return transactionDenied("PREPARE TRANSACTION")
		}
		return fmt.Errorf("仅允许只读查询：%s 可执行过程、匿名块或动态 SQL，可能包含写操作或未知副作用。%s", first, allowWriteHint)
	case "KILL":
		return writeDenied("KILL 会终止其他数据库会话")
	case "LOAD":
		return writeDenied("LOAD 会在服务器加载共享库或文件")
	case "ATTACH":
		return writeDenied("ATTACH 会打开或创建附加数据库文件")
	case "DBCC":
		return fmt.Errorf("仅允许只读查询：DBCC 包含只读检查和维护修复命令，无法仅凭语句判断安全性。%s", skipReadOnlyCheckHint)
	}

	if _, ok := transactionKeywords[first]; ok {
		return transactionDenied(first)
	}
	if _, ok := sessionUtilityKeywords[first]; ok {
		return fmt.Errorf("仅允许只读查询：%s 属于会话级或管理类语句，不一定写入数据，但 sql-x 不跟踪会话状态，只读白名单未放行该类语句。%s", first, skipReadOnlyCheckHint)
	}
	if _, ok := readOnlyDiagnosticKeywords[first]; ok {
		return fmt.Errorf("仅允许只读查询：%s 是只读诊断语句，不修改表数据，但不在只读查询白名单内。%s", first, skipReadOnlyCheckHint)
	}
	if _, ok := firstWriteKeywords[first]; ok {
		return writeDenied(fmt.Sprintf("检测到写操作（%s）", first))
	}

	return fmt.Errorf("仅允许只读查询，无法识别的语句（%s）。%s", first, readOnlyWhitelistHint)
}

// checkSet 区分会修改服务器配置的 SET GLOBAL/PERSIST 和只影响当前会话的
// 普通 SET。两者都不在白名单内，但只有前者按写操作提示。
func checkSet(statement []token) error {
	if scope := setServerScope(statement); scope != "" {
		return writeDenied(fmt.Sprintf("检测到写操作（SET %s 会修改服务器配置）", scope))
	}
	return fmt.Errorf("仅允许只读查询：SET 用于设置会话参数，通常不修改表数据，但 sql-x 不跟踪会话级设置（\\use/\\connect 后会重置），只读白名单也不放行 SET。%s", skipReadOnlyCheckHint)
}

// setServerScope 返回 SET 语句中作用于服务器而非当前会话的作用域关键字。
// 只检查 SET 后的作用域位置，避免把 MySQL 用户变量名（如 @global）误判为 GLOBAL。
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

// checkCopy 根据 COPY 的数据方向区分只读导出与写操作。PostgreSQL 只有
// COPY ... TO STDOUT 不写表或服务器文件；COPY FROM 与 COPY TO 文件/PROGRAM
// 都要拒绝。列清单和括号中的查询会改变括号深度，因此只在顶层查找 FROM/TO。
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
					return fmt.Errorf("仅允许只读查询：COPY ... TO STDOUT 是只读导出，不写入数据，但不在只读查询白名单内。请改用 SELECT 导出结果；%s", skipReadOnlyCheckHint)
				case "PROGRAM":
					return writeDenied("COPY TO PROGRAM 会在服务器上执行程序")
				}
			}
			return writeDenied("检测到写操作（COPY TO 文件）")
		}
	}
	return fmt.Errorf("仅允许只读查询，无法识别的 COPY 语句。%s", readOnlyWhitelistHint)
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
		return fmt.Errorf("仅允许只读查询，无法识别的 PRAGMA。请检查语句拼写")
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
			return fmt.Errorf("仅允许只读查询：PRAGMA %s 只设置当前连接参数，不写入数据库文件，但 sql-x 不跟踪会话级设置，只读白名单也不放行 PRAGMA 赋值。%s", name, skipReadOnlyCheckHint)
		}
		return fmt.Errorf("仅允许只读查询：无法确认 PRAGMA %s 是否会修改数据库状态，只读模式不放行。%s", name, skipReadOnlyCheckHint)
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
