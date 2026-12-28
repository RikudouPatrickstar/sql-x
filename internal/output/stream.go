package output

import (
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"sql-x/internal/db"
)

// StreamWriter 按行写出查询结果，避免把整个结果集保存在内存中。
// Begin 接收列名和与列名对齐的大写数据库类型名，WriteRow 每次写入一行，
// End 完成格式收尾。没有行集的语句不会调用这些方法。
type StreamWriter interface {
	Begin(columns []string, columnTypes []string) error
	WriteRow(row []db.Value) error
	End() error
}

// SupportsStreaming 报告输出格式是否支持流式写入。
func SupportsStreaming(format Format) bool {
	return format != FormatTable
}

// NewStreamWriter 为流式格式创建写入器。table 需要完整的列宽计算，不支持流式写入。
func NewStreamWriter(w io.Writer, plan Plan) (StreamWriter, error) {
	switch plan.Format {
	case FormatCSV:
		return newDelimitedStreamWriter(w, plan, ','), nil
	case FormatTSV:
		return newDelimitedStreamWriter(w, plan, '\t'), nil
	case FormatJSON:
		return &jsonStreamWriter{w: w}, nil
	case FormatJSONL:
		return &jsonlStreamWriter{w: w}, nil
	case FormatMarkdown:
		return &markdownStreamWriter{w: w}, nil
	case FormatInsert:
		return newInsertStreamWriter(w, plan), nil
	case FormatTable:
		return nil, fmt.Errorf("table 格式需要完整结果，不支持流式输出")
	default:
		return nil, fmt.Errorf("不支持的输出格式 %q", plan.Format)
	}
}

func rowCell(row []db.Value, column int) db.Value {
	if column < 0 || column >= len(row) {
		return db.NullValue()
	}
	return row[column]
}

type delimitedStreamWriter struct {
	writer        *csv.Writer
	includeHeader bool
	record        []string
}

func newDelimitedStreamWriter(w io.Writer, plan Plan, delimiter rune) *delimitedStreamWriter {
	writer := csv.NewWriter(w)
	writer.Comma = delimiter
	return &delimitedStreamWriter{writer: writer, includeHeader: plan.IncludeHeader}
}

func (w *delimitedStreamWriter) Begin(columns []string, _ []string) error {
	w.record = make([]string, len(columns))
	if !w.includeHeader {
		return nil
	}
	return w.writer.Write(columns)
}

func (w *delimitedStreamWriter) WriteRow(row []db.Value) error {
	for i := range w.record {
		cell := rowCell(row, i)
		switch cell.Kind {
		case db.KindNull:
			w.record[i] = ""
		case db.KindBinary:
			w.record[i] = "0x" + hex.EncodeToString(cell.Bytes)
		default:
			w.record[i] = cell.Text
		}
	}
	return w.writer.Write(w.record)
}

func (w *delimitedStreamWriter) End() error {
	w.writer.Flush()
	return w.writer.Error()
}

type jsonStreamWriter struct {
	w       io.Writer
	columns []string
	first   bool
	buf     []byte
}

func (w *jsonStreamWriter) Begin(columns []string, _ []string) error {
	w.columns = uniqueColumnNames(columns)
	w.first = true
	_, err := io.WriteString(w.w, "[")
	return err
}

func (w *jsonStreamWriter) WriteRow(row []db.Value) error {
	w.buf = w.buf[:0]
	if !w.first {
		w.buf = append(w.buf, ',')
	}
	w.buf = appendJSONObject(w.buf, w.columns, row)
	w.first = false
	_, err := w.w.Write(w.buf)
	return err
}

func (w *jsonStreamWriter) End() error {
	_, err := io.WriteString(w.w, "]\n")
	return err
}

type jsonlStreamWriter struct {
	w       io.Writer
	columns []string
	buf     []byte
}

func (w *jsonlStreamWriter) Begin(columns []string, _ []string) error {
	w.columns = uniqueColumnNames(columns)
	return nil
}

func (w *jsonlStreamWriter) WriteRow(row []db.Value) error {
	w.buf = w.buf[:0]
	w.buf = appendJSONObject(w.buf, w.columns, row)
	w.buf = append(w.buf, '\n')
	_, err := w.w.Write(w.buf)
	return err
}

func (w *jsonlStreamWriter) End() error {
	return nil
}

type markdownStreamWriter struct {
	w       io.Writer
	columns int
	cells   []string
	builder strings.Builder
}

func (w *markdownStreamWriter) Begin(columns []string, _ []string) error {
	w.columns = len(columns)
	w.cells = make([]string, len(columns))
	headers := make([]string, len(columns))
	for i, column := range columns {
		headers[i] = escapeCell(column, true)
	}
	separators := make([]string, len(headers))
	for i := range separators {
		separators[i] = "---"
	}
	var out strings.Builder
	out.WriteString("| ")
	out.WriteString(strings.Join(headers, " | "))
	out.WriteString(" |\n| ")
	out.WriteString(strings.Join(separators, " | "))
	out.WriteString(" |\n")
	_, err := io.WriteString(w.w, out.String())
	return err
}

func (w *markdownStreamWriter) WriteRow(row []db.Value) error {
	w.builder.Reset()
	w.builder.WriteString("| ")
	for i := range w.cells {
		w.cells[i] = formatCell(rowCell(row, i), true)
	}
	w.builder.WriteString(strings.Join(w.cells, " | "))
	w.builder.WriteString(" |\n")
	_, err := io.WriteString(w.w, w.builder.String())
	return err
}

func (w *markdownStreamWriter) End() error {
	return nil
}
