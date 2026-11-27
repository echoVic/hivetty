package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

func TestSnapshotLayoutCapturesAndPreservesSavedSessions(t *testing.T) {
	dir := t.TempDir()
	layoutPath := filepath.Join(dir, "layout.json")

	a := newTestWorkbench()
	a.layoutPath = layoutPath
	a.workspaces[0].RepoRoot = "/tmp/demo-repo"
	a.workspaces[1].RepoRoot = "/tmp/demo-repo"
	a.workspaces[1].BaseBranch = "main"
	a.workspaces[1].AgentSessionID = "sess-claude-42"
	a.workspaces[1].ResumeAgent = "claude"
	a.workspaces[1].Terminals[0].AgentSessionID = "sess-claude-42"
	a.workspaces[1].Terminals[0].ResumeAgent = "claude"

	a.workspaceUIs["s-1"] = &workspaceUI{
		root: &paneNode{
			id:  "p1",
			dir: splitHorizontal,
			pct: 55,
			first: &paneNode{
				id:        "p2",
				tabs:      []string{"agent"},
				activeTID: "agent",
			},
			second: &paneNode{
				id:        "p3",
				tabs:      []string{"t-2"},
				activeTID: "t-2",
			},
		},
		focusedPaneID: "p3",
		paneSeq:       3,
	}

	a.saveLayoutIfChanged()
	if _, err := os.Stat(layoutPath); err != nil {
		t.Fatalf("布局快照未写入: %v", err)
	}

	// 重启后 daemon 尚无工作区时，loadLayoutState 应保留 SavedSessions，且再次保存不会清零。
	reloaded := &app{
		layoutPath:     layoutPath,
		termViews:      map[string]*termEntry{},
		workspaceUIs:   map[string]*workspaceUI{},
		collapsedRepos: map[string]bool{},
		disabledAgents: map[string]bool{},
		prMap:          map[string]*client.PRStatus{},
		prCheckedAt:    map[string]time.Time{},
		prChecking:     map[string]bool{},
	}
	reloaded.loadLayoutState()
	if len(reloaded.savedSessions) != 2 {
		t.Fatalf("重载后应保留 2 条 SavedSessions，实际 %d", len(reloaded.savedSessions))
	}
	if reloaded.savedSessions[1].AgentSessionID != "sess-claude-42" {
		t.Fatalf("未保留 AgentSessionID: %+v", reloaded.savedSessions[1])
	}
	if reloaded.savedSessions[0].UI == nil || reloaded.savedSessions[0].UI.Root == nil ||
		reloaded.savedSessions[0].UI.Root.Dir != splitHorizontal {
		t.Fatalf("未保留分屏结构: %+v", reloaded.savedSessions[0].UI)
	}

	// 空工作区状态下触发一次保存，仍须保留 SavedSessions。
	reloaded.lastLayoutJSON = ""
	reloaded.saveLayoutIfChanged()

	third := &app{
		layoutPath:     layoutPath,
		termViews:      map[string]*termEntry{},
		workspaceUIs:   map[string]*workspaceUI{},
		collapsedRepos: map[string]bool{},
		disabledAgents: map[string]bool{},
		prMap:          map[string]*client.PRStatus{},
		prCheckedAt:    map[string]time.Time{},
		prChecking:     map[string]bool{},
	}
	third.loadLayoutState()
	if len(third.savedSessions) != 2 {
		t.Fatalf("空工作区重写布局后不应丢失 SavedSessions，实际 %d", len(third.savedSessions))
	}
}

func TestRemapPaneTIDs(t *testing.T) {
	src := &persistedPane{
		ID:  "p1",
		Dir: splitVertical,
		Pct: 50,
		First: &persistedPane{
			ID:        "p2",
			Tabs:      []string{"agent", "t-2"},
			ActiveTID: "agent",
		},
		Second: &persistedPane{
			ID:        "p3",
			Tabs:      []string{"t-3", "unmapped"},
			ActiveTID: "t-3",
		},
	}

	got := remapPaneTIDs(src, map[string]string{
		"agent": "new-agent",
		"t-2":   "new-t2",
		"t-3":   "new-t3",
	})

	if got.First.ActiveTID != "new-agent" {
		t.Fatalf("First.ActiveTID 映射错误: %q", got.First.ActiveTID)
	}
	if len(got.First.Tabs) != 2 || got.First.Tabs[0] != "new-agent" || got.First.Tabs[1] != "new-t2" {
		t.Fatalf("First.Tabs 映射错误: %+v", got.First.Tabs)
	}
	if got.Second.ActiveTID != "new-t3" || got.Second.Tabs[1] != "unmapped" {
		t.Fatalf("Second 映射错误: %+v", got.Second)
	}
}

func TestEmptyStateSessionRestoreButton(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces = nil
	a.selID = ""
	a.savedSessions = []persistedSessionWorkspace{
		{ID: "s-1", Name: "repo-a", Dir: "/tmp/repo-a", Kind: "local", Agent: "shell"},
		{ID: "s-2", Name: "wt-b", Dir: "/tmp/wt-b", Kind: "worktree", Agent: "claude", AgentSessionID: "sess-1"},
	}

	tt := ui.NewTester(a.view, 1100, 700)
	if !tt.HasText("↺ 恢复上次会话 (2 个工作区)") {
		t.Fatalf("空工作区状态应展示一键恢复会话按钮，文本: %q", tt.Texts())
	}
}
