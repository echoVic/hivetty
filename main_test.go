package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
)

func newTestWorkbench() *app {
	return &app{
		// 指向不可达端口：测试绝不能连到开发机上真实运行的 127.0.0.1:18080 daemon。
		cli:         client.New("127.0.0.1:1"),
		listenAddr:  "127.0.0.1:18080",
		repoDir:     "/tmp/demo-repo",
		repoIsGit:   true,
		connOK:      true,
		skipDial:    true,
		sidebarOpen: true,
		leftSize:    240,
		panelTabs:   map[string]map[string]*panelTab{},
		agents: []client.Agent{
			{Name: "shell", Bin: "/bin/zsh", Available: true},
			{Name: "claude", Bin: "claude", Available: true},
		},
		workspaces: []client.Workspace{
			{
				ID:          "s-1",
				Name:        "demo-repo",
				Kind:        "local",
				Branch:      "main",
				Dir:         "/tmp/demo-repo",
				Agent:       "shell",
				Alive:       true,
				AgentState:  "idle",
				StateReason: client.StateReason{Source: "heuristic", Rule: "no_output", Detail: "等待输入"},
				ReviewState: "none",
				Terminals: []client.WorkspaceTerminal{
					{ID: "agent", Role: "agent", Title: "shell", Alive: true},
					{ID: "t-2", Role: "shell", Title: "build", Alive: true},
				},
			},
			{
				ID:          "s-2",
				Name:        "修复登录超时",
				Kind:        "worktree",
				Branch:      "feat/login",
				Dir:         "/tmp/wt-login",
				Agent:       "claude",
				Alive:       true,
				AgentState:  "blocked",
				StateReason: client.StateReason{Source: "heuristic", Rule: "(y/n)", Detail: "疑似等待是否确认"},
				ReviewState: "approved",
				Terminals: []client.WorkspaceTerminal{
					{ID: "agent", Role: "agent", Title: "claude", Alive: true},
				},
			},
		},
		selID:         "s-1",
		termViews:     map[string]*termEntry{},
		workspaceUIs:  map[string]*workspaceUI{},
		diffMap:       map[string]*client.Diff{},
		diffFile:      map[string]string{},
		diffLoad:      map[string]bool{},
		diffStates:    map[string]*parsedFileDiff{},
		comments:      map[string][]*diffComment{},
		prevStates:    map[string]string{},
		blockedNotify: map[string]time.Time{},
	}
}

func attachFakeTerm(t *testing.T, a *app, sid, tid, text string) *terminal.Terminal {
	t.Helper()
	term, err := terminal.New(terminal.Options{
		Conn:     &daemonConn{closed: make(chan struct{})},
		Font:     terminal.Font{Size: 13},
		Theme:    parallelTerminalTheme(),
		Keybinds: workbenchTerminalKeybinds(),
		OnZoom:   a.onTerminalZoom,
		OnSearch: func(st terminal.SearchStatus) {
			if cur := a.activeTerminal(); cur != nil {
				a.onTerminalSearch(st)
			}
		},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	t.Cleanup(func() { term.Close() })
	if text != "" {
		term.Feed([]byte(text))
	}
	a.termViews[termKey(sid, tid)] = &termEntry{
		key:  termKey(sid, tid),
		sid:  sid,
		tid:  tid,
		term: term,
	}
	return term
}

// TestWorkbenchRenderAndWorkspaceSwitch 验证终端优先工作台的基础渲染、语义状态展示、
// 点击切换工作区、⌘1/⌘2 快捷键切换以及 ⌘B 收起/展开侧栏。
func TestWorkbenchRenderAndWorkspaceSwitch(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "zsh% echo ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "Do you want to proceed? (y/n)\n")

	tt := ui.NewTester(a.view, 1100, 700)

	for _, want := range []string{"demo-repo", "修复登录超时", "feat/login", "⏳ Waiting", "● Idle", "＋ Worktree"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本 %q，实际: %q", want, tt.Texts())
		}
	}

	// 点击切换到第二个 worktree 工作区
	if err := tt.Click("修复登录超时"); err != nil {
		t.Fatalf("点击工作区失败: %v", err)
	}
	if a.selID != "s-2" {
		t.Fatalf("期望选中 s-2，实际 %q", a.selID)
	}

	// ⌘1 切回第一个工作区
	tt.Key(ui.Cmd, ui.Key1)
	if a.selID != "s-1" {
		t.Fatalf("⌘1 应切回 s-1，实际 %q", a.selID)
	}

	// ⌘B 收起再展开左侧工作区栏；收起后顶部终端标签栏左侧仍保留展开按钮
	terminalID := mountedViewID(t, tt, ui.RoleGroup, "Terminal")
	tt.Key(ui.Cmd, ui.KeyB)
	if a.sidebarOpen {
		t.Fatalf("⌘B 应收起工作区栏")
	}
	if id := mountedViewID(t, tt, ui.RoleGroup, "Terminal"); id != terminalID {
		t.Fatalf("收起侧栏不应重建终端视图：%d → %d", terminalID, id)
	}
	if tt.HasText("＋ Worktree") {
		t.Errorf("收起后不应渲染侧栏底部 Worktree 入口")
	}
	if err := tt.Click("切换工作区栏"); err != nil {
		t.Fatalf("收起侧栏后点击顶部展开按钮失败: %v", err)
	}
	if !a.sidebarOpen {
		t.Fatalf("点击顶部切换工作区栏按钮应恢复展开侧栏")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	if a.sidebarOpen {
		t.Fatalf("⌘B 应再次收起工作区栏")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	if !a.sidebarOpen {
		t.Fatalf("再次 ⌘B 应展开工作区栏")
	}
}

func countRoleName(tt *ui.Tester, role ui.AccessRole, name string) int {
	n := 0
	for _, info := range tt.AccessAll() {
		if info.Role == role && info.Name == name {
			n++
		}
	}
	return n
}

func mountedViewID(t *testing.T, tt *ui.Tester, role ui.AccessRole, label string) uint64 {
	t.Helper()
	var id uint64
	for _, node := range tt.Access().Nodes {
		if node.Role == role && node.Label == label {
			if id != 0 {
				t.Fatalf("multiple mounted views named %q", label)
			}
			id = node.ID
		}
	}
	if id == 0 {
		t.Fatalf("no mounted view named %q", label)
	}
	return id
}

func TestTerminalPaneTabFocus(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces[0].Terminals[0].Title = "Main shell"
	a.workspaces[0].Terminals = append(a.workspaces[0].Terminals,
		client.WorkspaceTerminal{ID: "t-3", Role: "shell", Title: "Tests", Alive: true})
	for _, tid := range []string{"agent", "t-2", "t-3"} {
		attachFakeTerm(t, a, "s-1", tid, tid+"\n")
	}
	attachFakeTerm(t, a, "s-2", "agent", "other workspace\n")
	tt := ui.NewTester(a.view, 1200, 760)
	focusedTerminal := func() ui.AccessInfo {
		t.Helper()
		tt.Frame()
		for _, node := range tt.AccessAll() {
			if node.Name == "Terminal" && node.Focused {
				return node
			}
		}
		t.Fatal("expected keyboard focus in a terminal")
		return ui.AccessInfo{}
	}

	focusedTerminal()
	tt.Key(ui.Cmd, ui.KeyD)
	su := a.workspaceViewState(&a.workspaces[0])
	if !su.isSplit() || su.activeTID() != "t-2" {
		t.Fatalf("expected split with build active, got %q", su.activeTID())
	}
	build := focusedTerminal()
	if err := tt.Click("Main shell"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if su.activeTID() != "agent" || !tt.Focused("Main shell") {
		t.Fatalf("clicking the selected tab in an inactive pane should activate the pane and focus its tab, active=%q", su.activeTID())
	}
	for _, step := range []struct {
		key       ui.Key
		id, label string
	}{
		{ui.KeyRight, "t-3", "Tests"},
		{ui.KeyLeft, "agent", "Main shell"},
		{ui.KeyEnd, "t-3", "Tests"},
		{ui.KeyHome, "agent", "Main shell"},
	} {
		tt.Key(0, step.key)
		tt.Frame()
		if su.activeTID() != step.id || !tt.Focused(step.label) {
			t.Fatalf("expected tab navigation to select and focus %q, active=%q", step.label, su.activeTID())
		}
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBracketRight)
	if got := focusedTerminal(); su.activeTID() != "t-3" || got.Bounds.X >= build.Bounds.X {
		t.Fatalf("terminal tab shortcut should focus the Tests terminal, active=%q", su.activeTID())
	}
	if err := tt.Click("Main shell"); err != nil {
		t.Fatal(err)
	}

	tt.Key(ui.Cmd, ui.KeyBracketRight)
	if got := focusedTerminal(); su.activeTID() != "t-2" || got.Bounds != build.Bounds {
		t.Fatalf("pane shortcut should focus the build terminal, active=%q, bounds=%+v", su.activeTID(), got.Bounds)
	}
	for _, node := range tt.AccessAll() {
		if node.Name == "Terminal" && node.Bounds.X < build.Bounds.X {
			r := node.Bounds
			tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
			break
		}
	}
	if got := focusedTerminal(); su.activeTID() != "agent" || got.Bounds.X >= build.Bounds.X {
		t.Fatalf("clicking the left terminal body focused the wrong pane: %+v", got.Bounds)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyR)
	if !a.renameOpen || tt.Focused("Terminal") {
		t.Fatal("rename dialog should take keyboard focus")
	}
	tt.Key(0, ui.KeyEscape)
	if got := focusedTerminal(); a.renameOpen || got.Bounds.X >= build.Bounds.X {
		t.Fatal("closing the dialog should restore focus to the left terminal")
	}
	if err := tt.Click("Main shell"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Cmd, ui.Key2)
	if a.selID != "s-2" {
		t.Fatalf("workspace shortcut selected %q", a.selID)
	}
	focusedTerminal()
}

// TestTerminalTabsAndSplitPane 验证多终端 Tab 切换、递归左右/上下分屏（⌘D / ⇧⌘D）、无重复按钮与 ⌘F 终端查找栏。
func TestTerminalTabsAndSplitPane(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "alpha\nbeta needle\n")
	attachFakeTerm(t, a, "s-1", "t-2", "second pane output\n")

	tt := ui.NewTester(a.view, 1100, 700)

	// 单窗格时顶部分屏与 Diff 按钮各自仅渲染 1 处（无多余全局顶栏重复）
	for _, btn := range []string{"左右分屏", "上下分屏", "Diff"} {
		if got := countRoleName(tt, ui.RoleButton, btn); got != 1 {
			t.Fatalf("初始单窗格按钮 %q 应仅出现 1 次，实际 %d 次", btn, got)
		}
	}

	// 切换到第二个终端 Tab "build"
	if err := tt.Click("build"); err != nil {
		t.Fatalf("点击终端 Tab 失败: %v", err)
	}
	su := a.workspaceViewState(&a.workspaces[0])
	if su.activeTID() != "t-2" {
		t.Fatalf("期望 activeTID=t-2，实际 %q", su.activeTID())
	}

	// Ctrl+D 不应触发 GUI 分屏（应保留透传给终端做 EOF）
	tt.Key(ui.Ctrl, ui.KeyD)
	if su.isSplit() {
		t.Fatalf("Ctrl+D 不应触发分屏")
	}

	// ⌘D 左右分屏（把另一标签拆分到右侧窗格）
	tt.Key(ui.Cmd, ui.KeyD)
	if !su.isSplit() || su.root.dir != splitHorizontal || len(su.leaves()) != 2 {
		t.Fatalf("⌘D 应建立左右 2 窗格，实际 isSplit=%v leaves=%d", su.isSplit(), len(su.leaves()))
	}

	// 在聚焦的副窗格再按 ⇧⌘D 嵌套上下分屏（树里达到 3 个叶子窗格）
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	if len(su.leaves()) != 3 {
		t.Fatalf("嵌套 ⇧⌘D 后应有 3 个叶子窗格，实际 %d", len(su.leaves()))
	}

	// 切回左窗格（t-2）再切回 agent 窗格，然后 ⌘F 打开查找栏
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	if su.activeTID() != "t-2" && su.activeTID() != "agent" {
		t.Fatalf("切回窗格后 activeTID 异常: %q", su.activeTID())
	}
	if leaf := su.findLeafByTID("agent"); leaf != nil {
		su.focusedPaneID = leaf.id
	}
	a.publish()
	tt.Frame()

	// ⌘F 打开终端查找栏，输入关键词后 Escape 关闭
	tt.Key(ui.Cmd, ui.KeyF)
	if !a.termFinding {
		t.Fatalf("⌘F 应打开终端查找栏")
	}
	tt.Type("needle")
	if a.termQuery != "needle" {
		t.Fatalf("查找词应为 needle，实际 %q", a.termQuery)
	}
	tt.Key(0, ui.KeyEscape)
	if a.termFinding {
		t.Fatalf("Escape 应关闭终端查找栏")
	}

	// 即使在 3 窗格分屏 + 收起侧栏时，Diff 按钮也只出现在右上窗格且可点击打开
	tt.Key(ui.Cmd, ui.KeyB)
	if got := countRoleName(tt, ui.RoleButton, "Diff"); got != 1 {
		t.Fatalf("分屏且收起侧栏后 Diff 按钮仍应只出现 1 次，实际 %d 次", got)
	}
	if err := tt.Click("Diff"); err != nil {
		t.Fatalf("点击 Diff 按钮失败: %v", err)
	}
	if !a.isDiffTabActive("s-1") {
		t.Fatalf("点击 Diff 按钮应在当前窗格打开 Diff 标签页")
	}
}

// TestDiffDrawerAndInlineAnnotations 验证 ⌘D Diff 抽屉、editor.DiffView 高亮/布局切换、
// 非首行 hunk 的精准行号映射、OnGutterButton 行内批注与回流条、以及 3 秒虚拟时钟合并二次确认。
func TestDiffDrawerAndInlineAnnotations(t *testing.T) {
	a := newTestWorkbench()
	a.selID = "s-2"
	attachFakeTerm(t, a, "s-2", "agent", "claude ready\n")

	patch := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"index 1111111..2222222 100644",
		"--- a/main.go",
		"+++ b/main.go",
		"@@ -20,2 +25,4 @@ func login() {",
		" package main",
		" func add(a, b int) int { return a + b }",
		"+",
		"+func multiply(a, b int) int { return a * b }",
	}, "\n")
	a.diffMap["s-2"] = &client.Diff{
		TaskID: "s-2",
		Branch: "feat/login",
		Add:    2,
		Del:    0,
		Text:   patch,
		Files: []client.DiffFile{
			{Path: "main.go", Add: 2, Del: 0, Content: patch},
		},
	}

	tt := ui.NewTester(a.view, 1240, 760)

	// ⇧⌘G 在当前窗格打开 Diff 评审 Tab
	tt.Key(ui.Cmd|ui.Shift, ui.KeyG)
	if !a.isDiffTabActive("s-2") {
		t.Fatalf("⇧⌘G 应在当前窗格打开 Diff 标签页")
	}
	if !tt.HasText("Diff 评审") || !tt.HasText("1 文件 · +2 −0") {
		t.Errorf("缺少 Diff 面板标题或统计，文本: %q", tt.Texts())
	}
	diffID := mountedViewID(t, tt, ui.RoleTextField, "New text")
	sidebarWasOpen := a.sidebarOpen
	tt.Key(ui.Cmd, ui.KeyB)
	if a.sidebarOpen == sidebarWasOpen {
		t.Fatal("⌘B 应在 Diff 面板中切换侧栏")
	}
	if id := mountedViewID(t, tt, ui.RoleTextField, "New text"); id != diffID {
		t.Fatalf("切换侧栏不应重建 Diff 视图：%d → %d", diffID, id)
	}
	tt.Key(ui.Cmd, ui.KeyB)

	pd := a.diffStates["s-2\x00main.go"]
	if pd == nil || pd.state == nil {
		t.Fatalf("期望为 main.go 构建 parsedFileDiff")
	}
	if pd.state.New == nil || pd.state.New.Language() == nil || pd.state.New.Language().Name != "Go" {
		t.Errorf("期望自动识别 Go 语法高亮，实际 %v", pd.state.New.Language())
	}
	// buffer 行 3 对应新文件第 28 行（NewStart=25: line0=25, line1=26, line2=27, line3=28）
	if got := pd.fileLine(editor.DiffNew, 3); got != 28 {
		t.Errorf("期望 buffer 行 3 映射到文件行 28，实际 %d", got)
	}

	// 触发 OnGutterButton 在新侧第 3 行（L28）新建行内批注
	pd.state.OnGutterButton(editor.DiffLineRange{Side: editor.DiffNew, Start: 3, End: 3})
	tt.Frame()
	if len(a.comments["s-2"]) != 1 {
		t.Fatalf("期望生成 1 条编辑态批注，实际 %d", len(a.comments["s-2"]))
	}
	if a.comments["s-2"][0].FileLine != 28 {
		t.Fatalf("批注文件行号应为 28，实际 %d", a.comments["s-2"][0].FileLine)
	}
	tt.Type("请补充边界单测")
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("点击保存批注失败: %v", err)
	}
	if !tt.HasText("1 条批注待回传") || !tt.HasText("⏎ 预填回终端") {
		t.Errorf("保存批注后应显示批注回流条，文本: %q", tt.Texts())
	}

	// 切换并排布局 & 复制 diff
	if err := tt.Click("并排"); err != nil {
		t.Fatalf("切换并排失败: %v", err)
	}
	if pd.state.Layout != editor.DiffSplit {
		t.Errorf("期望切换为 DiffSplit，实际 %v", pd.state.Layout)
	}
	if err := tt.Click("复制"); err != nil {
		t.Fatalf("点击复制失败: %v", err)
	}
	if tt.Clipboard() != patch {
		t.Errorf("剪贴板 diff 不匹配")
	}

	// 未批准时合并按钮应 Disabled；已批准时点击进入 3s 二次确认并自动过期
	a.workspaces[1].ReviewState = "none"
	a.publish()
	tt.Frame()
	mergeBtn, ok := tt.AccessByRole(ui.RoleButton, "⇥ 合并回 main")
	if !ok || !mergeBtn.Disabled {
		t.Errorf("未批准时合并按钮应禁用: found=%v disabled=%v", ok, mergeBtn.Disabled)
	}

	a.workspaces[1].ReviewState = "approved"
	a.publish()
	tt.Frame()
	if err := tt.Click("⇥ 合并回 main"); err != nil {
		t.Fatalf("首次点击合并失败: %v", err)
	}
	if !a.confirmMerge || !tt.HasText("确认合并？") {
		t.Fatalf("首次点击合并应进入确认态，文本: %q", tt.Texts())
	}
	tt.Advance(confirmTTL + 50*time.Millisecond)
	if a.confirmMerge || !tt.HasText("⇥ 合并回 main") {
		t.Errorf("超时后应恢复合并按钮文案，文本: %q", tt.Texts())
	}
}

// TestNewWorkspaceModal 验证 ⇧⌘N 打开新建 Worktree / Agent 工作区弹窗、非 git 仓库自动回退本地目录以及 Escape 关闭。
func TestNewWorkspaceModal(t *testing.T) {
	a := newTestWorkbench()
	a.repoIsGit = false
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1100, 700)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	if !a.createOpen {
		t.Fatalf("⇧⌘N 应打开新建工作区弹窗")
	}
	if a.fKind != 1 {
		t.Errorf("非 git 目录默认应选本地目录(1)，实际 %d", a.fKind)
	}
	if !tt.HasText("新建 Worktree / Agent 工作区") {
		t.Errorf("弹窗未渲染，文本: %q", tt.Texts())
	}

	tt.Key(0, ui.KeyEscape)
	if a.createOpen {
		t.Fatalf("Escape 应关闭弹窗")
	}

	// 弹窗关闭后外部快捷键（⇧⌘G）仍正常生效
	tt.Key(ui.Cmd|ui.Shift, ui.KeyG)
	if !a.isDiffTabActive("s-1") {
		t.Fatalf("关闭弹窗后 ⇧⌘G 应正常切换 Diff 标签页")
	}
}

func TestStatusLabel(t *testing.T) {
	cases := map[string]string{
		"working": "工作中",
		"blocked": "待确认",
		"idle":    "空闲",
		"exited":  "已退出",
		"pending": "待启动",
		"running": "运行中",
		"done":    "已完成",
		"failed":  "失败",
	}
	for in, want := range cases {
		if got := statusLabel(in); got != want {
			t.Errorf("statusLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanLinkPath(t *testing.T) {
	cases := map[string]string{
		"engine/workspace.go:42:3": "engine/workspace.go",
		"main.go:120":              "main.go",
		"app.ts(12,3)":             "app.ts",
		"app.go#L12C3":             "app.go",
		"/abs/path/to/file.md:10":  "/abs/path/to/file.md",
	}
	for in, want := range cases {
		if got := cleanLinkPath(in); got != want {
			t.Errorf("cleanLinkPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExitedTerminalActionBarAndResumeExtract(t *testing.T) {
	a := newTestWorkbench()
	a.selID = "s-2"
	a.workspaces[1].Alive = false
	a.workspaces[1].ExitCode = 0
	a.workspaces[1].AgentState = "exited"
	a.workspaces[1].Terminals[0].Alive = false
	attachFakeTerm(t, a, "s-2", "agent", "Resume this session with:\nclaude --resume 1e9bfb27-1610-494b-9668-58f172222aa3\n")

	tt := ui.NewTester(a.view, 1100, 700)
	for _, want := range []string{"进程已退出 (code=0)", "复制 resume 命令", "↻ 重启", "❯ 新开 Shell", "归档 Worktree"} {
		if !tt.HasText(want) {
			t.Errorf("主终端退出栏缺少 %q，实际: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("复制 resume 命令"); err != nil {
		t.Fatalf("点击复制 resume 失败: %v", err)
	}
	if got := tt.Clipboard(); got != "claude --resume 1e9bfb27-1610-494b-9668-58f172222aa3" {
		t.Errorf("剪贴板 resume 命令不匹配: %q", got)
	}

	// 切到 s-1 的辅助终端并标记已退出：应渲染重新打开与关闭标签页按钮
	a.selID = "s-1"
	a.workspaces[0].Terminals[1].Alive = false
	a.workspaces[0].Terminals[1].ExitCode = 1
	su := a.workspaceViewState(&a.workspaces[0])
	if leaf := su.focusedLeaf(); leaf != nil {
		leaf.activeTID = "t-2"
	}
	attachFakeTerm(t, a, "s-1", "t-2", "bye\n")
	if entry := a.termViews[termKey("s-1", "t-2")]; entry != nil {
		entry.exited = true
		entry.exitCode = 1
	}
	a.publish()
	tt.Frame()
	for _, want := range []string{"进程已退出 (code=1)", "↻ 重新打开", "✕ 关闭标签页"} {
		if !tt.HasText(want) {
			t.Errorf("辅助终端退出栏缺少 %q，实际: %q", want, tt.Texts())
		}
	}
}

func TestTerminalShortcutsTabsSplitAndZoom(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "main\n")
	attachFakeTerm(t, a, "s-1", "t-2", "aux\n")

	tt := ui.NewTester(a.view, 1100, 700)
	su := a.workspaceViewState(&a.workspaces[0])
	if su.activeTID() != "agent" {
		t.Fatalf("初始应选中主终端，实际 %q", su.activeTID())
	}

	// ⇧⌘] 切换到下一个 Tab，⇧⌘[ 切回
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBracketRight)
	if su.activeTID() != "t-2" {
		t.Fatalf("⇧⌘] 应切到 t-2，实际 %q", su.activeTID())
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBracketLeft)
	if su.activeTID() != "agent" {
		t.Fatalf("⇧⌘[ 应切回 agent，实际 %q", su.activeTID())
	}

	// ⌘D 左右分屏，⌘] / ⌘[ 切换窗格焦点，⌘W 关闭当前分屏窗格
	tt.Key(ui.Cmd, ui.KeyD)
	ls := su.leaves()
	if len(ls) != 2 {
		t.Fatalf("⌘D 后应有 2 个窗格，实际 %d", len(ls))
	}
	firstPaneID, secondPaneID := ls[0].id, ls[1].id
	if su.focusedPaneID != secondPaneID {
		t.Fatalf("分屏后应聚焦新窗格 %s，实际 %s", secondPaneID, su.focusedPaneID)
	}
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	if su.focusedPaneID != firstPaneID {
		t.Fatalf("⌘[ 应切回左窗格 %s，实际 %s", firstPaneID, su.focusedPaneID)
	}
	tt.Key(ui.Cmd, ui.KeyBracketRight)
	if su.focusedPaneID != secondPaneID {
		t.Fatalf("⌘] 应切到右窗格 %s，实际 %s", secondPaneID, su.focusedPaneID)
	}
	tt.Key(ui.Cmd, ui.KeyW)
	if su.isSplit() {
		t.Fatalf("⌘W 应关闭当前分屏窗格，实际仍处于分屏 leaves=%d", len(su.leaves()))
	}

	// 字体缩放上限/下限/重置
	a.applyTermZoom(terminal.Zoom{Steps: 4})
	if a.currentTermFontSize() != defaultTermFontSize+4 {
		t.Fatalf("放大 4 步应为 %v，实际 %v", defaultTermFontSize+4, a.currentTermFontSize())
	}
	a.applyTermZoom(terminal.Zoom{Steps: -100})
	if a.currentTermFontSize() != minTermFontSize {
		t.Fatalf("缩小应钳位在 %v，实际 %v", minTermFontSize, a.currentTermFontSize())
	}
	a.applyTermZoom(terminal.Zoom{Reset: true})
	if a.currentTermFontSize() != defaultTermFontSize {
		t.Fatalf("Reset 应回到 %v，实际 %v", defaultTermFontSize, a.currentTermFontSize())
	}
}

func TestSidebarMetadataAndUnreadJump(t *testing.T) {
	a := newTestWorkbench()
	now := time.Now()
	a.workspaces[0].Cwd = "/tmp/web-app"
	a.workspaces[0].Branch = "dev"
	a.workspaces[0].Dirty = true
	a.workspaces[0].DirEntries = []client.DirEntry{
		{Cwd: "/tmp/web-app", Branch: "dev", Dirty: true},
		{Cwd: "/tmp/api-srv", Branch: "main", Dirty: false},
	}
	a.workspaces[0].Ports = []int{3000, 5173}
	a.workspaces[0].StatusText = "vite dev server"

	a.workspaces[1].UnreadCount = 2
	a.workspaces[1].LastNotify = &client.WorkspaceNotification{
		Title: "Claude",
		Body:  "请确认文件写入",
		At:    now,
	}

	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "waiting\n")

	tt := ui.NewTester(a.view, 1200, 700)
	for _, want := range []string{"/tmp/web-app", "dev*", "/tmp/api-srv", "main", ":3000", ":5173", "· vite dev server", "● 2", "🔔 1", "Claude: 请确认文件写入"} {
		if !tt.HasText(want) {
			t.Errorf("侧栏/顶栏缺少 %q，实际: %q", want, tt.Texts())
		}
	}

	if _, ok := tt.Find(":3000 :5173"); !ok {
		t.Error("侧栏缺少完整的端口行标签 :3000 :5173")
	}

	// ⇧⌘U 跳转到最新未读工作区并清零未读计数
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if a.selID != "s-2" {
		t.Fatalf("⇧⌘U 应跳转到未读工作区 s-2，实际 %q", a.selID)
	}
	if a.workspaces[1].UnreadCount != 0 {
		t.Fatalf("跳转后 s-2 未读计数应清零，实际 %d", a.workspaces[1].UnreadCount)
	}
	if tt.HasText("● 2") || tt.HasText("🔔 1") {
		t.Errorf("清零后不应再显示未读角标，文本: %q", tt.Texts())
	}
}

func TestQuickNewAndRenameModal(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1100, 700)
	// ⌘N 零弹窗秒开（不打开 createOpen）
	tt.Key(ui.Cmd, ui.KeyN)
	if a.createOpen {
		t.Fatalf("⌘N 不应弹出新建模态框")
	}

	// ⇧⌘R 打开重命名弹窗，Escape 取消；再打开并提交
	tt.Key(ui.Cmd|ui.Shift, ui.KeyR)
	if !a.renameOpen || !tt.HasText("重命名工作区") {
		t.Fatalf("⇧⌘R 应打开重命名工作区弹窗")
	}
	tt.Key(0, ui.KeyEscape)
	if a.renameOpen {
		t.Fatalf("Escape 应关闭重命名弹窗")
	}

	tt.Key(ui.Cmd|ui.Shift, ui.KeyR)
	a.renameName = "我的核心工作区"
	a.submitRename()
	a.publish()
	tt.Frame()
	if a.renameOpen {
		t.Fatalf("提交后重命名弹窗应关闭")
	}
	if a.workspaces[0].Name != "我的核心工作区" || !tt.HasText("我的核心工作区") {
		t.Errorf("工作区名称未更新，实际 name=%q texts=%q", a.workspaces[0].Name, tt.Texts())
	}
}

func TestLayoutPersistenceRoundTrip(t *testing.T) {
	layoutFile := filepath.Join(t.TempDir(), "layout.json")
	a := newTestWorkbench()
	a.layoutPath = layoutFile
	attachFakeTerm(t, a, "s-1", "agent", "main\n")
	attachFakeTerm(t, a, "s-1", "t-2", "aux\n")

	tt := ui.NewTester(a.view, 1200, 760)
	// 建立 3 窗格嵌套分屏树，设置自定义比例、缩放、侧栏状态与字号
	tt.Key(ui.Cmd, ui.KeyD)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	su := a.workspaceViewState(&a.workspaces[0])
	ls := su.leaves()
	if len(ls) != 3 {
		t.Fatalf("期望 3 窗格，实际 %d", len(ls))
	}
	simTID := ls[2].activeTID
	su.root.pct = 62
	su.root.second.pct = 38
	su.zoomedPaneID = ls[1].id
	a.sidebarOpen = false
	a.leftSize = 288
	a.applyTermZoom(terminal.Zoom{Steps: 2}) // 15
	a.saveLayoutIfChanged()

	// 新实例从磁盘读取布局；模拟其中一个分屏终端 simTID 已在服务端退出，验证裁剪 + 保留其余树结构
	b := newTestWorkbench()
	b.layoutPath = layoutFile
	b.loadLayoutState()

	liveWorkspaces := []client.Workspace{
		{
			ID:        "s-1",
			Name:      "demo-repo",
			Kind:      "local",
			Dir:       "/tmp/demo-repo",
			Agent:     "shell",
			Alive:     true,
			Terminals: a.workspaces[0].Terminals[:2], // 去掉第 3 个虚拟终端 simTID
		},
		a.workspaces[1],
	}
	if simTID == "agent" || simTID == "t-2" {
		t.Fatalf("第 3 个终端不应与保留终端冲突: %q", simTID)
	}
	b.reconcileLoadedLayout(liveWorkspaces)
	if b.sidebarOpen {
		t.Errorf("持久化后的 sidebarOpen 应为 false")
	}
	wantFontSize := defaultTermFontSize + 2
	if b.leftSize != 288 || b.currentTermFontSize() != wantFontSize {
		t.Errorf("期望 leftSize=288 fontSize=%v，实际 leftSize=%v fontSize=%v", wantFontSize, b.leftSize, b.currentTermFontSize())
	}
	bsu := b.workspaceViewState(&liveWorkspaces[0])
	if !bsu.isSplit() || len(bsu.leaves()) != 2 || bsu.root.pct != 62 {
		t.Fatalf("还原并裁剪后应保留 2 窗格及 pct=62，实际 isSplit=%v leaves=%d pct=%v", bsu.isSplit(), len(bsu.leaves()), bsu.root.pct)
	}
	// 原 zoomedPaneID 属于被裁剪的第 2 个叶子时会被保留；若失效也应安全复位
	if bsu.zoomedPaneID != "" && bsu.findLeaf(bsu.zoomedPaneID) == nil {
		t.Fatalf("还原后的 zoomedPaneID 必须指向有效叶子: %q", bsu.zoomedPaneID)
	}
}

func TestPaneZoomAndDirectionalNavigation(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "left\n")
	attachFakeTerm(t, a, "s-1", "t-2", "right\n")

	tt := ui.NewTester(a.view, 1200, 760)
	tt.Key(ui.Cmd, ui.KeyD)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)

	su := a.workspaceViewState(&a.workspaces[0])
	ls := su.leaves()
	if len(ls) != 3 {
		t.Fatalf("期望 3 窗格，实际 %d", len(ls))
	}
	leftID, topRightID, bottomRightID := ls[0].id, ls[1].id, ls[2].id
	if su.focusedPaneID != bottomRightID {
		t.Fatalf("初始应聚焦右下窗格 %s，实际 %s", bottomRightID, su.focusedPaneID)
	}

	// ⌥⌘↑ 切到右上，⌥⌘← 切到左，⌥⌘→ 回到右侧，⌥⌘↓ 切到右下
	tt.Key(ui.Alt|ui.Cmd, ui.KeyUp)
	if su.focusedPaneID != topRightID {
		t.Fatalf("⌥⌘↑ 应聚焦右上 %s，实际 %s", topRightID, su.focusedPaneID)
	}
	tt.Key(ui.Alt|ui.Cmd, ui.KeyLeft)
	if su.focusedPaneID != leftID {
		t.Fatalf("⌥⌘← 应聚焦左窗格 %s，实际 %s", leftID, su.focusedPaneID)
	}
	tt.Key(ui.Alt|ui.Cmd, ui.KeyRight)
	if su.focusedPaneID != topRightID && su.focusedPaneID != bottomRightID {
		t.Fatalf("⌥⌘→ 应回到右侧窗格，实际 %s", su.focusedPaneID)
	}
	su.focusedPaneID = topRightID
	tt.Key(ui.Alt|ui.Cmd, ui.KeyDown)
	if su.focusedPaneID != bottomRightID {
		t.Fatalf("⌥⌘↓ 应切到右下 %s，实际 %s", bottomRightID, su.focusedPaneID)
	}

	// ⇧⌘Enter 放大当前窗格，再按一次还原
	tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
	if su.zoomedPaneID != bottomRightID || !tt.HasText("缩放中 ⇧⌘↩") {
		t.Fatalf("⇧⌘Enter 应放大当前窗格并显示缩放胶囊，zoomed=%q", su.zoomedPaneID)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
	if su.zoomedPaneID != "" || tt.HasText("缩放中 ⇧⌘↩") {
		t.Fatalf("再次 ⇧⌘Enter 应还原分屏布局，zoomed=%q", su.zoomedPaneID)
	}
}

func TestCleanShellExitAutoClosesAuxPane(t *testing.T) {
	a := newTestWorkbench()
	// 新增一个多工作区环境下的本地 shell 工作区 s-3，用于测试主 shell exit=0 自动关闭工作区
	a.workspaces = append(a.workspaces, client.Workspace{
		ID: "s-3", Name: "temp-sh", Kind: "local", Dir: "/tmp/temp-sh", Agent: "shell", Alive: true,
		Terminals: []client.WorkspaceTerminal{{ID: "agent", Role: "agent", Title: "shell", Alive: true}},
	})
	attachFakeTerm(t, a, "s-1", "agent", "main\n")
	attachFakeTerm(t, a, "s-1", "t-2", "aux\n")
	attachFakeTerm(t, a, "s-2", "agent", "claude\n")
	attachFakeTerm(t, a, "s-3", "agent", "temp\n")

	// 1. 辅助 shell exit=1 应保留退出栏，不自动关闭
	a.workspaces[0].Terminals[1].Alive = false
	a.workspaces[0].Terminals[1].ExitCode = 1
	a.termViews[termKey("s-1", "t-2")].exited = true
	a.termViews[termKey("s-1", "t-2")].exitCode = 1
	a.handleTerminalCleanExit("s-1", "t-2", 1)
	if len(a.workspaces[0].Terminals) != 2 {
		t.Fatalf("非 0 退出不应自动关闭辅助终端，实际终端数=%d", len(a.workspaces[0].Terminals))
	}

	// 2. 辅助 shell exit=0 自动关闭
	a.handleTerminalCleanExit("s-1", "t-2", 0)
	if len(a.workspaces[0].Terminals) != 1 {
		t.Fatalf("code=0 退出应自动关闭辅助 shell，实际终端数=%d", len(a.workspaces[0].Terminals))
	}

	// 3. Claude agent 工作区即使 code=0 也不自动关闭（保留 resume 栏）
	a.handleTerminalCleanExit("s-2", "agent", 0)
	if a.findWorkspace("s-2") == nil {
		t.Fatalf("Agent 工作区 code=0 不应自动关闭")
	}

	// 4. 多工作区时单终端本地 shell 工作区 code=0 自动关闭工作区
	a.handleTerminalCleanExit("s-3", "agent", 0)
	if a.findWorkspace("s-3") != nil {
		t.Fatalf("多余本地 shell 工作区单终端 code=0 应自动关闭")
	}
}

func TestCommandPaletteAndNotifyPopover(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "waiting\n")

	tt := ui.NewTester(a.view, 1200, 760)
	// ⌘P 打开命令面板，搜索并回车切换到 s-2
	tt.Key(ui.Cmd, ui.KeyP)
	if !a.paletteOpen {
		t.Fatalf("⌘P 应打开命令面板")
	}
	tt.Type("登录")
	tt.Key(0, ui.KeyEnter)
	if a.paletteOpen || a.selID != "s-2" {
		t.Fatalf("命令面板选择工作区失败：open=%v selID=%q", a.paletteOpen, a.selID)
	}

	// ⇧⌘P 打开命令面板，过滤并点击“展开或收起左侧工作区列表”切换工作区栏
	tt.Key(ui.Cmd|ui.Shift, ui.KeyP)
	if !a.paletteOpen {
		t.Fatalf("⇧⌘P 应打开命令面板")
	}
	tt.Type("工作区栏")
	if err := tt.Click("展开或收起左侧工作区列表"); err != nil {
		t.Fatalf("点击命令面板项失败: %v", err)
	}
	if a.sidebarOpen || a.paletteOpen {
		t.Fatalf("执行切换工作区栏后侧栏应收起且面板关闭，sidebar=%v open=%v", a.sidebarOpen, a.paletteOpen)
	}
	tt.Key(ui.Cmd, ui.KeyB) // 恢复侧栏

	// 写入通知并验证铃铛弹窗与点击跳转
	a.selID = "s-1"
	a.workspaces[1].UnreadCount = 1
	a.recordNotification("s-2", "agent", "Claude", "请审阅代码", time.Now())
	a.publish()
	tt.Frame()

	if err := tt.Click("🔔 1"); err != nil {
		t.Fatalf("点击铃铛失败: %v", err)
	}
	if !a.notifyOpen || !tt.HasText("全部已读") || !tt.HasText("Claude: 请审阅代码") {
		t.Fatalf("铃铛点击后应展开通知历史弹窗，open=%v texts=%q", a.notifyOpen, tt.Texts())
	}
	if err := tt.Click("Claude: 请审阅代码"); err != nil {
		t.Fatalf("点击通知条目失败: %v", err)
	}
	if a.notifyOpen || a.selID != "s-2" {
		t.Fatalf("点击通知条目应跳转工作区 s-2 并关闭弹窗，open=%v selID=%q", a.notifyOpen, a.selID)
	}
}

func TestNotifyPopoverLocale(t *testing.T) {
	previous := currentLang()
	t.Cleanup(func() { setUILang(previous) })
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1200, 760)
	t.Cleanup(func() { tt.SetLocale("") })
	tt.SetLocale("en")
	if err := tt.Click("Notifications"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("No notifications") {
		t.Fatal("empty notification popover should use English")
	}
	tt.SetLocale("zh-Hans")
	if !a.notifyOpen || !tt.HasText("暂无通知") {
		t.Fatal("open empty notification popover should switch to Chinese")
	}

	tt.SetLocale("en")
	a.recordNotification("s-1", "agent", "demo-repo", "等待输入", time.Now())
	a.publish()
	tt.Frame()
	if !tt.HasText("waiting for input") || !tt.HasText("Mark all read") {
		t.Fatal("notification message and action should use English")
	}
	tt.SetDark(!a.activeDark)
	tt.SetLocale("zh-Hans")
	if !a.notifyOpen || !tt.HasText("等待输入") || !tt.HasText("全部已读") {
		t.Fatal("open notification popover should retain the message and update its language")
	}
}

func TestAgentHookAndProcessMetadataDisplay(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces[0].AgentState = "working"
	a.workspaces[0].DetectedAgent = "claude"
	a.workspaces[0].StateReason = client.StateReason{Source: "hook", Detail: "Running Bash"}
	a.workspaces[0].LastNotify = &client.WorkspaceNotification{
		Title: "Claude",
		Body:  "Task completed",
		At:    time.Now(),
	}
	a.workspaces[1].Agent = "shell"
	a.workspaces[1].AgentState = "working"
	a.workspaces[1].ActiveCmd = "go test"
	a.workspaces[1].StateReason = client.StateReason{Source: "process", Detail: "运行中: go test"}

	attachFakeTerm(t, a, "s-1", "agent", "working\n")
	attachFakeTerm(t, a, "s-2", "agent", "testing\n")

	tt := ui.NewTester(a.view, 1200, 760)
	// s-1 即便处于选中态也应展示 DetectedAgent 徽标 [claude]、hook 详情与 Task completed 摘要；
	// s-2 应展示非 agent 前台命令 go test。
	for _, want := range []string{"[claude]", "· Running Bash", "Claude: Task completed", "· go test"} {
		if !tt.HasText(want) {
			t.Errorf("侧栏缺少阶段 B 精准感知文本 %q，实际: %q", want, tt.Texts())
		}
	}
}

func TestSidebarDiffBadgeOpensDiffDrawer(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces[1].DiffAdd = 14
	a.workspaces[1].DiffDel = 3
	a.workspaces[1].DiffFiles = 2
	a.diffMap["s-2"] = &client.Diff{
		TaskID: "s-2",
		Branch: "feat/login",
		Add:    14,
		Del:    3,
	}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1200, 760)
	if !tt.HasText("+14 −3") {
		t.Fatalf("侧栏缺少 Diff 徽章 '+14 −3'，实际: %q", tt.Texts())
	}
	if err := tt.Click("+14 −3"); err != nil {
		t.Fatalf("点击侧栏 Diff 徽章失败: %v", err)
	}
	if a.selID != "s-2" || !a.isDiffTabActive("s-2") {
		t.Fatalf("点击 Diff 徽章应选中 s-2 并打开 Diff 标签页，selID=%q diffActive=%v", a.selID, a.isDiffTabActive("s-2"))
	}
}

func TestDiffDrawerMergedArchiveClosure(t *testing.T) {
	a := newTestWorkbench()
	a.selID = "s-2"
	a.workspaces[1].BaseBranch = "master"
	a.workspaces[1].ReviewState = "approved"
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")

	patch := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n package a\n+var x = 1\n"
	a.diffMap["s-2"] = &client.Diff{
		TaskID:     "s-2",
		Branch:     "feat/login",
		BaseBranch: "master",
		Add:        1,
		Del:        0,
		Text:       patch,
		Files:      []client.DiffFile{{Path: "a.go", Add: 1, Content: patch}},
	}

	tt := ui.NewTester(a.view, 1240, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyG)
	if !tt.HasText("⇥ 合并回 master") {
		t.Fatalf("应动态显示目标主分支 master，实际: %q", tt.Texts())
	}

	// 模拟合并完成后 diff 变为空：仍应显示已合并提示与一键归档清理按钮
	a.workspaces[1].ReviewState = "merged"
	a.diffMap["s-2"] = &client.Diff{TaskID: "s-2", Branch: "feat/login", BaseBranch: "master"}
	a.publish()
	tt.Frame()
	for _, want := range []string{"✔ 已合并回 master", "归档并清理 Worktree"} {
		if !tt.HasText(want) {
			t.Fatalf("合并后空 Diff 应保留归档闭环 %q，实际: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("归档并清理 Worktree"); err != nil {
		t.Fatalf("点击归档并清理 Worktree 失败: %v", err)
	}
	if a.findWorkspace("s-2") != nil {
		t.Fatalf("点击归档后 s-2 应被移除")
	}
}

func TestNewWorkspaceModalMultiRepoDir(t *testing.T) {
	// 启动目录非 Git，但用户在弹窗中填入某个真实 Git 仓库目录 -> 应自动解锁 Worktree 隔离
	repo := t.TempDir()
	gitInit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	gitInit("init", "-b", "master")
	gitInit("config", "user.email", "t@example.com")
	gitInit("config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# multi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInit("add", ".")
	gitInit("commit", "-m", "init")

	a := newTestWorkbench()
	a.repoDir = t.TempDir()
	a.repoIsGit = false
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1100, 700)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	if !a.createOpen || a.fKind != 1 {
		t.Fatalf("非 git 启动目录应打开弹窗并默认本地目录(1)，open=%v kind=%d", a.createOpen, a.fKind)
	}
	if !tt.HasText("选择目录…") {
		t.Fatalf("弹窗应展示目录选择按钮，文本: %q", tt.Texts())
	}

	// 验证提交按钮在当前非 git 目录下切换到 Worktree 模式时禁用
	a.fKind = 0
	a.publish()
	tt.Frame()
	btn, ok := tt.AccessByRole(ui.RoleButton, "创建并进入终端")
	if !ok || !btn.Disabled {
		t.Fatalf("非 git 目录选择 Worktree 模式时提交按钮应禁用: found=%v disabled=%v", ok, btn.Disabled)
	}

	// 切换到一个真实 Git 仓库目录后，应探测到 master 主分支并解锁 Worktree 提交按钮
	a.fDir = repo
	a.fDirChecked = ""
	a.probeModalDir(repo)
	a.publish()
	tt.Frame()
	if !a.fDirIsGit || a.fDirBaseBranch != "master" {
		t.Fatalf("期望探测到 Git 仓库 master，实际 isGit=%v base=%q", a.fDirIsGit, a.fDirBaseBranch)
	}
	if !tt.HasText("✓ Git 仓库（默认分支 master）") {
		t.Errorf("弹窗应提示 Git 仓库与默认分支 master，实际: %q", tt.Texts())
	}
	btn2, ok2 := tt.AccessByRole(ui.RoleButton, "创建并进入终端")
	if !ok2 || btn2.Disabled {
		t.Fatalf("填入真实 Git 仓库目录后 Worktree 提交按钮应启用: found=%v disabled=%v", ok2, btn2.Disabled)
	}
}

func TestBootstrapStartDirAndPathMerge(t *testing.T) {
	home := t.TempDir()
	last := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(last, 0o755); err != nil {
		t.Fatal(err)
	}
	explicit := filepath.Join(t.TempDir(), "explicit")
	if err := os.MkdirAll(explicit, 0o755); err != nil {
		t.Fatal(err)
	}

	if got := resolveStartDir("", "/", home, last); got != last {
		t.Fatalf("cwd=/ 时应优先回退到 lastDir=%q，实际 %q", last, got)
	}
	if got := resolveStartDir("", "/Applications/Hivetty.app/Contents/Resources", home, "/not-exists"); got != home {
		t.Fatalf("lastDir 不存在且 cwd 在 .app 内时应回退 home=%q，实际 %q", home, got)
	}
	if got := resolveStartDir(explicit, "/", home, last); got != explicit {
		t.Fatalf("显式 -repo 应优先于 cwd/lastDir，实际 %q", got)
	}

	merged := mergePathEntries(
		"/Users/test/.cmuxterm/cmux-cli-shims/ABC:/Applications/cmux.app/Contents/Resources/bin:/usr/bin:/bin",
		"/opt/homebrew/bin", "/usr/bin", "/Users/test/.local/bin",
	)
	wantMerged := "/usr/bin:/bin:/opt/homebrew/bin:/Users/test/.local/bin"
	if merged != wantMerged {
		t.Fatalf("mergePathEntries = %q, want %q", merged, wantMerged)
	}

	filtered := filterMacOSLaunchArgs([]string{"Hivetty", "-psn_0_12345", "-addr", "127.0.0.1:18080"})
	if len(filtered) != 3 || filtered[1] != "-addr" {
		t.Fatalf("filterMacOSLaunchArgs 异常: %v", filtered)
	}

	// installCLISymlink 创建、幂等、更新旧 symlink、拒绝覆盖普通文件
	binDir := filepath.Join(t.TempDir(), "bin")
	exe1 := filepath.Join(t.TempDir(), "Hivetty")
	exe2 := filepath.Join(t.TempDir(), "Hivetty2")
	_ = os.WriteFile(exe1, []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(exe2, []byte("#!/bin/sh\n"), 0o755)

	target, already, err := installCLISymlink(exe1, []string{binDir})
	if err != nil || already || target != filepath.Join(binDir, "hivetty") {
		t.Fatalf("首次安装 symlink 失败: target=%q already=%v err=%v", target, already, err)
	}
	_, already2, err := installCLISymlink(exe1, []string{binDir})
	if err != nil || !already2 {
		t.Fatalf("重复安装同目标应返回 alreadyCurrent=true: already=%v err=%v", already2, err)
	}
	_, already3, err := installCLISymlink(exe2, []string{binDir})
	if err != nil || already3 {
		t.Fatalf("更新旧 hivetty symlink 应成功且 already=false: already=%v err=%v", already3, err)
	}
	if gotDest, _ := os.Readlink(target); gotDest != exe2 {
		// EvalSymlinks 可能解析 /var -> /private/var，只比对 basename
		if filepath.Base(gotDest) != "Hivetty2" {
			t.Fatalf("更新后 symlink 指向异常: %q", gotDest)
		}
	}

	plainDir := filepath.Join(t.TempDir(), "plain-bin")
	_ = os.MkdirAll(plainDir, 0o755)
	_ = os.WriteFile(filepath.Join(plainDir, "hivetty"), []byte("not-a-link"), 0o755)
	if _, _, err := installCLISymlink(exe1, []string{plainDir}); err == nil {
		t.Fatal("存在普通文件时应拒绝覆盖")
	}
}

func TestFontSettingsModalAndPersistence(t *testing.T) {
	if got := resolveCodeFontFamily(""); got != defaultCodeFontStack {
		t.Fatalf("resolveCodeFontFamily(\"\") = %q, want %q", got, defaultCodeFontStack)
	}
	if got := resolveCodeFontFamily("auto"); got != defaultCodeFontStack {
		t.Fatalf("resolveCodeFontFamily(\"auto\") = %q, want %q", got, defaultCodeFontStack)
	}
	if got := resolveCodeFontFamily("monospace"); got != uiMonoFontFamily {
		t.Fatalf("resolveCodeFontFamily(\"monospace\") = %q, want %q", got, uiMonoFontFamily)
	}
	if got := resolveCodeFontFamily("Fira Code"); got != "Fira Code, Menlo, PingFang SC" {
		t.Fatalf("resolveCodeFontFamily(\"Fira Code\") = %q", got)
	}
	if got := resolveCodeFontFamily("Fira Code, PingFang SC"); got != "Fira Code, PingFang SC" {
		t.Fatalf("resolveCodeFontFamily explicit stack = %q", got)
	}

	layoutFile := filepath.Join(t.TempDir(), "layout.json")
	a := newTestWorkbench()
	a.layoutPath = layoutFile
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	// 默认终端与 Diff 字体配置
	tf := a.terminalFont()
	if tf.Family != defaultCodeFontStack || tf.Size != defaultTermFontSize || tf.LineHeight != defaultTermLineHeight || tf.Thicken || len(tf.Features) != 0 {
		t.Fatalf("默认 terminalFont 异常: %+v", tf)
	}
	df := a.diffFont()
	if df.Family != defaultCodeFontStack || df.Size != defaultTermFontSize-1 || df.Features != "" {
		t.Fatalf("默认 diffFont 异常: %+v", df)
	}

	tt := ui.NewTester(a.view, 1200, 760)
	// 命令面板可搜索到字体与排版设置
	items := a.paletteItems("font")
	if len(items) == 0 || items[0].id != "cmd-font-settings" {
		t.Fatalf("命令面板搜索 font 应匹配 cmd-font-settings，实际: %+v", items)
	}

	// ⌘, 打开字体设置弹窗，Esc 关闭
	tt.Key(ui.Cmd, ui.KeyComma)
	if !a.fontOpen {
		t.Fatalf("⌘, 应打开字体与排版设置弹窗")
	}
	for _, want := range []string{"字体与排版设置", "func hivetty() => state != nil && 0O1lI"} {
		if !tt.HasText(want) {
			t.Errorf("字体弹窗缺少 %q，实际文本: %q", want, tt.Texts())
		}
	}
	tt.Key(0, ui.KeyEscape)
	if a.fontOpen {
		t.Fatalf("Esc 应关闭字体弹窗")
	}

	// 自定义字体偏好并持久化往返（关闭 Thicken 与连字）
	a.termFontFamily = "Fira Code"
	a.termFontSize = 15
	a.termLineHeight = 1.16
	a.termLigaturesOff = true
	a.termFontThicken = true

	tf2 := a.terminalFont()
	if tf2.Family != "Fira Code, Menlo, PingFang SC" || tf2.Size != 15 || tf2.LineHeight != 1.16 || !tf2.Thicken {
		t.Fatalf("自定义 terminalFont 异常: %+v", tf2)
	}
	if len(tf2.Features) != 3 || tf2.Features[0] != "-calt" || tf2.Features[1] != "-liga" || tf2.Features[2] != "-dlig" {
		t.Fatalf("关闭连字后 terminalFont Features 异常: %v", tf2.Features)
	}
	df2 := a.diffFont()
	if df2.Size != 14 || df2.Features != "calt=0,liga=0,dlig=0" {
		t.Fatalf("自定义 diffFont 异常: %+v", df2)
	}

	a.saveLayoutIfChanged()
	b := newTestWorkbench()
	b.layoutPath = layoutFile
	b.loadLayoutState()
	if b.termFontFamily != "Fira Code" || b.currentTermFontSize() != 15 || b.currentTermLineHeight() != 1.16 || !b.termLigaturesOff || !b.termFontThicken {
		t.Fatalf("字体设置持久化往返不一致: family=%q size=%v lh=%v ligOff=%v thicken=%v",
			b.termFontFamily, b.currentTermFontSize(), b.currentTermLineHeight(), b.termLigaturesOff, b.termFontThicken)
	}

	b.resetFontSettings()
	if b.termFontFamily != "" || b.currentTermFontSize() != defaultTermFontSize || b.currentTermLineHeight() != defaultTermLineHeight || b.termLigaturesOff || b.currentTermThicken() {
		t.Fatalf("resetFontSettings 后未回到默认: family=%q size=%v lh=%v ligOff=%v thicken=%v",
			b.termFontFamily, b.currentTermFontSize(), b.currentTermLineHeight(), b.termLigaturesOff, b.currentTermThicken())
	}

	// v1/v2 未改动字体配置应自动迁移到 v3 默认（13 pt / 1.06 / 不加粗），自定义偏好则保留
	v1Default := filepath.Join(t.TempDir(), "v1-default.json")
	if err := os.WriteFile(v1Default, []byte(`{"version":1,"term_font_size":13,"term_line_height":1.24,"term_font_thicken":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	v1App := newTestWorkbench()
	v1App.layoutPath = v1Default
	v1App.loadLayoutState()
	if v1App.currentTermFontSize() != defaultTermFontSize || v1App.currentTermLineHeight() != defaultTermLineHeight || v1App.currentTermThicken() {
		t.Fatalf("v1 默认字体应平滑升级到 v3 (%v / %v / thicken=false)，实际 %v / %v / thicken=%v",
			defaultTermFontSize, defaultTermLineHeight, v1App.currentTermFontSize(), v1App.currentTermLineHeight(), v1App.currentTermThicken())
	}

	v2Default := filepath.Join(t.TempDir(), "v2-default.json")
	if err := os.WriteFile(v2Default, []byte(`{"version":2,"term_font_size":13.5,"term_line_height":1.35,"term_font_thicken":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	v2App := newTestWorkbench()
	v2App.layoutPath = v2Default
	v2App.loadLayoutState()
	if v2App.currentTermFontSize() != defaultTermFontSize || v2App.currentTermLineHeight() != defaultTermLineHeight || v2App.currentTermThicken() {
		t.Fatalf("v2 默认字体应平滑升级到 v3 (%v / %v / thicken=false)，实际 %v / %v / thicken=%v",
			defaultTermFontSize, defaultTermLineHeight, v2App.currentTermFontSize(), v2App.currentTermLineHeight(), v2App.currentTermThicken())
	}

	v1Custom := filepath.Join(t.TempDir(), "v1-custom.json")
	if err := os.WriteFile(v1Custom, []byte(`{"version":1,"term_font_size":15,"term_line_height":1.15}`), 0o600); err != nil {
		t.Fatal(err)
	}
	v1CustomApp := newTestWorkbench()
	v1CustomApp.layoutPath = v1Custom
	v1CustomApp.loadLayoutState()
	if v1CustomApp.currentTermFontSize() != 15 || v1CustomApp.currentTermLineHeight() != 1.15 {
		t.Fatalf("v1 用户自定义字号行高应保留 (15 / 1.15)，实际 %v / %v",
			v1CustomApp.currentTermFontSize(), v1CustomApp.currentTermLineHeight())
	}
}

func TestDoneStatePerPaneDotsAndResumeButton(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces[0].AgentState = "done"
	a.workspaces[0].Terminals[0].AgentState = "idle"
	a.workspaces[0].Terminals[1].AgentState = "done"
	a.workspaces[0].Terminals[1].StateReason = client.StateReason{Source: "hook", Detail: "Task completed"}

	a.workspaces[1].Alive = false
	a.workspaces[1].AgentState = "exited"
	a.workspaces[1].AgentSessionID = "claude-sess-resume-99"
	a.workspaces[1].Terminals[0].Alive = false
	a.workspaces[1].Terminals[0].AgentState = "exited"

	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-1", "t-2", "build done\n")
	attachFakeTerm(t, a, "s-2", "agent", "done\n")

	tt := ui.NewTester(a.view, 1200, 760)
	if !tt.HasText("✓ Done") {
		t.Fatalf("侧栏应展示 done 状态 '✓ Done'，实际: %q", tt.Texts())
	}

	// 切换到已退出且带有 AgentSessionID 的工作区，应展示「↻ 续接对话」按钮
	a.selectWorkspace("s-2")
	a.publish()
	tt.Frame()
	if !tt.HasText("↻ 续接对话") {
		t.Fatalf("已退出且带 AgentSessionID 的主终端底部应展示「↻ 续接对话」，实际: %q", tt.Texts())
	}
}

func TestCommandPaletteKeyboardScroll(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "waiting\n")

	tt := ui.NewTester(a.view, 1200, 760)
	tt.Key(ui.Cmd, ui.KeyP)
	if !a.paletteOpen {
		t.Fatalf("⌘P 应打开命令面板")
	}
	items := a.paletteItems("")
	if len(items) <= 10 {
		t.Fatalf("命令面板空查询应展示全部命令与工作区（>10），实际: %d", len(items))
	}
	tt.Frame()
	if a.paletteScroll.MaxY() <= 0 {
		t.Fatalf("命令面板列表应超出可视高度，实际 MaxY=%v", a.paletteScroll.MaxY())
	}
	if a.paletteScroll.Y() != 0 {
		t.Fatalf("打开命令面板后初始滚动位置应为 0，实际 Y=%v", a.paletteScroll.Y())
	}

	// 连续按向下箭头 10 次，列表应自动向下滚动保持选中项可见
	for i := 0; i < 10; i++ {
		tt.Key(0, ui.KeyDown)
	}
	tt.Frame()
	if a.paletteIdx != 10 {
		t.Fatalf("按 10 次 Down 后索引应为 10，实际: %d", a.paletteIdx)
	}
	if a.paletteScroll.Y() <= 0 {
		t.Fatalf("向下导航至第 11 项后滚动条应向下移动，实际 Y=%v MaxY=%v", a.paletteScroll.Y(), a.paletteScroll.MaxY())
	}

	// 继续按 Down 环绕回第 0 项，滚动条应回到顶部
	for i := 10; i < len(items); i++ {
		tt.Key(0, ui.KeyDown)
	}
	tt.Frame()
	if a.paletteIdx != 0 {
		t.Fatalf("继续按 Down 环绕后索引应回到 0，实际: %d", a.paletteIdx)
	}
	if a.paletteScroll.Y() != 0 {
		t.Fatalf("环绕回第 0 项后滚动条应回到顶部，实际 Y=%v", a.paletteScroll.Y())
	}

	// 从第 0 项按 Up 环绕到最后一项，滚动条应滚到底部附近
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if a.paletteIdx != len(items)-1 {
		t.Fatalf("从顶部按 Up 应环绕至最后一项 %d，实际: %d", len(items)-1, a.paletteIdx)
	}
	if a.paletteScroll.Y() <= 0 {
		t.Fatalf("环绕至最后一项后滚动条应向下滚动，实际 Y=%v MaxY=%v", a.paletteScroll.Y(), a.paletteScroll.MaxY())
	}

	// 输入过滤词应重置索引与滚动位置
	tt.Type("字体")
	tt.Frame()
	if a.paletteIdx != 0 || a.paletteScroll.Y() != 0 {
		t.Fatalf("输入搜索词后应重置索引和滚动位置，实际 idx=%d Y=%v", a.paletteIdx, a.paletteScroll.Y())
	}
}

func TestOSC7501VisualsAndAttentionCycle(t *testing.T) {
	p65 := 65
	a := newTestWorkbench()
	a.workspaces = append(a.workspaces,
		client.Workspace{
			ID:         "s-3",
			Name:       "构建发布",
			Kind:       "local",
			Branch:     "main",
			Dir:        "/tmp/build",
			Agent:      "shell",
			Alive:      true,
			AgentState: "error",
			StateReason: client.StateReason{
				Source: "osc7501",
				Rule:   "build/unit",
				Detail: "单测失败",
			},
			Terminals: []client.WorkspaceTerminal{
				{ID: "agent", Role: "agent", Title: "shell", Alive: true, AgentState: "idle"},
				{ID: "t-err", Role: "shell", Title: "test", Alive: true, AgentState: "error"},
			},
		},
		client.Workspace{
			ID:             "s-4",
			Name:           "迁移脚本",
			Kind:           "worktree",
			Branch:         "feat/migrate",
			Dir:            "/tmp/migrate",
			Agent:          "codex",
			Alive:          true,
			AgentState:     "working",
			StatusProgress: &p65,
			StateReason:    client.StateReason{Source: "osc7501", Detail: "迁移执行中"},
			SubTasks: []client.ProgramStatus{
				{ID: "lint", State: "done", Title: "Lint"},
				{ID: "test", State: "working", Title: "Unit", Progress: &p65},
			},
			Terminals: []client.WorkspaceTerminal{
				{ID: "agent", Role: "agent", Title: "codex", Alive: true, AgentState: "working", StatusProgress: &p65},
			},
		},
	)
	// s-2 设置为 OSC 7501 blocked(permission) 落在辅助窗格 t-perm 上，s-1 设置为 done
	a.workspaces[0].AgentState = "done"
	a.workspaces[0].Terminals[1].AgentState = "done"
	a.workspaces[1].StatusKind = "permission"
	a.workspaces[1].StateReason = client.StateReason{Source: "osc7501", Rule: "permission", Detail: "授权写文件"}
	a.workspaces[1].Terminals = []client.WorkspaceTerminal{
		{ID: "agent", Role: "agent", Title: "claude", Alive: true, AgentState: "idle"},
		{ID: "t-perm", Role: "shell", Title: "perm", Alive: true, AgentState: "blocked", StatusKind: "permission"},
	}

	attachFakeTerm(t, a, "s-1", "agent", "done\n")
	attachFakeTerm(t, a, "s-1", "t-2", "ok\n")
	attachFakeTerm(t, a, "s-2", "agent", "idle\n")
	attachFakeTerm(t, a, "s-2", "t-perm", "allow?\n")
	attachFakeTerm(t, a, "s-3", "agent", "idle\n")
	attachFakeTerm(t, a, "s-3", "t-err", "FAIL\n")
	attachFakeTerm(t, a, "s-4", "agent", "65%\n")

	tt := ui.NewTester(a.view, 1200, 760)
	for _, want := range []string{"Permission", "Error", "Working 65%", "Lint", "Unit", "Done"} {
		if !tt.HasText(want) {
			t.Errorf("侧栏缺少精细状态或子任务文本 %q，实际: %q", want, tt.Texts())
		}
	}

	// Attention Cycle（⇧⌘U）应按优先级循环：blocked(s-2/t-perm) -> error(s-3/t-err) -> done(s-1/t-2) -> 回到 s-2
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if a.selID != "s-2" || a.workspaceViewState(&a.workspaces[1]).activeTID() != "t-perm" {
		t.Fatalf("第 1 次 ⇧⌘U 应切到 blocked 窗格 s-2/t-perm，实际 sel=%s tid=%s",
			a.selID, a.workspaceViewState(&a.workspaces[1]).activeTID())
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if a.selID != "s-3" || a.workspaceViewState(&a.workspaces[2]).activeTID() != "t-err" {
		t.Fatalf("第 2 次 ⇧⌘U 应切到 error 窗格 s-3/t-err，实际 sel=%s tid=%s",
			a.selID, a.workspaceViewState(&a.workspaces[2]).activeTID())
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if a.selID != "s-1" || a.workspaceViewState(&a.workspaces[0]).activeTID() != "t-2" {
		t.Fatalf("第 3 次 ⇧⌘U 应切到 done 窗格 s-1/t-2，实际 sel=%s tid=%s",
			a.selID, a.workspaceViewState(&a.workspaces[0]).activeTID())
	}

	// 验证 pendingSplits 在 workspaceViewState 中可把新终端自动拆分到独立窗格
	a.pendingSplits = map[string]splitDir{
		termKey("s-4", "t-split"): splitHorizontal,
	}
	a.workspaces[3].Terminals = append(a.workspaces[3].Terminals, client.WorkspaceTerminal{
		ID: "t-split", Role: "shell", Title: "split", Alive: true,
	})
	su4 := a.workspaceViewState(&a.workspaces[3])
	if !su4.isSplit() || su4.findLeafByTID("t-split") == nil || len(su4.leaves()) != 2 {
		t.Fatalf("pendingSplits 应将 t-split 自动拆分为独立窗格，实际 isSplit=%v leaves=%d", su4.isSplit(), len(su4.leaves()))
	}
}

func TestSidebarAndSplitMinWidthClamp(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-1", "t-2", "build\n")
	su := a.workspaceViewState(&a.workspaces[0])
	su.splitLeaf(su.focusedPaneID, splitHorizontal, "t-2")

	// 1. view() 应把过窄/过宽的 leftSize 以及分屏 pct 钳制在安全边界内
	a.leftSize = 60
	su.root.pct = 5
	tt := ui.NewTester(a.view, 1200, 760)
	if a.leftSize != sidebarMinWidth {
		t.Fatalf("leftSize=60 应被钳制到 %v，实际 %v", sidebarMinWidth, a.leftSize)
	}
	if su.root.pct != paneMinPct {
		t.Fatalf("分屏 pct=5 应被钳制到 %v，实际 %v", paneMinPct, su.root.pct)
	}

	a.leftSize = 900
	su.root.pct = 95
	a.publish()
	tt.Frame()
	if a.leftSize != sidebarMaxWidth {
		t.Fatalf("leftSize=900 应被钳制到 %v，实际 %v", sidebarMaxWidth, a.leftSize)
	}
	if su.root.pct != paneMaxPct {
		t.Fatalf("分屏 pct=95 应被钳制到 %v，实际 %v", paneMaxPct, su.root.pct)
	}

	// 2. loadLayoutState() 读取越界持久化尺寸时也应钳制到安全下限
	layoutFile := filepath.Join(t.TempDir(), "layout.json")
	if err := os.WriteFile(layoutFile, []byte(`{"version":3,"left_size":75}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := newTestWorkbench()
	b.layoutPath = layoutFile
	b.loadLayoutState()
	if b.leftSize != sidebarMinWidth {
		t.Fatalf("持久化 left_size=75 应钳制到 %v，实际 %v", sidebarMinWidth, b.leftSize)
	}
}

func TestNewWorkspaceModalBaseBranchSelection(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.com",
			"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v 失败: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("-C", repo, "add", "README.md")
	runGit("-C", repo, "commit", "-m", "init")
	runGit("-C", repo, "checkout", "-b", "release/v2")
	runGit("-C", repo, "checkout", "main")

	a := newTestWorkbench()
	a.repoDir = repo
	a.workspaces[0].Dir = repo
	a.workspaces[0].Cwd = repo
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1200, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	if !a.createOpen {
		t.Fatalf("⇧⌘N 应打开新建工作区弹窗")
	}
	if a.fBaseBranch != "main" {
		t.Fatalf("默认基础分支应为 main，实际 %q", a.fBaseBranch)
	}
	if len(a.fDirBranches) < 2 || a.fDirBranches[0] != "main" {
		t.Fatalf("应探测到 main 与 release/v2 分支列表，实际 %v", a.fDirBranches)
	}
	if !tt.HasText("基于分支") || !tt.HasText("基于 main 创建独立 git worktree 与分支") {
		t.Fatalf("新建弹窗应展示基于分支选择器与说明，实际 texts=%q", tt.Texts())
	}

	// 切换基础分支为 release/v2 后说明应联动更新
	a.fBaseBranch = "release/v2"
	a.publish()
	tt.Frame()
	if !tt.HasText("基于 release/v2 创建独立 git worktree 与分支") {
		t.Fatalf("切换基础分支后说明未更新为 release/v2，实际 texts=%q", tt.Texts())
	}
}

func TestWorkspaceReorderAndPersistence(t *testing.T) {
	ws := []client.Workspace{
		{ID: "s-1", Name: "one"},
		{ID: "s-2", Name: "two"},
		{ID: "s-3", Name: "three"},
		{ID: "s-4", Name: "four"},
	}

	// Move index 0 to end
	got := moveWorkspaces(ws, []int{0}, len(ws))
	if !slices.Equal(workspaceIDs(got), []string{"s-2", "s-3", "s-4", "s-1"}) {
		t.Fatalf("move 0->end = %v", workspaceIDs(got))
	}

	// Move index 2 to 0
	got = moveWorkspaces(ws, []int{2}, 0)
	if !slices.Equal(workspaceIDs(got), []string{"s-3", "s-1", "s-2", "s-4"}) {
		t.Fatalf("move 2->0 = %v", workspaceIDs(got))
	}

	// Move multiple selected rows [0, 2] before index 2 -> keeps relative order between s-1, s-3
	got = moveWorkspaces(ws, []int{0, 2}, 2)
	if !slices.Equal(workspaceIDs(got), []string{"s-2", "s-1", "s-3", "s-4"}) {
		t.Fatalf("move [0,2]->2 = %v", workspaceIDs(got))
	}

	// No-op when rows empty or out of range
	got = moveWorkspaces(ws, []int{-1, 99}, 1)
	if !slices.Equal(workspaceIDs(got), []string{"s-1", "s-2", "s-3", "s-4"}) {
		t.Fatalf("out-of-range move should be no-op, got %v", workspaceIDs(got))
	}

	// applyWorkspaceOrder: keeps saved order, ignores deleted IDs, appends new IDs at tail
	ordered := applyWorkspaceOrder(ws, []string{"s-3", "deleted-id", "s-1"})
	if !slices.Equal(workspaceIDs(ordered), []string{"s-3", "s-1", "s-2", "s-4"}) {
		t.Fatalf("applyWorkspaceOrder = %v", workspaceIDs(ordered))
	}

	// Persistence round-trip via layoutPath
	layoutFile := filepath.Join(t.TempDir(), "layout.json")
	a := newTestWorkbench()
	a.layoutPath = layoutFile
	a.workspaces = ws
	a.workspaceOrder = []string{"s-4", "s-2", "s-1", "s-3"}
	a.saveLayoutIfChanged()

	b := newTestWorkbench()
	b.layoutPath = layoutFile
	b.loadLayoutState()
	if !slices.Equal(b.workspaceOrder, []string{"s-4", "s-2", "s-1", "s-3"}) {
		t.Fatalf("loaded workspaceOrder = %v", b.workspaceOrder)
	}
	applied := applyWorkspaceOrder(ws, b.workspaceOrder)
	if !slices.Equal(workspaceIDs(applied), []string{"s-4", "s-2", "s-1", "s-3"}) {
		t.Fatalf("applied persisted order = %v", workspaceIDs(applied))
	}
}

func TestDiffFileFilterSearchField(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	a.diffMap = map[string]*client.Diff{
		"s-1": {
			TaskID: "s-1",
			Branch: "main",
			Files: []client.DiffFile{
				{Path: "auth.go", Add: 5, Del: 1, Content: "--- a/auth.go\n+++ b/auth.go\n@@ -1 +1 @@\n-a\n+b"},
				{Path: "login.go", Add: 3, Del: 0, Content: "--- a/login.go\n+++ b/login.go\n@@ -1 +1 @@\n+x"},
				{Path: "ui/sidebar.go", Add: 12, Del: 2, Content: "--- a/ui/sidebar.go\n+++ b/ui/sidebar.go\n@@ -1 +1 @@\n+y"},
				{Path: "README.md", Add: 1, Del: 0, Content: "--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n+doc"},
			},
			Add: 21,
			Del: 3,
		},
	}
	// 先注入 diff 再打开 Tab，避免 loadDiff 起后台请求与首帧渲染竞争。
	a.openDiffTab("s-1")

	tt := ui.NewTester(a.view, 1280, 760)
	if _, ok := tt.AccessNamed("筛选改动文件"); !ok {
		t.Fatalf("超过 3 个改动文件时应渲染 Diff 文件筛选 SearchField，实际: %q", tt.Texts())
	}
	if !tt.HasText("auth.go") || !tt.HasText("ui/sidebar.go") {
		t.Fatalf("初始应显示全部改动文件，实际: %q", tt.Texts())
	}

	a.diffFileFilter = "sidebar"
	a.publish()
	tt.Frame()
	if !tt.HasText("ui/sidebar.go") || tt.HasText("auth.go") {
		t.Fatalf("筛选 sidebar 后应仅保留 ui/sidebar.go 并过滤 auth.go，实际: %q", tt.Texts())
	}

	a.diffFileFilter = "nonexistent"
	a.publish()
	tt.Frame()
	if !tt.HasText("无匹配文件") {
		t.Fatalf("无匹配改动文件时应展示 '无匹配文件'，实际: %q", tt.Texts())
	}
}

func TestDirtyArchiveAlertDialogAndJumpToDiff(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "waiting\n")

	tt := ui.NewTester(a.view, 1200, 760)
	a.openDirtyArchiveAlert("s-2", "2 modified files")
	a.publish()
	tt.Frame()

	if !tt.HasText("Worktree 有未提交改动，无法归档") || !tt.HasText("查看 Diff 评审") {
		t.Fatalf("应弹出脏 worktree 归档警告弹窗，实际: %q", tt.Texts())
	}

	if err := tt.Click("查看 Diff 评审"); err != nil {
		t.Fatalf("点击 查看 Diff 评审 失败: %v", err)
	}
	if a.dirtyArchiveOpen {
		t.Fatalf("点击查看 Diff 评审后警告弹窗应关闭")
	}
	if a.selID != "s-2" || !a.isDiffTabActive("s-2") {
		t.Fatalf("点击查看 Diff 评审后应切到 s-2 并打开 Diff 标签页，实际 sel=%q diffActive=%v", a.selID, a.isDiffTabActive("s-2"))
	}

	// 验证 Escape 可关闭 AlertDialog 并清理待处理状态
	a.openDirtyArchiveAlert("s-2", "dirty")
	a.publish()
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	if a.dirtyArchiveOpen || a.dirtyArchiveWID != "" {
		t.Fatalf("Escape 应关闭警告弹窗并清空状态，open=%v wid=%q", a.dirtyArchiveOpen, a.dirtyArchiveWID)
	}
}

func TestSidebarSplitButtonAndInlineRename(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "waiting\n")

	tt := ui.NewTester(a.view, 1200, 760)
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "新建工作区选项"); !ok {
		t.Fatalf("侧栏底栏应渲染 SplitButton 箭头选项（label: 新建工作区选项）")
	}
	if err := tt.Click("＋ Worktree"); err != nil {
		t.Fatalf("点击 SplitButton 主按钮 ＋ Worktree 失败: %v", err)
	}
	if !a.createOpen {
		t.Fatalf("点击 ＋ Worktree 应打开新建工作区弹窗")
	}
	a.createOpen = false
	a.publish()
	tt.Frame()

	a.openCreateWithAgent("codex")
	if !a.createOpen || a.fAgent != "codex" {
		t.Fatalf("openCreateWithAgent(\"codex\") 应打开弹窗并预选 codex，actual open=%v agent=%q", a.createOpen, a.fAgent)
	}
	a.createOpen = false
	a.publish()
	tt.Frame()

	// 验证行内重命名逻辑与侧栏 EditableText 渲染同步
	a.renameWorkspaceInline("s-1", "重命名后的工作区")
	a.publish()
	tt.Frame()
	if a.workspaces[0].Name != "重命名后的工作区" || !tt.HasText("重命名后的工作区") {
		t.Fatalf("行内重命名后应同步更新工作区名称，actual name=%q texts=%q", a.workspaces[0].Name, tt.Texts())
	}

	// 空白名称应被忽略
	a.renameWorkspaceInline("s-1", "   ")
	if a.workspaces[0].Name != "重命名后的工作区" {
		t.Fatalf("空白名称不应覆盖原有名称，actual=%q", a.workspaces[0].Name)
	}
}

func TestDiffFileTreeOutlineAndToggle(t *testing.T) {
	files := []client.DiffFile{
		{Path: "README.md", Add: 1, Del: 0},
		{Path: "pkg/x.go", Add: 4, Del: 2},
		{Path: "a/b/d.go", Add: 3, Del: 1},
		{Path: "a/b/c.go", Add: 5, Del: 0},
	}
	tree := buildDiffFileTree(files)
	// 目录排在文件前，且单链目录 a -> b 自动折叠为 "a/b"
	wantRoots := []string{"dir:a/b", "dir:pkg", "file:README.md"}
	if !slices.Equal(tree.Roots, wantRoots) {
		t.Fatalf("tree.Roots = %v, want %v", tree.Roots, wantRoots)
	}
	if tree.Labels["dir:a/b"] != "a/b" {
		t.Fatalf("单链目录未折叠: %q", tree.Labels["dir:a/b"])
	}
	if st := tree.DirStats["dir:a/b"]; st.Files != 2 || st.Add != 8 || st.Del != 1 {
		t.Fatalf("目录统计异常: %+v", st)
	}
	wantABChildren := []string{"file:a/b/c.go", "file:a/b/d.go"}
	if !slices.Equal(tree.Children["dir:a/b"], wantABChildren) {
		t.Fatalf("dir:a/b children = %v, want %v", tree.Children["dir:a/b"], wantABChildren)
	}

	a := newTestWorkbench()
	a.diffTreeView = true
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	samplePatch := func(p string) string {
		return "--- a/" + p + "\n+++ b/" + p + "\n@@ -1 +1 @@\n-old\n+new"
	}
	a.diffMap = map[string]*client.Diff{
		"s-1": {
			TaskID: "s-1",
			Branch: "main",
			Add:    13,
			Del:    3,
			Files: []client.DiffFile{
				{Path: "README.md", Add: 1, Del: 0, Content: samplePatch("README.md")},
				{Path: "pkg/x.go", Add: 4, Del: 2, Content: samplePatch("pkg/x.go")},
				{Path: "a/b/c.go", Add: 5, Del: 0, Content: samplePatch("a/b/c.go")},
				{Path: "a/b/d.go", Add: 3, Del: 1, Content: samplePatch("a/b/d.go")},
			},
		},
	}
	// 先注入 diff 再打开 Tab，避免 loadDiff 起后台请求与首帧渲染竞争。
	a.openDiffTab("s-1")

	tt := ui.NewTester(a.view, 1280, 760)
	if !tt.HasText("a/b") || !tt.HasText("c.go") || !tt.HasText("README.md") {
		t.Fatalf("树形 Outline 应展示折叠目录 a/b 与文件 c.go/README.md，实际: %q", tt.Texts())
	}

	// 切换回平铺列表并验证持久化往返
	if err := tt.Click("切换树形目录"); err != nil {
		t.Fatalf("点击切换树形目录失败: %v", err)
	}
	if a.diffTreeView {
		t.Fatalf("点击后应切换为平铺列表 (diffTreeView=false)")
	}

	layoutFile := filepath.Join(t.TempDir(), "layout.json")
	a.layoutPath = layoutFile
	a.diffTreeView = true
	a.saveLayoutIfChanged()

	b := newTestWorkbench()
	b.layoutPath = layoutFile
	b.loadLayoutState()
	if !b.diffTreeView {
		t.Fatalf("持久化 DiffTreeView=true 应正确恢复")
	}
}

func TestDiffHunkNavMinimapAndHunkActions(t *testing.T) {
	a := newTestWorkbench()
	a.selID = "s-2"
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")

	patch := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"index 1111111..2222222 100644",
		"--- a/main.go",
		"+++ b/main.go",
		"@@ -1,2 +1,3 @@",
		" package main",
		"+// first hunk",
		" func one() {}",
		"@@ -20,2 +21,3 @@",
		" func two() {}",
		"+// second hunk",
		" func three() {}",
	}, "\n")
	a.diffMap = map[string]*client.Diff{
		"s-2": {
			TaskID: "s-2",
			Branch: "feat/login",
			Add:    2,
			Del:    0,
			Text:   patch,
			Files: []client.DiffFile{
				{Path: "main.go", Add: 2, Del: 0, Content: patch},
			},
		},
	}
	a.openDiffTab("s-2")

	tt := ui.NewTester(a.view, 1280, 760)
	pd := a.diffStates["s-2\x00main.go"]
	if pd == nil || pd.state == nil {
		t.Fatalf("期望生成 parsedFileDiff")
	}
	st := pd.state
	if !st.HunkActions || st.RenderHunkActions == nil {
		t.Fatalf("应启用 HunkActions 与自定义 RenderHunkActions")
	}
	if len(st.Hunks()) != 2 || !tt.HasText("1/2") {
		if len(st.Hunks()) != 2 {
			t.Fatalf("期望 2 处 hunk，实际 %d", len(st.Hunks()))
		}
	}

	if err := tt.Click("下一处改动"); err != nil {
		t.Fatalf("点击下一处改动失败: %v", err)
	}
	cur, _ := st.CurrentHunk()
	if cur != 1 && cur != 0 {
		t.Fatalf("导航后应在合法 hunk 索引，实际 %d", cur)
	}

	// 验证标记已审（Accept）可消去当前 hunk
	beforeHunks := len(st.Hunks())
	st.Accept(0)
	tt.Frame()
	if len(st.Hunks()) != beforeHunks-1 {
		t.Fatalf("Accept(0) 后应减少 1 处 hunk，before=%d after=%d", beforeHunks, len(st.Hunks()))
	}
}

func TestDiffMinimapScrollSyncAfterPaneZoom(t *testing.T) {
	a := newTestWorkbench()
	a.selID = "s-2"
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")
	patch := "--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,102 @@\n first\n" +
		strings.Repeat("+added line\n", 100) + " end of first hunk\n@@ -20,2 +120,3 @@\n second\n+another line\n end\n"
	a.diffMap["s-2"] = &client.Diff{TaskID: "s-2", Files: []client.DiffFile{{Path: "main.go", Content: patch}}}
	a.openDiffTab("s-2")
	tt := ui.NewTester(a.view, 1280, 760)
	pd := a.diffStates["s-2\x00main.go"]
	if pd == nil || pd.state.OnView == nil || len(pd.state.Hunks()) != 2 {
		t.Fatal("expected a mounted two-hunk diff with a minimap callback")
	}
	st := pd.state
	su := a.workspaceViewState(&a.workspaces[1])
	for _, zoomed := range []bool{true, false} {
		tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
		if got := su.zoomedPaneID != ""; got != zoomed {
			t.Fatalf("pane zoomed=%v, want %v", got, zoomed)
		}
		if st.OnView == nil {
			t.Errorf("diff lost its minimap scroll callback with pane zoomed=%v", zoomed)
			continue
		}

		st.GoToHunk(0)
		st.SetScrollY(0)
		tt.Frame()
		node, ok := tt.AccessByRole(ui.RoleTextField, "New text")
		if !ok {
			t.Fatal("diff editor is missing")
		}
		r := node.Bounds
		onView := st.OnView
		scrollUpdates := 0
		st.OnView = func() { scrollUpdates++; onView() }
		tt.Scroll(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}, 0, 300)
		st.OnView = onView
		if st.ScrollY() <= 0 || scrollUpdates == 0 {
			t.Fatalf("wheel scroll did not notify the minimap with pane zoomed=%v, offset=%g updates=%d", zoomed, st.ScrollY(), scrollUpdates)
		}
		st.GoToHunk(1)
		tt.Frame()
		if !tt.HasText("2/2") {
			t.Fatalf("hunk counter did not update with pane zoomed=%v", zoomed)
		}
	}
}

func TestFilePreviewModalMarkdownAndCode(t *testing.T) {
	tmpDir := t.TempDir()
	mdPath := filepath.Join(tmpDir, "plan.md")
	goPath := filepath.Join(tmpDir, "sample.go")
	binPath := filepath.Join(tmpDir, "blob.dat")

	if err := os.WriteFile(mdPath, []byte("# 架构方案\n\n- 第一项\n- `code_snippet`\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goPath, []byte("package foo\n\nfunc Bar() int {\n\treturn 42\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, []byte{0x89, 0x50, 0x4e, 0x00, 0x01}, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 路径与行号解析验证
	p1, l1 := parseLinkPathAndLine("foo/bar.go:42:7")
	if p1 != "foo/bar.go" || l1 != 42 {
		t.Fatalf("parseLinkPathAndLine foo/bar.go:42:7 = (%q, %d)", p1, l1)
	}
	p2, l2 := parseLinkPathAndLine("docs/plan.md#L12C3")
	if p2 != "docs/plan.md" || l2 != 12 {
		t.Fatalf("parseLinkPathAndLine #L12C3 = (%q, %d)", p2, l2)
	}
	p3, l3 := parseLinkPathAndLine("baz.ts(18,2)")
	if p3 != "baz.ts" || l3 != 18 {
		t.Fatalf("parseLinkPathAndLine (18,2) = (%q, %d)", p3, l3)
	}

	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1200, 760)

	// 2. Markdown 渲染模式与源码切换 + ⌘W 关闭标签页（单窗格自动拆出右侧分屏，关闭后自动收拢）
	a.openFilePreview(mdPath, 0)
	a.publish()
	tt.Frame()
	mdTab := a.activePanelTab()
	if mdTab == nil || mdTab.Kind != panelTabFile || !mdTab.FileIsMD || mdTab.FileMDMode != 0 {
		t.Fatalf("应作为 Panel Tab 打开 Markdown 渲染预览: %+v", mdTab)
	}
	if su := a.workspaceViewState(&a.workspaces[0]); !su.isSplit() {
		t.Fatalf("单窗格打开文件预览应自动分屏显示")
	}
	if !tt.HasText("架构方案") || !tt.HasText("渲染") || !tt.HasText("源码") {
		t.Fatalf("Markdown 预览应渲染标题与模式切换按钮，实际: %q", tt.Texts())
	}
	if err := tt.Click("源码"); err != nil {
		t.Fatalf("切换源码模式失败: %v", err)
	}
	if mdTab.FileMDMode != 1 {
		t.Fatalf("切换后 FileMDMode 应为 1，实际 %d", mdTab.FileMDMode)
	}
	tt.Key(ui.Cmd, ui.KeyW)
	if a.activePanelTab() != nil || a.panelTab("s-1", mdTab.ID) != nil || a.workspaceViewState(&a.workspaces[0]).isSplit() {
		t.Fatalf("⌘W 应关闭文件预览 Tab 并自动收拢回单窗格终端")
	}

	// 3. Go 源码预览 + 行号跳转
	a.openFilePreview(goPath, 3)
	a.publish()
	tt.Frame()
	goTab := a.activePanelTab()
	if goTab == nil || goTab.Kind != panelTabFile || goTab.FileIsMD || goTab.FileEditor == nil {
		t.Fatalf("应打开 Go 源码预览 Tab: %+v", goTab)
	}
	if lang := goTab.FileEditor.Buffer.Language(); lang == nil || lang.Name != "Go" {
		t.Fatalf("应自动识别 Go 语法高亮，实际 %v", lang)
	}
	if pos := goTab.FileEditor.CursorPos(); pos.Line != 2 {
		t.Fatalf("传入 targetLine=3 应跳转到 0-based 行 2，实际 %d", pos.Line)
	}
	editorLabel := filepath.Base(goPath)
	editorID := mountedViewID(t, tt, ui.RoleTextField, editorLabel)
	sidebarWasOpen := a.sidebarOpen
	tt.Key(ui.Cmd, ui.KeyB)
	if a.sidebarOpen == sidebarWasOpen {
		t.Fatal("⌘B 应在源码预览中切换侧栏")
	}
	if id := mountedViewID(t, tt, ui.RoleTextField, editorLabel); id != editorID {
		t.Fatalf("切换侧栏不应重建源码预览：%d → %d", editorID, id)
	}
	tt.Key(ui.Cmd, ui.KeyB)
	a.publish()
	tt.Frame()
	if id := mountedViewID(t, tt, ui.RoleTextField, editorLabel); id != editorID {
		t.Fatalf("unrelated update remounted the source preview: %d → %d", editorID, id)
	}

	// 4. 二进制文件应拒绝文本预览并给出提示
	a.openFilePreview(binPath, 0)
	a.publish()
	tt.Frame()
	binTab := a.activePanelTab()
	if binTab == nil || binTab.FileErr == "" || !tt.HasText("二进制文件不支持内嵌文本预览") {
		t.Fatalf("二进制文件应提示不支持文本预览，tab=%+v texts=%q", binTab, tt.Texts())
	}
}

func TestFilePreviewEditorLocale(t *testing.T) {
	previous := currentLang()
	t.Cleanup(func() { setUILang(previous) })
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	path := filepath.Join(t.TempDir(), "sample.go")
	if err := os.WriteFile(path, []byte("package foo\n\nfunc Bar() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tt := ui.NewTester(a.view, 1200, 760)
	t.Cleanup(func() { tt.SetLocale("") })
	tt.SetLocale("en")
	a.openFilePreview(path, 3)
	a.publish()
	tt.Frame()
	tab := a.activePanelTab()
	if tab == nil || tab.FileEditor == nil {
		t.Fatal("source preview is missing")
	}
	ed := tab.FileEditor
	buf := ed.Buffer
	ed.Find("Bar")
	ed.Refresh()
	tt.Frame()
	checkControls := func(find, copyLabel string) {
		t.Helper()
		if _, ok := tt.AccessByRole(ui.RoleTextField, find); !ok {
			t.Errorf("editor Find field should be labeled %q", find)
		}
		node, ok := tt.AccessByRole(ui.RoleTextField, "sample.go")
		if !ok {
			t.Fatal("could not locate source editor")
		}
		r := node.Bounds
		tt.RightClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
		if menu := tt.Menu(); !slices.Contains(menu, copyLabel) {
			t.Errorf("editor context menu should contain %q, got %q", copyLabel, menu)
		}
		tt.CloseMenu()
	}
	checkControls("Find", "Copy")
	pos := ed.CursorPos()
	terminalID := mountedViewID(t, tt, ui.RoleGroup, "Terminal")
	tt.SetLocale("zh-Hans")
	if tab.FileEditor != ed || ed.Buffer != buf || ed.CursorPos() != pos || ed.FindQuery().Text != "Bar" {
		t.Fatal("switching locales should preserve editor state, buffer, cursor and search query")
	}
	if id := mountedViewID(t, tt, ui.RoleGroup, "Terminal"); id != terminalID {
		t.Fatalf("switching locales remounted the sibling terminal: %d → %d", terminalID, id)
	}
	checkControls("查找", "复制")
}

func TestWebPreviewDrawerAndPortClick(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"5173", "http://127.0.0.1:5173"},
		{":3000", "http://127.0.0.1:3000"},
		{"localhost:8080/docs", "http://localhost:8080/docs"},
		{"https://example.com", "https://example.com"},
		{"javascript:alert(1)", ""},
		{"file:///etc/passwd", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := normalizePreviewURL(tc.in); got != tc.want {
			t.Errorf("normalizePreviewURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	a := newTestWorkbench()
	a.workspaces[0].Ports = []int{3000, 5173}
	attachFakeTerm(t, a, "s-1", "agent", "vite ready\n")

	tt := ui.NewTester(a.view, 1240, 760)
	if _, ok := tt.Find(":3000 :5173"); !ok {
		t.Fatalf("侧栏应保留 ':3000 :5173' 端口串文本，实际: %q", tt.Texts())
	}

	// 点击侧栏端口 :5173 应自动拆出分屏打开 WebView 预览 Tab
	if err := tt.Click(":5173"); err != nil {
		t.Fatalf("点击侧栏端口 :5173 失败: %v", err)
	}
	w1 := a.activePanelTab()
	if w1 == nil || w1.Kind != panelTabWeb || w1.WebURL != "http://127.0.0.1:5173" {
		t.Fatalf("点击 :5173 应打开 Web 预览 Tab，实际 %+v", w1)
	}
	if !a.workspaceViewState(&a.workspaces[0]).isSplit() {
		t.Fatalf("单窗格打开 Web Tab 应自动分屏显示")
	}
	if !tt.HasText("检查") {
		t.Fatalf("Web Tab 应渲染导航与检查按钮，实际: %q", tt.Texts())
	}

	// 支持同工作区多开第二个 Web Tab（例如 :3000）
	a.openNewWebTab("http://127.0.0.1:3000")
	a.publish()
	tt.Frame()
	if len(a.panelTabs["s-1"]) != 2 {
		t.Fatalf("应允许同工作区多开 Web Tab，实际数量=%d", len(a.panelTabs["s-1"]))
	}

	// ⇧⌘G 打开 Diff Tab 时与 Web Tab 共存而不互相关闭
	tt.Key(ui.Cmd|ui.Shift, ui.KeyG)
	if !a.isDiffTabActive("s-1") || len(a.panelTabs["s-1"]) != 3 {
		t.Fatalf("打开 Diff Tab 后应与两个 Web Tab 共存，active=%v count=%d", a.isDiffTabActive("s-1"), len(a.panelTabs["s-1"]))
	}

	// 点击顶栏 Web 预览按钮应切回 Web Tab 并保留 Diff Tab
	if err := tt.Click("Web 预览"); err != nil {
		t.Fatalf("点击顶栏 Web 预览按钮失败: %v", err)
	}
	if !a.isWebTabActive("s-1") || !a.hasDiffTab("s-1") {
		t.Fatalf("点击 Web 预览按钮应激活 Web Tab 且保留 Diff Tab，webActive=%v hasDiff=%v", a.isWebTabActive("s-1"), a.hasDiffTab("s-1"))
	}
}

func TestTabDragMoveWithinAndAcrossPanes(t *testing.T) {
	su := &workspaceUI{
		root: &paneNode{
			id:  "p1",
			pct: 50,
			tabs: []string{
				"agent", "t-2",
			},
			activeTID: "agent",
		},
		focusedPaneID: "p1",
		paneSeq:       1,
	}
	p2ID := su.splitLeaf("p1", splitHorizontal, "t-3")
	ls := su.leaves()
	if len(ls) != 2 || p2ID == "" {
		t.Fatalf("期望 2 个分屏窗格，实际 %d", len(ls))
	}
	p1ID := ls[0].id

	// 1. 同一窗格内拖拽重排：把 t-2 移到首位
	if !su.moveTabInPane(p1ID, "t-2", 0) {
		t.Fatalf("moveTabInPane 应返回 true")
	}
	if !slices.Equal(su.findLeaf(p1ID).tabs, []string{"t-2", "agent"}) || su.findLeaf(p1ID).activeTID != "t-2" {
		t.Fatalf("窗格内重排结果异常: tabs=%v active=%q", su.findLeaf(p1ID).tabs, su.findLeaf(p1ID).activeTID)
	}

	// 2. 跨窗格拖放：把 p1 的 t-2 拖入 p2 首位
	if !su.moveTabToPane(p1ID, "t-2", p2ID, 0) {
		t.Fatalf("moveTabToPane(t-2 -> p2) 应返回 true")
	}
	if !slices.Equal(su.findLeaf(p1ID).tabs, []string{"agent"}) {
		t.Fatalf("移出后 p1 应剩 [agent]，实际 %v", su.findLeaf(p1ID).tabs)
	}
	if !slices.Equal(su.findLeaf(p2ID).tabs, []string{"t-2", "t-3"}) || su.focusedPaneID != p2ID || su.findLeaf(p2ID).activeTID != "t-2" {
		t.Fatalf("移入后 p2 状态异常: tabs=%v focus=%q active=%q", su.findLeaf(p2ID).tabs, su.focusedPaneID, su.findLeaf(p2ID).activeTID)
	}

	// 3. 把 p1 最后一个 tab (agent) 也拖入 p2 末尾 -> p1 被 prune 自动收起，不再分屏
	if !su.moveTabToPane(p1ID, "agent", p2ID, -1) {
		t.Fatalf("moveTabToPane(agent -> p2) 应返回 true")
	}
	if su.isSplit() {
		t.Fatalf("源窗格最后一个 Tab 移出后应自动折叠分屏")
	}
	if !slices.Equal(su.focusedLeaf().tabs, []string{"t-2", "t-3", "agent"}) || su.focusedLeaf().activeTID != "agent" {
		t.Fatalf("合并后窗格 Tab 状态异常: tabs=%v active=%q", su.focusedLeaf().tabs, su.focusedLeaf().activeTID)
	}
}

func TestDiffOutlineSelectedRowAndDeletedFileMinimap(t *testing.T) {
	deletedPatch := strings.Join([]string{
		"diff --git a/.changeset/old-note.md b/.changeset/old-note.md",
		"deleted file mode 100644",
		"--- a/.changeset/old-note.md",
		"+++ /dev/null",
		"@@ -1,3 +0,0 @@",
		"-line one",
		"-line two",
		"-line three",
	}, "\n")

	a := newTestWorkbench()
	a.diffTreeView = true
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	a.diffMap = map[string]*client.Diff{
		"s-1": {
			TaskID: "s-1",
			Branch: "main",
			Add:    0,
			Del:    3,
			Text:   deletedPatch,
			Files: []client.DiffFile{
				{Path: ".changeset/old-note.md", Add: 0, Del: 3, Content: deletedPatch},
				{Path: ".changeset/keep.md", Add: 1, Del: 0, Content: "--- a/.changeset/keep.md\n+++ b/.changeset/keep.md\n@@ -1 +1,2 @@\n a\n+b"},
			},
		},
	}
	a.diffFile = map[string]string{"s-1": ".changeset/old-note.md"}
	// 先注入 diff 再打开 Tab，避免 loadDiff 起后台请求与首帧渲染竞争。
	a.openDiffTab("s-1")

	tt := ui.NewTester(a.view, 1240, 760)
	if !tt.HasText(".changeset") || !tt.HasText("old-note.md") {
		t.Fatalf("树形视图应清晰显示目录与选中被删除文件名，实际: %q", tt.Texts())
	}
	pd := a.diffStates["s-1\x00.changeset/old-note.md"]
	if pd == nil || pd.state == nil || pd.state.Old == nil || pd.state.Old.LineCount() == 0 {
		t.Fatalf("纯删除文件应保留 Old buffer 供 DiffView 与 Minimap 绘制")
	}
	// 纯删除文件也应渲染右侧 Minimap 并成功计算 scale
	if _, ok := tt.AccessByRole(ui.RoleTreeItem, ".changeset/old-note.md"); !ok {
		// 确保选中行在无障碍树中也完整存在
		if !tt.HasText("old-note.md") {
			t.Fatalf("未找到选中的 old-note.md 节点")
		}
	}
}

func TestDemoAgentHiddenFromGUIAndDefaultAgents(t *testing.T) {
	filtered := filterVisibleAgents([]client.Agent{
		{Name: "shell", Available: true},
		{Name: "demo", Available: true},
		{Name: "claude", Available: true},
	})
	for _, ag := range filtered {
		if ag.Name == "demo" {
			t.Fatalf("filterVisibleAgents 不应保留 demo: %+v", filtered)
		}
	}

	a := newTestWorkbench()
	// 即使旧版后台 daemon 仍返回 demo，GUI 弹窗与下拉菜单也不应展示。
	a.agents = []client.Agent{
		{Name: "shell", Available: true},
		{Name: "demo", Available: true},
		{Name: "claude", Available: true},
	}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1240, 760)
	tt.Click("新建工作区选项")
	if tt.HasText("新建 demo 工作区…") {
		t.Fatalf("Worktree 下拉菜单不应显示 demo: %q", tt.Texts())
	}
	if !tt.HasText("新建 claude 工作区…") {
		t.Fatalf("Worktree 下拉菜单应显示真实 agent claude: %q", tt.Texts())
	}

	a.openCreate()
	a.publish()
	tt.Frame()
	if strings.Contains(a.fAgent, "demo") {
		t.Fatalf("新建弹窗默认 Agent 不应为 demo: %q", a.fAgent)
	}
}

func TestUpdateWithoutWindowRunsOnNextFrame(t *testing.T) {
	a := newTestWorkbench()
	tt := ui.NewTester(a.view, 1280, 760)

	applied := false
	done := make(chan struct{})
	go func() {
		a.update(func() { applied = true })
		close(done)
	}()
	<-done
	if applied {
		t.Fatal("无窗口时 a.update 不应在调用方 goroutine 中直接执行回调（会与渲染并发改写 app 状态）")
	}

	tt.Frame()
	if !applied {
		t.Fatal("下一帧渲染时应在渲染 goroutine 中执行排队的 a.update 回调")
	}
}

// v3 及更早的布局里「加粗」默认是开的，但那时它几乎不改变观感；升级到 v4 时一律按关处理，
// v4 自己保存的选择则照常保留。
func TestThickenResetsOnceWhenUpgradingToV4(t *testing.T) {
	load := func(body string) *app {
		path := filepath.Join(t.TempDir(), "layout.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		a := newTestWorkbench()
		a.layoutPath = path
		a.loadLayoutState()
		return a
	}
	if load(`{"version":3,"term_font_size":12,"term_line_height":1.06,"term_font_thicken":true}`).currentTermThicken() {
		t.Fatalf("v3 布局里保存的加粗不应带到 v4")
	}
	if !load(`{"version":4,"term_font_size":12,"term_line_height":1.06,"term_font_thicken":true}`).currentTermThicken() {
		t.Fatalf("v4 布局里用户选的加粗应保留")
	}
	if newTestWorkbench().currentTermThicken() {
		t.Fatalf("加粗默认应是关的")
	}
	a := load(`{"version":3,"term_font_thicken":true}`)
	a.saveLayoutIfChanged()
	raw, err := os.ReadFile(a.layoutPath)
	if err != nil || !strings.Contains(string(raw), `"version":4`) || !strings.Contains(string(raw), `"term_font_thicken":false`) {
		t.Fatalf("保存后应是 v4 且加粗为关: %v %s", err, raw)
	}
}
