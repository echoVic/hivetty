# 远程控制台（手机 Web）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让用户在手机浏览器里给 Hivetty 中的 agent 派任务、看状态和最新回复、看 diff 并通过或打回。

**Architecture:** daemon 进程内新增 `remote` 包：一个独立监听端口的网关，提供内嵌手机网页、一次性配对接口和一条 WebSocket。协议层只依赖 `Conn`（收发 JSON）与 `Backend`（对 daemon 的全部依赖）两个接口，直连时由 WebSocket 与 `engine.WorkspaceManager` 适配实现。GUI 通过本机回环上的管理接口开关远程访问、生成配对二维码、吊销设备。

**Tech Stack:** Go 1.27、`github.com/coder/websocket`（已有）、`rsc.io/qr`（新增，仅 GUI 用）、MyGo v0.10.0 `ui` 包、原生 HTML/CSS/JS（`go:embed`，无构建步骤）。

**Spec:** `docs/superpowers/specs/2026-11-30-remote-console-design.md`

## Global Constraints

- 分支：`feat/remote-console`。每个任务结束提交一次，不推送。
- 只允许新增一个依赖：`rsc.io/qr`。
- 代码注释、测试失败信息、界面文案一律中文，与仓库现有风格一致。
- 测试命令：`go test -count=1 ./...`；提交前还要过 `go vet ./...` 与 `go tool mygo vet .`，并对改动过的 Go 文件运行 `gofmt -w`。
- **测试与手动验证绝不能连接、重启或杀掉开发机上正在运行的 Hivetty GUI 与 daemon（`127.0.0.1:18080`）。** 手动验证一律另起 `-port 18181` 的独立 daemon。
- 测试里绝不监听 `18090`（远程网关默认端口）；一律用 `127.0.0.1` 加随机空闲端口。
- 从 agent shell 启动任何 Hivetty 进程都要用 `env -i HOME="$HOME" USER="$USER" PATH="$PATH" …`，避免把 agent 会话的环境变量带进去。
- 协议常量（来自设计文档，逐字使用）：协议版本 `1`；握手超时 5 秒；入站消息上限 64 KB；每连接每秒最多 20 个请求；发送队列上限 256 条；配对码 128 位、5 分钟过期、失败 5 次作废；`POST /pair` 每 IP 每分钟 5 次；握手每 IP 连续失败 10 次后拒绝 1 分钟；单文件 diff 上限 200 KB；屏幕文字取最后 200 行；回复全文上限 32 KB；权限参数摘要上限 2 KB；绑定失败每 10 秒重试；默认端口 `18090`。
- 错误码（逐字使用）：`unauthorized`、`version_unsupported`、`unknown_method`、`bad_params`、`not_found`、`terminal_exited`、`stale`、`rate_limited`、`too_large`、`internal`。
- 网页里所有来自 daemon 的文本只能用 `textContent` 或文本节点写入，`app.js` 中不得出现 `innerHTML`。

## File Structure

| 文件 | 职责 |
|---|---|
| `engine/pty/pty.go`（改） | `ScreenEmulator` 增加 `Text()`；`Session.ScreenText()` |
| `engine/vtscreen/vtscreen.go`（改） | `vtScreen.Text()` |
| `engine/control.go`（改） | `WorkspaceManager.ScreenText`、`SendPermissionKeys`、`ErrPermissionStale` |
| `engine/hooks.go`（改） | `HookEvent` 新字段；hooks 解析保留回复全文与权限信息 |
| `engine/workspace.go`（改） | `PermissionRequest`；工作区内存态；`Workspace.AgentReply()` |
| `remote/config.go` | `Config`、`Store` 的读写与密钥 |
| `remote/devices.go` | 配对码、设备 token、吊销 |
| `remote/protocol.go` | `Conn`、握手、请求分发循环、错误码 |
| `remote/handlers.go` | `Backend` 接口、DTO、每个协议方法 |
| `remote/engine_backend.go` | `Backend` 的 `engine.WorkspaceManager` 适配、权限按键表 |
| `remote/gateway.go` | HTTP 监听与重试、Host/Origin 校验、限速、WebSocket 适配、静态文件 |
| `remote/local_api.go` | 状态、配置校验、配对 URL、本机管理路由、本机地址枚举 |
| `remote/web/{index.html,app.js,app.css,manifest.webmanifest}` | 手机网页 |
| `server/workspaces.go`（改） | `NewStandaloneMux` 接受额外路由 |
| `daemon_bootstrap.go`、`cmd/hivettyd/main.go`（改） | 启动远程网关 |
| `client/remote.go` | GUI 用的管理接口客户端 |
| `remote_settings.go` | 设置弹窗「远程访问」分页 |
| `font.go`、`main.go`（改） | 分段控件加第三项；`app` 新字段 |

---

### Task 1: 屏幕文字接口

**Files:**
- Modify: `engine/pty/pty.go:32-39`（接口）与文件末尾（新方法）
- Modify: `engine/vtscreen/vtscreen.go:75` 附近
- Modify: `engine/control.go`（`Output` 之后）
- Test: `engine/pty/pty_test.go`、`engine/vtscreen/vtscreen_test.go`、`engine/control_test.go`

**Interfaces:**
- Consumes: 现有 `pty.Session`、`tailLinesText(text string, limit int) (string, int, bool)`、`stripANSI([]byte) string`（均在 `engine/control.go`、`engine/workspace.go`）。
- Produces:
  - `pty.ScreenEmulator` 新增方法 `Text() string`
  - `func (s *pty.Session) ScreenText() (text string, ok bool)`
  - `func (m *engine.WorkspaceManager) ScreenText(wid, tid string, lines int) (string, error)`

- [ ] **Step 1: 写失败的测试（pty 层）**

在 `engine/pty/pty_test.go` 的 `mockScreen` 方法旁加：

```go
func (m *mockScreen) Text() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.String()
}
```

在文件末尾加：

```go
func TestScreenTextUsesEmulatorAndReportsMissing(t *testing.T) {
	plain, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "sleep 5"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer plain.Close()
	if _, ok := plain.ScreenText(); ok {
		t.Fatal("未注册屏幕仿真器时 ScreenText 应返回 ok=false")
	}

	SetScreenFactory(func(cols, rows int) (ScreenEmulator, error) {
		return &mockScreen{cols: cols, rows: rows}, nil
	})
	defer SetScreenFactory(nil)

	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "printf screen-text-1; sleep 5"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if text, ok := s.ScreenText(); ok && strings.Contains(text, "screen-text-1") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	text, ok := s.ScreenText()
	t.Fatalf("ScreenText 应返回仿真器文字，实际 ok=%v text=%q", ok, text)
}
```

- [ ] **Step 2: 运行，确认编译失败**

Run: `go test -count=1 ./engine/pty/ -run TestScreenText`
Expected: FAIL，`s.ScreenText undefined`。

- [ ] **Step 3: 实现 pty 层**

`engine/pty/pty.go` 的接口改为：

```go
type ScreenEmulator interface {
	Write(p []byte)
	Resize(cols, rows int)
	Snapshot() []byte
	// Text 返回渲染后的屏幕与回滚区文字（不含控制序列）。
	Text() string
	ClearScreen() bool
	NewMirror() (ScreenMirror, error)
	Close() error
}
```

在 `Tail` 方法之后加：

```go
// ScreenText 返回无头屏幕仿真器渲染后的屏幕与回滚区文字；未加载仿真器时 ok=false。
func (s *Session) ScreenText() (text string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.screen == nil || s.screenClosed {
		return "", false
	}
	return s.screen.Text(), true
}
```

`engine/vtscreen/vtscreen.go` 在 `Snapshot` 那一行下面加：

```go
func (s *vtScreen) Text() string          { return s.term.Text() }
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 ./engine/pty/ -run TestScreenText`
Expected: PASS。

- [ ] **Step 5: 写 vtscreen 测试**

`engine/vtscreen/vtscreen_test.go` 末尾加：

```go
func TestVTScreenTextRendersCursorMovesAndAltScreen(t *testing.T) {
	if err := terminal.Load(); err != nil {
		t.Fatalf("terminal.Load: %v", err)
	}
	scr, err := New(40, 6)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer scr.Close()

	// 回车后覆写行首：渲染结果应是覆写后的文字，而不是两段拼接。
	scr.Write([]byte("abcdef\rXY\r\n"))
	text := scr.Text()
	if !strings.Contains(text, "XYcdef") || strings.Contains(text, "abcdef") {
		t.Fatalf("Text 应反映光标覆写后的屏幕，实际 %q", text)
	}
	if strings.Contains(text, "\x1b") {
		t.Fatalf("Text 不应包含控制序列: %q", text)
	}

	// 备用屏幕（全屏 TUI）里的内容也要能读到。
	scr.Write([]byte("\x1b[?1049h\x1b[2J\x1b[Halt-screen-text"))
	if got := scr.Text(); !strings.Contains(got, "alt-screen-text") {
		t.Fatalf("Text 应包含备用屏幕内容，实际 %q", got)
	}
}
```

Run: `go test -count=1 ./engine/vtscreen/ -run TestVTScreenText`
Expected: PASS。若「覆写」断言失败，打印出的 `text` 即 MyGo `Terminal.Text()` 的真实行为，按真实行为修正断言中的期望子串，不要改实现。

- [ ] **Step 6: 写失败的测试（engine 层）**

`engine/control_test.go` 末尾加：

```go
func TestScreenTextFallsBackToStrippedOutput(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t))
	ws, err := wm.Create(CreateWorkspaceRequest{Agent: "sh", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := wm.Input(ws.ID, "", InputRequest{Data: "printf '\\033[31mscreen-%s\\033[0m\\n' probe", Submit: true}); err != nil {
		t.Fatalf("Input: %v", err)
	}
	waitFor(t, 3*time.Second, "屏幕文字出现 screen-probe", func() bool {
		text, err := wm.ScreenText(ws.ID, "", 50)
		return err == nil && strings.Contains(text, "screen-probe")
	})
	text, _ := wm.ScreenText(ws.ID, "", 50)
	if strings.Contains(text, "\x1b") {
		t.Fatalf("回退路径应去掉 ANSI 序列: %q", text)
	}
	if strings.HasSuffix(text, "\n") {
		t.Fatalf("末尾空行应被裁掉: %q", text)
	}
	if _, err := wm.ScreenText("ws-nope", "", 50); err == nil {
		t.Fatal("未知工作区应返回错误")
	}
}
```

Run: `go test -count=1 ./engine/ -run TestScreenTextFallsBack`
Expected: FAIL，`wm.ScreenText undefined`。

- [ ] **Step 7: 实现 engine 层**

`engine/control.go` 的 `Output` 方法之后加：

```go
// ScreenText 返回终端渲染后的屏幕文字末尾 lines 行（默认 200，上限 2000）。
// 有无头屏幕仿真器时读渲染结果，全屏 TUI 也可读；否则回退为去 ANSI 的原始输出。
func (m *WorkspaceManager) ScreenText(wid, tid string, lines int) (string, error) {
	s, err := m.Get(wid)
	if err != nil {
		return "", err
	}
	term, err := s.Terminal(tid)
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 200
	} else if lines > 2000 {
		lines = 2000
	}
	text, ok := term.PTY.ScreenText()
	if !ok {
		text = stripANSI(term.PTY.Tail(65536))
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimRight(text, "\n \t")
	out, _, _ := tailLinesText(text, lines)
	return out, nil
}
```

- [ ] **Step 8: 运行全部相关测试**

Run: `go test -count=1 ./engine/... && go build ./...`
Expected: 全部 PASS，编译通过。

- [ ] **Step 9: 提交**

```bash
git add engine/pty/pty.go engine/pty/pty_test.go engine/vtscreen/vtscreen.go engine/vtscreen/vtscreen_test.go engine/control.go engine/control_test.go
git commit -m "feat(engine): expose rendered screen text for terminals"
```

---

### Task 2: hooks 保留回复全文与权限请求

**Files:**
- Modify: `engine/hooks.go:20-34`（`HookEvent`）、`ParseClaudeHookPayload`、`ParseCodexHookPayload`
- Modify: `engine/workspace.go`（`Workspace` 结构体、`ApplyHookEvent`、新增类型与访问器）
- Modify: `engine/control.go`（`SendPermissionKeys`）
- Test: `engine/hooks_test.go`、`engine/workspace_test.go`

**Interfaces:**
- Consumes: Task 1 的 `WorkspaceManager.ScreenText`（仅测试用）。
- Produces:
  - `engine.HookEvent` 新字段 `FullMessage`、`PermissionTool`、`PermissionInput`（均为 `string`）
  - `type engine.PermissionRequest struct { Seq uint64; Tool, Input string; At time.Time }`
  - `func (s *engine.Workspace) AgentReply() (lastMessage string, perm *PermissionRequest)`
  - `var engine.ErrPermissionStale error`
  - `func (m *engine.WorkspaceManager) SendPermissionKeys(wid string, seq uint64, keys []byte) error`

- [ ] **Step 1: 写失败的测试（解析）**

`engine/hooks_test.go` 末尾加（文件头 import 里补上 `"unicode/utf8"`，若已有 `strings` 则复用）：

```go
func TestHookPayloadKeepsFullMessageAndPermission(t *testing.T) {
	long := strings.Repeat("这是一段很长的回复。", 40)
	stop := ParseClaudeHookPayload("Stop", []byte(`{"hook_event_name":"Stop","last_assistant_message":"`+long+`"}`))
	if stop.FullMessage != long {
		t.Fatalf("Stop 应保留回复全文，实际长度 %d", len(stop.FullMessage))
	}
	if utf8.RuneCountInString(stop.Body) > 81 {
		t.Fatalf("桌面通知正文仍应截断到 80 个字符左右，实际 %d", utf8.RuneCountInString(stop.Body))
	}

	sub := ParseClaudeHookPayload("SubagentStop", []byte(`{"hook_event_name":"SubagentStop","last_assistant_message":"子任务回复"}`))
	if sub.FullMessage != "" {
		t.Fatalf("SubagentStop 不应覆盖主回复，实际 %q", sub.FullMessage)
	}

	perm := ParseClaudeHookPayload("PermissionRequest",
		[]byte(`{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"go test ./...","description":"跑测试"}}`))
	if perm.State != AgentStateBlocked || perm.PermissionTool != "Bash" || perm.PermissionInput != "go test ./..." {
		t.Fatalf("PermissionRequest 解析异常: %+v", perm)
	}

	edit := ParseClaudeHookPayload("PermissionRequest",
		[]byte(`{"hook_event_name":"PermissionRequest","tool_name":"Edit","tool_input":{"file_path":"/tmp/a.go","old_string":"x","new_string":"y"}}`))
	if edit.PermissionInput != "/tmp/a.go" {
		t.Fatalf("Edit 的摘要应为文件路径，实际 %q", edit.PermissionInput)
	}

	huge := ParseClaudeHookPayload("PermissionRequest",
		[]byte(`{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"`+strings.Repeat("a", 5000)+`"}}`))
	if len(huge.PermissionInput) > maxHookPermissionInput+len("…") {
		t.Fatalf("权限参数摘要应截断到 2 KB，实际 %d", len(huge.PermissionInput))
	}

	codex := ParseCodexHookPayload(`{"type":"agent-turn-complete","last-assistant-message":"`+long+`"}`, nil)
	if codex.FullMessage != long {
		t.Fatalf("Codex 回合结束应保留回复全文，实际长度 %d", len(codex.FullMessage))
	}
}
```

Run: `go test -count=1 ./engine/ -run TestHookPayloadKeeps`
Expected: FAIL，`stop.FullMessage undefined`。

- [ ] **Step 2: 实现解析**

`engine/hooks.go`：import 加 `"unicode/utf8"`。`HookEvent` 末尾加三个字段：

```go
	StatusText  *string `json:"status_text,omitempty"`
	// FullMessage 是 agent 回合结束时最后一条回复的全文（上限 32 KB），供远程控制台展示。
	FullMessage string `json:"full_message,omitempty"`
	// PermissionTool / PermissionInput 描述一次等待用户确认的权限请求。
	PermissionTool  string `json:"permission_tool,omitempty"`
	PermissionInput string `json:"permission_input,omitempty"`
}
```

在 `truncateOneLine` 之前加：

```go
const (
	maxHookFullMessage     = 32 << 10
	maxHookPermissionInput = 2 << 10
)

// capBytes 把字符串裁到最多 max 字节（不切断 UTF-8 字符），超出时追加省略号。
func capBytes(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + "…"
}

// summarizePermissionInput 从工具参数里取最能说明「要做什么」的一项：命令、文件路径等；都没有则给出紧凑 JSON。
func summarizePermissionInput(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return capBytes(string(raw), maxHookPermissionInput)
	}
	for _, key := range []string{"command", "file_path", "path", "url", "pattern", "query"} {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			return capBytes(v, maxHookPermissionInput)
		}
	}
	b, _ := json.Marshal(obj)
	return capBytes(string(b), maxHookPermissionInput)
}
```

`ParseClaudeHookPayload` 的 payload 结构体加一个字段：

```go
		ToolInput            json.RawMessage `json:"tool_input"`
```

`case "PermissionRequest":` 分支末尾（`ev.Title = "Claude"` 之后）加：

```go
		ev.PermissionTool = tool
		ev.PermissionInput = summarizePermissionInput(payload.ToolInput)
```

`case "Stop", "SubagentStop":` 分支末尾加：

```go
		if evName == "Stop" {
			ev.FullMessage = capBytes(payload.LastAssistantMessage, maxHookFullMessage)
		}
```

`ParseCodexHookPayload` 的 `case typ == "agent-turn-complete":` 分支末尾加：

```go
		ev.FullMessage = capBytes(lastMsg, maxHookFullMessage)
```

Run: `go test -count=1 ./engine/ -run 'TestHookPayloadKeeps|TestParseClaudeAndCodexHookPayloads'`
Expected: PASS。

- [ ] **Step 3: 写失败的测试（状态与按键）**

`engine/workspace_test.go` 末尾加（import 需要 `"errors"`）：

```go
func TestPermissionLifecycleAndStaleKeys(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t))
	ws, err := wm.Create(CreateWorkspaceRequest{Agent: "cat", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if msg, perm := ws.AgentReply(); msg != "" || perm != nil {
		t.Fatalf("初始不应有回复或权限请求: %q %+v", msg, perm)
	}

	apply := func(ev HookEvent) {
		t.Helper()
		ev.WorkspaceID = ws.ID
		if _, err := wm.ApplyHookEvent(ev); err != nil {
			t.Fatalf("ApplyHookEvent: %v", err)
		}
	}

	apply(HookEvent{State: AgentStateDone, FullMessage: "第一轮做完了"})
	if msg, _ := ws.AgentReply(); msg != "第一轮做完了" {
		t.Fatalf("应保存回复全文，实际 %q", msg)
	}

	apply(HookEvent{State: AgentStateBlocked, PermissionTool: "Bash", PermissionInput: "ls"})
	_, perm := ws.AgentReply()
	if perm == nil || perm.Seq != 1 || perm.Tool != "Bash" || perm.Input != "ls" {
		t.Fatalf("应记录第 1 次权限请求: %+v", perm)
	}

	// 同一次请求随后到达的「等待输入」通知不带工具名，不应清掉也不应递增序号。
	apply(HookEvent{State: AgentStateBlocked})
	if _, again := ws.AgentReply(); again == nil || again.Seq != 1 {
		t.Fatalf("不带工具名的 blocked 不应改变权限请求: %+v", again)
	}

	if err := wm.SendPermissionKeys(ws.ID, 99, []byte("STALEKEY\n")); !errors.Is(err, ErrPermissionStale) {
		t.Fatalf("序号不匹配应返回 ErrPermissionStale，实际 %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if text, _ := wm.ScreenText(ws.ID, "", 50); strings.Contains(text, "STALEKEY") {
		t.Fatalf("序号不匹配时终端不应收到任何字节: %q", text)
	}

	if err := wm.SendPermissionKeys(ws.ID, 1, []byte("OKKEY\n")); err != nil {
		t.Fatalf("序号匹配应发送成功: %v", err)
	}
	waitFor(t, 3*time.Second, "终端收到 OKKEY", func() bool {
		text, _ := wm.ScreenText(ws.ID, "", 50)
		return strings.Contains(text, "OKKEY")
	})
	if err := wm.SendPermissionKeys(ws.ID, 1, []byte("TWICE\n")); !errors.Is(err, ErrPermissionStale) {
		t.Fatalf("同一次请求只能应答一次，实际 %v", err)
	}

	apply(HookEvent{State: AgentStateBlocked, PermissionTool: "Edit", PermissionInput: "/tmp/a.go"})
	if _, p2 := ws.AgentReply(); p2 == nil || p2.Seq != 2 {
		t.Fatalf("新的权限请求序号应为 2: %+v", p2)
	}
	apply(HookEvent{State: AgentStateWorking})
	if _, p3 := ws.AgentReply(); p3 != nil {
		t.Fatalf("离开 blocked 后应清空权限请求: %+v", p3)
	}
	if err := wm.SendPermissionKeys(ws.ID, 2, []byte("LATE\n")); !errors.Is(err, ErrPermissionStale) {
		t.Fatalf("已清空的请求不能再应答，实际 %v", err)
	}
}
```

Run: `go test -count=1 ./engine/ -run TestPermissionLifecycle`
Expected: FAIL，`ws.AgentReply undefined`。

- [ ] **Step 4: 实现状态**

`engine/workspace.go`，在 `WorkspaceNotification` 类型之后加：

```go
// PermissionRequest 是主终端 agent 当前等待用户确认的一次权限请求。只在内存中保留，不写入状态文件。
type PermissionRequest struct {
	Seq   uint64    `json:"seq"`
	Tool  string    `json:"tool"`
	Input string    `json:"input,omitempty"`
	At    time.Time `json:"at"`
}
```

`Workspace` 结构体里 `lastNotify` 字段下面加：

```go
	lastAgentMessage string
	permission       *PermissionRequest
	permissionSeq    uint64
```

`ApplyHookEvent` 中，在 `if sid := strings.TrimSpace(ev.SessionID); sid != "" && target != nil {` 这一行**之前**（仍在 `s.mu` 锁内）加：

```go
	// 回复全文与权限请求只跟主终端的 agent 走。
	if target != nil && len(s.terminals) > 0 && target == s.terminals[0] {
		if ev.FullMessage != "" {
			s.lastAgentMessage = ev.FullMessage
		}
		switch {
		case ev.State == AgentStateBlocked && ev.PermissionTool != "":
			s.permissionSeq++
			s.permission = &PermissionRequest{Seq: s.permissionSeq, Tool: ev.PermissionTool, Input: ev.PermissionInput, At: now}
		case ev.State != "" && ev.State != AgentStateBlocked:
			s.permission = nil
		}
	}
```

在 `Terminals()` 方法之前加：

```go
// AgentReply 返回主终端 agent 最后一条回复的全文，以及当前待确认的权限请求（没有则为 nil）。
func (s *Workspace) AgentReply() (lastMessage string, perm *PermissionRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.permission != nil && s.hookState == AgentStateBlocked {
		p := *s.permission
		perm = &p
	}
	return s.lastAgentMessage, perm
}
```

`engine/control.go`：import 加 `"errors"`，文件末尾加：

```go
// ErrPermissionStale 表示要应答的权限请求已不是当前这一次（已被处理，或已换成新的请求）。
var ErrPermissionStale = errors.New("权限请求已变化")

// SendPermissionKeys 在确认 seq 仍是主终端当前待确认的权限请求后，把应答按键写入主终端。
// 核对与写入在同一把工作区锁内完成，避免屏幕已变化时按键落到别处；同一次请求只能应答一次。
func (m *WorkspaceManager) SendPermissionKeys(wid string, seq uint64, keys []byte) error {
	s, err := m.Get(wid)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.terminals) == 0 || s.permission == nil || s.permission.Seq != seq || s.hookState != AgentStateBlocked {
		return ErrPermissionStale
	}
	main := s.terminals[0]
	if exited, _ := main.PTY.Exited(); exited {
		return fmt.Errorf("终端 %s/%s 已退出", s.ID, main.ID)
	}
	if _, err := main.PTY.Write(keys); err != nil {
		return fmt.Errorf("写入终端失败: %w", err)
	}
	s.permission = nil
	return nil
}
```

- [ ] **Step 5: 运行，确认通过**

Run: `go test -count=1 -race ./engine/ -run 'TestPermissionLifecycle|TestHookPayloadKeeps'`
Expected: PASS，无 race 报告。

- [ ] **Step 6: 全量回归并提交**

Run: `go test -count=1 ./engine/... ./server/... ./cmd/...`
Expected: PASS。

```bash
git add engine/hooks.go engine/hooks_test.go engine/workspace.go engine/workspace_test.go engine/control.go
git commit -m "feat(engine): keep full agent reply and pending permission request from hooks"
```

---
### Task 3: 远程访问配置与设备存储

**Files:**
- Create: `remote/config.go`、`remote/devices.go`
- Test: `remote/store_test.go`

**Interfaces:**
- Consumes: `engine.DefaultDaemonStatePath(listenAddr string) string`。
- Produces:
  - `const remote.DefaultPort = 18090`
  - `type remote.Config struct { Enabled bool; BindAddr string; Port int; Hostnames []string; PrivateKey string; Devices []Device }`
  - `type remote.Device struct { ID, Name, TokenHash string; CreatedAt, LastUsedAt time.Time }`
  - `func remote.DefaultConfigPath(listenAddr string) string`
  - `func remote.OpenStore(path string) *Store`
  - `func (s *Store) Snapshot() Config`、`LoadError() error`、`Update(fn func(*Config) error) error`、`PublicKey() (string, error)`
  - `func (s *Store) NewPairingCode() (code string, expires time.Time, err error)`
  - `func (s *Store) Redeem(code, deviceName string) (Device, string, error)`（第二个返回值是明文 token）
  - `func (s *Store) Authenticate(token string) (Device, bool)`
  - `func (s *Store) Revoke(id string) error`、`OnRevoke(fn func(deviceID string))`
  - `var remote.ErrPairingInvalid, remote.ErrDeviceNotFound error`

- [ ] **Step 1: 写失败的测试**

创建 `remote/store_test.go`：

```go
package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return OpenStore(filepath.Join(t.TempDir(), "remote.json"))
}

func TestStorePersistsConfigWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	s := OpenStore(path)
	if cfg := s.Snapshot(); cfg.Enabled || len(cfg.Devices) != 0 {
		t.Fatalf("新配置应为关闭且没有设备: %+v", cfg)
	}
	if err := s.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port = true, "100.64.0.1", 18090
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("配置文件应已写入: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("配置文件权限应为 0600，实际 %v", st.Mode().Perm())
	}
	pk, err := s.PublicKey()
	if err != nil || len(pk) < 40 {
		t.Fatalf("开启后应生成密钥对，pk=%q err=%v", pk, err)
	}
	reopened := OpenStore(path)
	cfg := reopened.Snapshot()
	if !cfg.Enabled || cfg.BindAddr != "100.64.0.1" || cfg.Port != 18090 {
		t.Fatalf("重新打开后配置应保持: %+v", cfg)
	}
	if pk2, _ := reopened.PublicKey(); pk2 != pk {
		t.Fatalf("公钥应稳定不变: %q != %q", pk2, pk)
	}
}

func TestStoreCorruptFileIsTreatedAsDisabledAndKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := OpenStore(path)
	if s.LoadError() == nil {
		t.Fatal("损坏的配置应报告 LoadError")
	}
	if s.Snapshot().Enabled {
		t.Fatal("损坏的配置应按关闭处理")
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Fatalf("读取阶段不应改写原文件: %q", b)
	}
	if err := s.Update(func(c *Config) error { c.BindAddr = "100.64.0.1"; return nil }); err != nil {
		t.Fatalf("用户重新保存应成功: %v", err)
	}
	if s.LoadError() != nil {
		t.Fatal("重新保存后 LoadError 应清空")
	}
}

func TestPairingCodeSingleUseExpiryAndFailureLimit(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }

	code, expires, err := s.NewPairingCode()
	if err != nil || len(code) < 20 {
		t.Fatalf("NewPairingCode: code=%q err=%v", code, err)
	}
	if got := expires.Sub(now); got != 5*time.Minute {
		t.Fatalf("配对码应 5 分钟过期，实际 %v", got)
	}
	dev, token, err := s.Redeem(code, "  我的 iPhone  ")
	if err != nil || token == "" || dev.Name != "我的 iPhone" || !strings.HasPrefix(dev.ID, "dev-") {
		t.Fatalf("Redeem: dev=%+v token=%q err=%v", dev, token, err)
	}
	if _, _, err := s.Redeem(code, "again"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("配对码只能用一次，实际 %v", err)
	}

	expired, _, _ := s.NewPairingCode()
	now = now.Add(5*time.Minute + time.Second)
	if _, _, err := s.Redeem(expired, "late"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("过期配对码应失效，实际 %v", err)
	}

	guarded, _, _ := s.NewPairingCode()
	for i := 0; i < 5; i++ {
		if _, _, err := s.Redeem("wrong-code", "x"); !errors.Is(err, ErrPairingInvalid) {
			t.Fatalf("错误配对码应被拒绝，实际 %v", err)
		}
	}
	if _, _, err := s.Redeem(guarded, "x"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("失败 5 次后配对码应作废，实际 %v", err)
	}

	older, _, _ := s.NewPairingCode()
	newer, _, _ := s.NewPairingCode()
	if _, _, err := s.Redeem(older, "x"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("生成新配对码后旧的应失效，实际 %v", err)
	}
	// 上一行用旧码试了一次，算一次失败，但没到 5 次，新码仍应可用。
	if _, _, err := s.Redeem(newer, "x"); err != nil {
		t.Fatalf("新配对码应可用，实际 %v", err)
	}
}

func TestDeviceTokenIsHashedAuthenticatedAndRevocable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	s := OpenStore(path)
	code, _, _ := s.NewPairingCode()
	dev, token, err := s.Redeem(code, "手机")
	if err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), token) {
		t.Fatal("配置文件里不应出现明文 token")
	}
	if got, ok := s.Authenticate(token); !ok || got.ID != dev.ID {
		t.Fatalf("正确 token 应通过校验: %+v ok=%v", got, ok)
	}
	if _, ok := s.Authenticate(token + "x"); ok {
		t.Fatal("错误 token 不应通过")
	}
	if _, ok := s.Authenticate(""); ok {
		t.Fatal("空 token 不应通过")
	}
	if got, ok := OpenStore(path).Authenticate(token); !ok || got.ID != dev.ID {
		t.Fatal("重新打开后 token 仍应有效")
	}

	var revoked []string
	s.OnRevoke(func(id string) { revoked = append(revoked, id) })
	if err := s.Revoke(dev.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(revoked) != 1 || revoked[0] != dev.ID {
		t.Fatalf("吊销应触发回调: %v", revoked)
	}
	if _, ok := s.Authenticate(token); ok {
		t.Fatal("吊销后 token 应失效")
	}
	if err := s.Revoke(dev.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("重复吊销应返回 ErrDeviceNotFound，实际 %v", err)
	}
}

func TestDefaultConfigPathSitsNextToDaemonState(t *testing.T) {
	p := DefaultConfigPath("127.0.0.1:18080")
	if p == "" {
		t.Skip("当前环境没有用户配置目录")
	}
	if filepath.Base(p) != "remote-127.0.0.1_18080.json" || filepath.Base(filepath.Dir(p)) != "hivetty" {
		t.Fatalf("配置路径不符合预期: %s", p)
	}
}
```

Run: `go test -count=1 ./remote/`
Expected: FAIL，`undefined: OpenStore` 等。

- [ ] **Step 2: 实现 `remote/config.go`**

```go
// Package remote 实现远程控制台：一个内置在 daemon 里的网关，
// 让手机浏览器通过一条 WebSocket 给 agent 派任务、看状态并做评审。
package remote

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// DefaultPort 是远程网关的默认监听端口。
const DefaultPort = 18090

// Device 是一台已配对的设备。TokenHash 是设备 token 的 SHA-256（十六进制），明文 token 不落盘。
type Device struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	TokenHash  string    `json:"token_hash"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
}

// Config 是远程访问的持久化配置。
type Config struct {
	Enabled   bool     `json:"enabled"`
	BindAddr  string   `json:"bind_addr,omitempty"`
	Port      int      `json:"port,omitempty"`
	Hostnames []string `json:"hostnames,omitempty"`
	// PrivateKey 是 daemon 的 X25519 私钥（base64）。第一版只把对应公钥随配对下发，供以后的中继使用。
	PrivateKey string   `json:"private_key,omitempty"`
	Devices    []Device `json:"devices,omitempty"`
}

func (c Config) clone() Config {
	c.Hostnames = append([]string(nil), c.Hostnames...)
	c.Devices = append([]Device(nil), c.Devices...)
	return c
}

// Store 保管远程访问配置、已配对设备与当前配对码，所有方法线程安全。
type Store struct {
	path string
	now  func() time.Time

	mu       sync.Mutex
	cfg      Config
	loadErr  error
	pairing  *pairingCode
	onRevoke []func(deviceID string)
}

// DefaultConfigPath 返回与 daemon 状态文件同目录的远程访问配置路径。
func DefaultConfigPath(listenAddr string) string {
	p := engine.DefaultDaemonStatePath(listenAddr)
	if p == "" {
		return ""
	}
	dir, base := filepath.Split(p)
	return filepath.Join(dir, "remote-"+strings.TrimPrefix(base, "daemon-"))
}

// OpenStore 读取配置文件。文件不存在按空配置处理；文件损坏按「远程访问关闭」处理，
// 原因由 LoadError 返回，原文件保持不动，直到下一次 Update 成功保存。
func OpenStore(path string) *Store {
	s := &Store{path: path, now: time.Now}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.loadErr = err
		}
		return s
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		s.loadErr = err
		return s
	}
	s.cfg = cfg
	return s
}

// Snapshot 返回当前配置的副本。
func (s *Store) Snapshot() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.clone()
}

// LoadError 返回读取配置文件时的错误；配置正常或已重新保存时为 nil。
func (s *Store) LoadError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

// Update 在配置副本上执行 fn 并原子落盘；fn 返回错误或保存失败时配置保持不变。
func (s *Store) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(fn)
}

func (s *Store) updateLocked(fn func(*Config) error) error {
	next := s.cfg.clone()
	if err := fn(&next); err != nil {
		return err
	}
	if next.Enabled && next.PrivateKey == "" {
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		next.PrivateKey = base64.StdEncoding.EncodeToString(key.Bytes())
	}
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.cfg = next
	s.loadErr = nil
	return nil
}

func (s *Store) saveLocked(cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// PublicKey 返回 daemon X25519 公钥（base64url，无填充）；尚未生成密钥时返回错误。
func (s *Store) PublicKey() (string, error) {
	s.mu.Lock()
	raw := s.cfg.PrivateKey
	s.mu.Unlock()
	if raw == "" {
		return "", errors.New("尚未生成 daemon 密钥")
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", err
	}
	key, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}
```

- [ ] **Step 3: 实现 `remote/devices.go`**

```go
package remote

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

var (
	// ErrPairingInvalid 表示配对码不存在、已使用、已过期或已因多次输错而作废。
	ErrPairingInvalid = errors.New("配对码无效或已过期")
	// ErrDeviceNotFound 表示要吊销的设备不存在。
	ErrDeviceNotFound = errors.New("设备不存在")
)

const (
	pairingTTL      = 5 * time.Minute
	pairingMaxFails = 5
	// 设备的最近使用时间最多每小时落盘一次，避免每次握手都写文件。
	lastUsedPersistEvery = time.Hour
)

type pairingCode struct {
	hash    [32]byte
	expires time.Time
	fails   int
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewPairingCode 生成一个 128 位的一次性配对码，5 分钟内有效；同一时间只保留最新的一个。
func (s *Store) NewPairingCode() (string, time.Time, error) {
	code, err := randomToken(16)
	if err != nil {
		return "", time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires := s.now().Add(pairingTTL)
	s.pairing = &pairingCode{hash: sha256.Sum256([]byte(code)), expires: expires}
	return code, expires, nil
}

// Redeem 用配对码换取设备 token。成功后配对码立即作废；token 明文只在这里返回一次。
func (s *Store) Redeem(code, deviceName string) (Device, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pairing
	if p == nil {
		return Device{}, "", ErrPairingInvalid
	}
	if !s.now().Before(p.expires) {
		s.pairing = nil
		return Device{}, "", ErrPairingInvalid
	}
	got := sha256.Sum256([]byte(code))
	if subtle.ConstantTimeCompare(got[:], p.hash[:]) != 1 {
		p.fails++
		if p.fails >= pairingMaxFails {
			s.pairing = nil
		}
		return Device{}, "", ErrPairingInvalid
	}
	s.pairing = nil

	token, err := randomToken(32)
	if err != nil {
		return Device{}, "", err
	}
	idSuffix, err := randomToken(6)
	if err != nil {
		return Device{}, "", err
	}
	name := strings.TrimSpace(deviceName)
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	if name == "" {
		name = "未命名设备"
	}
	dev := Device{ID: "dev-" + idSuffix, Name: name, TokenHash: hashToken(token), CreatedAt: s.now()}
	if err := s.updateLocked(func(c *Config) error {
		c.Devices = append(c.Devices, dev)
		return nil
	}); err != nil {
		return Device{}, "", err
	}
	return dev, token, nil
}

// Authenticate 用常数时间比较校验设备 token，并更新最近使用时间。
func (s *Store) Authenticate(token string) (Device, bool) {
	if token == "" {
		return Device{}, false
	}
	want := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	found := -1
	for i := range s.cfg.Devices {
		if subtle.ConstantTimeCompare([]byte(s.cfg.Devices[i].TokenHash), []byte(want)) == 1 {
			found = i
		}
	}
	if found < 0 {
		return Device{}, false
	}
	now := s.now()
	if now.Sub(s.cfg.Devices[found].LastUsedAt) >= lastUsedPersistEvery {
		_ = s.updateLocked(func(c *Config) error {
			c.Devices[found].LastUsedAt = now
			return nil
		})
	}
	return s.cfg.Devices[found], true
}

// OnRevoke 注册设备被吊销时的回调（网关用它断开该设备的现有连接）。
func (s *Store) OnRevoke(fn func(deviceID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRevoke = append(s.onRevoke, fn)
}

// Revoke 吊销一台设备：token 立即失效，并通知已注册的回调。
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	idx := -1
	for i, d := range s.cfg.Devices {
		if d.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return ErrDeviceNotFound
	}
	err := s.updateLocked(func(c *Config) error {
		c.Devices = append(c.Devices[:idx], c.Devices[idx+1:]...)
		return nil
	})
	callbacks := append([]func(string){}, s.onRevoke...)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, fn := range callbacks {
		fn(id)
	}
	return nil
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 -race ./remote/`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add remote/config.go remote/devices.go remote/store_test.go
git commit -m "feat(remote): add config store, pairing codes and device tokens"
```

---

### Task 4: 协议层（握手与请求循环）

**Files:**
- Create: `remote/protocol.go`
- Test: `remote/memconn_test.go`、`remote/protocol_test.go`

**Interfaces:**
- Consumes: Task 3 的 `Device`。
- Produces:
  - `const remote.ProtocolVersion = 1`
  - `type remote.Conn interface { ReadJSON(ctx context.Context, v any) error; WriteJSON(ctx context.Context, v any) error; Close(reason string) error }`
  - `type remote.Error struct { Code, Message string }`，以及错误码常量 `CodeUnauthorized`、`CodeVersionUnsupported`、`CodeUnknownMethod`、`CodeBadParams`、`CodeNotFound`、`CodeTerminalExited`、`CodeStale`、`CodeRateLimited`、`CodeTooLarge`、`CodeInternal`
  - `type remote.Event struct { Type string; Data any }`
  - `type remote.Dispatcher interface { Dispatch(ctx context.Context, method string, params json.RawMessage) (any, *Error) }`
  - `type remote.ServeOptions struct { Auth func(token string) (Device, bool); Dispatcher Dispatcher; Subscribe func() (<-chan Event, func()); ServerVersion string; HelloTimeout time.Duration; OnAuthResult func(ok bool); OnAuthed func(dev Device, closeConn func()) (unregister func()) }`
  - `func remote.Serve(ctx context.Context, c Conn, o ServeOptions) error`
  - 测试辅助（`_test.go`，供后续任务复用）：`newMemConn(outBuf int) *memConn`，方法 `send(t, v any)`、`recv(t) map[string]any`、`expectSilence(t, d)`、`waitClosed(t, d) string`

- [ ] **Step 1: 写内存连接测试辅助**

创建 `remote/memconn_test.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

// memConn 是 Conn 的内存实现：证明协议层不依赖 WebSocket，以后换成中继连接也能复用。
type memConn struct {
	in     chan []byte
	out    chan []byte
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	reason string
}

func newMemConn(outBuf int) *memConn {
	return &memConn{in: make(chan []byte, 1024), out: make(chan []byte, outBuf), closed: make(chan struct{})}
}

func (m *memConn) ReadJSON(ctx context.Context, v any) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return io.EOF
	case b := <-m.in:
		return json.Unmarshal(b, v)
	}
}

func (m *memConn) WriteJSON(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	select {
	case m.out <- b:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return io.ErrClosedPipe
	}
}

func (m *memConn) Close(reason string) error {
	m.once.Do(func() {
		m.mu.Lock()
		m.reason = reason
		m.mu.Unlock()
		close(m.closed)
	})
	return nil
}

func (m *memConn) send(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	m.in <- b
}

func (m *memConn) recv(t *testing.T) map[string]any {
	t.Helper()
	select {
	case b := <-m.out:
		var msg map[string]any
		if err := json.Unmarshal(b, &msg); err != nil {
			t.Fatalf("服务端发来的不是 JSON 对象: %s", b)
		}
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("等待服务端消息超时")
		return nil
	}
}

func (m *memConn) expectSilence(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case b := <-m.out:
		t.Fatalf("此时服务端不应发送任何数据，却收到 %s", b)
	case <-time.After(d):
	}
}

func (m *memConn) waitClosed(t *testing.T, d time.Duration) string {
	t.Helper()
	select {
	case <-m.closed:
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.reason
	case <-time.After(d):
		t.Fatal("连接应被服务端关闭")
		return ""
	}
}
```

- [ ] **Step 2: 写失败的协议测试**

创建 `remote/protocol_test.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

type echoDispatcher struct{}

func (echoDispatcher) Dispatch(_ context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case "echo":
		return map[string]string{"got": string(params)}, nil
	case "empty":
		return nil, nil
	default:
		return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法"}
	}
}

// testToken 是测试里唯一合法的设备 token。
const testToken = "valid-for-tests"

func testAuth(token string) (Device, bool) {
	if token == testToken {
		return Device{ID: "dev-1", Name: "测试机"}, true
	}
	return Device{}, false
}

// startServe 启动协议循环，返回连接与结束信号。
func startServe(t *testing.T, c *memConn, o ServeOptions) <-chan error {
	t.Helper()
	if o.Auth == nil {
		o.Auth = testAuth
	}
	if o.Dispatcher == nil {
		o.Dispatcher = echoDispatcher{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, c, o) }()
	return done
}

func hello(c *memConn, t *testing.T) map[string]any {
	t.Helper()
	c.send(t, map[string]any{"type": "hello", "v": 1, "token": testToken, "features": []string{}})
	return c.recv(t)
}

func TestServeSendsNothingBeforeHelloAndTimesOut(t *testing.T) {
	c := newMemConn(16)
	done := startServe(t, c, ServeOptions{HelloTimeout: 150 * time.Millisecond})
	c.expectSilence(t, 80*time.Millisecond)
	c.waitClosed(t, time.Second)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("握手超时应返回错误")
		}
	case <-time.After(time.Second):
		t.Fatal("Serve 应在握手超时后返回")
	}
}

func TestServeRejectsWrongTokenAndVersion(t *testing.T) {
	var results []bool
	var mu sync.Mutex
	record := func(ok bool) { mu.Lock(); results = append(results, ok); mu.Unlock() }

	bad := newMemConn(16)
	startServe(t, bad, ServeOptions{OnAuthResult: record})
	bad.send(t, map[string]any{"type": "hello", "v": 1, "token": "nope"})
	if msg := bad.recv(t); msg["type"] != "error" || msg["code"] != CodeUnauthorized {
		t.Fatalf("错误 token 应返回 unauthorized: %v", msg)
	}
	bad.waitClosed(t, time.Second)

	old := newMemConn(16)
	startServe(t, old, ServeOptions{OnAuthResult: record})
	old.send(t, map[string]any{"type": "hello", "v": 99, "token": testToken})
	msg := old.recv(t)
	if msg["code"] != CodeVersionUnsupported || msg["min"] != float64(1) || msg["max"] != float64(1) {
		t.Fatalf("版本不支持应返回 version_unsupported 及范围: %v", msg)
	}
	old.waitClosed(t, time.Second)

	notHello := newMemConn(16)
	startServe(t, notHello, ServeOptions{})
	notHello.send(t, map[string]any{"id": 1, "method": "echo"})
	if msg := notHello.recv(t); msg["code"] != CodeUnauthorized {
		t.Fatalf("第一条消息不是 hello 应被拒绝: %v", msg)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(results) != 1 || results[0] {
		t.Fatalf("只有 token 校验失败才应上报一次失败: %v", results)
	}
}

func TestServeHandshakeThenRequestsAndEvents(t *testing.T) {
	events := make(chan Event, 4)
	c := newMemConn(64)
	startServe(t, c, ServeOptions{
		ServerVersion: "0.4.0",
		Subscribe:     func() (<-chan Event, func()) { return events, func() {} },
	})
	ready := hello(c, t)
	server, _ := ready["server"].(map[string]any)
	if ready["type"] != "ready" || ready["v"] != float64(1) || server["version"] != "0.4.0" {
		t.Fatalf("握手成功应返回 ready: %v", ready)
	}
	if _, ok := ready["features"].([]any); !ok {
		t.Fatalf("ready 应带 features 数组: %v", ready)
	}

	c.send(t, map[string]any{"id": 7, "method": "echo", "params": map[string]string{"a": "b"}})
	res := c.recv(t)
	result, _ := res["result"].(map[string]any)
	if res["id"] != float64(7) || !strings.Contains(result["got"].(string), `"a":"b"`) {
		t.Fatalf("应返回对应 id 的结果: %v", res)
	}

	c.send(t, map[string]any{"id": 8, "method": "empty"})
	if res := c.recv(t); res["id"] != float64(8) || res["result"] == nil || res["error"] != nil {
		t.Fatalf("空结果也应带 result 字段: %v", res)
	}

	c.send(t, map[string]any{"id": 9, "method": "nope"})
	errRes := c.recv(t)
	errObj, _ := errRes["error"].(map[string]any)
	if errRes["id"] != float64(9) || errObj["code"] != CodeUnknownMethod {
		t.Fatalf("未知方法应返回 unknown_method: %v", errRes)
	}

	events <- Event{Type: "workspace.changed", Data: map[string]string{"wid": "ws-1"}}
	push := c.recv(t)
	data, _ := push["data"].(map[string]any)
	if push["event"] != "workspace.changed" || data["wid"] != "ws-1" {
		t.Fatalf("应推送事件: %v", push)
	}
}

func TestServeLimitsRequestSizeAndRate(t *testing.T) {
	c := newMemConn(256)
	startServe(t, c, ServeOptions{})
	hello(c, t)

	c.send(t, map[string]any{"id": 1, "method": "echo", "params": map[string]string{"blob": strings.Repeat("x", 70<<10)}})
	big := c.recv(t)
	if e, _ := big["error"].(map[string]any); e["code"] != CodeTooLarge {
		t.Fatalf("超过 64 KB 的参数应返回 too_large: %v", big)
	}

	for i := 0; i < 40; i++ {
		c.send(t, map[string]any{"id": 100 + i, "method": "empty"})
	}
	limited := false
	for i := 0; i < 40; i++ {
		if e, _ := c.recv(t)["error"].(map[string]any); e != nil && e["code"] == CodeRateLimited {
			limited = true
		}
	}
	if !limited {
		t.Fatal("一秒内超过 20 个请求应有 rate_limited")
	}
}

func TestServeClosesOnRevokeAndSlowClient(t *testing.T) {
	var closeConn func()
	var unregistered bool
	c := newMemConn(16)
	done := startServe(t, c, ServeOptions{
		OnAuthed: func(dev Device, cc func()) func() {
			if dev.ID != "dev-1" {
				t.Errorf("应把通过校验的设备交给 OnAuthed: %+v", dev)
			}
			closeConn = cc
			return func() { unregistered = true }
		},
	})
	hello(c, t)
	closeConn()
	c.waitClosed(t, time.Second)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("吊销后 Serve 应返回")
	}
	if !unregistered {
		t.Fatal("Serve 返回前应注销连接")
	}

	// 慢客户端：只握手、之后不再读取，事件积压超过发送队列上限后应被断开。
	events := make(chan Event, 1024)
	slow := newMemConn(1)
	startServe(t, slow, ServeOptions{Subscribe: func() (<-chan Event, func()) { return events, func() {} }})
	hello(slow, t)
	for i := 0; i < 600; i++ {
		events <- Event{Type: "workspace.changed", Data: i}
	}
	slow.waitClosed(t, 3*time.Second)
}
```

Run: `go test -count=1 ./remote/ -run TestServe`
Expected: FAIL，`undefined: Serve` 等。

- [ ] **Step 3: 实现 `remote/protocol.go`**

```go
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ProtocolVersion 是手机与 daemon 之间消息协议的版本。
const ProtocolVersion = 1

const (
	defaultHelloTimeout = 5 * time.Second
	sendQueueSize       = 256
	maxParamsBytes      = 64 << 10
	requestsPerSecond   = 20
)

// 错误码，与设计文档逐字一致。
const (
	CodeUnauthorized       = "unauthorized"
	CodeVersionUnsupported = "version_unsupported"
	CodeUnknownMethod      = "unknown_method"
	CodeBadParams          = "bad_params"
	CodeNotFound           = "not_found"
	CodeTerminalExited     = "terminal_exited"
	CodeStale              = "stale"
	CodeRateLimited        = "rate_limited"
	CodeTooLarge           = "too_large"
	CodeInternal           = "internal"
)

// Conn 是一条已建立的双向消息通道。直连时由 WebSocket 实现；
// 以后的中继由「中继连接 + 端到端解密」实现，协议与业务代码不变。
type Conn interface {
	ReadJSON(ctx context.Context, v any) error
	WriteJSON(ctx context.Context, v any) error
	Close(reason string) error
}

// Error 是协议层返回给客户端的错误。
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Event 是推送给客户端的一条事件。
type Event struct {
	Type string
	Data any
}

// Dispatcher 执行一个协议方法。
type Dispatcher interface {
	Dispatch(ctx context.Context, method string, params json.RawMessage) (any, *Error)
}

// ServeOptions 配置一条连接的协议循环。
type ServeOptions struct {
	Auth          func(token string) (Device, bool)
	Dispatcher    Dispatcher
	Subscribe     func() (<-chan Event, func()) // 可为 nil
	ServerVersion string
	HelloTimeout  time.Duration // 0 表示 5 秒
	// OnAuthResult 在 token 校验后调用，供网关做失败限速；可为 nil。
	OnAuthResult func(ok bool)
	// OnAuthed 在握手通过后调用，closeConn 用于从外部断开这条连接（设备被吊销时）；可为 nil。
	OnAuthed func(dev Device, closeConn func()) (unregister func())
}

type inbound struct {
	Type   string          `json:"type"`
	V      int             `json:"v"`
	Token  string          `json:"token"`
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type serverInfo struct {
	Version string `json:"version"`
}

type readyMsg struct {
	Type     string     `json:"type"`
	V        int        `json:"v"`
	Features []string   `json:"features"`
	Server   serverInfo `json:"server"`
}

type rejectMsg struct {
	Type string `json:"type"`
	Code string `json:"code"`
	Min  int    `json:"min,omitempty"`
	Max  int    `json:"max,omitempty"`
}

type responseMsg struct {
	ID     int64  `json:"id"`
	Result any    `json:"result,omitempty"`
	Error  *Error `json:"error,omitempty"`
}

type pushMsg struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

var errSlowClient = errors.New("remote: 客户端读取过慢，已断开")

// rateWindow 是每连接的固定窗口计数器。
type rateWindow struct {
	max    int
	window time.Duration
	start  time.Time
	n      int
}

func (r *rateWindow) allow(now time.Time) bool {
	if now.Sub(r.start) >= r.window {
		r.start, r.n = now, 0
	}
	r.n++
	return r.n <= r.max
}

func reject(ctx context.Context, c Conn, msg rejectMsg) error {
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = c.WriteJSON(wctx, msg)
	_ = c.Close(msg.Code)
	return &Error{Code: msg.Code, Message: "握手被拒绝"}
}

// Serve 在一条连接上运行协议：先握手，通过之前不发送任何数据；之后处理请求并推送事件。
// 连接结束时返回（握手失败、对端断开、被吊销或读取过慢）。
func Serve(ctx context.Context, c Conn, o ServeOptions) error {
	timeout := o.HelloTimeout
	if timeout <= 0 {
		timeout = defaultHelloTimeout
	}
	hctx, cancelHello := context.WithTimeout(ctx, timeout)
	var first inbound
	err := c.ReadJSON(hctx, &first)
	cancelHello()
	if err != nil {
		_ = c.Close("hello_timeout")
		return err
	}
	if first.Type != "hello" {
		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeUnauthorized})
	}
	if first.V != ProtocolVersion {
		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeVersionUnsupported, Min: ProtocolVersion, Max: ProtocolVersion})
	}
	dev, ok := o.Auth(first.Token)
	if o.OnAuthResult != nil {
		o.OnAuthResult(ok)
	}
	if !ok {
		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeUnauthorized})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if o.OnAuthed != nil {
		unregister := o.OnAuthed(dev, cancel)
		defer unregister()
	}

	queue := make(chan any, sendQueueSize)
	queue <- readyMsg{Type: "ready", V: ProtocolVersion, Features: []string{}, Server: serverInfo{Version: o.ServerVersion}}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-queue:
				if err := c.WriteJSON(ctx, m); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	// enqueue 不阻塞：队列满说明对端读取过慢，断开让它重连后整体刷新，不拖累 daemon。
	enqueue := func(m any) bool {
		select {
		case queue <- m:
			return true
		default:
			cancel()
			return false
		}
	}

	if o.Subscribe != nil {
		events, unsub := o.Subscribe()
		defer unsub()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-events:
					if !ok || !enqueue(pushMsg{Event: ev.Type, Data: ev.Data}) {
						return
					}
				}
			}
		}()
	}

	limiter := &rateWindow{max: requestsPerSecond, window: time.Second}
	for {
		var in inbound
		if err := c.ReadJSON(ctx, &in); err != nil {
			_ = c.Close("closed")
			return err
		}
		if in.Method == "" {
			continue
		}
		var (
			result any
			perr   *Error
		)
		switch {
		case !limiter.allow(time.Now()):
			perr = &Error{Code: CodeRateLimited, Message: "请求过于频繁，请稍后再试"}
		case len(in.Params) > maxParamsBytes:
			perr = &Error{Code: CodeTooLarge, Message: "消息过大"}
		default:
			result, perr = o.Dispatcher.Dispatch(ctx, in.Method, in.Params)
		}
		msg := responseMsg{ID: in.ID}
		if perr != nil {
			msg.Error = perr
		} else {
			if result == nil {
				result = struct{}{}
			}
			msg.Result = result
		}
		if !enqueue(msg) {
			_ = c.Close("slow_client")
			return errSlowClient
		}
	}
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 -race ./remote/ -run TestServe`
Expected: PASS，无 race 报告。

- [ ] **Step 5: 提交**

```bash
git add remote/protocol.go remote/memconn_test.go remote/protocol_test.go
git commit -m "feat(remote): add transport-agnostic protocol loop with handshake"
```

---
### Task 5: 协议方法（handlers）

**Files:**
- Create: `remote/handlers.go`
- Test: `remote/fakebackend_test.go`、`remote/handlers_test.go`

**Interfaces:**
- Consumes: Task 4 的 `Error`、错误码常量、`Event`、`Dispatcher`。
- Produces:
  - 哨兵错误 `remote.ErrNotFound`、`ErrTerminalExited`、`ErrStale`、`ErrBadParams`
  - DTO（JSON 字段名见代码）：`WorkspaceSummary`、`PermissionView`、`WorkspaceDetail`、`CreateRequest`、`DiffFileView`、`DiffView`、`AgentOption`、`RepoOption`、`Options`
  - `type remote.Backend interface`（方法见 Step 3）
  - `type remote.Handlers struct { Backend Backend }`，实现 `Dispatcher`
  - 测试辅助 `type fakeBackend struct`（`_test.go`，Task 7、8 复用）

- [ ] **Step 1: 写假后端**

创建 `remote/fakebackend_test.go`：

```go
package remote

import (
	"fmt"
	"sync"
)

// fakeBackend 记录调用并返回预设结果，供 handler 与网关测试使用。
type fakeBackend struct {
	mu     sync.Mutex
	calls  []string
	err    error
	events chan Event
	list   []WorkspaceSummary
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		events: make(chan Event, 16),
		list:   []WorkspaceSummary{{WID: "ws-1", Name: "修复登录", State: "working", ReviewState: "none", Alive: true}},
	}
}

func (f *fakeBackend) record(format string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeBackend) lastCall() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeBackend) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeBackend) List() []WorkspaceSummary { _ = f.record("List"); return f.list }

func (f *fakeBackend) Detail(wid string) (WorkspaceDetail, error) {
	err := f.record("Detail %s", wid)
	return WorkspaceDetail{WorkspaceSummary: WorkspaceSummary{WID: wid}, ScreenText: "屏幕"}, err
}

func (f *fakeBackend) Create(req CreateRequest) (WorkspaceSummary, error) {
	err := f.record("Create %s %s %v %s", req.RepoID, req.Agent, req.Worktree, req.Prompt)
	return WorkspaceSummary{WID: "ws-new", Name: req.Prompt}, err
}

func (f *fakeBackend) SendText(wid, text string) error { return f.record("SendText %s %s", wid, text) }

func (f *fakeBackend) SendKey(wid, key string, seq uint64) error {
	return f.record("SendKey %s %s %d", wid, key, seq)
}

func (f *fakeBackend) Diff(wid string) (DiffView, error) {
	err := f.record("Diff %s", wid)
	return DiffView{Files: []DiffFileView{{Path: "a.go", Add: 1, Text: "+x"}}, Add: 1}, err
}

func (f *fakeBackend) Review(wid, verdict, note string) error {
	return f.record("Review %s %s %s", wid, verdict, note)
}

func (f *fakeBackend) Options() Options {
	_ = f.record("Options")
	return Options{Agents: []AgentOption{{Name: "claude", Label: "Claude Code"}}, Repos: []RepoOption{{ID: "r1", Name: "hivetty", Git: true}}}
}

func (f *fakeBackend) Subscribe() (<-chan Event, func()) { return f.events, func() {} }
```

- [ ] **Step 2: 写失败的 handler 测试**

创建 `remote/handlers_test.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func call(t *testing.T, h *Handlers, method, params string) (any, *Error) {
	t.Helper()
	return h.Dispatch(context.Background(), method, json.RawMessage(params))
}

func TestHandlersRouteToBackend(t *testing.T) {
	fb := newFakeBackend()
	h := &Handlers{Backend: fb}
	cases := []struct{ method, params, want string }{
		{"workspaces.list", ``, "List"},
		{"workspace.detail", `{"wid":"ws-1"}`, "Detail ws-1"},
		{"workspace.create", `{"repo_id":"r1","agent":"claude","worktree":true,"prompt":"修一下登录"}`, "Create r1 claude true 修一下登录"},
		{"workspace.send", `{"wid":"ws-1","text":"继续"}`, "SendText ws-1 继续"},
		{"workspace.key", `{"wid":"ws-1","key":"esc"}`, "SendKey ws-1 esc 0"},
		{"workspace.key", `{"wid":"ws-1","key":"3"}`, "SendKey ws-1 3 0"},
		{"workspace.key", `{"wid":"ws-1","key":"allow","permission_seq":4}`, "SendKey ws-1 allow 4"},
		{"workspace.diff", `{"wid":"ws-1"}`, "Diff ws-1"},
		{"workspace.review", `{"wid":"ws-1","verdict":"approved"}`, "Review ws-1 approved "},
		{"workspace.review", `{"wid":"ws-1","verdict":"rejected","note":"变量名改一下"}`, "Review ws-1 rejected 变量名改一下"},
		{"options.get", ``, "Options"},
	}
	for _, tc := range cases {
		if _, perr := call(t, h, tc.method, tc.params); perr != nil {
			t.Fatalf("%s %s 不应报错: %v", tc.method, tc.params, perr)
		}
		if got := fb.lastCall(); got != tc.want {
			t.Fatalf("%s 应调用 %q，实际 %q", tc.method, tc.want, got)
		}
	}
}

func TestHandlersRejectBadInputWithoutCallingBackend(t *testing.T) {
	cases := []struct{ method, params, code string }{
		{"workspace.archive", `{"wid":"ws-1"}`, CodeUnknownMethod},
		{"workspace.detail", `{}`, CodeBadParams},
		{"workspace.detail", `not json`, CodeBadParams},
		{"workspace.send", `{"wid":"ws-1","text":"   "}`, CodeBadParams},
		{"workspace.send", `{"wid":"ws-1","text":"` + strings.Repeat("a", 33<<10) + `"}`, CodeTooLarge},
		{"workspace.key", `{"wid":"ws-1","key":"f5"}`, CodeBadParams},
		{"workspace.key", `{"wid":"ws-1","key":"allow"}`, CodeBadParams},
		{"workspace.key", `{"wid":"ws-1","key":"deny"}`, CodeBadParams},
		{"workspace.review", `{"wid":"ws-1","verdict":"merged"}`, CodeBadParams},
		{"workspace.review", `{"wid":"ws-1","verdict":"rejected","note":"  "}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"r1","agent":"claude","prompt":""}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"","agent":"claude","prompt":"x"}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"r1","agent":"","prompt":"x"}`, CodeBadParams},
	}
	for _, tc := range cases {
		fb := newFakeBackend()
		_, perr := call(t, &Handlers{Backend: fb}, tc.method, tc.params)
		if perr == nil || perr.Code != tc.code {
			t.Fatalf("%s %.60s 应返回 %s，实际 %v", tc.method, tc.params, tc.code, perr)
		}
		if fb.callCount() != 0 {
			t.Fatalf("%s 参数非法时不应调用后端，实际调用 %q", tc.method, fb.lastCall())
		}
	}
}

func TestHandlersMapBackendErrors(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{ErrNotFound, CodeNotFound},
		{fmt.Errorf("包了一层: %w", ErrTerminalExited), CodeTerminalExited},
		{ErrStale, CodeStale},
		{fmt.Errorf("%w: 未知 agent", ErrBadParams), CodeBadParams},
		{fmt.Errorf("磁盘坏了"), CodeInternal},
	}
	for _, tc := range cases {
		fb := newFakeBackend()
		fb.err = tc.err
		_, perr := call(t, &Handlers{Backend: fb}, "workspace.send", `{"wid":"ws-1","text":"hi"}`)
		if perr == nil || perr.Code != tc.code {
			t.Fatalf("后端错误 %v 应映射为 %s，实际 %v", tc.err, tc.code, perr)
		}
	}
}

func TestSummaryAndDetailJSONShape(t *testing.T) {
	b, err := json.Marshal(WorkspaceDetail{
		WorkspaceSummary: WorkspaceSummary{WID: "ws-1", Name: "n", State: "blocked", ReviewState: "none"},
		LastMessage:      "回复",
		Permission:       &PermissionView{Seq: 2, Tool: "Bash", Input: "ls", CanDecide: true},
		ScreenText:       "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"wid":"ws-1"`, `"state":"blocked"`, `"review_state":"none"`, `"last_message":"回复"`,
		`"permission":{"seq":2,"tool":"Bash","input":"ls","can_decide":true}`, `"screen_text":"s"`, `"diff_add":0`, `"alive":false`} {
		if !strings.Contains(got, want) {
			t.Fatalf("JSON 缺少 %s：%s", want, got)
		}
	}
}
```

Run: `go test -count=1 ./remote/ -run 'TestHandlers|TestSummaryAndDetail'`
Expected: FAIL，`undefined: Handlers` 等。

- [ ] **Step 3: 实现 `remote/handlers.go`**

```go
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// 后端通过这些哨兵错误告诉协议层该返回哪个错误码；其他错误一律是 internal。
var (
	ErrNotFound       = errors.New("工作区不存在")
	ErrTerminalExited = errors.New("终端已退出")
	ErrStale          = errors.New("权限请求已变化")
	ErrBadParams      = errors.New("参数不合法")
)

const (
	maxTextBytes = 32 << 10
	maxNoteBytes = 8 << 10
)

// WorkspaceSummary 是列表页一张卡片需要的全部信息。
// State 取值 working / blocked / done / idle / error / exited。
type WorkspaceSummary struct {
	WID         string    `json:"wid"`
	Name        string    `json:"name"`
	Repo        string    `json:"repo"`
	Branch      string    `json:"branch"`
	Agent       string    `json:"agent"`
	State       string    `json:"state"`
	StateDetail string    `json:"state_detail"`
	StateAt     time.Time `json:"state_at"`
	LastLine    string    `json:"last_line"`
	DiffAdd     int       `json:"diff_add"`
	DiffDel     int       `json:"diff_del"`
	ReviewState string    `json:"review_state"`
	Alive       bool      `json:"alive"`
}

// PermissionView 是一次待确认的权限请求。CanDecide 为真时页面才显示「允许 / 拒绝」。
type PermissionView struct {
	Seq       uint64 `json:"seq"`
	Tool      string `json:"tool"`
	Input     string `json:"input"`
	CanDecide bool   `json:"can_decide"`
}

// WorkspaceDetail 是详情页的数据。
type WorkspaceDetail struct {
	WorkspaceSummary
	LastMessage string          `json:"last_message"`
	Permission  *PermissionView `json:"permission,omitempty"`
	ScreenText  string          `json:"screen_text"`
}

// CreateRequest 是新建任务的参数。RepoID 是 Options 返回的仓库条目标识，路径由后端解析。
type CreateRequest struct {
	RepoID   string `json:"repo_id"`
	Agent    string `json:"agent"`
	Worktree bool   `json:"worktree"`
	Prompt   string `json:"prompt"`
}

// DiffFileView 是一个文件的改动。
type DiffFileView struct {
	Path      string `json:"path"`
	Add       int    `json:"add"`
	Del       int    `json:"del"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// DiffView 是工作区相对基线分支的全部改动。
type DiffView struct {
	Files []DiffFileView `json:"files"`
	Add   int            `json:"add"`
	Del   int            `json:"del"`
	Err   string         `json:"err,omitempty"`
}

// AgentOption / RepoOption 是新建任务页的可选项。
type AgentOption struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

type RepoOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Git  bool   `json:"git"`
}

type Options struct {
	Agents []AgentOption `json:"agents"`
	Repos  []RepoOption  `json:"repos"`
}

// Backend 是网关对 daemon 的全部依赖。
// SendKey 的 key 取值：enter / esc / up / down / ctrl-c / 1–9 / allow / deny；
// allow 与 deny 必须带当前权限请求的序号，后端在同一临界区内核对并发送，不匹配时返回 ErrStale。
type Backend interface {
	List() []WorkspaceSummary
	Detail(wid string) (WorkspaceDetail, error)
	Create(req CreateRequest) (WorkspaceSummary, error)
	SendText(wid, text string) error
	SendKey(wid, key string, permissionSeq uint64) error
	Diff(wid string) (DiffView, error)
	Review(wid, verdict, note string) error
	Options() Options
	Subscribe() (<-chan Event, func())
}

// Handlers 把协议方法映射到 Backend，并在调用后端之前做完参数校验。
type Handlers struct {
	Backend Backend
}

var plainKeys = map[string]bool{
	"enter": true, "esc": true, "up": true, "down": true, "ctrl-c": true,
	"1": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true,
}

func bad(msg string) *Error { return &Error{Code: CodeBadParams, Message: msg} }

func decodeParams(params json.RawMessage, v any) *Error {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	if err := json.Unmarshal(params, v); err != nil {
		return bad("参数格式错误")
	}
	return nil
}

func mapBackendError(err error) *Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return &Error{Code: CodeNotFound, Message: "工作区不存在或已归档"}
	case errors.Is(err, ErrTerminalExited):
		return &Error{Code: CodeTerminalExited, Message: "终端已退出，请在 Mac 上重启工作区"}
	case errors.Is(err, ErrStale):
		return &Error{Code: CodeStale, Message: "权限请求已变化，请刷新后再试"}
	case errors.Is(err, ErrBadParams):
		return &Error{Code: CodeBadParams, Message: err.Error()}
	default:
		return &Error{Code: CodeInternal, Message: err.Error()}
	}
}

// Dispatch 实现 Dispatcher。
func (h *Handlers) Dispatch(_ context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case "workspaces.list":
		return h.Backend.List(), nil

	case "options.get":
		return h.Backend.Options(), nil

	case "workspace.detail", "workspace.diff":
		var p struct {
			WID string `json:"wid"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		if p.WID == "" {
			return nil, bad("缺少 wid")
		}
		if method == "workspace.diff" {
			res, err := h.Backend.Diff(p.WID)
			return res, mapBackendError(err)
		}
		res, err := h.Backend.Detail(p.WID)
		return res, mapBackendError(err)

	case "workspace.create":
		var p CreateRequest
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Prompt = strings.TrimSpace(p.Prompt)
		switch {
		case p.RepoID == "":
			return nil, bad("请选择仓库")
		case p.Agent == "":
			return nil, bad("请选择 agent")
		case p.Prompt == "":
			return nil, bad("请填写任务描述")
		case len(p.Prompt) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "任务描述过长"}
		}
		res, err := h.Backend.Create(p)
		return res, mapBackendError(err)

	case "workspace.send":
		var p struct {
			WID  string `json:"wid"`
			Text string `json:"text"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		switch {
		case p.WID == "":
			return nil, bad("缺少 wid")
		case strings.TrimSpace(p.Text) == "":
			return nil, bad("内容不能为空")
		case len(p.Text) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "内容过长"}
		}
		return nil, mapBackendError(h.Backend.SendText(p.WID, p.Text))

	case "workspace.key":
		var p struct {
			WID           string  `json:"wid"`
			Key           string  `json:"key"`
			PermissionSeq *uint64 `json:"permission_seq"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		if p.WID == "" {
			return nil, bad("缺少 wid")
		}
		switch {
		case p.Key == "allow" || p.Key == "deny":
			if p.PermissionSeq == nil {
				return nil, bad("应答权限请求必须带 permission_seq")
			}
			return nil, mapBackendError(h.Backend.SendKey(p.WID, p.Key, *p.PermissionSeq))
		case plainKeys[p.Key]:
			return nil, mapBackendError(h.Backend.SendKey(p.WID, p.Key, 0))
		default:
			return nil, bad("不支持的按键")
		}

	case "workspace.review":
		var p struct {
			WID     string `json:"wid"`
			Verdict string `json:"verdict"`
			Note    string `json:"note"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Note = strings.TrimSpace(p.Note)
		switch {
		case p.WID == "":
			return nil, bad("缺少 wid")
		case p.Verdict != "approved" && p.Verdict != "rejected":
			return nil, bad("verdict 只能是 approved 或 rejected")
		case p.Verdict == "rejected" && p.Note == "":
			return nil, bad("打回时请写明要改什么")
		case len(p.Note) > maxNoteBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "说明过长"}
		}
		return nil, mapBackendError(h.Backend.Review(p.WID, p.Verdict, p.Note))

	default:
		return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法 " + method}
	}
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 -race ./remote/`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add remote/handlers.go remote/handlers_test.go remote/fakebackend_test.go
git commit -m "feat(remote): add protocol methods with input validation"
```

---

### Task 6: 把 Backend 接到 WorkspaceManager

**Files:**
- Create: `remote/engine_backend.go`
- Modify: `engine/workspace.go:369-379`（`CreateWorkspaceRequest`）与 `Create` 末尾预填 prompt 的那段
- Test: `remote/engine_backend_test.go`、`engine/workspace_test.go`

**Interfaces:**
- Consumes:
  - Task 1：`wm.ScreenText(wid, tid string, lines int) (string, error)`
  - Task 2：`ws.AgentReply() (string, *engine.PermissionRequest)`、`wm.SendPermissionKeys(wid string, seq uint64, keys []byte) error`、`engine.ErrPermissionStale`
  - 现有：`wm.Get`、`wm.List`、`wm.Create(engine.CreateWorkspaceRequest)`、`wm.Input(wid, tid string, engine.InputRequest)`、`wm.Diff(wid)`、`wm.SetReview(wid, verdict, note)`、`wm.SendBack(wid, comments, note, submit)`、`wm.Agents() []engine.AgentInfo`、`wm.Orchestrator().RepoDir()`、`wm.SubscribeEvents()`、`ws.Info()`、`ws.Terminal(tid)`、`engine.DetectMainGitRoot(dir) (string, bool)`
  - Task 5：`Backend` 与全部 DTO、哨兵错误
- Produces:
  - `engine.CreateWorkspaceRequest` 新字段 `SubmitPrompt bool`
  - `func remote.NewEngineBackend(wm *engine.WorkspaceManager) *EngineBackend`（实现 `Backend`）
  - 包级变量 `permissionKeys map[string]permissionKeySet`（Task 11 填入实测过的 agent）

- [ ] **Step 1: 让新建工作区可以自动提交任务描述**

现状：`Create` 只把 `Prompt` 预填进终端，不按回车（给 Mac 上的用户留一次确认）。远程派任务没有人在终端前按回车，所以需要一个显式开关。

`engine/workspace_test.go` 末尾加：

```go
// readyCatAgent 先输出一行（让终端判定为就绪），再回显 stdin。
// cat 在行缓冲下：输入的字符先被终端回显一次，按回车后 cat 再原样输出一次。
var readyCatAgent = Agent{Name: "readycat", Bin: "sh", Args: []string{"-c", "echo agent-ready; exec cat"}, Desc: "先输出一行再回显 stdin"}

func TestCreateSubmitPromptPressesEnter(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t), readyCatAgent)
	count := func(wid, s string) int {
		text, _ := wm.ScreenText(wid, "", 100)
		return strings.Count(text, s)
	}

	pending, err := wm.Create(CreateWorkspaceRequest{Agent: "readycat", Kind: WorkspaceKindLocal, Dir: t.TempDir(), Prompt: "only-prefilled"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	submitted, err := wm.Create(CreateWorkspaceRequest{Agent: "readycat", Kind: WorkspaceKindLocal, Dir: t.TempDir(), Prompt: "auto-submitted", SubmitPrompt: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	waitFor(t, 10*time.Second, "提交后的任务被回显第二遍", func() bool { return count(submitted.ID, "auto-submitted") >= 2 })
	waitFor(t, 10*time.Second, "预填的任务出现在终端", func() bool { return count(pending.ID, "only-prefilled") >= 1 })
	time.Sleep(300 * time.Millisecond)
	if n := count(pending.ID, "only-prefilled"); n != 1 {
		t.Fatalf("默认只预填不提交，任务描述应只出现 1 次，实际 %d 次", n)
	}
}
```

Run: `go test -count=1 ./engine/ -run TestCreateSubmitPrompt`
Expected: FAIL，`unknown field SubmitPrompt`。

`engine/workspace.go` 的 `CreateWorkspaceRequest` 里，在 `Prompt string` 下面加：

```go
	SubmitPrompt    bool   // 预填 Prompt 后自动回车提交（远程派任务用）；默认只预填、不提交
```

`Create` 末尾预填 prompt 的 goroutine 里，把 `ps.Write(bracketedPaste(req.Prompt))` 这一行改为：

```go
			ps.Write(bracketedPaste(req.Prompt))
			if req.SubmitPrompt {
				time.Sleep(30 * time.Millisecond)
				ps.Write([]byte("\r"))
			}
```

Run: `go test -count=1 ./engine/ -run TestCreateSubmitPrompt`
Expected: PASS（约 4 秒：终端要先静默 1.5 秒才判定就绪）。

- [ ] **Step 2: 写失败的后端测试**

创建 `remote/engine_backend_test.go`：

```go
package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
)

func newEngineBackendForTest(t *testing.T) (*EngineBackend, *engine.WorkspaceManager, string) {
	t.Helper()
	dir := t.TempDir()
	orch, err := engine.New(dir)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{
		{Name: "cat", Bin: "cat", Desc: "回显 stdin"},
		{Name: "sh", Bin: "sh", Desc: "测试用 sh"},
		// 先输出一行让终端判定为就绪，再回显 stdin：新建任务时 daemon 等终端就绪后才投递任务描述。
		{Name: "readycat", Bin: "sh", Args: []string{"-c", "echo agent-ready; exec cat"}, Desc: "先输出一行再回显 stdin"},
	})
	t.Cleanup(wm.CloseAll)
	return NewEngineBackend(wm), wm, dir
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	eventuallyWithin(t, 3*time.Second, what, cond)
}

func eventuallyWithin(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func newCatWorkspace(t *testing.T, wm *engine.WorkspaceManager, dir string) string {
	t.Helper()
	ws, err := wm.Create(engine.CreateWorkspaceRequest{Agent: "cat", Kind: engine.WorkspaceKindLocal, Dir: dir})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return ws.ID
}

func TestEngineBackendSendTextShowsUpInDetail(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)

	if list := b.List(); len(list) != 1 || list[0].WID != wid || list[0].Agent != "cat" || !list[0].Alive {
		t.Fatalf("List 应返回这个工作区: %+v", list)
	}
	if err := b.SendText(wid, "hello-remote"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	eventually(t, "屏幕文字出现 hello-remote", func() bool {
		d, err := b.Detail(wid)
		return err == nil && strings.Contains(d.ScreenText, "hello-remote")
	})
	if err := b.SendKey(wid, "enter", 0); err != nil {
		t.Fatalf("普通按键应可发送: %v", err)
	}

	if _, err := b.Detail("ws-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知工作区应返回 ErrNotFound，实际 %v", err)
	}
	if err := b.SendText("ws-nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知工作区应返回 ErrNotFound，实际 %v", err)
	}
}

func TestEngineBackendPermissionDecisionIsGuarded(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)
	block := func() {
		t.Helper()
		if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: wid, State: engine.AgentStateBlocked, PermissionTool: "Bash", PermissionInput: "ls -la"}); err != nil {
			t.Fatalf("ApplyHookEvent: %v", err)
		}
	}
	block()

	d, err := b.Detail(wid)
	if err != nil || d.Permission == nil || d.Permission.Tool != "Bash" || d.Permission.Input != "ls -la" {
		t.Fatalf("详情应带权限请求: %+v err=%v", d.Permission, err)
	}
	if d.Permission.CanDecide {
		t.Fatal("按键表里没有的 agent 不应显示允许/拒绝")
	}
	if err := b.SendKey(wid, "allow", d.Permission.Seq); !errors.Is(err, ErrBadParams) {
		t.Fatalf("按键表里没有的 agent 应拒绝 allow，实际 %v", err)
	}

	permissionKeys["cat"] = permissionKeySet{allow: []byte("ALLOWED\n"), deny: []byte("DENIED\n")}
	t.Cleanup(func() { delete(permissionKeys, "cat") })

	d, _ = b.Detail(wid)
	if !d.Permission.CanDecide {
		t.Fatal("按键表里有的 agent 应显示允许/拒绝")
	}
	if err := b.SendKey(wid, "allow", d.Permission.Seq+1); !errors.Is(err, ErrStale) {
		t.Fatalf("序号不匹配应返回 ErrStale，实际 %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if cur, _ := b.Detail(wid); strings.Contains(cur.ScreenText, "ALLOWED") {
		t.Fatalf("序号不匹配时终端不应收到按键: %q", cur.ScreenText)
	}
	if err := b.SendKey(wid, "allow", d.Permission.Seq); err != nil {
		t.Fatalf("序号匹配应发送成功: %v", err)
	}
	eventually(t, "终端收到 ALLOWED", func() bool {
		cur, _ := b.Detail(wid)
		return strings.Contains(cur.ScreenText, "ALLOWED")
	})

	block()
	d, _ = b.Detail(wid)
	if err := b.SendKey(wid, "deny", d.Permission.Seq); err != nil {
		t.Fatalf("deny 应发送成功: %v", err)
	}
	eventually(t, "终端收到 DENIED", func() bool {
		cur, _ := b.Detail(wid)
		return strings.Contains(cur.ScreenText, "DENIED")
	})
}

func TestEngineBackendReviewRejectedSendsNoteToAgent(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)

	if err := b.Review(wid, "approved", ""); err != nil {
		t.Fatalf("approved: %v", err)
	}
	if d, _ := b.Detail(wid); d.ReviewState != engine.ReviewApproved {
		t.Fatalf("评审状态应为 approved，实际 %q", d.ReviewState)
	}
	if err := b.Review(wid, "rejected", "请把变量名改成-xyz"); err != nil {
		t.Fatalf("rejected: %v", err)
	}
	eventually(t, "打回意见出现在终端", func() bool {
		d, _ := b.Detail(wid)
		return d.ReviewState == engine.ReviewRejected && strings.Contains(d.ScreenText, "请把变量名改成-xyz")
	})
}

func TestEngineBackendCreateOnlyAcceptsKnownRepoAndAgent(t *testing.T) {
	b, _, _ := newEngineBackendForTest(t)
	opts := b.Options()
	if len(opts.Repos) != 1 || opts.Repos[0].ID == "" || opts.Repos[0].Git {
		t.Fatalf("应列出默认目录（非 git）: %+v", opts.Repos)
	}
	names := map[string]bool{}
	for _, a := range opts.Agents {
		names[a.Name] = true
	}
	if !names["cat"] || !names["sh"] || !names["readycat"] {
		t.Fatalf("应列出可用 agent: %+v", opts.Agents)
	}

	if _, err := b.Create(CreateRequest{RepoID: "/etc", Agent: "cat", Prompt: "x"}); !errors.Is(err, ErrBadParams) {
		t.Fatalf("不能把路径当 repo_id 传进来，实际 %v", err)
	}
	if _, err := b.Create(CreateRequest{RepoID: opts.Repos[0].ID, Agent: "rm", Prompt: "x"}); !errors.Is(err, ErrBadParams) {
		t.Fatalf("未知 agent 应被拒绝，实际 %v", err)
	}
	sum, err := b.Create(CreateRequest{RepoID: opts.Repos[0].ID, Agent: "readycat", Worktree: true, Prompt: "task-from-phone"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if sum.WID == "" || sum.Name != "task-from-phone" {
		t.Fatalf("工作区名应取任务描述第一行: %+v", sum)
	}
	// 出现两次 = 终端回显一次 + 回车后 cat 输出一次，说明任务描述不只是预填，而是已经提交。
	eventuallyWithin(t, 10*time.Second, "任务描述被提交给 agent", func() bool {
		d, err := b.Detail(sum.WID)
		return err == nil && strings.Count(d.ScreenText, "task-from-phone") >= 2
	})
}

func TestEngineBackendSubscribeTranslatesEvents(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	events, unsub := b.Subscribe()
	defer unsub()

	wid := newCatWorkspace(t, wm, dir)
	seen := map[string]bool{}
	wait := func(want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for !seen[want] {
			select {
			case ev := <-events:
				seen[ev.Type] = true
				if ev.Type != "workspace.removed" {
					if s, ok := ev.Data.(WorkspaceSummary); !ok || s.WID != wid {
						t.Fatalf("%s 应携带完整摘要: %#v", ev.Type, ev.Data)
					}
				}
			case <-deadline:
				t.Fatalf("没有等到 %s，已收到 %v", want, seen)
			}
		}
	}
	wait("workspace.added")
	if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: wid, State: engine.AgentStateWorking}); err != nil {
		t.Fatal(err)
	}
	wait("workspace.changed")
	if err := wm.Archive(wid); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	wait("workspace.removed")
}

func TestTruncateDiffAndFirstLine(t *testing.T) {
	text, cut := truncateUTF8(strings.Repeat("好", 100000), maxDiffFileBytes)
	if !cut || len(text) > maxDiffFileBytes {
		t.Fatalf("超过 200 KB 应截断: len=%d cut=%v", len(text), cut)
	}
	if strings.ContainsRune(text, '�') {
		t.Fatal("截断不应切坏 UTF-8 字符")
	}
	if text, cut := truncateUTF8("short", maxDiffFileBytes); cut || text != "short" {
		t.Fatalf("短文本不应截断: %q %v", text, cut)
	}
	if got := firstLine("\n\n  第一行内容  \n第二行", 4); got != "第一行内…" {
		t.Fatalf("firstLine 应取第一条非空行并按字符截断，实际 %q", got)
	}
}

// 同一个目录经符号链接可以有两种写法（macOS 上 /tmp 就是指向 /private/tmp 的链接），
// 仓库列表里只能出现一次。
func TestEngineBackendOptionsDedupesSymlinkedRepos(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real-repo")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link-repo")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	orch, err := engine.New(link)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{{Name: "cat", Bin: "cat", Desc: "回显 stdin"}})
	t.Cleanup(wm.CloseAll)
	if _, err := wm.Create(engine.CreateWorkspaceRequest{Agent: "cat", Kind: engine.WorkspaceKindLocal, Dir: realDir}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	b := NewEngineBackend(wm)
	repos := b.Options().Repos
	if len(repos) != 1 {
		t.Fatalf("同一个目录只应列出一次，实际 %+v", repos)
	}
	if _, err := b.Create(CreateRequest{RepoID: repos[0].ID, Agent: "cat", Prompt: "x"}); err != nil {
		t.Fatalf("用列表里的仓库应能新建任务: %v", err)
	}
}
```

Run: `go test -count=1 ./remote/ -run 'TestEngineBackend|TestTruncateDiff'`
Expected: FAIL，`undefined: NewEngineBackend` 等。

- [ ] **Step 3: 实现 `remote/engine_backend.go`**

```go
package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/echoVic/hivetty/engine"
)

const (
	maxDiffFileBytes   = 200 << 10
	screenTextLines    = 200
	eventCoalesceEvery = 200 * time.Millisecond
)

type permissionKeySet struct {
	allow, deny []byte
}

// permissionKeys 是各 agent 权限确认提示的应答按键。只收录逐一实测过的 agent：
// 表里没有的 agent，手机上不显示「允许 / 拒绝」，只显示权限内容。
var permissionKeys = map[string]permissionKeySet{}

var plainKeyBytes = map[string]string{
	"enter": "\r", "esc": "\x1b", "up": "\x1b[A", "down": "\x1b[B", "ctrl-c": "\x03",
}

// EngineBackend 用 engine.WorkspaceManager 实现 Backend。
type EngineBackend struct {
	wm *engine.WorkspaceManager
}

func NewEngineBackend(wm *engine.WorkspaceManager) *EngineBackend {
	return &EngineBackend{wm: wm}
}

// truncateUTF8 把 s 裁到最多 max 字节且不切断字符。
func truncateUTF8(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut, true
}

// firstLine 取第一条非空行，超过 maxRunes 个字符时截断并加省略号。
func firstLine(s string, maxRunes int) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > maxRunes {
			return string(r[:maxRunes]) + "…"
		}
		return line
	}
	return ""
}

func agentKey(info engine.WorkspaceInfo) string {
	if a := strings.TrimSpace(info.DetectedAgent); a != "" {
		return strings.ToLower(a)
	}
	return strings.ToLower(strings.TrimSpace(info.Agent))
}

func (b *EngineBackend) summarize(ws *engine.Workspace) (WorkspaceSummary, engine.WorkspaceInfo, string, *engine.PermissionRequest) {
	info := ws.Info()
	lastMsg, perm := ws.AgentReply()
	repo := info.RepoRoot
	if repo == "" {
		repo = info.Dir
	}
	last := firstLine(lastMsg, 120)
	if last == "" && info.LastNotify != nil {
		last = firstLine(info.LastNotify.Body, 120)
	}
	return WorkspaceSummary{
		WID: info.ID, Name: info.Name, Repo: filepath.Base(repo), Branch: info.Branch, Agent: info.Agent,
		State: info.AgentState, StateDetail: info.StateReason.Detail, StateAt: info.StateReason.At,
		LastLine: last, DiffAdd: info.DiffAdd, DiffDel: info.DiffDel,
		ReviewState: info.ReviewState, Alive: info.Alive,
	}, info, lastMsg, perm
}

func (b *EngineBackend) get(wid string) (*engine.Workspace, error) {
	ws, err := b.wm.Get(wid)
	if err != nil {
		return nil, ErrNotFound
	}
	return ws, nil
}

// liveMain 返回工作区，并确认主终端还活着。
func (b *EngineBackend) liveMain(wid string) (*engine.Workspace, error) {
	ws, err := b.get(wid)
	if err != nil {
		return nil, err
	}
	term, err := ws.Terminal("")
	if err != nil {
		return nil, ErrTerminalExited
	}
	if exited, _ := term.PTY.Exited(); exited {
		return nil, ErrTerminalExited
	}
	return ws, nil
}

func (b *EngineBackend) List() []WorkspaceSummary {
	all := b.wm.List()
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	out := make([]WorkspaceSummary, 0, len(all))
	for _, ws := range all {
		sum, _, _, _ := b.summarize(ws)
		out = append(out, sum)
	}
	return out
}

func (b *EngineBackend) Detail(wid string) (WorkspaceDetail, error) {
	ws, err := b.get(wid)
	if err != nil {
		return WorkspaceDetail{}, err
	}
	sum, info, lastMsg, perm := b.summarize(ws)
	text, err := b.wm.ScreenText(wid, "", screenTextLines)
	if err != nil {
		return WorkspaceDetail{}, err
	}
	d := WorkspaceDetail{WorkspaceSummary: sum, LastMessage: lastMsg, ScreenText: text}
	if perm != nil {
		_, can := permissionKeys[agentKey(info)]
		d.Permission = &PermissionView{Seq: perm.Seq, Tool: perm.Tool, Input: perm.Input, CanDecide: can}
	}
	return d, nil
}

type repoEntry struct {
	RepoOption
	path string
}

func repoID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:6])
}

// repoEntries 列出手机上可选的仓库：daemon 的默认目录，加上现有工作区用过的仓库。
func (b *EngineBackend) repoEntries() []repoEntry {
	seen := map[string]bool{}
	var out []repoEntry
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		// 同一个目录经符号链接可以有多种写法（macOS 的 /tmp 与 /private/tmp），按解析后的真实路径去重。
		key := p
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			key = resolved
		}
		if seen[key] {
			return
		}
		seen[key] = true
		_, isGit := engine.DetectMainGitRoot(p)
		out = append(out, repoEntry{RepoOption: RepoOption{ID: repoID(key), Name: filepath.Base(p), Git: isGit}, path: p})
	}
	add(b.wm.Orchestrator().RepoDir())
	for _, ws := range b.wm.List() {
		if ws.RepoRoot != "" {
			add(ws.RepoRoot)
		} else if ws.Kind == engine.WorkspaceKindLocal {
			add(ws.Dir)
		}
	}
	return out
}

func (b *EngineBackend) Options() Options {
	opts := Options{Agents: []AgentOption{}, Repos: []RepoOption{}}
	for _, a := range b.wm.Agents() {
		if !a.Available {
			continue
		}
		label := a.DisplayName
		if label == "" {
			label = a.Name
		}
		opts.Agents = append(opts.Agents, AgentOption{Name: a.Name, Label: label})
	}
	for _, r := range b.repoEntries() {
		opts.Repos = append(opts.Repos, r.RepoOption)
	}
	return opts
}

func (b *EngineBackend) Create(req CreateRequest) (WorkspaceSummary, error) {
	var repo *repoEntry
	for _, r := range b.repoEntries() {
		if r.ID == req.RepoID {
			r := r
			repo = &r
			break
		}
	}
	if repo == nil {
		return WorkspaceSummary{}, fmt.Errorf("%w: 未知仓库", ErrBadParams)
	}
	known := false
	for _, a := range b.wm.Agents() {
		if a.Name == req.Agent && a.Available {
			known = true
		}
	}
	if !known {
		return WorkspaceSummary{}, fmt.Errorf("%w: 未知 agent", ErrBadParams)
	}
	kind := engine.WorkspaceKindLocal
	if req.Worktree && repo.Git {
		kind = engine.WorkspaceKindWorktree
	}
	ws, err := b.wm.Create(engine.CreateWorkspaceRequest{
		Name: firstLine(req.Prompt, 40), Agent: req.Agent, Kind: kind, Dir: repo.path,
		// 远程派任务没有人在终端前按回车，所以预填后直接提交。
		Prompt: req.Prompt, SubmitPrompt: true,
	})
	if err != nil {
		return WorkspaceSummary{}, err
	}
	sum, _, _, _ := b.summarize(ws)
	return sum, nil
}

func (b *EngineBackend) SendText(wid, text string) error {
	if _, err := b.liveMain(wid); err != nil {
		return err
	}
	return b.wm.Input(wid, "", engine.InputRequest{Data: text, Paste: true, Submit: true})
}

func (b *EngineBackend) SendKey(wid, key string, permissionSeq uint64) error {
	ws, err := b.liveMain(wid)
	if err != nil {
		return err
	}
	if key == "allow" || key == "deny" {
		set, ok := permissionKeys[agentKey(ws.Info())]
		if !ok {
			return fmt.Errorf("%w: 这个 agent 不支持在手机上直接应答", ErrBadParams)
		}
		keys := set.allow
		if key == "deny" {
			keys = set.deny
		}
		if err := b.wm.SendPermissionKeys(wid, permissionSeq, keys); err != nil {
			if errors.Is(err, engine.ErrPermissionStale) {
				return ErrStale
			}
			return err
		}
		return nil
	}
	data, ok := plainKeyBytes[key]
	if !ok {
		if len(key) != 1 || key[0] < '1' || key[0] > '9' {
			return fmt.Errorf("%w: 不支持的按键", ErrBadParams)
		}
		data = key
	}
	return b.wm.Input(wid, "", engine.InputRequest{Data: data})
}

func (b *EngineBackend) Diff(wid string) (DiffView, error) {
	if _, err := b.get(wid); err != nil {
		return DiffView{}, err
	}
	res, err := b.wm.Diff(wid)
	if err != nil {
		return DiffView{}, err
	}
	view := DiffView{Files: make([]DiffFileView, 0, len(res.Files)), Add: res.Add, Del: res.Del, Err: res.Err}
	for _, f := range res.Files {
		text, cut := truncateUTF8(f.Content, maxDiffFileBytes)
		view.Files = append(view.Files, DiffFileView{Path: f.Path, Add: f.Add, Del: f.Del, Text: text, Truncated: cut})
	}
	return view, nil
}

func (b *EngineBackend) Review(wid, verdict, note string) error {
	if _, err := b.get(wid); err != nil {
		return err
	}
	if verdict == "rejected" {
		// 先确认能把意见送达，再改评审状态：终端已退出时不留下一个 agent 永远收不到的「已打回」。
		if _, err := b.liveMain(wid); err != nil {
			return err
		}
	}
	if _, err := b.wm.SetReview(wid, verdict, note); err != nil {
		return err
	}
	if verdict == "rejected" {
		if _, err := b.wm.SendBack(wid, nil, note, true); err != nil {
			return err
		}
	}
	return nil
}

// Subscribe 把 daemon 事件翻译成三种协议事件，并把同一工作区的连续变化合并成每 200ms 一条，
// 每条都携带当时最新的完整摘要。
func (b *EngineBackend) Subscribe() (<-chan Event, func()) {
	src, unsub := b.wm.SubscribeEvents()
	out := make(chan Event, 64)
	done := make(chan struct{})
	go func() {
		defer close(out)
		tick := time.NewTicker(eventCoalesceEvery)
		defer tick.Stop()
		pending := map[string]bool{}
		var order []string
		emit := func(ev Event) bool {
			select {
			case out <- ev:
				return true
			case <-done:
				return false
			}
		}
		summary := func(wid string) (WorkspaceSummary, bool) {
			ws, err := b.wm.Get(wid)
			if err != nil {
				return WorkspaceSummary{}, false
			}
			sum, _, _, _ := b.summarize(ws)
			return sum, true
		}
		for {
			select {
			case <-done:
				return
			case ev, ok := <-src:
				if !ok {
					return
				}
				switch {
				case ev.WorkspaceID == "":
				case ev.Type == engine.EventWorkspaceArchived:
					delete(pending, ev.WorkspaceID)
					if !emit(Event{Type: "workspace.removed", Data: map[string]string{"wid": ev.WorkspaceID}}) {
						return
					}
				case ev.Type == engine.EventWorkspaceCreated:
					if sum, ok := summary(ev.WorkspaceID); ok && !emit(Event{Type: "workspace.added", Data: sum}) {
						return
					}
				case !pending[ev.WorkspaceID]:
					pending[ev.WorkspaceID] = true
					order = append(order, ev.WorkspaceID)
				}
			case <-tick.C:
				for _, wid := range order {
					if !pending[wid] {
						continue
					}
					if sum, ok := summary(wid); ok && !emit(Event{Type: "workspace.changed", Data: sum}) {
						return
					}
				}
				pending, order = map[string]bool{}, nil
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() {
			close(done)
			unsub()
		})
	}
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 -race ./remote/ && go test -count=1 ./engine/`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add remote/engine_backend.go remote/engine_backend_test.go engine/workspace.go engine/workspace_test.go
git commit -m "feat(remote): implement backend on top of the workspace manager"
```

---
### Task 7: 网关（监听、配对接口、WebSocket、防护）

**Files:**
- Create: `remote/gateway.go`、`remote/web/index.html`
- Test: `remote/gateway_test.go`

**Interfaces:**
- Consumes: Task 3 的 `Store`；Task 4 的 `Conn`、`Serve`、`ServeOptions`；Task 5 的 `Backend`、`Handlers`；测试用 Task 5 的 `fakeBackend`。
- Produces:
  - `func remote.Start(ctx context.Context, store *Store, backend Backend, version string) *Gateway`
  - `func (g *Gateway) Apply()`（配置变更后立即重新对齐监听）
  - `func (g *Gateway) Addr() string`（实际监听地址，未监听时为空）
  - `func (g *Gateway) ListenError() string`
  - `g.retryEvery time.Duration` 字段（测试可缩短）
  - HTTP 接口：`GET /`（静态文件）、`POST /pair`、`GET /ws`

- [ ] **Step 1: 创建页面外壳**

创建 `remote/web/index.html`（样式与脚本文件在 Task 9 创建）：

```html
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="color-scheme" content="light dark">
<meta name="apple-mobile-web-app-capable" content="yes">
<title>Hivetty 远程控制台</title>
<link rel="icon" href="data:,">
<link rel="manifest" href="manifest.webmanifest">
<link rel="stylesheet" href="app.css">
</head>
<body>
<div id="app"></div>
<script src="app.js"></script>
</body>
</html>
```

- [ ] **Step 2: 写失败的测试**

创建 `remote/gateway_test.go`：

```go
package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type testGateway struct {
	g     *Gateway
	store *Store
	fb    *fakeBackend
	base  string // http://127.0.0.1:port
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// startTestGateway 在 127.0.0.1 的随机端口上启动网关（Port 0 表示由系统分配）。
func startTestGateway(t *testing.T) *testGateway {
	t.Helper()
	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	if err := store.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port = true, "127.0.0.1", 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fb := newFakeBackend()
	g := Start(ctx, store, fb, "0.4.0-test")
	waitUntil(t, "网关开始监听", func() bool { return g.Addr() != "" })
	return &testGateway{g: g, store: store, fb: fb, base: "http://" + g.Addr()}
}

func (tg *testGateway) pair(t *testing.T) (deviceID, token string) {
	t.Helper()
	code, _, err := tg.store.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"code": code, "device_name": "测试手机"})
	resp, err := http.Post(tg.base+"/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("配对应成功，实际 %d %s", resp.StatusCode, b)
	}
	var out struct {
		DeviceID string `json:"device_id"`
		Token    string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.DeviceID, out.Token
}

func (tg *testGateway) dial(t *testing.T, header http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return websocket.Dial(ctx, "ws://"+tg.g.Addr()+"/ws", &websocket.DialOptions{HTTPHeader: header})
}

func readMsg(t *testing.T, c *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var msg map[string]any
	if err := wsjson.Read(ctx, c, &msg); err != nil {
		t.Fatalf("读取服务端消息失败: %v", err)
	}
	return msg
}

func writeMsg(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, c, v); err != nil {
		t.Fatalf("发送失败: %v", err)
	}
}

func TestGatewayPairHandshakeRequestAndEvent(t *testing.T) {
	tg := startTestGateway(t)
	deviceID, token := tg.pair(t)
	if deviceID == "" || token == "" {
		t.Fatal("配对应返回设备 ID 与 token")
	}

	c, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.CloseNow()
	writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": token, "features": []string{}})
	ready := readMsg(t, c)
	server, _ := ready["server"].(map[string]any)
	if ready["type"] != "ready" || server["version"] != "0.4.0-test" {
		t.Fatalf("握手应成功: %v", ready)
	}

	writeMsg(t, c, map[string]any{"id": 1, "method": "workspaces.list"})
	res := readMsg(t, c)
	list, _ := res["result"].([]any)
	if res["id"] != float64(1) || len(list) != 1 {
		t.Fatalf("应返回工作区列表: %v", res)
	}

	tg.fb.events <- Event{Type: "workspace.changed", Data: WorkspaceSummary{WID: "ws-1", State: "blocked"}}
	push := readMsg(t, c)
	data, _ := push["data"].(map[string]any)
	if push["event"] != "workspace.changed" || data["state"] != "blocked" {
		t.Fatalf("应收到推送: %v", push)
	}
}

func TestGatewayRevokeClosesLiveConnection(t *testing.T) {
	tg := startTestGateway(t)
	deviceID, token := tg.pair(t)
	c, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": token})
	readMsg(t, c)

	if err := tg.store.Revoke(deviceID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var msg map[string]any
	if err := wsjson.Read(ctx, c, &msg); err == nil {
		t.Fatalf("吊销后连接应被关闭，却读到 %v", msg)
	}

	c2, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.CloseNow()
	writeMsg(t, c2, map[string]any{"type": "hello", "v": 1, "token": token})
	if msg := readMsg(t, c2); msg["code"] != CodeUnauthorized {
		t.Fatalf("吊销后的 token 应被拒绝: %v", msg)
	}
}

func TestGatewayRejectsForeignHostAndOrigin(t *testing.T) {
	tg := startTestGateway(t)

	req, _ := http.NewRequest(http.MethodGet, tg.base+"/", nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("Host 不在允许范围应返回 403，实际 %d", resp.StatusCode)
	}

	code, _, _ := tg.store.NewPairingCode()
	body, _ := json.Marshal(map[string]string{"code": code})
	preq, _ := http.NewRequest(http.MethodPost, tg.base+"/pair", bytes.NewReader(body))
	preq.Header.Set("Origin", "http://evil.example")
	presp, err := http.DefaultClient.Do(preq)
	if err != nil {
		t.Fatal(err)
	}
	presp.Body.Close()
	if presp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨源配对应返回 403，实际 %d", presp.StatusCode)
	}
	if len(tg.store.Snapshot().Devices) != 0 {
		t.Fatal("跨源配对不应产生设备")
	}

	_, wresp, err := tg.dial(t, http.Header{"Origin": []string{"http://evil.example"}})
	if err == nil {
		t.Fatal("跨源 WebSocket 应被拒绝")
	}
	if wresp == nil || wresp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨源 WebSocket 应返回 403，实际 %+v", wresp)
	}

	same, _, err := tg.dial(t, http.Header{"Origin": []string{tg.base}})
	if err != nil {
		t.Fatalf("同源 WebSocket 应被接受: %v", err)
	}
	same.CloseNow()
}

func TestGatewayAllowsConfiguredHostname(t *testing.T) {
	tg := startTestGateway(t)
	if err := tg.store.Update(func(c *Config) error { c.Hostnames = []string{"mac.tailnet.ts.net"}; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"mac.tailnet.ts.net", "MAC.tailnet.ts.net:443"} {
		req, _ := http.NewRequest(http.MethodGet, tg.base+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("白名单里的主机名 %s 应被接受，实际 %d", host, resp.StatusCode)
		}
	}
}

func TestGatewayServesShellWithSecurityHeaders(t *testing.T) {
	tg := startTestGateway(t)
	resp, err := http.Get(tg.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `<script src="app.js"></script>`) {
		t.Fatalf("应返回页面外壳: %d %s", resp.StatusCode, body)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "connect-src 'self' ws://" + tg.g.Addr(), "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP 缺少 %q: %s", want, csp)
		}
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("缺少安全响应头: %v", resp.Header)
	}
}

func TestGatewayRateLimitsPairingAndAuthFailures(t *testing.T) {
	tg := startTestGateway(t)
	post := func() int {
		resp, err := http.Post(tg.base+"/pair", "application/json", strings.NewReader(`{"code":"wrong"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; i < 5; i++ {
		if got := post(); got != http.StatusForbidden {
			t.Fatalf("第 %d 次错误配对应返回 403，实际 %d", i+1, got)
		}
	}
	if got := post(); got != http.StatusTooManyRequests {
		t.Fatalf("每分钟第 6 次配对应返回 429，实际 %d", got)
	}

	for i := 0; i < 10; i++ {
		c, _, err := tg.dial(t, nil)
		if err != nil {
			t.Fatalf("第 %d 次握手前的连接应被接受: %v", i+1, err)
		}
		writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": "wrong"})
		readMsg(t, c)
		c.CloseNow()
	}
	_, resp, err := tg.dial(t, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("连续 10 次握手失败后应拒绝新连接，err=%v resp=%+v", err, resp)
	}
}

func TestGatewayRetriesBindAndStopsWhenDisabled(t *testing.T) {
	occupier, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := occupier.Addr().(*net.TCPAddr).Port

	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	_ = store.Update(func(c *Config) error { c.Enabled, c.BindAddr, c.Port = true, "127.0.0.1", port; return nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := newGateway(store, newFakeBackend(), "t")
	g.retryEvery = 40 * time.Millisecond
	go g.run(ctx)

	waitUntil(t, "端口被占用时报告失败原因", func() bool { return g.ListenError() != "" })
	if g.Addr() != "" {
		t.Fatal("绑定失败时不应报告监听地址")
	}
	occupier.Close()
	waitUntil(t, "端口释放后自动恢复", func() bool { return g.Addr() == "127.0.0.1:"+strconv.Itoa(port) })
	if g.ListenError() != "" {
		t.Fatalf("恢复后应清空失败原因: %q", g.ListenError())
	}

	_ = store.Update(func(c *Config) error { c.Enabled = false; return nil })
	g.Apply()
	waitUntil(t, "关闭后停止监听", func() bool { return g.Addr() == "" })
	if _, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 300*time.Millisecond); err == nil {
		t.Fatal("关闭远程访问后端口不应再可连")
	}
}
```

Run: `go test -count=1 ./remote/ -run TestGateway`
Expected: FAIL，`undefined: Start`、`undefined: newGateway` 等。

- [ ] **Step 3: 实现 `remote/gateway.go`**

```go
package remote

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

//go:embed web
var webFS embed.FS

const (
	defaultRetryEvery = 10 * time.Second
	wsReadLimit       = 128 << 10 // 协议层再按 64 KB 返回 too_large；这里只防止超大帧占内存
	pairBodyLimit     = 4 << 10
)

// hitLimiter 按 key 统计滑动窗口内的次数。
type hitLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newHitLimiter(max int, window time.Duration) *hitLimiter {
	return &hitLimiter{max: max, window: window, hits: map[string][]time.Time{}}
}

func (l *hitLimiter) countLocked(key string, now time.Time) int {
	kept := l.hits[key][:0]
	for _, at := range l.hits[key] {
		if now.Sub(at) < l.window {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.hits, key)
	} else {
		l.hits[key] = kept
	}
	return len(kept)
}

// allow 记一次并返回是否仍在限额内。
func (l *hitLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.countLocked(key, now) >= l.max {
		return false
	}
	l.hits[key] = append(l.hits[key], now)
	return true
}

func (l *hitLimiter) hit(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits[key] = append(l.hits[key], time.Now())
}

func (l *hitLimiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.countLocked(key, time.Now()) >= l.max
}

func (l *hitLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

// connRegistry 记录每台设备的现有连接，吊销设备时用来立即断开。
type connRegistry struct {
	mu    sync.Mutex
	next  int
	byDev map[string]map[int]func()
}

func (r *connRegistry) add(dev Device, closeConn func()) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byDev == nil {
		r.byDev = map[string]map[int]func(){}
	}
	if r.byDev[dev.ID] == nil {
		r.byDev[dev.ID] = map[int]func(){}
	}
	r.next++
	id := r.next
	r.byDev[dev.ID][id] = closeConn
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.byDev[dev.ID], id)
	}
}

func (r *connRegistry) closeDevice(deviceID string) {
	r.mu.Lock()
	closers := make([]func(), 0, len(r.byDev[deviceID]))
	for _, fn := range r.byDev[deviceID] {
		closers = append(closers, fn)
	}
	r.mu.Unlock()
	for _, fn := range closers {
		fn()
	}
}

// wsConn 把 WebSocket 适配成协议层的 Conn。
type wsConn struct{ c *websocket.Conn }

func (w *wsConn) ReadJSON(ctx context.Context, v any) error  { return wsjson.Read(ctx, w.c, v) }
func (w *wsConn) WriteJSON(ctx context.Context, v any) error { return wsjson.Write(ctx, w.c, v) }
func (w *wsConn) Close(reason string) error {
	return w.c.Close(websocket.StatusNormalClosure, reason)
}

// Gateway 是远程访问的 HTTP/WebSocket 网关。它按配置监听一个地址；
// 绑定失败不影响 daemon，定时重试直到成功。
type Gateway struct {
	store      *Store
	backend    Backend
	version    string
	reg        *connRegistry
	pairLimit  *hitLimiter
	authLimit  *hitLimiter
	retryEvery time.Duration
	wake       chan struct{}

	mu        sync.Mutex
	srv       *http.Server
	stopConns context.CancelFunc
	wantAddr  string
	listenOn  string
	listenErr string
}

func newGateway(store *Store, backend Backend, version string) *Gateway {
	g := &Gateway{
		store: store, backend: backend, version: version,
		reg:        &connRegistry{},
		pairLimit:  newHitLimiter(5, time.Minute),
		authLimit:  newHitLimiter(10, time.Minute),
		retryEvery: defaultRetryEvery,
		wake:       make(chan struct{}, 1),
	}
	store.OnRevoke(g.reg.closeDevice)
	return g
}

// Start 创建网关并在后台按配置维持监听，ctx 取消时关闭。
func Start(ctx context.Context, store *Store, backend Backend, version string) *Gateway {
	g := newGateway(store, backend, version)
	go g.run(ctx)
	return g
}

// Apply 让网关立即按最新配置重新对齐监听状态。
func (g *Gateway) Apply() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// Addr 返回实际监听地址（host:port），未监听时为空。
func (g *Gateway) Addr() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listenOn
}

// ListenError 返回最近一次绑定失败的原因，正常时为空。
func (g *Gateway) ListenError() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listenErr
}

func (g *Gateway) run(ctx context.Context) {
	tick := time.NewTicker(g.retryEvery)
	defer tick.Stop()
	for {
		g.reconcile()
		select {
		case <-ctx.Done():
			g.stop()
			return
		case <-g.wake:
		case <-tick.C:
		}
	}
}

func (g *Gateway) reconcile() {
	cfg := g.store.Snapshot()
	want := ""
	if cfg.Enabled && cfg.BindAddr != "" {
		want = net.JoinHostPort(cfg.BindAddr, strconv.Itoa(cfg.Port))
	}
	g.mu.Lock()
	running, cur := g.srv != nil, g.wantAddr
	g.mu.Unlock()
	if running && cur == want {
		return
	}
	if running {
		g.stop()
	}
	if want == "" {
		g.mu.Lock()
		g.listenErr = ""
		g.mu.Unlock()
		return
	}
	ln, err := net.Listen("tcp", want)
	if err != nil {
		g.mu.Lock()
		g.listenErr = err.Error()
		g.mu.Unlock()
		return
	}
	connCtx, stopConns := context.WithCancel(context.Background())
	srv := &http.Server{Handler: g.handler(connCtx), ReadHeaderTimeout: 5 * time.Second}
	g.mu.Lock()
	g.srv, g.stopConns, g.wantAddr, g.listenOn, g.listenErr = srv, stopConns, want, ln.Addr().String(), ""
	g.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
}

func (g *Gateway) stop() {
	g.mu.Lock()
	srv, stopConns := g.srv, g.stopConns
	g.srv, g.stopConns, g.wantAddr, g.listenOn = nil, nil, "", ""
	g.mu.Unlock()
	if srv == nil {
		return
	}
	stopConns() // WebSocket 连接已被劫持，Shutdown 管不到，靠取消它们的 ctx 来断开
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func (g *Gateway) handler(connCtx context.Context) http.Handler {
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err) // 内嵌目录缺失属于构建错误
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("POST /pair", g.handlePair)
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) { g.handleWS(connCtx, w, r) })

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.hostAllowed(r.Host) {
			http.Error(w, "Host not allowed", http.StatusForbidden)
			return
		}
		h := w.Header()
		// r.Host 已通过白名单校验，可以安全地写进 CSP；显式列出 ws/wss 是因为旧版 Safari 的 'self' 不含 WebSocket。
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' ws://"+r.Host+" wss://"+r.Host+
			"; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// hostAllowed 只接受实际监听地址，以及配置的主机名白名单（带不带端口都行）。挡住 DNS 重绑定。
func (g *Gateway) hostAllowed(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if host == strings.ToLower(g.Addr()) {
		return true
	}
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	for _, allowed := range g.store.Snapshot().Hostnames {
		if name == strings.ToLower(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

// sameOrigin 要求带 Origin 的请求必须与 Host 同源。浏览器的跨站请求一定带 Origin；
// 不带 Origin 的是非浏览器客户端，它们本来就能伪造任何请求头，靠 token 把关。
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *Gateway) handlePair(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if !g.pairLimit.allow(clientIP(r)) {
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"error": CodeRateLimited})
		return
	}
	var body struct {
		Code       string `json:"code"`
		DeviceName string `json:"device_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, pairBodyLimit)).Decode(&body); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": CodeBadParams})
		return
	}
	dev, token, err := g.store.Redeem(body.Code, body.DeviceName)
	if err != nil {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "pairing_invalid"})
		return
	}
	writeJSONStatus(w, http.StatusOK, map[string]string{"device_id": dev.ID, "token": token})
}

func (g *Gateway) handleWS(connCtx context.Context, w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if g.authLimit.blocked(ip) {
		http.Error(w, CodeRateLimited, http.StatusTooManyRequests)
		return
	}
	// Origin 已由 sameOrigin 校验，这里关掉库自带的检查，避免两套规则不一致。
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(wsReadLimit)
	_ = Serve(connCtx, &wsConn{c: c}, ServeOptions{
		Auth:          g.store.Authenticate,
		Dispatcher:    &Handlers{Backend: g.backend},
		Subscribe:     g.backend.Subscribe,
		ServerVersion: g.version,
		OnAuthResult: func(ok bool) {
			if ok {
				g.authLimit.reset(ip)
			} else {
				g.authLimit.hit(ip)
			}
		},
		OnAuthed: g.reg.add,
	})
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 -race ./remote/`
Expected: PASS。`TestGatewayRateLimitsPairingAndAuthFailures` 里所有请求都来自 `127.0.0.1`，共用同一个限速 key，这是有意的。

- [ ] **Step 5: 提交**

```bash
git add remote/gateway.go remote/gateway_test.go remote/web/index.html
git commit -m "feat(remote): add gateway with pairing endpoint, websocket and request guards"
```

---

### Task 8: 本机管理接口、daemon 接入与客户端

**Files:**
- Create: `remote/local_api.go`、`client/remote.go`
- Modify: `server/workspaces.go:802-810`（`NewStandaloneMux`）
- Modify: `daemon_bootstrap.go`（`runDaemonMode`、`startEmbeddedDaemon`）
- Modify: `cmd/hivettyd/main.go:137-150`
- Test: `remote/local_api_test.go`、`client/remote_test.go`

**Interfaces:**
- Consumes: Task 3 的 `Store`、`DefaultConfigPath`、`DefaultPort`；Task 6 的 `NewEngineBackend`；Task 7 的 `Start`、`Gateway`。
- Produces:
  - `type remote.Status`、`DeviceView`、`AddressOption`、`Pairing`（JSON 字段见代码）
  - `func (g *Gateway) Status() Status`
  - `func (g *Gateway) Configure(enabled bool, bindAddr string, port int, hostnames []string) error`
  - `func (g *Gateway) NewPairing() (Pairing, error)`
  - `func (g *Gateway) RegisterLocalRoutes(mux *http.ServeMux)`
  - `func remote.StartForDaemon(ctx context.Context, wm *engine.WorkspaceManager, listenAddr, version string) *Gateway`
  - `func server.NewStandaloneMux(orch *engine.Orchestrator, wm *engine.WorkspaceManager, extra ...func(*http.ServeMux)) http.Handler`
  - `client.RemoteStatus`、`RemoteDevice`、`RemoteAddress`、`RemoteUpdate`、`RemotePairing` 类型
  - `func (c *client.Client) RemoteStatus() (RemoteStatus, error)`、`UpdateRemote(RemoteUpdate) (RemoteStatus, error)`、`CreateRemotePairing() (RemotePairing, error)`、`RevokeRemoteDevice(id string) error`

- [ ] **Step 1: 写失败的测试**

创建 `remote/local_api_test.go`：

```go
package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newLocalAPI(t *testing.T) (*Gateway, *httptest.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g := Start(ctx, OpenStore(filepath.Join(t.TempDir(), "remote.json")), newFakeBackend(), "t")
	mux := http.NewServeMux()
	g.RegisterLocalRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return g, srv
}

func doJSON(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rd)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
	}
	return resp.StatusCode
}

func TestLocalAPIEnablePairAndRevoke(t *testing.T) {
	g, srv := newLocalAPI(t)
	base := srv.URL + "/api/v1/remote"

	var st Status
	if code := doJSON(t, http.MethodGet, base, nil, &st); code != http.StatusOK || st.Enabled || st.Listening {
		t.Fatalf("初始应为关闭: code=%d %+v", code, st)
	}
	if st.Devices == nil || st.Addresses == nil || st.Hostnames == nil {
		t.Fatalf("列表字段应是空数组而不是 null: %+v", st)
	}

	if code := doJSON(t, http.MethodPost, base+"/pairing", nil, nil); code != http.StatusConflict {
		t.Fatalf("未开启时不能生成配对码，实际 %d", code)
	}

	port := freePort(t)
	if code := doJSON(t, http.MethodPut, base, map[string]any{"enabled": true, "bind_addr": "127.0.0.1", "port": port}, &st); code != http.StatusOK {
		t.Fatalf("开启应成功，实际 %d", code)
	}
	waitUntil(t, "网关按新配置开始监听", func() bool { return g.Addr() != "" })
	doJSON(t, http.MethodGet, base, nil, &st)
	if !st.Enabled || !st.Listening || st.Port != port || st.BindAddr != "127.0.0.1" {
		t.Fatalf("状态应反映已开启并监听: %+v", st)
	}

	var p Pairing
	if code := doJSON(t, http.MethodPost, base+"/pairing", nil, &p); code != http.StatusOK {
		t.Fatalf("生成配对码应成功，实际 %d", code)
	}
	if !strings.HasPrefix(p.URL, "http://"+g.Addr()+"/#pair=") || !strings.Contains(p.URL, "&pk=") || p.ExpiresAt.IsZero() {
		t.Fatalf("配对 URL 不符合预期: %+v", p)
	}
	code := strings.TrimPrefix(strings.SplitN(p.URL, "&pk=", 2)[0], "http://"+g.Addr()+"/#pair=")
	dev, _, err := g.store.Redeem(code, "手机")
	if err != nil {
		t.Fatalf("URL 里的配对码应可用: %v", err)
	}

	doJSON(t, http.MethodGet, base, nil, &st)
	if len(st.Devices) != 1 || st.Devices[0].ID != dev.ID || st.Devices[0].Name != "手机" {
		t.Fatalf("状态应列出已配对设备: %+v", st.Devices)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "token") || strings.Contains(string(raw), "private_key") {
		t.Fatalf("状态里不应出现 token 哈希或私钥: %s", raw)
	}

	if code := doJSON(t, http.MethodDelete, base+"/devices/"+dev.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("吊销应成功，实际 %d", code)
	}
	if code := doJSON(t, http.MethodDelete, base+"/devices/"+dev.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("重复吊销应返回 404，实际 %d", code)
	}
}

func TestLocalAPIValidatesConfig(t *testing.T) {
	_, srv := newLocalAPI(t)
	base := srv.URL + "/api/v1/remote"
	for name, body := range map[string]map[string]any{
		"监听所有网卡":  {"enabled": true, "bind_addr": "0.0.0.0", "port": 18190},
		"不是 IP":   {"enabled": true, "bind_addr": "mac.local", "port": 18190},
		"开启但没选地址": {"enabled": true, "bind_addr": "", "port": 18190},
		"特权端口":    {"enabled": true, "bind_addr": "127.0.0.1", "port": 80},
		"非法主机名":   {"enabled": false, "bind_addr": "", "hostnames": []string{"bad host!"}},
	} {
		if code := doJSON(t, http.MethodPut, base, body, nil); code != http.StatusBadRequest {
			t.Fatalf("%s 应返回 400，实际 %d", name, code)
		}
	}
}

func TestLocalAPIRejectsNonLoopbackAndBrowserOrigins(t *testing.T) {
	g, _ := newLocalAPI(t)
	mux := http.NewServeMux()
	g.RegisterLocalRoutes(mux)

	remoteReq := httptest.NewRequest(http.MethodGet, "/api/v1/remote", nil)
	remoteReq.RemoteAddr = "100.100.1.2:5555"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, remoteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非回环来源应被拒绝，实际 %d", rec.Code)
	}

	browserReq := httptest.NewRequest(http.MethodPost, "/api/v1/remote/pairing", nil)
	browserReq.RemoteAddr = "127.0.0.1:5555"
	browserReq.Header.Set("Origin", "http://evil.example")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, browserReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("带 Origin 的请求（来自网页）应被拒绝，实际 %d", rec.Code)
	}
}

func TestClassifyIP(t *testing.T) {
	for ip, want := range map[string]string{
		"100.64.0.1": "tailscale", "100.127.255.254": "tailscale", "100.128.0.1": "other",
		"192.168.1.8": "lan", "10.0.0.3": "lan", "172.16.5.5": "lan", "8.8.8.8": "other",
	} {
		if got := classifyIP(net.ParseIP(ip)); got != want {
			t.Fatalf("classifyIP(%s) = %q，期望 %q", ip, got, want)
		}
	}
}
```

Run: `go test -count=1 ./remote/ -run 'TestLocalAPI|TestClassifyIP'`
Expected: FAIL，`g.RegisterLocalRoutes undefined` 等。

- [ ] **Step 2: 实现 `remote/local_api.go`**

```go
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// DeviceView 是给 GUI 看的设备信息，不含 token 哈希。
type DeviceView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
}

// AddressOption 是一个可选的绑定地址。Kind 取值 tailscale / lan / other。
type AddressOption struct {
	IP   string `json:"ip"`
	Kind string `json:"kind"`
}

// Status 是远程访问的当前状态。
type Status struct {
	Enabled     bool            `json:"enabled"`
	BindAddr    string          `json:"bind_addr"`
	Port        int             `json:"port"`
	Hostnames   []string        `json:"hostnames"`
	Listening   bool            `json:"listening"`
	ListenAddr  string          `json:"listen_addr,omitempty"`
	Error       string          `json:"error,omitempty"`
	ConfigError string          `json:"config_error,omitempty"`
	Devices     []DeviceView    `json:"devices"`
	Addresses   []AddressOption `json:"addresses"`
}

// Pairing 是一次配对的二维码内容与过期时间。
type Pairing struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

var (
	errNotEnabled   = errors.New("请先开启远程访问并选择绑定地址")
	tailscaleCGNAT  = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
	hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
)

func classifyIP(ip net.IP) string {
	switch {
	case tailscaleCGNAT.Contains(ip):
		return "tailscale"
	case ip.IsPrivate():
		return "lan"
	default:
		return "other"
	}
}

// LocalAddresses 列出本机可用于绑定的 IPv4 地址，Tailscale 地址排在最前。
func LocalAddresses() []AddressOption {
	out := []AddressOption{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		out = append(out, AddressOption{IP: ip.String(), Kind: classifyIP(ip)})
	}
	rank := map[string]int{"tailscale": 0, "lan": 1, "other": 2}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Kind] < rank[out[j].Kind] })
	return out
}

// Status 汇总配置、监听状态、设备与可选地址。
func (g *Gateway) Status() Status {
	cfg := g.store.Snapshot()
	st := Status{
		Enabled: cfg.Enabled, BindAddr: cfg.BindAddr, Port: cfg.Port,
		Hostnames: append([]string{}, cfg.Hostnames...),
		Devices:   make([]DeviceView, 0, len(cfg.Devices)),
		Addresses: LocalAddresses(),
	}
	if st.Port == 0 {
		st.Port = DefaultPort
	}
	st.ListenAddr = g.Addr()
	st.Listening = st.ListenAddr != ""
	st.Error = g.ListenError()
	if err := g.store.LoadError(); err != nil {
		st.ConfigError = "配置文件无法读取，已按关闭处理：" + err.Error()
	}
	for _, d := range cfg.Devices {
		st.Devices = append(st.Devices, DeviceView{ID: d.ID, Name: d.Name, CreatedAt: d.CreatedAt, LastUsedAt: d.LastUsedAt})
	}
	return st
}

// Configure 校验并保存远程访问设置，然后让网关立即生效。
func (g *Gateway) Configure(enabled bool, bindAddr string, port int, hostnames []string) error {
	bindAddr = strings.TrimSpace(bindAddr)
	if port == 0 {
		port = DefaultPort
	}
	if port < 1024 || port > 65535 {
		return fmt.Errorf("端口必须在 1024 到 65535 之间")
	}
	if bindAddr != "" {
		ip := net.ParseIP(bindAddr)
		if ip == nil {
			return fmt.Errorf("绑定地址必须是 IP")
		}
		if ip.IsUnspecified() {
			return fmt.Errorf("不能监听所有网卡，请选择一个具体地址")
		}
	} else if enabled {
		return fmt.Errorf("开启前请先选择绑定地址")
	}
	if len(hostnames) > 8 {
		return fmt.Errorf("主机名最多 8 个")
	}
	cleaned := make([]string, 0, len(hostnames))
	for _, h := range hostnames {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if len(h) > 253 || !hostnamePattern.MatchString(h) {
			return fmt.Errorf("主机名 %q 不合法", h)
		}
		cleaned = append(cleaned, h)
	}
	if err := g.store.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port, c.Hostnames = enabled, bindAddr, port, cleaned
		return nil
	}); err != nil {
		return err
	}
	g.Apply()
	return nil
}

// NewPairing 生成一次性配对码并拼出二维码 URL。参数放在 # 之后，不会发给服务器，也不进日志。
func (g *Gateway) NewPairing() (Pairing, error) {
	cfg := g.store.Snapshot()
	if !cfg.Enabled || cfg.BindAddr == "" {
		return Pairing{}, errNotEnabled
	}
	pk, err := g.store.PublicKey()
	if err != nil {
		return Pairing{}, err
	}
	code, expires, err := g.store.NewPairingCode()
	if err != nil {
		return Pairing{}, err
	}
	host := g.Addr()
	if host == "" {
		host = net.JoinHostPort(cfg.BindAddr, strconv.Itoa(cfg.Port))
	}
	return Pairing{URL: "http://" + host + "/#pair=" + code + "&pk=" + pk, ExpiresAt: expires}, nil
}

// localOnly 只放行来自本机回环地址、且不是网页发起的请求。
// 浏览器的跨站请求一定带 Origin；GUI 用的是 Go 的 HTTP 客户端，不带。
func localOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() || r.Header.Get("Origin") != "" {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "仅限本机访问"})
			return
		}
		next(w, r)
	}
}

// RegisterLocalRoutes 在 daemon 的本地 API 上注册远程访问的管理接口。
func (g *Gateway) RegisterLocalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/remote", localOnly(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("PUT /api/v1/remote", localOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled   bool     `json:"enabled"`
			BindAddr  string   `json:"bind_addr"`
			Port      int      `json:"port"`
			Hostnames []string `json:"hostnames"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "body 必须为 JSON"})
			return
		}
		if err := g.Configure(body.Enabled, body.BindAddr, body.Port, body.Hostnames); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("POST /api/v1/remote/pairing", localOnly(func(w http.ResponseWriter, r *http.Request) {
		p, err := g.NewPairing()
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errNotEnabled) {
				status = http.StatusConflict
			}
			writeJSONStatus(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, p)
	}))
	mux.HandleFunc("DELETE /api/v1/remote/devices/{id}", localOnly(func(w http.ResponseWriter, r *http.Request) {
		err := g.store.Revoke(r.PathValue("id"))
		switch {
		case errors.Is(err, ErrDeviceNotFound):
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		case err != nil:
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		default:
			writeJSONStatus(w, http.StatusOK, g.Status())
		}
	}))
}

// StartForDaemon 按 daemon 的监听地址定位配置文件并启动网关；拿不到配置目录时返回 nil。
func StartForDaemon(ctx context.Context, wm *engine.WorkspaceManager, listenAddr, version string) *Gateway {
	path := DefaultConfigPath(listenAddr)
	if path == "" {
		return nil
	}
	return Start(ctx, OpenStore(path), NewEngineBackend(wm), version)
}
```

Run: `go test -count=1 -race ./remote/`
Expected: PASS。

- [ ] **Step 3: 让 `NewStandaloneMux` 接受额外路由**

`server/workspaces.go` 的 `NewStandaloneMux` 改为：

```go
// NewStandaloneMux 返回只含工作区能力的 daemon 路由（healthz + /api/v1），
// 供 hivettyd、hivetty -daemon 与 GUI 内嵌兜底使用。extra 用于挂载可选模块的路由（如远程访问管理接口）。
func NewStandaloneMux(orch *engine.Orchestrator, wm *engine.WorkspaceManager, extra ...func(*http.ServeMux)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "repo": orch.RepoDir(), "git": orch.IsGitRepo()})
	})
	AddWorkspaceRoutes(mux, wm)
	for _, add := range extra {
		add(mux)
	}
	return mux
}
```

- [ ] **Step 4: 接入三条启动路径**

`daemon_bootstrap.go`：import 加 `"github.com/echoVic/hivetty/remote"`，并在文件里加一个辅助函数：

```go
// remoteRoutes 启动远程网关并返回它的本机管理路由；go test 进程里不启动，避免读写真实配置目录。
func remoteRoutes(ctx context.Context, wm *engine.WorkspaceManager, listenAddr string) []func(*http.ServeMux) {
	if isGoTestDaemon() {
		return nil
	}
	gw := remote.StartForDaemon(ctx, wm, listenAddr, applicationVersion())
	if gw == nil {
		return nil
	}
	return []func(*http.ServeMux){gw.RegisterLocalRoutes}
}
```

`runDaemonMode` 里把 `ctx, stop := signal.NotifyContext(...)` 与 `defer stop()` 两行移到 `defer wm.CloseAll()` 之后、创建 `srv` 之前，并把 Handler 改为：

```go
		Handler:           server.NewStandaloneMux(orch, wm, remoteRoutes(ctx, wm, listenAddr)...),
```

`startEmbeddedDaemon` 改为（在 `net.Listen` 成功之后创建 ctx，并在返回的关闭函数里取消）：

```go
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{
		Handler:           server.NewStandaloneMux(orch, wm, remoteRoutes(ctx, wm, addr)...),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("hivetty: 内嵌 daemon 异常退出: %v", err)
		}
	}()
	return func() {
		cancel()
		ctx, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelShutdown()
		_ = srv.Shutdown(ctx)
		wm.CloseAll()
	}, nil
```

`cmd/hivettyd/main.go`：import 加 `"github.com/echoVic/hivetty/remote"`；把 `ctx, stop := signal.NotifyContext(...)` 与 `defer stop()` 移到 `log.Printf("hivettyd: 监听 %s", addr)` 之前，并把 Handler 改为：

```go
	var extra []func(*http.ServeMux)
	if gw := remote.StartForDaemon(ctx, wm, addr, "hivettyd"); gw != nil {
		extra = append(extra, gw.RegisterLocalRoutes)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           server.NewStandaloneMux(orch, wm, extra...),
		ReadHeaderTimeout: 5 * time.Second,
	}
```

Run: `go build ./... && go vet ./... && go test -count=1 ./server/... ./cmd/... .`
Expected: 编译与测试通过。`cmd/hivettyd` 的测试若直接调用 `main` 以外的函数则不受影响；若有测试因远程网关读取真实配置目录而受影响，在该测试里设置 `t.Setenv("HOME", t.TempDir())`。

- [ ] **Step 5: 写客户端与测试**

创建 `client/remote.go`：

```go
package client

import (
	"net/http"
	"net/url"
	"time"
)

// RemoteDevice 是一台已配对的远程设备。
type RemoteDevice struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// RemoteAddress 是一个可选的绑定地址，Kind 取值 tailscale / lan / other。
type RemoteAddress struct {
	IP   string `json:"ip"`
	Kind string `json:"kind"`
}

// RemoteStatus 是 daemon 远程访问的当前状态。
type RemoteStatus struct {
	Enabled     bool            `json:"enabled"`
	BindAddr    string          `json:"bind_addr"`
	Port        int             `json:"port"`
	Hostnames   []string        `json:"hostnames"`
	Listening   bool            `json:"listening"`
	ListenAddr  string          `json:"listen_addr"`
	Error       string          `json:"error"`
	ConfigError string          `json:"config_error"`
	Devices     []RemoteDevice  `json:"devices"`
	Addresses   []RemoteAddress `json:"addresses"`
}

// RemoteUpdate 是修改远程访问设置的请求体。
type RemoteUpdate struct {
	Enabled   bool     `json:"enabled"`
	BindAddr  string   `json:"bind_addr"`
	Port      int      `json:"port"`
	Hostnames []string `json:"hostnames"`
}

// RemotePairing 是一次配对的二维码内容与过期时间。
type RemotePairing struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// RemoteStatus 读取远程访问状态。
func (c *Client) RemoteStatus() (RemoteStatus, error) {
	var st RemoteStatus
	err := c.getJSON("/api/v1/remote", &st)
	return st, err
}

// UpdateRemote 修改远程访问设置并返回新状态。
func (c *Client) UpdateRemote(req RemoteUpdate) (RemoteStatus, error) {
	var st RemoteStatus
	err := c.doJSON(http.MethodPut, "/api/v1/remote", req, &st)
	return st, err
}

// CreateRemotePairing 生成一次性配对码。
func (c *Client) CreateRemotePairing() (RemotePairing, error) {
	var p RemotePairing
	err := c.postJSON("/api/v1/remote/pairing", nil, &p)
	return p, err
}

// RevokeRemoteDevice 吊销一台设备。
func (c *Client) RevokeRemoteDevice(id string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/remote/devices/"+url.PathEscape(id), nil, nil)
}
```

创建 `client/remote_test.go`：

```go
package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteClientMethods(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/pairing"):
			_, _ = w.Write([]byte(`{"url":"http://100.64.0.1:18090/#pair=abc&pk=def","expires_at":"2026-11-30T10:00:00Z"}`))
		default:
			_, _ = w.Write([]byte(`{"enabled":true,"bind_addr":"100.64.0.1","port":18090,"listening":true,"devices":[{"id":"dev-1","name":"手机"}],"addresses":[{"ip":"100.64.0.1","kind":"tailscale"}]}`))
		}
	}))
	defer srv.Close()
	c := New(srv.URL)

	st, err := c.RemoteStatus()
	if err != nil || !st.Enabled || len(st.Devices) != 1 || st.Addresses[0].Kind != "tailscale" {
		t.Fatalf("RemoteStatus: %+v err=%v", st, err)
	}
	if _, err := c.UpdateRemote(RemoteUpdate{Enabled: true, BindAddr: "100.64.0.1", Port: 18090}); err != nil {
		t.Fatalf("UpdateRemote: %v", err)
	}
	p, err := c.CreateRemotePairing()
	if err != nil || !strings.Contains(p.URL, "#pair=abc") || p.ExpiresAt.IsZero() {
		t.Fatalf("CreateRemotePairing: %+v err=%v", p, err)
	}
	if err := c.RevokeRemoteDevice("dev-1"); err != nil {
		t.Fatalf("RevokeRemoteDevice: %v", err)
	}

	want := []string{
		"GET /api/v1/remote ",
		`PUT /api/v1/remote {"enabled":true,"bind_addr":"100.64.0.1","port":18090,"hostnames":null}`,
		"POST /api/v1/remote/pairing ",
		"DELETE /api/v1/remote/devices/dev-1 ",
	}
	if len(seen) != len(want) {
		t.Fatalf("请求数不符: %v", seen)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("第 %d 个请求应为 %q，实际 %q", i+1, want[i], seen[i])
		}
	}
}
```

Run: `go test -count=1 ./client/ -run TestRemoteClientMethods`
Expected: PASS。若 `doJSON` 对空响应体的处理与这里的假设不同（见 `client/workspaces.go:655` 附近），以它的实际签名为准调整 `RevokeRemoteDevice`，测试里的期望请求不变。

- [ ] **Step 6: 全量回归并提交**

Run: `go build ./... && go vet ./... && go test -count=1 ./...`
Expected: 全部 PASS。

```bash
git add remote/local_api.go remote/local_api_test.go client/remote.go client/remote_test.go server/workspaces.go daemon_bootstrap.go cmd/hivettyd/main.go
git commit -m "feat(remote): add local management API and start the gateway with the daemon"
```

---
### Task 9: 手机网页

**Files:**
- Create: `remote/web/app.js`、`remote/web/app.css`、`remote/web/manifest.webmanifest`
- Modify: `remote/gateway.go`（注册 `.webmanifest` 的 MIME 类型）
- Test: `remote/web_test.go`

**Interfaces:**
- Consumes: Task 7 的 `GET /`、`POST /pair`、`GET /ws`；Task 4、5 定义的握手消息、方法名、DTO 字段名与错误码。
- Produces: 无 Go 接口。页面路由：`#/`（列表）、`#/w/<wid>`（详情）、`#/w/<wid>/diff`（改动与评审）、`#/new`（新建任务）；`localStorage` 键 `hv.token`、`hv.device`、`hv.pk`。

- [ ] **Step 1: 写失败的测试**

创建 `remote/web_test.go`：

```go
package remote

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func readAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := webFS.ReadFile("web/" + name)
	if err != nil {
		t.Fatalf("内嵌资源 %s 缺失: %v", name, err)
	}
	return string(b)
}

func TestWebAssetsAreServedWithCorrectTypes(t *testing.T) {
	tg := startTestGateway(t)
	for path, wantType := range map[string]string{
		"/app.js":               "javascript",
		"/app.css":              "text/css",
		"/manifest.webmanifest": "application/manifest+json",
	} {
		resp, err := http.Get(tg.base + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("%s 应可访问，实际 %d", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, wantType) {
			t.Fatalf("%s 的 Content-Type 应含 %q，实际 %q", path, wantType, ct)
		}
	}
	resp, err := http.Get(tg.base + "/nope.txt")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在的路径应返回 404，实际 %d", resp.StatusCode)
	}
}

// 页面只能用文本节点展示 daemon 发来的内容，并且必须满足 CSP（不能有内联脚本或内联事件）。
func TestWebAppNeverInjectsHTML(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
		if strings.Contains(js, banned) {
			t.Fatalf("app.js 不得使用 %s", banned)
		}
	}
	html := readAsset(t, "index.html")
	if regexp.MustCompile(`(?i)<script(\s[^>]*)?>\s*[^<\s]`).MatchString(html) {
		t.Fatal("index.html 不得包含内联脚本")
	}
	if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(html) {
		t.Fatal("index.html 不得包含内联事件处理")
	}
	if strings.Contains(html, "<style") || strings.Contains(html, "style=") {
		t.Fatal("index.html 不得包含内联样式")
	}
}

// 页面调用的方法名、错误码必须与协议层一致，防止两边各改各的。
func TestWebAppUsesProtocolNames(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, name := range []string{
		"workspaces.list", "workspace.detail", "workspace.create", "workspace.send",
		"workspace.key", "workspace.diff", "workspace.review", "options.get",
		"workspace.changed", "workspace.added", "workspace.removed",
		"permission_seq", "repo_id", "last_message", "screen_text", "can_decide",
		CodeUnauthorized, CodeVersionUnsupported, CodeStale, CodeNotFound,
	} {
		if !strings.Contains(js, name) {
			t.Fatalf("app.js 应引用协议名 %q", name)
		}
	}
	if !strings.Contains(js, "v: 1") {
		t.Fatal("握手应声明协议版本 1")
	}
}

// 走查时发现的两个问题的回归保护：
// 1. 浏览器会自动请求 /favicon.ico，页面必须自己声明图标，否则控制台里一直有一个 404。
// 2. agent 持续输出时状态不变、daemon 不发事件，页面必须定时刷新，否则屏幕文字会停在旧内容。
func TestWebPageDeclaresIconAndPolls(t *testing.T) {
	if html := readAsset(t, "index.html"); !strings.Contains(html, `<link rel="icon" href="data:,">`) {
		t.Fatal("index.html 应声明一个空图标，避免浏览器请求 /favicon.ico")
	}
	js := readAsset(t, "app.js")
	if !strings.Contains(js, "setInterval(") || !strings.Contains(js, "document.hidden") {
		t.Fatal("app.js 应在页面可见时定时刷新当前页面的数据")
	}
}
```

Run: `go test -count=1 ./remote/ -run TestWeb`
Expected: FAIL，`内嵌资源 app.js 缺失`。

- [ ] **Step 2: 注册 manifest 的 MIME 类型**

`remote/gateway.go`：import 加 `"mime"`，在 `var webFS embed.FS` 之后加：

```go
func init() {
	// Go 的 MIME 表不认识 .webmanifest；配合 nosniff 必须给出明确类型。
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}
```

- [ ] **Step 3: 创建 `remote/web/manifest.webmanifest`**

```json
{
  "name": "Hivetty 远程控制台",
  "short_name": "Hivetty",
  "start_url": ".",
  "display": "standalone",
  "background_color": "#111418",
  "theme_color": "#111418"
}
```

- [ ] **Step 4: 创建 `remote/web/app.css`**

```css
:root {
  color-scheme: light dark;
  --bg: #f6f7f9; --panel: #fff; --text: #16181d; --muted: #6b7280; --border: #e2e5ea;
  --accent: #2563eb; --danger: #dc2626; --ok: #15803d; --warn: #b45309;
  --add: #15803d; --del: #b91c1c; --add-bg: #e7f6ec; --del-bg: #fdecec;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #111418; --panel: #1a1e24; --text: #e6e8eb; --muted: #9aa3ad; --border: #2a3038;
    --accent: #60a5fa; --danger: #f87171; --ok: #4ade80; --warn: #fbbf24;
    --add: #4ade80; --del: #f87171; --add-bg: #12301f; --del-bg: #3a1a1a;
  }
}
* { box-sizing: border-box; }
html, body { margin: 0; height: 100%; }
body { background: var(--bg); color: var(--text); font: 15px/1.5 -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif; -webkit-text-size-adjust: 100%; }
#app, .page { height: 100%; }
.page { display: flex; flex-direction: column; }
.bar { display: flex; align-items: center; gap: 10px; padding: calc(10px + env(safe-area-inset-top)) 14px 10px; background: var(--panel); border-bottom: 1px solid var(--border); }
.bar h1 { flex: 1; margin: 0; font-size: 17px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.back { font-size: 22px; text-decoration: none; color: var(--text); padding: 0 6px; }
main { flex: 1; overflow-y: auto; padding: 12px 14px 20px; -webkit-overflow-scrolling: touch; }
.conn { font-size: 12px; color: var(--muted); }
.conn-offline { color: var(--danger); }
.group { margin: 16px 0 6px; font-size: 12px; font-weight: 600; color: var(--muted); }
.card { display: block; padding: 12px; margin-bottom: 8px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; color: inherit; text-decoration: none; }
.row { display: flex; align-items: center; gap: 8px; }
.name { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.meta { font-size: 12px; color: var(--muted); }
.last { margin-top: 4px; font-size: 13px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.stat { margin-top: 4px; font-size: 12px; color: var(--muted); }
.add { color: var(--add); } .del { color: var(--del); }
.badge { padding: 1px 8px; border-radius: 999px; font-size: 12px; border: 1px solid var(--border); white-space: nowrap; }
.st-blocked, .st-error { color: var(--danger); border-color: var(--danger); }
.st-done { color: var(--ok); border-color: var(--ok); }
.st-working { color: var(--accent); border-color: var(--accent); }
section { margin-bottom: 14px; }
section h2 { margin: 0 0 6px; font-size: 13px; color: var(--muted); font-weight: 600; }
.status { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; }
.perm { padding: 12px; background: var(--panel); border: 1px solid var(--danger); border-radius: 10px; }
.reply { white-space: pre-wrap; overflow-wrap: anywhere; padding: 12px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; }
pre { margin: 0; font: 12px/1.45 ui-monospace, SFMono-Regular, Menlo, monospace; overflow-x: auto; white-space: pre; }
.perm pre { margin-bottom: 10px; white-space: pre-wrap; overflow-wrap: anywhere; }
details { margin-bottom: 10px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; }
summary { padding: 10px 12px; cursor: pointer; overflow-wrap: anywhere; }
details pre { padding: 10px 12px; border-top: 1px solid var(--border); }
.diff span { display: block; min-width: max-content; }
.diff .add { background: var(--add-bg); } .diff .del { background: var(--del-bg); } .diff .hunk { color: var(--muted); }
button, .button { font: inherit; padding: 9px 14px; border-radius: 8px; border: 1px solid var(--border); background: var(--panel); color: var(--text); text-align: center; text-decoration: none; }
button:disabled { opacity: .5; }
.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
.danger { color: var(--danger); border-color: var(--danger); }
.wide { display: block; width: 100%; }
.composer { padding: 8px 14px calc(8px + env(safe-area-inset-bottom)); background: var(--panel); border-top: 1px solid var(--border); }
.keys { display: flex; gap: 6px; margin-bottom: 8px; overflow-x: auto; }
.keys button { padding: 6px 10px; font-size: 13px; white-space: nowrap; }
textarea, select { font: inherit; width: 100%; padding: 9px 10px; border-radius: 8px; border: 1px solid var(--border); background: var(--bg); color: var(--text); }
.composer .row textarea { flex: 1; resize: none; }
.composer .row button { flex: none; }
.composer > textarea { margin-bottom: 8px; }
.composer .row > button { flex: 1; }
.composer .row > textarea + button { flex: none; }
label { display: block; margin: 14px 0 6px; font-size: 13px; color: var(--muted); }
.check { display: flex; align-items: center; gap: 8px; margin: 14px 0; }
.check input { width: 18px; height: 18px; }
.empty, .warn { padding: 24px 8px; text-align: center; color: var(--muted); }
.warn { color: var(--warn); padding: 10px 12px; text-align: left; }
#toast { position: fixed; left: 50%; bottom: calc(90px + env(safe-area-inset-bottom)); transform: translateX(-50%); max-width: 86%; padding: 9px 14px; border-radius: 8px; background: #111c; color: #fff; font-size: 13px; opacity: 0; pointer-events: none; transition: opacity .2s; }
#toast.show { opacity: 1; }
[hidden] { display: none !important; }
```

- [ ] **Step 5: 创建 `remote/web/app.js`**

```js
'use strict';
(function () {
  const $app = document.getElementById('app');
  const store = window.localStorage;
  const STATE_LABEL = { working: '进行中', blocked: '等你确认', done: '已完成', idle: '空闲', error: '出错', exited: '已退出' };
  const REVIEW_LABEL = { approved: '已通过', rejected: '已打回', merged: '已合并' };
  const CONN_LABEL = { online: '已连接', connecting: '连接中…', offline: '已断开，重连中…' };
  const KEYS = [['enter', '↵ 回车'], ['esc', 'Esc'], ['up', '↑'], ['down', '↓'], ['ctrl-c', 'Ctrl+C']];
  const RETRY_DELAYS = [1, 2, 4, 8];

  const state = { conn: 'connecting', notice: '', list: [], route: { name: 'list' }, detail: null, diff: null, options: null, drafts: {}, screenOpen: {} };
  const pending = new Map();
  let ws = null, nextId = 1, retry = 0, retryTimer = null, detailTimer = null, toastTimer = null;
  let detailJSON = '', renderedRoute = '', pollTick = 0;

  // h 创建元素。子节点里的字符串一律成为文本节点，daemon 发来的内容不会被当成 HTML 解析。
  function h(tag, attrs, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === 'class') el.className = v;
      else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (v === true) el.setAttribute(k, '');
      else if (v !== false && v != null) el.setAttribute(k, v);
    }
    for (const kid of kids.flat()) {
      if (kid == null || kid === false) continue;
      el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    }
    return el;
  }

  function toast(msg) {
    let el = document.getElementById('toast');
    if (!el) { el = h('div', { id: 'toast', role: 'status' }); document.body.append(el); }
    el.textContent = msg;
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove('show'), 3000);
  }

  // ---------- 配对与连接 ----------

  async function pairIfNeeded() {
    const m = location.hash.match(/^#pair=([^&]+)&pk=([^&]+)$/);
    if (!m) return;
    // 立刻把配对码从地址栏拿掉，避免留在历史记录里。
    history.replaceState(null, '', location.pathname);
    const ua = navigator.userAgent;
    const name = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android 手机' : '浏览器';
    const res = await fetch('pair', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code: decodeURIComponent(m[1]), device_name: name }),
    });
    if (!res.ok) {
      state.notice = res.status === 429 ? '尝试次数过多，请一分钟后再试。' : '配对码无效或已过期，请在 Mac 上重新生成。';
      return;
    }
    const body = await res.json();
    store.setItem('hv.token', body.token);
    store.setItem('hv.device', body.device_id);
    store.setItem('hv.pk', decodeURIComponent(m[2]));
  }

  function connect() {
    const token = store.getItem('hv.token');
    if (!token) { state.conn = 'unpaired'; render(); return; }
    state.conn = 'connecting';
    render();
    const scheme = location.protocol === 'https:' ? 'wss://' : 'ws://';
    ws = new WebSocket(scheme + location.host + '/ws');
    ws.onopen = () => ws.send(JSON.stringify({ type: 'hello', v: 1, token: token, features: [] }));
    ws.onmessage = (e) => onMessage(JSON.parse(e.data));
    ws.onclose = () => {
      for (const p of pending.values()) { clearTimeout(p.timer); p.reject({ code: 'offline', message: '连接已断开' }); }
      pending.clear();
      if (state.conn === 'unpaired' || state.conn === 'outdated') return;
      state.conn = 'offline';
      render();
      const delay = retry < RETRY_DELAYS.length ? RETRY_DELAYS[retry] : 15;
      retry++;
      clearTimeout(retryTimer);
      retryTimer = setTimeout(connect, delay * 1000);
    };
  }

  function onMessage(m) {
    if (m.type === 'ready') { retry = 0; state.conn = 'online'; refreshAll(); return; }
    if (m.type === 'error') {
      if (m.code === 'unauthorized') {
        store.removeItem('hv.token');
        state.conn = 'unpaired';
        state.notice = '此设备已被移除，请重新配对。';
      } else if (m.code === 'version_unsupported') {
        state.conn = 'outdated';
        state.notice = '页面版本与 Hivetty 不匹配，请刷新页面。';
      }
      render();
      return;
    }
    if (m.id) {
      const p = pending.get(m.id);
      if (!p) return;
      pending.delete(m.id);
      clearTimeout(p.timer);
      if (m.error) p.reject(m.error); else p.resolve(m.result);
      return;
    }
    if (m.event) onEvent(m.event, m.data);
  }

  function rpc(method, params, timeoutMs) {
    return new Promise((resolve, reject) => {
      if (!ws || ws.readyState !== WebSocket.OPEN || state.conn !== 'online') {
        reject({ code: 'offline', message: '未连接，请稍后再试' });
        return;
      }
      const id = nextId++;
      const timer = setTimeout(() => { pending.delete(id); reject({ code: 'timeout', message: '请求超时，请重试' }); }, timeoutMs || 15000);
      pending.set(id, { resolve, reject, timer });
      ws.send(JSON.stringify({ id: id, method: method, params: params || {} }));
    });
  }

  // act 执行一个操作并统一提示结果。
  function act(promise, okMsg) {
    promise.then(() => { if (okMsg) toast(okMsg); }).catch((e) => {
      toast((e && e.message) || '操作失败');
      if (e && e.code === 'stale') loadDetail();
      if (e && e.code === 'not_found') location.hash = '#/';
    });
  }

  // ---------- 数据 ----------

  function refreshAll() {
    rpc('workspaces.list').then((list) => { state.list = list || []; render(); loadRoute(); })
      .catch((e) => toast(e.message || '加载失败'));
  }

  function refreshList() {
    rpc('workspaces.list').then((list) => {
      const fresh = JSON.stringify(list || []);
      if (fresh === JSON.stringify(state.list)) return;
      state.list = list || [];
      if (state.route.name === 'list') render();
    }).catch(() => {});
  }

  function onEvent(name, data) {
    if (name === 'workspace.removed') {
      state.list = state.list.filter((w) => w.wid !== data.wid);
      if (state.route.wid === data.wid) { toast('这个工作区已被归档'); location.hash = '#/'; return; }
    } else if (name === 'workspace.changed' || name === 'workspace.added') {
      const i = state.list.findIndex((w) => w.wid === data.wid);
      if (i >= 0) state.list[i] = data; else state.list.push(data);
      // 屏幕文字不随事件推送：停在这个工作区的详情页时，最多每秒重新拉取一次。
      if (state.route.name === 'detail' && state.route.wid === data.wid && !detailTimer) {
        detailTimer = setTimeout(() => { detailTimer = null; loadDetail(); }, 1000);
      }
    }
    if (state.route.name === 'list') render();
  }

  function loadDetail() {
    const wid = state.route.wid;
    if (state.route.name !== 'detail') return;
    rpc('workspace.detail', { wid: wid }).then((d) => {
      if (state.route.name !== 'detail' || state.route.wid !== wid) return;
      const fresh = JSON.stringify(d);
      const body = document.getElementById('detail-body');
      // 定时刷新时内容通常没变：不动 DOM，避免打断阅读、选中和滚动。
      if (body && state.detail && fresh === detailJSON) return;
      detailJSON = fresh;
      state.detail = d;
      if (!body) { render(); return; }
      const old = body.querySelector('.screen');
      const left = old ? old.scrollLeft : 0;
      body.replaceChildren(...detailBody());
      const screen = body.querySelector('.screen');
      if (screen) screen.scrollLeft = left;
    }).catch((e) => {
      toast(e.message || '加载失败');
      if (e.code === 'not_found') location.hash = '#/';
    });
  }

  function loadRoute() {
    if (state.conn !== 'online') return;
    const r = state.route;
    if (r.name === 'detail') loadDetail();
    else if (r.name === 'diff') rpc('workspace.diff', { wid: r.wid }).then((d) => { state.diff = d; render(); }).catch((e) => toast(e.message || '加载失败'));
    else if (r.name === 'new') rpc('options.get').then((o) => { state.options = o; render(); }).catch((e) => toast(e.message || '加载失败'));
  }

  // ---------- 路由 ----------

  function parseRoute() {
    const hash = location.hash || '#/';
    let m;
    if ((m = hash.match(/^#\/w\/([^/]+)\/diff$/))) return { name: 'diff', wid: decodeURIComponent(m[1]) };
    if ((m = hash.match(/^#\/w\/([^/]+)$/))) return { name: 'detail', wid: decodeURIComponent(m[1]) };
    if (hash === '#/new') return { name: 'new' };
    return { name: 'list' };
  }

  window.addEventListener('hashchange', () => {
    state.route = parseRoute();
    state.detail = null;
    detailJSON = '';
    state.diff = null;
    render();
    loadRoute();
  });

  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && state.conn === 'offline') { clearTimeout(retryTimer); retry = 0; connect(); }
  });

  // daemon 只在状态变化时发事件。agent 持续输出时状态一直是「进行中」，没有事件，
  // 屏幕文字和靠输出推断的状态都要靠页面自己定时拉取：详情页每 3 秒，列表页每 6 秒；页面不可见时不拉。
  setInterval(() => {
    if (document.hidden || state.conn !== 'online') return;
    pollTick++;
    if (state.route.name === 'detail') loadDetail();
    else if (state.route.name === 'list' && pollTick % 2 === 0) refreshList();
  }, 3000);

  // ---------- 视图 ----------

  const widHash = (wid) => '#/w/' + encodeURIComponent(wid);
  const summaryOf = (wid) => state.list.find((w) => w.wid === wid);
  const connBadge = () => h('span', { class: 'conn conn-' + state.conn }, CONN_LABEL[state.conn] || '');
  const badge = (w) => h('span', { class: 'badge st-' + w.state }, STATE_LABEL[w.state] || w.state || '');
  const metaLine = (w) => [w.repo, w.branch, w.agent].filter(Boolean).join(' · ');

  function since(at) {
    const t = Date.parse(at);
    if (!t) return '';
    const mins = Math.floor((Date.now() - t) / 60000);
    if (mins < 1) return '刚刚';
    if (mins < 60) return mins + ' 分钟前';
    if (mins < 1440) return Math.floor(mins / 60) + ' 小时前';
    return Math.floor(mins / 1440) + ' 天前';
  }

  function groupOf(w) {
    if (w.state === 'blocked' || w.state === 'error') return 0;
    if (w.state === 'done' && (w.diff_add + w.diff_del) > 0 && w.review_state === 'none') return 1;
    if (w.state === 'working') return 2;
    return 3;
  }

  function page(title, backHref, main, footer, action) {
    return h('div', { class: 'page' },
      h('header', { class: 'bar' },
        backHref ? h('a', { class: 'back', href: backHref, 'aria-label': '返回' }, '←') : null,
        h('h1', null, title), connBadge(), action),
      main, footer);
  }

  function viewNotice() {
    return page('Hivetty', null, h('main', null,
      state.notice ? h('p', { class: 'warn' }, state.notice) : null,
      h('p', { class: 'empty' }, '请在 Mac 上打开 Hivetty → 设置 → 远程访问 → 添加设备，然后用这部手机扫码。')));
  }

  function viewList() {
    const groups = [['等你处理', []], ['做完待评审', []], ['进行中', []], ['其他', []]];
    state.list.slice().sort((a, b) => (Date.parse(b.state_at) || 0) - (Date.parse(a.state_at) || 0))
      .forEach((w) => groups[groupOf(w)][1].push(w));
    const body = [];
    for (const [title, items] of groups) {
      if (!items.length) continue;
      body.push(h('h2', { class: 'group' }, title + ' · ' + items.length));
      for (const w of items) {
        body.push(h('a', { class: 'card', href: widHash(w.wid) },
          h('div', { class: 'row' }, h('strong', { class: 'name' }, w.name || w.wid), badge(w)),
          h('div', { class: 'meta' }, metaLine(w)),
          w.last_line ? h('div', { class: 'last' }, w.last_line) : null,
          (w.diff_add || w.diff_del) ? h('div', { class: 'stat' },
            h('span', { class: 'add' }, '+' + w.diff_add), ' ', h('span', { class: 'del' }, '−' + w.diff_del),
            REVIEW_LABEL[w.review_state] ? ' · ' + REVIEW_LABEL[w.review_state] : '') : null));
      }
    }
    if (!state.list.length) body.push(h('p', { class: 'empty' }, state.conn === 'online' ? '还没有工作区，点右上角新建任务。' : '正在连接…'));
    return page('Hivetty', null, h('main', null, body), null,
      h('button', { class: 'primary', onclick: () => { location.hash = '#/new'; } }, '新建任务'));
  }

  function detailBody() {
    const d = state.detail, wid = state.route.wid;
    if (!d) return [h('p', { class: 'empty' }, '加载中…')];
    const out = [h('section', { class: 'status' }, badge(d),
      h('span', { class: 'meta' }, [d.state_detail, since(d.state_at)].filter(Boolean).join(' · ')),
      h('span', { class: 'meta' }, metaLine(d)))];
    const p = d.permission;
    if (p) {
      const decide = (key, okMsg) => act(rpc('workspace.key', { wid: wid, key: key, permission_seq: p.seq }).then(loadDetail), okMsg);
      out.push(h('section', { class: 'perm' },
        h('h2', null, '想执行 ' + p.tool),
        p.input ? h('pre', null, p.input) : null,
        p.can_decide
          ? h('div', { class: 'row' },
            h('button', { class: 'primary', onclick: () => decide('allow', '已允许') }, '允许'),
            h('button', { class: 'danger', onclick: () => decide('deny', '已拒绝') }, '拒绝'))
          : h('p', { class: 'meta' }, '这个 agent 不支持直接应答，请对照下面的屏幕文字，用底部的按键操作。')));
    }
    if (d.last_message) out.push(h('section', null, h('h2', null, '最新回复'), h('div', { class: 'reply' }, d.last_message)));
    const open = wid in state.screenOpen ? state.screenOpen[wid] : !d.last_message;
    const screen = h('details', open ? { open: true } : null,
      h('summary', null, '屏幕文字'), h('pre', { class: 'screen' }, d.screen_text || '（空）'));
    screen.addEventListener('toggle', () => { state.screenOpen[wid] = screen.open; });
    out.push(screen);
    out.push(h('a', { class: 'button wide', href: widHash(wid) + '/diff' }, '查看改动  +' + d.diff_add + ' −' + d.diff_del));
    return out;
  }

  function viewDetail() {
    const wid = state.route.wid;
    const s = state.detail || summaryOf(wid) || { name: wid };
    const input = h('textarea', { name: 'message', rows: '2', placeholder: '给 agent 发一段话…', 'aria-label': '给 agent 发一段话' });
    input.value = state.drafts[wid] || '';
    input.addEventListener('input', () => { state.drafts[wid] = input.value; });
    const send = h('button', { class: 'primary', onclick: () => {
      const text = input.value.trim();
      if (!text) return;
      act(rpc('workspace.send', { wid: wid, text: text }).then(() => { input.value = ''; state.drafts[wid] = ''; }), '已发送');
    } }, '发送');
    const keys = KEYS.map(([key, label]) => h('button', { onclick: () => act(rpc('workspace.key', { wid: wid, key: key })) }, label));
    return page(s.name || wid, '#/', h('main', { id: 'detail-body' }, detailBody()),
      h('footer', { class: 'composer' }, h('div', { class: 'keys' }, keys), h('div', { class: 'row' }, input, send)));
  }

  function fileBlock(f) {
    const pre = h('pre', { class: 'diff' });
    const block = h('details', { class: 'file' },
      h('summary', null, f.path, ' ', h('span', { class: 'add' }, '+' + f.add), ' ', h('span', { class: 'del' }, '−' + f.del)),
      pre,
      f.truncated ? h('p', { class: 'warn' }, '这个文件的改动太大，只显示了开头，完整内容请在 Mac 上查看。') : null);
    // 展开时才生成各行，避免大 diff 一次性创建上万个节点。
    block.addEventListener('toggle', () => {
      if (!block.open || pre.childNodes.length) return;
      for (const line of f.text.split('\n')) {
        let cls = '';
        if (line.startsWith('+') && !line.startsWith('+++')) cls = 'add';
        else if (line.startsWith('-') && !line.startsWith('---')) cls = 'del';
        else if (line.startsWith('@@')) cls = 'hunk';
        pre.append(h('span', cls ? { class: cls } : null, line + '\n'));
      }
    });
    return block;
  }

  function viewDiff() {
    const wid = state.route.wid, d = state.diff;
    const body = [];
    if (!d) body.push(h('p', { class: 'empty' }, '加载中…'));
    else {
      if (d.err) body.push(h('p', { class: 'warn' }, d.err));
      if (!d.files.length) body.push(h('p', { class: 'empty' }, '没有改动。'));
      for (const f of d.files) body.push(fileBlock(f));
    }
    const done = () => { location.hash = widHash(wid); };
    const note = h('textarea', { name: 'note', rows: '3', placeholder: '写清楚要改什么，会直接发给 agent', 'aria-label': '打回说明', hidden: true });
    const reject = h('button', { class: 'danger', onclick: () => {
      if (note.hidden) { note.hidden = false; note.focus(); reject.textContent = '发送打回意见'; return; }
      const text = note.value.trim();
      if (!text) { toast('请写明要改什么'); return; }
      act(rpc('workspace.review', { wid: wid, verdict: 'rejected', note: text }).then(done), '已打回，意见已发给 agent');
    } }, '打回');
    const approve = h('button', { class: 'primary', onclick: () => {
      act(rpc('workspace.review', { wid: wid, verdict: 'approved', note: '' }).then(done), '已通过，合并请在 Mac 上操作');
    } }, '通过');
    const s = summaryOf(wid) || {};
    return page('改动 · ' + (s.name || wid), widHash(wid), h('main', null, body),
      h('footer', { class: 'composer' }, note, h('div', { class: 'row' }, approve, reject)));
  }

  function viewNew() {
    const o = state.options;
    if (!o) return page('新建任务', '#/', h('main', null, h('p', { class: 'empty' }, '加载中…')));
    if (!o.repos.length || !o.agents.length) {
      return page('新建任务', '#/', h('main', null, h('p', { class: 'empty' }, '没有可用的仓库或 agent，请先在 Mac 上创建一个工作区。')));
    }
    const repo = h('select', { id: 'f-repo', name: 'repo' }, o.repos.map((r) => h('option', { value: r.id }, r.name + (r.git ? '' : '（非 git 目录）'))));
    const agent = h('select', { id: 'f-agent', name: 'agent' }, o.agents.map((a) => h('option', { value: a.name }, a.label)));
    const worktree = h('input', { type: 'checkbox', id: 'f-wt', name: 'worktree' });
    const syncWorktree = () => {
      const r = o.repos.find((x) => x.id === repo.value);
      worktree.disabled = !(r && r.git);
      worktree.checked = !!(r && r.git);
    };
    repo.addEventListener('change', syncWorktree);
    syncWorktree();
    const prompt = h('textarea', { id: 'f-prompt', name: 'prompt', rows: '6', placeholder: '描述要做的事…' });
    const submit = h('button', { class: 'primary wide', onclick: () => {
      const text = prompt.value.trim();
      if (!text) { toast('请填写任务描述'); return; }
      submit.disabled = true;
      // 建 worktree 可能要几秒到几十秒，超时放宽到 60 秒。
      rpc('workspace.create', { repo_id: repo.value, agent: agent.value, worktree: worktree.checked, prompt: text }, 60000)
        .then((w) => { toast('已创建'); location.hash = widHash(w.wid); })
        .catch((e) => { submit.disabled = false; toast(e.message || '创建失败'); });
    } }, '开始');
    return page('新建任务', '#/', h('main', null,
      h('label', { for: 'f-repo' }, '仓库'), repo,
      h('label', { for: 'f-agent' }, 'Agent'), agent,
      h('div', { class: 'check' }, worktree, h('label', { for: 'f-wt' }, '在独立的 worktree 分支里做（推荐）')),
      h('label', { for: 'f-prompt' }, '任务描述'), prompt,
      h('p', null, submit)));
  }

  function render() {
    let view;
    if (state.conn === 'unpaired' || state.conn === 'outdated') view = viewNotice();
    else if (state.route.name === 'detail') view = viewDetail();
    else if (state.route.name === 'diff') view = viewDiff();
    else if (state.route.name === 'new') view = viewNew();
    else view = viewList();
    // 事件或定时刷新会重绘当前页面：同一页面内保留滚动位置。
    const key = state.conn === 'online' ? location.hash || '#/' : state.conn;
    const prev = $app.querySelector('main');
    const top = prev && key === renderedRoute ? prev.scrollTop : 0;
    renderedRoute = key;
    $app.replaceChildren(view);
    const next = $app.querySelector('main');
    if (next && top) next.scrollTop = top;
  }

  pairIfNeeded()
    .catch(() => { state.notice = '配对失败，请检查网络后在 Mac 上重新生成二维码。'; })
    .then(() => { state.route = parseRoute(); connect(); });
})();
```

- [ ] **Step 6: 运行，确认通过**

Run: `go test -count=1 ./remote/`
Expected: PASS。

- [ ] **Step 7: 在手机尺寸的浏览器里走查**

另起一个独立 daemon，绝不碰 `18080`：

```bash
mkdir -p /tmp/hv-remote-demo
go build -o /tmp/hv-remote-demo/hivettyd ./cmd/hivettyd
env -i HOME="$HOME" USER="$USER" PATH="$PATH" /tmp/hv-remote-demo/hivettyd -port 18181 -demo > /tmp/hv-remote-demo/daemon.log 2>&1 &
echo $! > /tmp/hv-remote-demo/pid
sleep 2
curl -s -X PUT 127.0.0.1:18181/api/v1/remote -d '{"enabled":true,"bind_addr":"127.0.0.1","port":18191}'
curl -s -X POST 127.0.0.1:18181/api/v1/remote/pairing
```

把最后一条命令返回的 `url` 在浏览器里打开，视口设为 390×844（手机模拟）。逐项确认，任何一项不符就修到符合为止：

1. 打开配对链接后地址栏里不再有 `#pair=`，页面进入列表并显示「已连接」。
2. 列表里有两个演示工作区，卡片显示名称、分支、agent、状态。
3. 点进一个工作区：能看到状态、屏幕文字；在输入框里发一段话，屏幕文字里随后出现这段话。
4. 点「↵ 回车」「Esc」等按键不报错。
5. 「查看改动」：有改动时文件可以展开，增删行有颜色，长行可横向滚动。
6. 点「打回」→ 出现输入框 → 不填直接点提示「请写明要改什么」→ 填写后发送 → 回到详情页，屏幕文字里出现打回意见。
7. 「新建任务」：能选仓库和 agent，提交后跳到新工作区的详情页。
8. 浏览器控制台里没有 CSP 报错，也没有其他报错。
9. 切到系统深色外观，页面跟着变深色且文字清晰可读。
10. 用 `curl -s -X DELETE 127.0.0.1:18181/api/v1/remote/devices/<设备 ID>` 吊销（设备 ID 从 `curl -s 127.0.0.1:18181/api/v1/remote` 里取）：页面立刻变成「此设备已被移除，请重新配对」。

> 走查记录（2026-11-30）：10 项全部通过，并发现三个问题，修复已并入上面的代码：
> 1. 浏览器自动请求 `/favicon.ico` 得到 404 → `index.html` 声明空图标。
> 2. 新建任务页同一仓库出现两次（`/tmp` 与 `/private/tmp`）→ `repoEntries` 按解析符号链接后的路径去重。
> 3. agent 持续输出时状态不变、没有事件，详情页的屏幕文字停在旧内容 → 页面可见时定时刷新（详情 3 秒、列表 6 秒），内容不变不动 DOM。

收尾（只结束自己起的这个进程，不要用 `pkill hivetty` 之类按名字杀进程的命令）：

```bash
kill "$(cat /tmp/hv-remote-demo/pid)"
rm -f "$HOME/Library/Application Support/hivetty/remote-127.0.0.1_18181.json"
```

- [ ] **Step 8: 提交**

```bash
git add remote/web/app.js remote/web/app.css remote/web/manifest.webmanifest remote/web_test.go remote/gateway.go
git commit -m "feat(remote): add mobile web console"
```

---
### Task 10: Mac 设置里的「远程访问」分页

**Files:**
- Create: `remote_settings.go`
- Modify: `main.go:236-240`（`app` 结构体字段）、`main.go:2364` 附近（应用菜单）
- Modify: `font.go:296`、`font.go:312-330`（弹窗宽度、分段控件、分页分支）
- Modify: `go.mod`、`go.sum`（新增 `rsc.io/qr`）
- Test: `remote_settings_test.go`

**Interfaces:**
- Consumes: Task 8 的 `client.RemoteStatus`、`RemoteUpdate`、`RemotePairing`、`RemoteAddress`、`RemoteDevice` 与四个 `*client.Client` 方法；现有 `a.update(fn)`、`a.skipDial`、`a.notify(msg)`、`a.palette()`、`ui.Toggle`、`ui.Button`、`ui.PrimaryButton`、`ui.Text`、`ui.Textf`、`ui.Image`、`ui.DecodeImage`、`c.WriteClipboardThen`。
- Produces:
  - `type remoteAPI interface`（四个方法，`*client.Client` 满足）
  - `app` 新字段：`remoteAPI remoteAPI`、`remoteStatus client.RemoteStatus`、`remoteLoaded, remoteBusy bool`、`remoteErr string`、`remotePairing *client.RemotePairing`、`remoteQR ui.ImageSource`、`remoteQRFor string`
  - `func (a *app) openRemoteSettingsModal()`、`func (a *app) remoteSettingsTab(c *ui.Context, t *ui.Theme)`
  - 设置分页序号：`0` 字体与排版、`1` Agent 接入、`2` 远程访问

- [ ] **Step 1: 添加依赖**

Run: `go get rsc.io/qr@v0.2.0 && go mod tidy`
Expected: `go.mod` 的 `require` 里多出 `rsc.io/qr v0.2.0`，没有其他新增的直接依赖。

- [ ] **Step 2: 写失败的测试**

创建 `remote_settings_test.go`：

```go
package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
)

type fakeRemoteAPI struct {
	status   client.RemoteStatus
	err      error
	updates  []client.RemoteUpdate
	pairings int
	revoked  []string
}

func (f *fakeRemoteAPI) RemoteStatus() (client.RemoteStatus, error) { return f.status, f.err }

func (f *fakeRemoteAPI) UpdateRemote(req client.RemoteUpdate) (client.RemoteStatus, error) {
	f.updates = append(f.updates, req)
	f.status.Enabled, f.status.BindAddr, f.status.Port = req.Enabled, req.BindAddr, req.Port
	f.status.Listening = req.Enabled
	return f.status, nil
}

func (f *fakeRemoteAPI) CreateRemotePairing() (client.RemotePairing, error) {
	f.pairings++
	return client.RemotePairing{URL: "http://100.64.0.1:18090/#pair=CODE&pk=PK", ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
}

func (f *fakeRemoteAPI) RevokeRemoteDevice(id string) error {
	f.revoked = append(f.revoked, id)
	f.status.Devices = nil
	return nil
}

func newRemoteSettingsTester(t *testing.T, api *fakeRemoteAPI) (*app, *ui.Tester) {
	t.Helper()
	a := newTestWorkbench()
	a.remoteAPI = api
	a.fontOpen = true
	a.settingsTab = 2
	tt := ui.NewTester(a.view, 1240, 760)
	tt.Frame() // 首帧触发加载，回调在下一帧生效
	tt.Frame()
	return a, tt
}

func mustClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("点击 %q 失败: %v（当前文字: %v）", label, err, tt.Texts())
	}
	tt.Frame()
	tt.Frame()
}

func TestRemoteSettingsEnablePicksTailscaleAddress(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Port: 18090,
		Addresses: []client.RemoteAddress{
			{IP: "100.64.0.1", Kind: "tailscale"},
			{IP: "192.168.1.5", Kind: "lan"},
		},
	}}
	a, tt := newRemoteSettingsTester(t, api)
	if !tt.HasText("100.64.0.1（Tailscale）") || !tt.HasText("192.168.1.5（局域网）") {
		t.Fatalf("应列出可选地址并标注类型: %v", tt.Texts())
	}
	if tt.HasText("添加设备") {
		t.Fatal("未开启时不应显示添加设备")
	}

	mustClick(t, tt, "开启远程访问")
	if len(api.updates) != 1 || !api.updates[0].Enabled || api.updates[0].BindAddr != "100.64.0.1" || api.updates[0].Port != 18090 {
		t.Fatalf("开启时应默认绑定第一个地址（Tailscale）: %+v", api.updates)
	}
	if !a.remoteStatus.Enabled || !tt.HasText("添加设备") {
		t.Fatalf("开启后应显示添加设备: %v", tt.Texts())
	}
	if tt.HasText("同一网络内的其他人") {
		t.Fatal("绑定 Tailscale 地址时不应显示局域网警告")
	}

	mustClick(t, tt, "192.168.1.5（局域网）")
	if len(api.updates) != 2 || api.updates[1].BindAddr != "192.168.1.5" || !api.updates[1].Enabled {
		t.Fatalf("切换地址应保存并保持开启: %+v", api.updates)
	}
	found := false
	for _, s := range tt.Texts() {
		if strings.Contains(s, "同一网络内的其他人可能嗅探到访问凭据和代码") {
			found = true
		}
	}
	if !found {
		t.Fatalf("绑定局域网地址时应显示警告: %v", tt.Texts())
	}
}

func TestRemoteSettingsPairingAndRevoke(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Enabled: true, BindAddr: "100.64.0.1", Port: 18090, Listening: true, ListenAddr: "100.64.0.1:18090",
		Addresses: []client.RemoteAddress{{IP: "100.64.0.1", Kind: "tailscale"}},
		Devices:   []client.RemoteDevice{{ID: "dev-1", Name: "我的 iPhone", CreatedAt: time.Now()}},
	}}
	a, tt := newRemoteSettingsTester(t, api)
	if !tt.HasText("我的 iPhone") {
		t.Fatalf("应列出已配对设备: %v", tt.Texts())
	}

	mustClick(t, tt, "添加设备")
	if api.pairings != 1 || a.remotePairing == nil {
		t.Fatalf("应生成配对码: pairings=%d", api.pairings)
	}
	if !tt.HasText("http://100.64.0.1:18090/#pair=CODE&pk=PK") {
		t.Fatalf("应显示可复制的配对链接: %v", tt.Texts())
	}
	if a.remoteQR == nil {
		t.Fatal("应生成二维码图片")
	}

	mustClick(t, tt, "移除")
	if len(api.revoked) != 1 || api.revoked[0] != "dev-1" {
		t.Fatalf("应吊销 dev-1: %v", api.revoked)
	}
	if tt.HasText("我的 iPhone") {
		t.Fatal("吊销后设备应从列表消失")
	}
}

func TestRemoteSettingsShowsErrors(t *testing.T) {
	_, old := newRemoteSettingsTester(t, &fakeRemoteAPI{err: errors.New("HTTP 404: 404 page not found")})
	if !old.HasText("当前运行的 daemon 还不支持远程访问，请重启 daemon 后再试。") {
		t.Fatalf("旧 daemon 应给出明确说明: %v", old.Texts())
	}

	_, bound := newRemoteSettingsTester(t, &fakeRemoteAPI{status: client.RemoteStatus{
		Enabled: true, BindAddr: "100.64.0.1", Port: 18090, Error: "listen tcp 100.64.0.1:18090: bind: can't assign requested address",
		Addresses: []client.RemoteAddress{{IP: "192.168.1.5", Kind: "lan"}},
	}})
	if !bound.HasText("100.64.0.1（当前不可用）") {
		t.Fatalf("已保存但暂时不存在的地址仍应显示: %v", bound.Texts())
	}
	found := false
	for _, s := range bound.Texts() {
		if strings.Contains(s, "暂时无法监听") && strings.Contains(s, "can't assign requested address") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应显示监听失败原因: %v", bound.Texts())
	}
}
```

Run: `go test -count=1 . -run TestRemoteSettings`
Expected: FAIL，`a.remoteAPI undefined` 等。

- [ ] **Step 3: 加 `app` 字段**

`main.go` 的 `app` 结构体里，在 `settingsTab int` 之后加：

```go
	// 远程访问设置状态
	remoteAPI     remoteAPI // 测试注入；为 nil 时用 a.cli
	remoteStatus  client.RemoteStatus
	remoteLoaded  bool
	remoteBusy    bool
	remoteErr     string
	remotePairing *client.RemotePairing
	remoteQR      ui.ImageSource
	remoteQRFor   string
```

- [ ] **Step 4: 实现 `remote_settings.go`**

```go
package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
	"rsc.io/qr"
)

// remoteAPI 是「远程访问」分页对 daemon 的全部依赖，*client.Client 满足它。
type remoteAPI interface {
	RemoteStatus() (client.RemoteStatus, error)
	UpdateRemote(client.RemoteUpdate) (client.RemoteStatus, error)
	CreateRemotePairing() (client.RemotePairing, error)
	RevokeRemoteDevice(id string) error
}

const remoteLANWarning = "⚠ 同一网络内的其他人可能嗅探到访问凭据和代码，建议使用 Tailscale。"

func (a *app) remoteClient() remoteAPI {
	if a.remoteAPI != nil {
		return a.remoteAPI
	}
	return a.cli
}

// remoteRun 在后台执行 fn，再把它返回的回调放回 UI 线程执行。测试（skipDial）里同步执行，保证确定性。
func (a *app) remoteRun(fn func() func()) {
	run := func() {
		if apply := fn(); apply != nil {
			a.update(apply)
		}
	}
	if a.skipDial {
		run()
		return
	}
	go run()
}

func (a *app) openRemoteSettingsModal() {
	a.notifyOpen = false
	a.paletteOpen = false
	a.settingsTab = 2
	a.fontOpen = true
	a.loadRemoteStatus()
}

func remoteErrText(action string, err error) string {
	if strings.Contains(err.Error(), "HTTP 404") {
		return "当前运行的 daemon 还不支持远程访问，请重启 daemon 后再试。"
	}
	return action + "失败：" + err.Error()
}

func (a *app) loadRemoteStatus() {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.RemoteStatus()
		return func() {
			a.remoteBusy, a.remoteLoaded = false, true
			if err != nil {
				a.remoteErr = remoteErrText("读取远程访问状态", err)
				return
			}
			a.remoteErr, a.remoteStatus = "", st
		}
	})
}

// saveRemote 保存开关与绑定地址，其余设置保持不变。
func (a *app) saveRemote(enabled bool, bindAddr string) {
	if a.remoteBusy {
		return
	}
	if enabled && bindAddr == "" {
		a.remoteErr = "没有可用的网络地址，请先连接 Tailscale 或 Wi-Fi。"
		return
	}
	a.remoteBusy = true
	req := client.RemoteUpdate{Enabled: enabled, BindAddr: bindAddr, Port: a.remoteStatus.Port, Hostnames: a.remoteStatus.Hostnames}
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.UpdateRemote(req)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText("保存", err)
				return
			}
			a.remoteErr, a.remoteStatus = "", st
			if !st.Enabled {
				a.remotePairing, a.remoteQR, a.remoteQRFor = nil, nil, ""
			}
		}
	})
}

func (a *app) createRemotePairing() {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		p, err := api.CreateRemotePairing()
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText("生成配对码", err)
				return
			}
			a.remoteErr, a.remotePairing = "", &p
			a.remoteQR, a.remoteQRFor = nil, ""
			if code, qerr := qr.Encode(p.URL, qr.M); qerr == nil {
				if img, derr := ui.DecodeImage(code.PNG()); derr == nil {
					a.remoteQR, a.remoteQRFor = img, p.URL
				}
			}
		}
	})
}

func (a *app) revokeRemoteDevice(id string) {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		err := api.RevokeRemoteDevice(id)
		st, stErr := api.RemoteStatus()
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText("移除设备", err)
				return
			}
			a.remoteErr = ""
			if stErr == nil {
				a.remoteStatus = st
			}
		}
	})
}

func remoteKindLabel(kind string) string {
	switch kind {
	case "tailscale":
		return "Tailscale"
	case "lan":
		return "局域网"
	default:
		return "其他网络"
	}
}

// remoteAddressChoices 返回可选地址；已保存但当前不存在的地址（比如 Tailscale 暂时断开）也保留一项。
func remoteAddressChoices(st client.RemoteStatus) []client.RemoteAddress {
	out := append([]client.RemoteAddress(nil), st.Addresses...)
	if st.BindAddr == "" {
		return out
	}
	for _, addr := range out {
		if addr.IP == st.BindAddr {
			return out
		}
	}
	return append(out, client.RemoteAddress{IP: st.BindAddr, Kind: "missing"})
}

func (a *app) remoteSettingsTab(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	if !a.remoteLoaded && !a.remoteBusy {
		a.loadRemoteStatus()
	}
	st := a.remoteStatus
	choices := remoteAddressChoices(st)

	ui.Column(c).FillWidth().Gap(3).Children(func() {
		ui.Text(c, "远程访问").FontSize(16).FontWeight(uiWeightSemibold)
		ui.Text(c, "在手机浏览器里给 agent 派任务、看状态和改动。手机需要能直接访问到这台 Mac（推荐 Tailscale）。").
			FontSize(12).TextColor(t.TextMuted)
	})

	if a.remoteErr != "" {
		ui.Text(c, a.remoteErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
	}
	if st.ConfigError != "" {
		ui.Text(c, st.ConfigError).FontSize(12).TextColor(ui.Hex(pal.Warn))
	}
	if !a.remoteLoaded {
		ui.Text(c, "正在读取…").FontSize(12).TextColor(t.TextMuted)
		return
	}

	enabled := st.Enabled
	ui.Toggle(c.Key("remote-enabled"), &enabled, "开启远程访问").FontSize(12)
	if enabled != st.Enabled {
		bind := st.BindAddr
		if bind == "" && len(choices) > 0 {
			bind = choices[0].IP
		}
		a.saveRemote(enabled, bind)
	}

	ui.Field(c, "绑定地址", func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			if len(choices) == 0 {
				ui.Text(c, "没有检测到可用的网络地址。").FontSize(12).TextColor(t.TextMuted)
			}
			for _, addr := range choices {
				label := fmt.Sprintf("%s（%s）", addr.IP, remoteKindLabel(addr.Kind))
				if addr.Kind == "missing" {
					label = addr.IP + "（当前不可用）"
				}
				selected := addr.IP == st.BindAddr
				on := selected
				ui.Toggle(c.Key("remote-addr-"+addr.IP), &on, label).FontSize(12)
				if on && !selected {
					a.saveRemote(st.Enabled, addr.IP)
				}
			}
		})
	})

	for _, addr := range choices {
		if addr.IP == st.BindAddr && (addr.Kind == "lan" || addr.Kind == "other") {
			ui.Text(c, remoteLANWarning).FontSize(12).TextColor(ui.Hex(pal.Warn))
		}
	}

	if !st.Enabled {
		return
	}
	switch {
	case st.Listening:
		ui.Textf(c, "正在监听 %s", st.ListenAddr).FontSize(12).TextColor(t.TextMuted)
	case st.Error != "":
		ui.Textf(c, "暂时无法监听，每 10 秒自动重试：%s", st.Error).FontSize(12).TextColor(ui.Hex(pal.Warn))
	default:
		ui.Text(c, "正在启动监听…").FontSize(12).TextColor(t.TextMuted)
	}

	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "配对后的设备可以让 agent 在这台 Mac 上执行任何操作，请只配对你自己的设备。").
			FontSize(12).TextColor(t.TextMuted).Grow(1)
		ui.Button(c.Key("remote-pair"), "添加设备").Height(26).Radius(radiusSm).FontSize(11).
			Disabled(a.remoteBusy).OnClick(a.createRemotePairing)
	})

	if p := a.remotePairing; p != nil {
		ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
			if a.remoteQR != nil && a.remoteQRFor == p.URL {
				ui.Image(c, a.remoteQR).Size(168, 168)
			}
			ui.Column(c).Grow(1).Gap(6).Children(func() {
				if left := time.Until(p.ExpiresAt); left > 0 {
					ui.Textf(c, "用手机相机扫码，约 %d 分钟内有效，只能用一次。", int(left.Minutes())+1).FontSize(12)
				} else {
					ui.Text(c, "这个二维码已过期，请重新点「添加设备」。").FontSize(12).TextColor(ui.Hex(pal.Warn))
				}
				ui.Text(c, p.URL).FontSize(11).TextColor(t.TextMuted)
				ui.Button(c.Key("remote-copy"), "复制链接").Height(24).Radius(radiusSm).FontSize(11).OnClick(func() {
					c.WriteClipboardThen(p.URL, func(err error) {
						if err != nil {
							a.notifyErr("复制失败", err)
							return
						}
						a.notify("配对链接已复制")
					})
				})
			})
		})
	}

	ui.Textf(c, "已配对设备 · %d", len(st.Devices)).FontSize(11).FontWeight(uiWeightSemibold).TextColor(t.TextMuted)
	for _, dev := range st.Devices {
		ui.Row(c.Key("remote-dev-" + dev.ID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(1).Children(func() {
				ui.Text(c, dev.Name).FontSize(12)
				used := "尚未使用"
				if !dev.LastUsedAt.IsZero() {
					used = "最近使用 " + dev.LastUsedAt.Local().Format("01-02 15:04")
				}
				ui.Textf(c, "配对于 %s · %s", dev.CreatedAt.Local().Format("2006-01-02 15:04"), used).
					FontSize(11).TextColor(t.TextMuted)
			})
			ui.Button(c.Key("remote-revoke-"+dev.ID), "移除").Height(24).Radius(radiusSm).FontSize(11).
				Disabled(a.remoteBusy).OnClick(func() { a.revokeRemoteDevice(dev.ID) })
		})
	}
}
```

- [ ] **Step 5: 把分页接进设置弹窗与菜单**

`font.go`，弹窗宽度处改为：

```go
	modalW := float32(490)
	switch a.settingsTab {
	case 1:
		modalW = 580
	case 2:
		modalW = 540
	}
```

分段控件那两行改为：

```go
				seg := ui.Segmented(c.Key("settings-tab"), &a.settingsTab, "字体与排版", "Agent 接入", "远程访问").Label("设置分类")
				if seg.Changed() && a.settingsTab == 1 && !a.agentScanned {
					a.scanAgentsAsync()
				}
				if seg.Changed() && a.settingsTab == 2 {
					a.loadRemoteStatus()
				}
```

在 `if a.settingsTab == 1 { … return }` 这个分支之后紧接着加：

```go
			if a.settingsTab == 2 {
				a.remoteSettingsTab(c, t)
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spacer(c)
					ui.PrimaryButton(c.Key("remote-settings-done"), "完成").OnClick(func() {
						a.fontOpen = false
					})
				})
				return
			}
```

`main.go` 应用菜单里「Agent 接入设置…」那一项之后加：

```go
				{Label: "远程访问设置…", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.openRemoteSettingsModal)
				}},
```

- [ ] **Step 6: 运行，确认通过**

Run: `go test -count=1 . -run 'TestRemoteSettings|TestFontModal|TestAgentSettings' && go tool mygo vet .`
Expected: PASS。排查提示：

- `tt.Click` 找不到文字时，失败信息里会打印当前全部文字，据此确认分页是否渲染出来。
- 若 `ui.Toggle` 在同一帧里既渲染又被改值导致重复保存，以 `agent_settings.go:479` 的写法为准（局部变量 + 与旧值比较），这里已经是同样的模式。
- 若 `ui.Row(c.Key(...))` 这种给容器加 Key 的写法编译不过，去掉容器上的 Key，只保留按钮上的 Key。
- 若弹窗内容超出窗口高度导致底部元素点不到，把「已配对设备」列表包进 `ui.Scroll(c.Key("remote-devices-scroll")).MaxHeight(160).FillWidth().Children(func() { … })`（`agent_settings.go:377` 有同样的用法）。

- [ ] **Step 7: 全量回归并提交**

Run: `go build ./... && go vet ./... && go test -count=1 ./...`
Expected: 全部 PASS。

```bash
git add remote_settings.go remote_settings_test.go font.go main.go go.mod go.sum
git commit -m "feat: add remote access settings tab with pairing QR code"
```

---

### Task 11: 实测权限确认按键并填表

这一步需要真实的 Claude Code（和 Codex，如果本机已安装并登录）。全程在独立 daemon 里做，不碰 `18080`。

**Files:**
- Modify: `remote/engine_backend.go`（`permissionKeys`）
- Modify: `engine/hooks.go`（仅当 Codex 实测可行时）
- Test: `remote/engine_backend_test.go`

**Interfaces:**
- Consumes: Task 6 的 `permissionKeys`、`permissionKeySet`；Task 9 Step 7 的独立 daemon 启动方式。
- Produces: `permissionKeys` 中经过实测的条目。

- [ ] **Step 1: 起独立 daemon 并建一个 Claude Code 工作区**

```bash
mkdir -p /tmp/hv-perm-probe/repo && cd /tmp/hv-perm-probe/repo && git init -q -b main && git commit -q --allow-empty -m init && cd -
go build -o /tmp/hv-perm-probe/hivettyd ./cmd/hivettyd
env -i HOME="$HOME" USER="$USER" PATH="$PATH" /tmp/hv-perm-probe/hivettyd -port 18182 -repo /tmp/hv-perm-probe/repo -no-restore > /tmp/hv-perm-probe/daemon.log 2>&1 &
echo $! > /tmp/hv-perm-probe/pid
sleep 2
curl -s 127.0.0.1:18182/api/v1/agents | head -c 600
```

确认输出里 `claude` 的 `available` 为 `true`。若本机 Claude Code 的 hooks 没有装到这个 daemon 地址上，状态不会变成 `blocked`，此时本任务对 Claude Code 的结论是「无法验证」，跳到 Step 5 并保持表为空。

创建工作区并让它请求一次权限（`touch` 默认不在免确认名单里）：

```bash
WID=$(curl -s -X POST 127.0.0.1:18182/api/v1/workspaces -d '{"agent":"claude","kind":"local","dir":"/tmp/hv-perm-probe/repo","prompt":"请运行 shell 命令 touch /tmp/hv-perm-probe/allowed-1 ，不要做别的事"}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["id"])')
sleep 20
curl -s "127.0.0.1:18182/api/v1/workspaces/$WID" | python3 -c 'import sys,json;d=json.load(sys.stdin);print(d["agent_state"],d["state_reason"])'
curl -s "127.0.0.1:18182/api/v1/workspaces/$WID/output?lines=40"
```

Expected: `agent_state` 为 `blocked`，输出末尾是确认提示（形如「Do you want to proceed?」加带编号的选项）。把提示的原文记进提交说明。若首次启动先出现「是否信任此目录」，用 `curl -s -X POST "127.0.0.1:18182/api/v1/workspaces/$WID/input" -d '{"data":"\r"}'` 确认后再等一次。

- [ ] **Step 2: 验证「允许」的按键**

候选是数字 `1`（直接选中第一项「Yes」）。发送并确认命令真的执行了：

```bash
curl -s -X POST "127.0.0.1:18182/api/v1/workspaces/$WID/input" -d '{"data":"1"}'
sleep 8
ls -l /tmp/hv-perm-probe/allowed-1
```

Expected: 文件存在。若不存在，查看输出里光标停在哪一项，改试 `\r`（回车确认默认项）；两者都不行则 Claude Code 记为「无法验证」。

- [ ] **Step 3: 验证「拒绝」的按键**

再触发一次权限请求，候选是 `Esc`：

```bash
curl -s -X POST "127.0.0.1:18182/api/v1/workspaces/$WID/input" -d '{"data":"请运行 shell 命令 touch /tmp/hv-perm-probe/denied-1 ，不要做别的事","paste":true,"submit":true}'
sleep 20
curl -s -X POST "127.0.0.1:18182/api/v1/workspaces/$WID/input" -d '{"data":"\u001b"}'
sleep 8
ls /tmp/hv-perm-probe/denied-1 2>&1; curl -s "127.0.0.1:18182/api/v1/workspaces/$WID/output?lines=15"
```

Expected: 文件**不存在**，且输出显示请求被取消、agent 回到等待输入。若 `Esc` 之后文件被创建了，说明这个键不是拒绝，Claude Code 的「拒绝」记为「无法验证」。

- [ ] **Step 4: 按实测结果填表并加测试**

只有 Step 2、3 都得到预期结果时才加 Claude Code 的条目。`remote/engine_backend.go`：

```go
// permissionKeys 是各 agent 权限确认提示的应答按键。只收录逐一实测过的 agent：
// 表里没有的 agent，手机上不显示「允许 / 拒绝」，只显示权限内容。
//
// claude：<实测日期>、Claude Code <claude --version 的输出> 实测。提示为带编号的选项列表，
// 按 "1" 直接选中第一项「Yes」；Esc 取消本次请求。
var permissionKeys = map[string]permissionKeySet{
	"claude": {allow: []byte("1"), deny: []byte("\x1b")},
}
```

注释里的日期、版本号和按键必须写 Step 2、3 中实际观察到的值；若实测出的「允许」键是回车，就写 `[]byte("\r")`。

`remote/engine_backend_test.go` 末尾加：

```go
// 按键表里的每一项都必须同时有「允许」和「拒绝」，且互不相同。
func TestPermissionKeyTableIsWellFormed(t *testing.T) {
	for agent, set := range permissionKeys {
		if agent != strings.ToLower(agent) {
			t.Fatalf("按键表的 agent 名必须小写: %q", agent)
		}
		if len(set.allow) == 0 || len(set.deny) == 0 {
			t.Fatalf("%s 的允许/拒绝按键都不能为空", agent)
		}
		if string(set.allow) == string(set.deny) {
			t.Fatalf("%s 的允许与拒绝不能是同一个按键", agent)
		}
	}
}
```

Codex：它的 notify 载荷里没有工具名，Task 2 没有为它生成权限请求，所以即使实测出按键，手机上也不会出现「允许 / 拒绝」。本任务不为 Codex 填表；在提交说明里写明这一点。

- [ ] **Step 5: 清理并提交**

```bash
kill "$(cat /tmp/hv-perm-probe/pid)"
rm -f "$HOME/Library/Application Support/hivetty/remote-127.0.0.1_18182.json" "$HOME/Library/Application Support/hivetty/daemon-127.0.0.1_18182.json"
rm -rf /tmp/hv-perm-probe
go test -count=1 ./remote/
```

Expected: PASS。

```bash
git add remote/engine_backend.go remote/engine_backend_test.go
git commit -m "feat(remote): enable allow/deny buttons for verified agents"
```

提交说明正文写明：实测的 agent 与版本、确认提示原文、每个按键的实际效果；以及哪些 agent 没有验证、原因是什么。若一个都没验证成，按键表保持为空，提交信息改为 `test(remote): check permission key table invariants`。

---

### Task 12: 文档与收尾

**Files:**
- Modify: `README.md`、`CHANGELOG.md`

**Interfaces:**
- Consumes: 全部前序任务。
- Produces: 用户文档。版本号与发版不在本计划内，由用户决定时机。

- [ ] **Step 1: README 增加「远程访问」一节**

在 README 介绍 CLI / MCP 的章节之后加（标题层级与相邻章节一致）：

```markdown
## 远程访问（手机控制台）

Hivetty 在 Mac 上运行时，可以用手机浏览器给 agent 派任务、看状态和最新回复、看 diff 并通过或打回。

1. 让手机能直接访问到这台 Mac。推荐在两台设备上都装 [Tailscale](https://tailscale.com) 并登录同一账号；同一 Wi-Fi 也可以。
2. 打开「设置 → 远程访问」，开启并选择绑定地址。
3. 点「添加设备」，用手机相机扫描二维码。二维码 5 分钟内有效，只能用一次。

需要知道的几点：

- **配对的设备等于完全控制这台 Mac。** 能给 agent 发话，就能让它以你的身份执行任何操作。只配对你自己的设备，丢失设备后立即在设置里「移除」。
- **直连是明文 HTTP。** 走 Tailscale 时由它加密；走普通局域网时，同一网络里的人可能嗅探到访问凭据和代码。
- 远程访问默认关闭，只监听你选定的那一个地址。
- 手机上看到的是文字：agent 的最新回复和屏幕文字，不是完整终端。合并、提交和创建 PR 仍在 Mac 上操作。
- 「允许 / 拒绝」按钮只对实测过确认按键的 agent 显示；其他 agent 请对照屏幕文字，用页面底部的按键应答。
- 升级到带这项功能的版本后，需要重启 daemon（或重启电脑）才会生效。
```

最后一条关于按钮的说明要与 Task 11 的实际结果一致：若按键表为空，改成「当前版本暂不提供『允许 / 拒绝』按钮，请对照屏幕文字，用页面底部的按键应答。」

- [ ] **Step 2: CHANGELOG 增加未发布条目**

在 `CHANGELOG.md` 的 `## [0.3.1]` 之前加：

```markdown
## [Unreleased]

### Added

- **远程访问（手机控制台）**：在「设置 → 远程访问」开启后，手机扫码配对，即可在浏览器里查看各工作区状态与 agent 的最新回复、新建任务、给 agent 发消息、查看 diff 并通过或打回（打回意见直接发给 agent）。daemon 内置独立网关，默认关闭，只监听选定的单个地址；每台设备单独配对、可随时移除；校验 Host 与 Origin，握手通过前不发送任何数据。推荐配合 Tailscale 使用；升级后需重启 daemon 才会启用。
```

- [ ] **Step 3: 最终验证**

```bash
go build ./... && go vet ./... && go tool mygo vet . && go test -count=1 -timeout=10m ./...
go test -count=1 -race ./remote/ ./engine/
git status --short
```

Expected: 全部通过；`git status` 只剩 README 与 CHANGELOG 两个待提交文件。

- [ ] **Step 4: 提交**

```bash
git add README.md CHANGELOG.md
git commit -m "docs: document remote access"
```

- [ ] **Step 5: 交给用户做真机验收**

以下两件事需要用户本人完成或明确同意，执行者不要自行去做：

1. 让本机正在运行的 Hivetty 用上新代码需要重启 GUI 和 daemon，daemon 重启会打断正在跑的 agent 会话。
2. 用真手机扫码，按 Task 9 Step 7 的清单在手机上走一遍。

向用户报告：分支名、提交列表、测试结果、Task 11 的实测结论，并询问是否现在重启 daemon 做真机验收。
