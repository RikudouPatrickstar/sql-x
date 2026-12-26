package db

import (
	"context"
	"fmt"
	"strings"
)

// Databases 无法从普通 Oracle 会话枚举服务名，返回明确的不可用提示。
func (c *oracleConnection) Databases(context.Context) ([]DatabaseInfo, error) {
	return nil, &unsupportedError{
		message: "Oracle 无法从普通会话枚举数据库，请使用 \\use <服务名> 或 \\connect <连接名>",
	}
}

// Schemas 列出当前用户可访问的 Oracle 用户；在 Oracle 中用户与 schema 同名。
func (c *oracleConnection) Schemas(ctx context.Context) ([]SchemaInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT username
		FROM all_users
		ORDER BY username`)
	if err != nil {
		return nil, finishInspectionError("查询 Oracle schema 列表", err)
	}
	infos := make([]SchemaInfo, 0, len(rows))
	for _, row := range rows {
		name := rawText(rawRow(row, 0))
		infos = append(infos, SchemaInfo{Name: name, Owner: name})
	}
	return infos, nil
}

// CurrentSchema 返回当前会话的 CURRENT_SCHEMA，可能不同于登录用户。
func (c *oracleConnection) CurrentSchema(ctx context.Context) (string, error) {
	schema, err := queryScalarText(ctx, c.db,
		"SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL")
	if err != nil {
		return "", finishInspectionError("查询 Oracle 当前 schema", err)
	}
	return schema, nil
}

// Relations 列出 Oracle 中可访问的表或视图，并排除回收站对象和嵌套表。
func (c *oracleConnection) Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error) {
	query := `
		SELECT owner, table_name
		FROM all_tables
		WHERE nested = 'NO' AND table_name NOT LIKE 'BIN$%'
		ORDER BY owner, table_name`
	if kind == RelationView {
		query = `
			SELECT owner, view_name
			FROM all_views
			ORDER BY owner, view_name`
	}
	rows, err := queryRawRows(ctx, c.db, query)
	if err != nil {
		return nil, finishInspectionError("查询 Oracle 对象列表", err)
	}
	infos := make([]RelationInfo, 0, len(rows))
	for _, row := range rows {
		infos = append(infos, RelationInfo{
			Schema: rawText(rawRow(row, 0)),
			Name:   rawText(rawRow(row, 1)),
		})
	}
	return infos, nil
}

// Describe 通过 all_tab_columns 返回列结构，并通过主键约束标记主键列。
func (c *oracleConnection) Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT c.column_id,
		       c.column_name,
		       c.data_type,
		       c.data_length,
		       c.char_length,
		       c.data_precision,
		       c.data_scale,
		       c.nullable,
		       CASE WHEN EXISTS (
		           SELECT 1
		           FROM all_constraints con
		           JOIN all_cons_columns cc
		             ON cc.owner = con.owner
		            AND cc.constraint_name = con.constraint_name
		            AND cc.table_name = con.table_name
		           WHERE con.owner = c.owner
		             AND con.table_name = c.table_name
		             AND con.constraint_type = 'P'
		             AND cc.column_name = c.column_name
		       ) THEN 1 ELSE 0 END
		FROM all_tab_columns c
		WHERE c.owner = :1 AND c.table_name = :2
		ORDER BY c.column_id`, schema, table)
	// 不选择 all_tab_columns.data_default：该列是 LONG，当前 Oracle 官方纯 Go
	// 驱动读取时会产生协议错误（OGD-00095 / ORA-17401），因此 default 留空。
	if err != nil {
		return nil, finishInspectionError("查询 Oracle 列结构", err)
	}
	columns := make([]ColumnInfo, 0, len(rows))
	for _, row := range rows {
		typeName := formatOracleType(
			rawText(rawRow(row, 2)),
			rawInt(rawRow(row, 3)),
			rawInt(rawRow(row, 4)),
			rawRow(row, 5) != nil,
			rawInt(rawRow(row, 5)),
			rawRow(row, 6) != nil,
			rawInt(rawRow(row, 6)),
		)
		columns = append(columns, ColumnInfo{
			Position:   rawInt(rawRow(row, 0)),
			Name:       rawText(rawRow(row, 1)),
			Type:       typeName,
			Nullable:   rawBool(rawRow(row, 7)),
			PrimaryKey: rawBool(rawRow(row, 8)),
		})
	}
	return columns, nil
}

// Indexes 从 all_indexes 和 all_ind_columns 读取索引，并按索引聚合列。
func (c *oracleConnection) Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	query := `
		SELECT i.table_owner,
		       i.table_name,
		       i.index_name,
		       i.uniqueness,
		       CASE WHEN EXISTS (
		           SELECT 1
		           FROM all_constraints con
		           WHERE con.owner = i.table_owner
		             AND con.index_name = i.index_name
		             AND con.constraint_type = 'P'
		       ) THEN 1 ELSE 0 END,
		       ic.column_name
		FROM all_indexes i
		JOIN all_ind_columns ic
		  ON ic.index_owner = i.owner
		 AND ic.index_name = i.index_name`
	conditions := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if schema != "" {
		args = append(args, schema)
		conditions = append(conditions, fmt.Sprintf("i.table_owner = :%d", len(args)))
	}
	if table != "" {
		args = append(args, table)
		conditions = append(conditions, fmt.Sprintf("i.table_name = :%d", len(args)))
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY i.table_owner, i.table_name, i.index_name, ic.column_position"

	rows, err := queryRawRows(ctx, c.db, query, args...)
	if err != nil {
		return nil, finishInspectionError("查询 Oracle 索引", err)
	}
	type indexKey struct {
		schema string
		table  string
		name   string
	}
	indexes := make([]IndexInfo, 0)
	positions := make(map[indexKey]int)
	for _, row := range rows {
		key := indexKey{
			schema: rawText(rawRow(row, 0)),
			table:  rawText(rawRow(row, 1)),
			name:   rawText(rawRow(row, 2)),
		}
		column := "(expression)"
		if value := rawNullableText(rawRow(row, 5)); value != nil && *value != "" {
			column = *value
		}
		if position, exists := positions[key]; exists {
			indexes[position].Columns = append(indexes[position].Columns, column)
			continue
		}
		positions[key] = len(indexes)
		indexes = append(indexes, IndexInfo{
			Schema:  key.schema,
			Table:   key.table,
			Name:    key.name,
			Unique:  strings.EqualFold(rawText(rawRow(row, 3)), "UNIQUE"),
			Primary: rawBool(rawRow(row, 4)),
			Columns: []string{column},
		})
	}
	return indexes, nil
}

// formatOracleType 根据 Oracle 数据字典中的长度、精度和小数位数重建常见列类型
// 的展示文本。无法确定修饰符的类型直接保留 data_type 原值。
func formatOracleType(dataType string, dataLength, charLength int, hasPrecision bool, precision int, hasScale bool, scale int) string {
	upper := strings.ToUpper(dataType)
	switch {
	case upper == "VARCHAR2" || upper == "CHAR" || upper == "NVARCHAR2" || upper == "NCHAR":
		length := charLength
		if length <= 0 {
			length = dataLength
		}
		if length > 0 {
			return fmt.Sprintf("%s(%d)", upper, length)
		}
	case upper == "RAW":
		if dataLength > 0 {
			return fmt.Sprintf("RAW(%d)", dataLength)
		}
	case upper == "NUMBER":
		if hasPrecision {
			if hasScale && scale > 0 {
				return fmt.Sprintf("NUMBER(%d,%d)", precision, scale)
			}
			return fmt.Sprintf("NUMBER(%d)", precision)
		}
	case upper == "FLOAT":
		if hasPrecision {
			return fmt.Sprintf("FLOAT(%d)", precision)
		}
	}
	return dataType
}
