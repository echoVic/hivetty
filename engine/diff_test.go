package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// setupDiffEnv 初始化一个带 worktree 的演示环境，返回 orch 与任务。
// 幂等：用独立目录避免污染共享演示缓存。
func setupDiffEnv(t *testing.T) (*Orchestrator, Task) {
	t.Helper()
	dir := t.TempDir()
	orch, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tasks, err := orch.CreateWorktrees([]TaskSpec{
		{ID: "t1", Name: "测试任务", Branch: "feat/t1", Command: []string{"true"}},
	})
	if err != nil {
		t.Fatalf("CreateWorktrees: %v", err)
	}
	return orch, tasks[0]
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_PAGER=cat")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func TestCollectDiffWorkingTree(t *testing.T) {
	_, tk := setupDiffEnv(t)

	// 模拟 agent：新建 + 修改文件（不提交，demo-agent 的典型形态）
	writeFile(t, filepath.Join(tk.Dir, "pay.go"), "package main\n\n// callback stub\n")
	mainGo := "package main\n\n// add 把两个整数相加。\nfunc add(a, b int) int { return a + b }\n\n// multiply 新增\nfunc multiply(a, b int) int { return a * b }\n\nfunc main() { println(add(1, 2)) }\n"
	writeFile(t, filepath.Join(tk.Dir, "main.go"), mainGo)

	res, err := CollectDiff(tk.Dir, tk.Branch)
	if err != nil {
		t.Fatalf("CollectDiff: %v", err)
	}
	if res.Add == 0 {
		t.Fatalf("期望有新增行，得到 add=%d", res.Add)
	}
	if len(res.Files) < 2 {
		t.Fatalf("期望至少 2 个文件，得到 %v", res.Files)
	}
	if !strings.Contains(res.Text, "pay.go") {
		t.Fatalf("diff 文本应包含 pay.go")
	}
	if !strings.Contains(res.Text, "+// callback stub") {
		t.Fatalf("未跟踪文件 diff 应包含新增行内容:\n%s", res.Text)
	}
	if res.TaskID != "" {
		// TaskID 由调用方（daemon）填充，CollectDiff 本身不填
		t.Fatalf("CollectDiff 不应填 TaskID")
	}
}

func TestCollectDiffCommitted(t *testing.T) {
	_, tk := setupDiffEnv(t)

	writeFile(t, filepath.Join(tk.Dir, "README.md"), "# 已提交改动\n")
	gitCmd(t, tk.Dir, "add", ".")
	gitCmd(t, tk.Dir, "commit", "-m", "feat: committed change")
	gitCmd(t, tk.Dir, "checkout", "-B", tk.Branch) // 确保分支存在（worktree add -b 已建）

	res, err := CollectDiff(tk.Dir, tk.Branch)
	if err != nil {
		t.Fatalf("CollectDiff: %v", err)
	}
	// 相对 main 应有提交改动
	found := false
	for _, f := range res.Files {
		if f.Path == "README.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("已提交改动应出现在 diff 中: %v", res.Files)
	}
	if !strings.Contains(res.Text, "已提交改动") {
		t.Fatalf("diff 文本应包含已提交内容")
	}
}

func TestMergeBranch(t *testing.T) {
	orch, tk := setupDiffEnv(t)

	writeFile(t, filepath.Join(tk.Dir, "feature.txt"), "feature content\n")
	gitCmd(t, tk.Dir, "add", ".")
	gitCmd(t, tk.Dir, "commit", "-m", "feat: add feature")

	out, err := orch.MergeBranch(tk)
	if err != nil {
		t.Fatalf("MergeBranch: %v", err)
	}
	if !strings.Contains(out, "feature.txt") {
		t.Fatalf("merge 输出应包含合并文件: %s", out)
	}
	// 主仓库 main 应包含该文件
	if _, err := os.Stat(filepath.Join(orch.RepoDir(), "feature.txt")); err != nil {
		t.Fatalf("main 上应存在 feature.txt: %v", err)
	}
	// 重复合并应报"已是最新"
	if _, err := orch.MergeBranch(tk); err == nil {
		t.Fatalf("重复合并应报错（Already up to date）")
	}
}

func TestMergeBranchDirtyRepo(t *testing.T) {
	orch, tk := setupDiffEnv(t)
	writeFile(t, filepath.Join(tk.Dir, "feature.txt"), "x\n")
	gitCmd(t, tk.Dir, "add", ".")
	gitCmd(t, tk.Dir, "commit", "-m", "feat: x")

	// 弄脏主仓库
	writeFile(t, filepath.Join(orch.RepoDir(), "dirty.txt"), "dirty\n")
	if _, err := orch.MergeBranch(tk); err == nil {
		t.Fatalf("主仓库 dirty 时应拒绝合并")
	}
}

func TestParseVerdict(t *testing.T) {
	cases := map[string]Verdict{
		"approve":  VerdictApproved,
		"APPROVE":  VerdictApproved,
		"ok":       VerdictApproved,
		"reject":   VerdictRejected,
		"no":       VerdictRejected,
		"":         VerdictNone,
		"  pass  ": VerdictApproved,
	}
	for in, want := range cases {
		got, err := ParseVerdict(in)
		if err != nil {
			t.Fatalf("ParseVerdict(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("ParseVerdict(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := ParseVerdict("maybe"); err == nil {
		t.Fatalf("非法结论应报错")
	}
}

func TestSplitDiffByFile(t *testing.T) {
	text := "diff --git a/main.go b/main.go\nindex 123..456 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,3 +1,5 @@\n func add(a, b int) int {\n+// multiply 注释\n+func multiply() {}\n-\n"
	text += "\ndiff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -2,2 +2,4 @@\n+## 新章节\n"
	text += "\ndiff --git \"a/space dir/x.go\" \"b/space dir/x.go\"\n@@ -1 +1 @@\n-x\n+x2\n"

	files := []DiffFile{
		{Path: "main.go", Add: 2, Del: 1},
		{Path: "README.md", Add: 1},
		{Path: "space dir/x.go", Add: 1, Del: 1},
	}
	got := splitDiffByFile(files, text)
	for _, want := range []struct{ path, has string }{
		{"main.go", "+// multiply 注释"},
		{"main.go", "@@ -1,3 +1,5 @@"},
		{"README.md", "+## 新章节"},
		{"space dir/x.go", "-x"},
	} {
		var f *DiffFile
		for i := range got {
			if got[i].Path == want.path {
				f = &got[i]
			}
		}
		if f == nil {
			t.Fatalf("缺少文件 %s", want.path)
		}
		if !strings.Contains(f.Content, want.has) {
			t.Fatalf("%s 内容缺少 %q:\n%s", want.path, want.has, f.Content)
		}
	}
	// 同名文件多段（工作区+已提交）应拼接在同一 Content 里
	multi := "diff --git a/a.go b/a.go\n+1\n" + "\ndiff --git a/a.go b/a.go\n+2\n"
	got2 := splitDiffByFile([]DiffFile{{Path: "a.go"}}, multi)
	if !strings.Contains(got2[0].Content, "+1") || !strings.Contains(got2[0].Content, "+2") {
		t.Fatalf("同名多段未拼接: %q", got2[0].Content)
	}
}

func TestDiffPath(t *testing.T) {
	cases := map[string]string{
		"diff --git a/main.go b/main.go":                    "main.go",
		`diff --git "a/space dir/x.go" "b/space dir/x.go"`: "space dir/x.go",
	}
	for h, want := range cases {
		if got := diffPath(h); got != want {
			t.Fatalf("diffPath(%q) = %q, want %q", h, got, want)
		}
	}
	if diffPath("not a header") != "" {
		t.Fatalf("非头部行应返回空")
	}
}

func TestCollectDiffStatAndMasterDefaultBranch(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "master-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "init", "-b", "master")
	gitCmd(t, repo, "config", "user.email", "t@example.com")
	gitCmd(t, repo, "config", "user.name", "t")
	writeFile(t, filepath.Join(repo, "app.go"), "package main\nfunc main() {}\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "init master")

	if got := DetectDefaultBranch(repo); got != "master" {
		t.Fatalf("DetectDefaultBranch = %q, want master", got)
	}

	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := orch.CreateWorktrees([]TaskSpec{
		{ID: "wtm", Name: "master 测试", Branch: "feat/master-test", BaseBranch: "master", Command: []string{"true"}},
	})
	if err != nil {
		t.Fatalf("CreateWorktrees: %v", err)
	}
	tk := tasks[0]

	// 1) 已提交改动（相对 master）
	writeFile(t, filepath.Join(tk.Dir, "app.go"), "package main\nfunc main() { println(1) }\n")
	gitCmd(t, tk.Dir, "add", "app.go")
	gitCmd(t, tk.Dir, "commit", "-m", "feat: update app")

	// 2) 未提交改动（同一文件）+ 3) 未跟踪文件
	writeFile(t, filepath.Join(tk.Dir, "app.go"), "package main\nfunc main() { println(1) }\n// extra\n")
	writeFile(t, filepath.Join(tk.Dir, "new.txt"), "line1\nline2\n")

	res, err := CollectDiffAgainst(tk.Dir, tk.Branch, "master")
	if err != nil {
		t.Fatalf("CollectDiffAgainst: %v", err)
	}
	if res.BaseBranch != "master" || res.Add == 0 || !strings.Contains(res.Text, "new.txt") {
		t.Fatalf("CollectDiffAgainst 结果异常: %+v", res)
	}

	stat, err := CollectDiffStat(tk.Dir, "master")
	if err != nil {
		t.Fatalf("CollectDiffStat: %v", err)
	}
	// app.go 在已提交和工作区都出现，去重后 Files 应为 2（app.go + new.txt）
	if stat.Files != 2 || stat.Add < 3 {
		t.Fatalf("CollectDiffStat 结果异常: %+v", stat)
	}

	out, err := orch.MergeBranchTo(tk, "master")
	if err != nil {
		t.Fatalf("MergeBranchTo(master): %v (%s)", err, out)
	}
	if _, err := os.Stat(filepath.Join(repo, "new.txt")); err != nil {
		t.Fatalf("master 上应存在合并文件 new.txt: %v", err)
	}
}
