package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// archiveFixture 是一个克隆出来的仓库和里面的一个 worktree 工作区 feat/x。
type archiveFixture struct {
	t     *testing.T
	m     *WorkspaceManager
	w     *Workspace
	clone string
	git   func(dir string, args ...string) string
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	clone, git, _ := clonedRepo(t)
	writeFile(t, filepath.Join(clone, ".gitignore"), "node_modules\n.env\n")
	git(clone, "add", ".")
	git(clone, "commit", "-q", "-m", "ignore")
	git(clone, "push", "-q", "origin", "main")
	m := newWorkspaceTestManager(t, clone)
	w, err := m.Create(CreateWorkspaceRequest{Agent: "cat", Kind: WorkspaceKindWorktree, Dir: clone, Branch: "feat/x", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return &archiveFixture{t: t, m: m, w: w, clone: clone, git: git}
}

func (f *archiveFixture) commit(name, content string) {
	f.t.Helper()
	writeFile(f.t, filepath.Join(f.w.Dir, name), content)
	f.git(f.w.Dir, "add", ".")
	f.git(f.w.Dir, "commit", "-q", "-m", name)
}

func (f *archiveFixture) preview(fetch bool) ArchivePreview {
	f.t.Helper()
	p, err := f.m.PreviewArchive(context.Background(), f.w.ID, fetch)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func TestPreviewArchiveListsWhatGoesAway(t *testing.T) {
	f := newArchiveFixture(t)
	if p := f.preview(false); p.Branch != "feat/x" || p.MergedInto != "main" || p.Unmerged != 0 || p.Terminals != 1 || p.IgnoredCount != 0 {
		t.Fatalf("刚建好、没有提交的分支应算已合并: %+v", p)
	}
	if err := os.MkdirAll(filepath.Join(f.w.Dir, "node_modules", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.w.Dir, "node_modules", "a", "index.js"), "1")
	writeFile(t, filepath.Join(f.w.Dir, ".env"), "KEY=1")
	f.commit("a.txt", "a")
	f.git(f.w.Dir, "push", "-q", "origin", "feat/x")
	f.commit("b.txt", "b")
	p := f.preview(false)
	if p.IgnoredCount != 2 || strings.Join(p.Ignored, " ") != ".env node_modules/" {
		t.Fatalf("被忽略的文件会跟着目录删掉，应列出来: %+v", p)
	}
	if p.MergedInto != "" || p.Unmerged != 2 || p.Unpushed != 1 || len(p.Dirty) != 0 {
		t.Fatalf("应有 2 个没合并、1 个没推送: %+v", p)
	}
	writeFile(t, filepath.Join(f.w.Dir, "c.txt"), "c")
	if p := f.preview(false); len(p.Dirty) != 1 {
		t.Fatalf("没提交的改动应列出来: %+v", p)
	}
}

func TestPreviewArchiveRecognizesMerges(t *testing.T) {
	// 每种情况都是在「网页上」合并：只有远端的 main 变了，本地要 fetch 才知道。
	for name, merge := range map[string]func(f *archiveFixture, other string){
		"普通合并": func(f *archiveFixture, other string) {
			f.git(other, "merge", "-q", "--no-ff", "--no-edit", "origin/feat/x")
		},
		"压缩合并": func(f *archiveFixture, other string) {
			f.git(other, "merge", "-q", "--squash", "origin/feat/x")
			f.git(other, "commit", "-q", "-m", "squash")
		},
		"变基合并": func(f *archiveFixture, other string) { f.git(other, "cherry-pick", "origin/main..origin/feat/x") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newArchiveFixture(t)
			f.commit("a.txt", "a\n")
			f.commit("a.txt", "a\nb\n")
			f.git(f.w.Dir, "push", "-q", "origin", "feat/x")
			other := filepath.Join(t.TempDir(), "other")
			f.git(f.clone, "clone", "-q", f.git(f.clone, "remote", "get-url", "origin"), other)
			writeFile(t, filepath.Join(other, "else.txt"), "else")
			f.git(other, "add", ".")
			f.git(other, "commit", "-q", "-m", "else")
			merge(f, other)
			f.git(other, "push", "-q", "origin", "main")

			objects := f.git(f.clone, "count-objects")
			if p := f.preview(false); p.MergedInto != "" || p.Unmerged != 2 || p.Unpushed != 0 {
				t.Fatalf("还没获取远端时应显示没合并: %+v", p)
			}
			if got := f.git(f.clone, "count-objects"); got != objects {
				t.Fatalf("预览不该往仓库里写东西: %s -> %s", objects, got)
			}
			if p := f.preview(true); p.MergedInto != "origin/main" || p.Unmerged != 0 {
				t.Fatalf("应认出已合并到 origin/main: %+v", p)
			}
			f.commit("c.txt", "c")
			if p := f.preview(false); p.MergedInto != "" {
				t.Fatalf("合并之后又有新提交，不算已合并: %+v", p)
			}
		})
	}
}

func TestArchiveDeletesBranchOnlyAtSeenCommit(t *testing.T) {
	f := newArchiveFixture(t)
	p := f.preview(false)
	f.commit("a.txt", "a")
	if _, err := f.m.ArchiveWith(f.w.ID, ArchiveOptions{DeleteBranchAt: p.Head}); !errors.Is(err, ErrBranchMoved) {
		t.Fatalf("确认之后有新提交，不该归档: %v", err)
	}
	if exited, _ := f.w.Terminals()[0].PTY.Exited(); exited {
		t.Fatal("没归档就不该关终端")
	}
	if _, err := os.Stat(f.w.Dir); err != nil {
		t.Fatal(err)
	}
	// 看过之后决定删，没合并也删。
	res, err := f.m.ArchiveWith(f.w.ID, ArchiveOptions{DeleteBranchAt: f.preview(false).Head})
	if err != nil || res.DeletedBranch != "feat/x" || res.BranchError != "" {
		t.Fatalf("归档: %+v %v", res, err)
	}
	if _, err := os.Stat(f.w.Dir); !os.IsNotExist(err) {
		t.Fatalf("目录应删掉: %v", err)
	}
	if out := f.git(f.clone, "branch", "--list", "feat/x"); out != "" {
		t.Fatalf("分支应删掉: %q", out)
	}
}

func TestArchiveKeepsBranchByDefault(t *testing.T) {
	f := newArchiveFixture(t)
	if err := f.m.Archive(f.w.ID); err != nil {
		t.Fatal(err)
	}
	if out := f.git(f.clone, "branch", "--list", "feat/x"); out == "" {
		t.Fatal("没要求时不该删分支")
	}
}

func TestPreviewArchiveWithOtherCheckout(t *testing.T) {
	f := newArchiveFixture(t)
	f.git(f.w.Dir, "checkout", "-q", "-b", "other")
	if p := f.preview(false); p.Branch != "feat/x" || p.KeptBranch != "other" {
		t.Fatalf("应说明 other 会留下: %+v", p)
	}
	// 主仓库检出了 feat/x，删不掉就不提。
	f.git(f.clone, "checkout", "-q", "feat/x")
	if p := f.preview(false); p.Branch != "" {
		t.Fatalf("别处检出着的分支不该说能删: %+v", p)
	}
	f.git(f.clone, "checkout", "-q", "main")
	// 改过名的分支不是 Hivetty 建的那条，不提删除。
	f.git(f.w.Dir, "branch", "-D", "feat/x")
	if p := f.preview(false); p.Branch != "" || p.KeptBranch != "other" {
		t.Fatalf("原来的分支不在了就不该换一条删: %+v", p)
	}
	f.git(f.w.Dir, "checkout", "-q", "--detach")
	f.commit("lost.txt", "x")
	if p := f.preview(false); p.Orphans != 1 || p.KeptBranch != "" {
		t.Fatalf("不在分支上的提交应提醒: %+v", p)
	}
}
