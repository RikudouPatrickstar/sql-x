package db

import (
	"context"
	"strings"
	"testing"
)

func TestSQLiteCursorStreamingAndEarlyClose(t *testing.T) {
	conn := openMemorySQLite(t)
	ctx := context.Background()

	execSQL(t, conn, `CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)`)
	execSQL(t, conn, `INSERT INTO items (id, name) WITH RECURSIVE cnt(x) AS (
		VALUES (1)
		UNION ALL
		SELECT x + 1 FROM cnt WHERE x < 500
	) SELECT x, printf('name-%d', x) FROM cnt`)

	cursor, err := conn.Query(ctx, `SELECT id, name FROM items ORDER BY id`)
	if err != nil {
		t.Fatalf("Query 失败：%v", err)
	}
	if !cursor.HasRowSet() {
		t.Fatal("SELECT 游标应报告有行集")
	}
	if got := strings.Join(cursor.Columns(), ","); got != "id,name" {
		t.Fatalf("列 = %q，期望 id,name", got)
	}
	if got := strings.Join(cursor.ColumnTypes(), ","); got != "INTEGER,TEXT" {
		t.Fatalf("列类型 = %q，期望 INTEGER,TEXT", got)
	}
	row, ok, err := cursor.Next()
	if err != nil || !ok {
		t.Fatalf("读取第一行失败：ok=%v err=%v", ok, err)
	}
	if len(row) != 2 || row[0].Text != "1" || row[1].Text != "name-1" {
		t.Fatalf("第一行不符合预期：%+v", row)
	}
	// 提前关闭游标后，单连接 SQLite 仍应能执行下一条查询。
	if err := cursor.Close(); err != nil {
		t.Fatalf("关闭游标失败：%v", err)
	}
	if _, ok, err := cursor.Next(); err != nil || ok {
		t.Fatalf("关闭后的游标不应继续返回行：ok=%v err=%v", ok, err)
	}

	count := execSQL(t, conn, `SELECT COUNT(*) FROM items`)
	if len(count.Rows) != 1 || count.Rows[0][0].Text != "500" {
		t.Fatalf("提前关闭游标后查询计数失败：%+v", count)
	}

	// 非行集语句通过 Query 返回受影响的游标，并由 DrainCursor 恢复为 Result。
	updateCursor, err := conn.Query(ctx, `UPDATE items SET name = 'changed' WHERE id <= 3`)
	if err != nil {
		t.Fatalf("Query UPDATE 失败：%v", err)
	}
	if updateCursor.HasRowSet() {
		t.Fatal("UPDATE 游标不应报告行集")
	}
	affected, ok := updateCursor.RowsAffected()
	if !ok || affected != 3 {
		t.Fatalf("UPDATE 受影响行数 = (%d, %v)，期望 (3, true)", affected, ok)
	}
	if _, ok, err := updateCursor.Next(); err != nil || ok {
		t.Fatalf("无行集游标不应返回行：ok=%v err=%v", ok, err)
	}
	_ = updateCursor.Close()
	updateResult, err := DrainCursor(updateCursor)
	if err != nil {
		t.Fatalf("DrainCursor 无行集结果失败：%v", err)
	}
	if updateResult.HasRowSet() || !updateResult.HasRowsAffected || updateResult.RowsAffected != 3 {
		t.Fatalf("无行集结果应保留受影响行数：%+v", updateResult)
	}
	if len(updateCursor.ColumnTypes()) != 0 || len(updateResult.ColumnTypes) != 0 {
		t.Fatalf("无行集游标与结果不应包含列类型：cursor=%v result=%v", updateCursor.ColumnTypes(), updateResult.ColumnTypes)
	}

	empty, err := conn.Query(ctx, `SELECT id, name FROM items WHERE 0`)
	if err != nil {
		t.Fatalf("Query 空结果失败：%v", err)
	}
	emptyResult, err := DrainCursor(empty)
	if err != nil {
		t.Fatalf("DrainCursor 空结果失败：%v", err)
	}
	if !emptyResult.HasRowSet() || len(emptyResult.Columns) != 2 || len(emptyResult.Rows) != 0 {
		t.Fatalf("空结果集应保留列结构且没有行：%+v", emptyResult)
	}
	if got := strings.Join(emptyResult.ColumnTypes, ","); got != "INTEGER,TEXT" {
		t.Fatalf("空结果集列类型 = %q，期望 INTEGER,TEXT", got)
	}
}
