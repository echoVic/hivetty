package main

import (
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// 按住 ⌘ 在终端上滚动不应改字号：触控板滑一下就是好几级，
// 用户放大字体后稍一滚动就被缩回最小。字号只由快捷键、菜单和设置里的按钮调。
func TestCmdScrollDoesNotChangeFontSize(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "zoom\n")
	a.termFontSize = 15
	tt := ui.NewTester(a.view, 1100, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	if info, ok := tt.AccessNamed("Terminal"); !ok || !info.Focused {
		t.Fatalf("终端应获得键盘焦点: %+v", info)
	}

	// 终端组件把「按住 ⌘ 滚动」换算成缩放交给应用（触控板每 40 像素一级）。
	for _, z := range []terminal.Zoom{{Steps: -1}, {Steps: -4}, {Steps: 2}, {Reset: true}} {
		if !a.onTerminalZoom(z) {
			t.Fatalf("应告诉终端组件这次缩放已处理，否则它会自己改字号: %+v", z)
		}
	}
	if got := a.currentTermFontSize(); got != 15 {
		t.Fatalf("滚动缩放后字号 = %v，应保持 15", got)
	}

	// ⌘= / ⌘- / ⌘0 走菜单项（测试环境没有原生菜单，菜单调的 applyTermZoom 另有测试）；
	// 带 Shift 的 ⌘+ 菜单表达不了，由窗口快捷键处理。
	tt.Key(ui.Cmd|ui.Shift, ui.KeyEqual)
	if got := a.currentTermFontSize(); got != 16 {
		t.Fatalf("按 ⌘+ 后字号 = %v, want 16", got)
	}
}
