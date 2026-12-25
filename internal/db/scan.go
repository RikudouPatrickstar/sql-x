package db

import (
	"database/sql"
	"fmt"
	"strconv"
	"time"
)

// decodeOptions 描述某个数据库驱动如何把 database/sql 返回的原始值转换为
// sql-x 的统一单元格。
type decodeOptions struct {
	// isBinary 判断当前列或值是否应作为二进制处理。
	isBinary func(raw []byte, columnType *sql.ColumnType) bool
	// formatTime 把驱动解析出的 time.Time 格式化为文本；为 nil 时使用
	// RFC3339Nano。
	formatTime func(value time.Time, columnType *sql.ColumnType) string
	// formatBytes 在按二进制/文本默认规则处理 []byte 之前提供自定义转换。
	// 第二个返回值为 false 时继续走默认逻辑；转换失败时返回错误。
	formatBytes func(raw []byte, columnType *sql.ColumnType) (Value, bool, error)
}

// scanRows 读取 *sql.Rows 的全部行。调用方负责关闭 rows，scanRows 也会在返回前
// 关闭它。
func scanRows(rows *sql.Rows, opts decodeOptions) (*Result, error) {
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("读取结果列失败：%w", err)
	}
	columnTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, fmt.Errorf("读取结果列类型失败：%w", err)
	}

	result := &Result{Columns: columns}
	if len(columns) == 0 {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return result, nil
	}

	rawValues := make([]any, len(columns))
	destinations := make([]any, len(columns))
	for i := range rawValues {
		destinations[i] = &rawValues[i]
	}

	for rows.Next() {
		if err := rows.Scan(destinations...); err != nil {
			return nil, fmt.Errorf("读取结果行失败：%w", err)
		}
		row := make([]Value, len(columns))
		for i := range rawValues {
			var columnType *sql.ColumnType
			if i < len(columnTypes) {
				columnType = columnTypes[i]
			}
			value, err := decodeValue(rawValues[i], columnType, opts)
			if err != nil {
				return nil, fmt.Errorf("解码第 %d 列 %s 失败：%w", i+1, columns[i], err)
			}
			row[i] = value
		}
		result.Rows = append(result.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// decodeValue 把 database/sql 的标准驱动值转换为统一单元格。普通数字、布尔、
// 时间都按文本保存，避免后续 JSON 序列化时发生精度或类型变化。
func decodeValue(raw any, columnType *sql.ColumnType, opts decodeOptions) (Value, error) {
	switch value := raw.(type) {
	case nil:
		return NullValue(), nil
	case []byte:
		if opts.formatBytes != nil {
			converted, handled, err := opts.formatBytes(value, columnType)
			if err != nil {
				return Value{}, err
			}
			if handled {
				return converted, nil
			}
		}
		if opts.isBinary != nil && opts.isBinary(value, columnType) {
			return BinaryValue(value), nil
		}
		return TextValue(string(value)), nil
	case string:
		return TextValue(value), nil
	case int64:
		return TextValue(strconv.FormatInt(value, 10)), nil
	case float64:
		return TextValue(strconv.FormatFloat(value, 'g', -1, 64)), nil
	case float32:
		return TextValue(strconv.FormatFloat(float64(value), 'g', -1, 32)), nil
	case bool:
		return TextValue(strconv.FormatBool(value)), nil
	case time.Time:
		if opts.formatTime != nil {
			return TextValue(opts.formatTime(value, columnType)), nil
		}
		return TextValue(value.Format(time.RFC3339Nano)), nil
	default:
		// database/sql 规范只允许上面几种驱动值；保留兜底分支以兼容未来变化。
		return TextValue(fmt.Sprint(value)), nil
	}
}

// resultFromExec 把 Exec 的结果转换为统一结果。只有报告受影响行数的语句才会
// 设置 HasRowsAffected；驱动不支持时忽略该信息。
func resultFromExec(execResult sql.Result, reportAffected bool) *Result {
	result := &Result{}
	if !reportAffected {
		return result
	}
	affected, err := execResult.RowsAffected()
	if err != nil {
		return result
	}
	result.RowsAffected = affected
	result.HasRowsAffected = true
	return result
}

// databaseTypeName 返回列的大写数据库类型名；列类型未知时返回空字符串。
func databaseTypeName(columnType *sql.ColumnType) string {
	if columnType == nil {
		return ""
	}
	return columnType.DatabaseTypeName()
}
