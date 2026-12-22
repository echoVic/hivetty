package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func newSSHTestWorkbench() *app {
	a := newTestWorkbench()
	a.workspaces = append(a.workspaces, client.Workspace{
		ID: "s-ssh", Name: "box", Kind: "ssh", Dir: "/tmp/demo-repo", Cwd: "/tmp/demo-repo", Agent: "shell", Alive: true,
		SSHHost: "me@dev", RemoteDir: "~/work",
		Terminals: []client.WorkspaceTerminal{{ID: "agent", Role: "agent", Title: "shell", Cwd: "/tmp/demo-repo", Alive: true}},
	})
	a.selID = "s-ssh"
	return a
}

func TestSSHWorkspaceHasNoLocalDir(t *testing.T) {
	a := newSSHTestWorkbench()
	s := a.findWorkspace("s-ssh")
	if d := liveWorkspaceDir(s); d != "" {
		t.Errorf("liveWorkspaceDir = %q", d)
	}
	if d := a.paneLiveDir(s, ""); d != "" {
		t.Errorf("paneLiveDir = %q", d)
	}
	if key, label := workspaceRepoGroup(s); key != "ssh:me@dev" || label != "SSH · me@dev" {
		t.Errorf("分组 = %q %q", key, label)
	}
	a.openDiffTab("s-ssh")
	a.openDiffTabInPane("s-ssh", "")
	if a.panelTab("s-ssh", diffPanelTabID) != nil {
		t.Error("SSH 工作区不应打开 Diff")
	}
	snap := a.captureSessionSnapshots()
	if got := snap[len(snap)-1]; got.SSHHost != "me@dev" || got.RemoteDir != "~/work" || got.Kind != "ssh" {
		t.Errorf("会话快照异常: %+v", got)
	}
}

func TestSSHWorkspaceSidebarShowsHost(t *testing.T) {
	a := newSSHTestWorkbench()
	attachFakeTerm(t, a, "s-ssh", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	if !tt.HasText("SSH · me@dev · ~/work") {
		t.Fatalf("侧栏没有显示主机: %q", tt.Texts())
	}
}

func TestSSHTabShowsHostNotLocalHome(t *testing.T) {
	a := newSSHTestWorkbench()
	s := a.findWorkspace("s-ssh")
	tm := &s.Terminals[0]
	if got := a.termTabLabel(s, tm); got != "me@dev" {
		t.Errorf("标签标题 = %q", got)
	}
	if got := tabLocationTip(s, tm); got != "SSH · me@dev · ~/work" {
		t.Errorf("标签提示 = %q", got)
	}
	local := a.findWorkspace("s-1")
	if got := tabLocationTip(local, &client.WorkspaceTerminal{Cwd: "/tmp/x"}); got != "/tmp/x" {
		t.Errorf("本地标签提示 = %q", got)
	}
}

func TestSSHWorkspacePaletteSearch(t *testing.T) {
	a := newSSHTestWorkbench()
	find := func(q string) *paletteItem {
		for _, it := range a.paletteItems(q) {
			if it.id == "ws-s-ssh" {
				return &it
			}
		}
		return nil
	}
	for _, q := range []string{"me@dev", "~/work"} {
		if it := find(q); it == nil || it.subtitle != "SSH · me@dev · ~/work" {
			t.Errorf("搜索 %q = %+v", q, it)
		}
	}
	if find("demo-repo") != nil {
		t.Error("本机目录不应匹配到 SSH 工作区")
	}
}

func TestSSHTerminalLinkIgnoresLocalPaths(t *testing.T) {
	a := newSSHTestWorkbench()
	var opened []string
	a.openExternal = func(u string) error { opened = append(opened, u); return nil }
	dir := t.TempDir()
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{file, "main.go:1"} {
		if !a.openTerminalLink("s-ssh", link, dir) {
			t.Errorf("%q 应视为已处理，否则框架会按本机路径打开", link)
		}
	}
	if len(a.pendingUpdates) != 0 || len(opened) != 0 {
		t.Fatalf("远端路径打开了本机内容: %d %v", len(a.pendingUpdates), opened)
	}
	a.openTerminalLink("s-ssh", "https://example.com/a", dir)
	if !slices.Equal(opened, []string{"https://example.com/a"}) {
		t.Errorf("网页链接 = %v", opened)
	}
	// 对照：本地工作区的同一路径照常打开预览。
	if !a.openTerminalLink("s-1", file, dir) || len(a.pendingUpdates) != 1 {
		t.Error("本地路径应打开预览")
	}
}

func TestRestoreSSHSession(t *testing.T) {
	var mu sync.Mutex
	var created []client.CreateWorkspaceRequest
	var added []client.AddTerminalRequest
	ws := client.Workspace{ID: "new", Name: "box", Kind: "ssh", SSHHost: "me@dev", RemoteDir: "~/work"}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("POST /api/v1/state/restore", func(w http.ResponseWriter, _ *http.Request) { reply(w, map[string]any{}) })
	mux.HandleFunc("GET /api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		list := []client.Workspace{}
		if len(created) > 0 {
			list = append(list, ws)
		}
		reply(w, list)
	})
	mux.HandleFunc("POST /api/v1/workspaces", func(w http.ResponseWriter, r *http.Request) {
		var req client.CreateWorkspaceRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		created = append(created, req)
		reply(w, ws)
	})
	mux.HandleFunc("POST /api/v1/workspaces/new/terminals", func(w http.ResponseWriter, r *http.Request) {
		var req client.AddTerminalRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		added = append(added, req)
		reply(w, client.WorkspaceTerminal{ID: "t-new"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	home := t.TempDir()
	a := newTestWorkbench()
	a.cli, a.skipDial, a.workspaces = client.New(srv.URL), false, nil
	a.savedSessions = []persistedSessionWorkspace{{
		ID: "old", Name: "box", Kind: "ssh", Dir: home, Agent: "shell", SSHHost: "me@dev", RemoteDir: "~/work",
		Terminals: []persistedSessionTerminal{
			{ID: "agent", Role: "agent", Cwd: home},
			{ID: "t-2", Role: "shell", Title: "build", Cwd: home},
		},
	}}
	a.restoreSavedSessionAction()
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.updateMu.Lock()
		done := len(a.pendingUpdates) > 0
		a.updateMu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("恢复没有结束")
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	want := client.CreateWorkspaceRequest{Name: "box", Agent: "shell", Kind: "ssh", SSHHost: "me@dev", RemoteDir: "~/work"}
	if len(created) != 1 || created[0] != want {
		t.Fatalf("创建请求 = %+v", created)
	}
	if len(added) != 1 || added[0].Dir != "" || added[0].Title != "build" {
		t.Fatalf("辅助终端请求 = %+v", added)
	}
}

func TestSSHWorkspaceRefusesLocalFilePaste(t *testing.T) {
	files, err := transfer.FileData("/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	png := transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, []byte("PNG"))))
	text := transfer.New(transfer.NewItem(transfer.Bytes(transfer.Text, []byte("hi"))))
	if !pasteNeedsLocalFile(files) || !pasteNeedsLocalFile(png) || pasteNeedsLocalFile(text) {
		t.Fatal("只应拦下文件和纯图片")
	}
}

func TestMatchRestoredSSHWorkspacesByHost(t *testing.T) {
	saved := []persistedSessionWorkspace{
		{ID: "old-a", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "a"},
		{ID: "old-b", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "b"},
	}
	live := []client.Workspace{
		{ID: "new-b", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "b"},
		{ID: "new-a", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "a"},
	}
	got := matchRestoredWorkspaceIDs(saved, live)
	if got["old-a"] != "new-a" || got["old-b"] != "new-b" {
		t.Fatalf("匹配错了主机: %v", got)
	}
}

func TestAgentInstallTargetSkipsSSH(t *testing.T) {
	a := newSSHTestWorkbench()
	if a.agentInstallWorkspace() != nil {
		t.Fatal("安装命令不能发到远端")
	}
	a.selID = "s-1"
	if ws := a.agentInstallWorkspace(); ws == nil || !strings.EqualFold(ws.ID, "s-1") {
		t.Fatalf("本地工作区应可用: %+v", ws)
	}
}

func TestSSHWorkspaceDisablesDiffButton(t *testing.T) {
	a := newSSHTestWorkbench()
	attachFakeTerm(t, a, "s-ssh", "agent", "ready\n")
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	check := func(disabled bool, tip string) {
		t.Helper()
		tt.Frame()
		button, ok := tt.AccessByRole(ui.RoleButton, "Diff")
		if !ok {
			t.Fatalf("找不到 Diff 按钮: %q", tt.Texts())
		}
		if button.Disabled != disabled {
			t.Errorf("%s: Disabled = %v", a.selID, button.Disabled)
		}
		tt.MoveTo(button.Bounds.Center())
		tt.Advance(2 * time.Second)
		if !tt.HasText(tip) {
			t.Errorf("%s: 缺少提示 %q: %q", a.selID, tip, tt.Texts())
		}
		tt.MoveTo(ui.Point{})
		tt.Advance(2 * time.Second)
	}
	check(true, tr("SSH 工作区暂不支持 Diff"))
	onUI(a, func() { a.selectWorkspace("s-1") })()
	check(false, tr("分屏打开/切换 Diff 评审 Tab ⇧⌘G"))
	onUI(a, func() { a.selectWorkspace("s-ssh") })()
	check(true, tr("SSH 工作区暂不支持 Diff"))
}

func TestSSHWorkspacePaneMenuHasNoDiff(t *testing.T) {
	a := newSSHTestWorkbench()
	attachFakeTerm(t, a, "s-ssh", "agent", "ready\n")
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	for _, c := range []struct {
		wid  string
		diff bool
	}{{"s-ssh", false}, {"s-1", true}} {
		onUI(a, func() { a.selectWorkspace(c.wid) })()
		tt.Frame()
		if err := tt.RightClick(tr("新建终端标签页")); err != nil {
			t.Fatal(err)
		}
		menu := tt.Menu()
		if !slices.Contains(menu, tr("新建终端标签页 (⌘T)")) || slices.Contains(menu, tr("打开 Diff 评审 (⇧⌘G)")) != c.diff {
			t.Errorf("%s 的窗格菜单 = %q", c.wid, menu)
		}
		tt.CloseMenu()
	}
}

func TestSSHWorkspacePaletteHasNoDiffCommand(t *testing.T) {
	a := newSSHTestWorkbench()
	for wid, want := range map[string]bool{"s-ssh": false, "s-1": true} {
		a.selID = wid
		got := slices.ContainsFunc(a.paletteItems(""), func(it paletteItem) bool { return it.id == "cmd-diff" })
		if got != want {
			t.Errorf("%s: cmd-diff = %v", wid, got)
		}
	}
}
