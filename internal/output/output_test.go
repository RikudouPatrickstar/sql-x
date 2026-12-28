package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"sql-x/internal/db"
)

func sampleResult() *db.Result {
	return &db.Result{
		Columns: []string{"id", "name", "data"},
		Rows: [][]db.Value{
			{db.TextValue("1"), db.TextValue("Alice"), db.BinaryValue([]byte{0xde, 0xad, 0xbe, 0xef})},
			{db.TextValue("2"), db.NullValue(), db.TextValue("line1\nline2")},
		},
	}
}

func TestNewPlan(t *testing.T) {
	t.Parallel()

	plan, err := NewPlan("", false, "", false, false)
	if err != nil {
		t.Fatalf("NewPlan() 返回错误：%v", err)
	}
	if plan.Format != FormatTable || plan.WriteToFile || plan.OutputPath != "" || !plan.IncludeHeader {
		t.Fatalf("默认输出计划不符合预期：%+v", plan)
	}

	plan, err = NewPlan("", false, "out.csv", true, false)
	if err != nil {
		t.Fatalf("NewPlan() 返回错误：%v", err)
	}
	if plan.Format != FormatCSV || !plan.WriteToFile || plan.OutputPath != "out.csv" || !plan.IncludeHeader {
		t.Fatalf("--output 默认 CSV 不符合预期：%+v", plan)
	}

	plan, err = NewPlan("", false, "-", true, true)
	if err != nil {
		t.Fatalf("NewPlan() 返回错误：%v", err)
	}
	if plan.Format != FormatCSV || plan.WriteToFile || !strings.EqualFold(string(plan.Format), "csv") || plan.IncludeHeader {
		t.Fatalf("--output - --no-header 不符合预期：%+v", plan)
	}

	plan, err = NewPlan("markdown", true, "report.md", true, false)
	if err != nil {
		t.Fatalf("NewPlan() 返回错误：%v", err)
	}
	if plan.Format != FormatMarkdown || !plan.WriteToFile || plan.OutputPath != "report.md" {
		t.Fatalf("显式格式输出文件不符合预期：%+v", plan)
	}

	for raw, want := range map[string]Format{
		"table":    FormatTable,
		"TABLE":    FormatTable,
		"csv":      FormatCSV,
		"tsv":      FormatTSV,
		"json":     FormatJSON,
		"jsonl":    FormatJSONL,
		"ndjson":   FormatJSONL,
		"markdown": FormatMarkdown,
		"insert":   FormatInsert,
		" INSERT ": FormatInsert,
	} {
		plan, err := NewPlan(raw, true, "", false, false)
		if err != nil {
			t.Errorf("NewPlan(%q) 返回错误：%v", raw, err)
			continue
		}
		if plan.Format != want {
			t.Errorf("NewPlan(%q) = %q，期望 %q", raw, plan.Format, want)
		}
	}

	if _, err := NewPlan("yaml", true, "", false, false); err == nil || !strings.Contains(err.Error(), "--format") {
		t.Fatalf("非法格式应报错并指明 --format，实际：%v", err)
	}

	for _, tt := range []struct {
		name      string
		format    string
		formatSet bool
		output    string
		outputSet bool
	}{
		{"默认表格", "", false, "", false},
		{"显式表格", "table", true, "", false},
		{"JSON", "json", true, "", false},
		{"JSONL", "jsonl", true, "", false},
		{"Markdown", "markdown", true, "", false},
		{"文件默认 CSV 之外的 TSV", "tsv", true, "", false},
	} {
		_, err := NewPlan(tt.format, tt.formatSet, tt.output, tt.outputSet, true)
		if tt.name == "文件默认 CSV 之外的 TSV" {
			if err != nil {
				t.Errorf("%s 应允许 --no-header：%v", tt.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "--no-header 只能与 CSV 或 TSV") {
			t.Errorf("%s 应拒绝 --no-header，实际：%v", tt.name, err)
		}
	}

	for _, raw := range []string{"csv", "tsv"} {
		plan, err := NewPlan(raw, true, "", false, true)
		if err != nil || plan.IncludeHeader {
			t.Errorf("%s 应支持 --no-header：plan=%+v err=%v", raw, plan, err)
		}
	}

	if _, err := NewPlan("csv", true, "  ", true, false); err == nil || !strings.Contains(err.Error(), "输出文件路径不能为空") {
		t.Fatalf("空输出路径应报错，实际：%v", err)
	}
}

func TestRenderTable(t *testing.T) {
	t.Parallel()

	got := renderTable(sampleResult())
	want := "" +
		"+----+-------+--------------+\n" +
		"| id | name  | data         |\n" +
		"+----+-------+--------------+\n" +
		"| 1  | Alice | <4 bytes>    |\n" +
		"| 2  | NULL  | line1\\nline2 |\n" +
		"+----+-------+--------------+\n"
	if got != want {
		t.Fatalf("表格输出不符合预期。\n实际：\n%s\n期望：\n%s", got, want)
	}
}

func TestRenderTableWideCharactersAndControlCharacters(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"名称", "value", "ctrl"},
		Rows: [][]db.Value{
			{db.TextValue("数据库"), db.TextValue("1"), db.TextValue("a\tb\x01")},
		},
	}
	got := renderTable(result)
	want := "" +
		"+--------+-------+-----------+\n" +
		"| 名称   | value | ctrl      |\n" +
		"+--------+-------+-----------+\n" +
		"| 数据库 | 1     | a\\tb\\u{1} |\n" +
		"+--------+-------+-----------+\n"
	if got != want {
		t.Fatalf("宽字符或控制字符表格输出不符合预期。\n实际：\n%s\n期望：\n%s", got, want)
	}
}

func TestRenderTableEmptyAndNoResultSet(t *testing.T) {
	t.Parallel()

	empty := &db.Result{Columns: []string{"a", "b"}}
	got := renderTable(empty)
	want := "+---+---+\n| a | b |\n+---+---+\n+---+---+\n"
	if got != want {
		t.Fatalf("空结果集表格输出不符合预期。\n实际：\n%s\n期望：\n%s", got, want)
	}

	noResult := &db.Result{RowsAffected: 3, HasRowsAffected: true}
	if got := renderTable(noResult); got != "" {
		t.Fatalf("无结果集语句不应渲染表格，实际：%q", got)
	}
}

func TestWriteDelimitedCSVAndTSV(t *testing.T) {
	t.Parallel()

	var csvOut bytes.Buffer
	if err := WriteResult(&csvOut, sampleResult(), Plan{Format: FormatCSV, IncludeHeader: true}); err != nil {
		t.Fatalf("写入 CSV 失败：%v", err)
	}
	wantCSV := "id,name,data\n1,Alice,0xdeadbeef\n2,,\"line1\nline2\"\n"
	if csvOut.String() != wantCSV {
		t.Fatalf("CSV 输出不符合预期。\n实际：%q\n期望：%q", csvOut.String(), wantCSV)
	}

	var noHeader bytes.Buffer
	if err := WriteResult(&noHeader, sampleResult(), Plan{Format: FormatCSV, IncludeHeader: false}); err != nil {
		t.Fatalf("写入无表头 CSV 失败：%v", err)
	}
	wantNoHeader := "1,Alice,0xdeadbeef\n2,,\"line1\nline2\"\n"
	if noHeader.String() != wantNoHeader {
		t.Fatalf("无表头 CSV 输出不符合预期：%q", noHeader.String())
	}

	tsvResult := &db.Result{
		Columns: []string{"id", "name", "data"},
		Rows: [][]db.Value{
			{db.TextValue("1"), db.NullValue(), db.BinaryValue([]byte{0xde, 0xad, 0xbe, 0xef})},
			{db.TextValue("2"), db.TextValue("a\tb"), db.TextValue("line1\nline2")},
		},
	}
	var tsvOut bytes.Buffer
	if err := WriteResult(&tsvOut, tsvResult, Plan{Format: FormatTSV, IncludeHeader: true}); err != nil {
		t.Fatalf("写入 TSV 失败：%v", err)
	}
	wantTSV := "id\tname\tdata\n1\t\t0xdeadbeef\n2\t\"a\tb\"\t\"line1\nline2\"\n"
	if tsvOut.String() != wantTSV {
		t.Fatalf("TSV 输出不符合预期。\n实际：%q\n期望：%q", tsvOut.String(), wantTSV)
	}

	// 空结果集保留表头；无结果集语句不输出任何内容。
	var emptyOut bytes.Buffer
	if err := WriteResult(&emptyOut, &db.Result{Columns: []string{"a", "b"}}, Plan{Format: FormatCSV, IncludeHeader: true}); err != nil {
		t.Fatal(err)
	}
	if emptyOut.String() != "a,b\n" {
		t.Fatalf("空结果集 CSV 只应输出表头，实际：%q", emptyOut.String())
	}

	var noResultOut bytes.Buffer
	if err := WriteResult(&noResultOut, &db.Result{HasRowsAffected: true, RowsAffected: 1}, Plan{Format: FormatCSV, IncludeHeader: true}); err != nil {
		t.Fatal(err)
	}
	if noResultOut.Len() != 0 {
		t.Fatalf("无结果集语句不应输出 CSV，实际：%q", noResultOut.String())
	}
}

func TestJSONAndJSONL(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"id", "id", "id", "name", "data"},
		Rows: [][]db.Value{
			{
				db.TextValue("1"),
				db.TextValue("a\"b\\c"),
				db.TextValue("<x>&"),
				db.NullValue(),
				db.BinaryValue([]byte{0xde, 0xad}),
			},
			{
				db.TextValue("张三"),
				db.TextValue("x"),
				db.TextValue("line1\nline2\x01"),
				db.TextValue("值"),
				db.NullValue(),
			},
		},
	}

	wantJSON := "[{\"id\":\"1\",\"id_2\":\"a\\\"b\\\\c\",\"id_3\":\"<x>&\",\"name\":null,\"data\":\"0xdead\"}," +
		"{\"id\":\"张三\",\"id_2\":\"x\",\"id_3\":\"line1\\nline2\\u0001\",\"name\":\"值\",\"data\":null}]\n"
	var jsonOut bytes.Buffer
	if err := WriteResult(&jsonOut, result, Plan{Format: FormatJSON, IncludeHeader: true}); err != nil {
		t.Fatalf("写入 JSON 失败：%v", err)
	}
	if jsonOut.String() != wantJSON {
		t.Fatalf("JSON 输出不符合预期。\n实际：%s\n期望：%s", jsonOut.String(), wantJSON)
	}
	if !json.Valid(jsonOut.Bytes()) {
		t.Fatalf("JSON 输出不是合法 JSON：%s", jsonOut.String())
	}

	wantJSONL := "{\"id\":\"1\",\"id_2\":\"a\\\"b\\\\c\",\"id_3\":\"<x>&\",\"name\":null,\"data\":\"0xdead\"}\n" +
		"{\"id\":\"张三\",\"id_2\":\"x\",\"id_3\":\"line1\\nline2\\u0001\",\"name\":\"值\",\"data\":null}\n"
	var jsonlOut bytes.Buffer
	if err := WriteResult(&jsonlOut, result, Plan{Format: FormatJSONL, IncludeHeader: true}); err != nil {
		t.Fatalf("写入 JSONL 失败：%v", err)
	}
	if jsonlOut.String() != wantJSONL {
		t.Fatalf("JSONL 输出不符合预期。\n实际：%s\n期望：%s", jsonlOut.String(), wantJSONL)
	}

	// 所有行都应是独立合法的 JSON 对象。
	for _, line := range strings.Split(strings.TrimSuffix(jsonlOut.String(), "\n"), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("JSONL 行不是合法 JSON：%s", line)
		}
	}
}

func TestJSONEmptyAndSpecialStrings(t *testing.T) {
	t.Parallel()

	empty := &db.Result{Columns: []string{"a", "b"}}
	var out bytes.Buffer
	if err := WriteResult(&out, empty, Plan{Format: FormatJSON}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "[]\n" {
		t.Fatalf("空结果集 JSON 应为 []，实际：%q", out.String())
	}

	out.Reset()
	if err := WriteResult(&out, empty, Plan{Format: FormatJSONL}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("空结果集 JSONL 不应有输出，实际：%q", out.String())
	}

	noResult := &db.Result{HasRowsAffected: true, RowsAffected: 1}
	out.Reset()
	if err := WriteResult(&out, noResult, Plan{Format: FormatJSON}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("无结果集语句不应输出 JSON，实际：%q", out.String())
	}

	special := &db.Result{
		Columns: []string{"value"},
		Rows: [][]db.Value{
			{db.TextValue("\b\f\r\t\u2028\u2029\xff")},
		},
	}
	out.Reset()
	if err := WriteResult(&out, special, Plan{Format: FormatJSON}); err != nil {
		t.Fatal(err)
	}
	want := "[{\"value\":\"\\b\\f\\r\\t\\u2028\\u2029\\ufffd\"}]\n"
	if out.String() != want {
		t.Fatalf("特殊字符 JSON 转义不符合预期：%q，期望 %q", out.String(), want)
	}
	if !json.Valid(out.Bytes()) {
		t.Fatalf("特殊字符 JSON 输出不合法：%s", out.String())
	}
}

func TestUniqueColumnNames(t *testing.T) {
	t.Parallel()

	got := uniqueColumnNames([]string{"id", "id", "name", "id_2", "id"})
	want := []string{"id", "id_2", "name", "id_2_2", "id_3"}
	if len(got) != len(want) {
		t.Fatalf("uniqueColumnNames() = %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("uniqueColumnNames() = %v，期望 %v", got, want)
		}
	}

	conflict := uniqueColumnNames([]string{"a", "a_2", "a", "a"})
	wantConflict := []string{"a", "a_2", "a_3", "a_4"}
	for i := range wantConflict {
		if conflict[i] != wantConflict[i] {
			t.Fatalf("遇到已有后缀名时应继续递增：实际 %v，期望 %v", conflict, wantConflict)
		}
	}
}

func TestMarkdown(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"名称", "备注|说明", "data"},
		Rows: [][]db.Value{
			{db.TextValue("a|b\\c"), db.NullValue(), db.BinaryValue([]byte{1, 2})},
			{db.TextValue("line1\nline2"), db.TextValue("x"), db.TextValue("value")},
		},
	}
	var out bytes.Buffer
	if err := WriteResult(&out, result, Plan{Format: FormatMarkdown}); err != nil {
		t.Fatal(err)
	}
	want := "| 名称 | 备注\\|说明 | data |\n" +
		"| --- | --- | --- |\n" +
		"| a\\|b\\\\c | NULL | <2 bytes> |\n" +
		"| line1\\nline2 | x | value |\n"
	if out.String() != want {
		t.Fatalf("Markdown 输出不符合预期。\n实际：\n%s\n期望：\n%s", out.String(), want)
	}

	out.Reset()
	if err := WriteResult(&out, &db.Result{Columns: []string{"a", "b"}}, Plan{Format: FormatMarkdown}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "| a | b |\n| --- | --- |\n" {
		t.Fatalf("空结果集 Markdown 应只保留表头，实际：%q", out.String())
	}

	out.Reset()
	if err := WriteResult(&out, &db.Result{}, Plan{Format: FormatMarkdown}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("无结果集语句不应输出 Markdown，实际：%q", out.String())
	}
}

func TestSummary(t *testing.T) {
	t.Parallel()

	cases := []struct {
		result *db.Result
		want   string
	}{
		{&db.Result{Columns: []string{"a"}, Rows: [][]db.Value{{db.TextValue("1")}}}, "返回 1 行"},
		{&db.Result{Columns: []string{"a"}}, "返回 0 行"},
		{&db.Result{RowsAffected: 3, HasRowsAffected: true}, "执行成功，影响 3 行"},
		{&db.Result{}, "执行成功"},
		{nil, "执行成功"},
	}
	for _, tt := range cases {
		if got := tt.result.Summary(); got != tt.want {
			t.Errorf("Summary() = %q，期望 %q", got, tt.want)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("写入失败")
}

func TestWriteErrorsAreReturned(t *testing.T) {
	t.Parallel()

	result := sampleResult()
	for _, format := range []Format{FormatTable, FormatCSV, FormatTSV, FormatJSON, FormatJSONL, FormatMarkdown, FormatInsert} {
		plan := Plan{Format: format, IncludeHeader: true}
		if format == FormatInsert {
			plan.Dialect = "postgres"
			plan.InsertTable = "users"
			plan.InsertBatch = 1
		}
		err := WriteResult(failingWriter{}, result, plan)
		if err == nil || !strings.Contains(err.Error(), "写入失败") {
			t.Errorf("格式 %s 应返回写入错误，实际：%v", format, err)
		}
	}
}

func TestStreamWriterMatchesWriteResult(t *testing.T) {
	t.Parallel()

	results := []struct {
		name   string
		result *db.Result
	}{
		{"普通结果", sampleResult()},
		{"重复列名", &db.Result{
			Columns: []string{"id", "id", "id_2"},
			Rows:    [][]db.Value{{db.TextValue("1"), db.TextValue("2"), db.NullValue()}},
		}},
		{"零行结果集", &db.Result{Columns: []string{"id", "name"}}},
		{"带列类型", &db.Result{
			Columns:     []string{"id", "active", "name"},
			ColumnTypes: []string{"INTEGER", "BOOLEAN", "TEXT"},
			Rows:        [][]db.Value{{db.TextValue("1"), db.TextValue("true"), db.TextValue("Alice")}},
		}},
	}
	for _, tt := range results {
		for _, format := range []Format{FormatCSV, FormatTSV, FormatJSON, FormatJSONL, FormatMarkdown, FormatInsert} {
			if format == FormatInsert && tt.name == "重复列名" {
				continue
			}
			t.Run(tt.name+"_"+string(format), func(t *testing.T) {
				t.Parallel()
				for _, includeHeader := range []bool{true, false} {
					if !includeHeader && format != FormatCSV && format != FormatTSV {
						continue
					}
					plan := Plan{Format: format, IncludeHeader: includeHeader}
					if format == FormatInsert {
						plan.Dialect = "postgres"
						plan.InsertTable = "users"
						plan.InsertBatch = 1
					}
					var want bytes.Buffer
					if err := WriteResult(&want, tt.result, plan); err != nil {
						t.Fatalf("WriteResult() 返回错误：%v", err)
					}
					var got bytes.Buffer
					writer, err := NewStreamWriter(&got, plan)
					if err != nil {
						t.Fatalf("NewStreamWriter() 返回错误：%v", err)
					}
					stream := func() error {
						if !tt.result.HasRowSet() {
							return nil
						}
						if err := writer.Begin(tt.result.Columns, tt.result.ColumnTypes); err != nil {
							return err
						}
						for _, row := range tt.result.Rows {
							if err := writer.WriteRow(row); err != nil {
								return err
							}
						}
						return writer.End()
					}
					if err := stream(); err != nil {
						t.Fatalf("流式写入失败：%v", err)
					}
					if got.String() != want.String() {
						t.Fatalf("流式输出与 WriteResult 不一致：\ngot=%q\nwant=%q", got.String(), want.String())
					}
				}
			})
		}
	}
}

func TestStreamWriterFormats(t *testing.T) {
	t.Parallel()

	if SupportsStreaming(FormatTable) {
		t.Fatal("table 不应支持流式输出")
	}
	for _, format := range []Format{FormatCSV, FormatTSV, FormatJSON, FormatJSONL, FormatMarkdown, FormatInsert} {
		if !SupportsStreaming(format) {
			t.Errorf("%s 应支持流式输出", format)
		}
	}
	if _, err := NewStreamWriter(&bytes.Buffer{}, Plan{Format: FormatTable}); err == nil || !strings.Contains(err.Error(), "table") {
		t.Fatalf("table 应拒绝流式写入，实际：%v", err)
	}
	if _, err := NewStreamWriter(&bytes.Buffer{}, Plan{Format: Format("yaml")}); err == nil {
		t.Fatal("未知格式应返回错误")
	}
}

func TestNewPlanWithDefault(t *testing.T) {
	t.Parallel()

	plan, err := NewPlanWithDefault("", false, "", false, false, FormatCSV)
	if err != nil || plan.Format != FormatCSV {
		t.Fatalf("非终端默认应为 CSV：plan=%+v err=%v", plan, err)
	}
	plan, err = NewPlanWithDefault("", false, "", false, false, FormatTable)
	if err != nil || plan.Format != FormatTable {
		t.Fatalf("终端默认应为 table：plan=%+v err=%v", plan, err)
	}
	if _, err := NewPlanWithDefault("table", true, "out.txt", true, false, FormatTable); err == nil || !strings.Contains(err.Error(), "--output") {
		t.Fatalf("table 与 --output 组合应报错，实际：%v", err)
	}
	if _, err := NewPlanWithDefault("table", true, "-", true, false, FormatTable); err == nil || !strings.Contains(err.Error(), "--output") {
		t.Fatalf("table 与 --output - 组合应报错，实际：%v", err)
	}
}
