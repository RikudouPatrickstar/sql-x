package output

import (
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/mattn/go-runewidth"

	"sql-x/internal/db"
)

// DefaultMaxColumnWidth 是交互式全屏查看器中表格每列允许的最大显示宽度。
// 流式读取无法预知后续行有多宽，采样得到列宽后固定下来，超出宽度的单元格
// 截断并追加省略号。
const DefaultMaxColumnWidth = 60

// TableLayout 是固定下来的表格列布局。表头、每个数据行和横向滚动都使用同一份
// 布局，因此表头与数据始终对齐。
type TableLayout struct {
	Headers []string
	Widths  []int
}

// NewTableLayout 根据列名和采样行计算固定列宽。每列宽度取表头与前若干采样行
// 中截断后的最大显示宽度，且不超过 maxWidth。maxWidth 小于等于 0 时使用
// DefaultMaxColumnWidth。
func NewTableLayout(columns []string, sampleRows [][]db.Value, maxWidth int) *TableLayout {
	if maxWidth <= 0 {
		maxWidth = DefaultMaxColumnWidth
	}
	layout := &TableLayout{
		Headers: make([]string, len(columns)),
		Widths:  make([]int, len(columns)),
	}
	for i, name := range columns {
		text := truncateDisplay(escapeCell(name, false), maxWidth)
		layout.Headers[i] = text
		layout.Widths[i] = displayWidth(text)
		if layout.Widths[i] < 1 {
			// 至少保留 1 格宽度，避免采样时全空列让后续非空值完全不可见。
			layout.Widths[i] = 1
		}
	}
	for _, row := range sampleRows {
		for i := range columns {
			cell := db.NullValue()
			if i < len(row) {
				cell = row[i]
			}
			text := truncateDisplay(formatCell(cell, false), maxWidth)
			if width := displayWidth(text); width > layout.Widths[i] {
				layout.Widths[i] = width
			}
		}
	}
	return layout
}

// FormatRow 把一行值转换为已截断的表格单元格文本。截断宽度使用布局中的固定
// 列宽，保证后续行不会改变列位置。
func (l *TableLayout) FormatRow(row []db.Value) []string {
	cells := make([]string, len(l.Headers))
	for i := range l.Headers {
		cell := db.NullValue()
		if i < len(row) {
			cell = row[i]
		}
		cells[i] = truncateDisplay(formatCell(cell, false), l.Widths[i])
	}
	return cells
}

// truncateDisplay 按终端显示宽度截断文本，超宽时用省略号结尾。
func truncateDisplay(text string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if displayWidth(text) <= maxWidth {
		return text
	}
	if maxWidth == 1 {
		return "…"
	}
	return runewidth.Truncate(text, maxWidth, "…")
}

// ViewerFormatter 为交互式全屏查看器渲染行。表格格式输出固定单元格。其他格式
// 输出单行文本，由查看器按终端宽度软换行。原有 WriteResult 仍使用各自的完整
// 输出实现，不受查看器列宽限制影响。
type ViewerFormatter struct {
	format        Format
	includeHeader bool
	columns       []string
	jsonColumns   []string
	table         *TableLayout
	headerLines   []string
}

// NewViewerFormatter 创建查看器格式化器。table 格式使用 sampleRows 采样固定
// 列宽。其他格式忽略样本，仅根据列名生成固定表头。
func NewViewerFormatter(format Format, includeHeader bool, columns []string, sampleRows [][]db.Value) (*ViewerFormatter, error) {
	formatter := &ViewerFormatter{
		format:        format,
		includeHeader: includeHeader,
		columns:       append([]string(nil), columns...),
	}
	switch format {
	case FormatTable:
		formatter.table = NewTableLayout(columns, sampleRows, DefaultMaxColumnWidth)
	case FormatCSV:
		if includeHeader {
			formatter.headerLines = []string{delimitedRecord(columns, ',')}
		}
	case FormatTSV:
		if includeHeader {
			formatter.headerLines = []string{delimitedRecord(columns, '\t')}
		}
	case FormatMarkdown:
		headers := make([]string, len(columns))
		separators := make([]string, len(columns))
		for i, column := range columns {
			headers[i] = escapeCell(column, true)
			separators[i] = "---"
		}
		formatter.headerLines = []string{
			"| " + strings.Join(headers, " | ") + " |",
			"| " + strings.Join(separators, " | ") + " |",
		}
	case FormatJSON, FormatJSONL:
		formatter.jsonColumns = uniqueColumnNames(columns)
	default:
		return nil, fmt.Errorf("不支持的输出格式 %q", format)
	}
	return formatter, nil
}

// TableLayout 返回表格格式的固定布局，非表格格式返回 nil。
func (f *ViewerFormatter) TableLayout() *TableLayout {
	return f.table
}

// HeaderLines 返回非表格格式顶部固定显示的表头行。
func (f *ViewerFormatter) HeaderLines() []string {
	return append([]string(nil), f.headerLines...)
}

// FormatRow 把一行值渲染为查看器存储格式：表格返回单元格切片，其他格式返回
// 单元素切片（一行文本）。
func (f *ViewerFormatter) FormatRow(row []db.Value) []string {
	if f.table != nil {
		return f.table.FormatRow(row)
	}
	switch f.format {
	case FormatCSV, FormatTSV:
		delimiter := ','
		if f.format == FormatTSV {
			delimiter = '\t'
		}
		record := make([]string, len(f.columns))
		for i := range f.columns {
			cell := db.NullValue()
			if i < len(row) {
				cell = row[i]
			}
			switch cell.Kind {
			case db.KindNull:
				record[i] = ""
			case db.KindBinary:
				record[i] = "0x" + hex.EncodeToString(cell.Bytes)
			default:
				record[i] = cell.Text
			}
		}
		return []string{delimitedRecord(record, delimiter)}
	case FormatMarkdown:
		cells := make([]string, len(f.columns))
		for i := range f.columns {
			cell := db.NullValue()
			if i < len(row) {
				cell = row[i]
			}
			cells[i] = formatCell(cell, true)
		}
		return []string{"| " + strings.Join(cells, " | ") + " |"}
	case FormatJSON, FormatJSONL:
		return []string{string(appendJSONObject(nil, f.jsonColumns, row))}
	default:
		return nil
	}
}

// delimitedRecord 使用 encoding/csv 生成单条 CSV/TSV 记录文本（不含末尾换行）。
func delimitedRecord(record []string, delimiter rune) string {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	writer.Comma = delimiter
	_ = writer.Write(record)
	writer.Flush()
	return strings.TrimSuffix(buffer.String(), "\n")
}

// WrapDisplayWidth 按终端显示宽度把文本软换行。文本中已有的换行符保留为独立
// 行。空字符串返回一个空行。width 小于等于 0 时不换行。
func WrapDisplayWidth(text string, width int) []string {
	segments := strings.Split(text, "\n")
	if width <= 0 {
		return segments
	}
	lines := make([]string, 0, len(segments))
	for _, segment := range segments {
		lines = append(lines, wrapSegment(segment, width)...)
	}
	return lines
}

func wrapSegment(text string, width int) []string {
	if text == "" {
		return []string{""}
	}
	var (
		lines   []string
		current strings.Builder
		used    int
	)
	for _, r := range text {
		runeWidth := runewidth.RuneWidth(r)
		if runeWidth < 0 {
			runeWidth = 0
		}
		if used > 0 && used+runeWidth > width {
			lines = append(lines, current.String())
			current.Reset()
			used = 0
		}
		// 单个宽字符超过可用宽度时仍放入当前行，避免死循环或丢失内容。
		current.WriteRune(r)
		used += runeWidth
	}
	lines = append(lines, current.String())
	return lines
}
