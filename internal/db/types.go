// Package db 定义与具体数据库驱动无关的结果模型，并负责建立连接、执行 SQL
// 以及把驱动返回的数据转换为统一的结果集。
package db

import "fmt"

// ValueKind 表示结果单元格的类别。
type ValueKind uint8

const (
	// KindNull 表示 SQL NULL。
	KindNull ValueKind = iota
	// KindText 表示以文本形式保存的普通值，包括数字、日期、JSON 文本等。
	KindText
	// KindBinary 表示二进制值。
	KindBinary
)

// Value 是结果集中的一个单元格。普通值统一按文本保存，从而在输出到 JSON
// 等格式时不会因浮点数转换而丢失精度。
type Value struct {
	Kind  ValueKind
	Text  string
	Bytes []byte
}

// NullValue 构造 SQL NULL 单元格。
func NullValue() Value {
	return Value{Kind: KindNull}
}

// TextValue 构造文本单元格。
func TextValue(text string) Value {
	return Value{Kind: KindText, Text: text}
}

// BinaryValue 构造二进制单元格，保存一份副本，避免调用方后续修改底层切片。
func BinaryValue(data []byte) Value {
	copied := make([]byte, len(data))
	copy(copied, data)
	return Value{Kind: KindBinary, Bytes: copied}
}

// Result 是一条语句的执行结果。
//
// Columns 非空表示语句返回了结果集，即使 Rows 为空也保留列结构；不返回行集的
// 语句（如 INSERT、UPDATE、DDL）Columns 与 Rows 均为空，可能通过
// HasRowsAffected 报告受影响行数。ColumnTypes 与 Columns 对齐，保存各列的
// 大写数据库类型名，驱动未提供类型信息时为空字符串或 nil。
type Result struct {
	Columns         []string
	ColumnTypes     []string
	Rows            [][]Value
	RowsAffected    int64
	HasRowsAffected bool
}

// HasRowSet 报告结果是否包含行集结构（包括零行结果集）。
func (r *Result) HasRowSet() bool {
	return r != nil && len(r.Columns) > 0
}

// Cell 返回第 row 行、第 column 列的单元格；越界时按 NULL 处理。
func (r *Result) Cell(row, column int) Value {
	if r == nil || row < 0 || row >= len(r.Rows) || column < 0 || column >= len(r.Columns) {
		return NullValue()
	}
	values := r.Rows[row]
	if column >= len(values) {
		return NullValue()
	}
	return values[column]
}

// Summary 返回写入 stderr 的简短执行状态。
func (r *Result) Summary() string {
	if r == nil {
		return "执行成功"
	}
	if r.HasRowSet() {
		return fmt.Sprintf("返回 %d 行", len(r.Rows))
	}
	if r.HasRowsAffected {
		return fmt.Sprintf("执行成功，影响 %d 行", r.RowsAffected)
	}
	return "执行成功"
}
