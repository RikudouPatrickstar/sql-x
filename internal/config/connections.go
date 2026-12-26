package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ConnectionNames 返回指定配置文件中的全部命名连接，按名称排序。configPath
// 为空表示启动时没有加载配置文件，此时返回空列表而不是错误。
func ConnectionNames(configPath string) ([]string, error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, nil
	}
	cfg, err := loadConfigFile(configPath, true)
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(cfg.Connections)), nil
}

// ResolveNamed 从已加载的配置文件解析一个命名连接。它不使用启动时的命令行
// 连接覆盖，也不受此前 \use 临时切换的影响，从而保证 \connect 总是回到配置
// 文件中的完整目标。
func ResolveNamed(configPath, name string) (*Settings, error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, fmt.Errorf("当前会话未加载配置文件，无法切换到命名连接 %q", name)
	}
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("连接名称不能为空")
	}
	return Resolve(Overrides{
		ConfigPath:    configPath,
		ConfigPathSet: true,
		Connection:    name,
		ConnectionSet: true,
	}, nil, nil)
}
