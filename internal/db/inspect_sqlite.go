package db

import (
	"context"
	"sort"
	"strings"
)

// Databases 返回 SQLite 连接中的数据库别名，例如 main、temp 和 ATTACH 的库。
// SQLite 没有服务器级数据库清单，默认数据库 main 被标记为当前数据库。
func (c *sqliteConnection) Databases(ctx context.Context) ([]DatabaseInfo, error) {
	schemas, err := c.sqliteSchemas(ctx)
	if err != nil {
		return nil, finishInspectionError("查询 SQLite 数据库列表", err)
	}
	infos := make([]DatabaseInfo, 0, len(schemas))
	for _, schema := range schemas {
		infos = append(infos, DatabaseInfo{Name: schema, Current: schema == "main"})
	}
	return infos, nil
}

// Schemas 返回 SQLite 的数据库别名。SQLite 的 schema 就是 main、temp 和各个
// ATTACH 的数据库别名，没有所有者。
func (c *sqliteConnection) Schemas(ctx context.Context) ([]SchemaInfo, error) {
	schemas, err := c.sqliteSchemas(ctx)
	if err != nil {
		return nil, finishInspectionError("查询 SQLite schema 列表", err)
	}
	infos := make([]SchemaInfo, 0, len(schemas))
	for _, schema := range schemas {
		infos = append(infos, SchemaInfo{Name: schema})
	}
	return infos, nil
}

// CurrentSchema 返回空字符串。SQLite 没有当前 schema，未限定对象名按 temp、
// main 和 ATTACH 顺序查找。
func (c *sqliteConnection) CurrentSchema(context.Context) (string, error) {
	return "", nil
}

// Relations 遍历所有数据库别名的 sqlite_master，列出用户表或视图。
func (c *sqliteConnection) Relations(ctx context.Context, kind RelationKind) ([]RelationInfo, error) {
	schemas, err := c.sqliteSchemas(ctx)
	if err != nil {
		return nil, finishInspectionError("查询 SQLite schema 列表", err)
	}
	objectType := "table"
	if kind == RelationView {
		objectType = "view"
	}
	infos := make([]RelationInfo, 0)
	for _, schema := range schemas {
		query := "SELECT name FROM " + quoteSQLiteIdentifier(schema) +
			".sqlite_master WHERE type = '" + objectType + "' AND name NOT LIKE 'sqlite_%' ORDER BY name"
		rows, err := queryRawRows(ctx, c.db, query)
		if err != nil {
			return nil, finishInspectionError("查询 SQLite 对象列表", err)
		}
		for _, row := range rows {
			infos = append(infos, RelationInfo{Schema: schema, Name: rawText(rawRow(row, 0))})
		}
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].Schema != infos[j].Schema {
			return infos[i].Schema < infos[j].Schema
		}
		return infos[i].Name < infos[j].Name
	})
	return infos, nil
}

// Describe 使用 table_xinfo 返回列结构，保留生成列并跳过虚拟表的隐藏列。
func (c *sqliteConnection) Describe(ctx context.Context, schema, table string) ([]ColumnInfo, error) {
	query := "PRAGMA " + quoteSQLiteIdentifier(schema) + ".table_xinfo(" + quoteSQLiteLiteral(table) + ")"
	rows, err := queryRawRows(ctx, c.db, query)
	if err != nil {
		return nil, finishInspectionError("查询 SQLite 列结构", err)
	}
	columns := make([]ColumnInfo, 0, len(rows))
	position := 0
	for _, row := range rows {
		if rawInt(rawRow(row, 6)) == 1 {
			continue
		}
		position++
		columns = append(columns, ColumnInfo{
			Position:   position,
			Name:       rawText(rawRow(row, 1)),
			Type:       rawText(rawRow(row, 2)),
			Nullable:   !rawBool(rawRow(row, 3)),
			Default:    rawNullableText(rawRow(row, 4)),
			PrimaryKey: rawInt(rawRow(row, 5)) > 0,
		})
	}
	return columns, nil
}

// Indexes 通过 index_list 和 index_info 的 PRAGMA 读取 SQLite 索引。没有显式
// 指定表时遍历全部用户表；主键或唯一约束自动生成的 sqlite_autoindex_* 也会
// 列出，并通过 origin='pk' 标记主键索引。
func (c *sqliteConnection) Indexes(ctx context.Context, schema, table string) ([]IndexInfo, error) {
	relations, err := c.Relations(ctx, RelationTable)
	if err != nil {
		return nil, err
	}
	indexes := make([]IndexInfo, 0)
	for _, relation := range relations {
		if schema != "" && relation.Schema != schema {
			continue
		}
		if table != "" && relation.Name != table {
			continue
		}
		listQuery := "PRAGMA " + quoteSQLiteIdentifier(relation.Schema) +
			".index_list(" + quoteSQLiteLiteral(relation.Name) + ")"
		listRows, err := queryRawRows(ctx, c.db, listQuery)
		if err != nil {
			return nil, finishInspectionError("查询 SQLite 索引", err)
		}
		for _, listRow := range listRows {
			indexName := rawText(rawRow(listRow, 1))
			infoQuery := "PRAGMA " + quoteSQLiteIdentifier(relation.Schema) +
				".index_info(" + quoteSQLiteLiteral(indexName) + ")"
			infoRows, err := queryRawRows(ctx, c.db, infoQuery)
			if err != nil {
				return nil, finishInspectionError("查询 SQLite 索引列", err)
			}
			columns := make([]string, 0, len(infoRows))
			for _, infoRow := range infoRows {
				name := rawNullableText(rawRow(infoRow, 2))
				if name == nil || rawInt(rawRow(infoRow, 1)) == -2 {
					columns = append(columns, "(expression)")
				} else {
					columns = append(columns, *name)
				}
			}
			origin := rawText(rawRow(listRow, 3))
			indexes = append(indexes, IndexInfo{
				Schema:  relation.Schema,
				Table:   relation.Name,
				Name:    indexName,
				Unique:  rawBool(rawRow(listRow, 2)),
				Primary: origin == "pk",
				Columns: columns,
			})
		}
	}
	sort.Slice(indexes, func(i, j int) bool {
		if indexes[i].Schema != indexes[j].Schema {
			return indexes[i].Schema < indexes[j].Schema
		}
		if indexes[i].Table != indexes[j].Table {
			return indexes[i].Table < indexes[j].Table
		}
		return indexes[i].Name < indexes[j].Name
	})
	return indexes, nil
}

// sqliteSchemas 从 PRAGMA database_list 读取数据库别名，顺序与连接返回一致。
func (c *sqliteConnection) sqliteSchemas(ctx context.Context) ([]string, error) {
	rows, err := queryRawRows(ctx, c.db, "PRAGMA database_list")
	if err != nil {
		return nil, err
	}
	schemas := make([]string, 0, len(rows))
	for _, row := range rows {
		name := rawText(rawRow(row, 1))
		if name != "" {
			schemas = append(schemas, name)
		}
	}
	return schemas, nil
}

// quoteSQLiteIdentifier 把已从 PRAGMA 获得的数据库别名安全地拼入 SQL。
func quoteSQLiteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// quoteSQLiteLiteral 生成 SQLite 单引号字符串字面量；PRAGMA 的参数位置不接受
// 绑定参数，因此对象名通过严格转义后的字面量传入。
func quoteSQLiteLiteral(value string) string {
	return `'` + strings.ReplaceAll(value, `'`, `''`) + `'`
}
