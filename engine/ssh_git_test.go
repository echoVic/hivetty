package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRemoteRepo(t *testing.T) (home, repo string, git func(args ...string) string) {
	t.Helper()
	home, _ = useFakeRemote(t, "")
	repo = filepath.Join(home, "work")
	if err := os.Rename(newGitRepoForSessions(t), repo); err != nil {
		t.Fatal(err)
	}
	git = func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("config", "user.name", "t")
	git("config", "user.email", "t@t")
	git("checkout", "-q", "-b", "feat/x")
	return home, repo, git
}

func TestSSHCommit(t *testing.T) {
	home, repo, git := newRemoteRepo(t)
	ctx := context.Background()
	// 会读标准输入的 hook 不能把剩下的脚本吃掉。
	writeRemote(t, repo, ".git/hooks/pre-commit", "#!/bin/sh\ncat >/dev/null\n[ ! -e reject ] || { echo 'lint: 不通过'; exit 1; }\n", 0o755)
	writeRemote(t, repo, "sub/a.txt", "a\n", 0o644)
	msg := "修复 it's $(touch \"$HOME/pwned\") `x` \\n!\n\n第二段"
	if _, err := SSHCommit(ctx, "dev", "~/work", "main-was-here", msg); err == nil || !strings.Contains(err.Error(), "切换了分支") {
		t.Errorf("分支不同应拒绝: %v", err)
	}
	if out := git("status", "--porcelain"); !strings.HasPrefix(out, "??") {
		t.Errorf("拒绝时不应暂存: %s", out)
	}
	hash, err := SSHCommit(ctx, "dev", "~/work/sub", "feat/x", msg)
	if err != nil || hash != git("rev-parse", "--short", "HEAD") {
		t.Fatalf("hash %q %v", hash, err)
	}
	if got := git("log", "-1", "--format=%B"); got != msg {
		t.Errorf("提交说明 %q", got)
	}
	if _, err := os.Stat(filepath.Join(home, "pwned")); err == nil {
		t.Error("提交说明被当成命令执行了")
	}
	if _, err := SSHCommit(ctx, "dev", "~/work", "feat/x", "again"); err == nil || !strings.Contains(err.Error(), "没有可提交") {
		t.Errorf("没有改动: %v", err)
	}
	writeRemote(t, repo, "reject", "", 0o644)
	if _, err := SSHCommit(ctx, "dev", "~/work", "feat/x", "bad"); err == nil || !strings.Contains(err.Error(), "lint: 不通过") {
		t.Errorf("hook 拒绝时应带上原因: %v", err)
	}
}

func TestSSHRevertHunk(t *testing.T) {
	_, repo, git := newRemoteRepo(t)
	ctx := context.Background()
	writeRemote(t, repo, "a.txt", "one\ntwo\n", 0o644)
	git("add", "-A")
	git("commit", "-qm", "a")
	writeRemote(t, repo, "a.txt", "one\n2\\n'!\n", 0o644)
	patch := "--- a/a.txt\n+++ b/a.txt\n@@ -1,2 +1,2 @@\n one\n-two\n+2\\n'!\n"
	if err := SSHRevertHunk(ctx, "dev", "~/work", patch); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(repo, "a.txt")); got != "one\ntwo\n" {
		t.Errorf("还原后 %q", got)
	}
	if err := SSHRevertHunk(ctx, "dev", "~/work", patch); err == nil || !strings.Contains(err.Error(), "还原改动块失败") {
		t.Errorf("对不上的改动块应报错: %v", err)
	}

	for _, content := range []string{"x\n++ y\n", "x\n\n", "没有结尾换行"} {
		f := writeRemote(t, repo, "new file.txt", content, 0o644)
		p, _ := formatUntrackedPatch("new file.txt", []byte(content))
		writeRemote(t, repo, "new file.txt", content+"agent 又写了", 0o644)
		if err := SSHRevertHunk(ctx, "dev", "~/work", p); err == nil || !strings.Contains(err.Error(), "已经变了") {
			t.Errorf("%q 变过的新文件不能删: %v", content, err)
		}
		writeRemote(t, repo, "new file.txt", content, 0o644)
		if err := SSHRevertHunk(ctx, "dev", "~/work", p); err != nil {
			t.Errorf("%q: %v", content, err)
		}
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%q 新文件应删除: %v", content, err)
		}
	}
	outside := writeRemote(t, filepath.Dir(repo), "outside.txt", "x\n", 0o644)
	_ = SSHRevertHunk(ctx, "dev", "~/work", "--- /dev/null\n+++ b/../outside.txt\n@@ -0,0 +1,1 @@\n+x\n")
	if _, err := os.Stat(outside); err != nil {
		t.Error("删了仓库外的文件")
	}
}

func TestSSHCreatePullRequest(t *testing.T) {
	home, _, git := newRemoteRepo(t)
	ctx := context.Background()
	bare := filepath.Join(home, "origin.git")
	git("init", "-q", "--bare", bare)
	git("remote", "add", "origin", bare)
	create := func(branch, base string) (*PRStatus, error) {
		return SSHCreatePullRequest(ctx, "dev", "~/work", branch, "标题 'q'", "正文\n$(x)", base)
	}
	if _, err := create("main", "origin/main"); err == nil || !strings.Contains(err.Error(), "独立开发分支") {
		t.Errorf("基线分支应拒绝: %v", err)
	}
	gh := filepath.Join(home, ".local/bin/gh")
	t.Setenv("PATH", filepath.Dir(gh)+":"+os.Getenv("PATH")) // 别用到本机真的 gh
	writeRemote(t, home, ".local/bin/gh", "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' \"$@\" > \"$HOME/gh-args\"\necho Creating\necho https://git.corp.example/o/r/pull/42\n", 0o755)
	pr, err := create("feat/x", "origin/main")
	if err != nil || pr.Number != 42 || pr.URL != "https://git.corp.example/o/r/pull/42" {
		t.Fatalf("%+v %v", pr, err)
	}
	if got := mustRead(t, filepath.Join(home, "gh-args")); got != "pr\ncreate\n--title\n标题 'q'\n--body\n正文\n$(x)\n--base\nmain\n" {
		t.Errorf("gh 参数 %q", got)
	}
	if out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "feat/x").Output(); err != nil || strings.TrimSpace(string(out)) != git("rev-parse", "HEAD") {
		t.Errorf("分支没有推送: %s %v", out, err)
	}
	if err := os.WriteFile(gh, []byte("#!/bin/sh\necho 'not logged in' >&2; exit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := create("feat/x", "main"); err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("gh 失败应带上原因: %v", err)
	}
}

// 只有远端 agent 在等输入或干活时才能把批注贴过去。
func TestSSHSendBackNeedsRemoteAgent(t *testing.T) {
	m, _ := newSSHTestManager(t)
	w := createSSH(t, m)
	report := func(status string) {
		t.Helper()
		before, _ := w.PTY().ProgramStatus()
		if _, err := w.PTY().Write([]byte("printf '\\033]7501;" + status + "\\033\\\\'\n")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, "状态 "+status, func() bool {
			ps, _ := w.PTY().ProgramStatus()
			return ps != nil && (before == nil || ps.UpdatedAt.After(before.UpdatedAt))
		})
	}
	send := func() error {
		_, err := m.SendBack(w.ID, []SendBackComment{{File: "a.go", Line: 3, Body: "REVIEWMARK"}}, "", false)
		return err
	}
	for _, status := range []string{"state=working:app=mybuild", "state=blocked:kind=permission:app=claude-code"} {
		report(status)
		if err := send(); !errors.Is(err, ErrNoRemoteAgent) {
			t.Errorf("%s: %v", status, err)
		}
	}
	report("state=working:app=claude-code")
	if err := send(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "批注", func() bool { return strings.Contains(string(w.PTY().Scrollback()), "REVIEWMARK") })
}
