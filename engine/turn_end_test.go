package engine

import (
	"testing"
	"time"
)

func TestHookPayloadsMarkTurnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		ev   HookEvent
		want bool
	}{
		"Claude Stop":         {ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Stop","last_assistant_message":"好了"}`)), true},
		"Claude SubagentStop": {ParseClaudeHookPayload("", []byte(`{"hook_event_name":"SubagentStop"}`)), false},
		"Claude PreToolUse":   {ParseClaudeHookPayload("", []byte(`{"hook_event_name":"PreToolUse","tool_name":"Read"}`)), false},
		"Codex 答完":            {ParseCodexHookPayload(`{"type":"agent-turn-complete","last-assistant-message":"好了"}`, nil), true},
		"Codex 等审批":           {ParseCodexHookPayload(`{"type":"approval-requested"}`, nil), false},
	} {
		if c.ev.TurnEnd != c.want {
			t.Errorf("%s: TurnEnd=%v，应为 %v", name, c.ev.TurnEnd, c.want)
		}
	}
}

// 每个终端各记各的最后一轮，升级 daemon 后还在。
func TestTurnsAreRecordedPerTerminal(t *testing.T) {
	m, w := epochWorkspace(t)
	tab, err := m.AddTerminal(w.ID, "shell", "tab", []string{"cat"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for tid, msg := range map[string]string{MainTerminalID: "主终端答完", tab.ID: "标签页答完"} {
		if _, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, TerminalID: tid, State: AgentStateDone, TurnEnd: true, FullMessage: msg}); err != nil {
			t.Fatal(err)
		}
	}
	report(t, m, w, tab.ID, 0, AgentStateWorking, "只是状态，不算答完")

	h, err := m.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	h = crossExec(t, h)
	m2 := newWorkspaceTestManager(t, w.Dir, epochAgent)
	if _, adopted, err := m2.RestoreHandoff(h); err != nil || adopted != 2 {
		t.Fatalf("接回 %d 个终端，err=%v", adopted, err)
	}
	w2, err := m2.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for tid, want := range map[string]string{MainTerminalID: "主终端答完", tab.ID: "标签页答完"} {
		term, err := w2.Terminal(tid)
		if err != nil {
			t.Fatal(err)
		}
		if reply, ok := w2.turnSince(term, start); !ok || reply != want {
			t.Errorf("%s: 最后一轮是 %q (%v)，应为 %q", tid, reply, ok, want)
		}
		if _, ok := w2.turnSince(term, time.Now()); ok {
			t.Errorf("%s: 以前答完的不该算成新的", tid)
		}
	}
}
