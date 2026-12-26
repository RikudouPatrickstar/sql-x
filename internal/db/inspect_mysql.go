package db

import (
	"context"
	"strings"
)

// Databases 列出 MySQL/MariaDB 中的全部数据库，并标记当前数据库。
func (c *mysqlConnection) Databases(ctx context.Context) ([]DatabaseInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT SCHEMA_NAME,
		       CASE WHEN SCHEMA_NAME = DATABASE() THEN 1 ELSE 0 END
		FROM information_schema.SCHEMATA
		ORDER BY SCHEMA_NAME`)
	if err != nil {
		return nil, finishInspectionError("查询 MySQL 数据库列表", err)
	}
	infos := make([]DatabaseInfo, 0, len(rows))
	for _, row := range rows {
		infos = append(infos, DatabaseInfo{
			Name:    rawText(rawRow(row, 0)),
			Current: rawBool(rawRow(row, 1)),
		})
	}
	return infos, nil
}

// Schemas 列出 MySQL/MariaDB schema。MySQL 中 schema 与数据库是同一组对象，
// 因此该列表与 Databases 相同，且没有独立的所有者字段。
func (c *mysqlConnection) Schemas(ctx context.Context) ([]SchemaInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT SCHEMA_NAME
		FROM information_schema.SCHEMATA
		ORDER BY SCHEMA_NAME`)
	if err != nil {
		return nil, finishInspectionError("查询 MySQL schema 列表", err)
	}
	infos := make([]SchemaInfo, 0, len(rows))
	for _, row := range rows {
		infos = append(infos, SchemaInfo{Name: rawText(rawRow(row, 0))})
	}
	return infos, nil
}

// CurrentSchema 返回当前数据库。MySQL 中 schema 与数据库是同一个概念。
func (c *mysqlConnection) CurrentSchema(ctx context.Context) (string, error) {
	schema, err := queryScalarText(ctx, c.db, "SELECT DATABASE()")
	if err != nil {
		return "", finishInspectionError("查询 MySQL 当前 schema", err)
	}
	return schema, nil
}

// Relations 列出 MySQL/MariaDB 的表或视图。
func (c *mysqlConnection) Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error) {
	tableType := "BASE TABLE"
	if kind == RelationView {
		tableType = "VIEW"
	}
	rows, err := queryRawRows(ctx, c.db, `
		SELECT TABLE_SCHEMA, TABLE_NAME
		FROM information_schema.TABLES
		WHERE TABLE_TYPE = ?
		ORDER BY TABLE_SCHEMA, TABLE_NAME`, tableType)
	if err != nil {
		return nil, finishInspectionError("查询 MySQL 对象列表", err)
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

// Describe 返回 MySQL/MariaDB 的列定义。COLUMN_TYPE 保留 unsigned、长度等
// 完整类型信息。
func (c *mysqlConnection) Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT ORDINAL_POSITION,
		       COLUMN_NAME,
		       COLUMN_TYPE,
		       IS_NULLABLE,
		       COLUMN_DEFAULT,
		       COLUMN_KEY
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY ORDINAL_POSITION`, schema, table)
	if err != nil {
		return nil, finishInspectionError("查询 MySQL 列结构", err)
	}
	columns := make([]ColumnInfo, 0, len(rows))
	for _, row := range rows {
		nullable := rawBool(rawRow(row, 3)) || rawText(rawRow(row, 3)) == "YES"
		defaultValue := rawNullableText(rawRow(row, 4))
		// MariaDB 对可空且没有显式默认值的列可能把 COLUMN_DEFAULT 返回为
		// 字符串 "NULL"，而不是 SQL NULL。真正的字符串默认值会带引号，因此
		// 这里可以把未加引号的 "NULL" 还原为“没有默认值”。
		if c.driver == DriverMariaDB && nullable && defaultValue != nil && strings.EqualFold(*defaultValue, "NULL") {
			defaultValue = nil
		}
		columns = append(columns, ColumnInfo{
			Position:   rawInt(rawRow(row, 0)),
			Name:       rawText(rawRow(row, 1)),
			Type:       rawText(rawRow(row, 2)),
			Nullable:   nullable,
			Default:    defaultValue,
			PrimaryKey: rawText(rawRow(row, 5)) == "PRI",
		})
	}
	return columns, nil
}

// Indexes 从 information_schema.STATISTICS 读取索引，并按索引把多行首列聚合
// 为一个 IndexInfo。查询已按 schema、表、索引和列序号排序。
func (c *mysqlConnection) Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	query := `
		SELECT TABLE_SCHEMA, TABLE_NAME, INDEX_NAME, NON_UNIQUE, COLUMN_NAME
		FROM information_schema.STATISTICS`
	args := make([]any, 0, 2)
	conditions := make([]string, 0, 2)
	if schema != "" {
		conditions = append(conditions, "TABLE_SCHEMA = ?")
		args = append(args, schema)
	}
	if table != "" {
		conditions = append(conditions, "TABLE_NAME = ?")
		args = append(args, table)
	}
	if len(conditions) > 0 {
		query += " WHERE " + conditions[0]
		for _, condition := range conditions[1:] {
			query += " AND " + condition
		}
	}
	query += " ORDER BY TABLE_SCHEMA, TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX"

	rows, err := queryRawRows(ctx, c.db, query, args...)
	if err != nil {
		return nil, finishInspectionError("查询 MySQL 索引", err)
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
		if value := rawNullableText(rawRow(row, 4)); value != nil && *value != "" {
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
			Unique:  rawInt(rawRow(row, 3)) == 0,
			Primary: key.name == "PRIMARY",
			Columns: []string{column},
		})
	}
	return indexes, nil
}
