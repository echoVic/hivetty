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

func TestListBaseBranchesAndCreateWorktreeFromCustomBranch(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := orch.InitDemoRepo(); err != nil {
		t.Fatal(err)
	}

	// 新建一个分支 release/v2 并写入独立提交，然后切回 feat/cur
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.com",
			"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v 失败: %v\n%s", args, err, out)
		}
	}
	runGit("checkout", "-b", "release/v2")
	if err := os.WriteFile(filepath.Join(repo, "release-v2.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "release-v2.txt")
	runGit("commit", "-m", "release v2")
	runGit("checkout", "-b", "feat/cur", "main")

	branches, defBranch, curBranch := ListBaseBranches(repo)
	if defBranch != "main" {
		t.Fatalf("defBranch 期望 main，实际 %q", defBranch)
	}
	if curBranch != "feat/cur" {
		t.Fatalf("curBranch 期望 feat/cur，实际 %q", curBranch)
	}
	if len(branches) < 3 || branches[0] != "main" || branches[1] != "feat/cur" {
		t.Fatalf("分支排序异常（应为 default -> current -> rest），实际: %v", branches)
	}

	// 基于 release/v2 创建 worktree，应包含 release-v2.txt
	tasks, err := orch.CreateWorktrees([]TaskSpec{
		{ID: "wt-rel", Name: "基于 release/v2", Branch: "fix/v2-hotfix", BaseBranch: "release/v2"},
	})
	if err != nil {
		t.Fatalf("基于 release/v2 创建 worktree 失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tasks[0].Dir, "release-v2.txt")); err != nil {
		t.Fatalf("新 worktree 应基于 release/v2 分支创建，缺少 release-v2.txt: %v", err)
	}

	// 不存在的基础分支应返回明确错误
	if _, err := orch.CreateWorktrees([]TaskSpec{
		{ID: "wt-bad", Name: "bad", Branch: "fix/bad", BaseBranch: "no-such-branch"},
	}); err == nil || !strings.Contains(err.Error(), "no-such-branch") {
		t.Fatalf("不存在的基础分支应返回错误，实际 err=%v", err)
	}
}
