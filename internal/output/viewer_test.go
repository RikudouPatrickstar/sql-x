package output

import (
	"strings"
	"testing"

	"sql-x/internal/db"
)

func TestNewTableLayoutTruncatesAtMaxWidth(t *testing.T) {
	t.Parallel()

	longChinese := strings.Repeat("宽", 40) // 显示宽度 80
	layout := NewTableLayout(
		[]string{"id", strings.Repeat("表头", 30)},
		[][]db.Value{
			{db.TextValue("1"), db.TextValue(longChinese)},
		},
		DefaultMaxColumnWidth,
	)
	if got := layout.Widths[0]; got != 2 {
		t.Fatalf("id 列宽 = %d，期望 2", got)
	}
	if layout.Widths[1] > DefaultMaxColumnWidth {
		t.Fatalf("超长列宽 = %d，不应超过 %d", layout.Widths[1], DefaultMaxColumnWidth)
	}
	if !strings.HasSuffix(layout.Headers[1], "…") {
		t.Fatalf("超宽表头应截断并加省略号：%q", layout.Headers[1])
	}
	if !strings.HasSuffix(layout.FormatRow([]db.Value{db.TextValue("1"), db.TextValue(longChinese)})[1], "…") {
		t.Fatal("超宽单元格应截断并加省略号")
	}
}

func TestTableLayoutFixedWidthsKeepHeaderAndDataAligned(t *testing.T) {
	t.Parallel()

	layout := NewTableLayout(
		[]string{"id", "name"},
		[][]db.Value{{db.TextValue("1"), db.TextValue("abc")}},
		60,
	)
	row := layout.FormatRow([]db.Value{db.TextValue("123456"), db.TextValue("a-very-long-value")})
	if displayWidth(row[0]) != layout.Widths[0] || displayWidth(row[1]) != layout.Widths[1] {
		t.Fatalf("后续行应按固定列宽截断：widths=%v row=%q", layout.Widths, row)
	}
	if !strings.HasSuffix(row[0], "…") || !strings.HasSuffix(row[1], "…") {
		t.Fatalf("截断文本不符合预期：%q", row)
	}
}
