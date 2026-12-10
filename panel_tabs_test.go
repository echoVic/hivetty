package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestUnifiedPanelTabsSplitBesideDragAndPersistence(t *testing.T) {
	dir := t.TempDir()
	layoutPath := filepath.Join(dir, "layout.json")
	mdPath := filepath.Join(dir, "NOTES.md")
	if err := os.WriteFile(mdPath, []byte("# 统一 Panel Tab\n\n测试正文\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. 单窗格下打开 Diff 应自动向右侧分屏，不遮挡主 Agent 终端；关闭后自动合并回单屏
	a := newTestWorkbench()
	a.layoutPath = layoutPath
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	su := a.workspaceViewState(&a.workspaces[0])
	if su.isSplit() {
		t.Fatalf("初始应为单窗格")
	}

	tt := ui.NewTester(a.view, 1280, 760)
	a.openDiffTab("s-1")
	a.publish()
	tt.Frame()
	if !su.isSplit() || len(su.leaves()) != 2 {
		t.Fatalf("单窗格打开 Diff 应自动拆出左右两栏分屏，leaves=%d", len(su.leaves()))
	}
	if su.findLeafByTID("agent") == nil || su.findLeafByTID(diffPanelTabID) == nil ||
		su.findLeafByTID("agent").id == su.findLeafByTID(diffPanelTabID).id {
		t.Fatalf("agent 应在左窗格、Diff 应在右窗格，实际 agent=%v diff=%v",
			su.findLeafByTID("agent"), su.findLeafByTID(diffPanelTabID))
	}

	tt.Key(ui.Cmd, ui.KeyW)
	if su.isSplit() || a.hasDiffTab("s-1") {
		t.Fatalf("关闭右侧唯一的 Diff Tab 后应自动收拢回单窗格")
	}

	// 2. 已有两栏分屏且聚焦主 Agent 时，打开 Diff / Web / 文件 Tab 应落入右侧非 Agent 窗格
	attachFakeTerm(t, a, "s-1", "t-2", "build\n")
	p2ID := su.splitLeaf(su.focusedPaneID, splitHorizontal, "t-2")
	if p2ID == "" || len(su.leaves()) != 2 {
		t.Fatalf("期望拆出 2 个分屏，实际 leaves=%d", len(su.leaves()))
	}
	p1ID := su.leaves()[0].id
	su.focusedPaneID = p1ID // 聚焦主 Agent 窗格

	a.openDiffTab("s-1")
	a.openNewWebTab("http://127.0.0.1:3000")
	a.openNewWebTab("https://gitlab.example.com/team/service/merge_requests/742")
	a.openFilePreview(mdPath, 0)
	a.publish()
	tt.Frame()

	if len(a.panelTabs["s-1"]) != 4 {
		t.Fatalf("期望共存 4 个 Panel Tab，实际 %d", len(a.panelTabs["s-1"]))
	}
	if su.findLeafByTID(diffPanelTabID).id != p2ID {
		t.Fatalf("聚焦主 Agent 时打开的 Diff 应落入右侧窗格 p2，实际在 %s", su.findLeafByTID(diffPanelTabID).id)
	}
	if slices.Contains(su.findLeaf(p1ID).tabs, diffPanelTabID) {
		t.Fatalf("左侧主 Agent 窗格不应被 Diff 覆盖: %v", su.findLeaf(p1ID).tabs)
	}
	if !tt.HasText("Diff") || !tt.HasText(":3000") || !tt.HasText("MR !742") || !tt.HasText("NOTES.md") {
		t.Fatalf("标签栏应同时呈现所有 Panel Tab，当前文本: %q", tt.Texts())
	}

	// 把 Diff Tab 拖入左侧窗格
	if !su.moveTabToPane(p2ID, diffPanelTabID, p1ID, -1) {
		t.Fatalf("Diff Tab 应支持跨窗格拖拽移动")
	}
	a.publish()
	tt.Frame()
	if !slices.Contains(su.findLeaf(p1ID).tabs, diffPanelTabID) {
		t.Fatalf("拖拽后 p1 应包含 Diff Tab: %v", su.findLeaf(p1ID).tabs)
	}

	// 切到 Markdown Tab 并用 ⌘W 关闭，不应误杀任何终端 Tab
	var mdTab *panelTab
	for _, pt := range a.panelTabs["s-1"] {
		if pt.Kind == panelTabFile {
			mdTab = pt
			break
		}
	}
	if mdTab == nil {
		t.Fatalf("未找到 Markdown Tab")
	}
	a.attachPanelTab("s-1", mdTab)
	a.publish()
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyW)
	if a.panelTab("s-1", mdTab.ID) != nil {
		t.Fatalf("⌘W 应关闭 Markdown Panel Tab")
	}
	if su.findLeafByTID("agent") == nil || su.findLeafByTID("t-2") == nil {
		t.Fatalf("关闭 Panel Tab 不应误关终端")
	}

	// 持久化与恢复应完整保留剩下的 Panel Tab 与分屏归属
	a.saveLayoutIfChanged()
	b := newTestWorkbench()
	b.layoutPath = layoutPath
	b.loadLayoutState()
	b.reconcileLoadedLayout(b.workspaces)

	if len(b.panelTabs["s-1"]) != 3 {
		t.Fatalf("重载后应恢复 3 个 Panel Tab，实际 %d: %+v", len(b.panelTabs["s-1"]), b.panelTabs["s-1"])
	}
	bsu := b.workspaceViewState(&b.workspaces[0])
	if !bsu.isSplit() || bsu.findLeafByTID(diffPanelTabID) == nil {
		t.Fatalf("重载后应恢复分屏与 Diff Tab 所在窗格")
	}
}
