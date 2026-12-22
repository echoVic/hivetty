package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 远端和本机对同一个仓库应得出一样的 Diff。
func TestSSHDiffMatchesLocal(t *testing.T) {
	home, _ := useFakeRemote(t, "")
	repo := filepath.Join(home, "it's a $(repo)")
	if err := os.Rename(newGitRepoForSessions(t), repo); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	base := DetectDefaultBranch(repo)
	git("checkout", "-q", "-b", "feat/x")
	writeRemote(t, repo, "committed.txt", "a\nb\n", 0o644)
	git("add", "-A")
	git("commit", "-qm", "c")
	writeRemote(t, repo, "committed.txt", "a\nc\n", 0o644)
	writeRemote(t, repo, "staged.txt", "s\n", 0o644)
	git("add", "staged.txt")
	writeRemote(t, repo, "sub/new file.txt", "n\nm", 0o644)
	if err := os.WriteFile(filepath.Join(repo, "bin"), []byte{0, 1, 2}, 0o644); err != nil {
		t.Fatal(err)
	}

	want, err := CollectDiffAgainst(repo, "feat/x", base)
	if err != nil {
		t.Fatal(err)
	}
	// 从子目录看，结果也是整个仓库的。
	for _, dir := range []string{"~/it's a $(repo)", repo + "/sub"} {
		got, err := SSHDiff(context.Background(), "dev", dir)
		if err != nil {
			t.Fatal(err)
		}
		if got.Branch != "feat/x" || got.BaseBranch != base || got.Add != want.Add || got.Del != want.Del || got.Text != want.Text || len(got.Files) != len(want.Files) || len(got.Files) < 4 {
			t.Errorf("%s：远端 %+v\n本机 %+v", dir, got, want)
		}
	}
	writeRemote(t, repo, "说明.md", "中文\n", 0o644)
	got, err := SSHDiff(context.Background(), "dev", repo)
	if err != nil || !strings.Contains(got.Text, "+++ b/说明.md\n") {
		t.Errorf("中文文件名: %v %q", err, got.Text)
	}
	if out, _ := exec.Command("git", "-C", repo, "status", "--porcelain").Output(); !strings.Contains(string(out), "A  staged.txt") {
		t.Errorf("采集改动了仓库: %s", out)
	}
}

func TestSSHDiffUsesRemoteBaseAndExplainsFailures(t *testing.T) {
	home, _ := useFakeRemote(t, "")
	origin := newGitRepoForSessions(t)
	base := DetectDefaultBranch(origin)
	repo := filepath.Join(home, "clone")
	if out, err := exec.Command("sh", "-c", `git clone -q "$1" "$2" && cd "$2" && git checkout -q -b feat && git branch -q -D "$3"`, "sh", origin, repo, base).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got, err := SSHDiff(context.Background(), "dev", "~/clone"); err != nil || got.BaseBranch != "origin/"+base {
		t.Errorf("没有本地基线时应用 origin 的: %+v %v", got, err)
	}
	for dir, want := range map[string]string{"": "不是 Git 仓库", "~/missing": "没有目录 ~/missing"} {
		if _, err := SSHDiff(context.Background(), "dev", dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", dir, err)
		}
	}
}
