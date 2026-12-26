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

func TestViewerFormatterFormatsAllFormats(t *testing.T) {
	t.Parallel()

	columns := []string{"id", "name"}
	sample := [][]db.Value{{db.TextValue("1"), db.TextValue("Alice")}}
	row := []db.Value{db.TextValue("2"), db.TextValue("a,b")}

	cases := []struct {
		format        Format
		includeHeader bool
		wantHeader    []string
		wantRow       []string
	}{
		{
			format:        FormatTable,
			includeHeader: true,
			wantHeader:    []string{"id", "name"},
			wantRow:       []string{"2", "a,b"},
		},
		{
			format:        FormatCSV,
			includeHeader: true,
			wantHeader:    []string{"id,name"},
			wantRow:       []string{`2,"a,b"`},
		},
		{
			format:        FormatTSV,
			includeHeader: false,
			wantHeader:    nil,
			wantRow:       []string{"2\ta,b"},
		},
		{
			format:        FormatMarkdown,
			includeHeader: true,
			wantHeader:    []string{"| id | name |", "| --- | --- |"},
			wantRow:       []string{"| 2 | a,b |"},
		},
		{
			format:        FormatJSON,
			includeHeader: true,
			wantHeader:    nil,
			wantRow:       []string{`{"id":"2","name":"a,b"}`},
		},
	}
	for _, tt := range cases {
		formatter, err := NewViewerFormatter(tt.format, tt.includeHeader, columns, sample)
		if err != nil {
			t.Fatalf("NewViewerFormatter(%s) 失败：%v", tt.format, err)
		}
		if tt.format == FormatTable {
			layout := formatter.TableLayout()
			if layout == nil || strings.Join(layout.Headers, ",") != strings.Join(tt.wantHeader, ",") {
				t.Errorf("table 表头 = %v，期望 %q", layout, tt.wantHeader)
			}
		} else if got := formatter.HeaderLines(); strings.Join(got, "\n") != strings.Join(tt.wantHeader, "\n") {
			t.Errorf("%s 表头 = %q，期望 %q", tt.format, got, tt.wantHeader)
		}
		if got := formatter.FormatRow(row); strings.Join(got, "\n") != strings.Join(tt.wantRow, "\n") {
			t.Errorf("%s 行 = %q，期望 %q", tt.format, got, tt.wantRow)
		}
	}
	if _, err := NewViewerFormatter(Format("yaml"), true, columns, nil); err == nil {
		t.Fatal("未知格式应报错")
	}
}

func TestWrapDisplayWidth(t *testing.T) {
	t.Parallel()

	lines := WrapDisplayWidth("ab中文cd\n第二行", 6)
	want := []string{"ab中文", "cd", "第二行"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("WrapDisplayWidth() = %q，期望 %q", lines, want)
	}
	if got := WrapDisplayWidth("", 10); len(got) != 1 || got[0] != "" {
		t.Fatalf("空文本应返回一个空行：%q", got)
	}
}
