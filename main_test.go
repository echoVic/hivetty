package main

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"agentor/client"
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
		sessions: []client.Session{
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
				Terminals: []client.SessionTerminal{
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
				Terminals: []client.SessionTerminal{
					{ID: "agent", Role: "agent", Title: "claude", Alive: true},
				},
			},
		},
		selID:         "s-1",
		termViews:     map[string]*termEntry{},
		sessionUIs:    map[string]*sessionUI{},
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

// TestWorkbenchRenderAndSessionSwitch 验证终端优先工作台的基础渲染、语义状态展示、
// 点击切换会话、⌘1/⌘2 快捷键切换以及 ⌘B 收起/展开侧栏。
func TestWorkbenchRenderAndSessionSwitch(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "zsh% echo ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "Do you want to proceed? (y/n)\n")

	tt := ui.NewTester(a.view, 1100, 700)

	for _, want := range []string{"agentor", "demo-repo", "feat/login", "空闲", "待确认", "2 会话 · 3 agents"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本 %q，实际: %q", want, tt.Texts())
		}
	}

	// 点击切换到第二个 worktree 会话
	if err := tt.Click("feat/login"); err != nil {
		t.Fatalf("点击会话失败: %v", err)
	}
	if a.selID != "s-2" {
		t.Fatalf("期望选中 s-2，实际 %q", a.selID)
	}

	// ⌘1 切回第一个会话
	tt.Key(ui.Cmd, ui.Key1)
	if a.selID != "s-1" {
		t.Fatalf("⌘1 应切回 s-1，实际 %q", a.selID)
	}

	// ⌘B 收起再展开左侧会话栏
	tt.Key(ui.Cmd, ui.KeyB)
	if a.sidebarOpen {
		t.Fatalf("⌘B 应收起会话栏")
	}
	if tt.HasText("2 会话 · 3 agents") {
		t.Errorf("收起后不应渲染侧栏底部计数")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	if !a.sidebarOpen {
		t.Fatalf("再次 ⌘B 应展开会话栏")
	}
}

// TestTerminalTabsAndSplitPane 验证多终端 Tab 切换、水平/垂直分屏（⌘\ / ⇧⌘\）与 ⌘F 终端查找栏。
func TestTerminalTabsAndSplitPane(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "alpha\nbeta needle\n")
	attachFakeTerm(t, a, "s-1", "t-2", "second pane output\n")

	tt := ui.NewTester(a.view, 1100, 700)

	// 切换到第二个终端 Tab "build"
	if err := tt.Click("build"); err != nil {
		t.Fatalf("点击终端 Tab 失败: %v", err)
	}
	if su := a.sessionViewState(&a.sessions[0]); su.activeTID != "t-2" {
		t.Fatalf("期望 activeTID=t-2，实际 %q", su.activeTID)
	}

	// ⌘\ 开启左右分屏（s-1 已有 2 个终端，应直接绑定另一个终端到 splitTID）
	tt.Key(ui.Cmd, ui.KeyBackslash)
	su := a.sessionViewState(&a.sessions[0])
	if su.splitMode != 1 || su.splitTID == "" {
		t.Fatalf("⌘\\ 应开启左右分屏并选中第二终端，实际 mode=%d splitTID=%q", su.splitMode, su.splitTID)
	}

	// ⇧⌘\ 切换为上下分屏
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBackslash)
	if su.splitMode != 2 {
		t.Fatalf("⇧⌘\\ 应切换为上下分屏，实际 mode=%d", su.splitMode)
	}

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

	// ⌘D 呼出右侧 Diff 评审抽屉
	tt.Key(ui.Cmd, ui.KeyD)
	if !a.diffOpen {
		t.Fatalf("⌘D 应打开右侧 Diff 抽屉")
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
	a.sessions[1].ReviewState = "none"
	tt.Frame()
	mergeBtn, ok := tt.AccessByRole(ui.RoleButton, "⇥ 合并回 main")
	if !ok || !mergeBtn.Disabled {
		t.Errorf("未批准时合并按钮应禁用: found=%v disabled=%v", ok, mergeBtn.Disabled)
	}

	a.sessions[1].ReviewState = "approved"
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

// TestNewSessionModal 验证 ⌘N 打开新建会话弹窗、非 git 仓库自动回退本地目录以及 Escape 关闭。
func TestNewSessionModal(t *testing.T) {
	a := newTestWorkbench()
	a.repoIsGit = false
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1100, 700)
	tt.Key(ui.Cmd, ui.KeyN)
	if !a.createOpen {
		t.Fatalf("⌘N 应打开新建会话弹窗")
	}
	if a.fKind != 1 {
		t.Errorf("非 git 目录默认应选本地目录(1)，实际 %d", a.fKind)
	}
	if !tt.HasText("新建会话") {
		t.Errorf("弹窗未渲染，文本: %q", tt.Texts())
	}

	tt.Key(0, ui.KeyEscape)
	if a.createOpen {
		t.Fatalf("Escape 应关闭弹窗")
	}

	// 弹窗关闭后外部快捷键（⌘D）仍正常生效
	tt.Key(ui.Cmd, ui.KeyD)
	if !a.diffOpen {
		t.Fatalf("关闭弹窗后 ⌘D 应正常切换 Diff 抽屉")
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
		"engine/session.go:42:3":  "engine/session.go",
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
	a.sessions[1].Alive = false
	a.sessions[1].ExitCode = 0
	a.sessions[1].AgentState = "exited"
	a.sessions[1].Terminals[0].Alive = false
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
	a.sessions[0].Terminals[1].Alive = false
	a.sessions[0].Terminals[1].ExitCode = 1
	su := a.sessionViewState(&a.sessions[0])
	su.activeTID = "t-2"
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
	su := a.sessionViewState(&a.sessions[0])
	if su.activeTID != "agent" {
		t.Fatalf("初始应选中主终端，实际 %q", su.activeTID)
	}

	// ⇧⌘] 切换到下一个 Tab，⇧⌘[ 切回
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBracketRight)
	if su.activeTID != "t-2" {
		t.Fatalf("⇧⌘] 应切到 t-2，实际 %q", su.activeTID)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBracketLeft)
	if su.activeTID != "agent" {
		t.Fatalf("⇧⌘[ 应切回 agent，实际 %q", su.activeTID)
	}

	// 开启分屏后 ⌘] 切换窗格焦点；聚焦主终端时 ⌘W 优雅退出分屏不崩溃
	tt.Key(ui.Cmd, ui.KeyBackslash)
	if su.splitMode != 1 || su.focusedPane != 0 {
		t.Fatalf("⌘\\ 后状态异常: mode=%d pane=%d", su.splitMode, su.focusedPane)
	}
	tt.Key(ui.Cmd, ui.KeyBracketRight)
	if su.focusedPane != 1 {
		t.Fatalf("⌘] 应切换焦点到副窗格，实际 %d", su.focusedPane)
	}
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	if su.focusedPane != 0 {
		t.Fatalf("⌘[ 应切回主窗格，实际 %d", su.focusedPane)
	}
	tt.Key(ui.Cmd, ui.KeyW)
	if su.splitMode != 0 || su.focusedPane != 0 {
		t.Fatalf("分屏下 ⌘W 应退出分屏，实际 mode=%d pane=%d", su.splitMode, su.focusedPane)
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
