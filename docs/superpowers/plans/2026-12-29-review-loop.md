# 审查循环 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让另一个 Agent 审查作者写的代码，必须改的意见自动发回，改完再审，直到没有必须改的问题。

**Architecture:** 循环跑在 daemon 里，关掉窗口照样进行。规则写成一个纯函数（`engine/review_loop.go`），动手的部分（`engine/review_run.go`）盯着两个终端：hook 报告答完了，就问纯函数下一步做什么，再把话发给另一方。审查方靠启动参数保证只读，改动导出成 patch 给它看。HTTP 接口、命令行和 Diff 面板只负责开始、继续、停止和显示。

**Tech Stack:** Go 1.27、MyGo v1.0.0-beta.9、Claude Code（在 2.1.358 上验证）、Codex（在 0.179.0 上验证）。不新增依赖。

**Spec:** [docs/superpowers/specs/2026-12-29-review-loop-design.md](../specs/2026-12-29-review-loop-design.md)

## Global Constraints

- 不看、不抄 Prowl 的代码：它的 FSL 许可证和我们的 MIT 不兼容。
- 审查方只读由启动参数保证。保证不了就报错，不开始，也不恢复它的终端。
- 循环不改工作区的评审状态，只在开始时清掉以前的「已通过」。合并前仍要人点「✔ 通过」。
- 只有 `must` 发给作者。每轮最多 20 条，最多 5 轮，默认 3 轮。
- 这一版不支持 SSH 工作区，不支持 Claude Code 和 Codex 以外的 Agent，不能在手机上发起。
- **不要用真实 HOME 启动第二个 daemon**：会改写正在使用的 hooks shim，弄坏用户开着的会话。手工验证一律隔离 HOME。
- daemon 侧（`engine`、`server`、`remote`、`client`）新增的中文要在 `daemontext/english.go` 补英文，再跑 `go generate ./daemontext`；两种语言写在同一个 `bilingual(…)` 里的除外。GUI 的 `tr` / `trf` / `localeText` 文案要在 `i18n_en.go` 补英文。
- 颜色只用 `design_tokens.go` 里的。
- 格式化用 `"$(go env GOROOT)/bin/gofmt"`，PATH 里的 gofmt 版本不对，CI 会失败。
- 注释用中文；提交说明用英文，`type(scope): …` 开头，正文写原因。

## 怎么用这份计划

代码先在临时克隆里写过一遍，每一步都核对过：只放测试时失败，加上实现后通过，单独一步也能 `go vet`、格式正确、英文文案齐全。基线是 `a1086ab`。

- 「新建」后面是整个文件，照抄。
- 「修改」后面是 diff，可以存成文件用 `git apply` 应用。对不上时以周围的代码为准手工改，不要跳过。
- 实现和计划有出入时，先弄清楚原因，再改计划或代码。

## 跑测试

各任务只跑自己的测试。全量时把 `engine` 分片并行，做法见 Task 11。在后台用 `&` 启动测试程序时，SIGINT 会被忽略，`TestSetupInterruptStopsBeforeAgent` 和 `TestControlPlaneOutputInputWaitAndEvents` 会误报失败；单独在前台重跑这两个来确认。

## 文件一览

| 文件 | 职责 |
|---|---|
| `engine/review_loop.go`（新） | 循环的状态，「收到什么 → 下一步」 |
| `engine/review_prompt.go`（新） | 两边的提示词，解析意见 |
| `engine/review_agent.go`（新） | 只读启动和续接的参数，导出 patch，算指纹 |
| `engine/review_run.go`（新） | 盯着两个终端，把循环往前推；开始、继续、停止、恢复 |
| `engine/hooks.go`、`workspace.go`、`control.go`、`events.go` | 记下每一轮的回复，把循环接进工作区 |
| `engine/handoff.go`、`state_store.go` | 升级时交接，重启后恢复 |
| `server/review_loop.go`、`client/review_loop.go`（新） | HTTP 接口和客户端 |
| `ctl/review.go`（新） | `hivetty review` |
| `review_loop_ui.go`（新） | 弹窗、状态条、意见列表、行内意见 |
| `diff_drawer.go`、`main.go`、`palette_and_notify.go`、`layout_state.go`、`session_restore.go` | 接进界面 |
| `daemontext/english.go`、`i18n_en.go` | 英文文案 |

---

### Task 1: 丢掉不该算数的 hook

两个已有的问题，循环会更容易碰到，先修。带着终端 ID、但终端已经关掉的上报，现在会算到主终端头上，把它的会话 ID 换掉；Codex 给新会话取标题的后台对话也会上报「答完了」，会弹一条没用的通知。

**Files:**
- Modify: `CHANGELOG.md`, `engine/hooks.go`, `engine/workspace.go`
- Test: `engine/hook_routing_test.go`

**Interfaces:**
- Consumes: 无。
- Produces:
  - `terminalLocked(id)` 对找不到的终端 ID 返回 `nil`，`ApplyHookEvent` 随即丢弃这次上报（ID 为空仍然是主终端）。
  - `func isCodexTitleTurn(input []string, reply string) bool`；`ParseCodexHookPayload` 认出取标题的那一轮后只返回 `HookEvent{Agent: "codex"}`。

- [ ] **Step 1: 写测试**

新建 `engine/hook_routing_test.go`：

```go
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
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestHooksFromClosedTerminalAreDropped|TestCodexTitleTurnIsIgnored)$'
```

应看到：

```text
关掉的终端的上报应该丢弃: ok=true err=<nil>
取标题的那一轮应该忽略: {…Body:{"title":"Review the patch"}…}
```

- [ ] **Step 3: 修改 hook 的处理**

修改 `engine/hooks.go`：

```diff
--- a/engine/hooks.go
+++ b/engine/hooks.go
@@ -216,6 +216,20 @@ func ParseClaudeHookPayload(eventArg string, stdin []byte) HookEvent {
 	return ev
 }
 
+// isCodexTitleTurn 认出 Codex 给新会话取标题的那一轮。它另起一个线程，答完也会触发 notify，
+// 不忽略的话，最后一条回复和会话 ID 都会被它换掉，还会多弹一条通知。
+func isCodexTitleTurn(input []string, reply string) bool {
+	if len(input) == 0 || !strings.Contains(strings.ToLower(input[0]), "task title") {
+		return false
+	}
+	var obj map[string]any
+	if json.Unmarshal([]byte(reply), &obj) != nil || len(obj) != 1 {
+		return false
+	}
+	_, ok := obj["title"].(string)
+	return ok
+}
+
 // ParseCodexHookPayload 解析 Codex notify 末参 JSON 或 stdin JSON 并映射为 HookEvent。
 func ParseCodexHookPayload(jsonArg string, stdin []byte) HookEvent {
 	raw := strings.TrimSpace(jsonArg)
@@ -223,14 +237,15 @@ func ParseCodexHookPayload(jsonArg string, stdin []byte) HookEvent {
 		raw = strings.TrimSpace(string(stdin))
 	}
 	var payload struct {
-		Type                 string `json:"type"`
-		LastAssistantMessage string `json:"last-assistant-message"`
-		LastAssistantCamel   string `json:"lastAssistantMessage"`
-		Message              string `json:"message"`
-		Title                string `json:"title"`
-		ThreadID             string `json:"thread-id"`
-		ThreadIDSnake        string `json:"thread_id"`
-		SessionID            string `json:"session_id"`
+		Type                 string   `json:"type"`
+		LastAssistantMessage string   `json:"last-assistant-message"`
+		LastAssistantCamel   string   `json:"lastAssistantMessage"`
+		Message              string   `json:"message"`
+		Title                string   `json:"title"`
+		ThreadID             string   `json:"thread-id"`
+		ThreadIDSnake        string   `json:"thread_id"`
+		SessionID            string   `json:"session_id"`
+		InputMessages        []string `json:"input-messages"`
 	}
 	if raw != "" {
 		_ = json.Unmarshal([]byte(raw), &payload)
@@ -240,6 +255,9 @@ func ParseCodexHookPayload(jsonArg string, stdin []byte) HookEvent {
 	if lastMsg == "" {
 		lastMsg = payload.LastAssistantCamel
 	}
+	if isCodexTitleTurn(payload.InputMessages, lastMsg) {
+		return HookEvent{Agent: "codex"}
+	}
 	sid := strings.TrimSpace(payload.ThreadID)
 	if sid == "" {
 		sid = strings.TrimSpace(payload.ThreadIDSnake)
```

修改 `engine/workspace.go`：

```diff
--- a/engine/workspace.go
+++ b/engine/workspace.go
@@ -890,6 +890,7 @@ func (s *Workspace) Terminal(tid string) (*WorkspaceTerminal, error) {
 	return nil, fmt.Errorf("未知终端 %s", tid)
 }
 
+// terminalLocked 按 ID 找终端，空 ID 是主终端，找不到返回 nil。调用时要持有 s.mu。
 func (s *Workspace) terminalLocked(tid string) *WorkspaceTerminal {
 	if tid == "" || tid == MainTerminalID {
 		return s.terminals[0]
@@ -899,7 +900,7 @@ func (s *Workspace) terminalLocked(tid string) *WorkspaceTerminal {
 			return t
 		}
 	}
-	return s.terminals[0]
+	return nil
 }
 
 // acceptsHook 报告带着编号 epoch 的上报是不是终端里现在这个进程发的，用来挡掉重启前的旧进程晚到的上报。
@@ -951,14 +952,12 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 	)
 	s.mu.Lock()
 	target = s.terminalLocked(strings.TrimSpace(ev.TerminalID))
-	if target != nil && !target.acceptsHook(ev.Epoch) {
+	if target == nil || !target.acceptsHook(ev.Epoch) { // 终端已经关了，或者进程已经换了
 		s.mu.Unlock()
 		return false, nil
 	}
-	if target != nil {
-		prevState = target.lastState
-	}
-	if ev.State != "" && target != nil {
+	prevState = target.lastState
+	if ev.State != "" {
 		detail := strings.TrimSpace(ev.Detail)
 		target.hookState = ev.State
 		target.hookAt = now
@@ -968,7 +967,7 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 		} else if ev.State == AgentStateIdle && target.hookInfo == "" {
 			target.hookAgent = ""
 		}
-		if len(s.terminals) > 0 && target == s.terminals[0] {
+		if target == s.terminals[0] {
 			s.hookState = ev.State
 			s.hookAt = now
 			s.hookInfo = detail
@@ -976,7 +975,7 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 		}
 	}
 	// 回复全文与权限请求只跟主终端的 agent 走。
-	if target != nil && len(s.terminals) > 0 && target == s.terminals[0] {
+	if target == s.terminals[0] {
 		if ev.FullMessage != "" {
 			s.lastAgentMessage = ev.FullMessage
 		}
@@ -988,7 +987,7 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 			s.permission = nil
 		}
 	}
-	if sid := strings.TrimSpace(ev.SessionID); sid != "" && target != nil {
+	if sid := strings.TrimSpace(ev.SessionID); sid != "" {
 		if target.AgentSessionID != sid {
 			target.AgentSessionID = sid
 			target.PermissionMode = "" // 换了会话，旧会话的模式不再适用
@@ -1010,7 +1009,7 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 		}
 	}
 	// 只有部分 hook 事件带权限模式，没带的不动已记下的值。
-	if pm := strings.TrimSpace(ev.PermissionMode); pm != "" && target != nil && target.AgentSessionID != "" && target.PermissionMode != pm {
+	if pm := strings.TrimSpace(ev.PermissionMode); pm != "" && target.AgentSessionID != "" && target.PermissionMode != pm {
 		target.PermissionMode = pm
 		sessionChanged = true
 	}
@@ -1037,22 +1036,20 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 	if sessionChanged {
 		m.saveStateBestEffort()
 	}
-	if target != nil {
-		cur, reason := s.DetectTerminalState(target)
-		s.mu.Lock()
-		target.lastState, target.stateSince = cur, now
-		s.mu.Unlock()
-		if cur != prevState || ev.State != "" {
-			m.PublishEvent(Event{
-				Type:        EventTerminalState,
-				WorkspaceID: s.ID,
-				TerminalID:  target.ID,
-				State:       cur,
-				PrevState:   prevState,
-				Detail:      reason.Detail,
-				At:          reason.At,
-			})
-		}
+	cur, reason := s.DetectTerminalState(target)
+	s.mu.Lock()
+	target.lastState, target.stateSince = cur, now
+	s.mu.Unlock()
+	if cur != prevState || ev.State != "" {
+		m.PublishEvent(Event{
+			Type:        EventTerminalState,
+			WorkspaceID: s.ID,
+			TerminalID:  target.ID,
+			State:       cur,
+			PrevState:   prevState,
+			Detail:      reason.Detail,
+			At:          reason.At,
+		})
 	}
 	if notified {
 		m.PublishEvent(Event{
```

- [ ] **Step 4: 写进更新日志**

修改 `CHANGELOG.md`：

```diff
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -11,6 +11,8 @@ All notable changes to Hivetty will be documented in this file.
 ### Fixed
 
 - **打回之后，照常收到 Agent「做完了」「等你确认」的状态和通知**：以前在 Diff 面板或手机上把意见发回给 Claude Code 或 Codex 后，它再上报的状态、回复和权限请求都被当成过期消息丢掉，要重启工作区才恢复。同一工作区里其他终端的 Agent 也受影响，重启主终端时也会这样。
+- **关掉的标签页不再影响主终端**：标签页里的 Agent 在关闭之后才送到的消息，以前会算到主终端头上，「续接对话」就可能接到那个标签页的对话。
+- **Codex 新开会话时不再多弹一条通知**：Codex 会在后台给新会话取标题，以前这也被当成一次回复，会弹出内容是 `{"title":…}` 的通知，「续接对话」还可能接到取标题的那个会话。
 
 ## [0.6.1] - 2026-12-25
 
```

- [ ] **Step 5: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestHooksFromClosedTerminalAreDropped|TestCodexTitleTurnIsIgnored)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 6: 提交**

```bash
git add CHANGELOG.md engine/hook_routing_test.go engine/hooks.go engine/workspace.go
git commit -F - <<'MSG'
fix(engine): drop hooks from closed terminals and Codex title turns

A late hook from a closed tab fell back to the main terminal and replaced its
session ID, so resuming could open another conversation. Codex also reports
agent-turn-complete for the background thread that names a new session, which
popped up as a notification.
MSG
```

### Task 2: 给每个终端记下上一次答完的那一轮

循环要知道「审查方答完了没有、说了什么」。状态是 `done` 不够：子 Agent 做完时也是 `done`。所以加一个明确的标记，并且每个终端各记各的。`Workspace.lastAgentMessage` 留着给手机用，不动。

**Files:**
- Modify: `engine/handoff.go`, `engine/hooks.go`, `engine/workspace.go`
- Test: `engine/turn_end_test.go`

**Interfaces:**
- Consumes: Task 1 的 `ParseCodexHookPayload`：取标题的那一轮不会带上新标记。
- Produces:
  - `HookEvent.TurnEnd bool`（JSON `turn_end`）：Claude Code 的 `Stop`、Codex 的 `agent-turn-complete` 为真。
  - `func (s *Workspace) turnSince(t *WorkspaceTerminal, since time.Time) (reply string, ok bool)`：`since` 之后答完的那一轮的回复。
  - 升级 daemon 时，每个终端的这两个字段跟着交接。

- [ ] **Step 1: 写测试**

新建 `engine/turn_end_test.go`：

```go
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
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestHookPayloadsMarkTurnEnd|TestTurnsAreRecordedPerTerminal)$'
```

应看到：

```text
c.ev.TurnEnd undefined (type HookEvent has no field or method TurnEnd)
w2.turnSince undefined (type *Workspace has no field or method turnSince)
```

- [ ] **Step 3: 加标记和记录**

修改 `engine/hooks.go`：

```diff
--- a/engine/hooks.go
+++ b/engine/hooks.go
@@ -34,6 +34,9 @@ type HookEvent struct {
 	StatusText  *string `json:"status_text,omitempty"`
 	// FullMessage 是 agent 回合结束时最后一条回复的全文（上限 32 KB），供远程控制台展示。
 	FullMessage string `json:"full_message,omitempty"`
+	// TurnEnd 表示 agent 答完了一轮，正在等下一句话，FullMessage 就是这一轮的回复。
+	// 和 State 是 done 不同：子 agent 做完时状态也是 done，但这一轮还没完。
+	TurnEnd bool `json:"turn_end,omitempty"`
 	// PermissionTool / PermissionInput 描述一次等待用户确认的权限请求。
 	PermissionTool  string `json:"permission_tool,omitempty"`
 	PermissionInput string `json:"permission_input,omitempty"`
@@ -201,6 +204,7 @@ func ParseClaudeHookPayload(eventArg string, stdin []byte) HookEvent {
 			ev.Body = "Task completed"
 		}
 		if evName == "Stop" {
+			ev.TurnEnd = true
 			ev.FullMessage = capBytes(payload.LastAssistantMessage, maxHookFullMessage)
 		} else {
 			ev.NoPush = true
@@ -277,6 +281,7 @@ func ParseCodexHookPayload(jsonArg string, stdin []byte) HookEvent {
 		if ev.Body == "" {
 			ev.Body = "Task completed"
 		}
+		ev.TurnEnd = true
 		ev.FullMessage = capBytes(lastMsg, maxHookFullMessage)
 	case strings.Contains(typ, "approval") || strings.Contains(typ, "permission"):
 		ev.State = AgentStateBlocked
```

修改 `engine/workspace.go`：

```diff
--- a/engine/workspace.go
+++ b/engine/workspace.go
@@ -81,6 +81,8 @@ type WorkspaceTerminal struct {
 	lastState     string
 	stateSince    time.Time // lastState 是从什么时候开始的
 	lastProgRev   uint64
+	turnAt        time.Time // agent 最近一次答完一轮是什么时候
+	turnReply     string    // 那一轮的回复
 	devURL        string    // 仅 dev 终端：开发服务器的网址，还没启动好时为空
 	devPortAt     time.Time // 仅 dev 终端：什么时候看到它开始监听端口
 }
@@ -903,6 +905,13 @@ func (s *Workspace) terminalLocked(tid string) *WorkspaceTerminal {
 	return nil
 }
 
+// turnSince 返回终端里的 agent 在 since 之后答完的那一轮的回复；还没答完时 ok 为 false。
+func (s *Workspace) turnSince(t *WorkspaceTerminal, since time.Time) (reply string, ok bool) {
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	return t.turnReply, t.turnAt.After(since)
+}
+
 // acceptsHook 报告带着编号 epoch 的上报是不是终端里现在这个进程发的，用来挡掉重启前的旧进程晚到的上报。
 // 只和进程启动时的编号比：打回会让工作区的编号变大，但进程没有换。
 func (t *WorkspaceTerminal) acceptsHook(epoch int) bool {
@@ -974,7 +983,10 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 			s.hookAgent = target.hookAgent
 		}
 	}
-	// 回复全文与权限请求只跟主终端的 agent 走。
+	if ev.TurnEnd {
+		target.turnAt, target.turnReply = now, ev.FullMessage
+	}
+	// 给手机看的回复全文与权限请求只跟主终端的 agent 走。
 	if target == s.terminals[0] {
 		if ev.FullMessage != "" {
 			s.lastAgentMessage = ev.FullMessage
```

- [ ] **Step 4: 升级时一起交接**

修改 `engine/handoff.go`：

```diff
--- a/engine/handoff.go
+++ b/engine/handoff.go
@@ -43,6 +43,8 @@ type HandoffTerminal struct {
 	HookInfo      string    `json:"hook_info,omitempty"`
 	HookAgent     string    `json:"hook_agent,omitempty"`
 	LastState     string    `json:"last_state,omitempty"`
+	TurnAt        time.Time `json:"turn_at,omitzero"`
+	TurnReply     string    `json:"turn_reply,omitempty"`
 	DevID         string    `json:"dev_id,omitempty"`
 }
 
@@ -93,7 +95,7 @@ func (m *WorkspaceManager) PrepareHandoff() (*DaemonHandoff, error) {
 				WID: w.ID, TID: t.ID,
 				Gen: t.Gen, Resumed: t.Resumed, DetectedAgent: t.detectedAgent, ActiveCmd: t.activeCmd,
 				SpawnEpoch: t.spawnEpoch, HookState: t.hookState, HookAt: t.hookAt, HookInfo: t.hookInfo, HookAgent: t.hookAgent,
-				LastState: t.lastState, DevID: t.DevID,
+				LastState: t.lastState, TurnAt: t.turnAt, TurnReply: t.turnReply, DevID: t.DevID,
 			}
 		}
 		w.mu.Unlock()
@@ -205,6 +207,7 @@ func (ht *HandoffTerminal) applyTo(t *WorkspaceTerminal) {
 	t.hookAt = ht.HookAt
 	t.hookInfo = ht.HookInfo
 	t.hookAgent = ht.HookAgent
+	t.turnAt, t.turnReply = ht.TurnAt, ht.TurnReply
 	if ht.LastState != "" {
 		t.lastState = ht.LastState
 	}
```

- [ ] **Step 5: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestHookPayloadsMarkTurnEnd|TestTurnsAreRecordedPerTerminal)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 6: 提交**

```bash
git add engine/handoff.go engine/hooks.go engine/turn_end_test.go engine/workspace.go
git commit -F - <<'MSG'
feat(engine): remember each terminal's last finished turn

The review loop needs to know when an agent finished its answer and what it
said. The done state is not enough: it is also reported when a subagent stops.
MSG
```

### Task 3: 循环的状态和下一步（纯函数）

「收到什么 → 变成什么样」全部写在一个没有副作用的函数里，这样每条规则都能用表格测。它不碰终端、文件和时钟。

**Files:**
- Create: `engine/review_loop.go`
- Modify: `daemontext/english.go`, `remote/web/daemon_texts.js`
- Test: `engine/review_loop_test.go`

**Interfaces:**
- Consumes: 无。
- Produces:
  - 给界面和命令行看的类型：`ReviewFinding`、`ReviewRound`、`ReviewLoop`（含 `Running()`），以及 `Loop*`、`Severity*` 常量，`DefaultReviewRounds = 3`、`MaxReviewRounds = 5`。
  - `type reviewState struct{ ReviewLoop; … }`：内部状态，存进 `Workspace` 之后不再改动，要变就整份换掉。`SentAt` 为零表示这一步的话还没发出去。
  - `func (l reviewState) next(ev reviewEvent) reviewState`；事件种类 `reviewSent`、`reviewAnswered`、`reviewUnreadable`、`reviewAuthorDone`、`reviewSilent`、`reviewInterrupt`、`reviewSend`、`reviewContinue`、`reviewStop`。
  - `func (l *ReviewLoop) must() []ReviewFinding`、`func mustFix(fs []ReviewFinding) []ReviewFinding`、`func reviewAgentTitle(name string) string`。

- [ ] **Step 1: 写测试**

新建 `engine/review_loop_test.go`：

```go
package engine

import (
	"testing"
	"time"
)

var (
	must1    = ReviewFinding{Severity: SeverityMust, File: "a.go", Line: 3, Body: "会崩溃"}
	must2    = ReviewFinding{Severity: SeverityMust, File: "b.go", Line: 0, Body: "没写"}
	suggest1 = ReviewFinding{Severity: SeveritySuggest, File: "a.go", Line: 9, Body: "可以更短"}
)

func newLoop(max int, confirm bool) reviewState {
	return reviewState{ReviewLoop: ReviewLoop{
		ID: "r1", Author: "claude", Reviewer: "codex", Round: 1, MaxRounds: max, Confirm: confirm, Phase: LoopReviewing,
	}}
}

func TestReviewLoopSteps(t *testing.T) {
	at := time.Now()
	sent := reviewEvent{kind: reviewSent, at: at, fingerprint: "f1"}
	sentAuthor := reviewEvent{kind: reviewSent, at: at}
	answer := func(fs ...ReviewFinding) reviewEvent {
		return reviewEvent{kind: reviewAnswered, at: at, findings: fs}
	}
	bad := reviewEvent{kind: reviewUnreadable, at: at}
	fixed := reviewEvent{kind: reviewAuthorDone, at: at, reply: "改了", changed: true}
	refused := reviewEvent{kind: reviewAuthorDone, at: at, reply: "不该改"}
	silent := reviewEvent{kind: reviewSilent, at: at}
	cont := reviewEvent{kind: reviewContinue, at: at}
	restarted := reviewEvent{kind: reviewInterrupt, at: at, detail: "主终端重启过"}
	stop := reviewEvent{kind: reviewStop, at: at, detail: "已停止"}

	for _, c := range []struct {
		name    string
		max     int
		confirm bool
		events  []reviewEvent
		phase   string
		result  string
		detail  string
		round   int
		pending bool // 有消息还没发
	}{
		{"没有意见就通过", 3, false, []reviewEvent{sent, answer()}, LoopDone, LoopPassed, "审查通过", 1, false},
		{"只有建议也算通过", 3, false, []reviewEvent{sent, answer(suggest1)}, LoopDone, LoopPassed, "审查通过，还有 1 条建议", 1, false},
		{"必须改的发给作者", 3, false, []reviewEvent{sent, answer(must1, suggest1)}, LoopFixing, "", "", 1, true},
		{"作者改完进下一轮", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed}, LoopReviewing, "", "", 2, true},
		{"改了再过", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed, sent, answer()}, LoopDone, LoopPassed, "审查通过", 2, false},
		{"最后一轮不再发给作者", 2, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed, sent, answer(must1, must2)}, LoopDone, LoopUnresolved, "审完 2 轮，还有 2 个必须改的问题", 2, false},
		{"只审一轮", 1, false, []reviewEvent{sent, answer(must1)}, LoopDone, LoopUnresolved, "审完 1 轮，还有 1 个必须改的问题", 1, false},
		{"没改又坚持就是谈不拢", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, refused, sent, answer(must1)}, LoopDone, LoopDisagreed, "作者没有改代码，审查方仍然坚持，需要你来定", 2, false},
		{"没改但审查方接受理由", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, refused, sent, answer()}, LoopDone, LoopPassed, "审查通过", 2, false},
		{"格式不对先重答一次", 3, false, []reviewEvent{sent, bad}, LoopReviewing, "", "", 1, true},
		{"两次格式不对就暂停", 3, false, []reviewEvent{sent, bad, sent, bad}, LoopPaused, "", "审查方两次都没有按格式回答", 1, false},
		{"继续后重审这一轮，又有一次重答机会", 3, false, []reviewEvent{sent, bad, sent, bad, cont, sent, bad}, LoopReviewing, "", "", 1, true},
		{"审的时候代码变了", 3, false, []reviewEvent{sent, {kind: reviewAnswered, at: at, changed: true}}, LoopPaused, "", "审查期间代码变了，意见的行号对不上", 1, false},
		{"审查方没动静", 3, false, []reviewEvent{sent, silent}, LoopPaused, "", "Codex 停了一阵，没有交出结果", 1, false},
		{"没动静之后又交了结果", 3, false, []reviewEvent{sent, silent, answer()}, LoopDone, LoopPassed, "审查通过", 1, false},
		{"作者没动静", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, silent}, LoopPaused, "", "Claude Code 停了一阵，没有交出结果", 1, false},
		{"作者没动静，继续就重发", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, silent, cont}, LoopFixing, "", "", 1, true},
		{"重启后暂停，迟到的结果不算", 3, false, []reviewEvent{sent, restarted, answer()}, LoopPaused, "", "主终端重启过", 1, false},
		{"先给用户看", 3, true, []reviewEvent{sent, answer(must1)}, LoopConfirm, "", "第 1 轮有 1 个必须改的问题，看过再发给作者", 1, false},
		{"等用户看时重启不受影响", 3, true, []reviewEvent{sent, answer(must1), restarted}, LoopConfirm, "", "第 1 轮有 1 个必须改的问题，看过再发给作者", 1, false},
		{"看过再发", 3, true, []reviewEvent{sent, answer(must1), {kind: reviewSend, at: at, findings: []ReviewFinding{must2}}}, LoopFixing, "", "", 1, true},
		{"随时能停", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, stop}, LoopDone, LoopStopped, "已停止", 1, false},
		{"暂停时也能停", 3, false, []reviewEvent{sent, restarted, stop}, LoopDone, LoopStopped, "已停止", 1, false},
		{"结束后不再变", 3, false, []reviewEvent{sent, answer(), stop, cont}, LoopDone, LoopPassed, "审查通过", 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLoop(c.max, c.confirm)
			for _, ev := range c.events {
				l = l.next(ev)
			}
			if l.Phase != c.phase || l.Result != c.result || l.Detail != c.detail || l.Round != c.round {
				t.Errorf("得到 %s/%s 第 %d 轮 %q，应为 %s/%s 第 %d 轮 %q", l.Phase, l.Result, l.Round, l.Detail, c.phase, c.result, c.round, c.detail)
			}
			if l.Running() && l.Phase != LoopConfirm && l.SentAt.IsZero() != c.pending {
				t.Errorf("还没发的消息: %v，应为 %v", l.SentAt.IsZero(), c.pending)
			}
		})
	}
}

// 状态是整份换掉的，旧的那份可能正被界面读着。
func TestReviewStepLeavesOldStateAlone(t *testing.T) {
	l := newLoop(3, true).next(reviewEvent{kind: reviewSent, at: time.Now()}).next(reviewEvent{kind: reviewAnswered, findings: []ReviewFinding{must1}})
	next := l.next(reviewEvent{kind: reviewSend, findings: []ReviewFinding{must2}})
	if got := l.must(); len(got) != 1 || got[0] != must1 {
		t.Errorf("旧状态被改了: %+v", got)
	}
	if got := next.must(); len(got) != 1 || got[0] != must2 {
		t.Errorf("发给作者的应是用户改过的: %+v", got)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestReviewLoopSteps|TestReviewStepLeavesOldStateAlone)$'
```

应看到：

```text
undefined: ReviewFinding
undefined: reviewState
undefined: LoopReviewing
```

- [ ] **Step 3: 写状态机**

新建 `engine/review_loop.go`：

```go
package engine

import (
	"fmt"
	"slices"
	"time"
)

// ── 审查循环 ──
//
// 一个 Agent 写，另一个 Agent 审：必须改的意见发回给作者，改完再审，直到没有必须改的问题。
// 这个文件只管状态和「发生了什么 → 变成什么样」，不碰终端和文件；动手的部分在 review_run.go。

// 循环走到了哪一步。
const (
	LoopReviewing = "reviewing" // 审查方在审
	LoopConfirm   = "confirm"   // 意见等用户看过再发给作者
	LoopFixing    = "fixing"    // 作者在改
	LoopPaused    = "paused"    // 停着，等用户点继续或停止
	LoopDone      = "done"      // 结束了，结果在 Result 里
)

// 循环结束时的结果。
const (
	LoopPassed     = "passed"     // 没有必须改的意见
	LoopUnresolved = "unresolved" // 轮数用完，还有必须改的
	LoopDisagreed  = "disagreed"  // 作者没改，审查方仍然坚持
	LoopStopped    = "stopped"    // 用户停止，或一方的终端没了
)

// 意见的轻重。只有 SeverityMust 会发给作者。
const (
	SeverityMust    = "must"
	SeveritySuggest = "suggest"
)

const (
	DefaultReviewRounds = 3
	MaxReviewRounds     = 5
)

// ReviewFinding 是审查方提的一条意见。
type ReviewFinding struct {
	Severity string `json:"severity"`
	File     string `json:"file"` // 相对仓库根目录
	Line     int    `json:"line"` // 改动后文件里的行号，0 表示说的不是某一行
	Body     string `json:"body"`
}

// ReviewRound 是一轮审查的结果。
type ReviewRound struct {
	N        int             `json:"n"`
	Findings []ReviewFinding `json:"findings"`
	At       time.Time       `json:"at"`
}

// ReviewLoop 是一个工作区的审查循环，给界面和命令行看。
type ReviewLoop struct {
	ID          string        `json:"id"`
	Author      string        `json:"author"`   // "claude" | "codex"
	Reviewer    string        `json:"reviewer"` // "claude" | "codex"
	ReviewerTID string        `json:"reviewer_tid"`
	Round       int           `json:"round"` // 正在进行第几轮，从 1 开始
	MaxRounds   int           `json:"max_rounds"`
	Focus       string        `json:"focus,omitempty"`   // 用户要求重点看什么
	Confirm     bool          `json:"confirm,omitempty"` // 每轮先给用户看
	Phase       string        `json:"phase"`
	Result      string        `json:"result,omitempty"`
	Detail      string        `json:"detail,omitempty"` // 为什么停下、暂停，或在等什么
	Rounds      []ReviewRound `json:"rounds,omitempty"` // 已经审完的各轮
	StartedAt   time.Time     `json:"started_at"`
	EndedAt     time.Time     `json:"ended_at,omitzero"`
}

// Running 报告循环是不是正在自己往下走（不含暂停和结束）。
func (l *ReviewLoop) Running() bool {
	return l != nil && l.Phase != LoopPaused && l.Phase != LoopDone
}

// must 返回最近一轮里必须改的意见。
func (l *ReviewLoop) must() []ReviewFinding {
	if len(l.Rounds) == 0 {
		return nil
	}
	return mustFix(l.Rounds[len(l.Rounds)-1].Findings)
}

func mustFix(fs []ReviewFinding) []ReviewFinding {
	var out []ReviewFinding
	for _, f := range fs {
		if f.Severity == SeverityMust {
			out = append(out, f)
		}
	}
	return out
}

// reviewState 是循环的全部状态，写进状态文件。存进 Workspace 之后不再改动，要变就整份换掉。
type reviewState struct {
	ReviewLoop
	Dir           string    `json:"dir"`  // 仓库根目录
	Base          string    `json:"base"` // 审查范围从哪个提交开始，整个循环不变
	SentAt        time.Time `json:"sent_at,omitzero"`
	Fingerprint   string    `json:"fingerprint,omitempty"`    // 最近一次请人审时改动的指纹
	Retried       bool      `json:"retried,omitempty"`        // 这一轮已经让审查方重答过一次
	AuthorReply   string    `json:"author_reply,omitempty"`   // 作者最后一条回复
	AuthorChanged bool      `json:"author_changed,omitempty"` // 作者收到上一轮意见后改过代码
	PausedFrom    string    `json:"paused_from,omitempty"`    // 暂停前在哪一步
	PausedIdle    bool      `json:"paused_idle,omitempty"`    // 是因为没动静才暂停的
}

type reviewEventKind int

const (
	reviewSent       reviewEventKind = iota // 消息发给了轮到的一方；请人审时带 fingerprint
	reviewAnswered                          // 审查方交了意见；changed 表示审的期间代码变了
	reviewUnreadable                        // 审查方的回复解析不了
	reviewAuthorDone                        // 作者答完了；changed 表示改过代码
	reviewSilent                            // 轮到的一方很久没有动静
	reviewInterrupt                         // daemon 或主终端重启过；detail 写明是哪个
	reviewSend                              // 用户看过意见，发给作者；findings 是改过以后的
	reviewContinue                          // 用户点了继续
	reviewStop                              // 用户停止，或一方的终端没了；detail 写明原因
)

type reviewEvent struct {
	kind        reviewEventKind
	at          time.Time
	findings    []ReviewFinding
	reply       string
	fingerprint string
	changed     bool
	detail      string
}

// next 返回事件发生后的状态。SentAt 为零表示这一步的消息还没发，由执行的一方去发。
func (l reviewState) next(ev reviewEvent) reviewState {
	if l.Phase == LoopDone {
		return l
	}
	switch ev.kind {
	case reviewStop:
		return l.finish(LoopStopped, ev.detail, ev.at)
	case reviewInterrupt:
		if l.Phase == LoopConfirm { // 等着用户看意见，没有东西会丢
			return l
		}
		return l.pause(ev.detail)
	case reviewContinue:
		if l.Phase != LoopPaused {
			return l
		}
		l = l.resume()
		l.SentAt, l.Retried = time.Time{}, false // 这一步从头再来
		return l
	}
	if l.Phase == LoopPaused {
		if !l.PausedIdle || ev.kind == reviewSilent {
			return l
		}
		l = l.resume() // 没动静只是猜的，结果来了就接着走
	}

	switch {
	case ev.kind == reviewSent:
		l.SentAt = ev.at
		if ev.fingerprint != "" {
			l.Fingerprint = ev.fingerprint
		}
	case ev.kind == reviewSilent && (l.Phase == LoopReviewing || l.Phase == LoopFixing):
		who := l.Reviewer
		if l.Phase == LoopFixing {
			who = l.Author
		}
		l = l.pause(fmt.Sprintf("%s 停了一阵，没有交出结果", reviewAgentTitle(who)))
		l.PausedIdle = true
	case ev.kind == reviewUnreadable && l.Phase == LoopReviewing:
		if l.Retried {
			return l.pause("审查方两次都没有按格式回答")
		}
		l.Retried, l.SentAt = true, time.Time{}
	case ev.kind == reviewAnswered && l.Phase == LoopReviewing:
		return l.answered(ev)
	case ev.kind == reviewSend && l.Phase == LoopConfirm:
		l.Rounds = slices.Clone(l.Rounds)
		l.Rounds[len(l.Rounds)-1].Findings = ev.findings
		return l.fix()
	case ev.kind == reviewAuthorDone && l.Phase == LoopFixing:
		l.AuthorReply, l.AuthorChanged = ev.reply, ev.changed
		l.Phase, l.Round = LoopReviewing, l.Round+1
		l.SentAt, l.Retried = time.Time{}, false
	}
	return l
}

func (l reviewState) answered(ev reviewEvent) reviewState {
	if ev.changed {
		return l.pause("审查期间代码变了，意见的行号对不上")
	}
	l.Rounds = append(slices.Clip(l.Rounds), ReviewRound{N: l.Round, Findings: ev.findings, At: ev.at})
	must := len(l.must())
	switch {
	case must == 0 && len(ev.findings) == 0:
		return l.finish(LoopPassed, "审查通过", ev.at)
	case must == 0:
		return l.finish(LoopPassed, fmt.Sprintf("审查通过，还有 %d 条建议", len(ev.findings)), ev.at)
	case l.Round > 1 && !l.AuthorChanged:
		return l.finish(LoopDisagreed, "作者没有改代码，审查方仍然坚持，需要你来定", ev.at)
	case l.Round >= l.MaxRounds:
		return l.finish(LoopUnresolved, fmt.Sprintf("审完 %d 轮，还有 %d 个必须改的问题", l.Round, must), ev.at)
	case l.Confirm:
		l.Phase, l.Detail = LoopConfirm, fmt.Sprintf("第 %d 轮有 %d 个必须改的问题，看过再发给作者", l.Round, must)
		return l
	}
	return l.fix()
}

func (l reviewState) fix() reviewState {
	l.Phase, l.Detail, l.SentAt = LoopFixing, "", time.Time{}
	return l
}

func (l reviewState) pause(detail string) reviewState {
	if l.Phase != LoopPaused {
		l.PausedFrom = l.Phase
	}
	l.Phase, l.Detail, l.PausedIdle = LoopPaused, detail, false
	return l
}

func (l reviewState) resume() reviewState {
	l.Phase, l.Detail, l.PausedFrom, l.PausedIdle = l.PausedFrom, "", "", false
	return l
}

func (l reviewState) finish(result, detail string, at time.Time) reviewState {
	l.Phase, l.Result, l.Detail, l.EndedAt = LoopDone, result, detail, at
	l.PausedFrom, l.PausedIdle = "", false
	return l
}

// reviewAgentTitle 是给人看的名字，如 "Claude Code"。
func reviewAgentTitle(name string) string {
	if ent, ok := LookupCatalogEntry(name); ok && ent.DisplayName != "" {
		return ent.DisplayName
	}
	return name
}
```

- [ ] **Step 4: 补英文，更新手机用的那份**

修改 `daemontext/english.go`：

```diff
--- a/daemontext/english.go
+++ b/daemontext/english.go
@@ -444,4 +444,14 @@ var English = map[string]string{
 	"本机没有空闲端口":                                                  "No free port on this Mac",
 	"查询 GitHub PR 失败，请检查 %s 上的 gh 登录: %s":                       "Couldn't look up GitHub PRs. Check that gh is signed in on %s: %s",
 	"本机端口 %d 被占用":                                               "Port %d on this Mac is in use",
+
+	// ── 审查循环 ──
+	"%s 停了一阵，没有交出结果":    "%s went quiet without finishing",
+	"审查方两次都没有按格式回答":     "The reviewer missed the required format twice",
+	"审查期间代码变了，意见的行号对不上": "The code changed during the review, so the line numbers no longer match",
+	"审查通过":           "Review passed",
+	"审查通过，还有 %d 条建议": "Review passed, with suggestions: %d",
+	"作者没有改代码，审查方仍然坚持，需要你来定":      "The author changed nothing and the reviewer still insists. Your call",
+	"审完 %d 轮，还有 %d 个必须改的问题":      "Rounds done: %d. Must-fix findings left: %d",
+	"第 %d 轮有 %d 个必须改的问题，看过再发给作者": "Round %d has must-fix findings: %d. Check them before sending them to the author",
 }
```

```bash
go generate ./daemontext
```

`remote/web/daemon_texts.js` 由上面的命令生成，不要手改。

- [ ] **Step 5: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestReviewLoopSteps|TestReviewStepLeavesOldStateAlone)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 6: 提交**

```bash
git add daemontext/english.go engine/review_loop.go engine/review_loop_test.go remote/web/daemon_texts.js
git commit -F - <<'MSG'
feat(engine): model the review loop as a pure state machine

Every rule about when a review goes on, pauses or ends lives in one function
without side effects, so each can be tested as a table row.
MSG
```

### Task 4: 提示词和意见的解析

每一轮发给审查方的话都写完整，不依赖它还记得上一轮。意见用 JSON，解析时容得下前后多余的文字，但截断的一定要认出来，不能当成「没有意见」。

**Files:**
- Create: `engine/review_prompt.go`
- Test: `engine/review_prompt_test.go`

**Interfaces:**
- Consumes: Task 3 的 `reviewState`、`ReviewFinding`、`must()`、`reviewAgentTitle`。
- Produces:
  - `func reviewPrompt(l reviewState, patch string) string`：请审查方审这一轮，`patch` 是 patch 文件的路径。
  - `func reviewRetryPrompt(problem error) string`：让它按格式重答。
  - `func authorPrompt(l reviewState) string`：把必须改的意见告诉作者。
  - `func parseFindings(reply, dir string) ([]ReviewFinding, error)`：最多 20 条，必须改的在前；`dir` 用来把绝对路径换成相对的。

- [ ] **Step 1: 写测试**

新建 `engine/review_prompt_test.go`：

````go
package engine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode"
)

func TestParseFindings(t *testing.T) {
	one := `{"findings":[{"severity":"must","file":"a.go","line":3,"body":"会崩溃"}]}`
	for name, reply := range map[string]string{
		"只有 JSON": one,
		"前后有话":    "我看完了，结论如下 {供参考}：\n" + one + "\n以上。",
		"放在代码块里":  "```json\n" + one + "\n```",
		"多出的字段":   `{"verdict":"no","findings":[{"severity":"MUST","file":"./a.go","line":3,"body":" 会崩溃 ","id":7}]}`,
		"绝对路径":    `{"findings":[{"severity":"must","file":"/repo/a.go","line":3,"body":"会崩溃"}]}`,
		"先写了例子":   `格式是 {"findings":[]}，我的意见：` + one,
	} {
		got, err := parseFindings(reply, "/repo")
		if err != nil || !reflect.DeepEqual(got, []ReviewFinding{must1}) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if got, err := parseFindings(`{"findings":[]}`, "/repo"); err != nil || len(got) != 0 {
		t.Errorf("空列表就是没有意见: %+v, %v", got, err)
	}
	for name, reply := range map[string]string{
		"没有 JSON":     "没有问题，可以合并。",
		"空回复":         "",
		"截断":          strings.TrimSuffix(one, `"}]}`) + "…",
		"例子之后截断":      `格式是 {"findings":[]}，我的意见：` + strings.TrimSuffix(one, `"}]}`) + "…",
		"没有 findings": `{"ok":true}`,
		"不认识的轻重":      `{"findings":[{"severity":"critical","file":"a.go","line":3,"body":"x"}]}`,
		"没写内容":        `{"findings":[{"severity":"must","file":"a.go","line":3}]}`,
	} {
		if got, err := parseFindings(reply, "/repo"); err == nil {
			t.Errorf("%s: 应该报错，得到 %+v", name, got)
		}
	}
}

func TestParseFindingsKeepsMustWhenTooMany(t *testing.T) {
	var items []string
	for i := range 25 {
		sev := SeveritySuggest
		if i >= 20 {
			sev = SeverityMust
		}
		items = append(items, fmt.Sprintf(`{"severity":%q,"file":"a.go","line":-1,"body":"第 %d 条"}`, sev, i))
	}
	got, err := parseFindings(`{"findings":[`+strings.Join(items, ",")+`]}`, "/repo")
	if err != nil || len(got) != maxReviewFindings || len(mustFix(got)) != 5 || got[0].Body != "第 20 条" || got[0].Line != 0 {
		t.Fatalf("应留 20 条，必须改的排在前面: %d 条 %+v, %v", len(got), got[:1], err)
	}
}

func TestReviewPrompts(t *testing.T) {
	defer SetUILanguage(UILanguage())
	l := newLoop(3, false)
	l.AuthorReply, l.Focus = "加了导出功能", "并发安全"
	for lang, rules := range map[string]string{"zh": "你是代码审查方", "en": "You are the code reviewer"} {
		SetUILanguage(lang)
		first := reviewPrompt(l, "/cache/round-1.patch")
		for _, want := range []string{"Claude Code", "/cache/round-1.patch", "加了导出功能", "并发安全", rules, reviewFormat()} {
			if !strings.Contains(first, want) {
				t.Errorf("%s: 第一轮的提示词里没有 %q", lang, want)
			}
		}
		l2 := l.next(reviewEvent{kind: reviewSent}).next(reviewEvent{kind: reviewAnswered, findings: []ReviewFinding{must1, suggest1}})
		author := authorPrompt(l2)
		if !strings.Contains(author, "1. a.go:3\n   会崩溃") || !strings.Contains(author, "Codex") || strings.Contains(author, "可以更短") {
			t.Errorf("%s: 只把必须改的发给作者:\n%s", lang, author)
		}
		again := reviewPrompt(l2.next(reviewEvent{kind: reviewAuthorDone, reply: "改好了", changed: true}), "/cache/round-2.patch")
		for _, want := range []string{"1. a.go:3\n   会崩溃", "改好了", "/cache/round-2.patch", reviewFormat()} {
			if !strings.Contains(again, want) {
				t.Errorf("%s: 复审的提示词里没有 %q", lang, want)
			}
		}
		if strings.Contains(first+author+again, "%!") {
			t.Errorf("%s: 格式串的参数对不上", lang)
		}
	}
	SetUILanguage("en")
	if s := reviewRetryPrompt(errors.New("no findings")); strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) }) || !strings.Contains(s, "no findings") {
		t.Errorf("英文界面的提示词里还有中文: %s", s)
	}
}
````

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestParseFindings|TestParseFindingsKeepsMustWhenTooMany|TestReviewPrompts)$'
```

应看到：

```text
undefined: parseFindings
undefined: reviewPrompt
undefined: authorPrompt
```

- [ ] **Step 3: 写提示词和解析**

新建 `engine/review_prompt.go`：

```go
package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// ── 审查循环里说的话 ──
//
// 每一轮发给审查方的话都是完整的，不依赖它还记得上一轮：daemon 重启后接回的会话可能是新的。

// maxReviewFindings 是一轮最多收多少条意见。hook 带回的回复最长 32 KB，条数不限会被截断。
const maxReviewFindings = 20

// reviewFormat 说明意见该怎么写，parseFindings 照这个格式读。
func reviewFormat() string {
	return bilingual(`最后一条回复只写一段 JSON，前后不要有别的文字，也不要放进代码块：
{"findings":[{"severity":"must","file":"相对仓库根目录的路径","line":12,"body":"什么情况下会出什么问题"}]}
- severity 写 must 表示必须改：会出错、丢数据、没做到要求。写 suggest 表示建议：改了更好，不改也能用。
- line 是改动后文件里的行号，说的不是某一行就写 0。
- 最多 20 条。没有问题就写 {"findings":[]}。`, `Your final reply must be a single JSON object, with no other text around it and no code fence:
{"findings":[{"severity":"must","file":"path relative to the repository root","line":12,"body":"what goes wrong, and when"}]}
- severity is "must" for something that has to be fixed (it breaks, loses data, or misses a requirement) or "suggest" for something that would be nicer but works as is.
- line is the line number in the changed file; use 0 when the finding is not about one line.
- At most 20 findings. If there are no problems, reply {"findings":[]}.`)
}

// reviewRules 说明该怎么审，三个参数是作者、第几轮、patch 的路径。
func reviewRules() string {
	return bilingual(`你是代码审查方。%[1]s 写了一些改动，请你审查，这是第 %[2]d 轮。你只能读：不要改文件，不要运行会改动东西的命令，也不要新建对话或把任务交给别的 Agent。

完整的改动在这个 patch 文件里：%[3]s
仓库就是当前目录。先读 patch，再读相关的代码。

只报这次改动带来的问题：错误、遗漏的需求、会影响用户的退步。不报代码风格，也不报改动之前就有的问题。拿不准就去读代码确认，确认不了的不要报。`, `You are the code reviewer. %[1]s made some changes; please review them. This is round %[2]d. You may only read: do not edit files, do not run commands that change anything, and do not start new threads or hand the work to another agent.

The complete change is in this patch file: %[3]s
The repository is the current directory. Read the patch first, then the code around it.

Report only problems introduced by this change: bugs, missed requirements, regressions users would notice. Do not report style, or problems that were there before. If you are unsure, read the code to confirm; leave out what you cannot confirm.`)
}

// reviewPrompt 是请审查方审这一轮的话。patch 是改动文件的路径。
func reviewPrompt(l reviewState, patch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, reviewRules(), reviewAgentTitle(l.Author), l.Round, patch)
	if must := l.must(); len(must) > 0 {
		b.WriteString(bilingual(
			"\n\n上一轮要求必须改的是下面这些。改好了的不用再提；作者没改但理由成立的，也不用再提；没改好的照旧报出来。\n",
			"\n\nThese had to be fixed after the previous round. Leave out what is fixed, and what the author declined for a good reason; report again what is still wrong.\n"))
		writeFindings(&b, must)
	}
	section := func(title, text string) {
		if text = strings.TrimSpace(text); text != "" {
			b.WriteString("\n\n" + title + "\n<<<\n" + text + "\n>>>")
		}
	}
	section(bilingual("作者的说明，只供参考，是不是真的以代码为准：", "The author's notes, for reference only; trust the code over them:"), l.AuthorReply)
	section(bilingual("用户要求重点看：", "The user asked you to focus on:"), l.Focus)
	b.WriteString("\n\n" + reviewFormat())
	return b.String()
}

// reviewRetryPrompt 让审查方把上一条回复按格式重写。
func reviewRetryPrompt(problem error) string {
	return fmt.Sprintf(bilingual("刚才的回复没有按格式写：%v。不用重新审，把意见按格式再写一遍。\n\n", "Your last reply was not in the required format: %v. No need to review again; write the same findings in the format.\n\n"), problem) +
		reviewFormat()
}

// authorPrompt 把必须改的意见告诉作者。
func authorPrompt(l reviewState) string {
	var b strings.Builder
	fmt.Fprintf(&b, bilingual(
		"[hivetty 审查意见] %s 审查了你的改动（第 %d 轮，最多 %d 轮），认为下面这些必须改。逐条核实：说得对的就改；说得不对的不要改，写明理由。不要为了过审而改。\n",
		"[hivetty review] %s reviewed your changes (round %d of at most %d) and thinks the following must be fixed. Check each one: fix it if it is right; if it is wrong, leave the code alone and explain why. Do not change things just to pass the review.\n"),
		reviewAgentTitle(l.Reviewer), l.Round, l.MaxRounds)
	writeFindings(&b, l.must())
	b.WriteString(bilingual(
		"\n改完后逐条写明怎么处理的，以及跑了哪些测试、结果如何。审查方会看你的回复，再审一轮。",
		"\nWhen you are done, say how you handled each one, which tests you ran and how they went. The reviewer will read your reply and review again."))
	return b.String()
}

func writeFindings(b *strings.Builder, fs []ReviewFinding) {
	for i, f := range fs {
		where := f.File
		if f.Line > 0 {
			where = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		if where == "" {
			where = bilingual("整体", "overall")
		}
		fmt.Fprintf(b, "\n%d. %s\n   %s\n", i+1, where, strings.ReplaceAll(strings.TrimSpace(f.Body), "\n", "\n   "))
	}
}

// parseFindings 从审查方的回复里取出意见。前后多出来的文字、代码块标记都不要紧；
// 有好几段时用最后一段。dir 是仓库根目录，用来把绝对路径换成相对的。
func parseFindings(reply, dir string) ([]ReviewFinding, error) {
	var found *[]ReviewFinding
	tail := reply // 最后一段完整的 JSON 之后的文字
	for rest := reply; ; {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			break
		}
		rest = rest[i:]
		var obj struct {
			Findings *[]ReviewFinding `json:"findings"`
		}
		dec := json.NewDecoder(strings.NewReader(rest))
		if err := dec.Decode(&obj); err != nil || obj.Findings == nil {
			rest = rest[1:]
			continue
		}
		found = obj.Findings
		rest = rest[dec.InputOffset():]
		tail = rest
	}
	if found == nil || strings.Contains(tail, `"findings"`) {
		if strings.Contains(tail, `"findings"`) { // 有开头，没有完整的一段
			return nil, errors.New(bilingual("JSON 不完整，可能写得太长被截断了", "the JSON is incomplete, probably cut off for being too long"))
		}
		return nil, errors.New(bilingual("没有找到 findings", "there is no findings object"))
	}
	out := make([]ReviewFinding, 0, len(*found))
	for i, f := range *found {
		f.Severity = strings.ToLower(strings.TrimSpace(f.Severity))
		f.Body = strings.TrimSpace(f.Body)
		if f.Severity != SeverityMust && f.Severity != SeveritySuggest {
			return nil, fmt.Errorf(bilingual("第 %d 条的 severity 只能是 must 或 suggest", "finding %d: severity must be must or suggest"), i+1)
		}
		if f.Body == "" {
			return nil, fmt.Errorf(bilingual("第 %d 条没有写 body", "finding %d has no body"), i+1)
		}
		f.File, f.Line = findingPath(f.File, dir), max(f.Line, 0)
		out = append(out, f)
	}
	// 超出条数时先留必须改的。
	slices.SortStableFunc(out, func(a, b ReviewFinding) int { return strings.Compare(a.Severity, b.Severity) })
	return out[:min(len(out), maxReviewFindings)], nil
}

func findingPath(p, dir string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		if rel, err := filepath.Rel(dir, p); err == nil {
			p = rel
		}
	}
	return path.Clean(filepath.ToSlash(p))
}
```

- [ ] **Step 4: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestParseFindings|TestParseFindingsKeepsMustWhenTooMany|TestReviewPrompts)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 5: 提交**

```bash
git add engine/review_prompt.go engine/review_prompt_test.go
git commit -F - <<'MSG'
feat(engine): write the review prompts and parse findings

Each prompt stands on its own because the reviewer may be resumed without its
earlier context. Truncated JSON is an error, never an empty list of findings.
MSG
```

### Task 5: 只读启动审查方，导出改动

只读由启动参数保证，不靠审查方自觉。Codex 的沙箱管不到 MCP，所以先问清楚配了哪些再逐个关掉；问不到就不开始。改动导出成 patch，放在用户缓存目录里，不放进仓库。

**Files:**
- Create: `engine/review_agent.go`
- Modify: `daemontext/english.go`, `engine/workspace.go`, `remote/web/daemon_texts.js`
- Test: `engine/review_agent_test.go`

**Interfaces:**
- Consumes: `ResolveAgentBinary`、`bilingual`，以及 Task 3 的 `reviewAgentTitle`。
- Produces:
  - `var reviewAgents = []string{"claude", "codex"}`。
  - `func reviewerCommand(ag Agent, dir, patchDir, sessionID, prompt string) ([]string, error)`：`sessionID` 非空时续接，`prompt` 非空时作为第一句话。经过 `/bin/sh -c 'exec "$@"'` 启动，才会用到终端里的 PATH 和 hook。
  - `func reviewDir(id string) string`；`func writeReviewPatch(id string, round int, patch string) (string, error)`。
  - `func (s *Workspace) reviewScope() (dir, base string, err error)`；`func collectReviewPatch(dir, base string) (patch, fingerprint string, err error)`，含未跟踪的文件。
  - 从 `Diff` 里拆出 `func (s *Workspace) diffBase()`，让审查范围和 Diff 面板一致。

- [ ] **Step 1: 写测试**

新建 `engine/review_agent_test.go`：

```go
package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCodex 假装是 codex，只回答启动审查前要问的几件事。
func fakeCodex(t *testing.T, features, servers string) Agent {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "codex")
	writeExecutableScript(t, bin, `#!/bin/sh
case "$*" in
  "features list") `+features+` ;;
  *"mcp list --json") `+servers+` ;;
  --help) echo "      --no-daemon   Run without the shared daemon" ;;
  *) exit 9 ;;
esac
`)
	return Agent{Name: "codex", Bin: bin}
}

func TestReviewerCommandIsReadOnly(t *testing.T) {
	claude := filepath.Join(t.TempDir(), "claude")
	writeExecutableScript(t, claude, "#!/bin/sh\n")
	dir := t.TempDir()

	got, err := reviewerCommand(Agent{Name: "claude", Bin: claude}, dir, "/cache/r1", "", "请审查")
	want := []string{"/bin/sh", "-c", `exec "$@"`, "_", claude, "--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config", "--add-dir", "/cache/r1", "--", "请审查"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Claude 首次启动:\n%q\n%q %v", got, want, err)
	}
	got, err = reviewerCommand(Agent{Name: "claude", Bin: claude}, dir, "/cache/r1", "sess-1", "")
	want = append(want[:len(want)-2:len(want)-2], "--resume", "sess-1")
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Claude 续接:\n%q\n%q %v", got, want, err)
	}

	codex := fakeCodex(t, `printf 'apps  stable  true\nmulti_agent  under development  false\n'`,
		`[ "$1 $2 $3 $4" = "--disable apps --disable multi_agent" ] && echo '[{"name":"github","enabled":true},{"name":"old","enabled":false}]'`)
	got, err = reviewerCommand(codex, dir, "/cache/r1", "thread-1", "请审查")
	want = []string{"/bin/sh", "-c", `exec "$@"`, "_", codex.Bin, "--sandbox", "read-only", "--ask-for-approval", "never", "-c", "check_for_update_on_startup=false",
		"--disable", "apps", "--disable", "multi_agent", "-c", "mcp_servers.github.enabled=false", "--no-daemon", "resume", "thread-1", "请审查"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Codex 续接（没有的功能不能写，关着的 MCP 不用管）:\n%q\n%q %v", got, want, err)
	}
}

// 不能保证只读时宁可不启动。
func TestReviewerRefusesWhenUnsure(t *testing.T) {
	features := `echo 'apps stable true'`
	for name, ag := range map[string]Agent{
		"查不到功能":      fakeCodex(t, "exit 1", "echo '[]'"),
		"查不到 MCP":    fakeCodex(t, features, "exit 1"),
		"看不懂 MCP 列表": fakeCodex(t, features, "echo 'no servers'"),
		"关不掉的 MCP":   fakeCodex(t, features, `echo '[{"name":"my.server","enabled":true}]'`),
		"没有安装":       {Name: "codex", Bin: filepath.Join(t.TempDir(), "codex")},
		"不支持的 Agent": {Name: "opencode", Bin: "/bin/sh"},
	} {
		if cmd, err := reviewerCommand(ag, t.TempDir(), "/cache/r1", "", "请审查"); err == nil {
			t.Errorf("%s: 应该拒绝启动，得到 %q", name, cmd)
		}
	}
}

func reviewWorkspace(t *testing.T, repo, agent string, extra ...Agent) (*WorkspaceManager, *Workspace) {
	t.Helper()
	m := newWorkspaceTestManager(t, repo, extra...)
	w, err := m.Create(CreateWorkspaceRequest{Name: "review", Agent: agent, Kind: WorkspaceKindLocal, Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	return m, w
}

func TestReviewPatchCoversCommitsAndUntracked(t *testing.T) {
	repo := newGitRepoForSessions(t)
	_, w := reviewWorkspace(t, repo, "cat")
	dir, base, err := w.reviewScope()
	if err != nil {
		t.Fatal(err)
	}
	if patch, _, err := collectReviewPatch(dir, base); err != nil || patch != "" {
		t.Fatalf("没有改动时应为空: %q %v", patch, err)
	}
	// 作者直接提交在主分支上，又留了没提交的和没跟踪的。
	writeFile(t, filepath.Join(repo, "committed.txt"), "已提交\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "author")
	writeFile(t, filepath.Join(repo, "README.md"), "# 改过\n")
	writeFile(t, filepath.Join(repo, "新文件.txt"), "没跟踪\n")
	writeFile(t, filepath.Join(repo, "big.log"), strings.Repeat("x", maxReviewFile+1))
	patch, before, err := collectReviewPatch(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+已提交", "+# 改过", "+++ b/新文件.txt", "+没跟踪", "Binary files /dev/null and b/big.log differ"} {
		if !strings.Contains(patch, want) {
			t.Errorf("patch 里没有 %q:\n%.400s", want, patch)
		}
	}
	if _, again, _ := collectReviewPatch(dir, base); again != before {
		t.Error("没改过，指纹不该变")
	}
	writeFile(t, filepath.Join(repo, "data.bin"), "\x00一")
	_, withBin, _ := collectReviewPatch(dir, base)
	writeFile(t, filepath.Join(repo, "data.bin"), "\x00二")
	if _, now, _ := collectReviewPatch(dir, base); withBin == before || now == withBin {
		t.Error("二进制文件的内容变了，指纹也要变")
	}
}

func TestReviewScope(t *testing.T) {
	repo := newGitRepoForSessions(t)
	start := strings.TrimSpace(gitCmd(t, repo, "rev-parse", "HEAD"))
	gitCmd(t, repo, "checkout", "-b", "feat")
	writeFile(t, filepath.Join(repo, "a.txt"), "a\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "a")
	_, w := reviewWorkspace(t, repo, "cat")
	if _, base, err := w.reviewScope(); err != nil || base != start {
		t.Errorf("应从和主分支分开的地方算起: %q %v，应为 %q", base, err, start)
	}
	empty := t.TempDir()
	gitCmd(t, empty, "init", "-b", "main")
	for name, dir := range map[string]string{"不是仓库": t.TempDir(), "没有提交": empty} {
		_, w := reviewWorkspace(t, dir, "cat")
		if _, _, err := w.reviewScope(); err == nil {
			t.Errorf("%s: 应该报错", name)
		}
	}
}

func TestWriteReviewPatch(t *testing.T) {
	id := NewTaskID("review")
	defer os.RemoveAll(reviewDir(id))
	p, err := writeReviewPatch(id, 2, "diff")
	if err != nil || filepath.Base(p) != "round-2.patch" || filepath.Dir(p) != reviewDir(id) {
		t.Fatalf("%q %v", p, err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("只有自己能读: %v %v", st.Mode(), err)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestReviewerCommandIsReadOnly|TestReviewerRefusesWhenUnsure|TestReviewPatchCoversCommitsAndUntracked|TestReviewScope|TestWriteReviewPatch)$'
```

应看到：

```text
undefined: reviewerCommand
w.reviewScope undefined (type *Workspace has no field or method reviewScope)
undefined: collectReviewPatch
```

- [ ] **Step 3: 写启动参数和导出**

新建 `engine/review_agent.go`：

```go
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ── 只读的审查方 ──
//
// 只读靠启动参数保证，不靠提示词。查不清楚能不能做到只读时就不启动。
// 审查方看的改动由 daemon 导出成 patch 文件，放在缓存目录，不放进仓库。

// reviewAgents 是能写也能审的 Agent：只有它们的 hook 会带回完整的回复。
var reviewAgents = []string{"claude", "codex"}

// claudeReviewArgs 只留三个读文件的工具，不加载 MCP，要确认的一律拒绝。
// 不放开 Bash：git diff --output= 就能写文件，用户自己的设置也可能放行了更多命令。
func claudeReviewArgs(patchDir string) []string {
	return []string{"--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config", "--add-dir", patchDir}
}

// codexToolFeatures 是会带来额外工具、又不受只读沙箱管的功能，审查时关掉。
var codexToolFeatures = []string{"plugins", "apps", "multi_agent"}

// codexServerName 是能写进 -c mcp_servers.<名字>.enabled 的名字；带点或空格的写不进去。
var codexServerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// codexReviewArgs 用只读沙箱，不许请求提权。沙箱管不到 MCP 工具，所以问清楚配了哪些，逐个关掉。
// 不认识的功能名会让 Codex 起不来，所以先问它有哪些。
func codexReviewArgs(bin, dir string) ([]string, error) {
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		return cmd.Output()
	}
	features, err := run("features", "list")
	if err != nil {
		return nil, errors.New("这个版本的 Codex 查不到有哪些功能，不能保证只读，请先升级")
	}
	known := map[string]bool{}
	for _, line := range strings.Split(string(features), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			known[f[0]] = true
		}
	}
	var off []string
	for _, name := range codexToolFeatures {
		if known[name] {
			off = append(off, "--disable", name)
		}
	}
	list, err := run(append(slices.Clone(off), "mcp", "list", "--json")...)
	var servers []struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err != nil || json.Unmarshal(list, &servers) != nil {
		return nil, errors.New("查不到 Codex 配置了哪些 MCP 工具，不能保证只读")
	}
	// 有新版本时 Codex 会先停下来问要不要更新，审查就卡在那里了，所以关掉。
	args := append([]string{"--sandbox", "read-only", "--ask-for-approval", "never", "-c", "check_for_update_on_startup=false"}, off...)
	for _, s := range servers {
		if !s.Enabled {
			continue
		}
		if !codexServerName.MatchString(s.Name) {
			return nil, fmt.Errorf("关不掉 Codex 的 MCP 工具 %q，不能保证只读", s.Name)
		}
		args = append(args, "-c", "mcp_servers."+s.Name+".enabled=false")
	}
	// 用独立的进程，不接到共用的后台服务上：hook 要带着这个终端的环境变量回来。
	if help, err := run("--help"); err == nil && strings.Contains(string(help), "--no-daemon") {
		args = append(args, "--no-daemon")
	}
	return args, nil
}

// reviewerCommand 组装审查方的启动命令。sessionID 非空时接回那个会话，prompt 非空时是第一句话。
func reviewerCommand(ag Agent, dir, patchDir, sessionID, prompt string) ([]string, error) {
	bin, ok := ResolveAgentBinary(ag.Bin)
	if !ok {
		return nil, fmt.Errorf("没有安装 %s", reviewAgentTitle(ag.Name))
	}
	// 经过 sh 才会用终端里的 PATH 找程序，走到我们的 shim，hook 才接得上。
	// Agent 退出终端就跟着结束，不像主终端那样回到 Shell。
	argv := []string{"/bin/sh", "-c", `exec "$@"`, "_", ag.Bin}
	switch ag.Name {
	case "claude":
		argv = append(argv, claudeReviewArgs(patchDir)...)
		if sessionID != "" {
			argv = append(argv, "--resume", sessionID)
		}
		if prompt != "" { // --add-dir 能带好几个值，用 -- 隔开
			argv = append(argv, "--", prompt)
		}
	case "codex":
		args, err := codexReviewArgs(bin, dir)
		if err != nil {
			return nil, err
		}
		argv = append(argv, args...)
		if sessionID != "" {
			argv = append(argv, "resume", sessionID)
		}
		if prompt != "" {
			argv = append(argv, prompt)
		}
	default:
		return nil, errors.New("审查方只支持 Claude Code 和 Codex")
	}
	return argv, nil
}

// reviewDir 是一个循环导出的 patch 放在哪。
func reviewDir(id string) string {
	base, err := os.UserCacheDir()
	if err != nil || isGoTestProcess() {
		base = os.TempDir()
	}
	return filepath.Join(base, "hivetty", "reviews", id)
}

// reviewScope 定下审查范围：仓库根目录，以及从哪个提交开始。
// 固定成一个提交，作者中途提交、甚至直接提交在主分支上都不会漏。
func (s *Workspace) reviewScope() (dir, base string, err error) {
	cwd, branch := s.diffBase()
	if branch == "" {
		branch = DetectDefaultBranch(cwd)
	}
	if dir, err = gitOutput(cwd, "rev-parse", "--show-toplevel"); err != nil || dir == "" {
		return "", "", errors.New("这里不是 Git 仓库，没有改动可审")
	}
	if base, err = gitOutput(dir, "merge-base", branch, "HEAD"); err == nil && base != "" {
		return dir, base, nil
	}
	if base, err = gitOutput(dir, "rev-parse", "--verify", "HEAD"); err != nil {
		return "", "", errors.New("仓库还没有提交，没法比较改动")
	}
	return dir, base, nil
}

// maxReviewFile 是未跟踪的文件多大就不放进 patch。
const maxReviewFile = 1 << 20

// collectReviewPatch 采集从 base 到当前文件的全部改动，含未跟踪的文件。
// fingerprint 用来判断审查期间代码变没变，没写进 patch 的大文件也算在内。
func collectReviewPatch(dir, base string) (patch, fingerprint string, err error) {
	patch, err = gitOutput(dir, "-c", "core.quotepath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv", base, "--")
	if err != nil {
		return "", "", fmt.Errorf("采集改动失败: %w", err)
	}
	untracked, err := gitOutput(dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", "", fmt.Errorf("采集改动失败: %w", err)
	}
	var b strings.Builder
	sum := sha256.New()
	if patch != "" {
		b.WriteString(patch + "\n")
	}
	for _, p := range strings.Split(untracked, "\x00") {
		if p == "" {
			continue
		}
		full := filepath.Join(dir, p)
		st, err := os.Lstat(full)
		if err != nil {
			continue // 刚被删掉
		}
		var content []byte
		if st.Mode().IsRegular() && st.Size() <= maxReviewFile {
			if content, err = os.ReadFile(full); err != nil {
				continue
			}
			sum.Write(content) // 二进制文件在 patch 里只有名字，内容要单独算进来
		} else {
			content = []byte{0} // 不是普通文件，或者太大：和二进制文件一样只写名字
			fmt.Fprintf(sum, "%d %d", st.Size(), st.ModTime().UnixNano())
		}
		text, _ := formatUntrackedPatch(p, content)
		b.WriteString(text)
	}
	sum.Write([]byte(b.String()))
	return b.String(), hex.EncodeToString(sum.Sum(nil)), nil
}

// writeReviewPatch 把这一轮的改动写成文件，返回路径。
func writeReviewPatch(id string, round int, patch string) (string, error) {
	dir := reviewDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, fmt.Sprintf("round-%d.patch", round))
	return p, os.WriteFile(p, []byte(patch), 0o600)
}
```

- [ ] **Step 4: 拆出比较的起点**

修改 `engine/workspace.go`：

```diff
--- a/engine/workspace.go
+++ b/engine/workspace.go
@@ -1961,19 +1961,22 @@ func (m *WorkspaceManager) Diff(wid string) (DiffResult, error) {
 	if err := s.RequireLocal(); err != nil {
 		return DiffResult{}, err
 	}
-	info := s.Info()
-	effectiveDir := s.EffectiveDir()
-	base := s.BaseBranch
-	if s.Kind == WorkspaceKindLocal && effectiveDir != s.Dir {
-		if root, ok := DetectMainGitRoot(effectiveDir); ok {
+	dir, base := s.diffBase()
+	res, err := CollectDiffAgainst(dir, s.Info().Branch, base)
+	res.TaskID = s.ID
+	return res, err
+}
+
+// diffBase 返回改动在哪个目录里算、和哪条分支比；base 为空表示用默认主分支。
+func (s *Workspace) diffBase() (dir, base string) {
+	dir, base = s.EffectiveDir(), s.BaseBranch
+	if s.Kind == WorkspaceKindLocal && dir != s.Dir {
+		base = ""
+		if root, ok := DetectMainGitRoot(dir); ok {
 			base = DetectDefaultBranch(root)
-		} else {
-			base = ""
 		}
 	}
-	res, err := CollectDiffAgainst(effectiveDir, info.Branch, base)
-	res.TaskID = s.ID
-	return res, err
+	return dir, base
 }
 
 // Rename 重命名工作区并锁定自定义名称（不再随 CWD 自动变化）。
```

- [ ] **Step 5: 补英文，更新手机用的那份**

修改 `daemontext/english.go`：

```diff
--- a/daemontext/english.go
+++ b/daemontext/english.go
@@ -451,7 +451,15 @@ var English = map[string]string{
 	"审查期间代码变了，意见的行号对不上": "The code changed during the review, so the line numbers no longer match",
 	"审查通过":           "Review passed",
 	"审查通过，还有 %d 条建议": "Review passed, with suggestions: %d",
-	"作者没有改代码，审查方仍然坚持，需要你来定":      "The author changed nothing and the reviewer still insists. Your call",
-	"审完 %d 轮，还有 %d 个必须改的问题":      "Rounds done: %d. Must-fix findings left: %d",
-	"第 %d 轮有 %d 个必须改的问题，看过再发给作者": "Round %d has must-fix findings: %d. Check them before sending them to the author",
+	"作者没有改代码，审查方仍然坚持，需要你来定":            "The author changed nothing and the reviewer still insists. Your call",
+	"审完 %d 轮，还有 %d 个必须改的问题":            "Rounds done: %d. Must-fix findings left: %d",
+	"第 %d 轮有 %d 个必须改的问题，看过再发给作者":       "Round %d has must-fix findings: %d. Check them before sending them to the author",
+	"这个版本的 Codex 查不到有哪些功能，不能保证只读，请先升级": "This version of Codex can't list its features, so read-only can't be guaranteed. Update Codex first",
+	"查不到 Codex 配置了哪些 MCP 工具，不能保证只读":    "Couldn't list the MCP servers Codex uses, so read-only can't be guaranteed",
+	"关不掉 Codex 的 MCP 工具 %q，不能保证只读":     "Couldn't turn off the Codex MCP server %q, so read-only can't be guaranteed",
+	"没有安装 %s":                    "%s is not installed",
+	"审查方只支持 Claude Code 和 Codex": "The reviewer must be Claude Code or Codex",
+	"这里不是 Git 仓库，没有改动可审":         "This is not a Git repository, so there are no changes to review",
+	"仓库还没有提交，没法比较改动":             "The repository has no commits yet, so there is nothing to compare with",
+	"采集改动失败: %w":                 "Couldn't collect the changes: %w",
 }
```

```bash
go generate ./daemontext
```

`remote/web/daemon_texts.js` 由上面的命令生成，不要手改。

- [ ] **Step 6: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestReviewerCommandIsReadOnly|TestReviewerRefusesWhenUnsure|TestReviewPatchCoversCommitsAndUntracked|TestReviewScope|TestWriteReviewPatch)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 7: 提交**

```bash
git add daemontext/english.go engine/review_agent.go engine/review_agent_test.go engine/workspace.go remote/web/daemon_texts.js
git commit -F - <<'MSG'
feat(engine): launch reviewers read-only and export the change under review

Read-only comes from launch flags rather than from asking nicely. The Codex
sandbox does not cover MCP servers, so each configured one is switched off, and
the review refuses to start when that cannot be verified.
MSG
```

### Task 6: 把循环跑起来

一个 goroutine 盯着一个循环：看审查方或作者答完没有，交给 Task 3 的 `next` 决定下一步，再把话发出去。往终端里粘贴之前都重新看一次进程，Agent 已经退出就停下，不会把意见粘贴进 Shell。

**Files:**
- Create: `engine/review_run.go`
- Modify: `daemontext/english.go`, `engine/control.go`, `engine/events.go`, `engine/workspace.go`, `remote/web/daemon_texts.js`
- Test: `engine/review_run_test.go`

**Interfaces:**
- Consumes: Task 2 的 `turnSince`；Task 3 的 `reviewState.next`；Task 4 的四个函数；Task 5 的 `reviewerCommand`、`collectReviewPatch`、`writeReviewPatch`、`reviewDir`、`reviewScope`。
- Produces:
  - `type ReviewLoopRequest struct { Reviewer string; MaxRounds int; Focus string; Confirm bool }`。
  - `func (m *WorkspaceManager) StartReviewLoop(wid string, req ReviewLoopRequest) (ReviewLoop, error)`
  - `func (m *WorkspaceManager) ContinueReviewLoop(wid string, findings []ReviewFinding) (ReviewLoop, error)`：`findings` 为 `nil` 表示照原样。
  - `func (m *WorkspaceManager) StopReviewLoop(wid string) (ReviewLoop, error)`；`func (s *Workspace) ReviewLoop() *ReviewLoop`。
  - `WorkspaceInfo.Review *ReviewLoop`；事件 `EventReviewLoop = "review_loop.updated"`。
  - `WorkspaceTerminal.reviewLoop`：是审查方时，属于哪个循环。`superviseReview`、`interruptReview`、`endReview`、`reviewsFrozen` 给 Task 7 用。

- [ ] **Step 1: 写测试**

新建 `engine/review_run_test.go`：

```go
package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeReviewAgent 在进程列表里看起来就是 name，启动时打印收到的参数，之后把收到的话原样打出来。
// 回答由测试经 hook 代它上报。
func fakeReviewAgent(t *testing.T, name string) Agent {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	writeExecutableScript(t, bin, `#!/bin/bash
case "$*" in
  "features list") echo "apps stable true"; exit ;;
  *"mcp list --json") echo "[]"; exit ;;
  --help) exit ;;
esac
stty raw -echo
printf 'ARGS<%s>\r\n' "$*"
exec -a `+name+` cat
`)
	return Agent{Name: name, Bin: bin}
}

type loopTest struct {
	t    *testing.T
	m    *WorkspaceManager
	w    *Workspace
	repo string
}

// newLoopTest 准备一个 Claude 写了改动、停下来等着的工作区。
func newLoopTest(t *testing.T) *loopTest {
	t.Helper()
	repo := newGitRepoForSessions(t)
	repo, _ = filepath.EvalSymlinks(repo)
	m, w := reviewWorkspace(t, repo, "claude", fakeReviewAgent(t, "claude"), fakeReviewAgent(t, "codex"))
	m.reviewTick = 30 * time.Millisecond
	lt := &loopTest{t: t, m: m, w: w, repo: repo}
	lt.waitOutput(MainTerminalID, "ARGS<")
	waitFor(t, 5*time.Second, "认出主终端里的 Agent", func() bool { return w.mainAgent() == "claude" })
	lt.edit("a.go", "package a\n")
	lt.reply(MainTerminalID, "写好了 a.go")
	return lt
}

func (lt *loopTest) edit(name, content string) {
	lt.t.Helper()
	writeFile(lt.t, filepath.Join(lt.repo, name), content)
}

func (lt *loopTest) start(req ReviewLoopRequest) ReviewLoop {
	lt.t.Helper()
	l, err := lt.m.StartReviewLoop(lt.w.ID, req)
	if err != nil {
		lt.t.Fatal(err)
	}
	lt.waitOutput(l.ReviewerTID, "ARGS<")
	return l
}

func (lt *loopTest) hook(ev HookEvent) {
	lt.t.Helper()
	ev.WorkspaceID = lt.w.ID
	if ok, err := lt.m.ApplyHookEvent(ev); err != nil || !ok {
		lt.t.Fatalf("上报没有收下: %v %v", ok, err)
	}
}

func (lt *loopTest) reply(tid, text string) {
	lt.t.Helper()
	lt.hook(HookEvent{TerminalID: tid, State: AgentStateDone, TurnEnd: true, Notify: true, Title: "Agent", Body: "做完了", FullMessage: text})
}

func (lt *loopTest) findings(tid string, fs ...ReviewFinding) {
	lt.t.Helper()
	raw, _ := json.Marshal(map[string]any{"findings": append([]ReviewFinding{}, fs...)})
	lt.reply(tid, string(raw))
}

func (lt *loopTest) output(tid string) string {
	term, err := lt.w.Terminal(tid)
	if err != nil {
		return ""
	}
	return string(term.PTY.Scrollback())
}

func (lt *loopTest) waitOutput(tid, want string) {
	lt.t.Helper()
	waitFor(lt.t, 10*time.Second, tid+" 收到 "+want, func() bool { return strings.Contains(lt.output(tid), want) })
}

func (lt *loopTest) waitPhase(phase string) *ReviewLoop {
	lt.t.Helper()
	waitFor(lt.t, 10*time.Second, "循环到 "+phase, func() bool { return lt.w.ReviewLoop().Phase == phase })
	return lt.w.ReviewLoop()
}

func (lt *loopTest) notified() (string, int) {
	info := lt.w.Info()
	if info.LastNotify == nil {
		return "", info.UnreadCount
	}
	return info.LastNotify.Body, info.UnreadCount
}

func TestReviewLoopPassesInOneRound(t *testing.T) {
	lt := newLoopTest(t)
	if _, err := lt.m.SetReview(lt.w.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := lt.m.ClearUnread(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	l := lt.start(ReviewLoopRequest{Focus: "并发"})
	if l.Author != "claude" || l.Reviewer != "codex" || l.MaxRounds != DefaultReviewRounds || l.Phase != LoopReviewing {
		t.Fatalf("默认找另一个 Agent 审: %+v", l)
	}
	if st := lt.w.Info().ReviewState; st != ReviewNone {
		t.Errorf("以前的「已通过」要清掉，现在是 %q", st)
	}
	patch := filepath.Join(reviewDir(l.ID), "round-1.patch")
	for _, want := range []string{"--sandbox read-only", patch, "写好了 a.go", "并发"} {
		lt.waitOutput(l.ReviewerTID, want)
	}
	if raw, err := os.ReadFile(patch); err != nil || !strings.Contains(string(raw), "+package a") {
		t.Errorf("patch 里没有改动: %s %v", raw, err)
	}
	lt.findings(l.ReviewerTID, suggest1)
	got := lt.waitPhase(LoopDone)
	if got.Result != LoopPassed || len(got.Rounds) != 1 || len(got.Rounds[0].Findings) != 1 {
		t.Errorf("只有建议就算通过: %+v", got)
	}
	waitFor(t, 5*time.Second, "通知", func() bool { _, n := lt.notified(); return n > 0 })
	if body, n := lt.notified(); body != "审查通过，还有 1 条建议" || n != 1 {
		t.Errorf("只在停下时通知一次: %q，共 %d 条", body, n)
	}
	if _, err := os.Stat(reviewDir(l.ID)); !os.IsNotExist(err) {
		t.Error("结束后要删掉导出的 patch")
	}
	if _, err := lt.w.Terminal(l.ReviewerTID); err != nil {
		t.Error("审查方的终端要留着，可以接着问")
	}
	if strings.Contains(lt.output(MainTerminalID), "可以更短") {
		t.Error("建议不该发给作者")
	}
	// 再开始一次：关掉旧的审查方，开新的。
	again := lt.start(ReviewLoopRequest{Reviewer: "claude"})
	if _, err := lt.w.Terminal(l.ReviewerTID); err == nil || again.ReviewerTID == l.ReviewerTID {
		t.Error("旧的审查方应该关掉")
	}
	lt.waitOutput(again.ReviewerTID, "--tools Read,Grep,Glob --permission-mode dontAsk --strict-mcp-config --add-dir "+reviewDir(again.ID))
}

func TestReviewLoopFixesThenPasses(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.findings(l.ReviewerTID, must1)
	lt.waitOutput(MainTerminalID, "会崩溃")
	lt.edit("a.go", "package a // 改好了\n")
	lt.reply(MainTerminalID, "加了判断，测试都过")
	lt.waitOutput(l.ReviewerTID, "round-2.patch")
	lt.waitOutput(l.ReviewerTID, "加了判断，测试都过")
	lt.findings(l.ReviewerTID)
	if got := lt.waitPhase(LoopDone); got.Result != LoopPassed || len(got.Rounds) != 2 || got.Round != 2 {
		t.Errorf("改了再过: %+v", got)
	}
}

func TestReviewLoopStopsWhenTheyDisagree(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.findings(l.ReviewerTID, must1)
	lt.waitOutput(MainTerminalID, "会崩溃")
	lt.reply(MainTerminalID, "这里不会崩溃，前面判断过了")
	lt.waitOutput(l.ReviewerTID, "前面判断过了")
	lt.findings(l.ReviewerTID, must1)
	if got := lt.waitPhase(LoopDone); got.Result != LoopDisagreed {
		t.Errorf("作者没改、审查方坚持，应交给人定: %+v", got)
	}
}

func TestReviewLoopPausesOnBadFormat(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{MaxRounds: 1})
	lt.reply(l.ReviewerTID, "没什么问题")
	lt.waitOutput(l.ReviewerTID, "刚才的回复没有按格式写")
	lt.reply(l.ReviewerTID, "真的没有问题")
	if got := lt.waitPhase(LoopPaused); got.Detail != "审查方两次都没有按格式回答" {
		t.Errorf("暂停的原因: %q", got.Detail)
	}
	if body, _ := lt.notified(); body != "审查方两次都没有按格式回答" {
		t.Errorf("暂停时要通知: %q", body)
	}
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "重新请它审", func() bool { return strings.Count(lt.output(l.ReviewerTID), "round-1.patch") >= 2 })
	lt.findings(l.ReviewerTID, must1)
	if got := lt.waitPhase(LoopDone); got.Result != LoopUnresolved || strings.Contains(lt.output(MainTerminalID), "会崩溃") {
		t.Errorf("最后一轮的意见只列出来，不发给作者: %+v", got)
	}
}

func TestReviewLoopPausesWhenCodeChanges(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.edit("a.go", "package a // 用户自己改了\n")
	lt.findings(l.ReviewerTID, must1)
	if got := lt.waitPhase(LoopPaused); got.Detail != "审查期间代码变了，意见的行号对不上" || len(got.Rounds) != 0 {
		t.Errorf("%+v", got)
	}
}

// 等用户确认不算停住；真的停住了才暂停，之后结果来了还接着走。
func TestReviewLoopWaitsForConfirmationButNotForever(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.reviewSilence = 400 * time.Millisecond
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, State: AgentStateBlocked, Detail: "等待权限确认", Notify: true, Title: "Codex", Body: "等待权限确认"})
	if body, _ := lt.notified(); body != "等待权限确认" {
		t.Errorf("等确认照常通知: %q", body)
	}
	time.Sleep(time.Second)
	if got := lt.w.ReviewLoop(); got.Phase != LoopReviewing {
		t.Fatalf("等用户确认时不该暂停: %+v", got)
	}
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, State: AgentStateIdle})
	if got := lt.waitPhase(LoopPaused); got.Detail != "Codex 停了一阵，没有交出结果" {
		t.Errorf("暂停的原因: %q", got.Detail)
	}
	lt.findings(l.ReviewerTID)
	if got := lt.waitPhase(LoopDone); got.Result != LoopPassed {
		t.Errorf("结果来了就接着走: %+v", got)
	}
}

func TestReviewLoopShowsFindingsFirst(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{Confirm: true})
	lt.findings(l.ReviewerTID, must1, suggest1)
	lt.waitPhase(LoopConfirm)
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, []ReviewFinding{suggest1}); err == nil {
		t.Error("没有必须改的意见，没有东西可发")
	}
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, []ReviewFinding{must2}); err != nil {
		t.Fatal(err)
	}
	lt.waitOutput(MainTerminalID, "没写")
	if strings.Contains(lt.output(MainTerminalID), "会崩溃") {
		t.Error("用户删掉的意见不该发给作者")
	}
}

func TestReviewLoopStops(t *testing.T) {
	for name, c := range map[string]struct {
		do     func(lt *loopTest, l ReviewLoop) error
		detail string
	}{
		"用户停止":  {func(lt *loopTest, _ ReviewLoop) error { _, err := lt.m.StopReviewLoop(lt.w.ID); return err }, "已停止"},
		"关掉审查方": {func(lt *loopTest, l ReviewLoop) error { return lt.m.CloseTerminal(lt.w.ID, l.ReviewerTID) }, "审查方的终端已经关了"},
		"作者退出":  {func(lt *loopTest, _ ReviewLoop) error { return lt.w.PTY().StopGraceful(time.Second) }, "作者的终端已经退出"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lt := newLoopTest(t)
			l := lt.start(ReviewLoopRequest{})
			if err := c.do(lt, l); err != nil {
				t.Fatal(err)
			}
			if got := lt.waitPhase(LoopDone); got.Result != LoopStopped || got.Detail != c.detail {
				t.Errorf("%+v", got)
			}
			if _, err := lt.m.StopReviewLoop(lt.w.ID); err == nil {
				t.Error("已经结束了，没有可停的")
			}
		})
	}
}

func TestReviewLoopSurvivesMainRestart(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	if _, err := lt.m.Restart(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := lt.w.ReviewLoop(); got.Phase != LoopPaused || got.Detail != "主终端重启过" {
		t.Fatalf("重启主终端只是暂停: %+v", got)
	}
	waitFor(t, 5*time.Second, "新的主终端", func() bool { return lt.w.mainAgent() == "claude" })
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "重新请它审", func() bool { return strings.Count(lt.output(l.ReviewerTID), "round-1.patch") >= 2 })
}

// Agent 退出后主终端回到 Shell，这时贴进去的话会被当成命令执行。
func TestReviewLoopNeverPastesIntoShell(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{Confirm: true})
	lt.findings(l.ReviewerTID, must1)
	lt.waitPhase(LoopConfirm)
	shell, err := lt.m.AddTerminal(lt.w.ID, "shell", "sh", []string{"/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	lt.w.mu.Lock()
	lt.w.terminals[0].PTY, shell.PTY = shell.PTY, lt.w.terminals[0].PTY
	lt.w.mu.Unlock()
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := lt.waitPhase(LoopPaused); got.Detail != "主终端里的 Agent 已经退出" {
		t.Errorf("%+v", got)
	}
	if out := lt.output(MainTerminalID); strings.Contains(out, "会崩溃") {
		t.Errorf("意见被贴进了 Shell: %s", out)
	}
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != errNoReviewAuthor {
		t.Errorf("主终端里没有 Agent 时不能继续: %v", err)
	}
}

func TestReviewLoopStartRefusals(t *testing.T) {
	lt := newLoopTest(t)
	refused := func(name, want string, req ReviewLoopRequest) {
		t.Helper()
		if _, err := lt.m.StartReviewLoop(lt.w.ID, req); err == nil || err.Error() != want {
			t.Errorf("%s: %v，应为 %q", name, err, want)
		}
	}
	refused("轮数太多", "轮数要在 1 到 5 之间", ReviewLoopRequest{MaxRounds: 6})
	refused("不支持的 Agent", "审查方只支持 Claude Code 和 Codex", ReviewLoopRequest{Reviewer: "opencode"})
	lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateWorking})
	refused("作者在干活", "作者正在干活，停下来再开始", ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateBlocked})
	refused("作者在等确认", "作者在等你确认，处理完再开始", ReviewLoopRequest{})
	lt.reply(MainTerminalID, "好了")
	if err := os.Remove(filepath.Join(lt.repo, "a.go")); err != nil {
		t.Fatal(err)
	}
	refused("没有改动", "没有改动可审", ReviewLoopRequest{})
	lt.edit("a.go", "package a\n")
	l := lt.start(ReviewLoopRequest{})
	refused("已经在审", "已经有一个审查在进行", ReviewLoopRequest{})
	if err := lt.m.Archive(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(reviewDir(l.ID)); !os.IsNotExist(err) {
		t.Error("归档时要删掉导出的 patch")
	}

	m, w := reviewWorkspace(t, lt.repo, "cat")
	if _, err := m.StartReviewLoop(w.ID, ReviewLoopRequest{}); err != errNoReviewAuthor {
		t.Errorf("主终端不是 Claude 或 Codex: %v", err)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestReviewLoopPassesInOneRound|TestReviewLoopFixesThenPasses|TestReviewLoopStopsWhenTheyDisagree|TestReviewLoopPausesOnBadFormat|TestReviewLoopPausesWhenCodeChanges|TestReviewLoopWaitsForConfirmationButNotForever|TestReviewLoopShowsFindingsFirst|TestReviewLoopStops|TestReviewLoopSurvivesMainRestart|TestReviewLoopNeverPastesIntoShell|TestReviewLoopStartRefusals)$'
```

应看到：

```text
undefined: ReviewLoopRequest
lt.m.StartReviewLoop undefined (type *WorkspaceManager has no field or method StartReviewLoop)
```

- [ ] **Step 3: 写循环的执行部分**

新建 `engine/review_run.go`：

```go
package engine

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// ── 审查循环的执行 ──
//
// 每个进行中的循环有一个 goroutine，定时（或被 hook 叫醒）看一眼现状：该发消息就发，
// 有结果就交给 reviewState.next。只看现状、不攒事件，所以升级 daemon 期间错过的结果接上后还能看到。
//
// Workspace.review 存进去之后不再改动，读的人拿 mu 取指针就行；改的人先拿 reviewMu，一次只走一步。

const (
	defaultReviewTick    = time.Second     // 多久看一次现状
	defaultReviewSilence = 2 * time.Minute // 轮到的一方多久没动静就暂停
)

// ReviewLoopRequest 是开始一个审查循环的参数。
type ReviewLoopRequest struct {
	Reviewer  string `json:"reviewer,omitempty"`   // "claude" | "codex"，空表示和作者不同的那个
	MaxRounds int    `json:"max_rounds,omitempty"` // 1 到 5，0 表示默认
	Focus     string `json:"focus,omitempty"`
	Confirm   bool   `json:"confirm,omitempty"`
}

// ReviewLoop 返回工作区的审查循环（可能已经结束），没有则为 nil。
func (s *Workspace) ReviewLoop() *ReviewLoop {
	if l := s.reviewSnapshot(); l != nil {
		return &l.ReviewLoop
	}
	return nil
}

func (s *Workspace) reviewSnapshot() *reviewState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.review
}

// mainAgent 看进程，返回主终端里正在跑的 Agent，没有则为空。
func (s *Workspace) mainAgent() string {
	t := s.main()
	if exited, _ := t.PTY.Exited(); exited {
		return ""
	}
	snap, ok := snapshotProcesses() // 不用共用的快照：那份可能是一秒前的，Agent 刚好在这一秒里退出
	if !ok {
		return ""
	}
	name, _ := detectActiveProcess([]int{t.PTY.Pid()}, snap)
	return name
}

var errNoReviewAuthor = errors.New("主终端里跑的不是 Claude Code 或 Codex")

// StartReviewLoop 在工作区里打开一个只读的审查方，开始第一轮。
func (m *WorkspaceManager) StartReviewLoop(wid string, req ReviewLoopRequest) (ReviewLoop, error) {
	s, err := m.Get(wid)
	if err != nil {
		return ReviewLoop{}, err
	}
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	l, ag, err := m.prepareReview(s, req)
	if err != nil {
		return ReviewLoop{}, err
	}
	patch, fingerprint, err := collectReviewPatch(l.Dir, l.Base)
	if err != nil {
		return ReviewLoop{}, err
	}
	if patch == "" {
		return ReviewLoop{}, errors.New("没有改动可审")
	}
	file, err := writeReviewPatch(l.ID, l.Round, patch)
	if err != nil {
		return ReviewLoop{}, err
	}
	// 第一句话作为启动参数带过去，「是否信任此目录」的弹窗不会吃掉它。
	cmd, err := reviewerCommand(ag, l.Dir, reviewDir(l.ID), "", reviewPrompt(l, file))
	if err != nil {
		_ = os.RemoveAll(reviewDir(l.ID))
		return ReviewLoop{}, err
	}
	if old := s.reviewSnapshot(); old != nil {
		_ = m.CloseTerminal(s.ID, old.ReviewerTID) // 用户可能早就关了
	}
	l.StartedAt = time.Now()
	t, err := m.AddTerminalSplit(s.ID, "agent", bilingual("审查 · ", "Review · ")+reviewAgentTitle(l.Reviewer), l.Dir, "horizontal", cmd)
	if err != nil {
		_ = os.RemoveAll(reviewDir(l.ID))
		return ReviewLoop{}, err
	}
	l.ReviewerTID = t.ID
	l = l.next(reviewEvent{kind: reviewSent, at: l.StartedAt, fingerprint: fingerprint})
	s.mu.Lock()
	t.reviewLoop = l.ID
	approved := s.ReviewState == ReviewApproved
	if approved { // 接下来代码还会变，以前的「已通过」不算数了
		s.ReviewState, s.ReviewNote = ReviewNone, ""
	}
	s.mu.Unlock()
	m.storeReview(s, l)
	if approved {
		m.PublishEvent(Event{Type: EventReviewUpdated, WorkspaceID: s.ID, State: ReviewNone})
	}
	m.superviseReview(s, l.ID)
	return l.ReviewLoop, nil
}

// prepareReview 检查能不能开始，填好循环的初始状态。
func (m *WorkspaceManager) prepareReview(s *Workspace, req ReviewLoopRequest) (l reviewState, reviewer Agent, err error) {
	if err := s.RequireLocal(); err != nil {
		return l, reviewer, err
	}
	if m.reviewsFrozen.Load() {
		return l, reviewer, errors.New("后台服务正在升级，稍后再试")
	}
	s.mu.Lock()
	merged, prev := s.ReviewState == ReviewMerged, s.review
	s.mu.Unlock()
	if prev != nil && prev.Phase != LoopDone {
		return l, reviewer, errors.New("已经有一个审查在进行")
	}
	if merged {
		return l, reviewer, errors.New("工作区已合并，没有改动可审")
	}
	author := s.mainAgent()
	if !slices.Contains(reviewAgents, author) {
		return l, reviewer, errNoReviewAuthor
	}
	switch st, _ := s.DetectTerminalState(s.main()); st {
	case AgentStateBlocked:
		return l, reviewer, errors.New("作者在等你确认，处理完再开始")
	case AgentStateWorking:
		return l, reviewer, errors.New("作者正在干活，停下来再开始")
	}
	name := strings.ToLower(strings.TrimSpace(req.Reviewer))
	if name == "" {
		name = m.defaultReviewer(author)
	}
	if !slices.Contains(reviewAgents, name) {
		return l, reviewer, errors.New("审查方只支持 Claude Code 和 Codex")
	}
	reviewer, ok := m.lookupAgent(name)
	if !ok {
		return l, reviewer, fmt.Errorf("没有安装 %s", reviewAgentTitle(name))
	}
	rounds := req.MaxRounds
	if rounds == 0 {
		rounds = DefaultReviewRounds
	}
	if rounds < 1 || rounds > MaxReviewRounds {
		return l, reviewer, fmt.Errorf("轮数要在 1 到 %d 之间", MaxReviewRounds)
	}
	dir, base, err := s.reviewScope()
	if err != nil {
		return l, reviewer, err
	}
	reply, _ := s.AgentReply()
	return reviewState{
		ReviewLoop: ReviewLoop{
			ID: NewTaskID("review"), Author: author, Reviewer: name, Round: 1, MaxRounds: rounds,
			Focus: strings.TrimSpace(req.Focus), Confirm: req.Confirm, Phase: LoopReviewing,
		},
		Dir: dir, Base: base, AuthorReply: reply,
	}, reviewer, nil
}

// defaultReviewer 选和作者不同的那个，没装就用同一个，另开一个会话。
func (m *WorkspaceManager) defaultReviewer(author string) string {
	for _, name := range reviewAgents {
		if ag, ok := m.lookupAgent(name); ok && name != author && ag.Available() {
			return name
		}
	}
	return author
}

// ContinueReviewLoop 让暂停的循环接着走；停在「先给我看」时把意见发给作者，
// findings 是用户改过以后的意见，nil 表示照原样发。
func (m *WorkspaceManager) ContinueReviewLoop(wid string, findings []ReviewFinding) (ReviewLoop, error) {
	return m.commandReview(wid, func(s *Workspace, l *reviewState) (reviewEvent, error) {
		switch l.Phase {
		case LoopConfirm:
			if findings == nil {
				findings = l.Rounds[len(l.Rounds)-1].Findings
			}
			if len(mustFix(findings)) == 0 {
				return reviewEvent{}, errors.New("没有要发给作者的意见")
			}
			return reviewEvent{kind: reviewSend, findings: findings}, nil
		case LoopPaused:
			if !slices.Contains(reviewAgents, s.mainAgent()) {
				return reviewEvent{}, errNoReviewAuthor
			}
			return reviewEvent{kind: reviewContinue}, nil
		}
		return reviewEvent{}, errors.New("审查正在进行，没有暂停")
	})
}

// StopReviewLoop 停止循环。正在干活的一方不打断，只是不再往下走。
func (m *WorkspaceManager) StopReviewLoop(wid string) (ReviewLoop, error) {
	return m.commandReview(wid, func(*Workspace, *reviewState) (reviewEvent, error) {
		return reviewEvent{kind: reviewStop, detail: "已停止"}, nil
	})
}

func (m *WorkspaceManager) commandReview(wid string, decide func(*Workspace, *reviewState) (reviewEvent, error)) (ReviewLoop, error) {
	s, err := m.Get(wid)
	if err != nil {
		return ReviewLoop{}, err
	}
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if m.reviewsFrozen.Load() {
		return ReviewLoop{}, errors.New("后台服务正在升级，稍后再试")
	}
	l := s.reviewSnapshot()
	if l == nil || l.Phase == LoopDone {
		return ReviewLoop{}, errors.New("没有正在进行的审查")
	}
	ev, err := decide(s, l)
	if err != nil {
		return ReviewLoop{}, err
	}
	next := m.advanceReview(s, *l, ev)
	s.wakeReview()
	return next.ReviewLoop, nil
}

// interruptReview 在主终端重启之前把循环暂停，免得把旧进程退出当成作者走了。
func (m *WorkspaceManager) interruptReview(s *Workspace, detail string) {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if l := s.reviewSnapshot(); l != nil && l.Phase != LoopDone {
		m.advanceReview(s, *l, reviewEvent{kind: reviewInterrupt, detail: detail})
	}
}

// endReview 在归档工作区时结束循环，删掉导出的 patch。
func (m *WorkspaceManager) endReview(s *Workspace) {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if l := s.reviewSnapshot(); l != nil && l.Phase != LoopDone {
		m.advanceReview(s, *l, reviewEvent{kind: reviewStop, detail: "工作区已归档"})
	}
}

// advanceReview 记下发生的事，返回新的状态。调用时要持有 s.reviewMu。
func (m *WorkspaceManager) advanceReview(s *Workspace, l reviewState, ev reviewEvent) reviewState {
	if ev.at.IsZero() {
		ev.at = time.Now()
	}
	next := l.next(ev)
	m.storeReview(s, next)
	return next
}

func (m *WorkspaceManager) storeReview(s *Workspace, l reviewState) {
	s.mu.Lock()
	s.review = &l
	s.mu.Unlock()
	if l.Phase == LoopDone {
		_ = os.RemoveAll(reviewDir(l.ID))
	}
	m.saveStateBestEffort()
	m.PublishEvent(Event{Type: EventReviewLoop, WorkspaceID: s.ID, State: l.Phase, Detail: l.Detail})
}

// superviseReview 跟着一个循环走，直到它结束。
func (m *WorkspaceManager) superviseReview(s *Workspace, id string) {
	wake := make(chan struct{}, 1)
	s.mu.Lock()
	s.reviewWake = wake
	s.mu.Unlock()
	go func() {
		tick := time.NewTicker(m.reviewTick)
		defer tick.Stop()
		for m.stepReview(s, id) {
			select {
			case <-wake:
			case <-tick.C:
			}
		}
	}()
}

// wakeReview 让循环马上看一眼现状，不等下一次定时检查。
func (s *Workspace) wakeReview() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.reviewWake <- struct{}{}:
	default:
	}
}

// stepReview 看一眼现状，走一步。返回 false 表示不用再跟了。
func (m *WorkspaceManager) stepReview(s *Workspace, id string) bool {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	l := s.reviewSnapshot()
	if l == nil || l.ID != id || l.Phase == LoopDone || m.isClosed() {
		return false
	}
	if m.reviewsFrozen.Load() {
		return true
	}
	ev, ok := m.observeReview(s, *l)
	if !ok {
		return true
	}
	if m.isClosed() { // daemon 正在退出，终端是它关的，下次启动后是「暂停」
		return false
	}
	next := m.advanceReview(s, *l, ev)
	if next.Phase != l.Phase && (!next.Running() || next.Phase == LoopConfirm) {
		_, _ = m.Notify(s.ID, "审查", next.Detail)
	}
	return next.Phase != LoopDone
}

// observeReview 看现在发生了什么；该发消息时在这里发。没有新情况时 ok 为 false。
func (m *WorkspaceManager) observeReview(s *Workspace, l reviewState) (ev reviewEvent, ok bool) {
	reviewer, err := s.Terminal(l.ReviewerTID)
	if err != nil || terminalExited(reviewer) {
		return reviewEvent{kind: reviewStop, detail: "审查方的终端已经关了"}, true
	}
	phase := l.Phase
	if l.PausedIdle { // 没动静只是猜的，还要留意结果
		phase = l.PausedFrom
	}
	if phase != LoopReviewing && phase != LoopFixing {
		return ev, false
	}
	author := s.main()
	if terminalExited(author) {
		return reviewEvent{kind: reviewStop, detail: "作者的终端已经退出"}, true
	}
	turn := reviewer
	if phase == LoopFixing {
		turn = author
	}
	if l.SentAt.IsZero() {
		if st, _ := s.DetectTerminalState(turn); st == AgentStateWorking || st == AgentStateBlocked {
			return ev, false
		}
		if phase == LoopFixing {
			return m.askAuthor(s, l)
		}
		return m.askReviewer(s, l, reviewer)
	}
	if reply, done := s.turnSince(turn, l.SentAt); done {
		if phase == LoopFixing {
			return reviewEvent{kind: reviewAuthorDone, reply: reply, changed: l.codeChanged()}, true
		}
		findings, err := parseFindings(reply, l.Dir)
		if err != nil {
			return reviewEvent{kind: reviewUnreadable}, true
		}
		return reviewEvent{kind: reviewAnswered, findings: findings, changed: l.codeChanged()}, true
	}
	if l.Phase != LoopPaused && m.turnSilent(s, l, turn) {
		return reviewEvent{kind: reviewSilent}, true
	}
	return ev, false
}

func terminalExited(t *WorkspaceTerminal) bool {
	exited, _ := t.PTY.Exited()
	return exited
}

// codeChanged 报告请人审之后代码变没变。
func (l reviewState) codeChanged() bool {
	_, now, err := collectReviewPatch(l.Dir, l.Base)
	return err != nil || now != l.Fingerprint
}

func (m *WorkspaceManager) askAuthor(s *Workspace, l reviewState) (reviewEvent, bool) {
	if !slices.Contains(reviewAgents, s.mainAgent()) { // 可能已经回到 Shell，贴进去会被当成命令执行
		return reviewEvent{kind: reviewInterrupt, detail: "主终端里的 Agent 已经退出"}, true
	}
	return m.sendReview(s, MainTerminalID, authorPrompt(l), "")
}

func (m *WorkspaceManager) askReviewer(s *Workspace, l reviewState, t *WorkspaceTerminal) (reviewEvent, bool) {
	if l.Retried {
		reply, _ := s.turnSince(t, time.Time{})
		_, problem := parseFindings(reply, l.Dir)
		if problem == nil {
			problem = errors.New(bilingual("看不懂", "unreadable"))
		}
		return m.sendReview(s, t.ID, reviewRetryPrompt(problem), "")
	}
	patch, fingerprint, err := collectReviewPatch(l.Dir, l.Base)
	if err != nil {
		return reviewEvent{kind: reviewInterrupt, detail: err.Error()}, true
	}
	if patch == "" {
		return reviewEvent{kind: reviewStop, detail: "改动已经全部撤回，没有可审的了"}, true
	}
	file, err := writeReviewPatch(l.ID, l.Round, patch)
	if err != nil {
		return reviewEvent{kind: reviewInterrupt, detail: err.Error()}, true
	}
	return m.sendReview(s, t.ID, reviewPrompt(l, file), fingerprint)
}

func (m *WorkspaceManager) sendReview(s *Workspace, tid, text, fingerprint string) (reviewEvent, bool) {
	at := time.Now()
	if err := m.Input(s.ID, tid, InputRequest{Data: text, Paste: true, Submit: true}); err != nil {
		return reviewEvent{}, false // 正好弹出确认框，或刚退出：下次再看
	}
	return reviewEvent{kind: reviewSent, at: at, fingerprint: fingerprint}, true
}

// turnSilent 判断轮到的一方是不是停住了。在 Claude Code 里按 Esc 打断时没有 hook，靠这条发现。
// Agent 干活时屏幕上一直有计时在走，所以很久没有输出就是停了；有的状态栏闲着也会刷新，那就看状态。
func (m *WorkspaceManager) turnSilent(s *Workspace, l reviewState, t *WorkspaceTerminal) bool {
	now := time.Now()
	if now.Sub(l.SentAt) < m.reviewSilence {
		return false
	}
	st, _ := s.DetectTerminalState(t)
	if st == AgentStateBlocked { // 在等用户确认，回答后会接着走
		return false
	}
	if now.Sub(t.PTY.LastOutputAt()) >= m.reviewSilence {
		return true
	}
	s.mu.Lock()
	since := t.stateSince
	s.mu.Unlock()
	return st != AgentStateWorking && now.Sub(since) >= m.reviewSilence
}

// mutesNotify 报告循环进行中这条通知要不要省掉：两边每轮都会「做完了」，全弹出来太吵。
// 等确认和出错照常通知。调用时要持有 s.mu。
func (s *Workspace) mutesNotify(t *WorkspaceTerminal, state string) bool {
	return s.review != nil && s.review.Running() && (t.ID == MainTerminalID || t.ID == s.review.ReviewerTID) &&
		(state == AgentStateDone || state == AgentStateIdle)
}

// freezeReviews 停住所有循环，并等正在走的那一步走完。升级交接时用，免得两个 daemon 各发一遍。
func (m *WorkspaceManager) freezeReviews() {
	m.reviewsFrozen.Store(true)
	for _, w := range m.List() {
		w.reviewMu.Lock()
		w.reviewMu.Unlock()
	}
}
```

- [ ] **Step 4: 接进工作区**

修改 `engine/workspace.go`：

```diff
--- a/engine/workspace.go
+++ b/engine/workspace.go
@@ -11,6 +11,7 @@ import (
 	"sort"
 	"strings"
 	"sync"
+	"sync/atomic"
 	"time"
 
 	"github.com/echoVic/hivetty/engine/pty"
@@ -83,6 +84,7 @@ type WorkspaceTerminal struct {
 	lastProgRev   uint64
 	turnAt        time.Time // agent 最近一次答完一轮是什么时候
 	turnReply     string    // 那一轮的回复
+	reviewLoop    string    // 是审查方时，属于哪个审查循环；重新启动时要带上只读参数
 	devURL        string    // 仅 dev 终端：开发服务器的网址，还没启动好时为空
 	devPortAt     time.Time // 仅 dev 终端：什么时候看到它开始监听端口
 }
@@ -171,6 +173,7 @@ type WorkspaceInfo struct {
 	StatusKind                         string
 	StatusProgress                     *int
 	SubTasks                           []ProgramStatus
+	Review                             *ReviewLoop // 审查循环，可能已经结束；没有则为 nil
 	AgentSessionID                     string
 	ResumeAgent                        string
 	Resumed                            bool
@@ -242,6 +245,10 @@ type Workspace struct {
 	setup    *worktreeSetup // 新建时要在 Agent 之前跑的命令，没有则为 nil
 	setupSeq uint64         // 「要不要运行 setup」这个问题的序号，和 permission 的共用一个计数
 	pending  *pendingPrompt // 还没交给 Agent 的任务描述
+
+	review     *reviewState  // 审查循环，见 review_run.go
+	reviewMu   sync.Mutex    // 循环一次只走一步；要先于 mu 拿
+	reviewWake chan struct{} // 叫醒跟着循环走的 goroutine
 }
 
 // WorkspaceManager 管理工作区的生命周期。
@@ -260,6 +267,10 @@ type WorkspaceManager struct {
 	awake       keepAwake
 	devMu       sync.Mutex // 连点两次 ▶ 只启动一个
 
+	reviewTick    time.Duration
+	reviewSilence time.Duration
+	reviewsFrozen atomic.Bool // 正在交接给新的 daemon，审查循环先停住
+
 	eventMu     sync.Mutex
 	eventSeq    uint64
 	eventSubs   map[chan Event]struct{}
@@ -355,6 +366,9 @@ func NewWorkspaceManager(orch *Orchestrator, agents []Agent) *WorkspaceManager {
 		workspaces: make(map[string]*Workspace),
 		orch:       orch,
 		agents:     make(map[string]Agent, len(agents)),
+
+		reviewTick:    defaultReviewTick,
+		reviewSilence: defaultReviewSilence,
 	}
 	for _, a := range agents {
 		if _, dup := m.agents[a.Name]; !dup {
@@ -1025,6 +1039,9 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 		target.PermissionMode = pm
 		sessionChanged = true
 	}
+	if s.mutesNotify(target, ev.State) {
+		ev.Notify = false
+	}
 	if ev.ClearRead {
 		s.unread = 0
 	}
@@ -1048,6 +1065,9 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 	if sessionChanged {
 		m.saveStateBestEffort()
 	}
+	if ev.TurnEnd {
+		s.wakeReview()
+	}
 	cur, reason := s.DetectTerminalState(target)
 	s.mu.Lock()
 	target.lastState, target.stateSince = cur, now
@@ -1639,6 +1659,9 @@ func (s *Workspace) Info() WorkspaceInfo {
 		Epoch:          s.Epoch, ReviewState: s.ReviewState, ReviewNote: s.ReviewNote, CreatedAt: s.CreatedAt,
 		Terminals: termInfos,
 	}
+	if s.review != nil {
+		info.Review = &s.review.ReviewLoop
+	}
 	if s.Kind == WorkspaceKindWorktree {
 		info.Ahead, info.Behind = s.cachedDiffStat.Ahead, s.cachedDiffStat.Behind
 	}
@@ -1860,6 +1883,7 @@ func (m *WorkspaceManager) CloseTerminal(wid, tid string) error {
 	t := s.terminals[idx]
 	s.terminals = append(s.terminals[:idx:idx], s.terminals[idx+1:]...)
 	s.mu.Unlock()
+	s.wakeReview()
 	_ = t.PTY.StopGraceful(time.Second)
 	s.endRemote([]*WorkspaceTerminal{t}, false)
 	m.saveStateBestEffort()
@@ -1924,6 +1948,7 @@ func (m *WorkspaceManager) ArchiveWith(wid string, opts ArchiveOptions) (Archive
 			return res, &DirtyWorktreeError{Dir: s.Dir, Files: files}
 		}
 	}
+	m.endReview(s)
 	for _, t := range s.Terminals() {
 		_ = t.PTY.StopGraceful(time.Second)
 	}
```

修改 `engine/control.go`：

```diff
--- a/engine/control.go
+++ b/engine/control.go
@@ -385,6 +385,7 @@ func (m *WorkspaceManager) RestartWithOptions(wid string, opts RestartOptions) (
 	if s.Kind == WorkspaceKindSSH {
 		opts = RestartOptions{} // 会话在远端，不能在本机续接
 	}
+	m.interruptReview(s, "主终端重启过")
 	old := s.main()
 	_ = old.PTY.StopGraceful(time.Second)
 
```

修改 `engine/events.go`：

```diff
--- a/engine/events.go
+++ b/engine/events.go
@@ -13,6 +13,7 @@ const (
 	EventNotification      = "notification"
 	EventReviewUpdated     = "review.updated"
 	EventMergeCompleted    = "merge.completed"
+	EventReviewLoop        = "review_loop.updated"
 )
 
 // Event 是 daemon 内部与 SSE 事件流广播的实时状态/生命周期事件。
@@ -101,6 +102,13 @@ func (m *WorkspaceManager) stopWatcher() {
 	}
 }
 
+// isClosed 报告 daemon 是不是正在退出。
+func (m *WorkspaceManager) isClosed() bool {
+	m.eventMu.Lock()
+	defer m.eventMu.Unlock()
+	return m.closed
+}
+
 func (m *WorkspaceManager) watchStateTransitions(stop <-chan struct{}) {
 	tick := time.NewTicker(400 * time.Millisecond)
 	defer tick.Stop()
```

- [ ] **Step 5: 补英文，更新手机用的那份**

修改 `daemontext/english.go`：

```diff
--- a/daemontext/english.go
+++ b/daemontext/english.go
@@ -457,9 +457,28 @@ var English = map[string]string{
 	"这个版本的 Codex 查不到有哪些功能，不能保证只读，请先升级": "This version of Codex can't list its features, so read-only can't be guaranteed. Update Codex first",
 	"查不到 Codex 配置了哪些 MCP 工具，不能保证只读":    "Couldn't list the MCP servers Codex uses, so read-only can't be guaranteed",
 	"关不掉 Codex 的 MCP 工具 %q，不能保证只读":     "Couldn't turn off the Codex MCP server %q, so read-only can't be guaranteed",
-	"没有安装 %s":                    "%s is not installed",
-	"审查方只支持 Claude Code 和 Codex": "The reviewer must be Claude Code or Codex",
-	"这里不是 Git 仓库，没有改动可审":         "This is not a Git repository, so there are no changes to review",
-	"仓库还没有提交，没法比较改动":             "The repository has no commits yet, so there is nothing to compare with",
-	"采集改动失败: %w":                 "Couldn't collect the changes: %w",
+	"没有安装 %s":                      "%s is not installed",
+	"审查方只支持 Claude Code 和 Codex":   "The reviewer must be Claude Code or Codex",
+	"这里不是 Git 仓库，没有改动可审":           "This is not a Git repository, so there are no changes to review",
+	"仓库还没有提交，没法比较改动":               "The repository has no commits yet, so there is nothing to compare with",
+	"采集改动失败: %w":                   "Couldn't collect the changes: %w",
+	"主终端里跑的不是 Claude Code 或 Codex": "The main terminal isn't running Claude Code or Codex",
+	"没有改动可审":                       "No changes to review",
+	"后台服务正在升级，稍后再试":                "The background service is being upgraded. Try again shortly",
+	"已经有一个审查在进行":                   "A review is already running",
+	"工作区已合并，没有改动可审":                "The workspace is merged, so there are no changes to review",
+	"作者在等你确认，处理完再开始":               "The author is waiting for you to confirm something. Handle that first",
+	"作者正在干活，停下来再开始":                "The author is still working. Start when it stops",
+	"轮数要在 1 到 %d 之间":               "Rounds must be between 1 and %d",
+	"没有要发给作者的意见":                   "There are no findings to send to the author",
+	"审查正在进行，没有暂停":                  "The review is running, not paused",
+	"已停止":                          "Stopped",
+	"没有正在进行的审查":                    "No review is running",
+	"工作区已归档":                       "Workspace archived",
+	"审查":                           "Review",
+	"审查方的终端已经关了":                   "The reviewer's terminal was closed",
+	"作者的终端已经退出":                    "The author's terminal has exited",
+	"主终端里的 Agent 已经退出":             "The agent in the main terminal has exited",
+	"改动已经全部撤回，没有可审的了":              "All the changes were undone, so there is nothing left to review",
+	"主终端重启过":                       "The main terminal was restarted",
 }
```

```bash
go generate ./daemontext
```

`remote/web/daemon_texts.js` 由上面的命令生成，不要手改。

- [ ] **Step 6: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestReviewLoopPassesInOneRound|TestReviewLoopFixesThenPasses|TestReviewLoopStopsWhenTheyDisagree|TestReviewLoopPausesOnBadFormat|TestReviewLoopPausesWhenCodeChanges|TestReviewLoopWaitsForConfirmationButNotForever|TestReviewLoopShowsFindingsFirst|TestReviewLoopStops|TestReviewLoopSurvivesMainRestart|TestReviewLoopNeverPastesIntoShell|TestReviewLoopStartRefusals)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。这一组测试里有真的等待，串行约 1 分钟。

- [ ] **Step 7: 提交**

```bash
git add daemontext/english.go engine/control.go engine/events.go engine/review_run.go engine/review_run_test.go engine/workspace.go remote/web/daemon_texts.js
git commit -F - <<'MSG'
feat(engine): run the review loop between two agents

One goroutine per loop watches for finished turns, asks the state machine what
comes next and sends the message. It checks the running process right before
pasting, so findings never end up in a shell. Done notifications of both agents
are muted while the loop runs; it notifies once when it stops.
MSG
```

### Task 7: 重启和升级后接续

冷启动后是暂停，等用户点「继续」；升级 daemon 时进程没断，接着走。审查方只能带着只读参数恢复，做不到就不恢复那个终端，绝不退成普通 Shell 或普通会话。

**Files:**
- Modify: `daemontext/english.go`, `engine/handoff.go`, `engine/review_agent.go`, `engine/review_run.go`, `engine/state_store.go`, `remote/web/daemon_texts.js`
- Test: `engine/review_restore_test.go`, `engine/review_run_test.go`

**Interfaces:**
- Consumes: Task 5 的 `reviewerCommand`；Task 6 的 `superviseReview`、`reviewsFrozen`、`WorkspaceTerminal.reviewLoop`。
- Produces:
  - `PersistedWorkspace.Review *reviewState`（JSON `review`）、`PersistedTerminal.ReviewLoop string`（JSON `review_loop`）。
  - `func restoredReview(l *reviewState, adopted bool) *reviewState`；`func (m *WorkspaceManager) resumeReviewer(l *reviewState, pt PersistedTerminal, dir string) ([]string, error)`。

- [ ] **Step 1: 写测试**

新建 `engine/review_restore_test.go`：

```go
package engine

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// restart 模拟 daemon 冷启动：旧的退出，新的从状态文件恢复。
func (lt *loopTest) restart(agents ...Agent) {
	lt.t.Helper()
	next := newWorkspaceTestManager(lt.t, lt.repo, agents...)
	next.reviewTick = lt.m.reviewTick
	next.SetStatePath(lt.m.StatePath())
	lt.m.CloseAll()
	if n, err := next.Restore(); err != nil || n != 1 {
		lt.t.Fatalf("恢复了 %d 个工作区: %v", n, err)
	}
	lt.adopt(next)
}

func (lt *loopTest) adopt(next *WorkspaceManager) {
	lt.t.Helper()
	w, err := next.Get(lt.w.ID)
	if err != nil {
		lt.t.Fatal(err)
	}
	lt.m, lt.w = next, w
}

func TestReviewLoopPausesAfterColdStart(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.SetStatePath(filepath.Join(t.TempDir(), "state.json"))
	claude, codex := lt.m.agents["claude"], lt.m.agents["codex"]
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, Agent: "codex", SessionID: "thread-r"})

	lt.restart(claude, codex)
	if got := lt.w.ReviewLoop(); got == nil || got.Phase != LoopPaused || got.Detail != "后台服务重启过" {
		t.Fatalf("冷启动后应该暂停: %+v", got)
	}
	lt.waitOutput(l.ReviewerTID, "ARGS<--sandbox read-only")
	lt.waitOutput(l.ReviewerTID, "resume thread-r")
	waitFor(t, 5*time.Second, "主终端里的 Agent", func() bool { return lt.w.mainAgent() == "claude" })
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	lt.waitOutput(l.ReviewerTID, "round-1.patch")
	lt.findings(l.ReviewerTID)
	lt.waitPhase(LoopDone)

	// 结束以后再重启，审查方还是只读的，结果也还在。
	lt.restart(claude, codex)
	if got := lt.w.ReviewLoop(); got == nil || got.Result != LoopPassed {
		t.Errorf("结果应该还在: %+v", got)
	}
	lt.waitOutput(l.ReviewerTID, "ARGS<--sandbox read-only")
}

// 做不到只读就不启动审查方，更不能换成一个 Shell 等着循环往里贴话。
func TestReviewerIsNotRestoredWritable(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.SetStatePath(filepath.Join(t.TempDir(), "state.json"))
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, Agent: "codex", SessionID: "thread-r"})
	lt.restart(lt.m.agents["claude"], fakeCodex(t, "exit 1", "exit 1"))
	if _, err := lt.w.Terminal(l.ReviewerTID); err == nil {
		t.Errorf("审查方不该恢复: %s", lt.output(l.ReviewerTID))
	}
	if got := lt.waitPhase(LoopDone); got.Result != LoopStopped {
		t.Errorf("%+v", got)
	}
}

// 升级 daemon 时两边的进程都没断，循环接着走。
func TestReviewLoopContinuesAcrossUpgrade(t *testing.T) {
	for name, answered := range map[string]bool{"升级后才答完": false, "刚好在升级前答完": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lt := newLoopTest(t)
			l := lt.start(ReviewLoopRequest{})
			if answered {
				lt.m.reviewsFrozen.Store(true) // 结果已经记在终端上，循环还没来得及看
				lt.findings(l.ReviewerTID, must1)
			}
			h, err := lt.m.PrepareHandoff()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := lt.m.StopReviewLoop(lt.w.ID); err == nil {
				t.Error("交接时旧 daemon 不该再改循环")
			}
			next := newWorkspaceTestManager(t, lt.repo, lt.m.agents["claude"], lt.m.agents["codex"])
			next.reviewTick = lt.m.reviewTick
			if _, adopted, err := next.RestoreHandoff(crossExec(t, h)); err != nil || adopted != 2 {
				t.Fatalf("接回 %d 个终端: %v", adopted, err)
			}
			lt.adopt(next)
			if !answered {
				if got := lt.w.ReviewLoop(); got.Phase != LoopReviewing {
					t.Fatalf("进程没断，不该暂停: %+v", got)
				}
				lt.findings(l.ReviewerTID, must1)
			}
			lt.waitOutput(MainTerminalID, "会崩溃")
			if n := strings.Count(lt.output(MainTerminalID), "[hivetty 审查意见]"); n != 1 {
				t.Errorf("意见发了 %d 遍", n)
			}
		})
	}
}

func TestReviewLoopKeepsGoingWhenUpgradeIsAborted(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	if _, err := lt.m.PrepareHandoff(); err != nil {
		t.Fatal(err)
	}
	lt.m.AbortHandoff()
	lt.findings(l.ReviewerTID)
	lt.waitPhase(LoopDone)
}
```

修改 `engine/review_run_test.go`：

```diff
--- a/engine/review_run_test.go
+++ b/engine/review_run_test.go
@@ -356,6 +356,9 @@ func TestReviewLoopStartRefusals(t *testing.T) {
 	if _, err := os.Stat(reviewDir(l.ID)); !os.IsNotExist(err) {
 		t.Error("归档时要删掉导出的 patch")
 	}
+	if got := lt.w.ReviewLoop(); got.Detail != "工作区已归档" { // 不是当成「审查方的终端已经关了」再通知一次
+		t.Errorf("%+v", got)
+	}
 
 	m, w := reviewWorkspace(t, lt.repo, "cat")
 	if _, err := m.StartReviewLoop(w.ID, ReviewLoopRequest{}); err != errNoReviewAuthor {
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./engine -count=1 -run '^(TestReviewLoopPausesAfterColdStart|TestReviewerIsNotRestoredWritable|TestReviewLoopContinuesAcrossUpgrade|TestReviewLoopKeepsGoingWhenUpgradeIsAborted)$'
```

应看到：

```text
冷启动后应该暂停: <nil>
审查方不该恢复: （后面还有一个空指针 panic，也是因为循环没有恢复）
```

- [ ] **Step 3: 恢复循环和审查方**

修改 `engine/review_run.go`：

```diff
--- a/engine/review_run.go
+++ b/engine/review_run.go
@@ -450,6 +450,34 @@ func (s *Workspace) mutesNotify(t *WorkspaceTerminal, state string) bool {
 		(state == AgentStateDone || state == AgentStateIdle)
 }
 
+// restoredReview 是 daemon 重新启动后循环的状态。adopted 表示两边的进程都接了回来（升级交接），
+// 接着走就行；否则进程是新的，正在做的那一步丢了，先暂停。
+func restoredReview(l *reviewState, adopted bool) *reviewState {
+	if l == nil || adopted {
+		return l
+	}
+	next := l.next(reviewEvent{kind: reviewInterrupt, detail: "后台服务重启过"})
+	return &next
+}
+
+// resumeReviewer 组装重新启动审查方的命令，和第一次一样只读。
+func (m *WorkspaceManager) resumeReviewer(l *reviewState, pt PersistedTerminal, dir string) ([]string, error) {
+	if l == nil || l.ID != pt.ReviewLoop {
+		return nil, errors.New("找不到这个审查方属于哪个审查")
+	}
+	ag, ok := m.lookupAgent(l.Reviewer)
+	if !ok {
+		return nil, fmt.Errorf("没有安装 %s", reviewAgentTitle(l.Reviewer))
+	}
+	patchDir := reviewDir(l.ID)
+	if l.Phase == LoopDone { // patch 已经删了，终端留着只是方便接着问
+		patchDir = ""
+	} else if err := os.MkdirAll(patchDir, 0o700); err != nil {
+		return nil, err
+	}
+	return reviewerCommand(ag, dir, patchDir, pt.AgentSessionID, "")
+}
+
 // freezeReviews 停住所有循环，并等正在走的那一步走完。升级交接时用，免得两个 daemon 各发一遍。
 func (m *WorkspaceManager) freezeReviews() {
 	m.reviewsFrozen.Store(true)
```

修改 `engine/review_agent.go`：

```diff
--- a/engine/review_agent.go
+++ b/engine/review_agent.go
@@ -24,10 +24,14 @@ import (
 // reviewAgents 是能写也能审的 Agent：只有它们的 hook 会带回完整的回复。
 var reviewAgents = []string{"claude", "codex"}
 
-// claudeReviewArgs 只留三个读文件的工具，不加载 MCP，要确认的一律拒绝。
+// claudeReviewArgs 让它能读仓库和 patchDir（空表示没有）。只留三个读文件的工具，不加载 MCP，要确认的一律拒绝。
 // 不放开 Bash：git diff --output= 就能写文件，用户自己的设置也可能放行了更多命令。
 func claudeReviewArgs(patchDir string) []string {
-	return []string{"--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config", "--add-dir", patchDir}
+	args := []string{"--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config"}
+	if patchDir != "" {
+		args = append(args, "--add-dir", patchDir)
+	}
+	return args
 }
 
 // codexToolFeatures 是会带来额外工具、又不受只读沙箱管的功能，审查时关掉。
```

- [ ] **Step 4: 存盘与交接**

修改 `engine/state_store.go`：

```diff
--- a/engine/state_store.go
+++ b/engine/state_store.go
@@ -43,6 +43,7 @@ type PersistedWorkspace struct {
 	ResumeAgent    string              `json:"resume_agent,omitempty"`
 	CreatedAt      time.Time           `json:"created_at"`
 	Terminals      []PersistedTerminal `json:"terminals,omitempty"`
+	Review         *reviewState        `json:"review,omitempty"` // 审查循环，可能已经结束
 }
 
 // PersistedTerminal 保存工作区内单个终端窗格/标签页的持久元数据。
@@ -54,6 +55,7 @@ type PersistedTerminal struct {
 	AgentSessionID string    `json:"agent_session_id,omitempty"`
 	ResumeAgent    string    `json:"resume_agent,omitempty"`
 	PermissionMode string    `json:"permission_mode,omitempty"`
+	ReviewLoop     string    `json:"review_loop,omitempty"`    // 是审查方时，属于哪个审查循环
 	RemoteSession  string    `json:"remote_session,omitempty"` // 仅 ssh 工作区：断线后保留的远端会话
 	Cols           int       `json:"cols,omitempty"`           // 仅 ssh 工作区：窗口大小
 	Rows           int       `json:"rows,omitempty"`
@@ -122,6 +124,7 @@ func (m *WorkspaceManager) snapshotState() PersistedDaemonState {
 			ReviewState: s.ReviewState,
 			ReviewNote:  s.ReviewNote,
 			CreatedAt:   s.CreatedAt,
+			Review:      s.review,
 		}
 		terms := append([]*WorkspaceTerminal(nil), s.terminals...)
 		for i, t := range terms {
@@ -173,6 +176,7 @@ func (m *WorkspaceManager) snapshotState() PersistedDaemonState {
 				AgentSessionID: sid,
 				ResumeAgent:    rAg,
 				PermissionMode: permMode,
+				ReviewLoop:     t.reviewLoop,
 				RemoteSession:  t.RemoteSession,
 				Cols:           cols,
 				Rows:           rows,
@@ -421,6 +425,7 @@ func (m *WorkspaceManager) restoreState(st PersistedDaemonState, adopt *adoption
 		}
 
 		// 恢复辅助终端，保持原本 tid 与各自工作目录
+		reviewerAdopted := false
 		for _, pt := range pw.Terminals {
 			if pt.ID == "" || pt.ID == MainTerminalID {
 				continue
@@ -452,6 +457,12 @@ func (m *WorkspaceManager) restoreState(st PersistedDaemonState, adopt *adoption
 			}
 			auxSpawnEnv := m.workspaceEnv(auxEnv, pw.ID, pt.ID, epoch)
 			auxPS, auxHT, aerr := adopt.sessionFor(pw.ID, pt.ID, func() (*pty.Session, error) {
+				if pt.ReviewLoop != "" {
+					// 普通的续接命令不带只读参数。做不到只读就不启动，也不能换成 Shell：循环会往里贴话。
+					if auxCmd, err = m.resumeReviewer(pw.Review, pt, auxDir); err != nil {
+						return nil, err
+					}
+				}
 				return pty.Spawn(auxDir, auxSpawnEnv, defaultCols, defaultRows, auxCmd)
 			})
 			if aerr != nil {
@@ -476,14 +487,17 @@ func (m *WorkspaceManager) restoreState(st PersistedDaemonState, adopt *adoption
 				ResumeAgent:    pt.ResumeAgent,
 				PermissionMode: pt.PermissionMode,
 				Resumed:        auxResumed,
+				reviewLoop:     pt.ReviewLoop,
 				spawnEpoch:     epoch,
 				lastState:      AgentStateIdle,
 				CreatedAt:      auxCreated,
 			}
 			auxHT.applyTo(auxTerm)
 			w.terminals = append(w.terminals, auxTerm)
+			reviewerAdopted = reviewerAdopted || pt.ReviewLoop != "" && auxHT != nil
 		}
 		adopt.applyWorkspace(w)
+		w.review = restoredReview(pw.Review, mainHT != nil && reviewerAdopted)
 
 		m.mu.Lock()
 		m.workspaces[w.ID] = w
@@ -497,6 +511,9 @@ func (m *WorkspaceManager) restoreState(st PersistedDaemonState, adopt *adoption
 		if w.setup != nil || (w.pending != nil && w.main().PTY.Setup().Phase != pty.SetupFailed) {
 			go m.superviseLaunch(w, w.main().PTY) // 交接时还没启动完的接着跟
 		}
+		if w.review != nil {
+			m.superviseReview(w, w.review.ID)
+		}
 		restored++
 	}
 
```

修改 `engine/handoff.go`：

```diff
--- a/engine/handoff.go
+++ b/engine/handoff.go
@@ -69,6 +69,7 @@ type HandoffWorkspace struct {
 // 之后要么 exec，要么调 AbortHandoff 恢复；任何一个终端冻结不了都会整体放弃并恢复原状。
 // 已经退出的终端不在交接里，新 daemon 会像普通重启那样处理它们。
 func (m *WorkspaceManager) PrepareHandoff() (*DaemonHandoff, error) {
+	m.freezeReviews()
 	m.saveStateBestEffort()
 	m.pauseKeepAwake(true)
 	h := &DaemonHandoff{Version: HandoffVersion, CreatedAt: time.Now(), State: m.snapshotState()}
@@ -124,6 +125,7 @@ func (m *WorkspaceManager) PrepareHandoff() (*DaemonHandoff, error) {
 
 // AbortHandoff 撤销 PrepareHandoff：所有终端接着读，fd 恢复成 exec 时关闭。
 func (m *WorkspaceManager) AbortHandoff() {
+	m.reviewsFrozen.Store(false)
 	m.pauseKeepAwake(false)
 	for _, w := range m.List() {
 		for _, t := range w.Terminals() {
```

- [ ] **Step 5: 补英文，更新手机用的那份**

修改 `daemontext/english.go`：

```diff
--- a/daemontext/english.go
+++ b/daemontext/english.go
@@ -481,4 +481,6 @@ var English = map[string]string{
 	"主终端里的 Agent 已经退出":             "The agent in the main terminal has exited",
 	"改动已经全部撤回，没有可审的了":              "All the changes were undone, so there is nothing left to review",
 	"主终端重启过":                       "The main terminal was restarted",
+	"后台服务重启过":                      "The background service was restarted",
+	"找不到这个审查方属于哪个审查":               "Couldn't find the review this reviewer belongs to",
 }
```

```bash
go generate ./daemontext
```

`remote/web/daemon_texts.js` 由上面的命令生成，不要手改。

- [ ] **Step 6: 运行，确认通过**

```bash
go test ./engine -count=1 -run '^(TestReviewLoopPausesAfterColdStart|TestReviewerIsNotRestoredWritable|TestReviewLoopContinuesAcrossUpgrade|TestReviewLoopKeepsGoingWhenUpgradeIsAborted)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 7: 提交**

```bash
git add daemontext/english.go engine/handoff.go engine/review_agent.go engine/review_restore_test.go engine/review_run.go engine/review_run_test.go engine/state_store.go remote/web/daemon_texts.js
git commit -F - <<'MSG'
feat(engine): keep the review loop across restarts and upgrades

After a cold start the loop is paused; across a daemon upgrade it keeps going,
since the agents never stopped. A reviewer that cannot be resumed read-only is
not restored at all rather than coming back as an ordinary session.
MSG
```

### Task 8: HTTP 接口、客户端和命令行

顺带修一个名字不一致的问题：进程还没认出来时，接口会退回用 Claude Code 自己上报的名字 `claude-code`，界面按 `claude` 判断就会认不出作者。

**Files:**
- Create: `client/review_loop.go`, `ctl/review.go`, `server/review_loop.go`
- Modify: `client/workspaces.go`, `ctl/ctl.go`, `engine/workspace.go`, `main.go`, `server/workspaces.go`
- Test: `ctl/review_test.go`, `engine/control_test.go`

**Interfaces:**
- Consumes: Task 6 的 `StartReviewLoop`、`ContinueReviewLoop`、`StopReviewLoop`、`(*Workspace).ReviewLoop`、`WorkspaceInfo.Review`。
- Produces:
  - `GET / POST / DELETE /api/v1/workspaces/{wid}/review-loop` 和 `POST …/review-loop/continue`，都返回 `{"loop": …}`，没有过审查时是 `null`；不能开始、继续、停止时返回 409。
  - 工作区 JSON 多一个 `review_loop`；`client.Workspace.ReviewLoop *client.ReviewLoop`。
  - `client` 里同名的类型和常量，`(*ReviewLoop).Active()`；`(*Client).ReviewLoop(wid)`、`StartReviewLoop(wid, req)`、`ContinueReviewLoop(wid, findings)`、`StopReviewLoop(wid)`，都返回 `(*ReviewLoop, error)`。
  - `hivetty review start|status|continue|stop`；`-wait` 在通过时退出码为 0，否则为 1。

- [ ] **Step 1: 写测试**

新建 `ctl/review_test.go`：

```go
package ctl

import (
	"bytes"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

// reviewServer 开一个工作区，主终端里是假的 Claude，仓库里有一处改动。
func reviewServer(t *testing.T) (addr, wid string) {
	t.Helper()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/bash\nstty raw -echo\nexec -a claude cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	orch, err := engine.New(repo)
	if err != nil {
		t.Fatal(err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{{Name: "claude", Bin: bin}})
	t.Cleanup(wm.CloseAll)
	ts := httptest.NewServer(server.NewStandaloneMux(orch, wm))
	t.Cleanup(ts.Close)
	ws, err := client.New(ts.URL).CreateWorkspace(client.CreateWorkspaceRequest{Name: "review", Agent: "claude", Kind: "local"})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(ts.URL, "http://"), ws.ID
}

func TestReviewCommand(t *testing.T) {
	reviewPoll = 20 * time.Millisecond
	addr, wid := reviewServer(t)
	t.Setenv("HIVETTY_WORKSPACE_ID", wid)
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := Run(addr, append([]string{"review"}, args...), &out, &out)
		return code, out.String()
	}
	answer := func(tid, text string) {
		t.Helper()
		if err := engine.PostHookEvent(addr, engine.HookEvent{WorkspaceID: wid, TerminalID: tid, State: engine.AgentStateDone, TurnEnd: true, FullMessage: text}); err != nil {
			t.Fatal(err)
		}
	}
	loop := func() *client.ReviewLoop {
		t.Helper()
		ws, err := client.New(addr).GetWorkspace(wid)
		if err != nil {
			t.Fatal(err)
		}
		return ws.ReviewLoop
	}

	if code, out := run("status"); code != 0 || !strings.Contains(out, "还没有审查过") {
		t.Fatalf("status: %d %s", code, out)
	}
	if code, out := run("stop"); code != 1 || !strings.Contains(out, "没有正在进行的审查") {
		t.Fatalf("stop: %d %s", code, out)
	}
	if code, _ := run("begin"); code != 2 {
		t.Fatalf("不认识的动作应该报用法错误: %d", code)
	}

	answer("agent", "写好了")
	var code int
	var out string
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) { // 假 Agent 可能还没起来
		if code, out = run("start", "-by", "claude", "-confirm", "-rounds", "2"); code == 0 || time.Now().After(end) {
			break
		}
	}
	if code != 0 || !strings.Contains(out, "第 1/2 轮 · claude 正在审") {
		t.Fatalf("start: %d %s", code, out)
	}
	answer(loop().ReviewerTID, `{"findings":[{"severity":"must","file":"a.go","line":1,"body":"缺少注释"}]}`)
	for end := time.Now().Add(10 * time.Second); loop().Phase != client.LoopConfirm; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("没有等到意见: %+v", loop())
		}
	}
	if code, out = run("status"); code != 0 || !strings.Contains(out, "[必须改] a.go:1\n  缺少注释") {
		t.Fatalf("status: %d %s", code, out)
	}
	if code, out = run("continue"); code != 0 || !strings.Contains(out, "claude 正在改") {
		t.Fatalf("continue: %d %s", code, out)
	}
	if code, out = run("stop"); code != 0 || !strings.Contains(out, "已停止") {
		t.Fatalf("stop: %d %s", code, out)
	}

	// -wait 等到停下来，用退出码说明通过没有。
	for reply, want := range map[string]int{`{"findings":[]}`: 0, `{"findings":[{"severity":"must","file":"a.go","line":1,"body":"还是不对"}]}`: 1} {
		answer("agent", "好了")
		old := loop().ID
		done := make(chan int, 1)
		go func() {
			var out bytes.Buffer
			done <- Run(addr, []string{"review", "start", "-by", "claude", "-rounds", "1", "-wait"}, &out, &out)
		}()
		for end := time.Now().Add(10 * time.Second); loop().ID == old; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("没有开始新的审查")
			}
		}
		answer(loop().ReviewerTID, reply)
		select {
		case code := <-done:
			if code != want {
				t.Errorf("回答 %s 时退出码是 %d，应为 %d", reply, code, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("-wait 没有返回")
		}
	}
}
```

修改 `engine/control_test.go`：

```diff
--- a/engine/control_test.go
+++ b/engine/control_test.go
@@ -154,7 +154,7 @@ func TestOSC7501StateDetectionPriorityAndSubTasks(t *testing.T) {
 	// 先通过 Hook 置为 working，再通过 OSC 7501 上报 blocked(permission) + progress + title，验证 OSC 7501 优先于 Hook
 	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: MainTerminalID, State: AgentStateWorking, Detail: "hook working"})
 	b64Title := base64.StdEncoding.EncodeToString([]byte("Approve Bash"))
-	cmd := fmt.Sprintf("printf '\\033]7501;state=blocked:kind=permission:app=claude:progress=65:title=%s\\007'\n", b64Title)
+	cmd := fmt.Sprintf("printf '\\033]7501;state=blocked:kind=permission:app=claude-code:progress=65:title=%s\\007'\n", b64Title)
 	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: cmd, Submit: true}); err != nil {
 		t.Fatal(err)
 	}
@@ -164,6 +164,10 @@ func TestOSC7501StateDetectionPriorityAndSubTasks(t *testing.T) {
 		return inf.AgentState == AgentStateBlocked && inf.StatusKind == "permission" &&
 			inf.StatusProgress != nil && *inf.StatusProgress == 65 && inf.StateReason.Source == "osc7501"
 	})
+	// Claude Code 上报时自称 claude-code，接口里统一叫 claude，和按进程认出来的一样。
+	if got := s.Info().Terminals[0].DetectedAgent; got != "claude" {
+		t.Fatalf("Agent 的名字应统一成 claude: %q", got)
+	}
 
 	// 上报子任务后清理根状态，工作区应由子任务驱动（error > working）
 	subCmd := "printf '\\033]7501;state=working:id=sub/read:progress=50\\007\\033]7501;state=error:id=sub/test:app=go\\007\\033]7501;state=clear\\007'\n"
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./ctl ./engine -count=1 -run '^(TestReviewCommand|TestOSC7501StateDetectionPriorityAndSubTasks)$'
```

应看到：

```text
Agent 的名字应统一成 claude: "claude-code"
undefined: reviewPoll
undefined: client.ReviewLoop
```

- [ ] **Step 3: 接口**

新建 `server/review_loop.go`：

```go
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/echoVic/hivetty/engine"
)

// addReviewLoopRoutes 注册审查循环的接口：GET 查询，POST 开始，POST /continue 继续（或把看过的意见发给作者），DELETE 停止。
// 都返回 {"loop": …}，还没有过审查时是 null。
func addReviewLoopRoutes(mux *http.ServeMux, wm *engine.WorkspaceManager, workspace func(http.ResponseWriter, *http.Request) (*engine.Workspace, bool)) {
	const path = "/api/v1/workspaces/{wid}/review-loop"
	decode := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return false
		}
		return true
	}
	reply := func(w http.ResponseWriter, l engine.ReviewLoop, err error) {
		if err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, map[string]*engine.ReviewLoop{"loop": &l})
	}
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			writeJSON(w, map[string]*engine.ReviewLoop{"loop": ws.ReviewLoop()})
		}
	})
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		var req engine.ReviewLoopRequest
		if ws, ok := workspace(w, r); ok && decode(w, r, &req) {
			l, err := wm.StartReviewLoop(ws.ID, req)
			reply(w, l, err)
		}
	})
	mux.HandleFunc("POST "+path+"/continue", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Findings []engine.ReviewFinding `json:"findings"` // 用户改过以后的意见，不带表示照原样
		}
		if ws, ok := workspace(w, r); ok && decode(w, r, &body) {
			l, err := wm.ContinueReviewLoop(ws.ID, body.Findings)
			reply(w, l, err)
		}
	})
	mux.HandleFunc("DELETE "+path, func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			l, err := wm.StopReviewLoop(ws.ID)
			reply(w, l, err)
		}
	})
}
```

修改 `server/workspaces.go`：

```diff
--- a/server/workspaces.go
+++ b/server/workspaces.go
@@ -86,6 +86,7 @@ type WorkspaceJSON struct {
 	Resumed        bool                          `json:"resumed,omitempty"`
 	ReviewState    string                        `json:"review_state"`
 	ReviewNote     string                        `json:"review_note"`
+	ReviewLoop     *engine.ReviewLoop            `json:"review_loop,omitempty"`
 	Terminals      []TerminalJSON                `json:"terminals"`
 	CreatedAt      time.Time                     `json:"created_at"`
 }
@@ -115,7 +116,7 @@ func ToWorkspaceJSON(w *engine.Workspace) WorkspaceJSON {
 		AgentState: info.AgentState, ActiveCmd: info.ActiveCmd, DetectedAgent: info.DetectedAgent, StateReason: info.StateReason,
 		StatusKind: info.StatusKind, StatusProgress: info.StatusProgress, SubTasks: info.SubTasks,
 		AgentSessionID: info.AgentSessionID, ResumeAgent: info.ResumeAgent, Resumed: info.Resumed,
-		ReviewState: info.ReviewState, ReviewNote: info.ReviewNote, CreatedAt: info.CreatedAt,
+		ReviewState: info.ReviewState, ReviewNote: info.ReviewNote, ReviewLoop: info.Review, CreatedAt: info.CreatedAt,
 		Terminals: make([]TerminalJSON, 0, len(info.Terminals)),
 	}
 	for _, t := range info.Terminals {
@@ -176,6 +177,8 @@ func AddWorkspaceRoutes(mux *http.ServeMux, wm *engine.WorkspaceManager) {
 		writeJSON(w, map[string]bool{"accepted": accepted})
 	})
 
+	addReviewLoopRoutes(mux, wm, workspace)
+
 	const prefix = "/api/v1/workspaces"
 	mux.HandleFunc("POST "+prefix, func(w http.ResponseWriter, r *http.Request) {
 		var body struct {
```

- [ ] **Step 4: 客户端**

新建 `client/review_loop.go`：

```go
package client

import (
	"net/http"
	"time"
)

// 审查循环走到了哪一步、结果如何，和 engine 里的同名常量一致。
const (
	LoopReviewing = "reviewing"
	LoopConfirm   = "confirm"
	LoopFixing    = "fixing"
	LoopPaused    = "paused"
	LoopDone      = "done"

	LoopPassed     = "passed"
	LoopUnresolved = "unresolved"
	LoopDisagreed  = "disagreed"
	LoopStopped    = "stopped"

	SeverityMust    = "must"
	SeveritySuggest = "suggest"
)

// ReviewFinding 是审查方提的一条意见。Line 是改动后文件里的行号，0 表示说的不是某一行。
type ReviewFinding struct {
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Body     string `json:"body"`
}

// ReviewRound 是一轮审查的结果。
type ReviewRound struct {
	N        int             `json:"n"`
	Findings []ReviewFinding `json:"findings"`
	At       time.Time       `json:"at"`
}

// ReviewLoop 是一个工作区的审查循环。
type ReviewLoop struct {
	ID          string        `json:"id"`
	Author      string        `json:"author"`
	Reviewer    string        `json:"reviewer"`
	ReviewerTID string        `json:"reviewer_tid"`
	Round       int           `json:"round"`
	MaxRounds   int           `json:"max_rounds"`
	Focus       string        `json:"focus,omitempty"`
	Confirm     bool          `json:"confirm,omitempty"`
	Phase       string        `json:"phase"`
	Result      string        `json:"result,omitempty"`
	Detail      string        `json:"detail,omitempty"`
	Rounds      []ReviewRound `json:"rounds,omitempty"`
	StartedAt   time.Time     `json:"started_at"`
	EndedAt     time.Time     `json:"ended_at,omitzero"`
}

// Active 报告循环还没结束（进行中或暂停）。
func (l *ReviewLoop) Active() bool { return l != nil && l.Phase != LoopDone }

// ReviewLoopRequest 是开始审查的参数。Reviewer 为空时选和作者不同的那个。
type ReviewLoopRequest struct {
	Reviewer  string `json:"reviewer,omitempty"`
	MaxRounds int    `json:"max_rounds,omitempty"`
	Focus     string `json:"focus,omitempty"`
	Confirm   bool   `json:"confirm,omitempty"`
}

func (c *Client) reviewLoop(method, wid, sub string, body any) (*ReviewLoop, error) {
	var out struct {
		Loop *ReviewLoop `json:"loop"`
	}
	err := c.doJSON(method, "/api/v1/workspaces/"+wid+"/review-loop"+sub, body, &out)
	return out.Loop, err
}

// ReviewLoop 查工作区的审查循环，还没有过则为 nil。
func (c *Client) ReviewLoop(wid string) (*ReviewLoop, error) {
	return c.reviewLoop(http.MethodGet, wid, "", nil)
}

// StartReviewLoop 打开一个只读的审查方，开始第一轮。
func (c *Client) StartReviewLoop(wid string, req ReviewLoopRequest) (*ReviewLoop, error) {
	// Codex 要先查一遍功能和 MCP 工具，慢的时候十来秒。
	return c.withTimeout(time.Minute).reviewLoop(http.MethodPost, wid, "", req)
}

// ContinueReviewLoop 让暂停的循环接着走，或把看过的意见发给作者；findings 为 nil 表示照原样发。
func (c *Client) ContinueReviewLoop(wid string, findings []ReviewFinding) (*ReviewLoop, error) {
	return c.reviewLoop(http.MethodPost, wid, "/continue", map[string]any{"findings": findings})
}

// StopReviewLoop 停止循环。
func (c *Client) StopReviewLoop(wid string) (*ReviewLoop, error) {
	return c.reviewLoop(http.MethodDelete, wid, "", nil)
}
```

修改 `client/workspaces.go`：

```diff
--- a/client/workspaces.go
+++ b/client/workspaces.go
@@ -136,6 +136,7 @@ type Workspace struct {
 	Resumed        bool                   `json:"resumed,omitempty"`
 	ReviewState    string                 `json:"review_state"`
 	ReviewNote     string                 `json:"review_note"`
+	ReviewLoop     *ReviewLoop            `json:"review_loop,omitempty"` // 审查循环，可能已经结束
 	Terminals      []WorkspaceTerminal    `json:"terminals"`
 	CreatedAt      time.Time              `json:"created_at"`
 }
```

修改 `main.go`：

```diff
--- a/main.go
+++ b/main.go
@@ -788,6 +788,7 @@ func workspacesEqual(a, b []client.Workspace) bool {
 			x.AgentSessionID != y.AgentSessionID || x.ResumeAgent != y.ResumeAgent || x.Resumed != y.Resumed ||
 			x.StateReason.Source != y.StateReason.Source || x.StateReason.Rule != y.StateReason.Rule || x.StateReason.Detail != y.StateReason.Detail || x.StateReason.Subject != y.StateReason.Subject ||
 			x.UnreadCount != y.UnreadCount || !notifyEqual(x.LastNotify, y.LastNotify) ||
+			!reflect.DeepEqual(x.ReviewLoop, y.ReviewLoop) ||
 			!slices.Equal(x.DirEntries, y.DirEntries) || !slices.Equal(x.Ports, y.Ports) || !terminalsEqual(x.Terminals, y.Terminals) {
 			return false
 		}
```

- [ ] **Step 5: 命令行**

新建 `ctl/review.go`：

```go
package ctl

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
)

const reviewUsage = "用法: hivetty review <start|status|continue|stop> [工作区 ID] [选项]"

// reviewPoll 是 -wait 时多久查一次。
var reviewPoll = time.Second

// runReview 让另一个 Agent 审查工作区里的改动：开始、查看、继续、停止。
func runReview(base string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, reviewUsage)
		return 2
	}
	action := args[0]
	fs := newFlagSet("review "+action, stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	var by, focus *string
	var rounds *int
	var confirm, wait *bool
	switch action {
	case "start":
		by = fs.String("by", "", "谁来审：claude | codex（默认和作者不同的那个）")
		rounds = fs.Int("rounds", 0, "最多几轮，1 到 5（默认 3）")
		focus = fs.String("focus", "", "重点看什么")
		confirm = fs.Bool("confirm", false, "每轮意见先给我看，用 hivetty review continue 发给作者")
		wait = fs.Bool("wait", false, "等到审查停下来，通过时退出码为 0")
	case "status", "continue", "stop":
	default:
		fmt.Fprintln(stderr, reviewUsage)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	wid, _, ok := resolveTargetWID(*widFlag, fs.Args())
	if !ok {
		fmt.Fprintln(stderr, "hivetty review: 缺少工作区 ID（可用 -wid 或在 hivetty 终端内运行）")
		return 2
	}
	cli := client.New(*addr)
	var l *client.ReviewLoop
	var err error
	switch action {
	case "start":
		l, err = cli.StartReviewLoop(wid, client.ReviewLoopRequest{Reviewer: *by, MaxRounds: *rounds, Focus: *focus, Confirm: *confirm})
		for err == nil && *wait && l != nil && l.Phase != client.LoopDone && l.Phase != client.LoopPaused && l.Phase != client.LoopConfirm {
			time.Sleep(reviewPoll)
			l, err = cli.ReviewLoop(wid)
		}
	case "status":
		l, err = cli.ReviewLoop(wid)
	case "continue":
		l, err = cli.ContinueReviewLoop(wid, nil)
	case "stop":
		l, err = cli.StopReviewLoop(wid)
	}
	if err != nil {
		fmt.Fprintln(stderr, "hivetty review:", err)
		return 1
	}
	if *jsonOut {
		writeJSONIndented(stdout, l)
	} else {
		printReview(stdout, l)
	}
	if wait != nil && *wait && (l == nil || l.Result != client.LoopPassed) {
		return 1
	}
	return 0
}

func printReview(w io.Writer, l *client.ReviewLoop) {
	if l == nil {
		fmt.Fprintln(w, "（还没有审查过）")
		return
	}
	state := l.Detail
	switch l.Phase {
	case client.LoopReviewing:
		state = l.Reviewer + " 正在审"
	case client.LoopFixing:
		state = l.Author + " 正在改"
	case client.LoopPaused:
		state = "已暂停：" + l.Detail
	}
	fmt.Fprintf(w, "第 %d/%d 轮 · %s\n", l.Round, l.MaxRounds, state)
	if len(l.Rounds) == 0 {
		return
	}
	last := l.Rounds[len(l.Rounds)-1]
	for _, f := range last.Findings {
		kind := "建议"
		if f.Severity == client.SeverityMust {
			kind = "必须改"
		}
		where := f.File
		if f.Line > 0 {
			where = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		fmt.Fprintf(w, "\n[%s] %s\n  %s\n", kind, where, strings.ReplaceAll(f.Body, "\n", "\n  "))
	}
}
```

修改 `ctl/ctl.go`：

```diff
--- a/ctl/ctl.go
+++ b/ctl/ctl.go
@@ -1,5 +1,5 @@
 // Package ctl 实现可在 `hivetty <cmd>` 与 `hivettyctl <cmd>` 中共用的控制面 CLI 命令：
-// ls / split / run / capture / send / wait，支持环境变量上下文自感知与统一 --json 输出。
+// ls / split / run / capture / send / wait / review，支持环境变量上下文自感知与统一 --json 输出。
 package ctl
 
 import (
@@ -30,7 +30,7 @@ func DefaultAddr() string {
 // IsSubcommand 判断参数是否为由 ctl 接管的顶层控制面子命令。
 func IsSubcommand(arg string) bool {
 	switch arg {
-	case "ls", "split", "run", "capture", "send", "wait":
+	case "ls", "split", "run", "capture", "send", "wait", "review":
 		return true
 	default:
 		return false
@@ -43,7 +43,7 @@ func Run(addr string, args []string, stdout, stderr io.Writer) int {
 		addr = DefaultAddr()
 	}
 	if len(args) == 0 {
-		fmt.Fprintln(stderr, "hivetty: 缺少子命令（可选 ls / split / run / capture / send / wait）")
+		fmt.Fprintln(stderr, "hivetty: 缺少子命令（可选 ls / split / run / capture / send / wait / review）")
 		return 2
 	}
 	switch args[0] {
@@ -59,6 +59,8 @@ func Run(addr string, args []string, stdout, stderr io.Writer) int {
 		return runSend(addr, args[1:], stdout, stderr)
 	case "wait":
 		return runWait(addr, args[1:], stdout, stderr)
+	case "review":
+		return runReview(addr, args[1:], stdout, stderr)
 	default:
 		fmt.Fprintf(stderr, "hivetty: 未知子命令 %q\n", args[0])
 		return 2
```

- [ ] **Step 6: 统一 Agent 的名字**

修改 `engine/workspace.go`：

```diff
--- a/engine/workspace.go
+++ b/engine/workspace.go
@@ -1490,6 +1490,9 @@ func (s *Workspace) Info() WorkspaceInfo {
 		tDetAgent := t.detectedAgent
 		if tDetAgent == "" && progRoot != nil && progRoot.App != "" {
 			tDetAgent = progRoot.App
+			if name, ok := knownAgents[strings.ToLower(tDetAgent)]; ok { // Claude Code 上报时自称 claude-code
+				tDetAgent = name
+			}
 		}
 		if tDetAgent == "" {
 			tDetAgent = t.hookAgent
```

- [ ] **Step 7: 运行，确认通过**

```bash
go test ./ctl ./engine -count=1 -run '^(TestReviewCommand|TestOSC7501StateDetectionPriorityAndSubTasks)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 8: 提交**

```bash
git add client/review_loop.go client/workspaces.go ctl/ctl.go ctl/review.go ctl/review_test.go engine/control_test.go engine/workspace.go main.go server/review_loop.go server/workspaces.go
git commit -F - <<'MSG'
feat: expose the review loop over HTTP and the CLI

hivetty review start/status/continue/stop drive the loop from a terminal. Also
report Claude Code as claude when only its own status names it, so clients can
rely on one name.
MSG
```

### Task 9: 界面

按钮在 Diff 面板底部，状态条和意见列表在 Diff 顶部，最近一轮的意见同时挂在对应的行上。不能开始时按钮置灰，原因写在悬停提示里。

**Files:**
- Create: `review_loop_ui.go`
- Modify: `diff_drawer.go`, `i18n_en.go`, `layout_state.go`, `main.go`, `palette_and_notify.go`, `session_restore.go`
- Test: `review_loop_ui_test.go`

**Interfaces:**
- Consumes: Task 8 的 `client.ReviewLoop` 系列类型和方法、`client.Workspace.ReviewLoop`。
- Produces:
  - `review_loop_ui.go`：`openReviewDialog(sid)`、`reviewModal()`、`reviewStartButton(sid)`、`reviewStrip(sid)`、`reviewAnnotation(sid, key)`、`reviewBadge(l)`。
  - 布局文件里多一个 `review`：上次选的审查方（按作者记）、轮数、要不要先看，以及收起了哪些结果。

- [ ] **Step 1: 写测试**

新建 `review_loop_ui_test.go`：

```go
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
)

// reviewDaemon 是只管审查循环的假 daemon，工作区是测试工作台里的 s-2，主终端里跑着 Claude。
type reviewDaemon struct {
	mu     sync.Mutex
	old    bool // 旧 daemon，没有审查接口
	refuse string
	ws     client.Workspace
	diffs  int
	starts []client.ReviewLoopRequest
	sent   [][]client.ReviewFinding
	stops  int
}

const reviewPatch = "--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,4 @@\n package a\n-var old = 1\n+var x = 1\n+var y = 2\n var z = 3\n"

// longPatch 有一百多行，第 100 行要滚下去才看得到。
var longPatch = "--- a/b.go\n+++ b/b.go\n@@ -1,1 +1,121 @@\n package b\n" + strings.Repeat("+var n int\n", 120)

func reviewDiff() client.Diff {
	return client.Diff{TaskID: "s-2", Files: []client.DiffFile{{Path: "a.go", Content: reviewPatch}, {Path: "b.go", Content: longPatch}}}
}

func (d *reviewDaemon) app(t *testing.T) (*app, *ui.Tester) {
	t.Helper()
	a := newTestWorkbench()
	a.selID = "s-2"
	a.agents = append(a.agents, client.Agent{Name: "codex", Bin: "codex", Available: true})
	ws := a.findWorkspace("s-2")
	ws.AgentState, ws.ReviewState = "idle", "none"
	ws.Terminals[0].DetectedAgent, ws.Terminals[0].AgentState = "claude", "idle"
	d.ws = *ws
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	handle := func(pattern string, fn func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.old && strings.Contains(r.URL.Path, "review-loop") {
				http.NotFound(w, r)
				return
			}
			fn(w, r)
		})
	}
	const loop = " /api/v1/workspaces/s-2/review-loop"
	handle("GET /api/v1/workspaces/s-2", func(w http.ResponseWriter, _ *http.Request) { reply(w, d.ws) })
	handle("GET /api/v1/workspaces/s-2/diff", func(w http.ResponseWriter, _ *http.Request) { d.diffs++; reply(w, reviewDiff()) })
	handle("GET"+loop, func(w http.ResponseWriter, _ *http.Request) { reply(w, map[string]any{"loop": d.ws.ReviewLoop}) })
	handle("POST"+loop, func(w http.ResponseWriter, r *http.Request) {
		if d.refuse != "" {
			w.WriteHeader(http.StatusConflict)
			reply(w, map[string]string{"error": d.refuse})
			return
		}
		var req client.ReviewLoopRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		d.starts = append(d.starts, req)
		d.ws.ReviewLoop = &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: req.Reviewer, ReviewerTID: "t-9", Round: 1, MaxRounds: req.MaxRounds, Confirm: req.Confirm, Phase: client.LoopReviewing}
		reply(w, map[string]any{"loop": d.ws.ReviewLoop})
	})
	handle("POST"+loop+"/continue", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Findings []client.ReviewFinding }
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.sent = append(d.sent, body.Findings)
		l := *d.ws.ReviewLoop
		if l.Phase == client.LoopConfirm {
			l.Phase, l.Detail = client.LoopFixing, ""
			l.Rounds = append([]client.ReviewRound(nil), l.Rounds...)
			l.Rounds[len(l.Rounds)-1].Findings = body.Findings
		} else {
			l.Phase, l.Detail = client.LoopReviewing, ""
		}
		d.ws.ReviewLoop = &l
		reply(w, map[string]any{"loop": &l})
	})
	handle("DELETE"+loop, func(w http.ResponseWriter, _ *http.Request) {
		d.stops++
		l := *d.ws.ReviewLoop
		l.Phase, l.Result, l.Detail = client.LoopDone, client.LoopStopped, "已停止"
		d.ws.ReviewLoop = &l
		reply(w, map[string]any{"loop": &l})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a.cli, a.skipDial = client.New(srv.URL), false
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")
	a.openDiffTab("s-2")
	tt := ui.NewTester(a.view, 1500, 900)
	waitUI(t, tt, "Diff", func() bool { return a.diffMap["s-2"] != nil })
	return a, tt
}

// setLoop 换掉假 daemon 里的审查，并像轮询那样同步到界面。
func (d *reviewDaemon) setLoop(a *app, tt *ui.Tester, l *client.ReviewLoop) {
	d.mu.Lock()
	d.ws.ReviewLoop = l
	ws := d.ws
	d.mu.Unlock()
	a.update(func() { a.upsertWorkspace(ws) })
	tt.Frame()
}

var (
	mustA    = client.ReviewFinding{Severity: client.SeverityMust, File: "a.go", Line: 3, Body: "y 没有初始化就用了"}
	mustB    = client.ReviewFinding{Severity: client.SeverityMust, File: "b.go", Line: 100, Body: "这里会越界"}
	outside  = client.ReviewFinding{Severity: client.SeveritySuggest, File: "docs/c.md", Line: 7, Body: "说明也要跟着改"}
	roundOne = client.ReviewRound{N: 1, Findings: []client.ReviewFinding{mustA, mustB, outside}, At: time.Unix(1, 0)}
)

func confirmLoop() *client.ReviewLoop {
	return &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: "codex", ReviewerTID: "t-9", Round: 1, MaxRounds: 3, Confirm: true,
		Phase: client.LoopConfirm, Detail: "第 1 轮有 2 个必须改的问题，看过再发给作者", Rounds: []client.ReviewRound{roundOne}}
}

func TestReviewDialogStartsAndRemembersChoices(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
	}
	click("让 Agent 审")
	waitUI(t, tt, "弹窗", func() bool { return a.reviewDialog.open })
	if got := a.reviewDialog; !reflect.DeepEqual(got.agents, []string{"claude", "codex"}) || got.agent != 1 || got.rounds != 2 {
		t.Fatalf("默认应由另一个 Agent 审三轮: %+v", got)
	}
	tt.Type(" 并发 ") // 打开时光标就在「重点看什么」里
	saveShot(t, tt, "review-dialog")

	d.mu.Lock()
	d.refuse = "没有改动可审"
	d.mu.Unlock()
	click("开始审查")
	waitUI(t, tt, "错误", func() bool { return tt.HasText("没有改动可审") })
	if !a.reviewDialog.open || a.reviewDialog.busy {
		t.Fatalf("没开始成的时候弹窗应留着，能再点一次: %+v", a.reviewDialog)
	}
	d.mu.Lock()
	d.refuse = ""
	d.mu.Unlock()

	click("Claude Code")
	click("2")
	click("每轮意见先给我看，我点了再发给作者")
	click("开始审查")
	waitUI(t, tt, "开始", func() bool { return !a.reviewDialog.open })
	want := client.ReviewLoopRequest{Reviewer: "claude", MaxRounds: 2, Focus: "并发", Confirm: true}
	if len(d.starts) != 1 || d.starts[0] != want {
		t.Fatalf("开始的参数: %+v", d.starts)
	}
	if !tt.HasText("第 1/2 轮 · Claude Code 正在审") || !tt.HasText("审查 1/2") {
		t.Fatalf("状态条和侧栏应写明进度: %q", tt.Texts())
	}

	// 下次打开沿用上次的选择，重开 app 也一样；重点是这一次的事，不沿用。
	b := newTestWorkbench()
	b.layoutPath = a.layoutPath
	b.loadLayoutState()
	b.agents, b.workspaces, b.selID = a.agents, []client.Workspace{*a.findWorkspace("s-2")}, "s-2"
	b.workspaces[0].ReviewLoop = nil
	b.openReviewDialog("s-2")
	if got := b.reviewDialog; got.agents[got.agent] != "claude" || got.rounds != 1 || !got.confirm || got.focus != "" {
		t.Fatalf("应沿用上次的选择: %+v", got)
	}
}

func TestReviewButtonSaysWhyItCannotStart(t *testing.T) {
	a := newTestWorkbench()
	set := func(change func(*client.Workspace)) string {
		ws := client.Workspace{ID: "s-9", Kind: "local", Terminals: []client.WorkspaceTerminal{{ID: "agent", Alive: true, DetectedAgent: "codex", AgentState: "done"}}}
		change(&ws)
		a.workspaces = []client.Workspace{ws}
		delete(a.diffMap, "s-9")
		return a.reviewBlocker("s-9")
	}
	if got := set(func(*client.Workspace) {}); got != "" {
		t.Fatalf("这时应该能开始: %s", got)
	}
	for want, change := range map[string]func(*client.Workspace){
		"SSH 工作区还不能让 Agent 审":          func(ws *client.Workspace) { ws.Kind, ws.SSHHost = "ssh", "dev" },
		"已经有一个审查在进行":                   func(ws *client.Workspace) { ws.ReviewLoop = &client.ReviewLoop{Phase: client.LoopPaused} },
		"工作区已合并，没有改动可审":                func(ws *client.Workspace) { ws.ReviewState = "merged" },
		"主终端里跑的不是 Claude Code 或 Codex": func(ws *client.Workspace) { ws.Terminals[0].DetectedAgent = "" },
		"作者在等你确认，处理完再开始":               func(ws *client.Workspace) { ws.Terminals[0].AgentState = "blocked" },
		"作者正在干活，停下来再开始":                func(ws *client.Workspace) { ws.Terminals[0].AgentState = "working" },
	} {
		if got := set(change); got != want {
			t.Errorf("应说明「%s」，得到「%s」", want, got)
		}
	}
	set(func(*client.Workspace) {})
	a.diffMap["s-9"] = &client.Diff{}
	if got := a.reviewBlocker("s-9"); got != "没有改动可审" {
		t.Errorf("没有改动时: %s", got)
	}
	a.openReviewDialog("s-9")
	if a.reviewDialog.open {
		t.Error("不能开始时不该打开弹窗")
	}
}

func TestReviewButtonHiddenOnOldDaemon(t *testing.T) {
	d := &reviewDaemon{old: true}
	a, tt := d.app(t)
	waitUI(t, tt, "隐藏按钮", func() bool { return a.reviewUnsupported })
	if tt.HasText("让 Agent 审") {
		t.Fatal("旧 daemon 没有审查接口，不该显示按钮")
	}
}

func TestReviewNotesShowInListAndDiff(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	before := d.diffs
	l := confirmLoop()
	l.Phase, l.Detail, l.Confirm = client.LoopFixing, "", false
	d.setLoop(a, tt, l)
	waitUI(t, tt, "重新采集 Diff", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.diffs == before+1 && a.diffMap["s-2"] != nil })
	for _, want := range []string{"第 1/3 轮 · Claude Code 正在改", "a.go:3", "b.go:100", "docs/c.md:7", "说明也要跟着改", "Codex · 第 1 轮"} {
		if !tt.HasText(want) {
			t.Errorf("界面上没有 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("发给作者") || tt.HasText("编辑") {
		t.Error("自动发回时没有要用户做的事")
	}
	if st := a.diffFor("s-2", a.diffMap["s-2"].Files[0]).state; len(st.Annotations) != 1 || st.Annotations[0].Line != 2 {
		t.Fatalf("a.go 的意见应挂在第 3 行: %+v", st.Annotations)
	}
	saveShot(t, tt, "review-fixing")

	// 点一条意见，切到那个文件并滚过去。
	if err := tt.Click("b.go:100"); err != nil {
		t.Fatal(err)
	}
	st := a.diffFor("s-2", a.diffMap["s-2"].Files[1]).state
	waitUI(t, tt, "滚到第 100 行", func() bool {
		tt.Advance(20 * time.Millisecond)
		top := st.LineTop(editor.DiffNew, 99) - st.ScrollY()
		return a.diffFile["s-2"] == "b.go" && st.ScrollY() > 0 && top > 0 && top < st.ViewportHeight()
	})
	saveShot(t, tt, "review-jump")

	// 复审时上一轮的行号对不上了，只留列表。
	next := *l
	next.Round, next.Phase = 2, client.LoopReviewing
	d.setLoop(a, tt, &next)
	if len(a.inlineNotes("s-2", "a.go")) != 0 || !tt.HasText("a.go:3") {
		t.Fatalf("复审时意见只在列表里: %q", tt.Texts())
	}

	// 有两轮以后可以往回翻；看着最近一轮时有新结果就跟过去。
	done := next
	done.Phase, done.Result, done.Detail = client.LoopDone, client.LoopPassed, "审查通过，还有 1 条建议"
	done.Rounds = []client.ReviewRound{roundOne, {N: 2, Findings: []client.ReviewFinding{{Severity: client.SeveritySuggest, File: "a.go", Line: 2, Body: "名字可以更清楚"}}, At: time.Unix(2, 0)}}
	d.setLoop(a, tt, &done)
	waitUI(t, tt, "第二轮", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("名字可以更清楚") })
	if tt.HasText("这里会越界") {
		t.Fatal("默认只看最近一轮")
	}
	saveShot(t, tt, "review-passed")
	if err := tt.Click("第 1 轮"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("这里会越界") {
		t.Fatal("应能翻到第一轮")
	}

	// 收起以后不再显示，下一次审查照常显示。
	if err := tt.Click("收起审查结果"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("审查通过，还有 1 条建议") || len(a.inlineNotes("s-2", "a.go")) != 0 {
		t.Fatal("收起后不该再显示")
	}
	again := *l
	again.ID = "review-2"
	d.setLoop(a, tt, &again)
	if !tt.HasText("第 1/3 轮 · Claude Code 正在改") {
		t.Fatal("新的审查应照常显示")
	}
}

func TestReviewNotesEditedBeforeSending(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	d.setLoop(a, tt, confirmLoop())
	waitUI(t, tt, "意见", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("发给作者") })
	click := func(k string) {
		t.Helper()
		if err := tt.Click(k); err != nil {
			t.Fatal(err)
		}
	}
	click("编辑 a.go:3")
	if a.reviewSendBlocker("s-2") == "" {
		t.Fatal("有意见正在改，先不能发")
	}
	saveShot(t, tt, "review-confirm")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("y 要先初始化")
	click("保存")
	click("建议 docs/c.md:7") // 建议改成必须改
	click("删除 b.go:100")
	a.update(func() {
		a.comments["s-2"] = []*diffComment{
			{ID: "cm-1", File: "a.go", Side: editor.DiffNew, FileLine: 2, Body: "x 换个名字"},
			{ID: "cm-2", File: "a.go", Side: editor.DiffOld, FileLine: 2, Snippet: "var old = 1", Body: "别删"},
			{ID: "cm-3", File: "a.go", Side: editor.DiffNew, FileLine: 4, Draft: "没写完", Editing: true},
		}
	})
	tt.Frame()
	if tt.HasText("⏎ 回传并发送") {
		t.Fatal("等确认时批注和意见一起发，不该再有一个发送按钮")
	}

	// 轮询带来同样的意见时，改过的不能丢。
	d.setLoop(a, tt, confirmLoop())
	if !tt.HasText("y 要先初始化") {
		t.Fatalf("改过的意见丢了: %q", tt.Texts())
	}
	if err := tt.Click("发给作者"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "发出", func() bool { return tt.HasText("第 1/3 轮 · Claude Code 正在改") })
	edited, changed := mustA, outside
	edited.Body, changed.Severity = "y 要先初始化", client.SeverityMust
	want := []client.ReviewFinding{edited, changed,
		{Severity: client.SeverityMust, File: "a.go", Line: 2, Body: "x 换个名字"},
		{Severity: client.SeverityMust, File: "a.go", Body: "别删\n（说的是改动前的第 2 行：var old = 1）"}}
	if len(d.sent) != 1 || !reflect.DeepEqual(d.sent[0], want) {
		t.Fatalf("发出去的意见:\n%+v\n应为\n%+v", d.sent, want)
	}
	if left := a.comments["s-2"]; len(left) != 1 || left[0].ID != "cm-3" {
		t.Fatalf("发出去的批注应清掉，没写完的留着: %+v", left)
	}
}

func TestReviewPauseContinueAndStop(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	l := &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: "codex", Round: 1, MaxRounds: 3, Phase: client.LoopPaused, Detail: "Codex 停了一阵，没有交出结果"}
	d.setLoop(a, tt, l)
	if !tt.HasText("审查已暂停：Codex 停了一阵，没有交出结果") || !tt.HasText("审查 1/3 · 已暂停") {
		t.Fatalf("暂停要写明原因: %q", tt.Texts())
	}
	saveShot(t, tt, "review-paused")
	if err := tt.Click("继续"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "继续", func() bool { return tt.HasText("第 1/3 轮 · Codex 正在审") })
	if len(d.sent) != 1 || d.sent[0] != nil {
		t.Fatalf("暂停后继续不带意见: %+v", d.sent)
	}
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "停止", func() bool { return tt.HasText("审查已停止") })
	if d.stops != 1 || tt.HasText("审查 1/3") {
		t.Fatalf("停止后侧栏不再显示进度: %d %q", d.stops, tt.Texts())
	}
}

func TestSessionSnapshotSkipsReviewer(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces = []client.Workspace{{ID: "s-1", Dir: "/tmp/demo", ReviewLoop: &client.ReviewLoop{ReviewerTID: "t-9"}, Terminals: []client.WorkspaceTerminal{
		{ID: "agent", Role: "agent"}, {ID: "t-9", Role: "agent", AgentSessionID: "reviewer", ResumeAgent: "codex"}}}}
	if got := a.captureSessionSnapshots(); len(got) != 1 || len(got[0].Terminals) != 1 || got[0].Terminals[0].ID != "agent" {
		t.Fatalf("审查方不能当普通会话恢复，那样它就能改代码了: %+v", got)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test . -count=1 -run '^(TestReviewDialogStartsAndRemembersChoices|TestReviewButtonSaysWhyItCannotStart|TestReviewButtonHiddenOnOldDaemon|TestReviewNotesShowInListAndDiff|TestReviewNotesEditedBeforeSending|TestReviewPauseContinueAndStop|TestSessionSnapshotSkipsReviewer)$'
```

应看到：

```text
a.reviewDialog undefined (type *app has no field or method reviewDialog)
a.reviewBlocker undefined (type *app has no field or method reviewBlocker)
```

- [ ] **Step 3: 写界面**

新建 `review_loop_ui.go`：

```go
package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
)

// ── 让另一个 Agent 审：开始审查的弹窗、Diff 顶部的状态条、对应行上的意见 ──

// reviewAgentNames 是能写、也能审的 Agent，daemon 只认这两个。
var reviewAgentNames = []string{"claude", "codex"}

// maxReviewRounds 是弹窗里最多能选几轮，和 daemon 的上限一致。
const maxReviewRounds = 5

// reviewDialog 是「让 Agent 审」弹窗。
type reviewDialog struct {
	open    bool
	wid     string
	author  string
	agents  []string // 可选的审查方
	agent   int      // 选中 agents 里的第几个
	rounds  int      // 选中第几项，0 是 1 轮
	focus   string
	confirm bool
	busy    bool
	err     string
}

// reviewPrefs 是上次开始审查时的选择，跟布局一起存。
type reviewPrefs struct {
	Reviewer map[string]string `json:"reviewer,omitempty"` // 作者 → 审查方
	Rounds   int               `json:"rounds,omitempty"`
	Confirm  bool              `json:"confirm,omitempty"`
	Hidden   map[string]string `json:"hidden,omitempty"` // 工作区 → 收起了结果的那次审查
}

// reviewNote 是界面上的一条意见。等确认时可以改，改完一起发给作者。
type reviewNote struct {
	client.ReviewFinding
	key     string
	editing bool
	draft   string
}

// reviewNotes 是一轮意见和在它上面做的改动。
type reviewNotes struct {
	loop    string
	round   int
	source  []client.ReviewFinding
	notes   []*reviewNote
	touched bool
}

func reviewAgentLabel(name string) string { return agentChipLabel(client.Agent{Name: name}) }

func (a *app) reviewLoop(sid string) *client.ReviewLoop {
	if ws := a.findWorkspace(sid); ws != nil {
		return ws.ReviewLoop
	}
	return nil
}

// shownReview 是状态条上该显示的审查：进行中的一直显示，结束的显示到用户收起为止。
func (a *app) shownReview(sid string) *client.ReviewLoop {
	l := a.reviewLoop(sid)
	if l == nil || !l.Active() && a.reviewPrefs.Hidden[sid] == l.ID {
		return nil
	}
	return l
}

// reviewBlocker 说明为什么现在不能开始审查，可以开始则为空。说法和 daemon 一致，daemon 会再查一遍。
func (a *app) reviewBlocker(sid string) string {
	ws := a.findWorkspace(sid)
	if ws == nil {
		return tr("没有选中工作区")
	}
	if isSSHWorkspace(ws) {
		return tr("SSH 工作区还不能让 Agent 审")
	}
	if ws.ReviewLoop.Active() {
		return trDaemon("已经有一个审查在进行")
	}
	if ws.ReviewState == "merged" {
		return trDaemon("工作区已合并，没有改动可审")
	}
	main := terminalByID(ws, "agent")
	if main == nil || !main.Alive || !slices.Contains(reviewAgentNames, main.DetectedAgent) {
		return trDaemon("主终端里跑的不是 Claude Code 或 Codex")
	}
	switch main.AgentState {
	case "blocked":
		return trDaemon("作者在等你确认，处理完再开始")
	case "working":
		return trDaemon("作者正在干活，停下来再开始")
	}
	if d := a.diffMap[sid]; d != nil && d.Err == "" && len(d.Files) == 0 {
		return trDaemon("没有改动可审")
	}
	return ""
}

// checkReviewSupport 问一次 daemon 认不认识审查接口，旧 daemon 不认识，就不显示按钮。
func (a *app) checkReviewSupport(sid string) {
	if a.skipDial || a.cli == nil || isSSHWorkspace(a.findWorkspace(sid)) {
		return
	}
	cli := a.cli
	go func() {
		_, err := cli.ReviewLoop(sid)
		a.update(func() { a.reviewUnsupported = oldDaemonError(err) })
	}()
}

// ── 弹窗 ──

// openReviewDialog 打开「让 Agent 审」弹窗，不能开始时说明原因。
func (a *app) openReviewDialog(sid string) {
	if why := a.reviewBlocker(sid); why != "" {
		a.notify(why)
		return
	}
	author := terminalByID(a.findWorkspace(sid), "agent").DetectedAgent
	var agents []string
	for _, ag := range a.visibleSelectableAgents() {
		if name := strings.ToLower(ag.Name); ag.Available && slices.Contains(reviewAgentNames, name) {
			agents = append(agents, name)
		}
	}
	if !slices.Contains(agents, author) { // 它正在主终端里跑，肯定能用
		agents = append(agents, author)
	}
	slices.Sort(agents)
	// 用上次选的；没选过就选和作者不同的那个。
	pick := slices.Index(agents, a.reviewPrefs.Reviewer[author])
	if pick < 0 {
		pick = max(0, slices.IndexFunc(agents, func(name string) bool { return name != author }))
	}
	rounds := a.reviewPrefs.Rounds
	if rounds < 1 || rounds > maxReviewRounds {
		rounds = 3
	}
	a.reviewDialog = reviewDialog{open: true, wid: sid, author: author, agents: agents, agent: pick, rounds: rounds - 1, confirm: a.reviewPrefs.Confirm}
}

func (a *app) submitReviewDialog() {
	d := &a.reviewDialog
	if !d.open || d.busy || d.agent < 0 || d.agent >= len(d.agents) || a.cli == nil {
		return
	}
	d.busy, d.err = true, ""
	cli, wid, author := a.cli, d.wid, d.author
	req := client.ReviewLoopRequest{Reviewer: d.agents[d.agent], MaxRounds: d.rounds + 1, Focus: strings.TrimSpace(d.focus), Confirm: d.confirm}
	go func() {
		_, err := cli.StartReviewLoop(wid, req)
		ws, gErr := cli.GetWorkspace(wid)
		a.update(func() {
			current := a.reviewDialog.open && a.reviewDialog.wid == wid
			if err != nil {
				if oldDaemonError(err) {
					err = errors.New(tr("后台服务还是旧版本，重启 Hivetty 后再试"))
				}
				if current {
					a.reviewDialog.busy, a.reviewDialog.err = false, trErr(err)
				} else {
					a.notifyErr(tr("开始审查失败"), err)
				}
				return
			}
			if current {
				a.reviewDialog.open = false
			}
			if a.reviewPrefs.Reviewer == nil {
				a.reviewPrefs.Reviewer = map[string]string{}
			}
			a.reviewPrefs.Reviewer[author] = req.Reviewer
			a.reviewPrefs.Rounds, a.reviewPrefs.Confirm = req.MaxRounds, req.Confirm
			a.saveLayoutIfChanged()
			if gErr == nil {
				a.upsertWorkspace(ws)
			}
		})
	}()
}

func (a *app) reviewModal() {
	d := &a.reviewDialog
	open := binding(a, &d.open)
	closeModal := func() { a.reviewDialog.open = false }
	a.trackOverlay(&d.open, func() {})
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 480 })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("让 Agent 审")).Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.Grow(1))
			a.formCloseButton("review-close", "关闭", "关闭弹窗 (Esc)", closeModal)
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(12)).Children(func() {
			reactiveField(a.localeText("谁来审"), func(ui.Element) {
				var labels []func() string
				for _, name := range a.reviewDialog.agents {
					labels = append(labels, func() string { return reviewAgentLabel(name) })
				}
				reactiveSegmented(binding(a, &d.agent), true, labels...).Key("review-agent").Label(a.localeText("谁来审")).OnChange(onUI(a, func() {}))
			})
			reactiveField(a.localeText("最多几轮"), func(ui.Element) {
				var labels []func() string
				for n := range maxReviewRounds {
					labels = append(labels, func() string { return fmt.Sprint(n + 1) })
				}
				reactiveSegmented(binding(a, &d.rounds), true, labels...).Key("review-rounds").Label(a.localeText("最多几轮")).OnChange(onUI(a, func() {}))
			})
			reactiveField(a.localeText("重点看什么（可不填）"), func(caption ui.Element) {
				ui.TextInput(binding(a, &d.focus)).Placeholder(a.localeText("比如：并发时会不会丢数据")).OnChange(onUI(a, func() {})).OnSubmit(onUI(a, a.submitReviewDialog)).
					Key("review-focus").AutoFocus().LabelledBy(caption).Style(style.Width(style.Fill))
			})
			ui.Checkbox(binding(a, &d.confirm), tr("每轮意见先给我看，我点了再发给作者")).Key("review-confirm").Style(style.FontSize(12)).OnChange(onUI(a, func() {}))
			ui.Text(func() string {
				a.observe()
				return trf("审查方在右边分屏里打开，只能读代码，不能改，也跑不了测试。必须改的意见发给 %s，改完再审，直到没有必须改的。", reviewAgentLabel(a.reviewDialog.author))
			}).Style(style.FontSize(11), style.LineHeight(1.5), style.TextColor(style.Palette.TextMuted), style.Width(style.Fill))
			ui.Show(func() bool { a.observe(); return a.reviewDialog.err != "" }, func() {
				ui.Text(func() string { a.observe(); return a.reviewDialog.err }).Key("review-error").Style(style.FontSize(12), style.TextColor(style.Palette.Danger), style.Width(style.Fill))
			})
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Align(style.Center),
			style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) }), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Spacer()
			ui.Button(a.localeText("取消")).Key("review-cancel").OnClick(onUI(a, closeModal))
			ui.PrimaryButton(func() string {
				a.observe()
				if a.reviewDialog.busy {
					return tr("正在准备…")
				}
				return tr("开始审查")
			}).Key("review-submit").Disabled(func() bool { a.observe(); return a.reviewDialog.busy }).OnClick(onUI(a, a.submitReviewDialog))
		})
	})
}

// reviewStartButton 是 Diff 面板底部的「让 Agent 审」。
func (a *app) reviewStartButton(sid string) {
	ui.Show(func() bool {
		a.observe()
		ws := a.findWorkspace(sid)
		return ws != nil && !a.reviewUnsupported && !isSSHWorkspace(ws)
	}, func() {
		why := func() string { a.observe(); return a.reviewBlocker(sid) }
		ui.Button(a.localeText("让 Agent 审")).Key("review-start").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11), style.NoShrink(true)).
			Disabled(func() bool { return why() != "" }).
			Tooltip(func() string {
				if w := why(); w != "" {
					return w
				}
				return tr("让另一个 Agent 审这些改动，意见自动发回给作者")
			}).OnClick(onUI(a, func() { a.openReviewDialog(sid) }))
	})
}

// ── 状态条 ──

// reviewHeadline 是状态条上的一句话。
func reviewHeadline(l *client.ReviewLoop) string {
	if l == nil {
		return ""
	}
	switch l.Phase {
	case client.LoopReviewing:
		return trf("第 %d/%d 轮 · %s 正在审", l.Round, l.MaxRounds, reviewAgentLabel(l.Reviewer))
	case client.LoopFixing:
		return trf("第 %d/%d 轮 · %s 正在改", l.Round, l.MaxRounds, reviewAgentLabel(l.Author))
	case client.LoopPaused:
		return trf("审查已暂停：%s", trDaemon(l.Detail))
	}
	if l.Result == client.LoopStopped {
		if l.Detail == "已停止" {
			return tr("审查已停止")
		}
		return trf("审查已停止：%s", trDaemon(l.Detail))
	}
	return trDaemon(l.Detail)
}

// reviewBadge 是侧栏卡片上的一行，没有进行中的审查则为空。
func reviewBadge(l *client.ReviewLoop) string {
	if !l.Active() {
		return ""
	}
	badge := trf("审查 %d/%d", l.Round, l.MaxRounds)
	switch l.Phase {
	case client.LoopConfirm:
		badge += " · " + tr("意见等你看")
	case client.LoopPaused:
		badge += " · " + tr("已暂停")
	}
	return badge
}

// reviewWaitsForUser 报告审查停在这里等人。
func reviewWaitsForUser(l *client.ReviewLoop) bool {
	return l != nil && (l.Phase == client.LoopConfirm || l.Phase == client.LoopPaused || l.Result == client.LoopDisagreed || l.Result == client.LoopUnresolved)
}

func (a *app) reviewStrip(sid string) {
	loop := func() *client.ReviewLoop { a.observe(); return a.shownReview(sid) }
	phase := func() string {
		if l := loop(); l != nil {
			return l.Phase
		}
		return ""
	}
	busy := func() bool { a.observe(); return a.reviewBusy[sid] }
	color := func() style.Color {
		l, pal := loop(), a.palette()
		switch {
		case reviewWaitsForUser(l):
			return style.Hex(pal.Warn)
		case l != nil && l.Result == client.LoopPassed:
			return style.Hex(pal.Success)
		case l.Active():
			return style.Hex(pal.Accent)
		}
		return style.Hex(pal.Muted)
	}
	small := style.Of(style.Height(24), style.Radius(radiusSm), style.FontSize(11), style.NoShrink(true))
	ui.Show(func() bool { return loop() != nil }, func() {
		ui.Column().Key("review-strip").Style(style.Width(style.Fill), style.Padding(6, 10, 6, 12), style.Gap(4), style.NoShrink(true),
			style.Background(a.diffColor(func(p themePalette) string { return p.SidebarBg })), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.MinHeight(24)).Children(func() {
				ui.Text(func() string { return reviewHeadline(loop()) }).Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(color), style.Grow(1), style.Shrink(1))
				ui.Show(func() bool { return phase() == client.LoopConfirm }, func() {
					ui.PrimaryButton(a.localeText("发给作者")).Key("review-send").Style(small).
						Disabled(func() bool { return busy() || a.reviewSendBlocker(sid) != "" }).
						Tooltip(func() string {
							a.observe()
							if why := a.reviewSendBlocker(sid); why != "" {
								return why
							}
							return tr("只发必须改的。你在 Diff 里写的批注会一起发")
						}).OnClick(onUI(a, func() { a.sendReviewNotes(sid) }))
				})
				ui.Show(func() bool { return phase() == client.LoopPaused }, func() {
					ui.PrimaryButton(a.localeText("继续")).Key("review-continue").Style(small).Disabled(busy).OnClick(onUI(a, func() {
						a.reviewAct(sid, tr("继续审查失败"), func(cli *client.Client) (*client.ReviewLoop, error) { return cli.ContinueReviewLoop(sid, nil) }, nil)
					}))
				})
				ui.Show(func() bool { return phase() != client.LoopDone }, func() {
					ui.Button(a.localeText("停止")).Key("review-stop").Style(small).Disabled(busy).
						Tooltip(a.localeText("不再往下走。正在干活的 Agent 不会被打断")).OnClick(onUI(a, func() {
						a.reviewAct(sid, tr("停止审查失败"), func(cli *client.Client) (*client.ReviewLoop, error) { return cli.StopReviewLoop(sid) }, nil)
					}))
				}, func() {
					a.diffIconButton("review-hide", iconClose, 10, 24, 24, "收起审查结果", "收起审查结果", onUI(a, func() { a.hideReview(sid) }))
				})
			})
			a.reviewNoteList(sid)
		})
	})
}

func (a *app) hideReview(sid string) {
	if l := a.reviewLoop(sid); l != nil {
		if a.reviewPrefs.Hidden == nil {
			a.reviewPrefs.Hidden = map[string]string{}
		}
		a.reviewPrefs.Hidden[sid] = l.ID
		a.saveLayoutIfChanged()
	}
}

// reviewAct 执行继续、发送、停止，做完后取一次工作区；done 在成功后运行。
func (a *app) reviewAct(sid, failed string, call func(*client.Client) (*client.ReviewLoop, error), done func()) {
	if a.cli == nil || a.reviewBusy[sid] {
		return
	}
	if a.reviewBusy == nil {
		a.reviewBusy = map[string]bool{}
	}
	a.reviewBusy[sid] = true
	cli := a.cli
	go func() {
		_, err := call(cli)
		ws, gErr := cli.GetWorkspace(sid)
		a.update(func() {
			delete(a.reviewBusy, sid)
			if gErr == nil {
				a.upsertWorkspace(ws)
			}
			if err != nil {
				a.notifyErr(failed, err)
			} else if done != nil {
				done()
			}
		})
	}()
}

// ── 意见 ──

// reviewRoundShown 是正在看的那一轮：默认最近一轮，可以往回翻。还没有结果时为 nil。
func (a *app) reviewRoundShown(sid string) *client.ReviewRound {
	l := a.shownReview(sid)
	if l == nil || len(l.Rounds) == 0 {
		return nil
	}
	if i := slices.IndexFunc(l.Rounds, func(r client.ReviewRound) bool { return r.N == a.reviewRound[l.ID] }); i >= 0 {
		return &l.Rounds[i]
	}
	return &l.Rounds[len(l.Rounds)-1]
}

// notesOf 返回一轮意见。最近一轮在等确认时可以改，改动留在这里，发出去或者换了一轮才丢掉。
func (a *app) notesOf(sid string, l *client.ReviewLoop, r *client.ReviewRound) *reviewNotes {
	if l == nil || r == nil {
		return &reviewNotes{}
	}
	key := fmt.Sprintf("%s\x00%d", sid, r.N)
	n := a.reviewNotes[key]
	if n != nil && n.loop == l.ID && slices.Equal(n.source, r.Findings) && (!n.touched || l.Phase == client.LoopConfirm) {
		return n
	}
	n = &reviewNotes{loop: l.ID, round: r.N, source: r.Findings}
	for i, f := range r.Findings {
		n.notes = append(n.notes, &reviewNote{ReviewFinding: f, key: fmt.Sprintf("review-%s-%d-%d", l.ID, r.N, i)})
	}
	if a.reviewNotes == nil {
		a.reviewNotes = map[string]*reviewNotes{}
	}
	a.reviewNotes[key] = n
	return n
}

// latestNotes 是最近一轮的意见。
func (a *app) latestNotes(sid string) *reviewNotes {
	l := a.shownReview(sid)
	if l == nil || len(l.Rounds) == 0 {
		return &reviewNotes{}
	}
	return a.notesOf(sid, l, &l.Rounds[len(l.Rounds)-1])
}

func (a *app) shownNotes(sid string) *reviewNotes {
	return a.notesOf(sid, a.shownReview(sid), a.reviewRoundShown(sid))
}

// inlineNotes 是该显示在某个文件里的意见。作者改过、正在复审时，上一轮的行号已经对不上了，不显示。
func (a *app) inlineNotes(sid, file string) []*reviewNote {
	l, n := a.shownReview(sid), a.latestNotes(sid)
	if l == nil || n.round != l.Round {
		return nil
	}
	var out []*reviewNote
	for _, note := range n.notes {
		if note.File == file && note.Line > 0 {
			out = append(out, note)
		}
	}
	return out
}

func (a *app) findNote(sid, key string) *reviewNote {
	for _, note := range a.latestNotes(sid).notes {
		if note.key == key {
			return note
		}
	}
	return nil
}

func (a *app) deleteNote(sid, key string) {
	n := a.latestNotes(sid)
	n.touched = true
	n.notes = slices.DeleteFunc(slices.Clone(n.notes), func(note *reviewNote) bool { return note.key == key })
}

// notesEditable 报告正在看的这一轮能不能改。
func (a *app) notesEditable(sid string) bool {
	l := a.shownReview(sid)
	return l != nil && l.Phase == client.LoopConfirm && a.shownNotes(sid) == a.latestNotes(sid)
}

// reviewSendBlocker 说明为什么还不能发给作者。
func (a *app) reviewSendBlocker(sid string) string {
	must := len(a.savedComments(sid))
	for _, note := range a.latestNotes(sid).notes {
		if note.editing {
			return tr("有一条意见还没改完")
		}
		if note.Severity == client.SeverityMust {
			must++
		}
	}
	if must == 0 {
		return trDaemon("没有要发给作者的意见")
	}
	return ""
}

// sendReviewNotes 把看过的意见发给作者，用户自己写的批注算必须改的，一起发。
func (a *app) sendReviewNotes(sid string) {
	if a.reviewSendBlocker(sid) != "" {
		return
	}
	var findings []client.ReviewFinding
	for _, note := range a.latestNotes(sid).notes {
		findings = append(findings, note.ReviewFinding)
	}
	comments := a.savedComments(sid)
	for _, cm := range comments {
		findings = append(findings, commentFinding(cm))
	}
	a.reviewAct(sid, tr("发给作者失败"), func(cli *client.Client) (*client.ReviewLoop, error) {
		return cli.ContinueReviewLoop(sid, findings)
	}, func() {
		for _, cm := range comments {
			a.deleteComment(sid, cm.ID)
		}
	})
}

// commentFinding 把用户的批注变成一条必须改的意见。意见的行号说的是改动后的文件，删掉的行只能写在正文里。
func commentFinding(cm *diffComment) client.ReviewFinding {
	f := client.ReviewFinding{Severity: client.SeverityMust, File: cm.File, Line: cm.FileLine, Body: strings.TrimSpace(cm.Body)}
	if cm.Side == editor.DiffOld {
		f.Line = 0
		f.Body += "\n" + trf("（说的是改动前的第 %d 行：%s）", cm.FileLine, cm.Snippet)
	}
	return f
}

// forgetReview 清掉一个工作区的审查界面状态。
func (a *app) forgetReview(sid string) {
	delete(a.reviewPrefs.Hidden, sid)
	delete(a.reviewDiffSeen, sid)
	maps.DeleteFunc(a.reviewNotes, func(key string, _ *reviewNotes) bool { return strings.HasPrefix(key, sid+"\x00") })
}

// bufLine 找改动后文件的某一行在 Diff 里是第几行，不在这次改动里则为 -1。
func (pd *parsedFileDiff) bufLine(fileLine int) int { return slices.Index(pd.newLines, fileLine) }

// jumpToNote 切到意见说的文件，滚到那一行。
func (a *app) jumpToNote(sid string, note *reviewNote) {
	f, ok := a.noteFile(sid, note)
	if !ok {
		return
	}
	a.diffFileFilter = ""
	a.diffFile[sid] = f.Path
	if pd := a.diffFor(sid, f); pd != nil {
		if line := pd.bufLine(note.Line); line >= 0 {
			a.diffJump = diffJump{sid: sid, path: f.Path, line: line}
		}
	}
}

// diffJump 是 Diff 编辑器接下来要滚到的地方，编辑器滚过去后清掉。
type diffJump struct {
	sid, path string
	line      int
}

func (a *app) noteFile(sid string, note *reviewNote) (client.DiffFile, bool) {
	if d := a.diffMap[sid]; d != nil && note.File != "" {
		if i := slices.IndexFunc(d.Files, func(f client.DiffFile) bool { return f.Path == note.File }); i >= 0 {
			return d.Files[i], true
		}
	}
	return client.DiffFile{}, false
}

// severityChip 标明一条意见是必须改还是建议。给了 toggle 就是按钮，点一下换成另一种；where 说的是哪一条，念给读屏听。
func (a *app) severityChip(severity func() string, where func() string, toggle func()) {
	must := func() bool { return severity() == client.SeverityMust }
	color := func() style.Color {
		a.observe()
		if must() {
			return style.Hex(a.palette().Warn)
		}
		return style.Hex(a.palette().Muted)
	}
	label := func() string {
		a.observe()
		if must() {
			return tr("必须改")
		}
		return tr("建议")
	}
	look := style.Of(style.Padding(1, 5, 1, 5), style.Radius(radiusXs), style.NoShrink(true), style.Background(func() style.Color { return color().Alpha(0.15) }))
	text := func() {
		ui.Text(label).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(color))
	}
	if toggle == nil {
		ui.Row().Style(look).Children(text)
		return
	}
	ui.ButtonBase().Label(func() string { return label() + " " + where() }).Style(look, style.Cursor(style.CursorPointer)).OnClick(toggle).Tooltip(func() string {
		if must() {
			return a.localeText("改成建议，不发给作者")()
		}
		return a.localeText("改成必须改，发给作者")()
	}).Children(text)
}

// reviewNoteList 列出一轮的全部意见。不在这次改动里的只有这里看得到，前几轮也在这里翻。
func (a *app) reviewNoteList(sid string) {
	rounds := func() []int {
		a.observe()
		var out []int
		if l := a.shownReview(sid); l != nil {
			for _, r := range l.Rounds {
				out = append(out, r.N)
			}
		}
		return out
	}
	shown := func() int {
		a.observe()
		if r := a.reviewRoundShown(sid); r != nil {
			return r.N
		}
		return 0
	}
	notes := func() []*reviewNote { a.observe(); return a.shownNotes(sid).notes }
	ui.Show(func() bool { return len(rounds()) > 1 }, func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Wrap(true)).Children(func() {
			ui.For(rounds, func(n int) int { return n }, func(n int) {
				on := func() bool { return shown() == n }
				ui.ButtonBase().Key(fmt.Sprintf("review-round-%d", n)).Label(func() string { a.observe(); return trf("第 %d 轮", n) }).
					Style(style.Height(20), style.Padding(0, 7, 0, 7), style.Radius(radiusXs), style.Align(style.Center),
						style.Background(func() style.Color {
							if on() {
								return style.Hex(a.palette().SurfaceSel)
							}
							return style.Transparent
						}), style.Hover(style.Background(style.Palette.SurfaceHover))).
					OnClick(onUI(a, func() {
						if l := a.shownReview(sid); l != nil {
							if a.reviewRound == nil {
								a.reviewRound = map[string]int{}
							}
							a.reviewRound[l.ID] = n
							if n == l.Rounds[len(l.Rounds)-1].N {
								delete(a.reviewRound, l.ID) // 看着最近一轮时，有新的就跟过去
							}
						}
					})).Children(func() {
					ui.Text(func() string { a.observe(); return trf("第 %d 轮", n) }).Style(style.FontSize(11), style.TextColor(func() style.Color {
						if on() {
							return style.Hex(a.palette().Text)
						}
						return style.Hex(a.palette().Muted)
					}))
				})
			})
		})
	})
	ui.Show(func() bool { return shown() > 0 && len(notes()) == 0 }, func() {
		ui.Text(a.localeText("这一轮没有意见")).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted))
	})
	ui.Show(func() bool { return len(notes()) > 0 }, func() {
		ui.ScrollView().Key("review-notes").Style(style.Width(style.Fill), style.MaxHeight(200)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 10, 0, 0), style.Gap(2)).Children(func() { // 右边留给滚动条
				ui.For(notes, func(n *reviewNote) string { return n.key }, func(n *reviewNote) { a.reviewNoteRow(sid, n) })
			})
		})
	})
}

func (a *app) reviewNoteRow(sid string, n *reviewNote) {
	editable := func() bool { a.observe(); return a.notesEditable(sid) }
	where := func() string {
		if n.File == "" {
			return a.localeText("整体")()
		}
		if n.Line > 0 {
			return fmt.Sprintf("%s:%d", n.File, n.Line)
		}
		return n.File
	}
	inDiff := func() bool { a.observe(); _, ok := a.noteFile(sid, n); return ok }
	severity := func() string { a.observe(); return n.Severity }
	small := style.Of(style.Height(20), style.Radius(radiusXs), style.FontSize(10), style.NoShrink(true))
	ui.Column().Style(style.Width(style.Fill), style.Padding(4, 0, 4, 0), style.Gap(3)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.MinHeight(20)).Children(func() {
			ui.DynamicOn(editable, func(on bool) {
				var toggle func()
				if on {
					toggle = onUI(a, func() {
						if n.Severity == client.SeverityMust {
							n.Severity = client.SeveritySuggest
						} else {
							n.Severity = client.SeverityMust
						}
						a.latestNotes(sid).touched = true
					})
				}
				a.severityChip(severity, where, toggle)
			})
			ui.ButtonBase().Label(where).Style(style.Direction(style.Horizontal), style.Justify(style.Start), style.Radius(radiusXs), style.Shrink(1), style.Grow(1)).
				Disabled(func() bool { return !inDiff() }).
				Tooltip(func() string {
					if inDiff() {
						return a.localeText("在 Diff 里看")()
					}
					return a.localeText("不在这次改动里")()
				}).OnClick(onUI(a, func() { a.jumpToNote(sid, n) })).Children(func() {
				ui.Text(where).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.SingleLine(true), style.TextColor(func() style.Color {
					if inDiff() {
						return style.Hex(a.palette().Accent)
					}
					return style.Hex(a.palette().Muted)
				}))
			})
			ui.Show(func() bool { return editable() && !n.editing }, func() {
				ui.Button(a.localeText("编辑")).Label(func() string { return a.localeText("编辑")() + " " + where() }).Style(small).OnClick(onUI(a, func() { n.draft, n.editing = n.Body, true }))
				ui.Button(a.localeText("删除")).Label(func() string { return a.localeText("删除")() + " " + where() }).Style(small, style.TextColor(style.Palette.Danger)).OnClick(onUI(a, func() { a.deleteNote(sid, n.key) }))
			})
		})
		ui.Show(func() bool { return editable() && n.editing }, func() {
			draft := binding(a, &n.draft)
			ui.OnCleanup(func() { delete(a.widgetBindings, &n.draft) })
			ui.TextArea(draft).Key("review-draft-"+n.key).AutoFocus().Label(a.localeText("改这条意见")).OnChange(onUI(a, func() {})).
				Style(style.Width(style.Fill), style.Height(64), style.FontSize(12), style.LineHeight(1.45))
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Justify(style.End)).Children(func() {
				ui.Button(a.localeText("取消")).Style(small).OnClick(onUI(a, func() { n.editing = false }))
				ui.PrimaryButton(a.localeText("保存")).Style(small).
					Disabled(func() bool { return strings.TrimSpace(draft.Get()) == "" }).OnClick(onUI(a, func() {
					n.Body, n.editing = strings.TrimSpace(n.draft), false
					a.latestNotes(sid).touched = true
				}))
			})
		}, func() {
			ui.Text(func() string { a.observe(); return n.Body }).Style(style.FontSize(12), style.LineHeight(1.45), style.Width(style.Fill))
		})
	})
}

// noteLines 估计一条意见在 Diff 里占几行，最多 5 行，放不下的到顶部列表里看。
func noteLines(body string) int {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		n += max(1, (cellWidth(line)+59)/60)
	}
	return min(n, 5)
}

func noteHeight(body string) float32 { return 38 + 18*float32(noteLines(body)) }

// reviewAnnotation 是 Diff 对应行下面的一条意见。
func (a *app) reviewAnnotation(sid, key string) {
	note := func() reviewNote {
		a.observe()
		if n := a.findNote(sid, key); n != nil {
			return *n
		}
		return reviewNote{}
	}
	ui.Column().Key("ann-"+key).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(6, 10, 6, 10), style.Gap(4),
		style.Background(style.Palette.SurfaceHover), style.BorderWidth(1), style.BorderColor(a.diffColor(func(p themePalette) string { return p.BorderStrong })), style.Radius(radiusSm)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			a.severityChip(func() string { return note().Severity }, nil, nil)
			ui.Text(func() string {
				a.observe()
				l := a.reviewLoop(sid)
				if l == nil {
					return ""
				}
				return trf("%s · 第 %d 轮", reviewAgentLabel(l.Reviewer), a.latestNotes(sid).round)
			}).Style(style.FontSize(10), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
		body := func() string { return note().Body }
		ui.Text(body).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(style.Palette.Text), style.Width(style.Fill),
			style.MaxLines(func() int { return noteLines(body()) })).Tooltip(body)
	})
}
```

- [ ] **Step 4: 接进 Diff 面板**

修改 `diff_drawer.go`：

```diff
--- a/diff_drawer.go
+++ b/diff_drawer.go
@@ -289,6 +289,7 @@ func (a *app) diffPanelBody(_ *ui.Theme, s *client.Workspace) {
 	c := ui.Current()
 	sid := s.ID
 	a.loadDiff(sid)
+	a.checkReviewSupport(sid)
 	ws := func() *client.Workspace { a.observe(); return a.findWorkspace(sid) }
 	ui.Watch(func() bool {
 		cur := ws()
@@ -301,6 +302,28 @@ func (a *app) diffPanelBody(_ *ui.Theme, s *client.Workspace) {
 		}
 	})
 
+	// 每出一轮意见就重新采集：行号说的是审查方看到的代码。
+	ui.Watch(func() string {
+		a.observe()
+		if l := a.reviewLoop(sid); l != nil && len(l.Rounds) > 0 {
+			return fmt.Sprintf("%s/%d", l.ID, len(l.Rounds))
+		}
+		return ""
+	}, func(round, _ string) {
+		if round == "" || a.reviewDiffSeen[sid] == round {
+			return
+		}
+		if a.reviewDiffSeen == nil {
+			a.reviewDiffSeen = map[string]string{}
+		}
+		a.reviewDiffSeen[sid] = round
+		if a.diffMap[sid] != nil && a.cli != nil {
+			a.invalidateDiff(sid)
+			a.loadDiff(sid)
+			a.publish()
+		}
+	})
+
 	diff := ui.NewMemo(func() *client.Diff { a.observe(); return a.diffMap[sid] })
 	ready := func() bool { d := diff.Get(); return d != nil && len(d.Files) > 0 }
 	query := binding(a, &a.diffFileFilter)
@@ -359,6 +382,7 @@ func (a *app) diffPanelBody(_ *ui.Theme, s *client.Workspace) {
 
 	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Background(style.Palette.Surface)).Children(func() {
 		a.diffHeader(ws, diff, file)
+		a.reviewStrip(sid)
 		ui.Show(loading, func() {
 			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
 				ui.ProgressBar(-1).Style(style.Width(160))
@@ -405,7 +429,11 @@ func (a *app) diffPanelBody(_ *ui.Theme, s *client.Workspace) {
 					a.diffFallbackView(key.path, key.fallback)
 				}
 			})
-			ui.Show(func() bool { a.observe(); return len(a.savedComments(sid)) > 0 }, func() { a.sendBackBar(sid) })
+			ui.Show(func() bool {
+				a.observe()
+				l := a.reviewLoop(sid)
+				return len(a.savedComments(sid)) > 0 && (l == nil || l.Phase != client.LoopConfirm) // 等确认时批注和意见一起发
+			}, func() { a.sendBackBar(sid) })
 			a.diffGitActionBar(sid)
 		})
 		ui.Show(func() bool { cur := ws(); return cur != nil && cur.Kind == "worktree" }, func() { a.reviewFooter(sid) })
@@ -597,6 +625,16 @@ func (a *app) mountDiffEditor(sid, path string, pd *parsedFileDiff, syncPosition
 		st.Font, st.Theme, st.Wrap, st.LineHeight = opt.font, opt.theme, opt.wrap, 1.5
 		st.Refresh()
 	})
+	ui.Watch(func() diffJump { a.observe(); return a.diffJump }, func(to, _ diffJump) {
+		if to.sid != sid || to.path != path {
+			return
+		}
+		a.diffJump = diffJump{}
+		c.After(0, func() { // 刚切过来的文件要等排好版才知道行在哪
+			st.SetScrollY(max(0, st.LineTop(editor.DiffNew, to.line)-60))
+			syncPosition()
+		})
+	})
 	ui.Row().Style(style.Grow(1), style.Width(style.Fill)).Children(func() {
 		// beta.9 builds different pane nodes for unified and split layouts.
 		ui.DynamicOn(func() bool { a.observe(); return a.diffLayout == 1 }, func(split bool) {
@@ -649,6 +687,7 @@ func (a *app) diffGitActionBar(sid string) {
 			Key("diff-commit-msg").Style(style.Grow(1))
 		ui.Button(a.localeText("提交")).Key("diff-commit-btn").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
 			Disabled(func() bool { a.observe(); return strings.TrimSpace(msg.Get()) == "" || a.sshGitBusy[sid] }).Tooltip("git add -A && git commit").OnClick(commit)
+		a.reviewStartButton(sid)
 		ui.Show(func() bool { return pr.Get().URL != "" }, func() {
 			open := func(url string) {
 				if !a.skipDial && url != "" {
@@ -730,6 +769,8 @@ func (a *app) wireDiffAnnotations(sid, file string, pd *parsedFileDiff) {
 		if id, ok := ann.Key.(string); ok {
 			if cm := a.findComment(sid, id); cm != nil {
 				a.diffAnnotation(sid, cm)
+			} else if a.findNote(sid, id) != nil {
+				a.reviewAnnotation(sid, id)
 			}
 		}
 	}
@@ -746,6 +787,11 @@ func (a *app) wireDiffAnnotations(sid, file string, pd *parsedFileDiff) {
 			}
 			annotations = append(annotations, editor.DiffAnnotation{Side: cm.Side, Line: cm.BufLine, Height: height, Key: cm.ID})
 		}
+		for _, note := range a.inlineNotes(sid, file) {
+			if line := pd.bufLine(note.Line); line >= 0 {
+				annotations = append(annotations, editor.DiffAnnotation{Side: editor.DiffNew, Line: line, Height: noteHeight(note.Body), Key: note.key})
+			}
+		}
 		return annotations
 	}, func(annotations, _ []editor.DiffAnnotation) {
 		st.Annotations = annotations
```

- [ ] **Step 5: 接进主窗口、命令面板、布局和会话快照**

修改 `main.go`：

```diff
--- a/main.go
+++ b/main.go
@@ -235,6 +235,16 @@ type app struct {
 	daemonNeedsRestart  bool
 	daemonUpgradeFailed bool
 
+	// 审查循环，见 review_loop_ui.go
+	reviewDialog      reviewDialog
+	reviewPrefs       reviewPrefs
+	reviewUnsupported bool                    // daemon 太旧，没有审查接口
+	reviewBusy        map[string]bool         // 工作区 → 正在等 daemon 回答「继续」「停止」
+	reviewRound       map[string]int          // 审查 → 往回翻到了第几轮，没有就是最近一轮
+	reviewNotes       map[string]*reviewNotes // 工作区和轮次 → 意见
+	reviewDiffSeen    map[string]string       // 工作区 → 现在的 Diff 是哪一轮结果出来后取的
+	diffJump          diffJump
+
 	// 脏 Worktree 归档警告弹窗
 	archive          archiveDialog
 	devDialog        devDialog
@@ -510,6 +520,7 @@ func (a *app) removeWorkspaceLocal(sid string) {
 	a.closeWorkspacePanelTabs(sid)
 	delete(a.workspaceUIs, sid)
 	delete(a.comments, sid)
+	a.forgetReview(sid)
 	delete(a.diffCwd, sid)
 	delete(a.prMap, sid)
 	delete(a.detectedMRs, sid)
@@ -1524,6 +1535,7 @@ func (a *app) view() {
 	a.daemonUpgradeDialog()
 	a.archiveModal()
 	a.devServerModal()
+	a.reviewModal()
 	a.dirtyArchiveAlert()
 	a.sshHooksAlert()
 	a.sshPortsModal()
@@ -2246,6 +2258,14 @@ func (a *app) renderWorkspaceCard(t *ui.Theme, s *client.Workspace, tab workspac
 				}
 			})
 
+			if badge := reviewBadge(s.ReviewLoop); badge != "" {
+				col := subCol
+				if reviewWaitsForUser(s.ReviewLoop) {
+					col = style.Hex(pal.Warn)
+				}
+				ui.Text(badge).Style(style.FontSize(11), style.TextColor(col), style.SingleLine(true))
+			}
+
 			// 进度条（OSC 7501 working / blocked 上报 progress 时展示）
 
 			if s.StatusProgress != nil && (s.AgentState == "working" || s.AgentState == "blocked") {
```

修改 `palette_and_notify.go`：

```diff
--- a/palette_and_notify.go
+++ b/palette_and_notify.go
@@ -145,6 +145,11 @@ func (a *app) paletteItems(query string) []paletteItem {
 				}
 			},
 		},
+		{
+			id: "cmd-review-loop", kind: "command",
+			title: tr("让 Agent 审"), subtitle: tr("让另一个 Agent 审这些改动，意见自动发回给作者"), shortcut: "",
+			run: func() { a.openReviewDialog(a.selID) },
+		},
 		{
 			id: "cmd-web-preview", kind: "command",
 			title: tr("新建 Web 预览标签页"), subtitle: tr("自动分屏新建内嵌 WebView 预览本地端口或网页"), shortcut: "",
```

修改 `layout_state.go`：

```diff
--- a/layout_state.go
+++ b/layout_state.go
@@ -177,6 +177,7 @@ type persistedLayout struct {
 	SavedSessions   []persistedSessionWorkspace     `json:"saved_sessions,omitempty"`
 	SSHRecentHosts  []string                        `json:"ssh_recent_hosts,omitempty"`
 	SSHNoKeep       bool                            `json:"ssh_no_keep,omitempty"`
+	Review          reviewPrefs                     `json:"review,omitzero"`
 }
 
 func readLastWorkspaceDir(layoutPath string) string {
@@ -301,6 +302,7 @@ func (a *app) snapshotLayout() persistedLayout {
 		DisabledAgents:  a.sortedDisabledAgents(),
 		SSHRecentHosts:  slices.Clone(a.sshRecentHosts),
 		SSHNoKeep:       a.sshNoKeep,
+		Review:          a.reviewPrefs,
 	}
 	if len(out.WorkspaceOrder) == 0 && len(a.workspaces) > 0 {
 		out.WorkspaceOrder = workspaceIDs(a.workspaces)
@@ -401,6 +403,7 @@ func (a *app) loadLayoutState() {
 	}
 	a.sshRecentHosts = slices.Clone(st.SSHRecentHosts)
 	a.sshNoKeep = st.SSHNoKeep
+	a.reviewPrefs = st.Review
 	if st.DiffTreeView != nil {
 		a.diffTreeView = *st.DiffTreeView
 	}
```

修改 `session_restore.go`：

```diff
--- a/session_restore.go
+++ b/session_restore.go
@@ -81,6 +81,9 @@ func (a *app) captureSessionSnapshots() []persistedSessionWorkspace {
 			ResumeAgent:    s.ResumeAgent,
 		}
 		for _, tm := range s.Terminals {
+			if l := s.ReviewLoop; l != nil && l.ReviewerTID == tm.ID {
+				continue // 审查方只能由审查循环带着只读参数打开，不能当普通会话恢复
+			}
 			sid := tm.AgentSessionID
 			rAg := tm.ResumeAgent
 			if tm.ID == "agent" && sid == "" {
```

- [ ] **Step 6: 补英文**

修改 `i18n_en.go`：

```diff
--- a/i18n_en.go
+++ b/i18n_en.go
@@ -751,4 +751,49 @@ var enMessages = map[string]string{
 	"在浏览器打开":                "Open in browser",
 	"在系统默认浏览器中打开当前页面":       "Open this page in the system default browser",
 	"重新加载":                  "Reload",
+
+	// ── 审查循环 ──
+	"让 Agent 审": "Agent review",
+	"让另一个 Agent 审这些改动，意见自动发回给作者": "Have another agent review these changes and send its findings back to the author",
+	"开始审查失败":       "Couldn't start the review",
+	"谁来审":          "Reviewer",
+	"最多几轮":         "Rounds at most",
+	"重点看什么（可不填）":   "What to focus on (optional)",
+	"比如：并发时会不会丢数据": "For example: can it lose data under concurrency",
+	"每轮意见先给我看，我点了再发给作者": "Show me each round's findings before they go to the author",
+	"审查方在右边分屏里打开，只能读代码，不能改，也跑不了测试。必须改的意见发给 %s，改完再审，直到没有必须改的。": "The reviewer opens in a split on the right. It can only read code: it can't change anything or run tests. Must-fix findings go to %s, then the changes are reviewed again until none are left.",
+	"正在准备…":              "Preparing…",
+	"开始审查":               "Start review",
+	"第 %d/%d 轮 · %s 正在审": "Round %d/%d · %s is reviewing",
+	"第 %d/%d 轮 · %s 正在改": "Round %d/%d · %s is making changes",
+	"审查已暂停：%s":           "Review paused: %s",
+	"审查已停止":              "Review stopped",
+	"审查已停止：%s":           "Review stopped: %s",
+	"审查 %d/%d":           "Review %d/%d",
+	"意见等你看":              "findings to check",
+	"已暂停":                "paused",
+	"发给作者":               "Send to author",
+	"只发必须改的。你在 Diff 里写的批注会一起发": "Only must-fix findings are sent, along with the comments you wrote in the diff",
+	"继续":     "Continue",
+	"继续审查失败": "Couldn't continue the review",
+	"停止":     "Stop",
+	"不再往下走。正在干活的 Agent 不会被打断": "Goes no further. An agent that is working is not interrupted",
+	"停止审查失败":              "Couldn't stop the review",
+	"收起审查结果":              "Hide the review result",
+	"有一条意见还没改完":           "A finding is still being edited",
+	"发给作者失败":              "Couldn't send to the author",
+	"（说的是改动前的第 %d 行：%s）":  "(about line %d before the change: %s)",
+	"必须改":                 "Must fix",
+	"建议":                  "Suggestion",
+	"改成建议，不发给作者":          "Make it a suggestion, not sent to the author",
+	"改成必须改，发给作者":          "Make it a must-fix, sent to the author",
+	"第 %d 轮":              "Round %d",
+	"这一轮没有意见":             "No findings in this round",
+	"整体":                  "Overall",
+	"在 Diff 里看":           "Show in the diff",
+	"不在这次改动里":             "Not part of these changes",
+	"改这条意见":               "Edit this finding",
+	"%s · 第 %d 轮":         "%s · round %d",
+	"没有选中工作区":             "No workspace selected",
+	"SSH 工作区还不能让 Agent 审": "Agent review doesn't work for SSH workspaces yet",
 }
```

- [ ] **Step 7: 运行，确认通过**

```bash
go test . -count=1 -run '^(TestReviewDialogStartsAndRemembersChoices|TestReviewButtonSaysWhyItCannotStart|TestReviewButtonHiddenOnOldDaemon|TestReviewNotesShowInListAndDiff|TestReviewNotesEditedBeforeSending|TestReviewPauseContinueAndStop|TestSessionSnapshotSkipsReviewer)$'
go vet ./... && go test ./daemontext -count=1
"$(go env GOROOT)/bin/gofmt" -l $(git ls-files -m -o --exclude-standard '*.go')
```

应看到：各个包都是 `ok`，`go vet` 和 `gofmt` 没有输出。

- [ ] **Step 8: 提交**

```bash
git add diff_drawer.go i18n_en.go layout_state.go main.go palette_and_notify.go review_loop_ui.go review_loop_ui_test.go session_restore.go
git commit -F - <<'MSG'
feat(gui): start, watch and steer agent reviews from the Diff panel

The button sits at the bottom of the Diff panel, progress and findings at its
top, and the latest findings also under the lines they are about. Findings can
be edited before they go out when the user asked to see them first.
MSG
```

### Task 10: README 和更新日志

**Files:**
- Modify: `CHANGELOG.md`, `README.md`

**Interfaces:**
- Consumes: Task 8、Task 9 的命令、接口和按钮名字。
- Produces: 无代码。

- [ ] **Step 1: 改文档**

修改 `README.md`：

````diff
--- a/README.md
+++ b/README.md
@@ -55,6 +55,7 @@ A native macOS terminal for running Claude Code, Codex and other CLI coding agen
 - **Agent 干活时电脑不会闲置睡眠**：屏幕照常关，干完再睡。合上盖子还是会睡。
 - **代码在开发机上也行**：用 SSH 连过去，直接在远端开 Agent、派任务。合上电脑或断网，远端的任务接着跑，回来自动接上。
 - **认得 17 种 CLI Agent**：Claude Code、Codex、Gemini CLI、OpenCode 等，自动找出本机装了哪些。
+- **让另一个 Agent 审**：一个写，一个审，必须改的意见自动发回给作者，改完再审，直到通过。
 - **Agent 也能指挥它**：用命令行或 MCP 开窗格、跑命令、读输出，把活派给另一个 Agent。
 - **重启电脑也能接上**：目录、分屏和对话都记着，一键恢复。
 - **原生应用，不是 Electron**：内存只占数十 MB，内置 600 多套终端配色。
@@ -113,6 +114,7 @@ go run ./cmd/hivettyctl workspaces list             # CLI 查看所有工作区
 - **一键启动开发服务器**：标题栏的 `▶` 运行这个仓库的启动命令，好了以后自动打开网页预览，再点一下停止；右键可以重启、换一条命令或修改命令。
 - **统一分屏 Panel Tab 架构**：终端、Diff 评审、多实例内置 WebView 预览与文件 / Markdown 查看统一纳入递归分屏树的原生标签体系，支持跨窗格拖拽重组、`⌘D` / `⇧⌘D` 任意分屏、`⌘W` 独立关闭与布局持久化。打开 Diff、WebView 或文件预览时自动向右拆出对照分屏（或复用到非主 Agent 的旁侧窗格），关闭右侧全部 Tab 后自动合拢回单屏。
 - **Diff 评审闭环与 Git / PR 集成**：`⇧⌘G` 打开 Diff 面板，提供树形文件筛选、统一 / 并排对比、交互式 Minimap 与改动块跳转；支持单 Hunk 真实还原（`git apply -R`）、行内批注一键回流终端（Send Back）、就地 Commit、调用 `gh pr create` 一键提 PR，以及合并回基线分支与归档清理。
+- **让 Agent 审（审查循环）**：在 Diff 面板底部点「让 Agent 审」，选 Claude Code 或 Codex 当审查方、最多几轮（1 到 5）。审查方在右侧分屏打开，只能读代码；必须改的意见发回给作者，同时显示在 Diff 对应的行上，作者改完再审，直到没有必须改的、满了轮数，或两边意见不一致需要你来定。可以勾选「每轮意见先给我看」，改过再发。关掉窗口照样进行，停下来时通知一次。审查通过不等于评审通过，合并前仍要你点「✔ 通过」。审查方不能跑测试；用 Codex 当审查方时，它自己配置的 MCP 工具会被关掉，但内置的「新建对话」工具关不掉，只能在提示词里要求它不用。暂不支持 SSH 工作区。
 - **终端 MR / PR 智能链接清洗与便捷直达**：在流式终端输出进入终端网格前实时清洗误吞中文标点或反引号的 OSC 8 超链接，按住 `⌘` 悬停时在底部自动浮出真实目标预览胶囊；同时自动识别 GitLab / GitHub / Gitee / Bitbucket 的 MR 与 PR 链接，在终端顶栏、侧栏卡片与 Diff 底栏常驻可点击与右键打开 / 复制 / 内置 WebView 预览入口。
 - **持久化 Daemon、无损重连与 Session Restore**：终端 PTY 由 `hivettyd` 托管，服务端通过无头 `libghostty-vt`（[engine/vtscreen](engine/vtscreen)）维护完整虚拟屏状态；GUI 重启后无损重连不花屏、不丢会话。同时持久化工作区目录、分屏拓扑与 Agent Session ID，整机或 daemon 重启后可通过 `--resume` 一键续接对话。
 - **主流 CLI Coding Agent 自动扫描与零配置 Hooks**：自动扫描本机已安装的 17+ 主流 CLI Coding Agent（Claude Code / Codex / Gemini CLI / OpenCode 等），支持按需开关接入、在终端中一键安装，以及在「设置 → Agent 接入」检查更新。识别到安装渠道时可在终端升级。`hivettyd` 启动时在用户缓存目录生成无侵入 PATH Shims 与 Hooks，原生支持 **OSC 7501 状态协议**（进度条、`blocked` 分类、子任务状态），配合桌面通知与 `⇧⌘U` 一键跳往待处理工作区。
@@ -151,6 +153,8 @@ hivetty capture --lines 80                          # 读取终端尾部输出
 hivetty send "请继续执行\n"                         # 向指定终端注入输入
 hivetty send -when-ready -submit "跑一下测试"       # 目标在等人确认时，等它处理完再发
 hivetty wait -state done,blocked -timeout 120s      # 阻塞等待 Agent 状态变更
+hivetty review start -by codex -rounds 3 -wait      # 让 Codex 审当前工作区的改动，等到结束（通过时退出码为 0）
+hivetty review status                               # 审到第几轮、有哪些意见（另有 continue / stop）
 hivetty mcp                                         # 启动 Stdio MCP Server
 ```
 
@@ -280,6 +284,7 @@ Hivetty 在 Mac 上运行时，可以用手机浏览器给 Agent 派任务、看
 | GET | `/api/v1/workspaces/{wid}/diff` | 采集 worktree Diff |
 | POST | `/api/v1/workspaces/{wid}/diff/revert-hunk` | 单 Hunk 真实还原 |
 | POST | `/api/v1/workspaces/{wid}/review` · `/send-back` | 提交评审结论 / 行内批注回传并推进 Epoch |
+| GET / POST / DELETE | `/api/v1/workspaces/{wid}/review-loop` | 查询 / 开始 / 停止审查循环（POST `/continue` 继续或把意见发给作者） |
 | POST | `/api/v1/workspaces/{wid}/git/commit` · `/merge` | 就地提交改动 / 合并分支回基线分支 |
 | GET / POST | `/api/v1/workspaces/{wid}/git/pr` | 查询或创建 GitHub Pull Request |
 | POST | `/api/v1/state/save` | 立即持久化会话快照 |
@@ -303,6 +308,7 @@ hivetty/
 ├── terminal_links.go          流式 OSC 8 链接清洗、⌘+Hover 目标预览胶囊与 MR / PR 自动识别
 ├── diff_drawer.go             Diff 评审面板：文件树筛选、对比视图、Minimap 与批注回流
 ├── diff_actions_ui.go         Diff 底栏操作：单 Hunk 还原、Commit、创建 PR 与合并归档
+├── review_loop_ui.go          审查循环：开始弹窗、Diff 顶部的状态条与行内意见
 ├── web_preview.go             多实例内置 WebView 预览 Panel Tab 与地址栏控制
 ├── file_preview.go            文件源码与 Markdown 双模查看 Panel Tab
 ├── new_workspace_modal.go     新建 Worktree / Agent 工作区弹窗（⇧⌘N）
@@ -329,7 +335,7 @@ hivetty/
 │   ├── brand.md               品牌规范与视觉规则（可视预览 docs/brand.html）
 │   └── RELEASING.md           macOS 签名、公证与自动更新发版说明
 ├── client/                    daemon Go 客户端
-├── ctl/                       控制面 CLI 命令（ls / split / run / capture / send / wait）
+├── ctl/                       控制面 CLI 命令（ls / split / run / capture / send / wait / review）
 ├── mcp/                       JSON-RPC 2.0 Stdio MCP Server
 ├── server/                    daemon HTTP + WebSocket + SSE 路由处理器
 ├── remote/                    远程访问网关：设备配对、消息协议、中继连接与端到端加密、本机管理接口与内嵌手机网页（web/）
````

修改 `CHANGELOG.md`：

```diff
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -4,6 +4,10 @@ All notable changes to Hivetty will be documented in this file.
 
 ## [Unreleased]
 
+### Added
+
+- **让另一个 Agent 审代码**：在 Diff 面板底部点「让 Agent 审」，Claude Code 和 Codex 可以互相审，也可以自己另开一个会话审。审查方只能读代码；必须改的意见自动发回给作者，也显示在 Diff 对应的行上，改完再审，直到没有必须改的问题。最多几轮、要不要每轮先给你看，都可以选。命令行用 `hivetty review start`。
+
 ### Changed
 
 - **开着多个工作区时，后台更省 CPU**：为了认出终端里跑着哪个 Agent、哪条命令，以前每个工作区每隔几秒各扫描一遍全机进程，现在一起刷新的工作区共用一次扫描的结果。
```

- [ ] **Step 2: 提交**

```bash
git add CHANGELOG.md README.md
git commit -F - <<'MSG'
docs: describe the review loop
MSG
```

### Task 11: 全量检查和真实互审

假 Agent 测不出所有问题。写原型时真跑了一遍，就发现了两处：Claude Code 自己上报的名字是 `claude-code`；Codex 有新版本时会停下来问要不要更新。

**Files:** 不改代码。脚本和二进制放在仓库外的临时目录。

**Interfaces:**
- Consumes: 前面全部任务。
- Produces: 可以合并的分支。

- [ ] **Step 1: 全量测试和检查**

同时开三个终端（或三个并行的命令）跑：

```bash
scripts/test-engine.sh
```

```bash
go test -count=1 -timeout=10m $(go list ./... | grep -v '/engine$')
```

```bash
go vet ./... && go tool mygo vet . && "$(go env GOROOT)/bin/gofmt" -l $(git ls-files '*.go')
```

应看到：测试全部 `ok`，最后一条没有输出。`scripts/test-engine.sh` 里只有上面说的两个 SIGINT 测试失败时，在前台单独重跑确认：

```bash
go test ./engine -count=1 -run '^(TestSetupInterruptStopsBeforeAgent|TestControlPlaneOutputInputWaitAndEvents)$'
```

- [ ] **Step 2: 竞态检查**

```bash
go test -race ./engine -count=1 -timeout=10m -run 'Review|Turn|Hook'
```

应看到：`ok`，没有 `DATA RACE`。

- [ ] **Step 3: 看一眼界面**

```bash
shots=$(mktemp -d) && HIVETTY_UI_SHOTS="$shots" go test . -count=1 -run Review && open "$shots"
```

应看到六张截图：`review-dialog`、`review-confirm`、`review-fixing`、`review-jump`、`review-passed`、`review-paused`。确认文字没有被截断，意见挂在正确的行下面。

- [ ] **Step 4: 准备真实互审**

**先告诉用户**：这一步会用他的 Claude Code 和 Codex 账号各跑几轮对话，两边的历史里会多出几条会话。

`HOME` 是临时的，daemon 不会碰用户正在用的那份 hooks；只有 Agent 自己用真的 `HOME`，因为要登录信息。仓库目录要在 Claude Code 信任过的目录下面，否则它会停下来问；端口不要用 18080。

建一个临时目录，把下面的脚本存成 `e2e.sh`，再编译两个二进制：

```bash
#!/bin/bash
# 真的 Claude Code 和 Codex 互审一次。用法: e2e.sh <作者> <审查方> <端口> <仓库目录>
# 同目录下要有 hivettyd、hivetty 两个二进制。HOME 是临时的，只有 Agent 自己用真的 HOME（要登录信息）。
set -u
[ -x "${CODEX_BIN:-}" ] || { echo "先把 CODEX_BIN 设成真正的 codex"; exit 2; }
here=$(cd "$(dirname "$0")" && pwd -P); author=$1; reviewer=$2; port=$3; repo=$4
home=$here/home-$author; bin=$here/bin-$author
rm -rf "$home/Library/Application Support" "$home/Library/Caches/hivetty"; mkdir -p "$home" "$bin"
[ -e "$repo" ] && { echo "$repo 已经存在，换一个目录"; exit 2; }
mkdir -p "$repo"
cat > "$bin/claude" <<SH
#!/bin/sh
export HOME=$HOME
exec ${CLAUDE_BIN:-$HOME/.local/bin/claude} --effort low "\$@"
SH
cat > "$bin/codex" <<SH
#!/bin/sh
export HOME=$HOME
export PATH="\$PATH:$(dirname "$CODEX_BIN")"
exec $CODEX_BIN -c check_for_update_on_startup=false -c model_reasoning_effort=low -c 'projects={"$repo"={trust_level="trusted"}}' "\$@"
SH
chmod +x "$bin/claude" "$bin/codex"
cd "$repo" && git init -qb main && printf 'module calc\n\ngo 1.24\n' > go.mod && git add -A &&
  git -c user.name=t -c user.email=t@example.com commit -qm init
cat > calc.go <<'GO'
package calc

// Average 返回平均数，向下取整。空切片返回 0。
func Average(xs []int) int {
	sum := 0
	for _, x := range xs {
		sum += x
	}
	return sum / len(xs)
}
GO
clean=(env -i HOME="$home" USER="$USER" SHELL=/bin/bash TERM=xterm-256color LANG=zh_CN.UTF-8 TMPDIR="${TMPDIR:-/tmp}"
  PATH="$bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
"${clean[@]}" "$here/hivettyd" -port "$port" -repo "$repo" -no-restore > "$here/daemon-$author.log" 2>&1 &
pid=$!
trap 'kill $pid; wait $pid 2>/dev/null' EXIT
api=http://127.0.0.1:$port/api/v1
for _ in $(seq 200); do curl -fs "http://127.0.0.1:$port/healthz" > /dev/null && break; sleep 0.2; done
field() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
wid=$(curl -s "$api/workspaces" -d "{\"name\":\"e2e\",\"agent\":\"$author\",\"kind\":\"local\",\"dir\":\"$repo\"}" | field 'd["id"]')
hv() { "${clean[@]}" "$here/hivetty" "$@"; }
for _ in $(seq 40); do sleep 1; out=$(hv review start -addr "127.0.0.1:$port" -by "$reviewer" -rounds 2 "$wid" 2>&1) && break; done
echo "$out"; last=""
for _ in $(seq 420); do
  now=$(curl -s "$api/workspaces/$wid/review-loop" | field '(lambda l: " ".join(map(str,[l["phase"],l["round"],l.get("result",""),l.get("detail","")])))(d["loop"] or {"phase":"none","round":0})')
  [ "$now" != "$last" ] && echo "$(date +%T) $now" && last=$now
  case "$now" in done*|paused*|none*) break ;; esac
  sleep 1
done
hv review status -addr "127.0.0.1:$port" "$wid"
echo '--- calc.go'; cat calc.go; git status --short
curl -s "$api/workspaces/$wid" | field '"未读 %s，通知 %s，评审状态 %s" % (d.get("unread_count"), d.get("last_notify"), d.get("review_state"))'
curl -s "$api/workspaces/$wid" | field '[(t["title"], t["agent_state"], t.get("detected_agent")) for t in d["terminals"]]'
```

```bash
work=$(mktemp -d)   # 把上面的脚本存到 $work/e2e.sh
go build -o "$work/hivettyd" ./cmd/hivettyd && go build -o "$work/hivetty" . && chmod +x "$work/e2e.sh"
```

- [ ] **Step 5: 两个方向各跑一次**

`CODEX_BIN` 要写真正的 Codex，不能是 Hivetty 的 shim（在 Hivetty 的终端里 `which codex` 找到的就是 shim）。下面的命令会跳过 shim，再找 nvm 装的；还找不到就手工填。`base` 换成一个信任过的目录。

```bash
export CODEX_BIN=$({ which -a codex | grep -v /hivetty/; ls -t "$HOME"/.nvm/versions/node/*/bin/codex; } 2>/dev/null | head -1); echo "$CODEX_BIN"
base=$HOME/Documents
"$work/e2e.sh" claude codex 18391 "$base/hivetty-e2e-1" > "$work/claude.log" 2>&1 &
"$work/e2e.sh" codex claude 18392 "$base/hivetty-e2e-2" > "$work/codex.log" 2>&1 &
wait; cat "$work/claude.log" "$work/codex.log"
```

每个方向要 1 到 3 分钟。应看到：

```text
reviewing 1
fixing 1
reviewing 2
done 2 passed 审查通过
```

并且 `calc.go` 对空切片返回 0；「未读 1」，通知标题是「审查」；评审状态仍是 `none`；作者的 `detected_agent` 是 `claude` 或 `codex`，不是 `claude-code`。

两轮后仍有必须改的问题（`done 2 unresolved`）也算走通，这取决于模型。停在 `paused` 时先看原因：Claude Code 的接口出错时，两分钟没动静就会暂停，这是设计好的，重跑一次。

- [ ] **Step 6: 清理**

```bash
lsof -iTCP:18391 -iTCP:18392 -sTCP:LISTEN   # 应该没有输出
rm -rf "$work" "$base/hivetty-e2e-1" "$base/hivetty-e2e-2"
git status --short                           # 应该没有输出
```

推送、合并和发版不在这份计划里，等用户说了再做。
