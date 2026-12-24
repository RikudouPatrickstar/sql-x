// Command sql-x 对数据库执行 SQL 并导出查询结果。
package main

import (
	"context"
	"os"

	"sql-x/internal/app"
)

// version 可由构建参数 -ldflags "-X main.version=x.y.z" 覆盖。
var version = "dev"

func main() {
	code := app.Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, version)
	os.Exit(code)
}
