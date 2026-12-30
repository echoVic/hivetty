package engine

import (
	"fmt"
	"strings"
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

// Codex 报的每一轮都带着是哪个会话、收到了什么话，子 agent 的那些靠这个认出来。
func TestCodexTurnSaysWhatItAnswers(t *testing.T) {
	ev := ParseCodexHookPayload(`{"type":"agent-turn-complete","thread-id":"t1","input-messages":["先看 a.go","再改 b.go"],"last-assistant-message":"好了"}`, nil)
	if ev.TurnInput != "先看 a.go\n再改 b.go" || ev.SessionID != "t1" || !ev.TurnEnd {
		t.Errorf("%+v", ev)
	}
	long := ParseCodexHookPayload(`{"type":"agent-turn-complete","input-messages":["`+strings.Repeat("长", maxHookFullMessage)+`"]}`, nil)
	if n := len(long.TurnInput); n == 0 || n > maxHookFullMessage+len("…") {
		t.Errorf("太长的要裁掉: %d 字节", n)
	}
	for name, ev := range map[string]HookEvent{
		"没带输入的旧版本": ParseCodexHookPayload(`{"type":"agent-turn-complete","last-assistant-message":"好了"}`, nil),
		"Claude":   ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Stop","last_assistant_message":"好了"}`)),
	} {
		if ev.TurnInput != "" || !ev.TurnEnd {
			t.Errorf("%s: %+v", name, ev)
		}
	}
}

// 终端里答完的几轮里，只认回答我们那条消息的。
func TestTurnSinceFindsOurAnswer(t *testing.T) {
	const head, thread = "[hivetty 审查意见] Codex 审查了你的改动", "main"
	at := func(n int) time.Time { return time.Unix(int64(100+n), 0) }
	ours := finishedTurn{At: at(1), Reply: "改好了", Thread: "new", Input: "草稿 " + head + "\n1. a.go:3"}
	child := finishedTurn{At: at(2), Reply: "查到三处", Thread: "child", Input: "看看 a.go 哪里用到"}
	for name, c := range map[string]struct {
		turns        []finishedTurn
		head, thread string
		want         string
	}{
		"子 agent 先答完":       {[]finishedTurn{child}, head, thread, ""},
		"子 agent 在后面":       {[]finishedTurn{ours, child}, head, thread, "改好了"},
		"用户在同一个会话里打的字":      {[]finishedTurn{{At: at(1), Reply: "好的", Thread: thread, Input: "先别管那个"}}, head, thread, "好的"},
		"不知道会话时，没带会话的不算同一个": {[]finishedTurn{{At: at(1), Reply: "查到三处", Input: "看看 a.go"}}, head, "", ""},
		"没报收到了什么":           {[]finishedTurn{{At: at(1), Reply: "好了", Thread: "x"}}, head, thread, "好了"},
		"旧状态没记发了什么":         {[]finishedTurn{child}, "", "", "查到三处"},
		"发出去之前答完的":          {[]finishedTurn{{At: at(-1), Reply: "早先的", Thread: thread}}, head, thread, ""},
		"有好几轮时用最后一轮":        {[]finishedTurn{ours, {At: at(3), Reply: "又改了", Thread: thread, Input: "再改一处"}}, head, thread, "又改了"},
	} {
		w, term := &Workspace{}, &WorkspaceTerminal{turns: c.turns}
		if got, ok := w.turnSince(term, at(0), c.head, c.thread); got != c.want || ok != (c.want != "") {
			t.Errorf("%s: %q (%v)，应为 %q", name, got, ok, c.want)
		}
	}
}

func TestMessageHead(t *testing.T) {
	long := strings.Repeat("长", 100)
	for text, want := range map[string]string{
		"第一行\n第二行":          "第一行",
		"\n\n 前面有空行 \r\n后面": "前面有空行",
		long:                strings.Repeat("长", 66), // 200 字节放不下第 67 个
		"带\x1b[201~控制字符":    "带[201~控制字符",            // 和粘贴进去的一样
		"":                  "",
	} {
		if got := messageHead(text); got != want {
			t.Errorf("%q: %q，应为 %q", text, got, want)
		}
	}
}

// 每个终端各记各的最后几轮，升级 daemon 后还在。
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
	for i := range 6 { // 标签页里的子 agent 又答了几轮，只留最后几轮
		if _, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, TerminalID: tab.ID, TurnEnd: true, SessionID: "child", TurnInput: "子任务", FullMessage: fmt.Sprint("子任务 ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, TerminalID: MainTerminalID, TurnEnd: true, SessionID: "child", TurnInput: "子任务", FullMessage: "子任务"}); err != nil {
		t.Fatal(err)
	}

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
	for tid, want := range map[string]struct {
		n     int
		reply string
	}{MainTerminalID: {2, "主终端答完"}, tab.ID: {maxFinishedTurns, ""}} {
		term, err := w2.Terminal(tid)
		if err != nil {
			t.Fatal(err)
		}
		if len(term.turns) != want.n {
			t.Errorf("%s: 接回来 %d 轮，应为 %d", tid, len(term.turns), want.n)
		}
		if reply, _ := w2.turnSince(term, start, "我们的消息", ""); reply != want.reply {
			t.Errorf("%s: 回答我们的是 %q，应为 %q", tid, reply, want.reply)
		}
		if _, ok := w2.turnSince(term, time.Now(), "", ""); ok {
			t.Errorf("%s: 以前答完的不该算成新的", tid)
		}
	}
}
