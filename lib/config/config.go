// Package config 是 firepaas agentd 对 hypeman 配置类型的 lib 级入口。
//
// M0.4 spike 结论（见 firepaas internal/agent/README.md）：
// hypeman 的 Config 目前位于 cmd/api/config，导致只想要 runtime 能力的 agent
// 必须 import cmd/api。本包先用类型别名提供稳定的 lib/config 入口；后续
// upstream 把 cmd/api/config 的实现真正迁移到 lib/config 后，删除这里的
// forward，导入方无需改动。
package config

import (
	"os"

	apiConfig "github.com/kernel/hypeman/cmd/api/config"
)

// Config 是 hypeman 服务器配置。类型别名保证 agent 传入
// lib/network.NewManager 等构造器时类型完全一致。
type Config = apiConfig.Config

// Load 读取配置；configPath 为空时优先使用 CONFIG_PATH 环境变量，
// 仍为空时使用平台默认路径（与 hypeman cmd/api 的行为一致）。
func Load(configPath string) (*Config, error) {
	if configPath == "" {
		configPath = os.Getenv("CONFIG_PATH")
	}
	return apiConfig.Load(configPath)
}

// GetDefaultConfigPaths 返回平台默认配置路径。
func GetDefaultConfigPaths() []string {
	return apiConfig.GetDefaultConfigPaths()
}
