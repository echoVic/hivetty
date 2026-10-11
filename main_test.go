package main

import (
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"agentor/client"
)

// The view runs without a window in tests, which click and type as a user
// would. 这里不启动真实终端（需要 GUI 环境），只验证视图在
// 最小状态下能正确渲染任务列表、状态与评审徽标；view 对缺失的终端有守卫。
func TestView(t *testing.T) {
	a := &app{
		cli:   client.New("127.0.0.1:18080"),
		connOK: true,
		mode:  "term",
		tasks: []client.Task{
			{ID: "task-1", Name: "修复登录 Bug", Branch: "feat/task-1", Dir: "wt-task-1", Status: "done", ExitCode: 0,
				Review: client.Review{Verdict: "approved", Note: "LGTM"}},
			{ID: "task-2", Name: "新增支付回调", Branch: "feat/task-2", Dir: "wt-task-2", Status: "running", ExitCode: -1},
		},
		selID: "task-1",
		terms: map[string]*terminal.Terminal{},
		msg:   "已连接",
	}

	tt := ui.NewTester(a.view, 900, 600)

	if !tt.HasText("agentor") {
		t.Errorf("缺少标题 agentor，文本: %q", tt.Texts())
	}
	for _, name := range []string{"修复登录 Bug", "新增支付回调"} {
		if !tt.HasText(name) {
			t.Errorf("任务列表缺少 %s，文本: %q", name, tt.Texts())
		}
	}
	for _, label := range []string{"✔ 已完成", "▶ 运行中"} {
		if !tt.HasText(label) {
			t.Errorf("缺少状态标签 %s，文本: %q", label, tt.Texts())
		}
	}
	for _, branch := range []string{"feat/task-1", "feat/task-2"} {
		if !tt.HasText(branch) {
			t.Errorf("缺少分支 %s，文本: %q", branch, tt.Texts())
		}
	}
	if !tt.HasText("✔ 已通过") {
		t.Errorf("缺少评审徽标，文本: %q", tt.Texts())
	}
}

// TestStatusLabel 覆盖全部状态的中文标签。
func TestStatusLabel(t *testing.T) {
	cases := map[string]string{
		"pending": "○ 待启动",
		"running": "▶ 运行中",
		"done":    "✔ 已完成",
		"failed":  "✘ 失败",
	}
	for in, want := range cases {
		if got := statusLabel(in); got != want {
			t.Errorf("statusLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
