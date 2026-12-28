package repl

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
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

	// readline 以 0666 打开历史文件并在重写时用 0666 临时文件替换，这里在创建
	// 实例前后都收紧权限，确保新文件为 0600 且已有宽松权限文件被收紧。
	secureHistoryFile(s.historyFile)
	instance, err := readline.NewFromConfig(&readline.Config{
		Prompt:          s.prompt,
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
	secureHistoryFile(s.historyFile)
	return &readlineReader{instance: instance, historyFile: s.historyFile}, nil
}

// secureHistoryFile 尽力把历史文件权限收紧为 0600。文件不存在时先以 0600
// 预创建，已有文件直接 chmod；路径不可用或无权限时忽略错误，避免历史记录
// 问题导致交互会话无法启动。
func secureHistoryFile(path string) {
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		_ = file.Chmod(0o600)
		_ = file.Close()
		return
	}
	info, statErr := os.Stat(path)
	if statErr == nil && info.Mode().IsRegular() {
		_ = os.Chmod(path, 0o600)
	}
}

// readlineReader 使用 ergochat/readline 提供终端行编辑和历史记录。
type readlineReader struct {
	instance    *readline.Instance
	historyFile string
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
	err := r.instance.Close()
	secureHistoryFile(r.historyFile)
	return err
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
