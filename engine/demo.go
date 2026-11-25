package engine

import (
	"os"
	"path/filepath"
)

// DemoBaseDir 返回演示环境的根目录：
// 主仓库在 <dir>/repo，worktree 在 <dir>/wt-*，demo-agent 脚本在 <dir>/demo-agent.sh。
// GUI 与 headless daemon 共用同一位置，保证两边看到同一份状态。
func DemoBaseDir() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	return filepath.Join(cache, "hivetty-demo")
}
