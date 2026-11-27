package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

func TestMultiRepoGroupingAndPersistence(t *testing.T) {
	dir := t.TempDir()
	layoutPath := filepath.Join(dir, "layout.json")

	a := newTestWorkbench()
	a.layoutPath = layoutPath
	a.collapsedRepos = map[string]bool{}
	a.workspaces = []client.Workspace{
		{ID: "w1", Name: "hivetty-main", Kind: "local", RepoRoot: "/tmp/work/hivetty", Dir: "/tmp/work/hivetty", Branch: "main", Agent: "claude", Alive: true},
		{ID: "w2", Name: "flux-fix", Kind: "worktree", RepoRoot: "/tmp/work/flux-gui", Dir: "/tmp/work/wt-flux", Branch: "feat/fix", Agent: "codex", Alive: true},
		{ID: "w3", Name: "hivetty-wt", Kind: "worktree", RepoRoot: "/tmp/work/hivetty", Dir: "/tmp/work/wt-hivetty", Branch: "feat/theme", Agent: "shell", Alive: true},
	}
	a.selID = "w1"
	attachFakeTerm(t, a, "w1", "agent", "ready\n")

	groups := groupWorkspacesByRepo(a.workspaces)
	if len(groups) != 2 {
		t.Fatalf("期望分成 2 个仓库组，实际 %d: %+v", len(groups), groups)
	}
	if groups[0].label != "hivetty" || len(groups[0].indices) != 2 {
		t.Fatalf("首个仓库组异常: %+v", groups[0])
	}
	if groups[1].label != "flux-gui" || len(groups[1].indices) != 1 {
		t.Fatalf("第二个仓库组异常: %+v", groups[1])
	}

	a.toggleSidebarGrouped()
	if !a.sidebarGrouped {
		t.Fatalf("toggleSidebarGrouped 应开启分组")
	}

	tt := ui.NewTester(a.view, 1100, 700)
	if !tt.HasText("hivetty") || !tt.HasText("flux-gui") || !tt.HasText("flux-fix") {
		t.Fatalf("分组侧栏应显示仓库组头及工作区，文本: %q", tt.Texts())
	}

	a.toggleRepoCollapsed("/tmp/work/flux-gui")
	tt.Frame()
	if tt.HasText("flux-fix") {
		t.Fatalf("折叠 flux-gui 后不应显示 flux-fix，文本: %q", tt.Texts())
	}

	// 验证分组与折叠状态能完整持久化恢复
	a.setThemeMode(themeModeLight)
	b := &app{
		layoutPath:     layoutPath,
		termViews:      map[string]*termEntry{},
		workspaceUIs:   map[string]*workspaceUI{},
		collapsedRepos: map[string]bool{},
		disabledAgents: map[string]bool{},
		prMap:          map[string]*client.PRStatus{},
		prCheckedAt:    map[string]time.Time{},
		prChecking:     map[string]bool{},
	}
	b.loadLayoutState()
	if !b.sidebarGrouped {
		t.Fatalf("重加载后 sidebarGrouped 应为 true")
	}
	if !b.collapsedRepos["/tmp/work/flux-gui"] {
		t.Fatalf("重加载后 collapsedRepos 未恢复: %+v", b.collapsedRepos)
	}
	if b.themeMode != themeModeLight || b.activeDark {
		t.Fatalf("重加载后 themeMode=%q activeDark=%v 应为 light/false", b.themeMode, b.activeDark)
	}
}

func TestThemeModeDarkLightSystem(t *testing.T) {
	a := newTestWorkbench()
	a.themeMode = themeModeDark
	a.activeDark = true
	attachFakeTerm(t, a, "s-1", "agent", "theme ok\n")

	tt := ui.NewTester(a.view, 1100, 700)
	if !a.activeDark {
		t.Fatalf("默认应为深色模式")
	}

	// 在设置面板切换为浅色、跟随系统
	a.openFontModal()
	tt.Frame()
	if !tt.HasText("外观主题") {
		t.Fatalf("设置弹窗缺少外观主题切换控件: %q", tt.Texts())
	}
	if err := tt.Click("浅色"); err != nil {
		t.Fatalf("点击浅色切换失败: %v", err)
	}
	if a.themeMode != themeModeLight || a.activeDark {
		t.Fatalf("切换浅色后状态异常: mode=%q activeDark=%v", a.themeMode, a.activeDark)
	}

	if err := tt.Click("跟随系统"); err != nil {
		t.Fatalf("点击跟随系统失败: %v", err)
	}
	tt.SetDark(false)
	tt.Frame()
	if a.activeDark {
		t.Fatalf("系统切为浅色时 activeDark 应跟随变为 false")
	}
	tt.SetDark(true)
	tt.Frame()
	if !a.activeDark {
		t.Fatalf("系统切为深色时 activeDark 应跟随变为 true")
	}
}

func TestNewWorkspaceModalSheetRedesign(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1100, 700)
	a.openCreate()
	tt.Frame()

	if !tt.HasText("新建 Worktree / Agent 工作区") {
		t.Fatalf("重构后的弹窗应显示标题，文本: %q", tt.Texts())
	}
	if !tt.HasText("Claude Code") {
		t.Fatalf("应展示可点击的 Agent Pill 芯片，文本: %q", tt.Texts())
	}
	if err := tt.Click("Claude Code"); err != nil {
		t.Fatalf("点击 Claude Code Agent 芯片失败: %v", err)
	}
	if parseAgentOption(a.fAgent) != "claude" {
		t.Fatalf("点击芯片后 fAgent 应解析为 claude，实际 %q", a.fAgent)
	}
}

func TestMultiRepoGroupingClickSelectsWorkspace(t *testing.T) {
	a := newTestWorkbench()
	a.sidebarGrouped = true
	a.collapsedRepos = map[string]bool{}
	a.workspaces = []client.Workspace{
		{ID: "w1", Name: "hivetty-main", Kind: "local", RepoRoot: "/tmp/work/hivetty", Dir: "/tmp/work/hivetty", Branch: "main", Agent: "claude", Alive: true},
		{ID: "w2", Name: "flux-fix", Kind: "worktree", RepoRoot: "/tmp/work/flux-gui", Dir: "/tmp/work/wt-flux", Branch: "feat/fix", Agent: "codex", Alive: true},
		{ID: "w3", Name: "hivetty-wt", Kind: "worktree", RepoRoot: "/tmp/work/hivetty", Dir: "/tmp/work/wt-hivetty", Branch: "feat/theme", Agent: "shell", Alive: true},
	}
	a.selID = "w1"
	attachFakeTerm(t, a, "w1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1100, 700)
	if err := tt.Click("flux-fix"); err != nil {
		t.Fatalf("点击未选中分组工作区 flux-fix 失败: %v", err)
	}
	if a.selID != "w2" {
		t.Fatalf("点击 flux-fix 后 selID 应切换为 w2，实际 %q", a.selID)
	}

	if err := tt.Click("feat/theme"); err != nil {
		t.Fatalf("点击分组工作区分支名 feat/theme 失败: %v", err)
	}
	if a.selID != "w3" {
		t.Fatalf("点击 feat/theme 后 selID 应切换为 w3，实际 %q", a.selID)
	}

	if err := tt.Click("hivetty-main"); err != nil {
		t.Fatalf("切换回 hivetty-main 失败: %v", err)
	}
	if a.selID != "w1" {
		t.Fatalf("点击 hivetty-main 后 selID 应切换回 w1，实际 %q", a.selID)
	}
}
