package db

import (
	"context"
	"database/sql"
	"fmt"
)

// Cursor 是结果集的逐行读取接口。交互模式分页查看时按需调用 Next 读取后续行，
// 不再要求驱动一次把全部结果装入内存。
//
// 无行集的语句（INSERT、UPDATE、DDL 等）也会返回一个 Cursor，此时 HasRowSet
// 为 false，Next 立即返回结束，RowsAffected 报告受影响行数（驱动支持时）。
type Cursor interface {
	Columns() []string
	ColumnTypes() []string
	HasRowSet() bool
	RowsAffected() (int64, bool)
	Next() ([]Value, bool, error)
	Close() error
}

// sqlCursor 基于 database/sql 的 *sql.Rows 实现逐行读取。无行集语句复用同一
// 类型但不持有 rows。
type sqlCursor struct {
	columns         []string
	columnTypeNames []string
	columnTypes     []*sql.ColumnType
	rows            *sql.Rows
	opts            decodeOptions

	rawValues    []any
	destinations []any

	affected    int64
	hasAffected bool
	finished    bool
	closed      bool
}

// newRowsCursor 读取列元数据并创建行游标。调用方不再负责关闭 rows，游标关闭
// 或读取结束后会关闭它。
func newRowsCursor(rows *sql.Rows, opts decodeOptions) (Cursor, error) {
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("读取结果列失败：%w", err)
	}
	columnTypes, err := rows.ColumnTypes()
	if err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("读取结果列类型失败：%w", err)
	}

	cursor := &sqlCursor{
		columns:     columns,
		columnTypes: columnTypes,
		rows:        rows,
		opts:        opts,
	}
	if len(columns) == 0 {
		// 没有列的查询同样视为无行集，并立即释放底层 rows。
		rowsErr := rows.Err()
		_ = rows.Close()
		cursor.rows = nil
		cursor.finished = true
		cursor.closed = true
		if rowsErr != nil {
			return nil, rowsErr
		}
		return cursor, nil
	}

	columnTypeNames := make([]string, len(columns))
	for i := range columns {
		var columnType *sql.ColumnType
		if i < len(columnTypes) {
			columnType = columnTypes[i]
		}
		columnTypeNames[i] = databaseTypeName(columnType)
	}
	cursor.columnTypeNames = columnTypeNames

	cursor.rawValues = make([]any, len(columns))
	cursor.destinations = make([]any, len(columns))
	for i := range cursor.rawValues {
		cursor.destinations[i] = &cursor.rawValues[i]
	}
	return cursor, nil
}

// newExecCursor 包装不返回行集的语句结果。
func newExecCursor(result *Result) Cursor {
	cursor := &sqlCursor{}
	if result != nil {
		cursor.affected = result.RowsAffected
		cursor.hasAffected = result.HasRowsAffected
	}
	return cursor
}

func (c *sqlCursor) Columns() []string {
	return c.columns
}

// ColumnTypes 返回与 Columns 对齐的大写数据库类型名，未知类型为空字符串。
func (c *sqlCursor) ColumnTypes() []string {
	return c.columnTypeNames
}

func (c *sqlCursor) HasRowSet() bool {
	return len(c.columns) > 0
}

func (c *sqlCursor) RowsAffected() (int64, bool) {
	return c.affected, c.hasAffected
}

// Next 读取下一行并解码为统一的 Value 切片。第二个返回值表示是否读到一行。
// 读到末尾时返回 (nil, false, nil)，读取或解码失败时返回错误。
func (c *sqlCursor) Next() ([]Value, bool, error) {
	if c.rows == nil || c.finished || c.closed {
		return nil, false, nil
	}
	if !c.rows.Next() {
		c.finished = true
		err := c.rows.Err()
		_ = c.rows.Close()
		if err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	if err := c.rows.Scan(c.destinations...); err != nil {
		c.finished = true
		_ = c.rows.Close()
		return nil, false, fmt.Errorf("读取结果行失败：%w", err)
	}

	row := make([]Value, len(c.columns))
	for i := range c.rawValues {
		var columnType *sql.ColumnType
		if i < len(c.columnTypes) {
			columnType = c.columnTypes[i]
		}
		value, err := decodeValue(c.rawValues[i], columnType, c.opts)
		if err != nil {
			c.finished = true
			_ = c.rows.Close()
			return nil, false, fmt.Errorf("解码第 %d 列 %s 失败：%w", i+1, c.columns[i], err)
		}
		row[i] = value
	}
	return row, true, nil
}

// Close 释放底层数据库 rows。多次调用是安全的。
func (c *sqlCursor) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	c.finished = true
	if c.rows == nil {
		return nil
	}
	return c.rows.Close()
}

// safeCursor 在逐行读取出错时移除错误文本中的密码。
type safeCursor struct {
	inner    Cursor
	password string
}

func (c *safeCursor) Columns() []string {
	return c.inner.Columns()
}

func (c *safeCursor) ColumnTypes() []string {
	return c.inner.ColumnTypes()
}

func (c *safeCursor) HasRowSet() bool {
	return c.inner.HasRowSet()
}

func (c *safeCursor) RowsAffected() (int64, bool) {
	return c.inner.RowsAffected()
}

func (c *safeCursor) Next() ([]Value, bool, error) {
	row, ok, err := c.inner.Next()
	if err != nil {
		return nil, false, redactError(err, c.password)
	}
	return row, ok, nil
}

func (c *safeCursor) Close() error {
	return c.inner.Close()
}

// DrainCursor 读完游标并组装成完整 Result。全屏查看器初始化失败时，交互模式
// 可以调用它回退到普通输出。
func DrainCursor(cursor Cursor) (*Result, error) {
	return collectCursor(cursor)
}

// collectCursor 读完游标并组装成完整 Result，供非交互执行和兼容调用使用。
func collectCursor(cursor Cursor) (*Result, error) {
	defer func() { _ = cursor.Close() }()

	if !cursor.HasRowSet() {
		result := &Result{}
		if affected, ok := cursor.RowsAffected(); ok {
			result.RowsAffected = affected
			result.HasRowsAffected = true
		}
		return result, nil
	}

	result := &Result{
		Columns:     append([]string(nil), cursor.Columns()...),
		ColumnTypes: append([]string(nil), cursor.ColumnTypes()...),
	}
	for {
		row, ok, err := cursor.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		result.Rows = append(result.Rows, row)
	}
	return result, nil
}

// executeCursor 运行查询并读取全部结果，是 Execute 的统一实现。
func executeCursor(ctx context.Context, query func(context.Context, string) (Cursor, error), sqlText string) (*Result, error) {
	cursor, err := query(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	return collectCursor(cursor)
}
