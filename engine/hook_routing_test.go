package engine

import "testing"

// 关掉的标签页晚到的上报不能算到主终端头上，否则「续接对话」会接到别的对话。
func TestHooksFromClosedTerminalAreDropped(t *testing.T) {
	m, w := epochWorkspace(t)
	if !report(t, m, w, MainTerminalID, 0, AgentStateIdle, "主终端") {
		t.Fatal("主终端的上报应该收下")
	}
	tab, err := m.AddTerminal(w.ID, "shell", "tab", []string{"cat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CloseTerminal(w.ID, tab.ID); err != nil {
		t.Fatal(err)
	}
	ok, err := m.ApplyHookEvent(HookEvent{
		WorkspaceID: w.ID, TerminalID: tab.ID, Agent: "claude", State: AgentStateBlocked, SessionID: "sess-tab", FullMessage: "标签页",
	})
	if err != nil || ok {
		t.Fatalf("关掉的终端的上报应该丢弃: ok=%v err=%v", ok, err)
	}
	if sid := w.main().AgentSessionID; sid != "" {
		t.Errorf("主终端的会话被换成了 %q", sid)
	}
	if msg, _ := w.AgentReply(); msg != "主终端" {
		t.Errorf("主终端的最后一条回复变成了 %q", msg)
	}
}

// Codex 开新会话时另起一个线程给它取标题，那个线程答完也会触发 notify。
func TestCodexTitleTurnIsIgnored(t *testing.T) {
	title := `{"type":"agent-turn-complete","thread-id":"thread-title","input-messages":["Generate a concise, single-line task title for the following request."],"last-assistant-message":"{\"title\":\"Review the patch\"}"}`
	if ev := ParseCodexHookPayload(title, nil); ev.State != "" || ev.SessionID != "" || ev.Notify || ev.FullMessage != "" {
		t.Errorf("取标题的那一轮应该忽略: %+v", ev)
	}
	for name, raw := range map[string]string{
		"用户要一个标题":  `{"type":"agent-turn-complete","thread-id":"t1","input-messages":["给这篇文章起个 title，用 JSON 回答"],"last-assistant-message":"{\"title\":\"春天\",\"alt\":\"夏天\"}"}`,
		"普通回复":     `{"type":"agent-turn-complete","thread-id":"t1","input-messages":["Fix the task title bug"],"last-assistant-message":"Done"}`,
		"没带输入的旧版本": `{"type":"agent-turn-complete","thread-id":"t1","last-assistant-message":"{\"title\":\"x\"}"}`,
	} {
		if ev := ParseCodexHookPayload(raw, nil); ev.State != AgentStateDone || ev.SessionID != "t1" {
			t.Errorf("%s: 不该忽略: %+v", name, ev)
		}
	}
}
