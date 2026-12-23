package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/engine"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestNewWorktreeFetchesAndOffersUpstream(t *testing.T) {
	root := t.TempDir()
	seed, repo := filepath.Join(root, "seed"), filepath.Join(root, "repo")
	gitIn(t, root, "init", "-q", "-b", "main", seed)
	gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, root, "clone", "-q", seed, repo)
	gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "more")
	gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "more")

	a := newTestWorkbench()
	a.repoDir = repo
	a.workspaces[0].Dir, a.workspaces[0].Cwd = repo, repo
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	release, calls := make(chan error), 0
	a.fetchForBase = func(ctx context.Context, dir, branch string) (string, error) {
		calls++
		if err := <-release; err != nil {
			return "origin", err
		}
		return engine.FetchForBase(ctx, dir, branch)
	}
	tt := ui.NewTester(a.view, 1200, 760)
	wait := func(what string) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); !tt.HasText(what); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("没有等到 %q: %q", what, tt.Texts())
			}
			tt.Frame()
		}
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	wait("正在获取远端的最新提交…")
	release <- nil
	wait("main 比 origin/main 落后 2 个提交")
	saveShot(t, tt, "base-behind")
	if a.fBaseBranch != "main" {
		t.Fatalf("不该自动换掉用户的基准分支: %q", a.fBaseBranch)
	}
	if err := tt.Click("从 origin/main 开始"); err != nil {
		t.Fatal(err)
	}
	wait("origin/main 是刚获取的最新提交")
	if a.fBaseBranch != "origin/main" || !tt.HasText("基于 origin/main 创建独立 git worktree 与分支") {
		t.Fatalf("应从远端分支开始: %q", a.fBaseBranch)
	}
	if calls != 1 {
		t.Fatalf("刚获取过不该再连远端: %d", calls)
	}

	// 连不上时照样能比，并说明用的是旧结果。
	a.update(func() { a.fBaseBranch, a.baseCheck.fetchedAt = "main", time.Time{} })
	tt.Frame()
	release <- errors.New("Could not resolve host: example")
	wait("main 比 origin/main 落后 2 个提交 · 没连上 origin，用的是上次获取的结果")
	saveShot(t, tt, "base-offline")
}

func TestSidebarShowsAheadBehind(t *testing.T) {
	a := newTestWorkbench()
	w := &a.workspaces[0]
	w.Kind, w.Branch, w.BaseBranch, w.Ahead, w.Behind = "worktree", "feat/pay", "main", 3, 12
	w.DirEntries = nil
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	if !tt.HasText("↑3 ↓12") {
		t.Fatalf("侧栏应显示领先、落后: %q", tt.Texts())
	}
	saveShot(t, tt, "ahead-behind")
	b := a.workspaces
	c := append(b[:0:0], b...)
	c[0].Behind = 13
	if workspacesEqual(b, c) {
		t.Fatal("落后数变了应刷新")
	}
	if got := aheadBehindLabel(0, 2); got != "落后 2" || strings.Contains(aheadBehindShort(1, 0), "↓") {
		t.Fatalf("为 0 的不显示: %q", got)
	}
}
