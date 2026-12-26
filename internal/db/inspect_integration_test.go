package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestIntegrationInspector 在真实数据库上验证五种驱动的元数据查询。各驱动
// 使用自己的环境变量，未配置的目标会自动跳过。
func TestIntegrationInspector(t *testing.T) {
	targets := []struct {
		name        string
		prefix      string
		driver      string
		defaultPort int
	}{
		{"postgres", "SQL_X_TEST_POSTGRES", DriverPostgres, 5432},
		{"mysql", "SQL_X_TEST_MYSQL", DriverMySQL, 3306},
		{"mariadb", "SQL_X_TEST_MARIADB", DriverMariaDB, 3306},
		{"sqlserver", "SQL_X_TEST_SQLSERVER", DriverSQLServer, 1433},
		{"oracle", "SQL_X_TEST_ORACLE", DriverOracle, 1521},
	}
	for _, target := range targets {
		t.Run(target.name, func(t *testing.T) {
			runInspectorIntegration(t, target.prefix, target.driver, target.defaultPort)
		})
	}
}

func runInspectorIntegration(t *testing.T, prefix, driver string, defaultPort int) {
	conn := openIntegration(t, prefix, driver, defaultPort)
	inspector, ok := conn.(Inspector)
	if !ok {
		t.Fatalf("%s 连接未实现 Inspector", driver)
	}
	ctx := context.Background()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	table := "sqlx_meta_" + suffix
	indexName := "sqlx_meta_idx_" + suffix
	viewName := "sqlx_meta_view_" + suffix
	defer func() {
		_, _ = conn.Execute(ctx, "DROP VIEW "+viewName)
		_, _ = conn.Execute(ctx, "DROP TABLE "+table)
	}()

	idType := "INTEGER"
	nameColumn := "name VARCHAR(50) NOT NULL DEFAULT 'x'"
	emailType := "VARCHAR(80)"
	if driver == DriverOracle {
		idType = "NUMBER(10)"
		emailType = "VARCHAR2(80)"
		nameColumn = "name VARCHAR2(50) DEFAULT 'x' NOT NULL"
	}
	if driver == DriverSQLServer {
		idType = "INT"
		emailType = "NVARCHAR(80)"
		nameColumn = "name NVARCHAR(50) NOT NULL CONSTRAINT df_sqlx_meta_" + suffix + " DEFAULT 'x'"
	}
	createTable := fmt.Sprintf(
		"CREATE TABLE %s (id %s PRIMARY KEY, %s, email %s)",
		table, idType, nameColumn, emailType,
	)
	mustExecuteIntegration(t, conn, createTable)
	mustExecuteIntegration(t, conn, "CREATE INDEX "+indexName+" ON "+table+"(name)")
	mustExecuteIntegration(t, conn, "CREATE VIEW "+viewName+" AS SELECT name FROM "+table)

	// Databases：Oracle 明确返回不支持，其他驱动应包含当前配置的数据库。
	databases, err := inspector.Databases(ctx)
	if driver == DriverOracle {
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Oracle Databases() 应返回 ErrUnsupported，实际：%v", err)
		}
	} else {
		if err != nil {
			t.Fatalf("Databases() 返回错误：%v", err)
		}
		currentName := os.Getenv(prefix + "_DATABASE")
		found := false
		for _, database := range databases {
			if strings.EqualFold(database.Name, currentName) && database.Current {
				found = true
			}
		}
		if !found {
			t.Fatalf("Databases() 未标记当前数据库 %q：%+v", currentName, databases)
		}
	}

	schemas, err := inspector.Schemas(ctx)
	if err != nil || len(schemas) == 0 {
		t.Fatalf("Schemas() = %+v, err=%v", schemas, err)
	}
	currentSchema, err := inspector.CurrentSchema(ctx)
	if err != nil {
		t.Fatalf("CurrentSchema() 返回错误：%v", err)
	}
	if currentSchema == "" {
		t.Fatal("CurrentSchema() 返回空字符串")
	}
	schemaFound := false
	for _, schema := range schemas {
		if strings.EqualFold(schema.Name, currentSchema) {
			schemaFound = true
			break
		}
	}
	if !schemaFound {
		t.Fatalf("CurrentSchema() = %q，不在 Schemas() 结果中：%+v", currentSchema, schemas)
	}

	tableRelation, ok := findRelation(t, inspector, ctx, RelationTable, table)
	if !ok {
		t.Fatalf("Relations(Table) 中未找到 %s", table)
	}
	viewRelation, ok := findRelation(t, inspector, ctx, RelationView, viewName)
	if !ok {
		t.Fatalf("Relations(View) 中未找到 %s", viewName)
	}
	if tableRelation.Schema == "" || viewRelation.Schema == "" {
		t.Fatalf("关系缺少 schema：table=%+v view=%+v", tableRelation, viewRelation)
	}

	columns, err := inspector.Describe(ctx, tableRelation.Schema, tableRelation.Name)
	if err != nil {
		t.Fatalf("Describe() 返回错误：%v", err)
	}
	if len(columns) != 3 {
		t.Fatalf("Describe() 列数 = %d，期望 3：%+v", len(columns), columns)
	}
	byName := make(map[string]ColumnInfo, len(columns))
	for _, column := range columns {
		byName[strings.ToLower(column.Name)] = column
	}
	id := byName["id"]
	name := byName["name"]
	email := byName["email"]
	if !id.PrimaryKey || id.Nullable || id.Type == "" {
		t.Errorf("主键列元数据不符合预期：%+v", id)
	}
	if name.PrimaryKey || name.Nullable || name.Type == "" || name.Default != nil && *name.Default == "" {
		t.Errorf("非空默认值列元数据不符合预期：%+v", name)
	}
	// Oracle 的 data_default 是 LONG，当前官方驱动无法安全读取，允许为空。
	if driver != DriverOracle && name.Default == nil {
		t.Errorf("非 Oracle 驱动应返回列默认值：%+v", name)
	}
	if email.PrimaryKey || !email.Nullable || email.Default != nil {
		t.Errorf("可空无默认值列元数据不符合预期：%+v", email)
	}

	tableIndexes, err := inspector.Indexes(ctx, tableRelation.Schema, tableRelation.Name)
	if err != nil {
		t.Fatalf("Indexes(表) 返回错误：%v", err)
	}
	explicit := findIndex(tableIndexes, indexName)
	if explicit == nil {
		t.Fatalf("Indexes(表) 未找到显式索引 %s：%+v", indexName, tableIndexes)
	}
	if explicit.Unique || explicit.Primary || len(explicit.Columns) != 1 || !strings.EqualFold(explicit.Columns[0], "name") {
		t.Errorf("显式索引元数据不符合预期：%+v", explicit)
	}

	allIndexes, err := inspector.Indexes(ctx, "", "")
	if err != nil {
		t.Fatalf("Indexes(全部) 返回错误：%v", err)
	}
	if findIndex(allIndexes, indexName) == nil {
		t.Fatalf("Indexes(全部) 未找到显式索引 %s", indexName)
	}
}

func findRelation(t *testing.T, inspector Inspector, ctx context.Context, kind RelationKind, name string) (RelationInfo, bool) {
	t.Helper()
	relations, err := inspector.Relations(ctx, kind)
	if err != nil {
		t.Fatalf("Relations(%d) 返回错误：%v", kind, err)
	}
	for _, relation := range relations {
		if strings.EqualFold(relation.Name, name) {
			return relation, true
		}
	}
	return RelationInfo{}, false
}

func findIndex(indexes []IndexInfo, name string) *IndexInfo {
	for i := range indexes {
		if strings.EqualFold(indexes[i].Name, name) {
			return &indexes[i]
		}
	}
	return nil
}
