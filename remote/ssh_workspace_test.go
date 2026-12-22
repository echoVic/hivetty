package remote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
)

func TestSSHWorkspaceHasNoGitOnPhone(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n[ \"$1\" = -G ] && exit 0\nexec cat\n"), 0o755); err != nil {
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
	if _, err := b.Commit(ctx, ws.ID, local.Target, "must not commit"); !errors.Is(err, engine.ErrSSHUnsupported) {
		t.Errorf("Commit: %v", err)
	}
	if _, err := b.PullRequest(ctx, ws.ID, local.Target, "title", "body", ""); !errors.Is(err, engine.ErrSSHUnsupported) {
		t.Errorf("PullRequest: %v", err)
	}
	if head, err := gitRead(ctx, home, "rev-parse", "HEAD"); err != nil || head != local.head {
		t.Errorf("本机仓库多了提交: %q -> %q, %v", local.head, head, err)
	}
	// 手机评审同样拒绝：打回的意见会贴进远端 shell。
	for _, verdict := range []string{"approved", "rejected"} {
		if err := b.Review(ws.ID, verdict, "REVIEWMARK"); !errors.Is(err, engine.ErrSSHUnsupported) {
			t.Errorf("Review %s: %v", verdict, err)
		}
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
}

func TestSSHWorkspaceDiffOnPhone(t *testing.T) {
	bin, far := t.TempDir(), t.TempDir()
	// 远端命令在本机的另一个家目录里执行。
	fake := "#!/bin/sh\n[ \"$1\" = -G ] && exit 0\n[ \"$1\" = -T ] || exec cat\nwhile [ \"$1\" != -- ]; do shift; done\nshift 2\nHOME=" + far + "; export HOME; cd\nexec /bin/sh -c \"$*\"\n"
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
	if err != nil || diff.Err != "" || !diff.ReadOnly || diff.Git != nil || len(diff.Files) != 1 || diff.Files[0].Path != "far.txt" || diff.Add != 1 {
		t.Fatalf("Diff = %+v, %v", diff, err)
	}
}
