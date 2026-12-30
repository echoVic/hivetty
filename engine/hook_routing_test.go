package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

// codexTitleTurn 是 Codex 给新会话取标题的那一轮，和用户发起的一样带着 client。
const codexTitleTurn = `{"type":"agent-turn-complete","client":"codex-tui","thread-id":"thread-title","input-messages":["Generate a concise, single-line task title for the following request."],"last-assistant-message":"{\"title\":\"Review the patch\"}"}`

// Codex 开新会话时另起一个线程给它取标题，那个线程答完也会触发 notify。
func TestCodexTitleTurnIsIgnored(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	if ev := ParseCodexHookPayload(codexTitleTurn, nil); ev.State != "" || ev.SessionID != "" || ev.Notify || ev.FullMessage != "" {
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
	codexUserSource   = `"thread_source":"user","source":"cli"`
	codexChildSource  = `"thread_source":"subagent","source":{"subagent":{"thread_spawn":{"parent_thread_id":"main-thread","depth":1}}}`
	codexReviewSource = `"thread_source":"subagent","source":{"subagent":"review"}`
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
func TestCodexTurnEndDependsOnWhoStartedIt(t *testing.T) {
	const (
		thread    = "019a5b1c-7d2e-7f00-8a3b-4c5d6e7f8091"
		inherited = `"input-messages":["写 a.go","审查意见：第 1 条"]`
	)
	child, ignored := codexMeta(codexChildSource), HookEvent{Agent: "codex"}
	reported := func(session string) HookEvent {
		return HookEvent{Agent: "codex", SessionID: session, State: AgentStateDone, Detail: "Task completed",
			Notify: true, Title: "Codex", Body: "用到三处", TurnEnd: true, FullMessage: "用到三处"}
	}
	for name, c := range map[string]struct {
		thread, fields, session string // session 空表示没有会话文件
		want                    HookEvent
	}{
		"带着主会话的话":          {thread, inherited, child, ignored},
		"没带输入":             {thread, `"input-messages":[]`, child, ignored},
		"只有自己的任务":          {thread, `"input-messages":["看看 a.go 哪里用到"]`, child, ignored},
		"没写 thread_source": {thread, inherited, codexMeta(`"source":{"subagent":{"thread_spawn":{}}}`), ignored},
		"client 是 null":    {thread, inherited + `,"client":null`, child, ignored},
		"client 是空的":       {thread, inherited + `,"client":""`, child, ignored},

		// 用户自己发起的，主会话不会再报；会话 ID 留空，「续接对话」才还是接到主会话。
		"/review": {thread, inherited, codexMeta(codexReviewSource), reported("")},
		"别的内置子会话": {thread, inherited, codexMeta(`"source":{"subagent":{"other":"x"}}`), reported("")},

		"用户接着子 agent 的会话说":  {thread, inherited + `,"client":"codex-tui"`, child, reported(thread)},
		"主会话":               {thread, inherited + `,"client":"codex-tui"`, codexMeta(codexUserSource), reported(thread)},
		"没带 client 的旧版本":    {thread, inherited, codexMeta(codexUserSource) + child, reported(thread)},
		"编辑器里的主会话":          {thread, inherited, codexMeta(`"thread_source":"user","source":"vscode"`), reported(thread)},
		"source 里没写子 agent": {thread, inherited, codexMeta(`"thread_source":"subagent","source":"exec"`), reported(thread)},
		"没有会话文件":            {thread, inherited, "", reported(thread)},
		"第一行是空的":            {thread, inherited, "\n" + child, reported(thread)},
		"第一行断了":             {thread, inherited, `{"type":"session_meta","payload":{"source":{"subagent":{"thread_spawn":{}}}` + "\n}}\n", reported(thread)},
		"第一行太长":             {thread, inherited, codexMeta(`"pad":"` + strings.Repeat("x", 1<<20) + `",` + codexChildSource), reported(thread)},
		"第一行是别的":            {thread, inherited, strings.Replace(child, "session_meta", "event_msg", 1), reported(thread)},
		"没有会话 ID":           {"", inherited, child, reported("")},
		"会话 ID 是通配符":        {"*", inherited, child, reported("*")},
		"会话 ID 是路径":         {"../x", inherited, child, reported("../x")},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			if c.session != "" {
				writeCodexSession(t, home, c.thread, c.session)
			}
			if ev := ParseCodexHookPayload(`{"type":"agent-turn-complete","thread-id":"`+c.thread+`",`+c.fields+`,"last-assistant-message":"用到三处"}`, nil); ev != c.want {
				t.Errorf("得到 %+v\n应为 %+v", ev, c.want)
			}
		})
	}
}

// 要忽略的那几轮不发给 daemon：它每收到一次上报，都会从头算终端在现在这个状态多久了。
func TestHookCommandSkipsIgnoredCodexTurns(t *testing.T) {
	var got []HookEvent
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var ev HookEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			t.Error(err)
		}
		got = append(got, ev)
	}))
	defer srv.Close()
	home := t.TempDir()
	writeCodexSession(t, home, "child-thread", codexMeta(codexChildSource))
	for k, v := range map[string]string{"CODEX_HOME": home, "HIVETTY_ADDR": srv.URL, "HIVETTY_WORKSPACE_ID": "w1", "HIVETTY_TERMINAL_ID": "t1", "HIVETTY_EPOCH": "3"} {
		t.Setenv(k, v)
	}
	// 跑测试时的标准输入可能是一直不关的管道，hook 会等着读完它。
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	defer func(old *os.File) { os.Stdin = old }(os.Stdin)
	os.Stdin = null
	for _, c := range []struct {
		name, payload string
		posts         int
	}{
		{"子 agent", `{"type":"agent-turn-complete","thread-id":"child-thread","last-assistant-message":"用到三处"}`, 0},
		{"取标题", codexTitleTurn, 0},
		{"主会话", `{"type":"agent-turn-complete","client":"codex-tui","thread-id":"main-thread","last-assistant-message":"写好了"}`, 1},
	} {
		got = nil
		if err := RunHookCLI([]string{"hook", "codex", c.payload}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(got) != c.posts {
			t.Fatalf("%s: 应发 %d 次: %+v", c.name, c.posts, got)
		}
	}
	if ev := got[0]; ev.WorkspaceID != "w1" || ev.TerminalID != "t1" || ev.Epoch != 3 || ev.SessionID != "main-thread" || ev.FullMessage != "写好了" {
		t.Errorf("主会话的上报不对: %+v", ev)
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
