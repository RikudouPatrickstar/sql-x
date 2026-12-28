// Package output 负责把查询结果渲染为对齐表格、CSV、TSV、JSON、JSONL、
// Markdown 或 INSERT 语句，并决定输出去向。
package output

import (
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"

	"sql-x/internal/db"
	"sql-x/internal/sqlscan"
)

// Format 表示输出格式。
type Format string

const (
	FormatTable    Format = "table"
	FormatCSV      Format = "csv"
	FormatTSV      Format = "tsv"
	FormatJSON     Format = "json"
	FormatJSONL    Format = "jsonl"
	FormatMarkdown Format = "markdown"
	FormatInsert   Format = "insert"
)

var allFormats = []Format{
	FormatTable,
	FormatCSV,
	FormatTSV,
	FormatJSON,
	FormatJSONL,
	FormatMarkdown,
	FormatInsert,
}

// ParseFormat 解析输出格式，接受 ndjson 作为 jsonl 的别名。
func ParseFormat(raw string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "table":
		return FormatTable, nil
	case "csv":
		return FormatCSV, nil
	case "tsv":
		return FormatTSV, nil
	case "json":
		return FormatJSON, nil
	case "jsonl", "ndjson":
		return FormatJSONL, nil
	case "markdown":
		return FormatMarkdown, nil
	case "insert":
		return FormatInsert, nil
	default:
		return "", fmt.Errorf("未知的输出格式 %q（可选值：table、csv、tsv、json、jsonl、ndjson、markdown、insert）", raw)
	}
}

// Plan 是经过校验的输出计划。Dialect、InsertTable 和 InsertBatch 仅用于
// insert 格式。
type Plan struct {
	Format        Format
	OutputPath    string
	WriteToFile   bool
	IncludeHeader bool

	Dialect     sqlscan.Dialect
	InsertTable string
	InsertBatch int
}

// NewPlan 根据命令行输出选项确定实际格式与目标位置，未指定格式时默认 table。
func NewPlan(formatRaw string, formatSet bool, outputPath string, outputSet bool, noHeader bool) (Plan, error) {
	return NewPlanWithDefault(formatRaw, formatSet, outputPath, outputSet, noHeader, FormatTable)
}

// NewPlanWithDefault 与 NewPlan 类似，但允许调用方指定未指定 --format 且未
// 指定 --output 时的默认格式。规则如下：
//
//   - 未指定 --format 时：指定 --output（包括 -）默认 CSV，否则使用 defaultFormat；
//   - --output - 表示写入标准输出；
//   - table 只用于终端展示，不能与 --output 同时使用；
//   - --no-header 只能与 CSV 或 TSV 一起使用。
func NewPlanWithDefault(formatRaw string, formatSet bool, outputPath string, outputSet bool, noHeader bool, defaultFormat Format) (Plan, error) {
	var (
		format Format
		err    error
	)
	if formatSet {
		format, err = ParseFormat(formatRaw)
		if err != nil {
			return Plan{}, fmt.Errorf("--format 的值无效：%w", err)
		}
	} else if outputSet {
		format = FormatCSV
	} else {
		format = defaultFormat
	}

	if format == FormatTable && outputSet {
		return Plan{}, fmt.Errorf("table 格式仅用于终端展示，不能与 --output 同时使用")
	}
	if noHeader && format != FormatCSV && format != FormatTSV {
		return Plan{}, fmt.Errorf("--no-header 只能与 CSV 或 TSV 输出一起使用")
	}

	plan := Plan{Format: format, IncludeHeader: !noHeader}
	if outputSet && outputPath != "-" {
		if strings.TrimSpace(outputPath) == "" {
			return Plan{}, fmt.Errorf("输出文件路径不能为空")
		}
		plan.OutputPath = outputPath
		plan.WriteToFile = true
	}
	return plan, nil
}

// FormatNames 返回全部受支持的输出格式名称，用于帮助信息。
func FormatNames() []string {
	names := make([]string, len(allFormats))
	for i, format := range allFormats {
		names[i] = string(format)
	}
	return names
}

// WriteResult 按输出计划把结果写入 w。没有行集的语句不会向 w 写入任何内容。
func WriteResult(w io.Writer, result *db.Result, plan Plan) error {
	switch plan.Format {
	case FormatTable:
		return writeString(w, renderTable(result))
	case FormatCSV:
		return writeDelimited(w, result, plan.IncludeHeader, ',')
	case FormatTSV:
		return writeDelimited(w, result, plan.IncludeHeader, '\t')
	case FormatJSON:
		return writeJSON(w, result)
	case FormatJSONL:
		return writeJSONL(w, result)
	case FormatMarkdown:
		return writeMarkdown(w, result)
	case FormatInsert:
		return writeInsert(w, result, plan)
	default:
		return fmt.Errorf("不支持的输出格式 %q", plan.Format)
	}
}

func writeString(w io.Writer, text string) error {
	if text == "" {
		return nil
	}
	_, err := io.WriteString(w, text)
	return err
}

// escapeCell 转义换行、制表符和其他控制字符，使单元格保持在同一行内。
// escapeMarkdown 为 true 时还会转义反斜杠和竖线，避免破坏 Markdown 表格结构。
func escapeCell(value string, escapeMarkdown bool) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch {
		case r == '\\' && escapeMarkdown:
			b.WriteString(`\\`)
		case r == '|' && escapeMarkdown:
			b.WriteString(`\|`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\u{%x}`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func displayWidth(value string) int {
	return runewidth.StringWidth(value)
}

// renderTable 渲染对齐的 ASCII 网格表格。无行集时返回空字符串。
func renderTable(result *db.Result) string {
	if !result.HasRowSet() {
		return ""
	}

	columnCount := len(result.Columns)
	headers := make([]string, columnCount)
	widths := make([]int, columnCount)
	for i, name := range result.Columns {
		headers[i] = escapeCell(name, false)
		widths[i] = displayWidth(headers[i])
	}

	rows := make([][]string, len(result.Rows))
	for rowIndex := range result.Rows {
		cells := make([]string, columnCount)
		for columnIndex := 0; columnIndex < columnCount; columnIndex++ {
			text := formatCell(result.Cell(rowIndex, columnIndex), false)
			cells[columnIndex] = text
			if width := displayWidth(text); width > widths[columnIndex] {
				widths[columnIndex] = width
			}
		}
		rows[rowIndex] = cells
	}

	var border strings.Builder
	border.WriteByte('+')
	for _, width := range widths {
		border.WriteString(strings.Repeat("-", width+2))
		border.WriteByte('+')
	}
	border.WriteByte('\n')
	borderText := border.String()

	var out strings.Builder
	out.WriteString(borderText)
	writeTableRow(&out, headers, widths)
	out.WriteString(borderText)
	for _, row := range rows {
		writeTableRow(&out, row, widths)
	}
	out.WriteString(borderText)
	return out.String()
}

// formatCell 把单元格转换为表格或 Markdown 中单行显示文本。escapeMarkdown
// 为 true 时额外转义反斜杠和竖线；全屏查看器的表格布局也复用该规则。
func formatCell(cell db.Value, escapeMarkdown bool) string {
	switch cell.Kind {
	case db.KindNull:
		return "NULL"
	case db.KindBinary:
		return fmt.Sprintf("<%d bytes>", len(cell.Bytes))
	default:
		return escapeCell(cell.Text, escapeMarkdown)
	}
}

func writeTableRow(out *strings.Builder, cells []string, widths []int) {
	out.WriteByte('|')
	for i, cell := range cells {
		padding := widths[i] - displayWidth(cell)
		if padding < 0 {
			padding = 0
		}
		out.WriteByte(' ')
		out.WriteString(cell)
		out.WriteString(strings.Repeat(" ", padding))
		out.WriteString(" |")
	}
	out.WriteByte('\n')
}

// writeDelimited 使用 encoding/csv 写出 CSV 或 TSV。NULL 写为空字段，二进制
// 值写成带 0x 前缀的小写十六进制字符串。
func writeDelimited(w io.Writer, result *db.Result, includeHeader bool, delimiter rune) error {
	if !result.HasRowSet() {
		return nil
	}

	writer := csv.NewWriter(w)
	writer.Comma = delimiter

	if includeHeader {
		if err := writer.Write(result.Columns); err != nil {
			return err
		}
	}

	record := make([]string, len(result.Columns))
	for rowIndex := range result.Rows {
		for columnIndex := range result.Columns {
			cell := result.Cell(rowIndex, columnIndex)
			switch cell.Kind {
			case db.KindNull:
				record[columnIndex] = ""
			case db.KindBinary:
				record[columnIndex] = "0x" + hex.EncodeToString(cell.Bytes)
			default:
				record[columnIndex] = cell.Text
			}
		}
		if err := writer.Write(record); err != nil {
			return err
		}
	}

	writer.Flush()
	return writer.Error()
}

// uniqueColumnNames 为 JSON 对象生成不重复的键名：重复列的后续列追加
// _2、_3 等后缀。如果追加后的名称仍与已有列冲突，则继续递增后缀。
func uniqueColumnNames(columns []string) []string {
	used := make(map[string]struct{}, len(columns))
	names := make([]string, len(columns))
	for i, column := range columns {
		candidate := column
		if _, exists := used[candidate]; exists {
			for suffix := 2; ; suffix++ {
				candidate = fmt.Sprintf("%s_%d", column, suffix)
				if _, exists := used[candidate]; !exists {
					break
				}
			}
		}
		used[candidate] = struct{}{}
		names[i] = candidate
	}
	return names
}

const lowerHex = "0123456789abcdef"

// appendJSONString 按 JSON 规则转义字符串，保留 UTF-8 原文而不转义 HTML
// 字符。非法 UTF-8 字节按 U+FFFD 处理。
func appendJSONString(dst []byte, value string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(value); {
		b := value[i]
		if b < utf8.RuneSelf {
			switch b {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			default:
				if b < 0x20 {
					dst = append(dst, '\\', 'u', '0', '0', lowerHex[b>>4], lowerHex[b&0x0f])
				} else {
					dst = append(dst, b)
				}
			}
			i++
			continue
		}

		r, size := utf8.DecodeRuneInString(value[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			dst = append(dst, '\\', 'u', 'f', 'f', 'f', 'd')
		case r == '\u2028':
			dst = append(dst, '\\', 'u', '2', '0', '2', '8')
		case r == '\u2029':
			dst = append(dst, '\\', 'u', '2', '0', '2', '9')
		default:
			dst = append(dst, value[i:i+size]...)
		}
		i += size
	}
	dst = append(dst, '"')
	return dst
}

func appendJSONCell(dst []byte, cell db.Value) []byte {
	switch cell.Kind {
	case db.KindNull:
		return append(dst, "null"...)
	case db.KindBinary:
		dst = append(dst, `"0x`...)
		dst = hex.AppendEncode(dst, cell.Bytes)
		return append(dst, '"')
	default:
		return appendJSONString(dst, cell.Text)
	}
}

func appendJSONObject(dst []byte, columns []string, row []db.Value) []byte {
	dst = append(dst, '{')
	for i, column := range columns {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendJSONString(dst, column)
		dst = append(dst, ':')
		cell := db.NullValue()
		if i < len(row) {
			cell = row[i]
		}
		dst = appendJSONCell(dst, cell)
	}
	dst = append(dst, '}')
	return dst
}

// writeJSON 输出紧凑 JSON 数组；空行集输出 []，无行集不输出内容。
func writeJSON(w io.Writer, result *db.Result) error {
	if !result.HasRowSet() {
		return nil
	}
	columns := uniqueColumnNames(result.Columns)
	out := make([]byte, 0, 2+len(result.Rows)*32)
	out = append(out, '[')
	for rowIndex, row := range result.Rows {
		if rowIndex > 0 {
			out = append(out, ',')
		}
		out = appendJSONObject(out, columns, row)
	}
	out = append(out, ']', '\n')
	_, err := w.Write(out)
	return err
}

// writeJSONL 每行输出一个 JSON 对象；空行集不输出内容。
func writeJSONL(w io.Writer, result *db.Result) error {
	if !result.HasRowSet() {
		return nil
	}
	columns := uniqueColumnNames(result.Columns)
	var out bytes.Buffer
	for _, row := range result.Rows {
		out.Write(appendJSONObject(nil, columns, row))
		out.WriteByte('\n')
	}
	_, err := w.Write(out.Bytes())
	return err
}

// writeMarkdown 渲染 GitHub Flavored Markdown 表格。NULL 显示为 NULL，
// 二进制显示为 <N bytes>，并转义竖线、反斜杠和控制字符。
func writeMarkdown(w io.Writer, result *db.Result) error {
	if !result.HasRowSet() {
		return nil
	}

	var out strings.Builder
	headers := make([]string, len(result.Columns))
	for i, column := range result.Columns {
		headers[i] = escapeCell(column, true)
	}
	out.WriteString("| ")
	out.WriteString(strings.Join(headers, " | "))
	out.WriteString(" |\n| ")
	separators := make([]string, len(headers))
	for i := range separators {
		separators[i] = "---"
	}
	out.WriteString(strings.Join(separators, " | "))
	out.WriteString(" |\n")

	cells := make([]string, len(result.Columns))
	for rowIndex := range result.Rows {
		for columnIndex := range result.Columns {
			cells[columnIndex] = formatCell(result.Cell(rowIndex, columnIndex), true)
		}
		out.WriteString("| ")
		out.WriteString(strings.Join(cells, " | "))
		out.WriteString(" |\n")
	}

	_, err := io.WriteString(w, out.String())
	return err
}
