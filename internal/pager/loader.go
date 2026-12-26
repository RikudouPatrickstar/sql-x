package pager

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"sql-x/internal/db"
	"sql-x/internal/output"
)

// RowSource 是全屏查看器的数据来源。*db.Cursor 和内存结果适配器都实现该接口。
type RowSource interface {
	Columns() []string
	Next() ([]db.Value, bool, error)
	Close() error
}

// loaderState 管理采样之后的按需读取协程。界面通过 request 告知至少需要读到
// 第几行。加载协程只在不足时才向数据源要下一行。
type loaderState struct {
	source    RowSource
	formatter *output.ViewerFormatter
	store     *rowStore
	updates   chan<- struct{}

	target   atomic.Int64
	canceled atomic.Bool

	mu   sync.Mutex
	done bool
	err  error

	wake     chan struct{}
	stopCh   chan struct{}
	stopOnce sync.Once
	finished chan struct{}
	running  bool
}

// newLoaderState 创建加载状态。initialDone 表示采样阶段已经读到末尾或出错。
func newLoaderState(
	source RowSource,
	formatter *output.ViewerFormatter,
	store *rowStore,
	updates chan<- struct{},
	initialDone bool,
	initialErr error,
) *loaderState {
	state := &loaderState{
		source:    source,
		formatter: formatter,
		store:     store,
		updates:   updates,
		done:      initialDone,
		err:       initialErr,
		wake:      make(chan struct{}, 1),
		stopCh:    make(chan struct{}),
		finished:  make(chan struct{}),
	}
	if initialDone {
		close(state.finished)
	}
	return state
}

// start 启动后台读取协程，initialDone 为 true 时不启动。
func (l *loaderState) start() {
	if l.done {
		return
	}
	l.running = true
	go l.loop()
}

func (l *loaderState) request(rows int) {
	if !l.running {
		return
	}
	if rows < 0 {
		rows = 0
	}
	l.increaseTarget(int64(rows))
}

func (l *loaderState) requestAll() {
	if !l.running {
		return
	}
	l.increaseTarget(math.MaxInt64)
}

func (l *loaderState) increaseTarget(value int64) {
	for {
		current := l.target.Load()
		if value <= current {
			return
		}
		if l.target.CompareAndSwap(current, value) {
			break
		}
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// stop 告知加载协程忽略后续读取错误并退出等待。若协程正阻塞在数据源 Next 中，
// 调用方需要先取消查询上下文使 Next 返回。
func (l *loaderState) stop() {
	l.canceled.Store(true)
	l.stopOnce.Do(func() { close(l.stopCh) })
}

// status 返回是否已经读到末尾或出错，以及对应的数据源错误。
func (l *loaderState) status() (done bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.done, l.err
}

func (l *loaderState) finish(err error) {
	l.mu.Lock()
	l.done = true
	l.err = err
	l.mu.Unlock()
	l.notify()
}

func (l *loaderState) notify() {
	select {
	case l.updates <- struct{}{}:
	default:
	}
}

func (l *loaderState) loop() {
	defer close(l.finished)
	lastNotify := time.Now()
	for {
		if l.canceled.Load() {
			return
		}
		target := l.target.Load()
		if int64(l.store.Len()) >= target {
			select {
			case <-l.wake:
				continue
			case <-l.stopCh:
				return
			}
		}

		row, ok, err := l.source.Next()
		if l.canceled.Load() {
			return
		}
		if err != nil {
			l.finish(err)
			return
		}
		if !ok {
			l.finish(nil)
			return
		}
		if err := l.store.Append(l.formatter.FormatRow(row)); err != nil {
			l.finish(err)
			return
		}
		if int64(l.store.Len()) >= l.target.Load() || time.Since(lastNotify) >= 50*time.Millisecond {
			l.notify()
			lastNotify = time.Now()
		}
	}
}
