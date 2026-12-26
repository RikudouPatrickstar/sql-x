package db

import (
	"context"
	"fmt"
)

// Databases 列出 SQL Server 中处于在线状态的数据库。
func (c *sqlServerConnection) Databases(ctx context.Context) ([]DatabaseInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT name,
		       CASE WHEN name = DB_NAME() THEN 1 ELSE 0 END
		FROM sys.databases
		WHERE state = 0
		ORDER BY name`)
	if err != nil {
		return nil, finishInspectionError("查询 SQL Server 数据库列表", err)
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

// Schemas 列出当前 SQL Server 数据库中的 schema 及其所有者。
func (c *sqlServerConnection) Schemas(ctx context.Context) ([]SchemaInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT s.name, p.name
		FROM sys.schemas s
		LEFT JOIN sys.database_principals p ON s.principal_id = p.principal_id
		ORDER BY s.name`)
	if err != nil {
		return nil, finishInspectionError("查询 SQL Server schema 列表", err)
	}
	infos := make([]SchemaInfo, 0, len(rows))
	for _, row := range rows {
		infos = append(infos, SchemaInfo{
			Name:  rawText(rawRow(row, 0)),
			Owner: rawText(rawRow(row, 1)),
		})
	}
	return infos, nil
}

// CurrentSchema 返回当前用户的默认 schema，用于解析未限定对象名。
func (c *sqlServerConnection) CurrentSchema(ctx context.Context) (string, error) {
	schema, err := queryScalarText(ctx, c.db, "SELECT SCHEMA_NAME()")
	if err != nil {
		return "", finishInspectionError("查询 SQL Server 当前 schema", err)
	}
	return schema, nil
}

// Relations 列出当前 SQL Server 数据库中的用户表或视图。
func (c *sqlServerConnection) Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error) {
	source := "sys.tables"
	if kind == RelationView {
		source = "sys.views"
	}
	rows, err := queryRawRows(ctx, c.db, `
		SELECT s.name, o.name
		FROM `+source+` o
		JOIN sys.schemas s ON o.schema_id = s.schema_id
		WHERE o.is_ms_shipped = 0
		ORDER BY s.name, o.name`)
	if err != nil {
		return nil, finishInspectionError("查询 SQL Server 对象列表", err)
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

// Describe 通过 sys.catalog 视图返回 SQL Server 的列定义，并尽量保留长度、
// 精度和小数位数。
func (c *sqlServerConnection) Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT c.column_id,
		       c.name,
		       CASE
		           WHEN ty.name IN ('varchar', 'char', 'varbinary', 'binary') THEN
		               ty.name + '(' + CASE WHEN c.max_length = -1 THEN 'max' ELSE CAST(c.max_length AS varchar(10)) END + ')'
		           WHEN ty.name IN ('nvarchar', 'nchar') THEN
		               ty.name + '(' + CASE WHEN c.max_length = -1 THEN 'max' ELSE CAST(c.max_length / 2 AS varchar(10)) END + ')'
		           WHEN ty.name IN ('decimal', 'numeric') THEN
		               ty.name + '(' + CAST(c.precision AS varchar(10)) + ',' + CAST(c.scale AS varchar(10)) + ')'
		           WHEN ty.name IN ('datetime2', 'datetimeoffset', 'time') THEN
		               ty.name + '(' + CAST(c.scale AS varchar(10)) + ')'
		           ELSE ty.name
		       END,
		       c.is_nullable,
		       OBJECT_DEFINITION(c.default_object_id),
		       CASE WHEN EXISTS (
		           SELECT 1
		           FROM sys.indexes i
		           JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
		           WHERE i.object_id = o.object_id
		             AND i.is_primary_key = 1
		             AND ic.column_id = c.column_id
		       ) THEN 1 ELSE 0 END
		FROM sys.columns c
		JOIN sys.objects o ON c.object_id = o.object_id
		JOIN sys.schemas s ON o.schema_id = s.schema_id
		JOIN sys.types ty ON c.user_type_id = ty.user_type_id
		WHERE s.name = @p1 AND o.name = @p2 AND o.type IN ('U', 'V')
		ORDER BY c.column_id`, schema, table)
	if err != nil {
		return nil, finishInspectionError("查询 SQL Server 列结构", err)
	}
	columns := make([]ColumnInfo, 0, len(rows))
	for _, row := range rows {
		columns = append(columns, ColumnInfo{
			Position:   rawInt(rawRow(row, 0)),
			Name:       rawText(rawRow(row, 1)),
			Type:       rawText(rawRow(row, 2)),
			Nullable:   rawBool(rawRow(row, 3)),
			Default:    rawNullableText(rawRow(row, 4)),
			PrimaryKey: rawBool(rawRow(row, 5)),
		})
	}
	return columns, nil
}

// Indexes 从 sys.indexes 和 sys.index_columns 读取索引，并把每个索引的多行
// 列记录聚合到一个 IndexInfo 中。
func (c *sqlServerConnection) Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	query := `
		SELECT s.name,
		       o.name,
		       i.name,
		       i.is_unique,
		       i.is_primary_key,
		       c.name
		FROM sys.indexes i
		JOIN sys.objects o ON i.object_id = o.object_id
		JOIN sys.schemas s ON o.schema_id = s.schema_id
		JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
		LEFT JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
		WHERE i.type > 0
		  AND i.is_hypothetical = 0
		  AND o.type IN ('U', 'V')`
	args := make([]any, 0, 2)
	if schema != "" {
		args = append(args, schema)
		query += fmt.Sprintf(" AND s.name = @p%d", len(args))
	}
	if table != "" {
		args = append(args, table)
		query += fmt.Sprintf(" AND o.name = @p%d", len(args))
	}
	query += `
		ORDER BY s.name, o.name, i.name,
		         CASE WHEN ic.is_included_column = 1 THEN 1 ELSE 0 END,
		         ic.key_ordinal, ic.index_column_id`

	rows, err := queryRawRows(ctx, c.db, query, args...)
	if err != nil {
		return nil, finishInspectionError("查询 SQL Server 索引", err)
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
			Unique:  rawBool(rawRow(row, 3)),
			Primary: rawBool(rawRow(row, 4)),
			Columns: []string{column},
		})
	}
	return indexes, nil
}
