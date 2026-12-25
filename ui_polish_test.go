package main

import (
	"fmt"
	"image"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// splitWorkbench 是左右分屏的工作台：左边一个 agent，右上角的窗格里放 titles 这些标签页，
// 标题栏上 PR、开发服务器、端口几个按钮都在。
func splitWorkbench(sidebar float32, titles ...string) *app {
	a := newTestWorkbench()
	a.leftSize = sidebar
	ws := &a.workspaces[0]
	ws.Ports = []int{5173}
	ws.Terminals = ws.Terminals[:1]
	for i, title := range titles {
		ws.Terminals = append(ws.Terminals, client.WorkspaceTerminal{ID: fmt.Sprintf("t-%d", i+2), Role: "shell", Title: title, Alive: true})
	}
	a.prMap = map[string]*client.PRStatus{ws.ID: {Number: 42, URL: "https://github.com/example/shop/pull/42", State: "OPEN"}}
	su := a.workspaceViewState(a.findWorkspace(ws.ID))
	su.splitLeaf(su.focusedPaneID, splitHorizontal, "t-2")
	su.findLeafByTID("agent").tabs = []string{"agent"}
	right := su.findLeafByTID("t-2")
	right.tabs = nil
	for _, tm := range ws.Terminals[1:] {
		right.tabs = append(right.tabs, tm.ID)
	}
	right.activeTID = right.tabs[len(right.tabs)-1]
	return a
}

func mustFind(t *testing.T, tt *ui.Tester, name string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(name)
	if !ok {
		t.Fatalf("%q missing from %q", name, tt.Texts())
	}
	return r
}

func TestPaneBarFitsNarrowPanes(t *testing.T) {
	useEnglish(t)
	for _, tc := range []struct {
		name            string
		window, sidebar float32
		tabs            []string
	}{
		{"roomy", 1500, 240, []string{"build"}},
		{"two tabs", 1100, 270, []string{"build", "integration tests"}},
		{"smallest window", 880, 270, []string{"build", "integration tests"}},
		{"smallest window, widest sidebar", 880, sidebarMaxWidth, []string{"build", "integration tests"}},
		{"many tabs", 1100, 270, []string{"build", "integration tests", "database console", "storybook", "typecheck", "log viewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := splitWorkbench(tc.sidebar, tc.tabs...)
			tt := ui.NewTester(a.view, tc.window, 700)
			tt.Frame()
			tt.Frame()

			pane := tc.sidebar + (tc.window-tc.sidebar)/2
			diff := mustFind(t, tt, "Diff")
			if diff.X < pane || diff.X+diff.W > tc.window {
				t.Errorf("Diff button at %.0f..%.0f, want inside the pane %.0f..%.0f", diff.X, diff.X+diff.W, pane, tc.window)
			}
			// 正在看的标签页要整个看得见，包括右边的「×」，不能伸到「＋」底下。
			var add float32
			for _, el := range tt.AccessAll() {
				if el.Name == "New terminal tab" {
					add = max(add, el.Bounds.X)
				}
			}
			title := tc.tabs[len(tc.tabs)-1]
			active, closeTab := mustFind(t, tt, title), mustFind(t, tt, "Close terminal "+title)
			if active.X < pane || active.X+active.W > add || closeTab.X+closeTab.W > active.X+active.W {
				t.Errorf("active tab at %.0f..%.0f (close button to %.0f), want whole between %.0f and %.0f",
					active.X, active.X+active.W, closeTab.X+closeTab.W, pane, add)
			}
			if err := tt.Click("Diff"); err != nil {
				t.Fatal(err)
			}
			if !a.isDiffTabActive("s-1") {
				t.Error("clicking Diff did not open the diff")
			}
		})
	}
}

// 窄窗格里收起来的分屏按钮，在「＋」的右键菜单里还能找到。
func TestPaneBarMenuSplitsPane(t *testing.T) {
	useEnglish(t)
	a := splitWorkbench(270, "build", "integration tests")
	tt := ui.NewTester(a.view, 880, 700)
	tt.SetSystemMenus(true)
	tt.Frame()
	if err := tt.RightClick("New terminal tab"); err != nil {
		t.Fatal(err)
	}
	menu := fmt.Sprint(tt.Menu())
	for _, item := range []string{tr("左右分屏 ⌘D"), tr("上下分屏 ⇧⌘D")} {
		if err := tt.ChooseMenuItem(item); err != nil {
			t.Fatalf("%q missing from the menu %s", item, menu)
		}
		if err := tt.RightClick("New terminal tab"); err != nil {
			t.Fatal(err)
		}
	}
}

// inkLeft 是 r 这一条里最左边有字的位置（点）。
func inkLeft(t *testing.T, img image.Image, scale float32, r ui.Rect) float32 {
	t.Helper()
	x0, x1 := int(r.X*scale), int((r.X+r.W)*scale)
	y0, y1 := int(r.Y*scale), int((r.Y+r.H)*scale)
	br, bg, bb, _ := img.At(x0, y0).RGBA()
	far := func(a, b uint32) bool { return max(a, b)-min(a, b) > 0x3000 }
	for x := x0; x < x1; x++ {
		for y := y0; y < y1; y++ {
			if cr, cg, cb, _ := img.At(x, y).RGBA(); far(cr, br) || far(cg, bg) || far(cb, bb) {
				return float32(x) / scale
			}
		}
	}
	t.Fatalf("nothing drawn in %+v", r)
	return 0
}

func TestSidebarTitleLinesUpWithItsCard(t *testing.T) {
	useEnglish(t)
	a := newTestWorkbench()
	a.workspaces[0].Name = "main"
	a.workspaces[0].Branch = "main"
	a.workspaces[0].Dir = "/tmp/elsewhere"
	a.workspaces[0].Ports = []int{4321}
	tt := ui.NewTester(a.view, 1100, 700)
	const scale = 2
	tt.SetScale(scale)
	tt.Frame()

	status := mustFind(t, tt, "● Idle")
	branch := ui.Rect{X: status.X - 3, Y: status.Y + status.H + 4, W: 100, H: 13}
	title := ui.Rect{X: status.X - 3, Y: status.Y - 20, W: 100, H: 14}
	img := tt.Image()
	got, want := inkLeft(t, img, scale, title), inkLeft(t, img, scale, branch)
	if d := got - want; d < -1.5 || d > 1.5 {
		t.Errorf("title starts at %.1f, the line below at %.1f", got, want)
	}
	// 端口是按钮，左右各有 4 点内边距给悬停底色用。
	if port := mustFind(t, tt, ":4321"); port.X+4 != status.X {
		t.Errorf("port text starts at %.1f, the lines above at %.1f", port.X+4, status.X)
	}
}

func TestEnglishCountsAgree(t *testing.T) {
	useEnglish(t)
	for _, tc := range []struct {
		format    string
		rest      []any
		one, many string
	}{
		{"%d 条批注待回传", nil, "1 comment to send back", "2 comments to send back"},
		{"已回传 %d 条批注到终端", nil, "Sent 1 comment back to the terminal", "Sent 2 comments back to the terminal"},
		{"%d 文件", nil, "1 file", "2 files"},
		{"%d 文件 · +%d −%d", []any{3, 1}, "1 file · +3 −1", "2 files · +3 −1"},
		{"%d 个文件改动 (+%d −%d) · 点击打开 Diff 评审", []any{3, 1}, "1 file changed (+3 −1) · click to open diff review", "2 files changed (+3 −1) · click to open diff review"},
		{"变更概览：%d 个文件 (+%d −%d)", []any{3, 1}, "Changes: 1 file (+3 −1)", "Changes: 2 files (+3 −1)"},
		{"↺ 恢复上次会话 (%d 个工作区)", nil, "↺ Restore last session (1 workspace)", "↺ Restore last session (2 workspaces)"},
		{"已恢复 %d 个工作区会话", nil, "Restored 1 workspace session", "Restored 2 workspace sessions"},
		{"已检查 %d 个 CLI 的更新", nil, "Checked 1 CLI for updates", "Checked 2 CLIs for updates"},
		{"已检查 %d 个 CLI，%d 个暂时无法检查", []any{1}, "Checked 1 CLI, 1 temporarily unavailable", "Checked 2 CLIs, 1 temporarily unavailable"},
		{"用手机相机扫码，约 %d 分钟内有效，只能用一次。", nil, "Scan with your phone's camera. Valid for about 1 minute, one use only.", "Scan with your phone's camera. Valid for about 2 minutes, one use only."},
	} {
		if got := trf(tc.format, append([]any{1}, tc.rest...)...); got != tc.one {
			t.Errorf("one: %q, want %q", got, tc.one)
		}
		if got := trf(tc.format, append([]any{2}, tc.rest...)...); got != tc.many {
			t.Errorf("many: %q, want %q", got, tc.many)
		}
	}
	if got, want := trf("Diff 评审 · %s · %d 文件 (+%d −%d)", "feat/2", 1, 3, 1), "Diff review · feat/2 · 1 file (+3 −1)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := trf("%d 文件", 21), "21 files"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSendBackBarCountsOneComment(t *testing.T) {
	useEnglish(t)
	a := newTestWorkbench()
	a.comments["s-1"] = []*diffComment{{File: "a.go", FileLine: 1, Body: "why?"}}
	tt := ui.NewTester(func() { a.sendBackBar("s-1") }, 600, 120)
	tt.Frame()
	if !tt.HasText("1 comment to send back") {
		t.Fatalf("got %q", tt.Texts())
	}
}

// 标签页放不下要滚动时，切到哪个，哪个就滚到眼前。
func TestPaneBarShowsTheTabSwitchedTo(t *testing.T) {
	useEnglish(t)
	a := splitWorkbench(270, "build", "integration tests", "database console", "storybook", "typecheck", "log viewer")
	tt := ui.NewTester(a.view, 1100, 700)
	pane := float32(270 + (1100-270)/2)
	visible := func(title string) bool {
		tt.Frame()
		tt.Frame()
		r := mustFind(t, tt, title)
		return r.X >= pane && r.X+r.W <= mustFind(t, tt, "Start dev server").X
	}
	if visible("build") || !visible("log viewer") {
		t.Fatal("want the last tab in view and the first one scrolled away")
	}
	su := a.workspaceUIs["s-1"]
	su.findLeafByTID("t-2").activeTID = "t-2"
	a.update(func() {})
	if !visible("build") {
		t.Errorf("switched to the first tab, still at %+v", mustFind(t, tt, "build"))
	}
}

// 标签页右边的空白处要能拖动窗口，也要能接住从别的窗格拖来的标签页。
func TestPaneBarBlankAreaDragsAndTakesTabs(t *testing.T) {
	useEnglish(t)
	a := splitWorkbench(270, "build", "integration tests")
	tt := ui.NewTester(a.view, 1500, 700)
	tt.Frame()
	tt.Frame()
	blank := ui.Point{X: 700, Y: 19} // 左边窗格里，「＋」和分屏按钮之间
	if !tt.DragRegionAt(blank) {
		t.Error("the blank part of the title bar does not drag the window")
	}
	tab := mustFind(t, tt, "build")
	tt.Drag(ui.Point{X: tab.X + 20, Y: tab.Y + tab.H/2}, blank)
	su := a.workspaceUIs["s-1"]
	if got, want := su.findLeafByTID("t-2"), su.findLeafByTID("agent"); got != want {
		t.Errorf("tab stayed in pane %q, want it moved to %q", got.id, want.id)
	}
}
