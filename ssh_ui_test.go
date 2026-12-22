package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/echoVic/hivetty/engine"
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

func TestSSHPasteNeedsUpload(t *testing.T) {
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

func TestSSHHostSuggestions(t *testing.T) {
	a := newTestWorkbench()
	a.sshRecentHosts = []string{"me@old", "dev"}
	a.sshConfigHosts = []string{"dev", "build", "b1", "b2", "b3", "b4", "b5", "b6"}
	if got := a.sshHostSuggestions(""); len(got) != 8 || got[0] != "me@old" || got[1] != "dev" || got[2] != "build" {
		t.Errorf("空输入: %q", got)
	}
	if got := a.sshHostSuggestions(" BUI "); !slices.Equal(got, []string{"build"}) {
		t.Errorf("过滤: %q", got)
	}
}

func TestRememberSSHHostPersists(t *testing.T) {
	a := newTestWorkbench()
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	for _, h := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "5"} {
		a.rememberSSHHost(h)
	}
	b := newTestWorkbench()
	b.layoutPath = a.layoutPath
	b.loadLayoutState()
	want := []string{"5", "11", "10", "9", "8", "7", "6", "4", "3", "2"}
	if !slices.Equal(b.sshRecentHosts, want) {
		t.Fatalf("最近主机 = %q, want %q", b.sshRecentHosts, want)
	}
}

func TestCreateSSHWorkspaceFromModal(t *testing.T) {
	got := make(chan client.CreateWorkspaceRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req client.CreateWorkspaceRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got <- req
		_ = json.NewEncoder(w).Encode(client.Workspace{ID: "s-new", Name: "dev", Kind: "ssh", SSHHost: req.SSHHost, Agent: "shell"})
	}))
	t.Cleanup(srv.Close)
	a := newTestWorkbench()
	a.cli = client.New(strings.TrimPrefix(srv.URL, "http://"))
	a.sshConfigHosts = []string{"dev"}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	tt.Click("SSH 主机")
	tt.Frame()
	if a.fKind != 2 || !tt.HasText("远端目录（可选）") || tt.HasText("项目目录") || tt.HasText("初始 Prompt（可选）") {
		t.Fatalf("SSH 表单异常: kind=%d %q", a.fKind, tt.Texts())
	}
	tt.Click("dev")
	a.fRemoteDir = " ~/work "
	a.submitNewWorkspace()

	select {
	case req := <-got:
		if req.Kind != "ssh" || req.Agent != "shell" || req.SSHHost != "dev" || req.RemoteDir != "~/work" || req.Dir != "" {
			t.Fatalf("请求异常: %+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("没有发出创建请求")
	}
	for i := 0; i < 100 && a.createOpen; i++ {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if a.createOpen || a.selID != "s-new" || !slices.Equal(a.sshRecentHosts, []string{"dev"}) {
		t.Fatalf("创建后状态异常: open=%v sel=%q recent=%q", a.createOpen, a.selID, a.sshRecentHosts)
	}
}

func TestCreateSSHWorkspaceFailureKeepsModal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "SSH 主机无效"})
	}))
	t.Cleanup(srv.Close)
	a := newTestWorkbench()
	a.cli = client.New(strings.TrimPrefix(srv.URL, "http://"))
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	tt.Click("SSH 主机")
	tt.Frame()
	a.fSSHHost = "bad host"
	a.submitNewWorkspace()
	for i := 0; i < 500 && a.fErr == ""; i++ {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	tt.Frame()
	if !a.createOpen || a.fErr != "SSH 主机无效" || !tt.HasText("SSH 主机无效") {
		t.Fatalf("失败后弹窗应保留错误: open=%v err=%q %q", a.createOpen, a.fErr, tt.Texts())
	}
	if a.fSSHHost != "bad host" || len(a.sshRecentHosts) != 0 {
		t.Fatalf("失败后状态异常: host=%q recent=%q", a.fSSHHost, a.sshRecentHosts)
	}
}

func TestSSHSubmitDisabledWhileHostEmpty(t *testing.T) {
	a := newTestWorkbench()
	a.sshConfigHosts = []string{"build"}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	tt.Click("SSH 主机")
	check := func(disabled bool) {
		t.Helper()
		tt.Frame()
		button, ok := tt.AccessByRole(ui.RoleButton, "创建并进入终端")
		if !ok || button.Disabled != disabled {
			t.Fatalf("host=%q: ok=%v Disabled=%v", a.fSSHHost, ok, button.Disabled)
		}
	}
	check(true)
	onUI(a, func() { a.fSSHHost = "  " })()
	check(true)
	tt.Click("build")
	check(false)
}

func TestSSHModeSwitchBackRestoresFields(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	for _, mode := range []string{"本地目录", "Worktree 隔离"} {
		tt.Click("SSH 主机")
		tt.Frame()
		tt.Click(mode)
		tt.Frame()
		for _, want := range []string{"项目目录", "Agent / 终端", "初始 Prompt（可选）", "✓ Git 仓库（默认分支 main）"} {
			if !tt.HasText(want) {
				t.Errorf("%s: 缺少 %q: %q", mode, want, tt.Texts())
			}
		}
		if tt.HasText("远端目录（可选）") {
			t.Errorf("%s: 还显示着 SSH 字段", mode)
		}
	}
	// 重新打开弹窗回到默认模式。
	tt.Click("SSH 主机")
	tt.Click("取消")
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	if a.fKind != 0 {
		t.Errorf("重开后 kind = %d", a.fKind)
	}
}

// 表单各字段之间的间距一致，没有主机建议时也不能多出空白。
func TestSSHFormSpacing(t *testing.T) {
	for _, hosts := range [][]string{nil, {"build"}} {
		a := newTestWorkbench()
		a.sshConfigHosts = hosts
		attachFakeTerm(t, a, "s-1", "agent", "ready\n")
		tt := ui.NewTester(a.view, 1100, 760)
		tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
		tt.Click("SSH 主机")
		tt.Frame()
		find := func(role ui.AccessRole, name string) ui.Rect {
			t.Helper()
			info, ok := tt.AccessByRole(role, name)
			if !ok {
				t.Fatalf("找不到 %q: %+v", name, tt.AccessAll())
			}
			return info.Bounds
		}
		caption := func(text string) ui.Rect {
			t.Helper()
			r, ok := tt.Find(text)
			if !ok {
				t.Fatalf("找不到 %q: %q", text, tt.Texts())
			}
			return r
		}
		above := find(ui.RoleTextField, "主机")
		if len(hosts) > 0 {
			chip := find(ui.RoleButton, "build")
			if gap := chip.Y - (above.Y + above.H); gap != 6 {
				t.Errorf("主机输入框到建议 = %v", gap)
			}
			above = chip
		}
		dir := find(ui.RoleTextField, "远端目录（可选）")
		name := caption("名称（可选）")
		if first, second := caption("远端目录（可选）").Y-(above.Y+above.H), name.Y-(dir.Y+dir.H); first != 12 || second != 12 {
			t.Errorf("hosts=%q: 字段间距 = %v, %v，应为 12", hosts, first, second)
		}
	}
}

// 加了第三个模式后，弹窗标题仍应排在一行里。
func TestNewWorkspaceTitleStaysOnOneLine(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	tt.Frame()
	title, ok := tt.Find("新建 Worktree / Agent 工作区")
	if !ok || title.H > 24 {
		t.Fatalf("标题换行了: ok=%v %+v", ok, title)
	}
}

func TestSSHPasteUploadsAndInsertsRemotePaths(t *testing.T) {
	a := newSSHTestWorkbench()
	tt := ui.NewTester(a.view, 1240, 760)
	var gotHost string
	var gotPaths []string
	a.sshUpload = func(_ context.Context, host string, paths []string) ([]string, error) {
		gotHost, gotPaths = host, paths
		return []string{"/home/me/a b.png", "/home/me/c.png"}, nil
	}
	pasted := make(chan string, 1)
	a.uploadToSSH("s-ssh", []string{"/tmp/a b.png", "/tmp/c.png"}, func(s string) { pasted <- s })
	deadline := time.Now().Add(3 * time.Second)
	for len(pasted) == 0 && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if len(pasted) == 0 {
		t.Fatal("没有粘贴")
	}
	if got := <-pasted; got != "'/home/me/a b.png' /home/me/c.png " || gotHost != "me@dev" || !slices.Equal(gotPaths, []string{"/tmp/a b.png", "/tmp/c.png"}) {
		t.Errorf("粘贴 %q，上传 %s %v", got, gotHost, gotPaths)
	}
	a.sshUpload = func(context.Context, string, []string) ([]string, error) { return nil, errors.New("boom") }
	a.uploadToSSH("s-ssh", []string{"/tmp/c.png"}, func(string) { t.Error("失败时不应粘贴") })
	for deadline = time.Now().Add(3 * time.Second); !tt.HasText("上传失败") && time.Now().Before(deadline); {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if !tt.HasText("上传失败") {
		t.Errorf("没有提示失败: %q", tt.Texts())
	}
}

func TestSSHHooksAskBeforeChangingRemote(t *testing.T) {
	a := newSSHTestWorkbench()
	calls := make(chan bool, 2)
	a.sshSetHooks = func(_ context.Context, host string, enable bool) (engine.SSHAgentHooks, error) {
		if host != "me@dev" {
			t.Errorf("host = %s", host)
		}
		calls <- enable
		return engine.SSHAgentHooks{Claude: true, CodexCustom: true}, nil
	}
	tt := ui.NewTester(a.view, 1240, 760)
	a.askSSHHooks("me@dev", true)
	a.publish()
	tt.Frame()
	if !tt.HasText("在 me@dev 上接入 Agent 状态？") || len(calls) != 0 {
		t.Fatalf("应先确认: %q", tt.Texts())
	}
	if err := tt.Click("接入"); err != nil {
		t.Fatal(err)
	}
	want := sshHooksDone("me@dev", engine.SSHAgentHooks{Claude: true, CodexCustom: true})
	for deadline := time.Now().Add(3 * time.Second); !tt.HasText(want) && time.Now().Before(deadline); {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if !tt.HasText(want) || !strings.Contains(want, "Claude Code") || !strings.Contains(want, "没有改动") || !<-calls || a.sshHooksBusy {
		t.Errorf("没有显示结果: %q", tt.Texts())
	}
}

func TestSSHHooksMenuOnlyOnSSHWorkspaces(t *testing.T) {
	a := newSSHTestWorkbench()
	tt := ui.NewTester(a.view, 1240, 760)
	for card, want := range map[string]bool{"SSH · me@dev · ~/work": true, "feat/login": false} {
		if err := tt.RightClick(card); err != nil {
			t.Fatal(err)
		}
		menu := tt.Menu()
		for _, item := range []string{"接入远端 Agent 状态…", "移除远端 Agent 状态…"} {
			if len(menu) == 0 || slices.Contains(menu, item) != want {
				t.Errorf("%s 的菜单 = %q", card, menu)
			}
		}
		tt.CloseMenu()
	}
}
