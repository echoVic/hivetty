package remote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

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
	if diff, err := b.Diff(ws.ID); err != nil || diff.Git != nil || diff.Files == nil || len(diff.Files) != 0 {
		t.Fatalf("Diff = %+v, %v", diff, err)
	}
	// 拿同一目录当本机工作区时的合法 Target 去提交，只有 SSH 这一层能拦住。
	ws.Kind = engine.WorkspaceKindLocal
	local := inspectGitTarget(ctx, ws)
	ws.Kind = engine.WorkspaceKindSSH
	if local == nil || !local.CanCommit {
		t.Fatalf("测试仓库应可提交: %+v", local)
	}
	if _, err := b.Commit(ctx, ws.ID, local.Target, "must not commit"); !errors.Is(err, ErrGitTargetMoved) {
		t.Errorf("Commit: %v", err)
	}
	if _, err := b.PullRequest(ctx, ws.ID, local.Target, "title", "body", ""); !errors.Is(err, ErrGitTargetMoved) {
		t.Errorf("PullRequest: %v", err)
	}
	if head, err := gitRead(ctx, home, "rev-parse", "HEAD"); err != nil || head != local.head {
		t.Errorf("本机仓库多了提交: %q -> %q, %v", local.head, head, err)
	}
	if got := summaryRepo(ws.Info()); got != "SSH · me@dev" {
		t.Fatalf("summaryRepo = %q", got)
	}
}
