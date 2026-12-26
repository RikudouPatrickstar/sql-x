package repl

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ergochat/readline"
)

// lineReader 抽象逐行输入来源。ReadLine 返回 errInterrupt 表示输入中断，
// io.EOF 表示输入结束。
type lineReader interface {
	ReadLine(prompt string) (string, error)
	Close() error
}

// defaultReader 根据配置创建终端 readline 读取器或普通 bufio 读取器。
func (s *Session) defaultReader() (lineReader, error) {
	if !s.useReadline {
		return &bufioReader{reader: bufio.NewReader(s.stdin)}, nil
	}

	instance, err := readline.NewFromConfig(&readline.Config{
		Prompt:          PrimaryPrompt,
		HistoryFile:     s.historyFile,
		InterruptPrompt: "^C",
		EOFPrompt:       "^D",
		Stdin:           s.stdin,
		// 提示符、行编辑回显和错误信息都写到 stderr，stdout 留给查询结果，
		// 这样交互模式下重定向 stdout 时输出文件只包含查询结果。
		Stdout: s.stderr,
		Stderr: s.stderr,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化交互式输入失败：%w", err)
	}
	return &readlineReader{instance: instance}, nil
}

// readlineReader 使用 ergochat/readline 提供终端行编辑和历史记录。
type readlineReader struct {
	instance *readline.Instance
}

func (r *readlineReader) ReadLine(prompt string) (string, error) {
	r.instance.SetPrompt(prompt)
	line, err := r.instance.ReadLine()
	if errors.Is(err, readline.ErrInterrupt) {
		return "", errInterrupt
	}
	return line, err
}

func (r *readlineReader) Close() error {
	return r.instance.Close()
}

// bufioReader 用于非终端输入（例如通过管道或测试注入的字符串读取器），
// 不显示提示符也不记录历史。
type bufioReader struct {
	reader *bufio.Reader
}

func (r *bufioReader) ReadLine(_ string) (string, error) {
	line, err := r.reader.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && line != "" {
			return strings.TrimSuffix(line, "\r"), nil
		}
		return "", err
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return line, nil
}

func (r *bufioReader) Close() error {
	return nil
}
