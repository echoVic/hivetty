package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

func TestAgentSettingsModalScanToggleAndCollapse(t *testing.T) {
	a := newTestWorkbench()
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	a.agents = []client.Agent{
		{Name: "shell", Bin: "/bin/zsh", Available: true},
		{Name: "claude", Bin: "claude", Available: true},
		{Name: "codex", Bin: "codex", Available: true},
		{Name: "gemini", Bin: "gemini", Available: true},
	}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	a.openAgentSettingsModal()
	tt := ui.NewTester(a.view, 1240, 760)

	for _, want := range []string{"Claude Code", "Codex", "Gemini CLI", "OpenCode", "Copilot CLI", "Kimi Code", "一键安装"} {
		if !tt.HasText(want) {
			t.Fatalf("Agent 接入面板缺少 %q，实际文本: %q", want, tt.Texts())
		}
	}

	// 关闭 Gemini CLI 后应从可见新建菜单列表中移除，并持久化到 layout.json
	tt.Click("接入 Gemini CLI")
	if a.isAgentEnabled("gemini") {
		t.Fatal("点击开关后应禁用 gemini")
	}
	for _, ag := range a.visibleSelectableAgents() {
		if ag.Name == "gemini" {
			t.Fatalf("禁用后不应再出现在 visibleSelectableAgents: %+v", a.visibleSelectableAgents())
		}
	}
	raw, err := os.ReadFile(a.layoutPath)
	if err != nil {
		t.Fatalf("读取持久化布局失败: %v", err)
	}
	if !strings.Contains(string(raw), `"disabled_agents":["gemini"]`) {
		t.Fatalf("禁用 agent 未写入布局文件: %s", raw)
	}

	// 重新打开并重新启用 gemini
	tt.Click("接入 Gemini CLI")
	if !a.isAgentEnabled("gemini") {
		t.Fatal("再次点击开关后应恢复启用 gemini")
	}

	// 收起未安装列表后，未安装的 Kimi Code 不再渲染
	tt.Click("收起 ▴")
	if tt.HasText("Kimi Code") {
		t.Fatalf("收起未安装折叠区后不应再展示 Kimi Code")
	}
	tt.Click("展开 ▾")
	if !tt.HasText("Kimi Code") {
		t.Fatalf("重新展开后应展示 Kimi Code")
	}
}

func TestAgentSettingsShowsAvailableUpdates(t *testing.T) {
	a := newTestWorkbench()
	a.agents = []client.Agent{
		{Name: "claude", Available: true},
		{Name: "codex", Available: true},
	}
	a.openAgentSettingsModal()
	tt := ui.NewTester(a.view, 1240, 760)
	if !tt.HasText("检查更新") {
		t.Fatal("update check action missing")
	}
	a.agentUpdates = map[string]engine.AgentUpdate{
		"claude": {Latest: "2.0.0", Available: true, Command: "claude update"},
		"codex":  {Latest: "1.2.0", Available: true},
	}
	a.publish()
	tt.Frame()
	for _, text := range []string{"可更新至 2.0.0", "可更新至 1.2.0", "升级", "升级说明"} {
		if !tt.HasText(text) {
			t.Fatalf("update information %q missing", text)
		}
	}
	if err := tt.Click("升级"); err != nil {
		t.Fatal(err)
	}
	if a.fontOpen {
		t.Fatal("update action did not hand off to the terminal workflow")
	}
}

func TestCommandPaletteAndSidebarGearOpenAgentSettings(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	tt := ui.NewTester(a.view, 1240, 760)
	tt.Click("设置与 Agent 接入")
	if !a.fontOpen || a.settingsTab != 1 {
		t.Fatalf("点击侧栏设置图标应打开 Agent 接入面板，fontOpen=%v tab=%d", a.fontOpen, a.settingsTab)
	}
	tt.Key(0, ui.KeyEscape)
	if a.fontOpen {
		t.Fatal("Esc 应关闭设置弹窗")
	}

	items := a.paletteItems("Agent 接入")
	var found *paletteItem
	for i := range items {
		if items[i].id == "cmd-agent-settings" {
			found = &items[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("命令面板缺少 Agent 接入设置入口: %+v", items)
	}
	found.run()
	a.publish()
	tt.Frame()
	if !a.fontOpen || a.settingsTab != 1 {
		t.Fatalf("命令面板应打开 Agent 接入设置页，fontOpen=%v tab=%d", a.fontOpen, a.settingsTab)
	}
}
