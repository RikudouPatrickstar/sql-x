package pager

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-runewidth"

	"sql-x/internal/db"
)

type sliceSource struct {
	columns     []string
	columnTypes []string
	rows        [][]db.Value
	index       int
	mu          sync.Mutex
	closed      bool
}

func newSliceSource(columns []string, rows [][]db.Value) *sliceSource {
	return &sliceSource{columns: columns, rows: rows}
}

func (s *sliceSource) Columns() []string {
	return s.columns
}

func (s *sliceSource) ColumnTypes() []string {
	return s.columnTypes
}

func (s *sliceSource) Next() ([]db.Value, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index >= len(s.rows) {
		return nil, false, nil
	}
	row := s.rows[s.index]
	s.index++
	return row, true, nil
}

func (s *sliceSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *sliceSource) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// blockingSource 在采样行读完后阻塞，直到 Cancel 被调用，用于验证提前退出
// 能解除数据源阻塞并等待读取协程结束。
type blockingSource struct {
	columns  []string
	sample   [][]db.Value
	block    chan struct{}
	canceled bool
	mu       sync.Mutex
	closed   bool
}

func newBlockingSource(columns []string, sample [][]db.Value) *blockingSource {
	return &blockingSource{
		columns: columns,
		sample:  sample,
		block:   make(chan struct{}),
	}
}

func (s *blockingSource) Columns() []string {
	return s.columns
}

func (s *blockingSource) Next() ([]db.Value, bool, error) {
	s.mu.Lock()
	if len(s.sample) > 0 {
		row := s.sample[0]
		s.sample = s.sample[1:]
		s.mu.Unlock()
		return row, true, nil
	}
	s.mu.Unlock()
	<-s.block
	return nil, false, context.Canceled
}

func (s *blockingSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *blockingSource) cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.canceled {
		s.canceled = true
		close(s.block)
	}
}

func (s *blockingSource) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

type frameCapture struct {
	mu    sync.Mutex
	lines []string
}

func newFrameCapture(sim tcell.SimulationScreen) (*frameCapture, func()) {
	capture := &frameCapture{}
	return capture, func() {
		cells, width, height := sim.GetContents()
		lines := make([]string, height)
		for y := 0; y < height; y++ {
			var builder strings.Builder
			for x := 0; x < width; x++ {
				cell := cells[y*width+x]
				if len(cell.Runes) == 0 {
					builder.WriteByte(' ')
					continue
				}
				// 模拟屏幕的物理内容不会清理宽字符占用的第二格，按显示宽度跳过
				// 尾格，避免把上一帧残留的字符拼进当前行。
				width := 1
				for i, r := range cell.Runes {
					builder.WriteRune(r)
					if i == 0 {
						if w := runewidth.RuneWidth(r); w > width {
							width = w
						}
					}
				}
				x += width - 1
			}
			lines[y] = strings.TrimRight(builder.String(), " ")
		}
		capture.mu.Lock()
		capture.lines = lines
		capture.mu.Unlock()
	}
}

func (c *frameCapture) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

func waitForFrame(t *testing.T, capture *frameCapture, description string, predicate func([]string) bool) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		lines := capture.snapshot()
		if predicate(lines) {
			return lines
		}
		time.Sleep(5 * time.Millisecond)
	}
	lines := capture.snapshot()
	t.Fatalf("等待画面条件超时：%s\n当前画面：\n%s", description, strings.Join(lines, "\n"))
	return nil
}

func startPager(t *testing.T, sim tcell.SimulationScreen, cfg Config) (<-chan struct {
	outcome Outcome
	err     error
}, *frameCapture) {
	t.Helper()
	capture, onFrame := newFrameCapture(sim)
	cfg.Screen = sim
	cfg.onFrame = onFrame
	resultCh := make(chan struct {
		outcome Outcome
		err     error
	}, 1)
	go func() {
		outcome, err := Run(cfg)
		resultCh <- struct {
			outcome Outcome
			err     error
		}{outcome: outcome, err: err}
	}()
	return resultCh, capture
}

func waitPager(t *testing.T, ch <-chan struct {
	outcome Outcome
	err     error
}) (Outcome, error) {
	t.Helper()
	select {
	case result := <-ch:
		return result.outcome, result.err
	case <-time.After(5 * time.Second):
		t.Fatal("等待查看器退出超时")
		return Outcome{}, nil
	}
}

func newSimulationScreen(t *testing.T, width, height int) tcell.SimulationScreen {
	t.Helper()
	sim := tcell.NewSimulationScreen("UTF-8")
	if err := sim.Init(); err != nil {
		t.Fatalf("初始化模拟屏幕失败：%v", err)
	}
	sim.SetSize(width, height)
	return sim
}

func keyPositions(line string) []int {
	var positions []int
	for i, r := range line {
		if r == '|' || r == '+' {
			positions = append(positions, i)
		}
	}
	return positions
}

func sameInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRunTableEndLoadsAllAndKeepsHeaderFixed(t *testing.T) {
	t.Parallel()

	rows := make([][]db.Value, 150)
	for i := range rows {
		rows[i] = []db.Value{db.TextValue(string(rune('0' + i%10))), db.TextValue("name-" + strings.Repeat("x", i%5))}
	}
	source := newSliceSource([]string{"id", "name"}, rows)
	sim := newSimulationScreen(t, 60, 12)
	resultCh, capture := startPager(t, sim, Config{
		Source:      source,
		sampleLimit: 20,
	})

	waitForFrame(t, capture, "至少 行和固定表头", func(lines []string) bool {
		if len(lines) < 3 {
			return false
		}
		return strings.Contains(lines[1], "| id") && strings.Contains(lines[len(lines)-1], "至少")
	})
	sim.InjectKey(tcell.KeyEnd, 0, tcell.ModNone)
	lines := waitForFrame(t, capture, "读完全部结果", func(lines []string) bool {
		return len(lines) > 0 && strings.Contains(lines[len(lines)-1], "共 150 行")
	})

	if !strings.Contains(lines[1], "| id | name") || !strings.Contains(lines[2], "+----+") {
		t.Fatalf("滚动到底后表头应固定在顶部：\n%s", strings.Join(lines, "\n"))
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "name-") {
		t.Fatalf("底部画面应显示最后的行：\n%s", joined)
	}
	if len(lines) < 6 || strings.TrimSpace(lines[len(lines)-2]) != strings.TrimSpace(lines[0]) {
		t.Fatalf("滚动到末尾后最后一行下方应显示与顶边框对齐的底边框：\n%s", joined)
	}
	// 表头行与任意数据行的竖线位置必须完全一致。
	headerBars := keyPositions(lines[1])
	if len(headerBars) == 0 {
		t.Fatalf("表头缺少边框：%q", lines[1])
	}
	for _, line := range lines[3 : len(lines)-1] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !sameInts(headerBars, keyPositions(line)) {
			t.Fatalf("表头与数据错位：\nheader=%q\nrow=%q", lines[1], line)
		}
	}

	sim.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	outcome, err := waitPager(t, resultCh)
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if !outcome.Completed || outcome.Loaded != 150 || outcome.Error != nil {
		t.Fatalf("退出结果不符合预期：%+v", outcome)
	}
	if !source.isClosed() {
		t.Fatal("退出后应关闭数据源")
	}
}

func TestRunTableHorizontalScrollKeepsHeaderAligned(t *testing.T) {
	t.Parallel()

	rows := [][]db.Value{{
		db.TextValue("value-1"), db.TextValue("value-2"), db.TextValue("value-3"),
		db.TextValue("value-4"), db.TextValue("value-5"), db.TextValue("value-6"),
	}}
	source := newSliceSource([]string{"c1", "c2", "c3", "c4", "c5", "c6"}, rows)
	sim := newSimulationScreen(t, 24, 8)
	resultCh, capture := startPager(t, sim, Config{
		Source: source,
	})

	initial := waitForFrame(t, capture, "首屏表格", func(lines []string) bool {
		return len(lines) > 3 && strings.Contains(lines[1], "| c1")
	})
	if strings.Contains(initial[1], "c6") {
		t.Fatalf("窄终端首屏不应显示全部列：%q", initial[1])
	}
	headerBars := keyPositions(initial[1])
	for _, line := range initial[3 : len(initial)-1] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !sameInts(headerBars, keyPositions(line)) {
			t.Fatalf("横向滚动前表头数据错位：\nheader=%q\nrow=%q", initial[1], line)
		}
	}

	sim.InjectKey(tcell.KeyRight, 0, tcell.ModNone)
	scrolled := waitForFrame(t, capture, "向右滚动一列", func(lines []string) bool {
		return len(lines) > 3 && strings.Contains(lines[1], "| c2") && !strings.Contains(lines[1], "| c1")
	})
	scrolledBars := keyPositions(scrolled[1])
	for _, line := range scrolled[3 : len(scrolled)-1] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !sameInts(scrolledBars, keyPositions(line)) {
			t.Fatalf("横向滚动后表头数据错位：\nheader=%q\nrow=%q", scrolled[1], line)
		}
	}

	// 向左滚动回到起点。
	sim.InjectKey(tcell.KeyLeft, 0, tcell.ModNone)
	waitForFrame(t, capture, "向左滚动回第一列", func(lines []string) bool {
		return strings.Contains(lines[1], "| c1")
	})
	sim.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	outcome, err := waitPager(t, resultCh)
	if err != nil || !outcome.Completed || outcome.Loaded != 1 {
		t.Fatalf("退出结果不符合预期：outcome=%+v err=%v", outcome, err)
	}
}

func TestRunSmallResultReturnsDirectWithoutFullScreen(t *testing.T) {
	t.Parallel()

	rows := [][]db.Value{
		{db.TextValue("1"), db.TextValue("Alice")},
		{db.TextValue("2"), db.TextValue("Bob")},
	}
	source := newSliceSource([]string{"id", "name"}, rows)
	sim := newSimulationScreen(t, 80, 24)
	defer sim.Fini()
	frameDrawn := false
	outcome, err := Run(Config{
		Source:  source,
		Screen:  sim,
		onFrame: func() { frameDrawn = true },
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if !outcome.Completed || outcome.Error != nil || outcome.Loaded != 2 {
		t.Fatalf("小结果应正常读完：%+v", outcome)
	}
	if outcome.Direct == nil {
		t.Fatal("能完整显示的小结果应返回 Direct 结果")
	}
	if got := strings.Join(outcome.Direct.Columns, ","); got != "id,name" {
		t.Fatalf("Direct 列 = %q，期望 id,name", got)
	}
	if len(outcome.Direct.Rows) != 2 || outcome.Direct.Rows[1][1].Text != "Bob" {
		t.Fatalf("Direct 行不符合预期：%+v", outcome.Direct.Rows)
	}
	if frameDrawn {
		t.Fatal("小结果直接输出时不应绘制全屏画面")
	}
	if !source.isClosed() {
		t.Fatal("直接输出后应关闭数据源")
	}
}

type failingInitScreen struct {
	tcell.Screen
	err error
}

func (s *failingInitScreen) Init() error {
	return s.err
}

type errorAfterSource struct {
	columns []string
	rows    [][]db.Value
	index   int
	err     error
	mu      sync.Mutex
	closed  bool
}

func (s *errorAfterSource) Columns() []string { return s.columns }

func (s *errorAfterSource) Next() ([]db.Value, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.index >= len(s.rows) {
		return nil, false, s.err
	}
	row := s.rows[s.index]
	s.index++
	return row, true, nil
}

func (s *errorAfterSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *errorAfterSource) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func TestRunScreenInitFailureFallbackKeepsAllRows(t *testing.T) {
	t.Parallel()

	rows := make([][]db.Value, 200)
	for i := range rows {
		rows[i] = []db.Value{db.TextValue(string(rune('0' + i%10))), db.TextValue("row")}
	}
	source := newSliceSource([]string{"id", "name"}, rows)
	source.columnTypes = []string{"INTEGER", "TEXT"}

	outcome, err := Run(Config{
		Source: source,
		newScreen: func() (tcell.Screen, error) {
			return nil, errors.New("无法创建屏幕")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "初始化全屏查看器失败") {
		t.Fatalf("屏幕创建失败应返回初始化错误：%v", err)
	}
	if outcome.Fallback == nil {
		t.Fatal("屏幕初始化失败应返回回退结果")
	}
	if len(outcome.Fallback.Rows) != 200 || outcome.Loaded != 200 || !outcome.Completed || outcome.Error != nil {
		t.Fatalf("回退结果应包含全部 200 行：%+v", outcome)
	}
	if got := strings.Join(outcome.Fallback.Columns, ","); got != "id,name" {
		t.Fatalf("回退列 = %q", got)
	}
	if got := strings.Join(outcome.Fallback.ColumnTypes, ","); got != "INTEGER,TEXT" {
		t.Fatalf("回退列类型 = %q", got)
	}
	if outcome.Fallback.Rows[199][1].Text != "row" {
		t.Fatalf("回退结果缺少最后一行：%+v", outcome.Fallback.Rows[199])
	}
	if !source.isClosed() {
		t.Fatal("回退后应关闭数据源")
	}
}

func TestRunScreenInitFailureAfterScreenCreationKeepsAllRows(t *testing.T) {
	t.Parallel()

	rows := make([][]db.Value, 150)
	for i := range rows {
		rows[i] = []db.Value{db.TextValue("v")}
	}
	source := newSliceSource([]string{"c"}, rows)
	outcome, err := Run(Config{
		Source: source,
		newScreen: func() (tcell.Screen, error) {
			return &failingInitScreen{
				Screen: tcell.NewSimulationScreen("UTF-8"),
				err:    errors.New("终端不可用"),
			}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "初始化全屏查看器失败") {
		t.Fatalf("屏幕初始化失败应返回错误：%v", err)
	}
	if outcome.Fallback == nil || len(outcome.Fallback.Rows) != 150 || !outcome.Completed {
		t.Fatalf("屏幕 Init 失败后回退结果不完整：%+v", outcome)
	}
	if !source.isClosed() {
		t.Fatal("屏幕 Init 失败后应关闭数据源")
	}
}

func TestRunScreenInitFailurePreservesSampleReadError(t *testing.T) {
	t.Parallel()

	sampleErr := errors.New("读取采样行失败")
	source := &errorAfterSource{
		columns: []string{"id"},
		rows: [][]db.Value{
			{db.TextValue("1")},
			{db.TextValue("2")},
			{db.TextValue("3")},
		},
		err: sampleErr,
	}
	outcome, err := Run(Config{
		Source: source,
		newScreen: func() (tcell.Screen, error) {
			return nil, errors.New("无法创建屏幕")
		},
	})
	if err == nil {
		t.Fatal("屏幕初始化失败应返回错误")
	}
	if outcome.Fallback == nil || len(outcome.Fallback.Rows) != 3 || outcome.Loaded != 3 {
		t.Fatalf("采样错误前的行应保留：%+v", outcome)
	}
	if outcome.Completed || !errors.Is(outcome.Error, sampleErr) {
		t.Fatalf("采样读取错误应保持原语义：%+v", outcome)
	}
	if !source.isClosed() {
		t.Fatal("回退后应关闭数据源")
	}
}

func TestRunEarlyQuitCancelsAndWaitsLoader(t *testing.T) {
	t.Parallel()

	source := newBlockingSource(
		[]string{"id"},
		[][]db.Value{{db.TextValue("1")}, {db.TextValue("2")}},
	)
	sim := newSimulationScreen(t, 40, 10)
	resultCh, capture := startPager(t, sim, Config{
		Source:      source,
		Cancel:      source.cancel,
		sampleLimit: 2,
	})
	waitForFrame(t, capture, "采样行已显示且加载被阻塞", func(lines []string) bool {
		return strings.Contains(strings.Join(lines, "\n"), "至少 2 行（加载中）")
	})
	sim.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	outcome, err := waitPager(t, resultCh)
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if outcome.Completed || outcome.Error != nil || outcome.Loaded != 2 {
		t.Fatalf("提前退出结果不符合预期：%+v", outcome)
	}
	if !source.isClosed() {
		t.Fatal("提前退出后应关闭数据源")
	}
}
