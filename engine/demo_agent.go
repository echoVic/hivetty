package engine

import (
	_ "embed"
	"os"
	"path/filepath"
)

//go:embed scripts/demo-agent.sh
var demoAgentScript []byte

// WriteDemoAgent 把内置的模拟 agent 脚本写到 dir 下并返回其路径。
// 脚本可执行权限已设置，agentor 通过它演示"并行 agent 各自改代码"。
func WriteDemoAgent(dir string) (string, error) {
	path := filepath.Join(dir, "demo-agent.sh")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, demoAgentScript, 0o755); err != nil {
		return "", err
	}
	return path, nil
}
