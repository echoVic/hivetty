package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Hivetty Test"},
		{"config", "user.email", "test@hivetty.dev"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	initial := strings.Join([]string{
		"line 1",
		"line 2",
		"line 3",
		"line 4",
		"line 5",
		"line 6",
		"line 7",
		"line 8",
		"line 9",
		"line 10",
		"line 11",
		"line 12",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "sample.txt"},
		{"commit", "-m", "initial commit"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestRevertDiffHunkOnlyRevertsTargetHunk(t *testing.T) {
	dir := t.TempDir()
	initTestGitRepo(t, dir)

	// 修改顶部第 2 行与底部第 11 行（形成两个独立 hunk）
	modified := strings.Join([]string{
		"line 1",
		"line TWO edited",
		"line 3",
		"line 4",
		"line 5",
		"line 6",
		"line 7",
		"line 8",
		"line 9",
		"line 10",
		"line ELEVEN edited",
		"line 12",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	firstHunkPatch := strings.Join([]string{
		"--- a/sample.txt",
		"+++ b/sample.txt",
		"@@ -1,4 +1,4 @@",
		" line 1",
		"-line 2",
		"+line TWO edited",
		" line 3",
		" line 4",
		"",
	}, "\n")

	if err := RevertDiffHunk(dir, firstHunkPatch); err != nil {
		t.Fatalf("RevertDiffHunk failed: %v", err)
	}

	gotBytes, err := os.ReadFile(filepath.Join(dir, "sample.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	if strings.Contains(got, "line TWO edited") || !strings.Contains(got, "line 2") {
		t.Fatalf("第一处改动块应已真实还原回 line 2:\n%s", got)
	}
	if !strings.Contains(got, "line ELEVEN edited") {
		t.Fatalf("第二处改动块应保持保留状态:\n%s", got)
	}
}

func TestCommitWorkspaceChangesCreatesCommitAndReturnsHash(t *testing.T) {
	dir := t.TempDir()
	initTestGitRepo(t, dir)

	if _, err := CommitWorkspaceChanges(dir, "empty commit"); err == nil {
		t.Fatal("工作区无改动时应返回错误")
	}

	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("hello hivetty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hash, err := CommitWorkspaceChanges(dir, "feat: add feature file")
	if err != nil {
		t.Fatalf("CommitWorkspaceChanges failed: %v", err)
	}
	if len(hash) < 6 {
		t.Fatalf("期望返回有效提交短 hash，实际 %q", hash)
	}

	logOut, err := exec.Command("git", "-C", dir, "log", "-1", "--pretty=%s").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(logOut)) != "feat: add feature file" {
		t.Fatalf("提交说明异常: %q", string(logOut))
	}
}
