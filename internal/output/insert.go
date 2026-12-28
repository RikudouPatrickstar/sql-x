package output

import (
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"

	"sql-x/internal/db"
	"sql-x/internal/sqlscan"
)

// insertStreamWriter 按行生成 INSERT 语句。数值列和布尔列按目标方言输出
// 不带引号的字面量，其余类型或类型未知时按字符串字面量输出。
type insertStreamWriter struct {
	w       io.Writer
	dialect sqlscan.Dialect
	table   string
	batch   int

	columns     []string
	columnTypes []string
	header      string
	rowNumber   int
	pending     []string
}

func newInsertStreamWriter(w io.Writer, plan Plan) *insertStreamWriter {
	batch := plan.InsertBatch
	if batch <= 0 {
		batch = 1
	}
	return &insertStreamWriter{
		w:       w,
		dialect: plan.Dialect,
		table:   plan.InsertTable,
		batch:   batch,
	}
}

// Begin 校验列名与目标表，并生成每条 INSERT 共用的语句前缀。
func (w *insertStreamWriter) Begin(columns []string, columnTypes []string) error {
	if err := validateInsertDialect(w.dialect); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(columns))
	for _, column := range columns {
		key := insertColumnKey(w.dialect, column)
		if _, exists := seen[key]; exists {
			return fmt.Errorf("结果集中存在重复列名 %q，请在查询中使用 AS 为列起别名", column)
		}
		seen[key] = struct{}{}
	}

	segments, err := parseQualifiedIdentifier(w.table)
	if err != nil {
		return fmt.Errorf("--insert-table 的值无效：%w", err)
	}
	quotedTable, err := quoteQualifiedIdentifier(w.dialect, segments)
	if err != nil {
		return err
	}

	quotedColumns := make([]string, len(columns))
	for i, column := range columns {
		quoted, err := quoteIdentifier(w.dialect, column)
		if err != nil {
			return err
		}
		quotedColumns[i] = quoted
	}

	w.columns = append([]string(nil), columns...)
	w.columnTypes = append([]string(nil), columnTypes...)
	w.header = fmt.Sprintf("INSERT INTO %s (%s) VALUES ", quotedTable, strings.Join(quotedColumns, ", "))
	return nil
}

// WriteRow 把一行格式化为 VALUES 元组，达到批大小时写出完整语句。
func (w *insertStreamWriter) WriteRow(row []db.Value) error {
	w.rowNumber++
	var tuple strings.Builder
	tuple.WriteByte('(')
	for i, column := range w.columns {
		if i > 0 {
			tuple.WriteString(", ")
		}
		columnType := ""
		if i < len(w.columnTypes) {
			columnType = w.columnTypes[i]
		}
		value, err := insertLiteral(w.dialect, rowCell(row, i), columnType, column, w.rowNumber)
		if err != nil {
			return err
		}
		tuple.WriteString(value)
	}
	tuple.WriteByte(')')
	w.pending = append(w.pending, tuple.String())
	if len(w.pending) >= w.batch {
		return w.flush()
	}
	return nil
}

// End 写出最后不足一批的待写行。没有行时不产生任何输出。
func (w *insertStreamWriter) End() error {
	return w.flush()
}

func (w *insertStreamWriter) flush() error {
	if len(w.pending) == 0 {
		return nil
	}
	statement := w.header + strings.Join(w.pending, ", ") + ";\n"
	if _, err := io.WriteString(w.w, statement); err != nil {
		return err
	}
	w.pending = w.pending[:0]
	return nil
}

// writeInsert 复用流式写入器实现 WriteResult 路径，保证两条路径输出一致。
func writeInsert(w io.Writer, result *db.Result, plan Plan) error {
	if !result.HasRowSet() {
		return nil
	}
	writer := newInsertStreamWriter(w, plan)
	if err := writer.Begin(result.Columns, result.ColumnTypes); err != nil {
		return err
	}
	for _, row := range result.Rows {
		if err := writer.WriteRow(row); err != nil {
			return err
		}
	}
	return writer.End()
}

func validateInsertDialect(dialect sqlscan.Dialect) error {
	switch dialect {
	case "", sqlscan.DialectGeneric, sqlscan.DialectPostgres, sqlscan.DialectMySQL,
		sqlscan.DialectMariaDB, sqlscan.DialectSQLite, sqlscan.DialectSQLServer,
		sqlscan.DialectOracle:
		return nil
	default:
		return fmt.Errorf("insert 格式不支持方言 %q", dialect)
	}
}

// quoteIdentifier 按目标方言引用单个标识符。
func quoteIdentifier(dialect sqlscan.Dialect, identifier string) (string, error) {
	switch dialect {
	case "", sqlscan.DialectGeneric, sqlscan.DialectPostgres, sqlscan.DialectSQLite, sqlscan.DialectOracle:
		return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`, nil
	case sqlscan.DialectMySQL, sqlscan.DialectMariaDB:
		return "`" + strings.ReplaceAll(identifier, "`", "``") + "`", nil
	case sqlscan.DialectSQLServer:
		return "[" + strings.ReplaceAll(identifier, "]", "]]") + "]", nil
	default:
		return "", fmt.Errorf("insert 格式不支持方言 %q", dialect)
	}
}

// qualifiedSegment 是表名中的一个标识符段。quoted 表示输入中的段是否用引号
// 包裹，未加引号的段在引用前按方言折叠大小写。
type qualifiedSegment struct {
	name   string
	quoted bool
}

func quoteQualifiedIdentifier(dialect sqlscan.Dialect, segments []qualifiedSegment) (string, error) {
	quoted := make([]string, len(segments))
	for i, segment := range segments {
		name := segment.name
		if !segment.quoted {
			name = foldUnquotedIdentifier(dialect, name)
		}
		value, err := quoteIdentifier(dialect, name)
		if err != nil {
			return "", err
		}
		quoted[i] = value
	}
	return strings.Join(quoted, "."), nil
}

// foldUnquotedIdentifier 按方言的未加引号标识符大小写规则折叠名称：PostgreSQL
// 折叠为小写，Oracle 折叠为大写，其他方言保持原样。
func foldUnquotedIdentifier(dialect sqlscan.Dialect, name string) string {
	switch dialect {
	case sqlscan.DialectPostgres:
		return strings.ToLower(name)
	case sqlscan.DialectOracle:
		return strings.ToUpper(name)
	default:
		return name
	}
}

// parseQualifiedIdentifier 按点拆分表名，支持双引号、反引号和方括号包裹的
// 段。带引号段内的点和成对引号不会作为分隔符处理，去掉原有引号后由目标
// 方言重新引用。返回值记录每段是否带引号，供引用时决定是否折叠大小写。
func parseQualifiedIdentifier(raw string) ([]qualifiedSegment, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, fmt.Errorf("表名不能为空")
	}

	var segments []qualifiedSegment
	for i := 0; ; {
		i = skipIdentifierSpace(text, i)
		if i >= len(text) {
			return nil, fmt.Errorf("表名 %q 格式无效，存在空的段", raw)
		}

		var (
			segment string
			quoted  bool
			err     error
		)
		switch text[i] {
		case '"', '`':
			segment, i, err = readQuotedIdentifier(text, i, text[i])
			quoted = true
		case '[':
			segment, i, err = readBracketedIdentifier(text, i)
			quoted = true
		default:
			segment, i, err = readUnquotedIdentifier(text, i)
		}
		if err != nil {
			return nil, fmt.Errorf("表名 %q 格式无效：%w", raw, err)
		}
		if segment == "" {
			return nil, fmt.Errorf("表名 %q 包含空标识符", raw)
		}
		segments = append(segments, qualifiedSegment{name: segment, quoted: quoted})

		i = skipIdentifierSpace(text, i)
		if i >= len(text) {
			break
		}
		if text[i] != '.' {
			return nil, fmt.Errorf("表名 %q 在位置 %d 处存在意外字符", raw, i+1)
		}
		i++
		if skipIdentifierSpace(text, i) >= len(text) {
			return nil, fmt.Errorf("表名 %q 格式无效，以点结尾", raw)
		}
	}
	if len(segments) == 0 {
		return nil, fmt.Errorf("表名不能为空")
	}
	return segments, nil
}

func skipIdentifierSpace(text string, i int) int {
	for i < len(text) && (text[i] == ' ' || text[i] == '\t' || text[i] == '\n' || text[i] == '\r') {
		i++
	}
	return i
}

func readQuotedIdentifier(text string, start int, quote byte) (string, int, error) {
	var b strings.Builder
	i := start + 1
	for i < len(text) {
		if text[i] == quote {
			if i+1 < len(text) && text[i+1] == quote {
				b.WriteByte(quote)
				i += 2
				continue
			}
			return b.String(), i + 1, nil
		}
		b.WriteByte(text[i])
		i++
	}
	return "", i, fmt.Errorf("引号未闭合")
}

func readBracketedIdentifier(text string, start int) (string, int, error) {
	var b strings.Builder
	i := start + 1
	for i < len(text) {
		if text[i] == ']' {
			if i+1 < len(text) && text[i+1] == ']' {
				b.WriteByte(']')
				i += 2
				continue
			}
			return b.String(), i + 1, nil
		}
		b.WriteByte(text[i])
		i++
	}
	return "", i, fmt.Errorf("方括号未闭合")
}

func readUnquotedIdentifier(text string, start int) (string, int, error) {
	i := start
	for i < len(text) && text[i] != '.' {
		switch text[i] {
		case '"', '`', '[', ']':
			return "", i, fmt.Errorf("标识符中不能包含引号或方括号")
		}
		i++
	}
	segment := strings.TrimSpace(text[start:i])
	if segment == "" {
		return "", i, fmt.Errorf("存在空的段")
	}
	if strings.ContainsAny(segment, " \t\n\r") {
		return "", i, fmt.Errorf("包含空白的标识符需要使用引号包裹")
	}
	return segment, i, nil
}

// insertColumnKey 返回判断重复列名使用的键。MySQL、MariaDB、SQLite 和
// SQL Server 的列名不区分大小写，仅大小写不同的列名会指向同一列，因此按
// 小写比较；PostgreSQL 和 Oracle 的带引号标识符区分大小写，保持原样。
func insertColumnKey(dialect sqlscan.Dialect, column string) string {
	switch dialect {
	case sqlscan.DialectMySQL, sqlscan.DialectMariaDB, sqlscan.DialectSQLite, sqlscan.DialectSQLServer:
		return strings.ToLower(column)
	default:
		return column
	}
}

// insertLiteral 生成单元格的字面量，数值和布尔列按列类型输出不带引号的
// 形式，其余按字符串字面量输出。
func insertLiteral(dialect sqlscan.Dialect, cell db.Value, columnType, column string, rowNumber int) (string, error) {
	switch cell.Kind {
	case db.KindNull:
		return "NULL", nil
	case db.KindBinary:
		return insertBinaryLiteral(dialect, cell.Bytes)
	case db.KindText:
		if literal, ok := insertTypedLiteral(dialect, cell.Text, columnType); ok {
			return literal, nil
		}
		return insertTextLiteral(dialect, cell.Text, column, rowNumber)
	default:
		return insertTextLiteral(dialect, cell.Text, column, rowNumber)
	}
}

// numericLiteralPattern 匹配 SQL 数值字面量，支持可选正负号、整数、小数和
// 科学计数法，不接受 NaN、Infinity、空串或空白字符。
var numericLiteralPattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

var postgresNumericTypes = map[string]struct{}{
	"SMALLINT": {}, "INTEGER": {}, "INT": {}, "INT2": {}, "INT4": {}, "INT8": {}, "BIGINT": {},
	"SERIAL": {}, "BIGSERIAL": {}, "SMALLSERIAL": {}, "SERIAL2": {}, "SERIAL4": {}, "SERIAL8": {},
	"NUMERIC": {}, "DECIMAL": {}, "REAL": {}, "FLOAT4": {}, "FLOAT8": {}, "DOUBLE PRECISION": {},
	"MONEY": {},
}

var mysqlNumericTypes = map[string]struct{}{
	"TINYINT": {}, "SMALLINT": {}, "MEDIUMINT": {}, "INT": {}, "INTEGER": {}, "BIGINT": {},
	"DECIMAL": {}, "NUMERIC": {}, "FLOAT": {}, "DOUBLE": {}, "REAL": {},
}

var sqliteNumericTypes = map[string]struct{}{
	"INTEGER": {}, "INT": {}, "SMALLINT": {}, "BIGINT": {}, "TINYINT": {}, "MEDIUMINT": {},
	"REAL": {}, "DOUBLE": {}, "FLOAT": {}, "NUMERIC": {}, "DECIMAL": {},
}

var sqlServerNumericTypes = map[string]struct{}{
	"BIGINT": {}, "INT": {}, "SMALLINT": {}, "TINYINT": {}, "DECIMAL": {}, "NUMERIC": {},
	"MONEY": {}, "SMALLMONEY": {}, "FLOAT": {}, "REAL": {},
}

var oracleNumericTypes = map[string]struct{}{
	"NUMBER": {}, "DECIMAL": {}, "FLOAT": {}, "BINARY_FLOAT": {}, "BINARY_DOUBLE": {}, "INTEGER": {},
}

// insertTypedLiteral 按方言和目标列类型生成数值或布尔字面量。第二个返回值
// 为 false 时调用方应回退到字符串字面量。
func insertTypedLiteral(dialect sqlscan.Dialect, value, columnType string) (string, bool) {
	typeName := strings.ToUpper(strings.TrimSpace(columnType))
	if typeName == "" {
		return "", false
	}
	switch dialect {
	case sqlscan.DialectPostgres:
		if typeName == "BOOL" || typeName == "BOOLEAN" {
			return booleanLiteral(value, "TRUE", "FALSE")
		}
		if _, ok := postgresNumericTypes[typeName]; ok && numericLiteralPattern.MatchString(value) {
			return value, true
		}
	case sqlscan.DialectMySQL, sqlscan.DialectMariaDB:
		if typeName == "BOOL" || typeName == "BOOLEAN" {
			return booleanLiteral(value, "TRUE", "FALSE")
		}
		if _, ok := mysqlNumericTypes[typeName]; ok && numericLiteralPattern.MatchString(value) {
			return value, true
		}
	case sqlscan.DialectSQLite:
		if _, ok := sqliteNumericTypes[typeName]; ok && numericLiteralPattern.MatchString(value) {
			return value, true
		}
	case sqlscan.DialectSQLServer:
		if typeName == "BIT" {
			return booleanLiteral(value, "1", "0")
		}
		if _, ok := sqlServerNumericTypes[typeName]; ok && numericLiteralPattern.MatchString(value) {
			return value, true
		}
	case sqlscan.DialectOracle:
		if _, ok := oracleNumericTypes[typeName]; ok && numericLiteralPattern.MatchString(value) {
			return value, true
		}
	}
	return "", false
}

// booleanLiteral 把驱动返回的布尔文本转换为目标方言的布尔字面量，无法识别
// 时返回 false。
func booleanLiteral(value, trueLiteral, falseLiteral string) (string, bool) {
	switch value {
	case "true", "TRUE", "t", "1":
		return trueLiteral, true
	case "false", "FALSE", "f", "0":
		return falseLiteral, true
	default:
		return "", false
	}
}

func insertTextLiteral(dialect sqlscan.Dialect, value, column string, rowNumber int) (string, error) {
	if dialect != sqlscan.DialectMySQL && dialect != sqlscan.DialectMariaDB && strings.IndexByte(value, 0) >= 0 {
		return "", fmt.Errorf("第 %d 行第 %q 列的文本值包含 NUL 字节（0x00），%s 文本字面量无法表示", rowNumber, column, insertDialectLabel(dialect))
	}
	switch dialect {
	case sqlscan.DialectPostgres:
		if strings.IndexByte(value, '\\') >= 0 {
			return "E'" + escapePostgresEscapeString(value) + "'", nil
		}
		return "'" + strings.ReplaceAll(value, "'", "''") + "'", nil
	case sqlscan.DialectMySQL, sqlscan.DialectMariaDB:
		return "'" + escapeMySQLString(value) + "'", nil
	case sqlscan.DialectSQLServer:
		prefix := ""
		if hasNonASCII(value) {
			prefix = "N"
		}
		return prefix + "'" + strings.ReplaceAll(value, "'", "''") + "'", nil
	case "", sqlscan.DialectGeneric, sqlscan.DialectSQLite, sqlscan.DialectOracle:
		return "'" + strings.ReplaceAll(value, "'", "''") + "'", nil
	default:
		return "", fmt.Errorf("insert 格式不支持方言 %q", dialect)
	}
}

// insertDialectLabel 返回错误信息中使用的方言名称。
func insertDialectLabel(dialect sqlscan.Dialect) string {
	switch dialect {
	case sqlscan.DialectPostgres:
		return "PostgreSQL"
	case sqlscan.DialectSQLite:
		return "SQLite"
	case sqlscan.DialectSQLServer:
		return "SQL Server"
	case sqlscan.DialectOracle:
		return "Oracle"
	default:
		return "SQL"
	}
}

func escapePostgresEscapeString(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString("''")
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if c < 0x20 || c == 0x7f {
				b.WriteString(fmt.Sprintf(`\x%02x`, c))
			} else {
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}

func escapeMySQLString(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch c {
		case '\'':
			b.WriteString("''")
		case '\\':
			b.WriteString(`\\`)
		case 0:
			b.WriteString(`\0`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case 0x1a:
			b.WriteString(`\Z`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func hasNonASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			return true
		}
	}
	return false
}

func insertBinaryLiteral(dialect sqlscan.Dialect, data []byte) (string, error) {
	lower := hex.EncodeToString(data)
	upper := strings.ToUpper(lower)
	switch dialect {
	case sqlscan.DialectPostgres:
		return `'\x` + lower + `'::bytea`, nil
	case sqlscan.DialectMySQL, sqlscan.DialectMariaDB, sqlscan.DialectSQLite:
		return "X'" + upper + "'", nil
	case sqlscan.DialectSQLServer:
		return "0x" + upper, nil
	case sqlscan.DialectOracle:
		return "HEXTORAW('" + upper + "')", nil
	case "", sqlscan.DialectGeneric:
		return "X'" + upper + "'", nil
	default:
		return "", fmt.Errorf("insert 格式不支持方言 %q", dialect)
	}
}
