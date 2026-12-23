package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clonedRepo 造一个远端仓库和它的克隆，push 在远端 main 上再加一个提交。
func clonedRepo(t *testing.T) (clone string, git func(dir string, args ...string) string, push func()) {
	t.Helper()
	root := t.TempDir()
	git = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed, origin := filepath.Join(root, "seed"), filepath.Join(root, "origin.git")
	clone = filepath.Join(root, "clone")
	git(root, "init", "-q", "-b", "main", seed)
	git(seed, "commit", "-q", "--allow-empty", "-m", "init")
	git(root, "clone", "-q", "--bare", seed, origin)
	git(root, "clone", "-q", origin, clone)
	git(seed, "remote", "add", "origin", origin)
	return clone, git, func() {
		git(seed, "commit", "-q", "--allow-empty", "-m", "more")
		git(seed, "push", "-q", "origin", "main")
	}
}

func TestFetchForBaseUpdatesUpstreamStatus(t *testing.T) {
	clone, git, push := clonedRepo(t)
	if st := CompareUpstream(clone, "main"); st != (UpstreamStatus{Upstream: "origin/main"}) {
		t.Fatalf("刚克隆应一致: %+v", st)
	}
	push()
	push()
	before := git(clone, "rev-parse", "main")
	if remote, err := FetchForBase(context.Background(), clone, "main"); err != nil || remote != "origin" {
		t.Fatalf("获取远端: %q %v", remote, err)
	}
	if got := git(clone, "rev-parse", "main"); got != before {
		t.Fatal("获取远端不该动本地分支")
	}
	git(clone, "commit", "-q", "--allow-empty", "-m", "local")
	if st := CompareUpstream(clone, "main"); st != (UpstreamStatus{Upstream: "origin/main", Ahead: 1, Behind: 2}) {
		t.Fatalf("应领先 1、落后 2: %+v", st)
	}
	git(clone, "branch", "topic")
	for _, name := range []string{"topic", "origin/main", "nope", ""} {
		if st := CompareUpstream(clone, name); st.Upstream != "" {
			t.Errorf("%q 没有对应的远端分支: %+v", name, st)
		}
	}
	// 没设 upstream 但 origin 上有同名分支时照样比较。
	git(clone, "branch", "--unset-upstream", "main")
	if st := CompareUpstream(clone, "main"); st.Upstream != "origin/main" || st.Behind != 2 {
		t.Fatalf("没设 upstream 时应找同名的 origin 分支: %+v", st)
	}
}

func TestFetchForBaseWithoutUsableRemote(t *testing.T) {
	clone, git, _ := clonedRepo(t)
	git(clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if _, err := FetchForBase(context.Background(), clone, "main"); err == nil || strings.Contains(err.Error(), "\n") {
		t.Fatalf("远端不在应给一行错误: %v", err)
	}
	git(clone, "remote", "remove", "origin")
	if remote, err := FetchForBase(context.Background(), clone, "main"); remote != "" || err != nil {
		t.Fatalf("没有远端时什么都不做: %q %v", remote, err)
	}
}

func TestFetchForBaseNeverAsks(t *testing.T) {
	clone, git, _ := clonedRepo(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\necho \"$@\" >> '"+log+"'\necho 'Permission denied (publickey).' >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH", "")
	t.Setenv("GIT_SSH_COMMAND", "")
	os.Unsetenv("GIT_SSH")
	git(clone, "config", "core.sshCommand", ssh+" -i mykey")
	git(clone, "config", "ssh.variant", "ssh")
	git(clone, "remote", "set-url", "origin", "git@example.invalid:a/b.git")
	_, err := FetchForBase(context.Background(), clone, "main")
	if err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("应说出 ssh 失败的原因: %v", err)
	}
	args, _ := os.ReadFile(log)
	if !strings.Contains(string(args), "-i mykey") || !strings.Contains(string(args), "BatchMode=yes") {
		t.Fatalf("应保留用户的 ssh 参数并禁止提问: %q", args)
	}
	git(clone, "config", "core.sshCommand", "my-wrapper ssh")
	if got := quietSSHCommand(clone); got != "" {
		t.Fatalf("用户换成别的程序时不该动: %q", got)
	}

	// 远端不响应时按时放弃。
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(clone, "config", "core.sshCommand", ssh)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := FetchForBase(ctx, clone, "main"); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("应按时放弃: %v %v", err, time.Since(start))
	}
}

func TestWorktreeFromRemoteBranch(t *testing.T) {
	clone, git, push := clonedRepo(t)
	push()
	if _, err := FetchForBase(context.Background(), clone, "main"); err != nil {
		t.Fatal(err)
	}
	m := newWorkspaceTestManager(t, clone)
	w, err := m.Create(CreateWorkspaceRequest{Agent: "sh", Kind: WorkspaceKindWorktree, Dir: clone, Branch: "feat/x", BaseBranch: "origin/main"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := git(w.Dir, "rev-parse", "HEAD"), git(clone, "rev-parse", "origin/main"); got != want {
		t.Fatalf("应从远端的最新提交开始: %s != %s", got, want)
	}
	if up := git(w.Dir, "for-each-ref", "--format=%(upstream)", "refs/heads/feat/x"); up != "" {
		t.Fatalf("新分支不该跟踪 %s", up)
	}
	if got := BaseBranchName(w.Dir, w.BaseBranch); got != "main" {
		t.Fatalf("开 PR 时基准应是 main: %q", got)
	}
	for in, want := range map[string]string{"main": "main", "feat/x": "feat/x", "nope/main": "nope/main", " main ": "main"} {
		if got := BaseBranchName(w.Dir, in); got != want {
			t.Errorf("BaseBranchName(%q) = %q，应为 %q", in, got, want)
		}
	}

	git(w.Dir, "commit", "-q", "--allow-empty", "-m", "a")
	git(w.Dir, "commit", "-q", "--allow-empty", "-m", "b")
	push()
	git(clone, "fetch", "-q")
	deadline := time.Now().Add(10 * time.Second)
	for {
		w.InvalidateDiffStat()
		time.Sleep(50 * time.Millisecond)
		info := w.Info()
		if info.Ahead == 2 && info.Behind == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("应领先 2、落后 1: %d %d", info.Ahead, info.Behind)
		}
	}
}
