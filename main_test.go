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

func newTestApp() *app {
	return &app{
		cli:    client.New("127.0.0.1:18080"),
		connOK: true,
		tab:    0,
		agents: []client.Agent{
			{Name: "demo", Bin: "bash", Available: true},
			{Name: "claude", Bin: "claude", Available: false},
		},
		tasks: []client.Task{
			{ID: "task-1", Name: "修复登录 Bug", Branch: "feat/task-1", Dir: "wt-task-1", Agent: "demo", Status: "done", ExitCode: 0,
				Review: client.Review{Verdict: "approved", Note: "LGTM"}},
			{ID: "task-2", Name: "新增支付回调", Branch: "feat/task-2", Dir: "wt-task-2", Agent: "claude", Status: "running", ExitCode: -1},
		},
		selID:      "task-1",
		terms:      map[string]*terminal.Terminal{},
		diffMap:    map[string]*client.Diff{},
		diffFile:   map[string]string{},
		diffLoad:   map[string]bool{},
		diffStates: map[string]*editor.DiffState{},
		msg:        "已连接",
	}
}

// The view runs without a window in tests, which click and type as a user
// would. 这里不启动真实终端（需要 GUI 环境），只验证视图在
// 最小状态下能正确渲染任务列表、状态与评审徽标；view 对缺失的终端有守卫。
func TestView(t *testing.T) {
	a := &app{
		cli:    client.New("127.0.0.1:18080"),
		connOK: true,
		tab:    0,
		tasks: []client.Task{
			{ID: "task-1", Name: "修复登录 Bug", Branch: "feat/task-1", Dir: "wt-task-1", Status: "done", ExitCode: 0,
				Review: client.Review{Verdict: "approved", Note: "LGTM"}},
			{ID: "task-2", Name: "新增支付回调", Branch: "feat/task-2", Dir: "wt-task-2", Status: "running", ExitCode: -1},
		},
		selID: "task-1",
		terms: map[string]*terminal.Terminal{},
		msg:   "已连接",
	}

	tt := ui.NewTester(a.view, 1000, 650)

	if !tt.HasText("agentor") {
		t.Errorf("缺少标题 agentor，文本: %q", tt.Texts())
	}
	for _, name := range []string{"修复登录 Bug", "新增支付回调"} {
		if !tt.HasText(name) {
			t.Errorf("任务列表缺少 %s，文本: %q", name, tt.Texts())
		}
	}
	// v2.1：侧栏 Tabs 计数（并行度统计唯一位置）
	for _, tab := range []string{"全部 2", "运行中 1", "待评审 0"} {
		if !tt.HasText(tab) {
			t.Errorf("缺少侧栏 Tabs %s，文本: %q", tab, tt.Texts())
		}
	}
	for _, branch := range []string{"feat/task-1", "feat/task-2"} {
		if !tt.HasText(branch) {
			t.Errorf("缺少分支 %s，文本: %q", branch, tt.Texts())
		}
	}
	// v2.1：未评审任务行1右端微型符号 "—"（卡片不再渲染评审文字徽标）
	if !tt.HasText("—") {
		t.Errorf("缺少未评审微型符号，文本: %q", tt.Texts())
	}
}

// TestViewTaskListSelectionAndFilter 验证虚拟列表 ui.List 点击选中与筛选 Tabs。
func TestViewTaskListSelectionAndFilter(t *testing.T) {
	a := newTestApp()
	tt := ui.NewTester(a.view, 1000, 650)

	if err := tt.Click("新增支付回调"); err != nil {
		t.Fatalf("点击任务失败: %v", err)
	}
	if a.selID != "task-2" {
		t.Fatalf("选中任务应切换到 task-2，实际 %q", a.selID)
	}

	if err := tt.Click("运行中 1"); err != nil {
		t.Fatalf("点击筛选 Tab 失败: %v", err)
	}
	if a.filter != 1 {
		t.Fatalf("filter 应为 1，实际 %d", a.filter)
	}
	if tt.HasText("修复登录 Bug") {
		t.Errorf("运行中筛选下不应再展示已完成任务，文本: %q", tt.Texts())
	}
	if !tt.HasText("新增支付回调") {
		t.Errorf("运行中筛选下应保留运行中任务，文本: %q", tt.Texts())
	}
}

// TestViewCreateModalAndValidation 验证新建弹窗的快捷键、ui.Field 校验和 Escape 关闭后快捷键仍可用。
func TestViewCreateModalAndValidation(t *testing.T) {
	a := newTestApp()
	tt := ui.NewTester(a.view, 1000, 650)

	tt.Key(ui.Cmd, ui.KeyN)
	if !a.createOpen {
		t.Fatalf("Cmd+N 应打开新建任务弹窗")
	}
	if !tt.HasText("在独立 worktree 里并行跑一个 agent") {
		t.Fatalf("弹窗未渲染，文本: %q", tt.Texts())
	}

	// 空表单提交触发 ui.Field 级错误提示
	if err := tt.Click("创建"); err != nil {
		t.Fatalf("点击创建失败: %v", err)
	}
	if a.fNameErr == "" || a.fPromptErr == "" {
		t.Fatalf("空表单应触发任务名和提示词校验错误: nameErr=%q promptErr=%q", a.fNameErr, a.fPromptErr)
	}
	if !tt.HasText("任务名为必填") || !tt.HasText("提示词为必填") {
		t.Errorf("缺少字段级错误文案，文本: %q", tt.Texts())
	}

	// Escape 关闭 Modal，之后窗口快捷键（Cmd+2）仍应生效（不再被旧 formFocus 锁死）
	tt.Key(0, ui.KeyEscape)
	if a.createOpen {
		t.Fatalf("Escape 应关闭新建任务弹窗")
	}
	a.diffMap["task-1"] = &client.Diff{TaskID: "task-1", Branch: "feat/task-1"}
	tt.Key(ui.Cmd, ui.Key2)
	if a.tab != 1 {
		t.Fatalf("关闭弹窗后 Cmd+2 应切换到 Diff 标签，实际 tab=%d", a.tab)
	}
}

// TestViewDiffEditorAndLayout 验证新版 ui/editor.DiffView 渲染、布局切换与剪贴板复制。
func TestViewDiffEditorAndLayout(t *testing.T) {
	a := newTestApp()
	patch := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"index 1111111..2222222 100644",
		"--- a/main.go",
		"+++ b/main.go",
		"@@ -1,3 +1,5 @@",
		" package main",
		" ",
		" func add(a, b int) int { return a + b }",
		"+",
		"+func multiply(a, b int) int { return a * b }",
	}, "\n")
	a.diffMap["task-1"] = &client.Diff{
		TaskID: "task-1",
		Branch: "feat/task-1",
		Add:    2,
		Del:    0,
		Text:   patch,
		Files: []client.DiffFile{
			{Path: "main.go", Add: 2, Del: 0, Content: patch},
		},
	}
	a.tab = 1

	tt := ui.NewTester(a.view, 1100, 700)

	if !tt.HasText("1 个文件 · +2 −0") {
		t.Errorf("缺少 diff 统计条，文本: %q", tt.Texts())
	}
	st := a.diffStates["task-1\x00main.go"]
	if st == nil {
		t.Fatalf("期望为 main.go 构建 editor.DiffState")
	}
	if st.New == nil || st.New.Language() == nil || st.New.Language().Name != "Go" {
		t.Errorf("期望自动识别 Go 语法高亮，实际 language=%v", st.New.Language())
	}
	if st.Layout != editor.DiffUnified {
		t.Errorf("默认应为统一布局，实际 %v", st.Layout)
	}

	if err := tt.Click("并排"); err != nil {
		t.Fatalf("切换并排布局失败: %v", err)
	}
	if a.diffLayout != 1 || st.Layout != editor.DiffSplit {
		t.Errorf("期望切换为 DiffSplit，layout=%d state=%v", a.diffLayout, st.Layout)
	}

	if err := tt.Click("复制 diff"); err != nil {
		t.Fatalf("点击复制 diff 失败: %v", err)
	}
	if got := tt.Clipboard(); got != patch {
		t.Errorf("剪贴板内容不匹配: got len=%d want len=%d", len(got), len(patch))
	}
	if !tt.HasText("已复制 diff") {
		t.Errorf("复制成功后应弹出 Toast，文本: %q", tt.Texts())
	}
}

// TestViewInlineConfirmAutoReset 验证内联二次确认使用 c.Now/c.After 在 3 秒后自动复位，
// 以及未通过评审时合并按钮处于 Disabled 状态。
func TestViewInlineConfirmAutoReset(t *testing.T) {
	a := newTestApp()
	a.tasks[0].Review.Verdict = "none" // 未评审时合并按钮应禁用
	tt := ui.NewTester(a.view, 1000, 650)

	mergeBtn, ok := tt.AccessByRole(ui.RoleButton, "⇥ 合并")
	if !ok {
		t.Fatalf("找不到合并按钮")
	}
	if !mergeBtn.Disabled {
		t.Errorf("未评审通过时合并按钮应为 Disabled")
	}

	if err := tt.Click("↻ 重跑"); err != nil {
		t.Fatalf("点击重跑失败: %v", err)
	}
	if !a.confirmRerun || !tt.HasText("确认重跑？输出将清空") {
		t.Fatalf("首次点击重跑应进入确认态，文本: %q", tt.Texts())
	}

	// 用 Tester 虚拟时钟推进过 confirmTTL，验证按钮自动复位（无需真实 sleep）
	tt.Advance(confirmTTL + 50*time.Millisecond)
	if a.confirmRerun {
		t.Errorf("超过 confirmTTL 后 confirmRerun 应自动复位")
	}
	if !tt.HasText("↻ 重跑") {
		t.Errorf("复位后应恢复显示 ↻ 重跑，文本: %q", tt.Texts())
	}
}

// TestViewTerminalFindBar 验证 Cmd+F 打开终端查找栏并可按 Escape 关闭。
func TestViewTerminalFindBar(t *testing.T) {
	a := newTestApp()
	term, err := terminal.New(terminal.Options{
		Conn:  &daemonConn{closed: make(chan struct{})},
		Font:  terminal.Font{Size: 13},
		Theme: parallelTerminalTheme(),
		OnSearch: func(st terminal.SearchStatus) {
			a.onTerminalSearch(st)
		},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer term.Close()
	term.Feed([]byte("alpha line\nbeta needle\ngamma needle\n"))
	a.terms["task-1"] = term

	tt := ui.NewTester(a.view, 1000, 650)
	tt.Key(ui.Cmd, ui.KeyF)
	if !a.termFinding {
		t.Fatalf("Cmd+F 应打开终端查找栏")
	}
	tt.Type("needle")
	if a.termQuery != "needle" {
		t.Fatalf("查找词应为 needle，实际 %q", a.termQuery)
	}
	tt.Key(0, ui.KeyEscape)
	if a.termFinding {
		t.Fatalf("Escape 应关闭查找栏")
	}
}

// TestParseFileDiffState 验证多段合并与二进制/空内容降级。
func TestParseFileDiffState(t *testing.T) {
	multi := strings.Join([]string{
		"diff --git a/a.go b/a.go",
		"--- a/a.go",
		"+++ b/a.go",
		"@@ -1,1 +1,2 @@",
		" package main",
		"+// part 1",
		"diff --git a/a.go b/a.go",
		"--- a/a.go",
		"+++ b/a.go",
		"@@ -2,1 +2,2 @@",
		" // part 1",
		"+// part 2",
	}, "\n")
	st := parseFileDiffState("a.go", multi)
	if st == nil {
		t.Fatalf("多段有效 diff 应成功解析")
	}
	if len(st.Hunks()) < 2 {
		t.Errorf("期望至少 2 个 hunk，得到 %d", len(st.Hunks()))
	}

	bin := "diff --git a/img.png b/img.png\nnew file mode 100644\nBinary files /dev/null and b/img.png differ\n"
	if parseFileDiffState("img.png", bin) != nil {
		t.Errorf("二进制 diff 应返回 nil 以触发降级展示")
	}
	if parseFileDiffState("empty.txt", "") != nil {
		t.Errorf("空 diff 应返回 nil")
	}
}

// TestStatusLabel 覆盖全部状态的中文标签。
func TestStatusLabel(t *testing.T) {
	cases := map[string]string{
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
