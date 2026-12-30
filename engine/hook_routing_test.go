package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	t.Setenv("CODEX_HOME", t.TempDir())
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

// 会话文件第一行里说明会话来源的部分。
const (
	codexUserSource  = `"thread_source":"user","source":"cli"`
	codexChildSource = `"thread_source":"subagent","source":{"subagent":{"thread_spawn":{"parent_thread_id":"main-thread","depth":1}}}`
)

// codexMeta 是会话文件的第一行。真的有 20 到 30 KB，大部分是给模型的说明。
func codexMeta(source string) string {
	return `{"type":"session_meta","payload":{"base_instructions":{"text":"` + strings.Repeat("说明", 5000) + `"},` + source + "}}\n"
}

// writeCodexSession 在 home 里放一个 Codex 会话文件。
func writeCodexSession(t *testing.T, home, thread, content string) {
	t.Helper()
	path := filepath.Join(home, "sessions", "2026", "12", "30", "rollout-2026-12-30T10-00-00-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, content)
}

// Codex 的子 agent 答完也会触发 notify，要靠它的会话文件认出来：它收到的话可能和主会话的一样，也可能是空的。
func TestCodexSubAgentTurnIsIgnored(t *testing.T) {
	const (
		thread    = "019a5b1c-7d2e-7f00-8a3b-4c5d6e7f8091"
		inherited = `["写 a.go","审查意见：第 1 条"]`
	)
	child := codexMeta(codexChildSource)
	for name, c := range map[string]struct {
		thread, input, session string // session 空表示没有会话文件
		ignored                bool
	}{
		"带着主会话的话":           {thread, inherited, child, true},
		"没带输入":              {thread, `[]`, child, true},
		"只有自己的任务":           {thread, `["看看 a.go 哪里用到"]`, child, true},
		"只在 source 里写明":     {thread, inherited, codexMeta(`"source":{"subagent":{"thread_spawn":{}}}`), true},
		"只写了 thread_source": {thread, inherited, codexMeta(`"thread_source":"subagent"`), true},

		"主会话":        {thread, inherited, codexMeta(codexUserSource) + child, false},
		"编辑器里的主会话":   {thread, inherited, codexMeta(`"thread_source":"user","source":"vscode"`), false},
		"旧版本的主会话":    {thread, inherited, codexMeta(`"source":"exec"`), false},
		"没有会话文件":     {thread, inherited, "", false},
		"第一行是空的":     {thread, inherited, "\n" + child, false},
		"第一行断了":      {thread, inherited, `{"type":"session_meta","payload":{"thread_source":"subagent"` + "\n}}\n", false},
		"第一行太长":      {thread, inherited, codexMeta(`"pad":"` + strings.Repeat("x", 1<<20) + `",` + codexChildSource), false},
		"第一行是别的":     {thread, inherited, strings.Replace(child, "session_meta", "event_msg", 1), false},
		"没有会话 ID":    {"", inherited, child, false},
		"会话 ID 是通配符": {"*", inherited, child, false},
		"会话 ID 是路径":  {"../x", inherited, child, false},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			if c.session != "" {
				writeCodexSession(t, home, c.thread, c.session)
			}
			want := HookEvent{Agent: "codex"}
			if !c.ignored {
				want = HookEvent{Agent: "codex", SessionID: c.thread, State: AgentStateDone, Detail: "Task completed",
					Notify: true, Title: "Codex", Body: "用到三处", TurnEnd: true, FullMessage: "用到三处"}
			}
			if ev := ParseCodexHookPayload(`{"type":"agent-turn-complete","thread-id":"`+c.thread+`","input-messages":`+c.input+`,"last-assistant-message":"用到三处"}`, nil); ev != want {
				t.Errorf("得到 %+v\n应为 %+v", ev, want)
			}
		})
	}
}

// 子 agent 要用户审批时，主会话也停着等，这条不能丢。
func TestCodexSubAgentApprovalIsKept(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writeCodexSession(t, home, "child-thread", codexMeta(codexChildSource))
	ev := ParseCodexHookPayload(`{"type":"approval-requested","thread-id":"child-thread","message":"要运行 rm"}`, nil)
	if ev.State != AgentStateBlocked || ev.SessionID != "child-thread" || !ev.Notify || ev.Body != "要运行 rm" {
		t.Errorf("等审批照常上报: %+v", ev)
	}
}

// 没设 CODEX_HOME 时会话文件在 ~/.codex 里；设了就只看那里。
func TestCodexSubAgentSessionFolder(t *testing.T) {
	// 路径里的方括号不能当成通配符。
	home, other := filepath.Join(t.TempDir(), "[me]"), t.TempDir()
	t.Setenv("HOME", home)
	writeCodexSession(t, filepath.Join(home, ".codex"), "child-thread", codexMeta(codexChildSource))
	for codexHome, ignored := range map[string]bool{"": true, filepath.Join(home, ".codex"): true, other: false} {
		t.Setenv("CODEX_HOME", codexHome)
		ev := ParseCodexHookPayload(`{"type":"agent-turn-complete","thread-id":"child-thread","last-assistant-message":"好了"}`, nil)
		if (ev == HookEvent{Agent: "codex"}) != ignored {
			t.Errorf("CODEX_HOME=%q: %+v", codexHome, ev)
		}
	}
}
