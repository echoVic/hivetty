package main

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
)

// saveShot 把界面存成图片，只在设了 HIVETTY_UI_SHOTS 目录时存，供人眼检查。
func saveShot(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("HIVETTY_UI_SHOTS")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func needsYouWorkbench() *app {
	a := newTestWorkbench()
	term := func(id, state, detail, subject string) client.WorkspaceTerminal {
		return client.WorkspaceTerminal{ID: id, Role: "agent", Title: "claude", Alive: true, AgentState: state,
			StateReason: client.StateReason{Source: "hook", Detail: detail, Subject: subject}}
	}
	a.workspaces = append(a.workspaces,
		client.Workspace{ID: "w-err", Name: "升级依赖", Kind: "worktree", RepoRoot: "/r/shop", Dir: "/r/shop-1", Agent: "claude", Alive: true, AgentState: "error",
			Terminals: []client.WorkspaceTerminal{term("agent", "error", "setup 第 1 条没有成功 (code=1)，Agent 没有启动", "")}},
		client.Workspace{ID: "w-ask", Name: "修复支付回调", Kind: "worktree", RepoRoot: "/r/pay", Dir: "/r/pay-1", Agent: "claude", Alive: true, AgentState: "blocked",
			Terminals: []client.WorkspaceTerminal{term("agent", "idle", "等待输入", ""), term("t2", "blocked", "等待权限确认: Bash", "rm -rf dist && pnpm build")}},
	)
	return a
}

func TestNeedsYouListsWaitingTerminalsAndJumps(t *testing.T) {
	a := needsYouWorkbench()
	items := a.needsYou()
	if len(items) != 2 || items[0].wid != "w-ask" || items[0].tid != "t2" || !items[1].failed {
		t.Fatalf("等确认的应排在出错的前面: %+v", items)
	}
	// 分组折叠起来也看得到。
	a.sidebarGrouped = true
	a.collapsedRepos = map[string]bool{}
	for _, g := range groupWorkspacesByRepo(a.workspaces) {
		a.collapsedRepos[g.key] = true
	}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "w-ask", "agent", "ready\n")
	attachFakeTerm(t, a, "w-ask", "t2", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	for _, want := range []string{"等你处理", "修复支付回调", "等待权限确认: Bash", "rm -rf dist && pnpm build", "升级依赖"} {
		if !tt.HasText(want) {
			t.Fatalf("侧栏没有 %q: %q", want, tt.Texts())
		}
	}
	saveShot(t, tt, "needs-you")
	if err := tt.Click("修复支付回调：等待权限确认: Bash"); err != nil {
		t.Fatal(err)
	}
	if a.selID != "w-ask" || a.workspaceViewState(a.findWorkspace("w-ask")).activeTID() != "t2" {
		t.Fatalf("应跳到等确认的那个终端: %q %q", a.selID, a.workspaceViewState(a.findWorkspace("w-ask")).activeTID())
	}

	// 处理完就消失，不占地方。
	a.update(func() {
		for i := range a.workspaces {
			for j := range a.workspaces[i].Terminals {
				a.workspaces[i].Terminals[j].AgentState = "idle"
			}
		}
	})
	tt.Frame()
	if tt.HasText("等你处理") {
		t.Fatal("没有要处理的时不该显示")
	}
}

func TestNeedsYouInEnglish(t *testing.T) {
	useEnglish(t)
	a := needsYouWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	if !tt.HasText("Needs you") || !tt.HasText("waiting for permission: Bash") {
		t.Fatalf("%q", strings.Join(tt.Texts(), " | "))
	}
	saveShot(t, tt, "needs-you-en")
}
