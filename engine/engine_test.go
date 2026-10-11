package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitAndWorktrees(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := orch.InitDemoRepo(); err != nil {
		t.Fatal(err)
	}

	// 幂等：重复初始化不报错
	if err := orch.InitDemoRepo(); err != nil {
		t.Fatalf("InitDemoRepo 应幂等: %v", err)
	}

	// seed 文件存在
	for _, f := range []string{"README.md", "main.go", "go.mod"} {
		if _, err := os.Stat(filepath.Join(repo, f)); err != nil {
			t.Errorf("缺少 seed 文件 %s: %v", f, err)
		}
	}

	specs := []TaskSpec{
		{ID: "task-1", Name: "修复登录 Bug", Branch: "feat/task-1", Command: []string{"bash", "demo-agent.sh", "修复登录 Bug"}},
		{ID: "task-2", Name: "新增支付回调", Branch: "feat/task-2", Command: []string{"bash", "demo-agent.sh", "新增支付回调"}},
	}
	tasks, err := orch.CreateWorktrees(specs)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("期望 2 个任务，得到 %d", len(tasks))
	}

	for _, tk := range tasks {
		if _, err := os.Stat(filepath.Join(tk.Dir, ".git")); err != nil {
			t.Errorf("worktree %s 缺少 .git: %v", tk.ID, err)
		}
		out, err := exec.Command("git", "-C", tk.Dir, "branch", "--show-current").Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(out)); got != tk.Branch {
			t.Errorf("worktree %s 分支应为 %s，实际 %s", tk.ID, tk.Branch, got)
		}
	}

	// 幂等：再次创建不报错、不重复
	if _, err := orch.CreateWorktrees(specs); err != nil {
		t.Fatalf("CreateWorktrees 应幂等: %v", err)
	}
}

func TestDemoAgentRuns(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := orch.InitDemoRepo(); err != nil {
		t.Fatal(err)
	}

	scriptDir := filepath.Join(base, "bin")
	script, err := WriteDemoAgent(scriptDir)
	if err != nil {
		t.Fatal(err)
	}

	tasks, err := orch.CreateWorktrees([]TaskSpec{
		{ID: "task-1", Name: "加个函数", Branch: "feat/task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script, "加个函数")
	cmd.Dir = tasks[0].Dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("demo-agent 运行失败: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "任务完成") {
		t.Errorf("demo-agent 未正常完成，输出：\n%s", out)
	}

	// agent 应真的改了 worktree 里的 main.go
	data, err := os.ReadFile(filepath.Join(tasks[0].Dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "multiply") {
		t.Error("worktree 中的 main.go 应包含 agent 新增的 multiply 函数")
	}
}
