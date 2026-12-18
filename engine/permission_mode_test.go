package engine

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseClaudeHookPayloadPermissionMode(t *testing.T) {
	ev := ParseClaudeHookPayload("PreToolUse", []byte(`{"hook_event_name":"PreToolUse","session_id":"s1","permission_mode":"bypassPermissions","tool_name":"Bash"}`))
	if ev.PermissionMode != "bypassPermissions" {
		t.Fatalf("PermissionMode = %q", ev.PermissionMode)
	}
	ev = ParseClaudeHookPayload("Notification", []byte(`{"hook_event_name":"Notification","session_id":"s1"}`))
	if ev.PermissionMode != "" {
		t.Fatalf("没带 permission_mode 的事件不应有值: %q", ev.PermissionMode)
	}
}

func TestClaudePermissionArgs(t *testing.T) {
	cases := map[string][]string{
		"bypassPermissions": {"--dangerously-skip-permissions"},
		"acceptEdits":       {"--permission-mode", "acceptEdits"},
		"default":           nil,
		"plan":              nil, // 计划模式是一次性的，接回对话时不沿用
		"auto":              nil,
		"":                  nil,
	}
	for mode, want := range cases {
		if got := claudePermissionArgs(mode); !reflect.DeepEqual(got, want) {
			t.Errorf("claudePermissionArgs(%q) = %v, want %v", mode, got, want)
		}
	}
	argv, _ := buildResumeInteractiveCommand(Agent{Name: "claude", Bin: "claude"}, "w", "sess-1", "bypassPermissions", "/bin/sh")
	if !strings.Contains(strings.Join(argv, " "), "claude --dangerously-skip-permissions --resume sess-1") {
		t.Fatalf("claude resume argv 没带上权限参数: %v", argv)
	}
	argv, _ = buildResumeInteractiveCommand(Agent{Name: "codex", Bin: "codex"}, "w", "t-1", "bypassPermissions", "/bin/sh")
	if strings.Contains(strings.Join(argv, " "), "dangerously") {
		t.Fatalf("Claude 的权限参数不应加到 codex 上: %v", argv)
	}
}

// 用 --dangerously-skip-permissions 开的 Claude 会话，daemon 重启后接回时仍是这个模式；
// 之后换回默认模式，再接回就不带了。
func TestResumeKeepsClaudePermissionMode(t *testing.T) {
	repo := newGitRepoForSessions(t)
	binDir := t.TempDir()
	fakeClaude := filepath.Join(binDir, "claude")
	writeExecutableScript(t, fakeClaude, "#!/bin/sh\necho \"CLAUDE_ARGS=$*\"\nsleep 30\n")
	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	agents := []Agent{{Name: "shell", Bin: "/bin/sh"}, {Name: "claude", Bin: fakeClaude, KeepShell: true}}

	wm1 := NewWorkspaceManager(orch, agents)
	wm1.SetShimDir(filepath.Join(t.TempDir(), "shims"))
	wm1.SetStatePath(statePath)
	w, err := wm1.Create(CreateWorkspaceRequest{Name: "c", Agent: "claude", Kind: WorkspaceKindLocal, Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := wm1.ApplyHookEvent(HookEvent{
		WorkspaceID: w.ID, TerminalID: MainTerminalID, State: AgentStateWorking, SessionID: "sess-b", Agent: "claude", PermissionMode: "bypassPermissions",
	}); err != nil || !ok {
		t.Fatalf("ApplyHookEvent: ok=%v err=%v", ok, err)
	}
	// 没带 permission_mode 的事件（如 Notification）不清掉已记下的模式。
	if _, err := wm1.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, TerminalID: MainTerminalID, State: AgentStateIdle, SessionID: "sess-b", Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	wm1.CloseAll()

	wm2 := NewWorkspaceManager(orch, agents)
	wm2.SetShimDir(filepath.Join(t.TempDir(), "shims2"))
	wm2.SetStatePath(statePath)
	t.Cleanup(wm2.CloseAll)
	if _, err := wm2.Restore(); err != nil {
		t.Fatal(err)
	}
	rw, err := wm2.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "恢复时带上 --dangerously-skip-permissions", func() bool {
		return strings.Contains(string(rw.PTY().Scrollback()), "CLAUDE_ARGS=--dangerously-skip-permissions --resume sess-b")
	})

	// 主动重启并接回同一个会话，模式也保留。
	if _, err := wm2.RestartWithOptions(w.ID, RestartOptions{Resume: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "重启接回时带上 --dangerously-skip-permissions", func() bool {
		return strings.Contains(string(rw.PTY().Scrollback()), "CLAUDE_ARGS=--dangerously-skip-permissions --resume sess-b")
	})

	// 换回默认模式后，再接回就不带了。
	if _, err := wm2.ApplyHookEvent(HookEvent{
		WorkspaceID: w.ID, TerminalID: MainTerminalID, State: AgentStateWorking, SessionID: "sess-b", Agent: "claude", PermissionMode: "default",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := wm2.RestartWithOptions(w.ID, RestartOptions{Resume: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "换回默认模式后接回不带权限参数", func() bool {
		return strings.Contains(string(rw.PTY().Scrollback()), "CLAUDE_ARGS=--resume sess-b")
	})

	// 接回另一个会话时不沿用旧会话的模式。
	if _, err := wm2.ApplyHookEvent(HookEvent{
		WorkspaceID: w.ID, TerminalID: MainTerminalID, State: AgentStateWorking, SessionID: "sess-b", Agent: "claude", PermissionMode: "bypassPermissions",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := wm2.RestartWithOptions(w.ID, RestartOptions{SessionID: "sess-other"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "接回另一个会话不带旧会话的权限参数", func() bool {
		return strings.Contains(string(rw.PTY().Scrollback()), "CLAUDE_ARGS=--resume sess-other")
	})
}
