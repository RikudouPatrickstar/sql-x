package output

import (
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
