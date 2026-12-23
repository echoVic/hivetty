package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// archiveDaemon 是只管归档的假 daemon。
type archiveDaemon struct {
	mu            sync.Mutex
	local, remote client.ArchivePreview // 本地看到的，和获取远端之后看到的
	hold          chan struct{}         // 非空时获取远端要等它
	deletes       []string              // 每次归档带的参数
	moved         bool                  // 下一次归档报「分支有了新提交」
	result        client.ArchiveResult
}

func (d *archiveDaemon) app(t *testing.T) (*app, *ui.Tester) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/workspaces/{wid}/archive-preview", func(w http.ResponseWriter, r *http.Request) {
		fetch := r.URL.Query().Get("fetch") == "1"
		if fetch && d.hold != nil {
			<-d.hold
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		p := d.local
		if fetch {
			p = d.remote
		}
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("DELETE /api/v1/workspaces/{wid}", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.deletes = append(d.deletes, r.URL.RawQuery)
		if d.moved {
			d.moved = false
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "branch_moved", "message": "x"})
			return
		}
		_ = json.NewEncoder(w).Encode(d.result)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a := newTestWorkbench()
	a.cli, a.skipDial = client.New(srv.URL), false
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")
	a.findWorkspace("s-2").Kind = "worktree"
	return a, ui.NewTester(a.view, 1240, 760)
}

func waitUI(t *testing.T, tt *ui.Tester, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("没有等到%s: %q", what, tt.Texts())
		}
		tt.Frame()
	}
	tt.Frame()
}

func mergedPreview() client.ArchivePreview {
	return client.ArchivePreview{Dir: "/tmp/wt-login", Terminals: 2, Ignored: []string{".env", "node_modules/"}, IgnoredCount: 2,
		Branch: "feat/login", Head: "abc123", BaseBranch: "main", MergedInto: "origin/main"}
}

func TestArchiveDialogDeletesMergedBranch(t *testing.T) {
	d := &archiveDaemon{local: mergedPreview()}
	a, tt := d.app(t)
	a.requestArchive("s-2")
	waitUI(t, tt, "弹窗", func() bool { return a.archive.open })
	for _, want := range []string{"归档「修复登录超时」", "结束 2 个终端", "删除目录 /tmp/wt-login", "目录里被 Git 忽略的文件也会删掉：.env、node_modules/", "同时删除分支 feat/login", "里面的提交都已经在 origin/main 里", "归档并删除分支"} {
		if !tt.HasText(want) {
			t.Fatalf("弹窗里没有 %q: %q", want, tt.Texts())
		}
	}
	saveShot(t, tt, "archive-merged")
	if len(d.deletes) != 0 {
		t.Fatal("确认之前不该动手")
	}
	if err := tt.Click("归档并删除分支"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "归档完成", func() bool { return a.findWorkspace("s-2") == nil })
	if a.archive.open || len(d.deletes) != 1 || d.deletes[0] != "delete_branch=abc123" {
		t.Fatalf("应带着看到的提交删分支: %v", d.deletes)
	}
}

func TestArchiveDialogChecksRemoteForUnmergedBranch(t *testing.T) {
	local := mergedPreview()
	local.MergedInto, local.Unmerged, local.Unpushed, local.Working = "", 3, 1, 1
	d := &archiveDaemon{local: local, remote: mergedPreview(), hold: make(chan struct{})}
	a, tt := d.app(t)
	a.requestArchive("s-2")
	waitUI(t, tt, "弹窗", func() bool { return a.archive.open })
	if a.archive.deleteBranch || !tt.HasText("3 个提交还没合并到 main，其中 1 个只在这台电脑上 · 正在看远端合并了没有…") || !tt.HasText("结束 2 个终端，其中 1 个 Agent 还在干活") {
		t.Fatalf("没合并的分支默认留着，并说清楚: %q", tt.Texts())
	}
	saveShot(t, tt, "archive-unmerged")
	d.hold <- struct{}{}
	waitUI(t, tt, "远端结果", func() bool { return !a.archive.checking })
	if !a.archive.deleteBranch || !tt.HasText("里面的提交都已经在 origin/main 里") {
		t.Fatalf("远端已经合并，应改成一起删: %q", tt.Texts())
	}

	// 用户自己选过之后，晚到的结果不改他的选择。
	a.archive.open = false
	a.requestArchive("s-2")
	waitUI(t, tt, "弹窗", func() bool { return a.archive.open })
	for range 2 {
		if err := tt.Click("同时删除分支 feat/login"); err != nil {
			t.Fatal(err)
		}
		if a.archive.deleteBranch && !tt.HasText("3 个提交还没合并到 main，其中 1 个只在这台电脑上，删掉就找不回来") {
			t.Fatalf("要删没推送过的提交应警告: %q", tt.Texts())
		}
		if a.archive.deleteBranch {
			saveShot(t, tt, "archive-danger")
		}
	}
	d.hold <- struct{}{}
	waitUI(t, tt, "远端结果", func() bool { return !a.archive.checking })
	if a.archive.deleteBranch {
		t.Fatal("不该改掉用户的选择")
	}
	if err := tt.Click("归档"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "归档完成", func() bool { return a.findWorkspace("s-2") == nil })
	if len(d.deletes) != 1 || d.deletes[0] != "" {
		t.Fatalf("没勾选时不该删分支: %v", d.deletes)
	}
}

func TestArchiveDialogBranchMovedAndLeftover(t *testing.T) {
	d := &archiveDaemon{local: mergedPreview(), moved: true, result: client.ArchiveResult{BranchError: "被占用"}}
	a, tt := d.app(t)
	a.requestArchive("s-2")
	waitUI(t, tt, "弹窗", func() bool { return a.archive.open })
	d.mu.Lock()
	d.local.Head = "def456"
	d.mu.Unlock()
	if err := tt.Click("归档并删除分支"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "重新列出", func() bool { return a.archive.preview.Head == "def456" })
	if !a.archive.open || a.findWorkspace("s-2") == nil || !strings.Contains(a.archive.err, "新的提交") {
		t.Fatalf("分支有了新提交应留在弹窗里重新确认: %q", a.archive.err)
	}
	if err := tt.Click("归档并删除分支"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "归档完成", func() bool { return a.findWorkspace("s-2") == nil })
	if !tt.HasText("已归档，但分支 feat/login 没有删掉") {
		t.Fatalf("分支没删成应说一声: %q", tt.Texts())
	}
}

func TestArchiveSkipsDialogForLocalWorkspace(t *testing.T) {
	d := &archiveDaemon{}
	a, tt := d.app(t)
	a.requestArchive("s-1")
	waitUI(t, tt, "关闭", func() bool { return a.findWorkspace("s-1") == nil })
	if a.archive.open {
		t.Fatal("本地目录不删东西，不用确认")
	}
}

func TestArchiveDialogNamesWorkspaceNeedingBranch(t *testing.T) {
	d := &archiveDaemon{local: client.ArchivePreview{Dir: "/tmp/wt-login", Terminals: 1, BaseOf: "叠在上面"}}
	a, tt := d.app(t)
	a.requestArchive("s-2")
	waitUI(t, tt, "归档弹窗", func() bool { return a.archive.open })
	if !tt.HasText("分支会保留：工作区「叠在上面」以它为基准") || a.archive.deleteBranch {
		t.Fatalf("应说明分支为什么留着: %q", tt.Texts())
	}
}
