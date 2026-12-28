// Package pager 实现交互模式的纯 Go 全屏结果查看器。查看器使用备用屏幕、
// 固定表头和按需流式读取，支持纵向与按列横向滚动，并兼容 Windows 终端。
package pager

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"

	"sql-x/internal/db"
	"sql-x/internal/output"
)

const (
	defaultSampleLimit = 100
	defaultMemoryRows  = 1000
	tableHeaderHeight  = 3 // 顶边框 + 表头 + 分隔线
	tableStatusLines   = 1
	prefetchExtraRows  = 64
)

// Config 是全屏查看器的运行配置。
type Config struct {
	// Source 是需要查看的结果行来源。查看器接管其关闭操作。
	Source RowSource
	// Context 是父上下文，取消时查看器退出。可为 nil。
	Context context.Context
	// Cancel 用于取消底层查询，用户提前退出时调用以解除数据源阻塞。
	Cancel context.CancelFunc
	// Screen 允许测试注入已经 Init 的模拟屏幕，为 nil 时创建真实终端屏幕。
	Screen tcell.Screen
	// NewScreen 允许测试注入屏幕创建函数（可返回错误以覆盖初始化失败路径），
	// 为 nil 时使用 tcell.NewScreen。
	NewScreen func() (tcell.Screen, error)

	// 以下字段供包内测试调整，不影响生产行为。
	sampleLimit    int
	memoryRowLimit int
	onReady        func()
	onFrame        func()
}

// Outcome 描述查看器退出时的状态。
type Outcome struct {
	// Loaded 是已经读取并缓存的行数。
	Loaded int
	// Completed 表示数据源已正常读完（没有中途退出或错误）。
	Completed bool
	// Error 是数据源或内部存储返回的错误，用户主动取消读取时的取消错误不算。
	Error error
	// Interrupted 表示查看器因父上下文取消而退出。
	Interrupted bool
	// Direct 非空表示结果已完整读完且能在终端内完整显示，未进入全屏查看器，
	// 调用方应按普通表格直接写出该结果。
	Direct *db.Result
	// Fallback 非空表示全屏屏幕初始化失败，Run 已把采样行和游标剩余行合并为
	// 完整结果并关闭数据源，调用方应回退到普通表格输出该结果。
	Fallback *db.Result
}

type sampleResult struct {
	rows [][]db.Value
	done bool
	err  error
}

// Run 启动全屏查看器并阻塞到用户退出、读完并退出或父上下文取消。如果采样阶段
// 已经读完整个结果且能在终端内完整显示，则不进入全屏，返回带 Direct 的结果
// 供调用方按普通表格输出。
func Run(cfg Config) (Outcome, error) {
	if cfg.Source == nil {
		return Outcome{}, fmt.Errorf("分页查看器缺少数据源")
	}
	parentCtx := cfg.Context
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	columns := append([]string(nil), cfg.Source.Columns()...)
	limit := cfg.sampleLimit
	if limit <= 0 {
		limit = defaultSampleLimit
	}
	sample := readSample(cfg.Source, limit)
	if parentCtx.Err() != nil {
		cancelAndClose(cfg)
		return Outcome{Loaded: len(sample.rows), Interrupted: true}, nil
	}
	layout := output.NewTableLayout(columns, sample.rows, output.DefaultMaxColumnWidth)

	width, height := terminalDimensions(cfg)
	if sample.done && sample.err == nil {
		direct := &db.Result{Columns: columns, Rows: sample.rows}
		if fitsScreen(direct, width, height) {
			cancelAndClose(cfg)
			return Outcome{Loaded: len(sample.rows), Completed: true, Direct: direct}, nil
		}
	}

	screen := cfg.Screen
	if screen == nil {
		var err error
		if cfg.NewScreen != nil {
			screen, err = cfg.NewScreen()
		} else {
			screen, err = tcell.NewScreen()
		}
		if err != nil {
			return fallbackAfterInitFailure(cfg, sample, columns, fmt.Errorf("初始化全屏查看器失败：%w", err))
		}
		if err := screen.Init(); err != nil {
			return fallbackAfterInitFailure(cfg, sample, columns, fmt.Errorf("初始化全屏查看器失败：%w", err))
		}
	}
	defer screen.Fini()
	screen.HideCursor()

	events := make(chan tcell.Event, 64)
	quitEvents := make(chan struct{})
	go screen.ChannelEvents(events, quitEvents)

	updates := make(chan struct{}, 1)
	watchStop := make(chan struct{})
	var cancelCh chan struct{}
	if parentCtx.Done() != nil {
		cancelCh = make(chan struct{}, 1)
		go func() {
			select {
			case <-parentCtx.Done():
				select {
				case cancelCh <- struct{}{}:
				default:
				}
			case <-watchStop:
			}
		}()
	}

	viewer := &viewer{
		cfg:     cfg,
		screen:  screen,
		columns: columns,
		updates: updates,
	}
	viewer.width, viewer.height = screen.Size()
	if viewer.width <= 0 || viewer.height <= 0 {
		viewer.width, viewer.height = width, height
	}
	viewer.handleSample(sample, layout)
	if cfg.onReady != nil {
		cfg.onReady()
	}
	viewer.run(events, cancelCh)

	close(watchStop)
	close(quitEvents)

	// 先停止等待中的加载协程并取消底层查询，使阻塞在数据库 Next 上的读取返回，
	// 再关闭数据源，确保下一条交互语句不会和未关闭游标抢连接。
	if viewer.loader != nil {
		if viewer.loader.running {
			viewer.loader.stop()
		}
		if cfg.Cancel != nil {
			cfg.Cancel()
		}
		if viewer.loader.running {
			<-viewer.loader.finished
		}
	} else {
		cancelAndClose(cfg)
	}
	_ = cfg.Source.Close()

	outcome := Outcome{Interrupted: viewer.parentCanceled}
	if viewer.store != nil {
		outcome.Loaded = viewer.store.Len()
	}
	if viewer.loader != nil {
		done, err := viewer.loader.status()
		outcome.Completed = done && err == nil
		outcome.Error = err
	}
	if viewer.store != nil {
		viewer.store.Close()
	}
	return outcome, nil
}

// fallbackAfterInitFailure 在全屏屏幕初始化失败时收集已采样行和游标剩余行，
// 组成完整结果返回给调用方普通输出，并确保数据源被读完和关闭。
func fallbackAfterInitFailure(cfg Config, sample sampleResult, columns []string, initErr error) (Outcome, error) {
	result := &db.Result{
		Columns:     columns,
		ColumnTypes: sourceColumnTypes(cfg.Source),
		Rows:        append([][]db.Value(nil), sample.rows...),
	}
	completed := sample.done && sample.err == nil
	readErr := sample.err
	if !sample.done {
		for {
			row, ok, err := cfg.Source.Next()
			if err != nil {
				readErr = err
				break
			}
			if !ok {
				completed = true
				break
			}
			result.Rows = append(result.Rows, row)
		}
	}
	cancelAndClose(cfg)
	return Outcome{
		Loaded:    len(result.Rows),
		Completed: completed,
		Error:     readErr,
		Fallback:  result,
	}, initErr
}

// sourceColumnTypes 返回数据源提供的列类型元数据。RowSource 不强制要求列类型，
// 游标等实现额外提供 ColumnTypes() 时按原样复制，保持与列对齐。
func sourceColumnTypes(source RowSource) []string {
	provider, ok := source.(interface{ ColumnTypes() []string })
	if !ok {
		return nil
	}
	types := provider.ColumnTypes()
	if len(types) == 0 {
		return nil
	}
	return append([]string(nil), types...)
}

// cancelAndClose 在未进入全屏查看器或提前返回时释放查询和数据源。
func cancelAndClose(cfg Config) {
	if cfg.Cancel != nil {
		cfg.Cancel()
	}
	_ = cfg.Source.Close()
}

// terminalDimensions 在初始化全屏屏幕前获取终端大小，用于判断结果能否直接显示。
func terminalDimensions(cfg Config) (int, int) {
	if cfg.Screen != nil {
		if width, height := cfg.Screen.Size(); width > 0 && height > 0 {
			return width, height
		}
	}
	if width, height, err := term.GetSize(int(os.Stdout.Fd())); err == nil && width > 0 && height > 0 {
		return width, height
	}
	return 80, 24
}

// fitsScreen 判断按普通表格渲染的结果能否在当前终端内完整显示，并为状态摘要和
// 下一条提示符预留两行。
func fitsScreen(result *db.Result, width, height int) bool {
	if width < 1 || height <= 2 {
		return false
	}
	var buffer bytes.Buffer
	plan := output.Plan{Format: output.FormatTable, IncludeHeader: true}
	if err := output.WriteResult(&buffer, result, plan); err != nil {
		return false
	}
	text := strings.TrimSuffix(buffer.String(), "\n")
	if text == "" {
		return true
	}
	lines := 0
	for _, line := range strings.Split(text, "\n") {
		display := runewidth.StringWidth(line)
		wrapped := 1
		if display > width {
			wrapped = (display + width - 1) / width
		}
		lines += wrapped
		if lines+2 > height {
			return false
		}
	}
	return true
}

// readSample 读取首屏采样所需的前若干行。到达 limit、EOF 或错误时返回。
func readSample(source RowSource, limit int) sampleResult {
	result := sampleResult{}
	for len(result.rows) < limit {
		row, ok, err := source.Next()
		if err != nil {
			result.done = true
			result.err = err
			return result
		}
		if !ok {
			result.done = true
			return result
		}
		result.rows = append(result.rows, row)
	}
	return result
}

// viewer 是全屏查看器的界面状态机。
type viewer struct {
	cfg     Config
	screen  tcell.Screen
	columns []string

	width  int
	height int

	layout  *output.TableLayout
	store   *rowStore
	loader  *loaderState
	updates chan struct{}

	parentCanceled bool
	quit           bool
	jumpToEnd      bool

	topRow  int
	leftCol int

	visibleStart int
	visibleEnd   int
}

func (v *viewer) run(events <-chan tcell.Event, cancelCh <-chan struct{}) {
	v.draw()
	for !v.quit {
		select {
		case ev, ok := <-events:
			if !ok {
				v.quit = true
				continue
			}
			v.handleEvent(ev)
		case <-v.updates:
			v.afterUpdate()
		case <-cancelCh:
			v.parentCanceled = true
			v.quit = true
		}
		if v.quit {
			break
		}
		v.draw()
	}
}

func (v *viewer) afterUpdate() {
	if v.jumpToEnd && v.loader != nil {
		if done, _ := v.loader.status(); done {
			v.applyJumpToEnd()
			v.jumpToEnd = false
		}
	}
}

func (v *viewer) handleEvent(ev tcell.Event) {
	switch event := ev.(type) {
	case *tcell.EventResize:
		v.width, v.height = v.screen.Size()
		v.clampView()
		v.ensureLoad()
	case *tcell.EventKey:
		v.handleKey(event)
	}
}

func (v *viewer) handleKey(ev *tcell.EventKey) {
	key := ev.Key()
	if key == tcell.KeyCtrlC || key == tcell.KeyEsc || (key == tcell.KeyRune && (ev.Rune() == 'q' || ev.Rune() == 'Q')) {
		v.quit = true
		return
	}
	if v.layout == nil {
		return
	}

	switch key {
	case tcell.KeyUp:
		v.jumpToEnd = false
		v.moveUp(1)
	case tcell.KeyDown:
		v.jumpToEnd = false
		v.moveDown(1)
	case tcell.KeyPgUp:
		v.jumpToEnd = false
		v.moveUp(v.viewportHeight())
	case tcell.KeyPgDn:
		v.jumpToEnd = false
		v.moveDown(v.viewportHeight())
	case tcell.KeyHome:
		v.jumpToEnd = false
		v.goTop()
	case tcell.KeyEnd:
		v.goEnd()
	case tcell.KeyLeft:
		v.jumpToEnd = false
		v.scrollLeft(-1)
	case tcell.KeyRight:
		v.jumpToEnd = false
		v.scrollLeft(1)
	case tcell.KeyRune:
		switch ev.Rune() {
		case ' ':
			v.jumpToEnd = false
			v.moveDown(v.viewportHeight())
		case 'b', 'B':
			v.jumpToEnd = false
			v.moveUp(v.viewportHeight())
		case 'g':
			v.jumpToEnd = false
			v.goTop()
		case 'G':
			v.goEnd()
		}
	}
}

func (v *viewer) viewportHeight() int {
	height := v.height - tableHeaderHeight - tableStatusLines
	if height < 1 {
		height = 1
	}
	return height
}

// tableComplete 报告表格结果是否已经正常读完。只有确定最后一行位置后才绘制
// 底边框，读取中或出错时不绘制。
func (v *viewer) tableComplete() bool {
	if v.loader == nil {
		return false
	}
	done, err := v.loader.status()
	return done && err == nil
}

// tableMaxTop 计算表格模式下最大顶部行号。结果正常读完时预留一行给底边框，
// 这样滚动到末尾时最后一行下方仍能显示底边框。
func (v *viewer) tableMaxTop(total int) int {
	capacity := v.viewportHeight()
	if v.tableComplete() && capacity > 1 {
		capacity--
	}
	maxTop := total - capacity
	if maxTop < 0 {
		maxTop = 0
	}
	return maxTop
}

func (v *viewer) ensureLoad() {
	if v.loader == nil {
		return
	}
	if v.jumpToEnd {
		v.loader.requestAll()
		return
	}
	desired := v.topRow + v.viewportHeight()*2 + prefetchExtraRows
	v.loader.request(desired)
}

func (v *viewer) clampView() {
	if v.width < 1 {
		v.width = 1
	}
	if v.height < 1 {
		v.height = 1
	}
	if v.leftCol < 0 {
		v.leftCol = 0
	}
	if v.leftCol >= len(v.columns) {
		v.leftCol = len(v.columns) - 1
	}
	if v.leftCol < 0 {
		v.leftCol = 0
	}
	if v.store == nil {
		return
	}
	total := v.store.Len()
	if total == 0 {
		v.topRow = 0
		return
	}
	if v.topRow >= total {
		v.topRow = total - 1
	}
	if v.topRow < 0 {
		v.topRow = 0
	}
	if maxTop := v.tableMaxTop(total); v.topRow > maxTop {
		v.topRow = maxTop
	}
}

func (v *viewer) moveUp(delta int) {
	if delta <= 0 {
		return
	}
	v.moveRows(-delta)
}

func (v *viewer) moveDown(delta int) {
	if delta <= 0 {
		return
	}
	v.moveRows(delta)
}

func (v *viewer) moveRows(delta int) {
	if v.store.Len() == 0 {
		v.ensureLoad()
		return
	}
	total := v.store.Len()
	maxTop := v.tableMaxTop(total)
	next := v.topRow + delta
	if next < 0 {
		next = 0
	}
	if next > maxTop {
		if delta > 0 {
			v.ensureLoad()
		}
		next = maxTop
	}
	v.topRow = next
	v.ensureLoad()
}

func (v *viewer) goTop() {
	v.topRow = 0
	v.ensureLoad()
}

func (v *viewer) goEnd() {
	if v.loader == nil {
		return
	}
	if done, _ := v.loader.status(); done {
		v.applyJumpToEnd()
		return
	}
	v.jumpToEnd = true
	v.loader.requestAll()
}

func (v *viewer) applyJumpToEnd() {
	if v.store == nil || v.store.Len() == 0 {
		v.topRow = 0
		return
	}
	v.topRow = v.tableMaxTop(v.store.Len())
}

func (v *viewer) scrollLeft(delta int) {
	if len(v.columns) == 0 {
		return
	}
	next := v.leftCol + delta
	if next < 0 {
		next = 0
	}
	if next >= len(v.columns) {
		next = len(v.columns) - 1
	}
	v.leftCol = next
}

func (v *viewer) handleSample(res sampleResult, layout *output.TableLayout) {
	v.layout = layout
	if width, height := v.screen.Size(); width > 0 && height > 0 {
		v.width, v.height = width, height
	}

	memoryLimit := v.cfg.memoryRowLimit
	if memoryLimit <= 0 {
		memoryLimit = defaultMemoryRows
	}
	store := newRowStore(memoryLimit)
	v.store = store
	storeErr := error(nil)
	for _, row := range res.rows {
		if err := store.Append(layout.FormatRow(row)); err != nil {
			storeErr = err
			break
		}
	}
	done := res.done
	doneErr := res.err
	if storeErr != nil {
		done = true
		doneErr = storeErr
	}
	v.loader = newLoaderState(v.cfg.Source, layout, store, v.updates, done, doneErr)
	v.loader.start()

	v.clampView()
	v.ensureLoad()
	if v.jumpToEnd {
		if done, _ := v.loader.status(); done {
			v.applyJumpToEnd()
			v.jumpToEnd = false
		}
	}
}

func (v *viewer) draw() {
	v.screen.Clear()
	if v.width <= 0 || v.height <= 0 {
		v.width, v.height = v.screen.Size()
		if v.width <= 0 || v.height <= 0 {
			v.showFrame()
			return
		}
	}

	v.visibleStart = 0
	v.visibleEnd = 0

	if v.layout == nil || v.store == nil {
		v.showFrame()
		return
	}

	columnInfo := v.drawTable()
	v.drawStatus(v.statusText(columnInfo))
	v.showFrame()
}

func (v *viewer) showFrame() {
	v.screen.Show()
	if v.cfg.onFrame != nil {
		v.cfg.onFrame()
	}
}

func (v *viewer) drawTable() string {
	layout := v.layout
	widths := layout.Widths
	cols := visibleColumns(widths, v.width, v.leftCol)
	if len(cols) == 0 {
		return ""
	}
	drawY := func(y int, text string, style tcell.Style) {
		if y < 0 || y >= v.height {
			return
		}
		text = runewidth.Truncate(text, v.width, "")
		v.screen.PutStrStyled(0, y, text, style)
	}

	if v.height >= 1 {
		drawY(0, tableBorderLine(widths, cols), tcell.StyleDefault)
	}
	if v.height >= 2 {
		drawY(1, tableDataLine(layout.Headers, widths, cols), tcell.StyleDefault.Bold(true))
	}
	if v.height >= 3 {
		drawY(2, tableBorderLine(widths, cols), tcell.StyleDefault)
	}

	dataTop := tableHeaderHeight
	dataBottom := v.height - tableStatusLines - 1
	total := v.store.Len()
	y := dataTop
	if dataBottom >= dataTop && total > 0 {
		if v.topRow < 0 {
			v.topRow = 0
		}
		if v.topRow >= total {
			v.topRow = total - 1
		}
		for rowIndex := v.topRow; rowIndex < total && y <= dataBottom; rowIndex++ {
			row := v.store.Get(rowIndex)
			drawY(y, tableDataLine(row, widths, cols), tcell.StyleDefault)
			if v.visibleStart == 0 {
				v.visibleStart = rowIndex + 1
			}
			v.visibleEnd = rowIndex + 1
			y++
		}
	}
	if v.tableComplete() && y <= dataBottom {
		if total == 0 || v.visibleEnd == total {
			drawY(y, tableBorderLine(widths, cols), tcell.StyleDefault)
		}
	}

	if cols[0] == cols[len(cols)-1] {
		return fmt.Sprintf("列 %d/%d", cols[0]+1, len(widths))
	}
	return fmt.Sprintf("列 %d-%d/%d", cols[0]+1, cols[len(cols)-1]+1, len(widths))
}

func (v *viewer) drawStatus(text string) {
	if v.height < 1 {
		return
	}
	text = oneLine(text)
	text = runewidth.Truncate(text, v.width, "")
	display := runewidth.StringWidth(text)
	if padding := v.width - display; padding > 0 {
		text += strings.Repeat(" ", padding)
	}
	style := tcell.StyleDefault.Reverse(true)
	v.screen.PutStrStyled(0, v.height-1, text, style)
}

func (v *viewer) statusText(columnInfo string) string {
	total := 0
	if v.store != nil {
		total = v.store.Len()
	}
	parts := make([]string, 0, 5)
	if v.loader != nil {
		done, err := v.loader.status()
		switch {
		case err != nil:
			parts = append(parts, "错误："+err.Error())
		case done:
			parts = append(parts, fmt.Sprintf("共 %d 行", total))
		case v.jumpToEnd:
			parts = append(parts, fmt.Sprintf("正在读取全部结果… 已读 %d 行", total))
		default:
			parts = append(parts, fmt.Sprintf("至少 %d 行（加载中）", total))
		}
	} else {
		parts = append(parts, "正在加载…")
	}
	if total > 0 {
		if v.visibleEnd > v.visibleStart && v.visibleStart > 0 {
			parts = append(parts, fmt.Sprintf("行 %d-%d", v.visibleStart, v.visibleEnd))
		} else if v.topRow+1 <= total {
			parts = append(parts, fmt.Sprintf("行 %d", v.topRow+1))
		}
	}
	if columnInfo != "" {
		parts = append(parts, columnInfo)
	}
	parts = append(parts, "↑↓ PgUp PgDn ←→ End/G q")
	return strings.Join(parts, " | ")
}

func visibleColumns(widths []int, width, left int) []int {
	if len(widths) == 0 || width <= 0 {
		return nil
	}
	if left < 0 {
		left = 0
	}
	if left >= len(widths) {
		left = len(widths) - 1
	}
	cols := make([]int, 0, len(widths))
	used := 1 // 行首竖线或加号
	for column := left; column < len(widths); column++ {
		block := widths[column] + 3
		if len(cols) > 0 && used+block > width {
			break
		}
		cols = append(cols, column)
		used += block
		if len(cols) == 1 && used > width {
			break
		}
	}
	return cols
}

func tableBorderLine(widths []int, cols []int) string {
	var out strings.Builder
	out.WriteByte('+')
	for _, column := range cols {
		out.WriteString(strings.Repeat("-", widths[column]+2))
		out.WriteByte('+')
	}
	return out.String()
}

func tableDataLine(cells []string, widths []int, cols []int) string {
	var out strings.Builder
	out.WriteByte('|')
	for _, column := range cols {
		text := ""
		if column < len(cells) {
			text = cells[column]
		}
		padding := widths[column] - runewidth.StringWidth(text)
		if padding < 0 {
			padding = 0
		}
		out.WriteByte(' ')
		out.WriteString(text)
		out.WriteString(strings.Repeat(" ", padding))
		out.WriteString(" |")
	}
	return out.String()
}

func oneLine(text string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		default:
			return r
		}
	}, text)
}
