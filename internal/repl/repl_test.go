package repl

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

// collectStatements 运行非终端会话并返回收集到的语句和执行期间写入的 stderr。
func collectStatements(t *testing.T, input string) ([]string, string) {
	t.Helper()
	var stderr bytes.Buffer
	var statements []string
	session := NewSession(Config{
		Stdin:  strings.NewReader(input),
		Stderr: &stderr,
	})
	err := session.Run(context.Background(), func(_ context.Context, rawSQL string) {
		statements = append(statements, rawSQL)
	})
	if err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	return statements, stderr.String()
}

func TestSessionCollectsCompleteStatements(t *testing.T) {
	t.Parallel()

	input := "-- 前置注释\n" +
		"SELECT\n" +
		"  1;   -- 第一条\n" +
		"\n" +
		"SELECT ';' AS semi;\n" +
		"SELECT '\n" +
		";\n" +
		"' AS multi;\n"

	statements, stderr := collectStatements(t, input)
	if stderr != "" {
		t.Fatalf("正常输入不应写 stderr：%q", stderr)
	}
	if len(statements) != 3 {
		t.Fatalf("应收集到 3 条语句，实际 %d 条：%#v", len(statements), statements)
	}
	if statements[0] != "-- 前置注释\nSELECT\n  1;   -- 第一条" {
		t.Errorf("第一条语句不符合预期：%q", statements[0])
	}
	if statements[1] != "SELECT ';' AS semi;" {
		t.Errorf("第二条语句不符合预期：%q", statements[1])
	}
	if statements[2] != "SELECT '\n;\n' AS multi;" {
		t.Errorf("第三条多行语句不符合预期：%q", statements[2])
	}
}

func TestSessionEOFPendingStatement(t *testing.T) {
	t.Parallel()

	for _, input := range []string{"SELECT 1", "SELECT 1\n", "SELECT\n1"} {
		statements, stderr := collectStatements(t, input)
		if stderr != "" {
			t.Fatalf("输入 %q 不应写 stderr：%q", input, stderr)
		}
		if len(statements) != 1 || strings.TrimSpace(statements[0]) != strings.TrimSpace(input) {
			t.Fatalf("EOF 时应提交剩余内容：input=%q statements=%#v", input, statements)
		}
	}

	// 只有空白时 EOF 不提交语句。
	statements, _ := collectStatements(t, "  \n\t\n")
	if len(statements) != 0 {
		t.Fatalf("空白输入不应提交语句：%#v", statements)
	}
}

func TestSessionMetaHandlerCanExit(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	var statements []string
	var received []string
	session := NewSession(Config{
		Stdin:  strings.NewReader("SELECT 1;\n  \\quit  \nSELECT 2;\n"),
		Stderr: &stderr,
		MetaHandler: func(_ context.Context, line string) bool {
			received = append(received, line)
			return line == `\quit`
		},
	})
	if err := session.Run(context.Background(), func(_ context.Context, rawSQL string) {
		statements = append(statements, rawSQL)
	}); err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	if len(received) != 1 || received[0] != `\quit` {
		t.Fatalf("MetaHandler 应收到去掉首尾空白的整行命令：%#v", received)
	}
	if len(statements) != 1 || statements[0] != "SELECT 1;" {
		t.Fatalf("元命令返回退出后不应继续执行：%#v", statements)
	}
	if stderr.Len() != 0 {
		t.Fatalf("正常退出不应写 stderr：%q", stderr.String())
	}
}

func TestSessionMetaHandlerContinuesWhenNotExiting(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	var statements []string
	var received []string
	session := NewSession(Config{
		Stdin:  strings.NewReader("\\tables\n\\describe users\nSELECT 1;\n"),
		Stderr: &stderr,
		MetaHandler: func(_ context.Context, line string) bool {
			received = append(received, line)
			return false
		},
	})
	if err := session.Run(context.Background(), func(_ context.Context, rawSQL string) {
		statements = append(statements, rawSQL)
	}); err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	if len(received) != 2 || received[0] != `\tables` || received[1] != `\describe users` {
		t.Fatalf("元命令行应按顺序交给处理器：%#v", received)
	}
	if len(statements) != 1 || statements[0] != "SELECT 1;" {
		t.Fatalf("元命令行不应作为 SQL 提交：%#v", statements)
	}
}

func TestSessionMetaLineWithoutHandlerAndDotLineAreNotMetaCommands(t *testing.T) {
	t.Parallel()

	// 未注入处理器时反斜杠行只报告未知元命令，不作为 SQL 执行。
	statements, stderr := collectStatements(t, "\\tables\nSELECT 1;\n")
	if len(statements) != 1 || statements[0] != "SELECT 1;" {
		t.Fatalf("未处理的元命令行不应作为 SQL 提交：%#v", statements)
	}
	if !strings.Contains(stderr, "未知元命令") {
		t.Fatalf("未注入处理器时应报告未知元命令：%q", stderr)
	}

	// 点开头的行不是元命令，仍按普通 SQL 输入处理。
	statements, stderr = collectStatements(t, ".quit\nSELECT 1;\n")
	if stderr != "" {
		t.Fatalf("点开头行不应触发元命令错误：%q", stderr)
	}
	if len(statements) != 1 || statements[0] != ".quit\nSELECT 1;" {
		t.Fatalf(".quit 应进入 SQL 缓冲而不是作为元命令处理：%#v", statements)
	}
}

func TestSessionMetaCommandNotRecognizedInMultiLineBuffer(t *testing.T) {
	t.Parallel()

	statements, stderr := collectStatements(t, "SELECT 1\n\\q\n;\n")
	if stderr != "" {
		t.Fatalf("多行缓冲中的内容不应触发元命令：%q", stderr)
	}
	if len(statements) != 1 || statements[0] != "SELECT 1\n\\q\n;" {
		t.Fatalf("多行缓冲内容应作为同一条语句提交：%#v", statements)
	}
}

type scriptEvent struct {
	line string
	err  error
}

type scriptedReader struct {
	events  []scriptEvent
	prompts []string
	closed  bool
}

func (r *scriptedReader) ReadLine(prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	if len(r.events) == 0 {
		return "", io.EOF
	}
	event := r.events[0]
	r.events = r.events[1:]
	if event.err != nil {
		return "", event.err
	}
	return event.line, nil
}

func (r *scriptedReader) Close() error {
	r.closed = true
	return nil
}

func TestSessionInterruptClearsBufferAndContinues(t *testing.T) {
	t.Parallel()

	reader := &scriptedReader{events: []scriptEvent{
		{line: "SELECT"},
		{err: errInterrupt},
		{line: "SELECT 2;"},
		{err: errInterrupt},
		{line: "SELECT"},
		{line: "3;"},
	}}
	var stderr bytes.Buffer
	var statements []string
	session := NewSession(Config{Stderr: &stderr})
	session.readerFactory = func() (lineReader, error) { return reader, nil }

	err := session.Run(context.Background(), func(_ context.Context, rawSQL string) {
		statements = append(statements, rawSQL)
	})
	if err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	if !reader.closed {
		t.Fatal("会话结束时应关闭输入读取器")
	}
	if len(statements) != 2 || statements[0] != "SELECT 2;" || statements[1] != "SELECT\n3;" {
		t.Fatalf("中断后应清空缓冲并继续：%#v", statements)
	}
	if stderr.Len() != 0 {
		t.Fatalf("中断不应写 stderr：%q", stderr.String())
	}

	wantPrompts := []string{
		PrimaryPrompt,
		ContinuationPrompt,
		PrimaryPrompt,
		PrimaryPrompt,
		PrimaryPrompt,
		ContinuationPrompt,
		PrimaryPrompt,
	}
	if len(reader.prompts) != len(wantPrompts) {
		t.Fatalf("提示符序列长度不符合预期：%#v", reader.prompts)
	}
	for i := range wantPrompts {
		if reader.prompts[i] != wantPrompts[i] {
			t.Fatalf("第 %d 个提示符 = %q，期望 %q（完整：%#v）", i, reader.prompts[i], wantPrompts[i], reader.prompts)
		}
	}
}

func TestSessionUsesConfiguredPrimaryPrompt(t *testing.T) {
	t.Parallel()

	const customPrompt = "sql-x[local-postgres]> "
	reader := &scriptedReader{events: []scriptEvent{
		{line: "SELECT"},
		{err: errInterrupt},
		{line: "SELECT 1;"},
	}}
	var stderr bytes.Buffer
	var statements []string
	session := NewSession(Config{Stderr: &stderr, Prompt: customPrompt})
	session.readerFactory = func() (lineReader, error) { return reader, nil }

	if err := session.Run(context.Background(), func(_ context.Context, rawSQL string) {
		statements = append(statements, rawSQL)
	}); err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	if len(statements) != 1 || statements[0] != "SELECT 1;" {
		t.Fatalf("中断后应清空缓冲并继续：%#v", statements)
	}
	wantPrompts := []string{customPrompt, ContinuationPrompt, customPrompt, customPrompt}
	if len(reader.prompts) != len(wantPrompts) {
		t.Fatalf("提示符序列长度不符合预期：%#v", reader.prompts)
	}
	for i := range wantPrompts {
		if reader.prompts[i] != wantPrompts[i] {
			t.Fatalf("第 %d 个提示符 = %q，期望 %q", i, reader.prompts[i], wantPrompts[i])
		}
	}
}

func TestSessionSetPromptChangesNextPrompt(t *testing.T) {
	t.Parallel()

	reader := &scriptedReader{events: []scriptEvent{
		{line: `\use other`},
		{line: "SELECT 1;"},
	}}
	var stderr bytes.Buffer
	var session *Session
	session = NewSession(Config{
		Stderr: &stderr,
		Prompt: "sql-x[old]> ",
		MetaHandler: func(_ context.Context, line string) bool {
			if line == `\use other` {
				session.SetPrompt("sql-x[new]> ")
			}
			return false
		},
	})
	session.readerFactory = func() (lineReader, error) { return reader, nil }

	if err := session.Run(context.Background(), func(context.Context, string) {}); err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	wantPrompts := []string{"sql-x[old]> ", "sql-x[new]> ", "sql-x[new]> "}
	if len(reader.prompts) != len(wantPrompts) {
		t.Fatalf("提示符序列不符合预期：%#v", reader.prompts)
	}
	for i := range wantPrompts {
		if reader.prompts[i] != wantPrompts[i] {
			t.Fatalf("第 %d 个提示符 = %q，期望 %q", i, reader.prompts[i], wantPrompts[i])
		}
	}
}

func TestSessionEOFHandlerWithLongLine(t *testing.T) {
	t.Parallel()

	// 验证 bufio 后端在最后一行没有换行符时也能正确提交。
	statements, stderr := collectStatements(t, "SELECT '"+strings.Repeat("x", 4096)+"'")
	if stderr != "" {
		t.Fatalf("不应写 stderr：%q", stderr)
	}
	if len(statements) != 1 || !strings.HasPrefix(statements[0], "SELECT '") {
		t.Fatalf("超长 EOF 行处理不符合预期：%d 条", len(statements))
	}
}

func TestSessionUsesCustomIsComplete(t *testing.T) {
	t.Parallel()

	var statements []string
	session := NewSession(Config{
		Stdin:  strings.NewReader("SELECT 1\nSELECT 2;\n"),
		Stderr: io.Discard,
		IsComplete: func(raw string) bool {
			return strings.Contains(raw, "SELECT 1")
		},
	})
	if err := session.Run(context.Background(), func(_ context.Context, rawSQL string) {
		statements = append(statements, rawSQL)
	}); err != nil {
		t.Fatalf("Run() 返回错误：%v", err)
	}
	if len(statements) != 2 || statements[0] != "SELECT 1" || statements[1] != "SELECT 2;" {
		t.Fatalf("应使用注入的完整性判断：%#v", statements)
	}
}
