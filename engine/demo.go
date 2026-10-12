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
	return filepath.Join(cache, "agentor-demo")
}

// SetupDemoTasks 一键准备演示环境（幂等）：
//  1. 初始化演示仓库
//  2. 写入内置 demo-agent 脚本
//  3. 创建两个并行 worktree 任务（各自新分支）
//
// 返回可直接 Add/Start 到 Runner 的任务列表。演示环境放在默认目录。
func SetupDemoTasks() ([]Task, error) {
	return SetupDemoTasksIn(DemoBaseDir())
}

// SetupDemoTasksIn 与 SetupDemoTasks 相同，但把演示环境放在 base 目录
// （主仓库在 base/repo，worktree 在 base/wt-*）。
func SetupDemoTasksIn(base string) ([]Task, error) {
	orch, err := New(filepath.Join(base, "repo"))
	if err != nil {
		return nil, err
	}
	script, err := WriteDemoAgent(base)
	if err != nil {
		return nil, err
	}
	specs := []TaskSpec{
		{ID: "task-1", Name: "修复登录 Bug", Branch: "feat/task-1", Command: []string{"bash", script, "修复登录 Bug"}},
		{ID: "task-2", Name: "新增支付回调", Branch: "feat/task-2", Command: []string{"bash", script, "新增支付回调"}},
	}
	tasks, err := orch.CreateWorktrees(specs)
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		tasks[i].Agent = "demo"
	}
	return tasks, nil
}
