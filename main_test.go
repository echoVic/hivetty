package main

import (
	"path/filepath"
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
		cli:         client.New("127.0.0.1:18080"),
		listenAddr:  "127.0.0.1:18080",
		repoDir:     "/tmp/demo-repo",
		repoIsGit:   true,
		connOK:      true,
		skipDial:    true,
		sidebarOpen: true,
		leftSize:    240,
		centerPct:   60,
		agents: []client.Agent{
			{Name: "shell", Bin: "/bin/zsh", Available: true},
			{Name: "claude", Bin: "claude", Available: true},
			{Name: "demo", Bin: "bash", Available: true},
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
		workspaceUIs:    map[string]*workspaceUI{},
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
		Conn:  &daemonConn{closed: make(chan struct{})},
		Font:  terminal.Font{Size: 13},
		Theme: parallelTerminalTheme(),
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
	tt.Key(ui.Cmd, ui.KeyB)
	if a.sidebarOpen {
		t.Fatalf("⌘B 应收起工作区栏")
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

func countRoleName(tt *ui.Tester, role ui.Role, name string) int {
	n := 0
	for _, info := range tt.AccessAll() {
		if info.Role == role && info.Name == name {
			n++
		}
	}
	return n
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
	if !a.diffOpen {
		t.Fatalf("点击 Diff 按钮应打开 Diff 抽屉")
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

	// ⇧⌘G 呼出右侧 Diff 评审抽屉
	tt.Key(ui.Cmd|ui.Shift, ui.KeyG)
	if !a.diffOpen {
		t.Fatalf("⇧⌘G 应打开右侧 Diff 抽屉")
	}
	if !tt.HasText("Diff 评审") || !tt.HasText("1 文件 · +2 −0") {
		t.Errorf("缺少 Diff 抽屉标题或统计，文本: %q", tt.Texts())
	}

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
	tt.Frame()
	mergeBtn, ok := tt.AccessByRole(ui.RoleButton, "⇥ 合并回 main")
	if !ok || !mergeBtn.Disabled {
		t.Errorf("未批准时合并按钮应禁用: found=%v disabled=%v", ok, mergeBtn.Disabled)
	}

	a.workspaces[1].ReviewState = "approved"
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
	if !a.diffOpen {
		t.Fatalf("关闭弹窗后 ⇧⌘G 应正常切换 Diff 抽屉")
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
		"engine/workspace.go:42:3":  "engine/workspace.go",
		"main.go:120":             "main.go",
		"app.ts(12,3)":            "app.ts",
		"app.go#L12C3":            "app.go",
		"/abs/path/to/file.md:10": "/abs/path/to/file.md",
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
	if a.currentTermFontSize() != 17 {
		t.Fatalf("放大 4 步应为 17，实际 %v", a.currentTermFontSize())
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

func TestCmuxSidebarMetadataAndUnreadJump(t *testing.T) {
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
	for _, want := range []string{"/tmp/web-app", "dev*", "/tmp/api-srv", "main", ":3000 :5173", "· vite dev server", "● 2", "🔔 1", "Claude: 请确认文件写入"} {
		if !tt.HasText(want) {
			t.Errorf("cmux 侧栏/顶栏缺少 %q，实际: %q", want, tt.Texts())
		}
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

func TestCmuxQuickNewAndRenameModal(t *testing.T) {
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
	if b.leftSize != 288 || b.currentTermFontSize() != 15 {
		t.Errorf("期望 leftSize=288 fontSize=15，实际 leftSize=%v fontSize=%v", b.leftSize, b.currentTermFontSize())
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
