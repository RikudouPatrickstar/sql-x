// Package repl 实现交互式 SQL 输入会话：读取多行输入、识别以分号结束的完整
// 语句和以反斜杠开头的元命令行，并分别交给回调执行。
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

// MetaHandler 处理缓冲区为空时以反斜杠开头的整行元命令。返回 true 表示结束
// 会话。具体命令语法由 meta 包解析，repl 只负责识别触发时机。
type MetaHandler func(ctx context.Context, line string) (exit bool)

// Config 是创建交互会话所需的输入输出配置。
type Config struct {
	Stdin       io.Reader
	Stderr      io.Writer
	UseReadline bool
	HistoryFile string
	// Prompt 是缓冲为空时的主提示符；为空时使用 PrimaryPrompt。
	Prompt string
	// MetaHandler 处理反斜杠开头的元命令行；为 nil 时反斜杠行只报告未知元命令。
	MetaHandler MetaHandler
	// IsComplete 判断输入缓冲是否构成完整 SQL。为 nil 时使用通用 SQL 扫描器。
	IsComplete func(string) bool
}

// Session 维护交互式输入循环和当前正在拼接的多行 SQL 缓冲。
type Session struct {
	stdin       io.Reader
	stderr      io.Writer
	useReadline bool
	historyFile string
	prompt      string
	metaHandler MetaHandler
	isComplete  func(string) bool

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
	isComplete := cfg.IsComplete
	if isComplete == nil {
		scanner, _ := sqlscan.NewScanner(sqlscan.DialectGeneric)
		isComplete = scanner.IsComplete
	}
	session := &Session{
		stdin:       cfg.Stdin,
		stderr:      cfg.Stderr,
		useReadline: cfg.UseReadline,
		historyFile: cfg.HistoryFile,
		prompt:      prompt,
		metaHandler: cfg.MetaHandler,
		isComplete:  isComplete,
	}
	session.readerFactory = session.defaultReader
	return session
}

// SetPrompt 更新缓冲区为空时的主提示符。元命令切换连接或数据库后由处理器
// 调用，下一次读取输入时生效。
func (s *Session) SetPrompt(prompt string) {
	if prompt != "" {
		s.prompt = prompt
	}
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
			if strings.HasPrefix(trimmed, `\`) {
				if s.metaHandler != nil {
					if s.metaHandler(ctx, trimmed) {
						return nil
					}
				} else {
					fmt.Fprintf(s.stderr, "错误：未知元命令 %s\n", trimmed)
				}
				continue
			}
		}

		if buffer.Len() > 0 {
			buffer.WriteByte('\n')
		}
		buffer.WriteString(line)

		if s.isComplete(buffer.String()) {
			statement := buffer.String()
			buffer.Reset()
			handler(ctx, statement)
		}
	}
}
