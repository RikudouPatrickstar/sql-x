package db

import (
	"context"
	"fmt"
)

// 这些占位实现会在对应的数据库适配器完成后移除。

func openPostgres(_ context.Context, _ Config) (Connection, error) {
	return nil, fmt.Errorf("postgres 适配器尚未实现")
}

func openMySQL(_ context.Context, _ Config) (Connection, error) {
	return nil, fmt.Errorf("mysql 适配器尚未实现")
}

func openSQLServer(_ context.Context, _ Config) (Connection, error) {
	return nil, fmt.Errorf("sqlserver 适配器尚未实现")
}

func openOracle(_ context.Context, _ Config) (Connection, error) {
	return nil, fmt.Errorf("oracle 适配器尚未实现")
}
