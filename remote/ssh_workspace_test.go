package remote

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
)

func TestSSHWorkspaceHasNoGitOnPhone(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n[ \"$1\" = -G ] && echo controlpath /x && exit 0\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	// SSH 工作区的 Dir 是本机家目录；让它指向一个有改动的真实仓库，仍然不能当作它的 Git。
	home := t.TempDir()
	t.Setenv("HOME", home)
	gitRun(t, home, "init", "-b", "main")
	gitRun(t, home, "config", "user.name", "Hivetty Test")
	gitRun(t, home, "config", "user.email", "test@example.com")
	gitRun(t, home, "commit", "--allow-empty", "-m", "baseline")
	gitRun(t, home, "switch", "-c", "feature")
	if err := os.WriteFile(filepath.Join(home, "note.txt"), []byte("local edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, wm, _ := newEngineBackendForTest(t)
	ws, err := wm.Create(engine.CreateWorkspaceRequest{Kind: engine.WorkspaceKindSSH, SSHHost: "me@dev"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := inspectGitTarget(ctx, ws); got != nil {
		t.Errorf("SSH 工作区不应有 Git: %+v", got)
	}
	if diff, err := b.Diff(ws.ID); err != nil || diff.Git != nil || !diff.ReadOnly || diff.Err == "" || diff.Files == nil || len(diff.Files) != 0 {
		t.Fatalf("Diff = %+v, %v", diff, err)
	}
	// 拿同一目录当本机工作区时的合法 Target 去提交，只有 SSH 这一层能拦住。
	ws.Kind = engine.WorkspaceKindLocal
	local := inspectGitTarget(ctx, ws)
	ws.Kind = engine.WorkspaceKindSSH
	if local == nil || !local.CanCommit {
		t.Fatalf("测试仓库应可提交: %+v", local)
	}
	if _, err := b.Commit(ctx, ws.ID, local.Target, "must not commit"); err == nil {
		t.Errorf("Commit: %v", err)
	}
	if _, err := b.PullRequest(ctx, ws.ID, local.Target, "title", "body", ""); err == nil {
		t.Errorf("PullRequest: %v", err)
	}
	if head, err := gitRead(ctx, home, "rev-parse", "HEAD"); err != nil || head != local.head {
		t.Errorf("本机仓库多了提交: %q -> %q, %v", local.head, head, err)
	}
	// 另一头不是 Agent 时不能打回：意见会贴进远端 shell。
	if err := b.Review(ws.ID, "rejected", "REVIEWMARK"); !errors.Is(err, engine.ErrNoRemoteAgent) {
		t.Errorf("Review: %v", err)
	}
	if info := ws.Info(); info.ReviewState != engine.ReviewNone || info.ReviewNote != "" {
		t.Errorf("评审状态变了: %q %q", info.ReviewState, info.ReviewNote)
	}
	// 假 ssh 是 cat，写进去的字会回显。
	if _, err := ws.PTY().Write([]byte("sentinel\n")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(string(ws.PTY().Scrollback()), "sentinel"); {
		if time.Now().After(deadline) {
			t.Fatal("没等到回显")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out := string(ws.PTY().Scrollback()); strings.Contains(out, "REVIEWMARK") {
		t.Errorf("评审意见写进了终端: %q", out)
	}
	if got := summaryRepo(ws.Info()); got != "SSH · me@dev" {
		t.Fatalf("summaryRepo = %q", got)
	}

	// 通过只记录结论；远端 Agent 能收消息时，打回的意见发给它。
	if err := b.Review(ws.ID, "approved", ""); err != nil || ws.Info().ReviewState != engine.ReviewApproved {
		t.Fatalf("通过: %v, %q", err, ws.Info().ReviewState)
	}
	if _, err := ws.PTY().Write([]byte("\x1b]7501;state=done:app=claude\x07\n")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if root, _ := ws.PTY().ProgramStatus(); root != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("没等到 Agent 状态")
		}
	}
	if err := b.Review(ws.ID, "rejected", "REVIEWMARK"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(string(ws.PTY().Scrollback()), "REVIEWMARK"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("意见没有发给 Agent: %q", ws.PTY().Scrollback())
		}
	}
	if info := ws.Info(); info.ReviewState != engine.ReviewRejected || info.ReviewNote != "REVIEWMARK" {
		t.Errorf("打回后的状态: %q %q", info.ReviewState, info.ReviewNote)
	}
}

func TestSSHWorkspaceDiffOnPhone(t *testing.T) {
	bin, far := t.TempDir(), t.TempDir()
	// 远端命令在本机的另一个家目录里执行。
	fake := "#!/bin/sh\n[ \"$1\" = -G ] && echo controlpath /x && exit 0\n[ \"$1\" = -T ] || exec cat\nwhile [ \"$1\" != -- ]; do shift; done\nshift 2\nHOME=" + far + "; export HOME; cd\nexec /bin/sh -c \"$*\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	gitRun(t, far, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(far, "far.txt"), []byte("remote\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, wm, _ := newEngineBackendForTest(t)
	ws, err := wm.Create(engine.CreateWorkspaceRequest{Kind: engine.WorkspaceKindSSH, SSHHost: "me@dev"})
	if err != nil {
		t.Fatal(err)
	}
	diff, err := b.Diff(ws.ID)
	if err != nil || diff.Err != "" || diff.ReadOnly || !diff.NoMerge || diff.Git == nil || !diff.Git.CanCommit || diff.Git.CanPR || len(diff.Files) != 1 || diff.Files[0].Path != "far.txt" || diff.Add != 1 {
		t.Fatalf("Diff = %+v %+v, %v", diff, diff.Git, err)
	}

	ctx := context.Background()
	gitRun(t, far, "config", "user.name", "far")
	gitRun(t, far, "config", "user.email", "far@example.com")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(far, "far.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("rEmote\n") // 状态和长度都没变，只有内容变了
	if _, err := b.Commit(ctx, ws.ID, diff.Git.Target, "unseen"); !errors.Is(err, ErrGitTargetMoved) {
		t.Fatalf("没看过的内容不能提交: %v", err)
	}
	write("remote\n")
	if res, err := b.Commit(ctx, ws.ID, diff.Git.Target, "from phone"); err != nil || res.Hash == "" {
		t.Fatalf("Commit = %+v, %v", res, err)
	}

	bare := t.TempDir()
	gitRun(t, bare, "init", "--bare")
	gitRun(t, far, "switch", "-c", "task/phone")
	gitRun(t, far, "remote", "add", "origin", "https://github.com/example/project.git")
	gh := `#!/bin/sh
if [ "$2" = list ]; then
  [ ! -e "$HOME/gh-broken" ] || { echo 'not logged in' >&2; exit 1; }
  [ ! -e "$HOME/.git/gh-args" ] || echo https://github.com/example/project/pull/23
  exit 0
fi
printf '%s\n' "$@" > "$HOME/.git/gh-args"
echo https://github.com/example/project/pull/23
`
	// 推送换成本机的裸仓库，其余 git 命令照常。
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git := "#!/bin/sh\nif [ \"$1\" = push ]; then exec " + realGit + " push " + bare + " HEAD; fi\nexec " + realGit + " \"$@\"\n"
	for name, script := range map[string]string{"gh": gh, "git": git} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	diff, err = b.Diff(ws.ID)
	if err != nil || diff.Git == nil || !diff.Git.CanPR || diff.Git.CanCommit || diff.Git.GitHub != "example/project" || diff.Git.Base != "main" {
		t.Fatalf("Git = %+v, %v", diff.Git, err)
	}
	pushed := func() bool {
		return exec.Command(realGit, "--git-dir", bare, "rev-parse", "--verify", "refs/heads/task/phone").Run() == nil
	}
	if _, err := b.PullRequest(ctx, ws.ID, "stale", "T", "", ""); !errors.Is(err, ErrGitTargetMoved) {
		t.Errorf("过期的目标: %v", err)
	}
	broken := filepath.Join(far, "gh-broken")
	if err := os.WriteFile(filepath.Join(far, ".git/info/exclude"), []byte("gh-broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PullRequest(ctx, ws.ID, diff.Git.Target, "T", "", ""); err == nil || !strings.Contains(err.Error(), "not logged in") || pushed() {
		t.Errorf("gh 没登录时不应推送: %v", err)
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	pr, err := b.PullRequest(ctx, ws.ID, diff.Git.Target, "T", "B", "")
	if err != nil || pr.Existing || !strings.HasSuffix(pr.URL, "/23") || !pushed() {
		t.Fatalf("PR = %+v, %v", pr, err)
	}
	if args, _ := os.ReadFile(filepath.Join(far, ".git/gh-args")); string(args) != "pr\ncreate\n--title\nT\n--body\nB\n--base\nmain\n--draft\n--head\ntask/phone\n--repo\ngithub.com/example/project\n" {
		t.Errorf("gh 参数 %q", args)
	}
	if pr, err := b.PullRequest(ctx, ws.ID, diff.Git.Target, "T", "B", ""); err != nil || !pr.Existing {
		t.Errorf("已有 PR 应直接返回: %+v, %v", pr, err)
	}
}
