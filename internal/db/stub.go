package db

import (
	"context"
	"fmt"
)

// 该占位实现会在 Oracle 适配器完成后移除。

func openOracle(_ context.Context, _ Config) (Connection, error) {
	return nil, fmt.Errorf("oracle 适配器尚未实现")
}
