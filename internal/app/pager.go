package app

import (
	"fmt"
	"io"
	"os"

	"github.com/mattn/go-isatty"

	"sql-x/internal/db"
	"sql-x/internal/pager"
)

// pagerMode 是交互会话的分页查看器开关模式。
type pagerMode string

const (
	pagerAuto pagerMode = "auto"
	pagerOn   pagerMode = "on"
	pagerOff  pagerMode = "off"
)

// stdoutIsTerminal 判断标准输出是否连接到交互式终端。测试注入的普通
// io.Writer 视为非终端，因此不会意外启动全屏查看器。
func stdoutIsTerminal(stdout io.Writer) bool {
	file, ok := stdout.(*os.File)
	if !ok {
		return false
	}
	fd := file.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

// pagerEnabled 判断当前会话是否应使用全屏查看器。auto 与 on 都要求标准输入
// 输出都是终端。off 始终禁用；--no-pager 只把启动时的初始模式设为 off。
func (s *interactiveSession) pagerEnabled() bool {
	if s.pagerMode == pagerOff {
		return false
	}
	return s.stdinTTY && s.stdoutTTY
}

// resultRowSource 把已经生成的内存结果包装为分页数据源，供元命令结果复用同一
// 全屏查看器。
type resultRowSource struct {
	columns []string
	rows    [][]db.Value
	index   int
}

func newResultRowSource(result *db.Result) *resultRowSource {
	rows := make([][]db.Value, len(result.Rows))
	copy(rows, result.Rows)
	return &resultRowSource{
		columns: append([]string(nil), result.Columns...),
		rows:    rows,
	}
}

func (s *resultRowSource) Columns() []string {
	return s.columns
}

func (s *resultRowSource) Next() ([]db.Value, bool, error) {
	if s.index >= len(s.rows) {
		return nil, false, nil
	}
	row := s.rows[s.index]
	s.index++
	return row, true, nil
}

func (s *resultRowSource) Close() error {
	return nil
}

// reportPagerOutcome 在查看器退出后输出状态摘要或数据源错误。SQL 查询错误沿用
// 驱动原始文本，不加额外前缀。
func reportPagerOutcome(outcome pager.Outcome, stderr io.Writer) {
	switch {
	case outcome.Error != nil:
		fmt.Fprintln(stderr, outcome.Error)
	case outcome.Completed:
		fmt.Fprintf(stderr, "返回 %d 行\n", outcome.Loaded)
	default:
		fmt.Fprintf(stderr, "已退出查看器，已读取 %d 行（结果未全部读取）\n", outcome.Loaded)
	}
}
