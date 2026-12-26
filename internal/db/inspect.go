package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrUnsupported 表示当前驱动无法提供某项元数据查询。
var ErrUnsupported = errors.New("当前驱动不支持该元数据查询")

// unsupportedError 提供具体的“不支持”说明，同时让 errors.Is 能识别为
// ErrUnsupported，避免在用户可见的错误中拼出重复的通用前缀。
type unsupportedError struct {
	message string
}

func (e *unsupportedError) Error() string { return e.message }
func (e *unsupportedError) Unwrap() error { return ErrUnsupported }

// DatabaseInfo 描述一个可连接的数据库。
type DatabaseInfo struct {
	Name    string
	Current bool
}

// SchemaInfo 描述一个 schema 及其所有者。驱动没有所有者概念时 Owner 为空。
type SchemaInfo struct {
	Name  string
	Owner string
}

// RelationKind 区分表和视图。
type RelationKind uint8

const (
	// RelationTable 表示表（包括分区表、外部表等用户表对象）。
	RelationTable RelationKind = iota
	// RelationView 表示视图（包括物化视图）。
	RelationView
)

// RelationInfo 描述一个表或视图。
type RelationInfo struct {
	Schema string
	Name   string
}

// ColumnInfo 描述表或视图的一列。
type ColumnInfo struct {
	Position   int
	Name       string
	Type       string
	Nullable   bool
	Default    *string
	PrimaryKey bool
}

// IndexInfo 描述一个索引及其按顺序排列的列。
type IndexInfo struct {
	Schema  string
	Table   string
	Name    string
	Unique  bool
	Primary bool
	Columns []string
}

// Inspector 是可选的数据库元数据查询能力。Connection 的底层实现按驱动提供，
// 上层元命令通过这个接口获取原始 catalog 数据，再在客户端完成模式匹配。
type Inspector interface {
	// Databases 列出当前连接可切换的数据库。
	Databases(ctx context.Context) ([]DatabaseInfo, error)
	// Schemas 列出 schema；可以为空字符串所有者的驱动返回空 Owner。
	Schemas(ctx context.Context) ([]SchemaInfo, error)
	// CurrentSchema 返回当前会话解析未限定对象名时使用的默认 schema。
	// MySQL 返回当前数据库；SQLite 没有当前 schema 概念，返回空字符串。
	CurrentSchema(ctx context.Context) (string, error)
	// Relations 按类型列出表或视图。
	Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error)
	// Describe 返回指定 schema 下确定对象的列结构。
	Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error)
	// Indexes 列出索引；schema 和 table 都为空时列出全部索引，否则两者都必须
	// 是通过 Relations 解析出的真实标识符。columns 按索引列顺序排列。
	Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error)
}

// queryRawRows 执行只读 catalog 查询并把每行扫描为 driver 原始值。元数据查询
// 的列数较少，集中转换可以避免为五种驱动重复编写 Scan 目标类型。
func queryRawRows(ctx context.Context, database *sql.DB, query string, args ...any) ([][]any, error) {
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// queryScalarText 执行只返回一列一行的 catalog 查询，并将结果转换为文本。
// 查询没有返回行或值为 NULL 时返回空字符串。
func queryScalarText(ctx context.Context, database *sql.DB, query string, args ...any) (string, error) {
	rows, err := queryRawRows(ctx, database, query, args...)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	return rawText(rawRow(rows[0], 0)), nil
}

// rawText 把 database/sql 驱动返回的常见标量转换为文本。catalog 查询中的布尔
// 值应尽量在 SQL 中转成整数或 Y/N，这里仍兼容 bool 以简化各驱动的实现。
func rawText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int:
		return strconv.Itoa(typed)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case bool:
		return strconv.FormatBool(typed)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return fmt.Sprint(typed)
	}
}

// rawNullableText 保留数据库 NULL 与空字符串的区别，供列默认值等字段使用。
func rawNullableText(value any) *string {
	if value == nil {
		return nil
	}
	text := rawText(value)
	return &text
}

// rawBool 把 catalog 中的布尔表示转换为 bool。
func rawBool(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case int:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint64:
		return typed != 0
	case float64:
		return typed != 0
	case []byte:
		return textBool(string(typed))
	case string:
		return textBool(typed)
	default:
		return false
	}
}

func textBool(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "1", "t", "true", "y", "yes":
		return true
	default:
		return false
	}
}

// rawInt 把 catalog 中的整数或数字文本转换为 int。
func rawInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case uint64:
		return int(typed)
	case float64:
		return int(typed)
	case []byte:
		parsed, _ := strconv.Atoi(strings.TrimSpace(string(typed)))
		return parsed
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(typed))
		return parsed
	default:
		return 0
	}
}

// rawRow 为下标访问提供越界保护，避免驱动返回的列数与预期不一致时 panic。
func rawRow(row []any, index int) any {
	if index < 0 || index >= len(row) {
		return nil
	}
	return row[index]
}

// finishInspectionError 在不改变原始错误语义的前提下，为元数据查询补充上下文。
func finishInspectionError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrUnsupported) {
		return err
	}
	return fmt.Errorf("%s失败：%w", operation, err)
}
