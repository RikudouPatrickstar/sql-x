// Package repl 实现交互式 SQL 输入会话：读取多行输入、识别以分号结束的完整
// 语句和少量元命令，并把完整语句交给回调执行。
package repl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"sql-x/internal/sqlscan"
)

const (
	// PrimaryPrompt 是缓冲为空时的主提示符。
	PrimaryPrompt = "sql-x> "
	// ContinuationPrompt 是多行语句尚未结束时的续行提示符。
	ContinuationPrompt = "...> "
)

// errInterrupt 表示输入阶段收到中断（终端中的 Ctrl+C），调用方需要清空当前
// 多行缓冲并回到主提示符。
var errInterrupt = errors.New("输入被中断")

// StatementHandler 处理一条已经以分号结束（或 EOF 时剩余）的原始 SQL 文本。
// 回调负责规范化、只读检查、执行和输出；回调返回后会话继续读取下一条语句。
type StatementHandler func(ctx context.Context, rawSQL string)

// Config 是创建交互会话所需的输入输出配置。
type Config struct {
	Stdin       io.Reader
	Stderr      io.Writer
	UseReadline bool
	HistoryFile string
	// Prompt 是缓冲为空时的主提示符；为空时使用 PrimaryPrompt。
	Prompt string
}

// Session 维护交互式输入循环和当前正在拼接的多行 SQL 缓冲。
type Session struct {
	stdin       io.Reader
	stderr      io.Writer
	useReadline bool
	historyFile string
	prompt      string

	// readerFactory 默认根据配置创建终端 readline 或普通 bufio 读取器；
	// 测试可以替换它来模拟中断、EOF 等输入事件。
	readerFactory func() (lineReader, error)
}

// NewSession 根据配置创建交互会话。
func NewSession(cfg Config) *Session {
	prompt := cfg.Prompt
	if prompt == "" {
		prompt = PrimaryPrompt
	}
	session := &Session{
		stdin:       cfg.Stdin,
		stderr:      cfg.Stderr,
		useReadline: cfg.UseReadline,
		historyFile: cfg.HistoryFile,
		prompt:      prompt,
	}
	session.readerFactory = session.defaultReader
	return session
}

// DefaultHistoryFile 返回默认的交互历史文件路径 ~/.sql-x_history；无法确定
// 用户主目录时返回空字符串，此时不保存历史。
func DefaultHistoryFile() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".sql-x_history")
}

// HelpText 返回交互模式下 \h、\?、.help 显示的帮助文本。
func HelpText() string {
	return `交互模式命令：
  \q, \quit, .quit, .exit   退出交互模式
  \h, \?, .help             显示本帮助

输入以分号结束一条 SQL 语句，支持多行输入。分号后仅有空白或注释时也视为
语句结束；未闭合的字符串、带引号或方括号标识符、dollar-quoted 字符串和块注释
会自动等待后续行。
主提示符会显示当前连接名或数据库名，例如 sql-x[local-postgres]>。
输入阶段按 Ctrl+C 清空当前已输入内容并回到主提示符，空行按 Ctrl+D 退出；
查询执行期间按 Ctrl+C 取消当前查询并返回提示符。
`
}

// Run 启动输入循环，直到用户退出、遇到 EOF 或输入出错。正常退出返回 nil。
// EOF 时如果缓冲中还有未以分号结束的内容，会先交给 handler 执行一次再退出。
func (s *Session) Run(ctx context.Context, handler StatementHandler) error {
	reader, err := s.readerFactory()
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()

	var buffer strings.Builder
	for {
		prompt := s.prompt
		if strings.TrimSpace(buffer.String()) != "" {
			prompt = ContinuationPrompt
		}

		line, err := reader.ReadLine(prompt)
		if err != nil {
			switch {
			case errors.Is(err, errInterrupt):
				// 输入阶段的 Ctrl+C 只清空当前多行缓冲，不退出会话。
				buffer.Reset()
				continue
			case errors.Is(err, io.EOF):
				if strings.TrimSpace(buffer.String()) != "" {
					handler(ctx, buffer.String())
				}
				return nil
			default:
				return err
			}
		}

		trimmed := strings.TrimSpace(line)
		if strings.TrimSpace(buffer.String()) == "" {
			if trimmed == "" {
				buffer.Reset()
				continue
			}
			handled, exit := handleMetaCommand(trimmed, s.stderr)
			if exit {
				return nil
			}
			if handled {
				continue
			}
		}

		if buffer.Len() > 0 {
			buffer.WriteByte('\n')
		}
		buffer.WriteString(line)

		if sqlscan.IsComplete(buffer.String()) {
			statement := buffer.String()
			buffer.Reset()
			handler(ctx, statement)
		}
	}
}

// handleMetaCommand 识别缓冲为空时输入的整行元命令。handled 表示该行已被
// 当作元命令处理，exit 表示需要结束会话。
func handleMetaCommand(trimmed string, stderr io.Writer) (handled bool, exit bool) {
	switch strings.ToLower(trimmed) {
	case `\q`, `\quit`, `.quit`, `.exit`:
		return true, true
	case `\h`, `\?`, `.help`:
		fmt.Fprint(stderr, HelpText())
		return true, false
	}

	if strings.HasPrefix(trimmed, `\`) || strings.HasPrefix(trimmed, ".") {
		fmt.Fprintf(stderr, "错误：未知命令 %s\n", trimmed)
		return true, false
	}
	return false, false
}
