package db

import (
	"context"
	"strconv"
	"strings"
)

// Databases 列出 PostgreSQL 中允许连接且不是模板的数据库。
func (c *postgresConnection) Databases(ctx context.Context) ([]DatabaseInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT datname,
		       CASE WHEN datname = current_database() THEN 1 ELSE 0 END
		FROM pg_database
		WHERE datallowconn AND NOT datistemplate
		ORDER BY datname`)
	if err != nil {
		return nil, finishInspectionError("查询 PostgreSQL 数据库列表", err)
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

// Schemas 列出 PostgreSQL 的全部 schema 及其所有者。
func (c *postgresConnection) Schemas(ctx context.Context) ([]SchemaInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT n.nspname, pg_get_userbyid(n.nspowner)
		FROM pg_namespace n
		ORDER BY n.nspname`)
	if err != nil {
		return nil, finishInspectionError("查询 PostgreSQL schema 列表", err)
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

// CurrentSchema 返回 search_path 中第一个有效 schema，没有有效 schema 时返回空字符串。
func (c *postgresConnection) CurrentSchema(ctx context.Context) (string, error) {
	schema, err := queryScalarText(ctx, c.db, "SELECT current_schema()")
	if err != nil {
		return "", finishInspectionError("查询 PostgreSQL 当前 schema", err)
	}
	return schema, nil
}

// Relations 列出 PostgreSQL 的表或视图。
func (c *postgresConnection) Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error) {
	relationKinds := "('r', 'p', 'f')"
	if kind == RelationView {
		relationKinds = "('v', 'm')"
	}
	rows, err := queryRawRows(ctx, c.db, `
		SELECT n.nspname, c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN `+relationKinds+`
		ORDER BY n.nspname, c.relname`)
	if err != nil {
		return nil, finishInspectionError("查询 PostgreSQL 对象列表", err)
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

// Describe 通过 pg_catalog 返回列类型、可空性、默认值和主键信息。
func (c *postgresConnection) Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	rows, err := queryRawRows(ctx, c.db, `
		SELECT ROW_NUMBER() OVER (ORDER BY a.attnum),
		       a.attname,
		       format_type(a.atttypid, a.atttypmod),
		       NOT a.attnotnull,
		       pg_get_expr(d.adbin, d.adrelid),
		       EXISTS (
		           SELECT 1
		           FROM pg_index i
		           WHERE i.indrelid = a.attrelid
		             AND i.indisprimary
		             AND a.attnum = ANY(i.indkey)
		       )
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE n.nspname = $1
		  AND c.relname = $2
		  AND a.attnum > 0
		  AND NOT a.attisdropped
		ORDER BY a.attnum`, schema, table)
	if err != nil {
		return nil, finishInspectionError("查询 PostgreSQL 列结构", err)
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

// Indexes 返回 PostgreSQL 索引及其按顺序排列的键列或表达式。
func (c *postgresConnection) Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	query := `
		SELECT n.nspname,
		       t.relname,
		       i.relname,
		       ix.indisunique,
		       ix.indisprimary,
		       string_agg(pg_get_indexdef(ix.indexrelid, k.ord::integer, true), ', ' ORDER BY k.ord)
		FROM pg_index ix
		JOIN pg_class t ON t.oid = ix.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_class i ON i.oid = ix.indexrelid
		CROSS JOIN LATERAL unnest(ix.indkey::smallint[]) WITH ORDINALITY AS k(attnum, ord)
		WHERE i.relkind IN ('i', 'I')`
	args := make([]any, 0, 2)
	if schema != "" {
		args = append(args, schema)
		query += ` AND n.nspname = $1`
	}
	if table != "" {
		args = append(args, table)
		query += ` AND t.relname = $` + strconv.Itoa(len(args))
	}
	query += `
		GROUP BY n.nspname, t.relname, i.relname, ix.indisunique, ix.indisprimary, ix.indexrelid
		ORDER BY n.nspname, t.relname, i.relname`
	rows, err := queryRawRows(ctx, c.db, query, args...)
	if err != nil {
		return nil, finishInspectionError("查询 PostgreSQL 索引", err)
	}
	indexes := make([]IndexInfo, 0, len(rows))
	for _, row := range rows {
		indexes = append(indexes, IndexInfo{
			Schema:  rawText(rawRow(row, 0)),
			Table:   rawText(rawRow(row, 1)),
			Name:    rawText(rawRow(row, 2)),
			Unique:  rawBool(rawRow(row, 3)),
			Primary: rawBool(rawRow(row, 4)),
			Columns: splitIndexColumns(rawText(rawRow(row, 5))),
		})
	}
	return indexes, nil
}

// splitIndexColumns 拆分 SQL 中按逗号聚合的索引列文本。列名本身含逗号时
// 会失去精确边界，因此该字段仅用于展示，不参与后续标识符解析。
func splitIndexColumns(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ", ")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}
