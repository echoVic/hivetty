# 手机推送通知 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** agent 等你确认或做完时，手机即使没开着远程控制台也能收到系统通知；点通知直接打开对应 Mac 的那个工作区。

**Architecture:** engine 给每条工作区通知标上「是否推到手机」。daemon 里新增 `remote.Notifier`：把要推的通知按工作区合并 1.5 秒、跳过正开着控制台的手机、限速，然后用标准 Web Push（RFC 8291 加密、RFC 8292 签名，只用标准库）直接发给 Apple / Google / Mozilla 的推送服务，中继不参与。订阅由手机页面建立：页面生成签名密钥、向浏览器订阅，经已有的端到端加密通道用 `push.register` 交给每台配对的 Mac。手机上的 Service Worker（`sw.js`）收到推送后显示通知，点通知打开 `#open=<Mac>:<工作区>`。

**Tech Stack:** Go 1.27 标准库（`crypto/ecdh`、`crypto/ecdsa`、`crypto/hkdf`、`crypto/aes`、`net/http`），原生 JS（无构建）、Service Worker、Push API、WebCrypto，node 跑页面逻辑检查。

**Spec:** `docs/superpowers/specs/2026-12-05-phone-push-design.md`

## Global Constraints

- **先做完「选目录」计划**（`docs/superpowers/plans/2026-12-05-phone-folder-picker.md`），在同一个分支 `feat/phone-folders` 上接着做。本计划里的 diff 以那份计划做完后的代码为基准；行号对不上时按上下文找位置，仓库里的名字、签名和 diff 不一致时以仓库为准做最小调整，并在汇报里列出偏离之处。
- 不加新的 Go 依赖。
- `engine`、`engine/pty`、`server`、`remote`、`client` 包里每一个带汉字的字符串字面量（注释、`_test.go`、`log.Printf` 的参数除外）都要在 `daemontext/english.go` 有英文，键保留格式动词；改完运行 `go generate ./daemontext`（重新生成 `remote/web/daemon_texts.js`）。`go test ./daemontext` 会指出缺的。
- 页面文字一律写成 `t('…')`，英文加进 `remote/web/i18n.js` 的 `EN`。`TestWebConsoleStringsAllHaveEnglish` 在 Task 6 里扩到 `app.js`、`push.js`、`sw.js` 三个文件：不经过 `t()` 的汉字（`//` 注释除外）、`i18n.js` 里页面不再用的条目都会让它失败。不要用 `/* */` 写中文注释。
- 页面只用 `h()` 建节点，不用 `innerHTML` 一类的 API（`TestWebAppNeverInjectsHTML`）。
- Mac 界面文字走 `tr()`。本计划只用到 `tr("通知")`，`i18n_en.go` 里已经有这个键，不要再加一遍（重复的 map 键编译不过）。
- 格式化用工具链自带的 gofmt：`"$(go env GOROOT)/bin/gofmt"`，不要用 PATH 上的 `gofmt`（版本不同，CI 会报格式错）。
- 不提交、不推送：用户说提交时才提交。
- 不碰 `build/darwin-arm64`，不杀任何 daemon 或 cmux 进程，测试 daemon 用独立的 HOME 和端口；停进程前先确认那个 PID 的命令行。
- 不打印、不记录任何密钥：推送订阅里的 `vapid_private`、`auth`，远程访问配置文件的内容，都不要 `cat`、不要写进日志或汇报。
- 会在屏幕上弹窗或弹通知的操作（Task 7 Step 1），先征得用户同意。
- 推送内容的字段、长度和请求头逐字按规格：`{"v":1,"mac","wid","name"(40 字),"agent","kind":waiting|done|notify,"text"(80 字),"at"}`；`TTL: 3600`；`Urgency: high`（`waiting`）或 `normal`；`Topic` 是 base64url(SHA-256(房间号 + 工作区 ID)) 的前 32 个字符；合并 1.5 秒；前台 = 报告可见且 15 秒内发过请求；每台设备每分钟 30 条；发送超时 10 秒。
- 端点白名单逐字按规格：`https`，主机是 `fcm.googleapis.com`、`updates.push.services.mozilla.com`，或以 `.push.apple.com`、`.notify.windows.com` 结尾；不带端口、不带用户信息。

## File Structure

| 文件 | 职责 |
|---|---|
| `engine/hooks.go`、`engine/workspace.go`（改） | `HookEvent.NoPush`；`EventNotification` 的 `Data` 带 `push`；`NotifyWithoutPush` |
| `server/workspaces.go`、`client/workspaces.go`（改） | `POST /notify` 可带 `"push": false`；Mac 界面转述通知时带上 |
| `remote/webpush.go`（新） | RFC 8291 加密、RFC 8292 签名、端点白名单、发一条推送、校验订阅 |
| `remote/session.go`（新） | `Session`：一条连接的设备、前台状态、最近请求时间；放进 `ctx` |
| `remote/protocol.go`、`remote/gateway.go`（改） | `Serve` 建 `Session`；连接登记表判断设备是否在前台；网关接上 `Notifier` |
| `remote/config.go`、`remote/devices.go`、`remote/local_api.go`（改） | `Device.Push`、`SetPush`、`dropPush`；设备列表的 `push` 字段 |
| `remote/notifier.go`（新） | `Notifier`：合并、筛设备、限速、组装内容、发送、订阅失效时清理；`PushService` 接口 |
| `remote/handlers.go`、`remote/engine_backend.go`（改） | 四个新方法、能力 `push`；`Backend.Notifications()` |
| `client/remote.go`、`remote_settings.go`（改） | Mac 设置里已配对设备旁的「通知」标签 |
| `remote/web/push.js`（新） | 页面和 Service Worker 共用：通知文字、配对链接、`#open=`、状态判断、签名密钥、订阅 |
| `remote/web/sw.js`（新） | Service Worker：显示通知、点通知打开工作区 |
| `remote/web/app.js`、`index.html`、`app.css`、`i18n.js`、`manifest.webmanifest`（改） | 设置页、开关、粘贴配对链接、打开指定工作区、图标 |
| `remote/web/icon-192.png`、`icon-512.png`、`icon-180.png`（新） | 从 `resources/icon.png` 缩出 |
| `remote/testdata/push_check.js`（新） | node 检查 `push.js` |
| 各 `_test.go`（新、改） | 见各任务 |
| `daemontext/english.go`、`remote/web/daemon_texts.js`（改，后者生成） | 新 daemon 文字的英文 |
| 规格、`README.md`、`CHANGELOG.md`（改） | 文档 |

---

### Task 1: engine：通知带「是否推到手机」

**Files:**
- Test: `engine/push_flag_test.go`（新）、`cmd/hivettyd/workspaces_test.go`、`client/client_test.go`
- Modify: `engine/hooks.go`、`engine/workspace.go`、`server/workspaces.go`、`client/workspaces.go`

**Interfaces:**
- Produces（Task 4 用）：
  - `HookEvent.NoPush bool`（`json:"no_push,omitempty"`）
  - `EventNotification` 事件的 `Data["push"]`（`bool`）
  - `func (m *WorkspaceManager) NotifyWithoutPush(wid, title, body string) (*Workspace, error)`；`Notify` 的签名不变，推。
  - `POST /api/v1/workspaces/{wid}/notify` 的请求体可带 `"push": false`；`client.NotifyWorkspace` 总是带。

规格 §5.1 的表：只有「Claude 做完后闲置 60 秒的提醒」（`idle_prompt`）、「子 agent 做完」（`SubagentStop`）和「Mac 界面转述自己显示过的通知」不推，其余都推。桌面通知的行为不变。

- [ ] **Step 1: 写失败的测试**

`engine/push_flag_test.go`：

```go
package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 设计 §5.1：哪些通知推到手机。子 agent 做完、做完后闲置 60 秒的提醒不推，其余都推。
func TestHookNotificationsMarkWhichOnesPush(t *testing.T) {
	cases := []struct {
		name   string
		ev     HookEvent
		noPush bool
	}{
		{"Claude PermissionRequest", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"PermissionRequest","tool_name":"Bash"}`)), false},
		{"Claude permission_prompt", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Approve?"}`)), false},
		{"Claude elicitation_dialog", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Notification","notification_type":"elicitation_dialog","message":"Pick one"}`)), false},
		{"Claude idle_prompt", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Notification","notification_type":"idle_prompt","message":"Idle"}`)), true},
		{"Claude 其他 Notification", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Notification","message":"Hi"}`)), false},
		{"Claude Stop", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Stop","last_assistant_message":"改好了"}`)), false},
		{"Claude SubagentStop", ParseClaudeHookPayload("", []byte(`{"hook_event_name":"SubagentStop","last_assistant_message":"子任务好了"}`)), true},
		{"Codex agent-turn-complete", ParseCodexHookPayload(`{"type":"agent-turn-complete","last-assistant-message":"done"}`, nil), false},
		{"Codex 审批", ParseCodexHookPayload(`{"type":"approval-requested","message":"Need approval"}`, nil), false},
		{"Codex 其他带消息的", ParseCodexHookPayload(`{"type":"something","message":"hello"}`, nil), false},
	}
	for _, c := range cases {
		if !c.ev.Notify {
			t.Errorf("%s 应是一条通知: %+v", c.name, c.ev)
		}
		if c.ev.NoPush != c.noPush {
			t.Errorf("%s 的 NoPush = %v，应为 %v", c.name, c.ev.NoPush, c.noPush)
		}
	}
}

// EventNotification 的 Data 里带 push：hook 通知按 NoPush 取反，Notify 推，NotifyWithoutPush 不推。
func TestNotificationEventsCarryPushFlag(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sm := newWorkspaceTestManager(t, dir, Agent{Name: "shell", Bin: "sh", Desc: "sh"})
	s, err := sm.Create(CreateWorkspaceRequest{Agent: "shell", Kind: WorkspaceKindLocal, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	events, unsub := sm.SubscribeEvents()
	defer unsub()
	next := func(what string) map[string]any {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type == EventNotification && ev.WorkspaceID == s.ID {
					return ev.Data
				}
			case <-deadline:
				t.Fatalf("等不到 %s 的通知事件", what)
			}
		}
	}

	if _, err := sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, Notify: true, Title: "Claude", Body: "改好了"}); err != nil {
		t.Fatal(err)
	}
	if d := next("hook"); d["push"] != true || d["body"] != "改好了" {
		t.Fatalf("hook 通知应推送: %v", d)
	}
	if _, err := sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, Notify: true, NoPush: true, Title: "Claude", Body: "闲着"}); err != nil {
		t.Fatal(err)
	}
	if d := next("NoPush 的 hook"); d["push"] != false {
		t.Fatalf("NoPush 的 hook 通知不应推送: %v", d)
	}
	if _, err := sm.Notify(s.ID, "构建", "通过了"); err != nil {
		t.Fatal(err)
	}
	if d := next("Notify"); d["push"] != true || d["title"] != "构建" {
		t.Fatalf("Notify 应推送: %v", d)
	}
	if _, err := sm.NotifyWithoutPush(s.ID, "构建", "又通过了"); err != nil {
		t.Fatal(err)
	}
	if d := next("NotifyWithoutPush"); d["push"] != false {
		t.Fatalf("NotifyWithoutPush 不应推送: %v", d)
	}
	if got := s.Info().UnreadCount; got != 4 {
		t.Fatalf("四条通知都应计入未读，实际 %d", got)
	}
}
```
按下面的 diff 在两个已有的测试文件末尾各加一个测试：

`cmd/hivettyd/workspaces_test.go`：

```diff
--- a/cmd/hivettyd/workspaces_test.go
+++ b/cmd/hivettyd/workspaces_test.go
@@ -656,3 +656,42 @@ func TestWorkspaceRunAndOSC7501Status(t *testing.T) {
 	}
 	t.Fatalf("GET /workspaces 未反映 OSC 7501 blocked(question) progress=80")
 }
+
+// POST /notify 带 "push": false 时只在 Mac 上记一条通知，不推到手机（Mac 上的界面转述它显示过的通知时用）。
+func TestNotifyEndpointCanSkipPush(t *testing.T) {
+	ts, sm := newV3TestServer(t)
+	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "n", Agent: "test-sh", Kind: engine.WorkspaceKindLocal})
+	if err != nil {
+		t.Fatal(err)
+	}
+	events, unsub := sm.SubscribeEvents()
+	defer unsub()
+	for _, c := range []struct {
+		body string
+		push bool
+	}{
+		{`{"title":"构建","body":"通过了"}`, true},
+		{`{"title":"构建","body":"又通过了","push":false}`, false},
+	} {
+		resp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/notify", "application/json", strings.NewReader(c.body))
+		if err != nil || resp.StatusCode != http.StatusOK {
+			t.Fatalf("notify 失败: err=%v resp=%v", err, resp)
+		}
+		resp.Body.Close()
+		deadline := time.After(3 * time.Second)
+	wait:
+		for {
+			select {
+			case ev := <-events:
+				if ev.Type == engine.EventNotification && ev.WorkspaceID == s.ID {
+					if ev.Data["push"] != c.push {
+						t.Fatalf("%s：push 应为 %v，实际 %v", c.body, c.push, ev.Data)
+					}
+					break wait
+				}
+			case <-deadline:
+				t.Fatalf("%s：等不到通知事件", c.body)
+			}
+		}
+	}
+}
```
`client/client_test.go`：

```diff
--- a/client/client_test.go
+++ b/client/client_test.go
@@ -73,3 +73,23 @@ func TestListAndCreateWorkspace(t *testing.T) {
 		t.Fatalf("CreateWorkspace 结果异常: %+v", ws)
 	}
 }
+
+// NotifyWorkspace 是 Mac 上的界面在转述它已经显示过的通知，带 push:false，daemon 不再推到手机。
+func TestNotifyWorkspaceDoesNotPushToPhones(t *testing.T) {
+	var got map[string]any
+	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
+		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/workspaces/ws-1/notify" {
+			t.Errorf("请求不对: %s %s", r.Method, r.URL.Path)
+		}
+		_ = json.NewDecoder(r.Body).Decode(&got)
+		w.Header().Set("Content-Type", "application/json")
+		_, _ = w.Write([]byte(`{"id":"ws-1"}`))
+	}))
+	defer srv.Close()
+	if _, err := New(srv.URL).NotifyWorkspace("ws-1", "修复登录", "等待确认"); err != nil {
+		t.Fatal(err)
+	}
+	if got["title"] != "修复登录" || got["body"] != "等待确认" || got["push"] != false {
+		t.Fatalf("请求体应带 push:false: %v", got)
+	}
+}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test -count=1 -run 'TestHookNotificationsMarkWhichOnesPush|TestNotificationEventsCarryPushFlag' ./engine/
go test -count=1 -run TestNotifyEndpointCanSkipPush ./cmd/hivettyd/
go test -count=1 -run TestNotifyWorkspaceDoesNotPushToPhones ./client/
```

Expected: `engine` 编译失败（`HookEvent` 没有 `NoPush`、没有 `NotifyWithoutPush`）；`cmd/hivettyd` 失败在「push 应为 false」；`client` 失败在「请求体应带 push:false」。

- [ ] **Step 3: 实现**

`engine/hooks.go`：

```diff
--- a/engine/hooks.go
+++ b/engine/hooks.go
@@ -37,6 +37,8 @@ type HookEvent struct {
 	// PermissionTool / PermissionInput 描述一次等待用户确认的权限请求。
 	PermissionTool  string `json:"permission_tool,omitempty"`
 	PermissionInput string `json:"permission_input,omitempty"`
+	// NoPush 表示这条通知只在 Mac 上显示，不推到手机（子 agent 做完、做完后闲置的提醒）。
+	NoPush bool `json:"no_push,omitempty"`
 }
 
 var claudeHookEvents = []string{
@@ -173,6 +175,7 @@ func ParseClaudeHookPayload(eventArg string, stdin []byte) HookEvent {
 		case "idle_prompt":
 			ev.State = AgentStateIdle
 			ev.Detail = "等待输入"
+			ev.NoPush = true
 		}
 		ev.Notify = true
 		ev.Title = strings.TrimSpace(payload.Title)
@@ -194,6 +197,8 @@ func ParseClaudeHookPayload(eventArg string, stdin []byte) HookEvent {
 		}
 		if evName == "Stop" {
 			ev.FullMessage = capBytes(payload.LastAssistantMessage, maxHookFullMessage)
+		} else {
+			ev.NoPush = true
 		}
 	case "SessionEnd":
 		ev.State = AgentStateIdle
```
`engine/workspace.go`：

```diff
--- a/engine/workspace.go
+++ b/engine/workspace.go
@@ -1074,7 +1074,7 @@ func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
 			TerminalID:  strings.TrimSpace(ev.TerminalID),
 			Detail:      notifyBody,
 			At:          now,
-			Data:        map[string]any{"title": notifyTitle, "body": notifyBody},
+			Data:        map[string]any{"title": notifyTitle, "body": notifyBody, "push": !ev.NoPush},
 		})
 	}
 	return true, nil
@@ -1902,8 +1902,17 @@ func (m *WorkspaceManager) SetStatus(wid, status string) (*Workspace, error) {
 	return s, nil
 }
 
-// Notify 为工作区记录一条新通知并递增未读计数。
+// Notify 为工作区记录一条新通知并递增未读计数；远程访问开着时也推到配对的手机。
 func (m *WorkspaceManager) Notify(wid, title, body string) (*Workspace, error) {
+	return m.notify(wid, title, body, true)
+}
+
+// NotifyWithoutPush 与 Notify 相同，但不推到手机：Mac 上的界面转述它已经显示过的通知时用。
+func (m *WorkspaceManager) NotifyWithoutPush(wid, title, body string) (*Workspace, error) {
+	return m.notify(wid, title, body, false)
+}
+
+func (m *WorkspaceManager) notify(wid, title, body string, push bool) (*Workspace, error) {
 	s, err := m.Get(wid)
 	if err != nil {
 		return nil, err
@@ -1924,7 +1933,7 @@ func (m *WorkspaceManager) Notify(wid, title, body string) (*Workspace, error) {
 		WorkspaceID: s.ID,
 		Detail:      body,
 		At:          now,
-		Data:        map[string]any{"title": title, "body": body},
+		Data:        map[string]any{"title": title, "body": body, "push": push},
 	})
 	return s, nil
 }
```
`server/workspaces.go`：

```diff
--- a/server/workspaces.go
+++ b/server/workspaces.go
@@ -271,12 +271,18 @@ func AddWorkspaceRoutes(mux *http.ServeMux, wm *engine.WorkspaceManager) {
 		var body struct {
 			Title string `json:"title"`
 			Body  string `json:"body"`
+			// Push 为 false 时不推到手机；不带时推。
+			Push *bool `json:"push"`
 		}
 		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
 			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
 			return
 		}
-		if _, err := wm.Notify(ws.ID, body.Title, body.Body); err != nil {
+		notify := wm.Notify
+		if body.Push != nil && !*body.Push {
+			notify = wm.NotifyWithoutPush
+		}
+		if _, err := notify(ws.ID, body.Title, body.Body); err != nil {
 			writeErr(w, http.StatusBadRequest, err)
 			return
 		}
```
`client/workspaces.go`：

```diff
--- a/client/workspaces.go
+++ b/client/workspaces.go
@@ -282,11 +282,12 @@ func (c *Client) SetWorkspaceStatus(wid, status string) (Workspace, error) {
 	return ws, err
 }
 
-// NotifyWorkspace 向工作区发送通知并点亮未读标记。
+// NotifyWorkspace 向工作区发送通知并点亮未读标记。调用它的是 Mac 上的界面，在转述自己已经显示过的通知
+// （工作区转为等待确认、终端提醒），所以带 push:false：agent 的 hook 已经推过手机，不再推第二遍。
 func (c *Client) NotifyWorkspace(wid, title, body string) (Workspace, error) {
 	var ws Workspace
 	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/notify",
-		map[string]string{"title": title, "body": body}, &ws)
+		map[string]any{"title": title, "body": body, "push": false}, &ws)
 	return ws, err
 }
 
```

- [ ] **Step 4: 运行，确认通过**

```bash
"$(go env GOROOT)/bin/gofmt" -l engine server client cmd   # 应无输出
go test -count=1 -run 'TestHookNotificationsMarkWhichOnesPush|TestNotificationEventsCarryPushFlag|TestParseClaudeAndCodexHookPayloads|TestWorkspaceMetadataNotifyRenameStatus' ./engine/
go test -count=1 -run 'TestNotifyEndpointCanSkipPush|TestWorkspacePatchNotifyAndRead' ./cmd/hivettyd/
go test -count=1 ./client/
```

Expected: 全部 PASS。

- [ ] **Step 5: 不提交**（Global Constraints：用户说提交时才提交）。

---

### Task 2: Web Push：加密、签名、发送

**Files:**
- Create: `remote/webpush.go`
- Test: `remote/webpush_test.go`
- Modify: `daemontext/english.go`、`remote/web/daemon_texts.js`（生成）

**Interfaces:**
- Produces（Task 4 用）：
  - `type pushRequest struct{ Endpoint, P256dh, Auth, VAPIDPublic, VAPIDPriv, Subject string; Payload []byte; Urgency, Topic string }`
  - `func sendPush(ctx context.Context, client *http.Client, req pushRequest, now time.Time) error`：2xx 返回 nil；404/410 返回 `errPushGone`；端点不在白名单或订阅字段不合法返回 `errBadSubscription`；内容超过一条记录返回 `errPushPayloadLarge`；其余是普通错误。
  - `func parseVAPID(public, private string) (*ecdsa.PrivateKey, error)`、`func pushHostAllowed(endpoint string) bool`、`func pushTopic(room, wid string) string`、`func decodeB64URL(s string) ([]byte, error)`、`var b64url = base64.RawURLEncoding`
  - 测试辅助（`webpush_test.go`）：`newTestSubscription(t) (pushRequest, *ecdh.PrivateKey)`（端点是 `https://web.push.apple.com/QGuH3n1fV0`，密钥是一对合法的）

第一个测试用 RFC 8291 附录 A 的示例：固定的接收方密钥、`auth`、发送方临时密钥和盐，加密结果必须和 RFC 里的逐字节相同。测试里的那几段 base64 是 RFC 的公开示例数据，原样照抄（包括换行），不要改。

- [ ] **Step 1: 写失败的测试**

`remote/webpush_test.go`：

```go
package remote

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// rfcB64 解码 RFC 里的 base64url 示例值（示例里为了排版插了空白）。
func rfcB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64URL(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatalf("解码 %q: %v", s, err)
	}
	return b
}

// RFC 8291 附录 A：固定的密钥、盐和 auth，输出必须逐字节相同。
func TestEncryptPushMatchesRFC8291Example(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(rfcB64(t, `yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw`))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(asPriv.PublicKey().Bytes(), rfcB64(t, `BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIg
      Dll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8`)) {
		t.Fatal("示例的发送方公钥对不上，测试数据抄错了")
	}
	got, err := encryptPush([]byte("When I grow up, I want to be a watermelon"),
		rfcB64(t, `BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-
      JvLexhqUzORcx aOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4`), rfcB64(t, `BTBZMqHH6r4Tts7J_aSIgg`),
		asPriv, rfcB64(t, `DGv6ra1nlYgDCS1FRnbzlw`))
	if err != nil {
		t.Fatal(err)
	}
	want := append(rfcB64(t, `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z 9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
		mlMoZIIgDll6e3vCYLocInmYWAmS6Tlz AC8wEqKK6PBru3jl7A8`),
		rfcB64(t, `8pfeW0KbunFT06SuDKoJH9Ql87S1QUrd irN6GcG7sFz1y1sqLgVi1VhjVkHsUoEs bI_0LpXMuGvnzQ`)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("加密结果与 RFC 8291 附录 A 不同\n得到 %x\n应为 %x", got, want)
	}
}

// decryptPush 按接收方（手机）的做法解密，用来检查随机密钥和盐的正常路径。
func decryptPush(t *testing.T, body []byte, uaPriv *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	if len(body) < 21 || binary.BigEndian.Uint32(body[16:20]) != pushRecordSize {
		t.Fatalf("头部不对: %x", body[:min(len(body), 21)])
	}
	salt, idLen := body[:16], int(body[20])
	asPub := body[21 : 21+idLen]
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := uaPriv.ECDH(as)
	if err != nil {
		t.Fatal(err)
	}
	info := append(append([]byte("WebPush: info\x00"), uaPriv.PublicKey().Bytes()...), asPub...)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatalf("缺少填充分隔符: %x", plain)
	}
	return plain[:len(plain)-1]
}

// newTestSubscription 造一个手机订阅：p256dh 的私钥留着解密用；VAPID 密钥对按手机的格式编码。
func newTestSubscription(t *testing.T) (pushRequest, *ecdh.PrivateKey) {
	t.Helper()
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	vapid, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := vapid.Bytes()
	pub, _ := vapid.PublicKey.Bytes()
	return pushRequest{
		Endpoint: "https://web.push.apple.com/QGuH3n1fV0", P256dh: b64url.EncodeToString(ua.PublicKey().Bytes()),
		Auth: b64url.EncodeToString(auth), VAPIDPublic: b64url.EncodeToString(pub), VAPIDPriv: b64url.EncodeToString(d),
		Subject: "https://relay.example.com", Urgency: "high", Topic: pushTopic("room1", "ws-1"),
	}, ua
}

func TestVAPIDHeaderIsSignedForThePushService(t *testing.T) {
	req, _ := newTestSubscription(t)
	key, err := parseVAPID(req.VAPIDPublic, req.VAPIDPriv)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	h, err := vapidHeader(req.Endpoint, req.Subject, key, now)
	if err != nil {
		t.Fatal(err)
	}
	var jwt, k string
	if _, err := fmtSscan(h, &jwt, &k); err != nil {
		t.Fatalf("Authorization 格式不对: %q", h)
	}
	if k != req.VAPIDPublic {
		t.Fatalf("k 应是 VAPID 公钥: %q", k)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 应有三段: %q", jwt)
	}
	sig := rfcB64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("JWT 签名验证不过")
	}
	var head map[string]string
	_ = json.Unmarshal(rfcB64(t, parts[0]), &head)
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	_ = json.Unmarshal(rfcB64(t, parts[1]), &claims)
	if head["alg"] != "ES256" || head["typ"] != "JWT" || claims.Aud != "https://web.push.apple.com" ||
		claims.Exp != now.Add(12*time.Hour).Unix() || claims.Sub != "https://relay.example.com" {
		t.Fatalf("JWT 内容不对: %v %+v", head, claims)
	}

	other, _ := newTestSubscription(t)
	if _, err := parseVAPID(req.VAPIDPublic, other.VAPIDPriv); !errors.Is(err, errBadSubscription) {
		t.Fatalf("公钥和私钥不是一对时应拒绝，实际 %v", err)
	}
}

// fmtSscan 拆出 "vapid t=<jwt>, k=<key>"。
func fmtSscan(h string, jwt, k *string) (int, error) {
	rest, ok := strings.CutPrefix(h, "vapid t=")
	if !ok {
		return 0, errors.New("缺少 vapid t=")
	}
	*jwt, *k, ok = strings.Cut(rest, ", k=")
	if !ok {
		return 0, errors.New("缺少 k=")
	}
	return 2, nil
}

func TestPushHostAllowed(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://web.push.apple.com/abc":                      true,
		"https://api.push.apple.com/abc":                      true,
		"https://fcm.googleapis.com/fcm/send/abc":             true,
		"https://updates.push.services.mozilla.com/wpush/v2/": true,
		"https://wns2-par02p.notify.windows.com/w/?token=x":   true,
		"http://fcm.googleapis.com/fcm/send/abc":              false,
		"https://fcm.googleapis.com:8443/x":                   false,
		"https://user@fcm.googleapis.com/x":                   false,
		"https://push.apple.com.evil.example/x":               false,
		"https://evilpush.apple.com/x":                        false,
		"https://127.0.0.1/x":                                 false,
		"not a url":                                           false,
	} {
		if got := pushHostAllowed(endpoint); got != want {
			t.Errorf("%s: 应为 %v", endpoint, want)
		}
	}
}

// fakePushService 是本地的推送服务：所有请求都连到它，按路径里的状态码回应，并记下最后一个请求。
func fakePushService(t *testing.T) (*http.Client, *http.Request, *[]byte) {
	t.Helper()
	var last http.Request
	var body []byte
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = *r
		body, _ = io.ReadAll(r.Body)
		code := http.StatusCreated
		switch {
		case strings.HasSuffix(r.URL.Path, "/gone"):
			code = http.StatusGone
		case strings.HasSuffix(r.URL.Path, "/missing"):
			code = http.StatusNotFound
		case strings.HasSuffix(r.URL.Path, "/busy"):
			code = http.StatusTooManyRequests
		case strings.HasSuffix(r.URL.Path, "/broken"):
			code = http.StatusInternalServerError
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(ts.Close)
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ts.Listener.Addr().String())
	}
	tr.TLSClientConfig.InsecureSkipVerify = true
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}, &last, &body
}

func TestSendPushPostsAnEncryptedSignedMessage(t *testing.T) {
	client, last, body := fakePushService(t)
	req, ua := newTestSubscription(t)
	req.Payload = []byte(`{"v":1,"wid":"ws-1"}`)
	if err := sendPush(context.Background(), client, req, time.Now()); err != nil {
		t.Fatalf("sendPush: %v", err)
	}
	h := last.Header
	if h.Get("Content-Encoding") != "aes128gcm" || h.Get("TTL") != "3600" || h.Get("Urgency") != "high" ||
		h.Get("Topic") != req.Topic || len(req.Topic) != 32 || !strings.HasPrefix(h.Get("Authorization"), "vapid t=") {
		t.Fatalf("请求头不对: %v", h)
	}
	if got := decryptPush(t, *body, ua, rfcB64(t, req.Auth)); string(got) != string(req.Payload) {
		t.Fatalf("手机解密出来的内容不对: %q", got)
	}

	for path, want := range map[string]error{"/gone": errPushGone, "/missing": errPushGone} {
		r := req
		r.Endpoint = "https://web.push.apple.com" + path
		if err := sendPush(context.Background(), client, r, time.Now()); !errors.Is(err, want) {
			t.Fatalf("%s 应返回 %v，实际 %v", path, want, err)
		}
	}
	for _, path := range []string{"/busy", "/broken"} {
		r := req
		r.Endpoint = "https://web.push.apple.com" + path
		if err := sendPush(context.Background(), client, r, time.Now()); err == nil || errors.Is(err, errPushGone) {
			t.Fatalf("%s 应是普通错误（丢弃、不删订阅），实际 %v", path, err)
		}
	}
	r := req
	r.Endpoint = "https://example.com/push"
	if err := sendPush(context.Background(), client, r, time.Now()); !errors.Is(err, errBadSubscription) {
		t.Fatalf("白名单外的端点不应发送，实际 %v", err)
	}
	r = req
	r.Payload = make([]byte, maxPushPlaintext+1)
	if err := sendPush(context.Background(), client, r, time.Now()); !errors.Is(err, errPushPayloadLarge) {
		t.Fatalf("超长内容应拒绝，实际 %v", err)
	}
}
```

- [ ] **Step 2: 运行，确认编译失败**

```bash
go test -count=1 -run 'TestEncryptPush|TestVAPID|TestPushHost|TestSendPush' ./remote/
```

Expected: 编译失败，`undefined: encryptPush`、`pushRequest` 等。

- [ ] **Step 3: 实现**

`remote/webpush.go`：

```go
package remote

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Web Push（设计见 docs/superpowers/specs/2026-12-05-phone-push-design.md §5.3、§5.4）：
// 按 RFC 8291 加密推送内容（aes128gcm），用手机生成的 VAPID 密钥按 RFC 8292 签名，POST 给推送服务。

const (
	pushRecordSize = 4096
	// 一条记录放得下的明文：记录大小减去 16 字节 GCM 标签和 1 字节填充分隔符。
	maxPushPlaintext = pushRecordSize - 16 - 1
	pushTTLSeconds   = 3600
	vapidLifetime    = 12 * time.Hour
)

var (
	errPushGone         = errors.New("推送订阅已失效")
	errBadSubscription  = errors.New("推送订阅无效")
	errPushPayloadLarge = errors.New("推送内容过大")
)

var b64url = base64.RawURLEncoding

// decodeB64URL 解码 base64url，容忍末尾的 = 填充（有的浏览器导出时带）。
func decodeB64URL(s string) ([]byte, error) {
	return b64url.DecodeString(strings.TrimRight(s, "="))
}

// encryptPush 按 RFC 8291 加密一条推送。uaPublic 是订阅里的 p256dh（65 字节未压缩点），
// authSecret 是订阅里的 auth（16 字节）。asPriv、salt 为 nil 时随机生成，测试里传固定值。
func encryptPush(plaintext, uaPublic, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > maxPushPlaintext {
		return nil, errPushPayloadLarge
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil || len(authSecret) != 16 {
		return nil, errBadSubscription
	}
	if asPriv == nil {
		if asPriv, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
			return nil, err
		}
	}
	if salt == nil {
		salt = make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
	}
	shared, err := asPriv.ECDH(ua)
	if err != nil {
		return nil, errBadSubscription
	}
	asPublic := asPriv.PublicKey().Bytes()
	keyInfo := append(append([]byte("WebPush: info\x00"), uaPublic...), asPublic...)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// 头部：盐（16）‖ 记录大小（4，大端）‖ 公钥长度（1）‖ 发送方临时公钥（65）。只有一条记录，填充分隔符是 0x02。
	out := make([]byte, 0, 16+4+1+len(asPublic)+len(plaintext)+1+gcm.Overhead())
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, pushRecordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plaintext...), 0x02), nil), nil
}

// parseVAPID 把手机传来的 VAPID 密钥对（base64url：65 字节公钥、32 字节私钥）还原，并核对两者是一对。
func parseVAPID(public, private string) (*ecdsa.PrivateKey, error) {
	pub, err1 := decodeB64URL(public)
	d, err2 := decodeB64URL(private)
	if err1 != nil || err2 != nil {
		return nil, errBadSubscription
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return nil, errBadSubscription
	}
	derived, err := key.PublicKey.Bytes()
	if err != nil || !bytes.Equal(derived, pub) {
		return nil, errBadSubscription
	}
	return key, nil
}

// vapidHeader 生成 RFC 8292 的 Authorization 头：JWT 的 aud 是推送端点的 scheme://host，
// sub 是联系地址（Apple 要求有），用中继地址。
func vapidHeader(endpoint, subject string, key *ecdsa.PrivateKey, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errBadSubscription
	}
	claims, err := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(vapidLifetime).Unix(), "sub": subject})
	if err != nil {
		return "", err
	}
	signing := b64url.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64url.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return "vapid t=" + signing + "." + b64url.EncodeToString(sig) + ", k=" + b64url.EncodeToString(pub), nil
}

// pushHostAllowed：只向已知的推送服务发请求（§5.4）。
func pushHostAllowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "fcm.googleapis.com", host == "updates.push.services.mozilla.com":
		return true
	case strings.HasSuffix(host, ".push.apple.com"), strings.HasSuffix(host, ".notify.windows.com"):
		return true
	}
	return false
}

// pushRequest 是一条待发的推送。
type pushRequest struct {
	Endpoint, P256dh, Auth string
	VAPIDPublic, VAPIDPriv string
	Subject                string // VAPID 的 sub：中继地址
	Payload                []byte
	Urgency                string // high / normal
	Topic                  string // 同一工作区的未送达消息只留最新一条
}

// sendPush 加密、签名并发送一条推送。404/410 返回 errPushGone（订阅已失效，调用方删除它）。
func sendPush(ctx context.Context, client *http.Client, req pushRequest, now time.Time) error {
	if !pushHostAllowed(req.Endpoint) {
		return errBadSubscription
	}
	uaPublic, err1 := decodeB64URL(req.P256dh)
	auth, err2 := decodeB64URL(req.Auth)
	if err1 != nil || err2 != nil {
		return errBadSubscription
	}
	key, err := parseVAPID(req.VAPIDPublic, req.VAPIDPriv)
	if err != nil {
		return err
	}
	body, err := encryptPush(req.Payload, uaPublic, auth, nil, nil)
	if err != nil {
		return err
	}
	authz, err := vapidHeader(req.Endpoint, req.Subject, key, now)
	if err != nil {
		return err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, req.Endpoint, bytes.NewReader(body))
	if err != nil {
		return errBadSubscription
	}
	hr.Header.Set("Content-Type", "application/octet-stream")
	hr.Header.Set("Content-Encoding", "aes128gcm")
	hr.Header.Set("TTL", strconv.Itoa(pushTTLSeconds))
	hr.Header.Set("Urgency", req.Urgency)
	if req.Topic != "" {
		hr.Header.Set("Topic", req.Topic)
	}
	hr.Header.Set("Authorization", authz)
	resp, err := client.Do(hr)
	if err != nil {
		return fmt.Errorf("连不上推送服务: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return errPushGone
	}
	return fmt.Errorf("推送服务返回 HTTP %d", resp.StatusCode)
}

// pushTopic 是一个工作区的 Topic：base64url(SHA-256(房间号 + 工作区 ID)) 的前 32 个字符。
func pushTopic(room, wid string) string {
	sum := sha256.Sum256([]byte(room + wid))
	return b64url.EncodeToString(sum[:])[:32]
}
```

- [ ] **Step 4: 运行，确认通过**

```bash
go test -count=1 -race -run 'TestEncryptPush|TestVAPID|TestPushHost|TestSendPush' ./remote/
```

Expected: 四个测试 PASS。`TestEncryptPushMatchesRFC8291Example` 不过说明加密和 RFC 不一致，不要改测试里的数据，查实现。

- [ ] **Step 5: daemon 文字的英文**

这些错误会经 `push.test` 显示在手机上。

`daemontext/english.go`：

```diff
--- a/daemontext/english.go
+++ b/daemontext/english.go
@@ -201,6 +201,11 @@ var English = map[string]string{
 	"缺少 wid":                                        "Missing wid",
 	"请选择仓库":                                         "Choose a repository",
 	"仓库和目录只能选一个":                                    "Choose either a repository or a folder, not both",
+	"推送订阅已失效":                                       "The push subscription has expired",
+	"推送订阅无效":                                        "The push subscription is invalid",
+	"推送内容过大":                                        "The push message is too large",
+	"连不上推送服务: %w":                                   "Could not reach the push service: %w",
+	"推送服务返回 HTTP %d":                                "The push service returned HTTP %d",
 	"请选择 agent":                                     "Choose an agent",
 	"请填写任务描述":                                       "Enter a task description",
 	"任务描述过长":                                        "The task description is too long",
```

```bash
"$(go env GOROOT)/bin/gofmt" -w daemontext/english.go
go generate ./daemontext
go test -count=1 ./daemontext
```

Expected: PASS。

- [ ] **Step 6: 不提交。**

---

### Task 3: 订阅的存储，和每条连接的会话

**Files:**
- Create: `remote/session.go`
- Test: `remote/session_test.go`、`remote/push_store_test.go`（新）、`remote/protocol_test.go`
- Modify: `remote/protocol.go`、`remote/gateway.go`、`remote/config.go`、`remote/devices.go`、`remote/local_api.go`

**Interfaces:**
- Consumes: 无（不依赖 Task 1、2）。
- Produces（Task 4、5 用）：
  - `type Session struct{ Device Device; … }`、`func newSession(dev Device) *Session`、`(*Session).SetVisible(bool)`、`(*Session).touch(now time.Time)`、`(*Session).foreground(now time.Time) bool`
  - `func withSession(ctx context.Context, s *Session) context.Context`、`func sessionFrom(ctx context.Context) *Session`（没有时返回 nil）
  - `ServeOptions.OnAuthed` 的签名变成 `func(sess *Session, closeConn func()) (unregister func())`
  - `(*connRegistry).add(sess *Session, closeConn func()) func()`、`(*connRegistry).foreground(deviceID string, now time.Time) bool`
  - `type PushSubscription struct{ Endpoint, P256dh, Auth, VAPIDPublic, VAPIDPrivate string; UpdatedAt time.Time }`、`Device.Push *PushSubscription`
  - `(*Store).SetPush(deviceID string, sub *PushSubscription) error`（nil 表示删除；没有这台设备返回 `ErrDeviceNotFound`）、`(*Store).dropPush(deviceID, endpoint string) error`
  - `DeviceView.Push bool`（`json:"push"`）
  - 测试辅助（`push_store_test.go`）：`pairTestDevice(t, s *Store, name string) Device`、`testPushSubscription(endpoint string) *PushSubscription`

`Config.clone()` 原来只浅拷贝 `Devices`，加了指针字段 `Push` 之后必须深拷贝，否则 `Snapshot()` 的副本和配置共用同一份订阅。

- [ ] **Step 1: 写失败的测试**

`remote/session_test.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type sessionDispatcher struct{ got chan *Session }

func (d sessionDispatcher) Dispatch(ctx context.Context, _ string, _ json.RawMessage) (any, *Error) {
	d.got <- sessionFrom(ctx)
	return nil, nil
}

// 握手通过后，Serve 把这条连接的 Session（设备、前台状态、最近请求时间）放进 Dispatch 的 ctx，
// 交给 OnAuthed 的也是同一个。
func TestServeGivesDispatchTheSession(t *testing.T) {
	got := make(chan *Session, 1)
	var authed *Session
	c := newMemConn(16)
	startServe(t, c, ServeOptions{
		Dispatcher: sessionDispatcher{got: got},
		OnAuthed: func(s *Session, _ func()) func() {
			authed = s
			return func() {}
		},
	})
	hello(c, t)
	c.send(t, map[string]any{"id": 1, "method": "anything"})
	c.recv(t)
	s := <-got
	if s == nil || s != authed || s.Device.ID != "dev-1" {
		t.Fatalf("Dispatch 应拿到这条连接的 Session: %+v（OnAuthed 拿到 %+v）", s, authed)
	}
	if s.foreground(time.Now()) {
		t.Fatal("页面没报告在前台时不应算在前台")
	}
	s.SetVisible(true)
	if !s.foreground(time.Now()) {
		t.Fatal("报告了在前台、刚发过请求，应算在前台")
	}
}

// 一台设备在前台 = 它至少有一条连接报告了 visible，并且这条连接 15 秒内发过请求。
func TestConnRegistryKnowsWhichDevicesAreLooking(t *testing.T) {
	r := &connRegistry{}
	now := time.Unix(1_800_000_000, 0)
	a, b := newSession(Device{ID: "dev-1"}), newSession(Device{ID: "dev-1"})
	unregA := r.add(a, func() {})
	r.add(b, func() {})
	a.touch(now)
	b.touch(now)
	if r.foreground("dev-1", now) {
		t.Fatal("两条连接都没报告在前台")
	}
	a.SetVisible(true)
	if !r.foreground("dev-1", now.Add(15*time.Second)) || r.foreground("dev-2", now) {
		t.Fatal("dev-1 的一条连接在前台，dev-2 没有连接")
	}
	if r.foreground("dev-1", now.Add(16*time.Second)) {
		t.Fatal("15 秒没有请求，应当作页面已被挂起")
	}
	a.touch(now.Add(20 * time.Second))
	if !r.foreground("dev-1", now.Add(21*time.Second)) {
		t.Fatal("又发了请求，应回到前台")
	}
	unregA()
	if r.foreground("dev-1", now.Add(21*time.Second)) {
		t.Fatal("在前台的那条连接断开后，这台设备不在前台")
	}
}
```
`remote/push_store_test.go`：

```go
package remote

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func pairTestDevice(t *testing.T, s *Store, name string) Device {
	t.Helper()
	code, _, err := s.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	dev, _, err := s.Redeem(code, name)
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

func testPushSubscription(endpoint string) *PushSubscription {
	return &PushSubscription{Endpoint: endpoint, P256dh: "p", Auth: "a", VAPIDPublic: "vapid-public-key", VAPIDPrivate: "vapid-private-key"}
}

// 推送订阅跟着设备存在远程访问配置里：重开 daemon 还在，移除设备时一起删掉；
// Snapshot 拿到的是副本，改它不影响配置。
func TestStoreKeepsPushSubscriptions(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	dev := pairTestDevice(t, s, "手机")
	if err := s.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/a")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPush("dev-nope", testPushSubscription("https://web.push.apple.com/a")); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("没有这台设备时应返回 ErrDeviceNotFound，实际 %v", err)
	}
	snap := s.Snapshot()
	if p := snap.Devices[0].Push; p == nil || p.Endpoint != "https://web.push.apple.com/a" || !p.UpdatedAt.Equal(now) {
		t.Fatalf("订阅应保存下来并记下时间: %+v", p)
	}
	snap.Devices[0].Push.Endpoint = "changed"
	if s.Snapshot().Devices[0].Push.Endpoint != "https://web.push.apple.com/a" {
		t.Fatal("改 Snapshot 的副本不应影响配置")
	}
	if p := OpenStore(s.path).Snapshot().Devices[0].Push; p == nil || p.VAPIDPrivate != "vapid-private-key" {
		t.Fatalf("重新打开配置后订阅应还在: %+v", p)
	}

	// 推送服务说订阅失效时删掉它；但这期间手机已经换了新订阅的，不能误删新的。
	if err := s.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/b")); err != nil {
		t.Fatal(err)
	}
	if err := s.dropPush(dev.ID, "https://web.push.apple.com/a"); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot().Devices[0].Push; p == nil || p.Endpoint != "https://web.push.apple.com/b" {
		t.Fatalf("旧端点失效不应删掉新订阅: %+v", p)
	}
	if err := s.dropPush(dev.ID, "https://web.push.apple.com/b"); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot().Devices[0].Push; p != nil {
		t.Fatalf("失效的订阅应删掉: %+v", p)
	}

	if err := s.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/c")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPush(dev.ID, nil); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot().Devices[0].Push; p != nil {
		t.Fatalf("SetPush(nil) 应删掉订阅: %+v", p)
	}
}

// Mac 的设置页要知道哪台设备开了通知，但拿不到订阅的内容。
func TestLocalAPIShowsWhichDevicesGetNotifications(t *testing.T) {
	g, srv := newLocalAPI(t)
	dev := pairTestDevice(t, g.store, "手机")
	pairTestDevice(t, g.store, "平板")
	if err := g.store.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/secret-endpoint")); err != nil {
		t.Fatal(err)
	}
	var st Status
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/v1/remote", nil, &st); code != http.StatusOK {
		t.Fatalf("GET 状态失败: %d", code)
	}
	if len(st.Devices) != 2 || !st.Devices[0].Push || st.Devices[1].Push {
		t.Fatalf("应标出开了通知的设备: %+v", st.Devices)
	}
	var raw map[string]any
	doJSON(t, http.MethodGet, srv.URL+"/api/v1/remote", nil, &raw)
	if b, _ := json.Marshal(raw); strings.Contains(string(b), "secret-endpoint") || strings.Contains(string(b), "vapid-private-key") {
		t.Fatalf("状态里不应出现订阅内容: %s", b)
	}
}
```
已有的测试跟着 `OnAuthed` 的新签名改：

`remote/protocol_test.go`：

```diff
--- a/remote/protocol_test.go
+++ b/remote/protocol_test.go
@@ -183,9 +183,9 @@ func TestServeClosesOnRevokeAndSlowClient(t *testing.T) {
 	var unregistered bool
 	c := newMemConn(16)
 	done := startServe(t, c, ServeOptions{
-		OnAuthed: func(dev Device, cc func()) func() {
-			if dev.ID != "dev-1" {
-				t.Errorf("应把通过校验的设备交给 OnAuthed: %+v", dev)
+		OnAuthed: func(sess *Session, cc func()) func() {
+			if sess.Device.ID != "dev-1" {
+				t.Errorf("应把通过校验的设备交给 OnAuthed: %+v", sess.Device)
 			}
 			closeConn = cc
 			return func() { unregistered = true }
```

- [ ] **Step 2: 运行，确认编译失败**

```bash
go test -count=1 -run 'TestServeGivesDispatchTheSession|TestConnRegistryKnows|TestStoreKeepsPush|TestLocalAPIShowsWhich' ./remote/
```

Expected: 编译失败，`undefined: Session`、`SetPush` 等。

- [ ] **Step 3: 实现**

`remote/session.go`：

```go
package remote

import (
	"context"
	"sync"
	"time"
)

// foregroundWindow：页面在前台时每 3～6 秒轮询一次；这么久没有请求，就当它已经被系统挂起了
// （iOS 挂起页面时来不及报告「转到后台」）。
const foregroundWindow = 15 * time.Second

// Session 是一条通过了握手的连接：哪台设备、页面是否在前台、最近一次请求的时间。
// 推送通知据此跳过正开着控制台的手机。
type Session struct {
	Device Device

	mu          sync.Mutex
	visible     bool
	lastRequest time.Time
}

func newSession(dev Device) *Session { return &Session{Device: dev} }

// SetVisible 记下页面报告的前台状态（client.visibility）。
func (s *Session) SetVisible(visible bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visible = visible
}

// touch 记下这条连接刚发过一个请求。
func (s *Session) touch(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastRequest = now
}

// foreground 报告这条连接的页面是否在前台：报告过可见，并且 15 秒内发过请求。
func (s *Session) foreground(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible && now.Sub(s.lastRequest) <= foregroundWindow
}

type sessionKey struct{}

func withSession(ctx context.Context, s *Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

// sessionFrom 取出 Serve 放进 ctx 的 Session；不是从 Serve 来的调用返回 nil。
func sessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}
```
`remote/protocol.go`：

```diff
--- a/remote/protocol.go
+++ b/remote/protocol.go
@@ -78,7 +78,8 @@ type ServeOptions struct {
 	// 配对码就在加密隧道里换成设备 token，随后照常发 hello。为 nil 时不接受配对（直连走 POST /pair）。
 	Pair func(code, deviceName string) (Device, string, *Error)
 	// OnAuthed 在握手通过后调用，closeConn 用于从外部断开这条连接（设备被吊销时）；可为 nil。
-	OnAuthed func(dev Device, closeConn func()) (unregister func())
+	// sess 与 Dispatch 的 ctx 里的是同一个（见 sessionFrom）。
+	OnAuthed func(sess *Session, closeConn func()) (unregister func())
 }
 
 type inbound struct {
@@ -207,10 +208,11 @@ func Serve(ctx context.Context, c Conn, o ServeOptions) error {
 		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeUnauthorized})
 	}
 
-	ctx, cancel := context.WithCancel(ctx)
+	sess := newSession(dev)
+	ctx, cancel := context.WithCancel(withSession(ctx, sess))
 	defer cancel()
 	if o.OnAuthed != nil {
-		unregister := o.OnAuthed(dev, cancel)
+		unregister := o.OnAuthed(sess, cancel)
 		defer unregister()
 	}
 
@@ -271,6 +273,7 @@ func Serve(ctx context.Context, c Conn, o ServeOptions) error {
 		if in.Method == "" {
 			continue
 		}
+		sess.touch(time.Now())
 		var (
 			result any
 			perr   *Error
```
`remote/gateway.go`：

```diff
--- a/remote/gateway.go
+++ b/remote/gateway.go
@@ -89,37 +89,43 @@ func (l *hitLimiter) reset(key string) {
 	delete(l.hits, key)
 }
 
-// connRegistry 记录每台设备的现有连接，吊销设备时用来立即断开。
+// connRegistry 记录每台设备的现有连接：吊销设备时用来立即断开，推送通知时用来判断手机是不是正开着控制台。
 type connRegistry struct {
 	mu    sync.Mutex
 	next  int
-	byDev map[string]map[int]func()
+	byDev map[string]map[int]regConn
 }
 
-func (r *connRegistry) add(dev Device, closeConn func()) func() {
+type regConn struct {
+	sess  *Session
+	close func()
+}
+
+func (r *connRegistry) add(sess *Session, closeConn func()) func() {
 	r.mu.Lock()
 	defer r.mu.Unlock()
+	dev := sess.Device.ID
 	if r.byDev == nil {
-		r.byDev = map[string]map[int]func(){}
+		r.byDev = map[string]map[int]regConn{}
 	}
-	if r.byDev[dev.ID] == nil {
-		r.byDev[dev.ID] = map[int]func(){}
+	if r.byDev[dev] == nil {
+		r.byDev[dev] = map[int]regConn{}
 	}
 	r.next++
 	id := r.next
-	r.byDev[dev.ID][id] = closeConn
+	r.byDev[dev][id] = regConn{sess: sess, close: closeConn}
 	return func() {
 		r.mu.Lock()
 		defer r.mu.Unlock()
-		delete(r.byDev[dev.ID], id)
+		delete(r.byDev[dev], id)
 	}
 }
 
 func (r *connRegistry) closeDevice(deviceID string) {
 	r.mu.Lock()
 	closers := make([]func(), 0, len(r.byDev[deviceID]))
-	for _, fn := range r.byDev[deviceID] {
-		closers = append(closers, fn)
+	for _, c := range r.byDev[deviceID] {
+		closers = append(closers, c.close)
 	}
 	r.mu.Unlock()
 	for _, fn := range closers {
@@ -127,6 +133,18 @@ func (r *connRegistry) closeDevice(deviceID string) {
 	}
 }
 
+// foreground 报告这台设备是否有一条连接的页面在前台。
+func (r *connRegistry) foreground(deviceID string, now time.Time) bool {
+	r.mu.Lock()
+	defer r.mu.Unlock()
+	for _, c := range r.byDev[deviceID] {
+		if c.sess.foreground(now) {
+			return true
+		}
+	}
+	return false
+}
+
 // wsConn 把 WebSocket 适配成协议层的 Conn。
 type wsConn struct{ c *websocket.Conn }
 
```
`remote/config.go`：

```diff
--- a/remote/config.go
+++ b/remote/config.go
@@ -27,6 +27,19 @@ type Device struct {
 	TokenHash  string    `json:"token_hash"`
 	CreatedAt  time.Time `json:"created_at"`
 	LastUsedAt time.Time `json:"last_used_at,omitzero"`
+	// Push 是这台设备的推送订阅；没开通知时为 nil。
+	Push *PushSubscription `json:"push,omitempty"`
+}
+
+// PushSubscription 是手机浏览器的 Web Push 订阅，加上手机生成的 VAPID 签名密钥对（都是 base64url）。
+// 同一部手机把同一份交给它配对的每台 Mac。
+type PushSubscription struct {
+	Endpoint     string    `json:"endpoint"`
+	P256dh       string    `json:"p256dh"`
+	Auth         string    `json:"auth"`
+	VAPIDPublic  string    `json:"vapid_public"`
+	VAPIDPrivate string    `json:"vapid_private"`
+	UpdatedAt    time.Time `json:"updated_at"`
 }
 
 // Config 是远程访问的持久化配置。
@@ -60,6 +73,12 @@ type RelayManaged struct {
 func (c Config) clone() Config {
 	c.Hostnames = append([]string(nil), c.Hostnames...)
 	c.Devices = append([]Device(nil), c.Devices...)
+	for i := range c.Devices {
+		if p := c.Devices[i].Push; p != nil {
+			cp := *p
+			c.Devices[i].Push = &cp
+		}
+	}
 	if c.RelayManaged != nil {
 		m := *c.RelayManaged
 		c.RelayManaged = &m
```
`remote/devices.go`：

```diff
--- a/remote/devices.go
+++ b/remote/devices.go
@@ -165,3 +165,45 @@ func (s *Store) Revoke(id string) error {
 	}
 	return nil
 }
+
+// SetPush 保存一台设备的推送订阅（覆盖旧的）；sub 为 nil 时删除。
+func (s *Store) SetPush(deviceID string, sub *PushSubscription) error {
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	return s.updateLocked(func(c *Config) error {
+		for i := range c.Devices {
+			if c.Devices[i].ID != deviceID {
+				continue
+			}
+			if sub == nil {
+				c.Devices[i].Push = nil
+				return nil
+			}
+			cp := *sub
+			cp.UpdatedAt = s.now()
+			c.Devices[i].Push = &cp
+			return nil
+		}
+		return ErrDeviceNotFound
+	})
+}
+
+// dropPush 删掉一台设备已经失效的订阅。只在端点还是 endpoint 时删：
+// 推送服务回应之前手机可能已经换了新订阅，不能把新的删掉。设备不在了不算错。
+func (s *Store) dropPush(deviceID, endpoint string) error {
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	for _, d := range s.cfg.Devices {
+		if d.ID == deviceID && d.Push != nil && d.Push.Endpoint == endpoint {
+			return s.updateLocked(func(c *Config) error {
+				for i := range c.Devices {
+					if c.Devices[i].ID == deviceID {
+						c.Devices[i].Push = nil
+					}
+				}
+				return nil
+			})
+		}
+	}
+	return nil
+}
```
`remote/local_api.go`：

```diff
--- a/remote/local_api.go
+++ b/remote/local_api.go
@@ -23,6 +23,8 @@ type DeviceView struct {
 	Name       string    `json:"name"`
 	CreatedAt  time.Time `json:"created_at"`
 	LastUsedAt time.Time `json:"last_used_at,omitzero"`
+	// Push 表示这台设备开了推送通知。
+	Push bool `json:"push"`
 }
 
 // AddressOption 是一个可选的绑定地址。Kind 取值 tailscale / lan / other。
@@ -142,7 +144,7 @@ func (g *Gateway) Status() Status {
 		st.ConfigError = "配置文件无法读取，已按关闭处理：" + err.Error()
 	}
 	for _, d := range cfg.Devices {
-		st.Devices = append(st.Devices, DeviceView{ID: d.ID, Name: d.Name, CreatedAt: d.CreatedAt, LastUsedAt: d.LastUsedAt})
+		st.Devices = append(st.Devices, DeviceView{ID: d.ID, Name: d.Name, CreatedAt: d.CreatedAt, LastUsedAt: d.LastUsedAt, Push: d.Push != nil})
 	}
 	return st
 }
```

`remote/gateway.go` 和 `remote/relay.go` 里传给 `ServeOptions` 的 `OnAuthed: g.reg.add` 不用改：`add` 的新签名正好对上。

- [ ] **Step 4: 运行，确认通过**

```bash
"$(go env GOROOT)/bin/gofmt" -l remote   # 应无输出
go vet ./remote/
go test -count=1 -race -run 'TestServe|TestConnRegistry|TestStore|TestLocalAPI|TestGateway|TestRelay' ./remote/
```

Expected: PASS（包括原有的握手、吊销、中继测试）。

- [ ] **Step 5: 不提交。**

---

### Task 4: Notifier 与四个协议方法

**Files:**
- Create: `remote/notifier.go`
- Test: `remote/notifier_test.go`、`remote/push_handlers_test.go`（新）、`remote/fakebackend_test.go`、`remote/engine_backend_test.go`
- Modify: `remote/handlers.go`、`remote/webpush.go`、`remote/engine_backend.go`、`remote/gateway.go`、`daemontext/english.go`、`remote/web/daemon_texts.js`（生成）

**Interfaces:**
- Consumes: Task 1 的 `Data["push"]`、`NotifyWithoutPush`；Task 2 的 `sendPush`、`pushRequest`、`parseVAPID`、`pushHostAllowed`、`pushTopic`、`errPushGone`、`errBadSubscription`、`newTestSubscription`；Task 3 的 `Session`、`sessionFrom`、`withSession`、`connRegistry.foreground`、`Store.SetPush`、`Store.dropPush`、`PushSubscription`、`pairTestDevice`、`testPushSubscription`。
- Produces（Task 6 的页面按这些名字调用）：
  - 协议方法 `push.register`（参数 `endpoint`、`p256dh`、`auth`、`vapid_public`、`vapid_private`）、`push.unregister`、`push.test`、`client.visibility`（参数 `visible`）
  - `const FeaturePush = "push"`；`Handlers.Push PushService`（nil 时不声明 `push`，四个方法是未知方法）
  - `type Notification struct{ WID, Name, AgentLabel, State, Text string; At time.Time }`
  - `Backend.Notifications() (<-chan Notification, func())`
  - `type PushService interface{ Register(deviceID string, sub PushSubscription) error; Unregister(deviceID string) error; Test(ctx context.Context, deviceID string) error }`
  - `func newNotifier(store *Store, reg *connRegistry, backend Backend) *Notifier`、`(*Notifier).run(ctx)`、`(*Notifier).queue(Notification)`
  - `func validatePushSubscription(sub PushSubscription) error`

几处要点：

- **合并**：一个工作区来了通知，没有计时器在等就开一个 1.5 秒的；到期时发这个工作区最新的那条。计时器不重置。
- **设备取自连接，不取自参数**：`push.*` 的设备 ID 来自 `sessionFrom(ctx)`。
- **订阅失效只删对应的那一份**：推送服务回 404/410 时调 `dropPush(设备, 端点)`，端点已经换成新的就不删。
- **不跟随重定向**：`http.Client` 的 `CheckRedirect` 返回 `http.ErrUseLastResponse`，否则推送服务的一次跳转就能让 daemon 请求白名单以外的地址。
- **日志**：`remote` 包此前没有日志。这里用 `log.Printf("hivettyd: …")`，只写设备名和错误，不写端点和密钥。
- 测试里的 `Notifier` 不联网、不等真实时间：`after`、`now`、`send` 三个字段换成测试自己的。

- [ ] **Step 1: 写失败的测试**

`remote/notifier_test.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"
)

// notifierHarness 是一个不联网、不等真实时间的 Notifier：计时器由测试手动触发，发送只记录下来。
type notifierHarness struct {
	n     *Notifier
	store *Store
	reg   *connRegistry
	fb    *fakeBackend

	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
	timers []func()
	sent   []pushRequest
	fail   error
}

func newTestNotifier(t *testing.T) *notifierHarness {
	t.Helper()
	h := &notifierHarness{store: newTestStore(t), reg: &connRegistry{}, fb: newFakeBackend(), now: time.Unix(1_800_000_000, 0)}
	if err := h.store.Update(func(c *Config) error {
		c.Enabled, c.RelayURL = true, "https://relay.example.com"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.n = newNotifier(h.store, h.reg, h.fb)
	h.n.now = func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}
	h.n.after = func(d time.Duration, f func()) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.delays = append(h.delays, d)
		h.timers = append(h.timers, f)
	}
	h.n.send = func(_ context.Context, _ *http.Client, req pushRequest, _ time.Time) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.sent = append(h.sent, req)
		return h.fail
	}
	return h
}

// phone 配对一台设备并给它一份推送订阅。
func (h *notifierHarness) phone(t *testing.T, name, endpoint string) Device {
	t.Helper()
	dev := pairTestDevice(t, h.store, name)
	if endpoint != "" {
		if err := h.store.SetPush(dev.ID, testPushSubscription(endpoint)); err != nil {
			t.Fatal(err)
		}
	}
	return dev
}

// fire 让所有等着的合并计时器到期。
func (h *notifierHarness) fire() {
	h.mu.Lock()
	timers := h.timers
	h.timers = nil
	h.mu.Unlock()
	for _, f := range timers {
		f()
	}
}

func (h *notifierHarness) sentTo() []pushRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]pushRequest(nil), h.sent...)
}

func (h *notifierHarness) waitSent(t *testing.T, n int) []pushRequest {
	t.Helper()
	waitUntil(t, "推送发出", func() bool { return len(h.sentTo()) >= n })
	time.Sleep(60 * time.Millisecond) // 多等一会儿，确认没有多发
	got := h.sentTo()
	if len(got) != n {
		t.Fatalf("应发出 %d 条推送，实际 %d 条", n, len(got))
	}
	return got
}

func payloadOf(t *testing.T, req pushRequest) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		t.Fatalf("推送内容不是 JSON: %v", err)
	}
	return p
}

// 同一个工作区 1.5 秒内的几条通知合并成一条，发最新的；不同工作区各发各的。
func TestNotifierCoalescesPerWorkspace(t *testing.T) {
	h := newTestNotifier(t)
	h.phone(t, "手机", "https://web.push.apple.com/a")
	at := h.now
	h.n.queue(Notification{WID: "ws-1", Name: "修复登录", AgentLabel: "Claude Code", State: "blocked", Text: "等待权限确认: Bash", At: at})
	h.n.queue(Notification{WID: "ws-1", Name: "修复登录", AgentLabel: "Claude Code", State: "blocked", Text: "Approve Bash command?", At: at})
	h.n.queue(Notification{WID: "ws-2", Name: "写文档", AgentLabel: "Codex", State: "done", Text: "写完了\n第二行", At: at})
	if len(h.delays) != 2 || h.delays[0] != 1500*time.Millisecond {
		t.Fatalf("每个工作区应只有一个 1.5 秒的计时器: %v", h.delays)
	}
	if len(h.sentTo()) != 0 {
		t.Fatal("计时器到期之前不应发送")
	}
	h.fire()
	sent := h.waitSent(t, 2)
	room := relayRoom(h.store.Snapshot().RelaySecret)
	byWID := map[string]pushRequest{}
	for _, req := range sent {
		byWID[payloadOf(t, req)["wid"].(string)] = req
	}
	first, second := byWID["ws-1"], byWID["ws-2"]
	p := payloadOf(t, first)
	if p["v"] != float64(1) || p["mac"] != room || p["name"] != "修复登录" || p["agent"] != "Claude Code" ||
		p["kind"] != "waiting" || p["text"] != "Approve Bash command?" || p["at"] != at.UTC().Format(time.RFC3339) {
		t.Fatalf("ws-1 应发最新的一条: %v", p)
	}
	if first.Urgency != "high" || first.Topic != pushTopic(room, "ws-1") || first.Subject != "https://relay.example.com" ||
		first.Endpoint != "https://web.push.apple.com/a" || first.VAPIDPriv != "vapid-private-key" {
		t.Fatalf("ws-1 的推送请求不对: %+v", first)
	}
	if p := payloadOf(t, second); p["kind"] != "done" || p["text"] != "写完了" || second.Urgency != "normal" {
		t.Fatalf("ws-2 的推送不对: %v %+v", p, second)
	}

	// 上一轮发完后，同一个工作区的下一条重新计时。
	h.n.queue(Notification{WID: "ws-1", Name: "修复登录", State: "idle", Text: "hi", At: at})
	h.fire()
	if p := payloadOf(t, h.waitSent(t, 3)[2]); p["kind"] != "notify" {
		t.Fatalf("既不是等待也不是做完时 kind 应为 notify: %v", p)
	}
}

// 名字和正文太长时截短，推送内容不超过 3 KB。
func TestNotifierKeepsPayloadSmall(t *testing.T) {
	h := newTestNotifier(t)
	h.phone(t, "手机", "https://web.push.apple.com/a")
	long := ""
	for i := 0; i < 500; i++ {
		long += "长"
	}
	h.n.queue(Notification{WID: "ws-1", Name: long, AgentLabel: "Claude Code", State: "done", Text: long})
	h.fire()
	req := h.waitSent(t, 1)[0]
	p := payloadOf(t, req)
	if n := len([]rune(p["name"].(string))); n != 40 {
		t.Fatalf("名字应截到 40 个字，实际 %d", n)
	}
	if n := len([]rune(p["text"].(string))); n != 81 {
		t.Fatalf("正文应截到 80 个字加省略号，实际 %d", n)
	}
	if len(req.Payload) > 3<<10 {
		t.Fatalf("推送内容应不超过 3 KB，实际 %d 字节", len(req.Payload))
	}
}

// 正开着控制台的手机不推；没开通知的设备不推；页面 15 秒没有请求就不算在前台了。
func TestNotifierSkipsPhonesLookingAtTheConsole(t *testing.T) {
	h := newTestNotifier(t)
	looking := h.phone(t, "在看的手机", "https://web.push.apple.com/looking")
	h.phone(t, "口袋里的手机", "https://web.push.apple.com/pocket")
	h.phone(t, "没开通知的平板", "")
	sess := newSession(looking)
	h.reg.add(sess, func() {})
	sess.SetVisible(true)
	sess.touch(h.now)

	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
	h.fire()
	if sent := h.waitSent(t, 1); sent[0].Endpoint != "https://web.push.apple.com/pocket" {
		t.Fatalf("只应推给没在看的手机: %+v", sent)
	}

	h.mu.Lock()
	h.now = h.now.Add(16 * time.Second)
	h.mu.Unlock()
	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "又好了"})
	h.fire()
	h.waitSent(t, 3)
}

// 远程访问关着、或者没有配置中继时不推（推送只在经中继访问的 HTTPS 页面上能订阅）。
func TestNotifierNeedsRemoteAccessAndRelay(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"远程访问关着": func(c *Config) { c.Enabled = false },
		"没有中继":   func(c *Config) { c.RelayURL = "" },
	} {
		h := newTestNotifier(t)
		h.phone(t, "手机", "https://web.push.apple.com/a")
		if err := h.store.Update(func(c *Config) error { change(c); return nil }); err != nil {
			t.Fatal(err)
		}
		h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
		h.fire()
		time.Sleep(60 * time.Millisecond)
		if sent := h.sentTo(); len(sent) != 0 {
			t.Fatalf("%s时不应推送: %+v", name, sent)
		}
	}
}

// 每台设备每分钟最多 30 条，超出的丢弃。
func TestNotifierLimitsEachDevice(t *testing.T) {
	h := newTestNotifier(t)
	h.phone(t, "手机", "https://web.push.apple.com/a")
	for i := 0; i < 35; i++ {
		h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
		h.fire()
	}
	h.waitSent(t, 30)
}

// 推送服务说订阅失效（404/410）时删掉订阅并写回配置；别的失败只丢弃这一条。
func TestNotifierDropsDeadSubscriptions(t *testing.T) {
	h := newTestNotifier(t)
	dev := h.phone(t, "手机", "https://web.push.apple.com/a")
	hasPush := func() bool {
		for _, d := range OpenStore(h.store.path).Snapshot().Devices {
			if d.ID == dev.ID {
				return d.Push != nil
			}
		}
		return false
	}
	h.fail = errors.New("推送服务返回 HTTP 500")
	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
	h.fire()
	h.waitSent(t, 1)
	if !hasPush() {
		t.Fatal("普通失败不应删订阅")
	}
	h.mu.Lock()
	h.fail = errPushGone
	h.mu.Unlock()
	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
	h.fire()
	h.waitSent(t, 2)
	waitUntil(t, "失效的订阅被删除并写回配置", func() bool { return !hasPush() })
}

// push.test：立刻发一条，不合并、不看是不是在前台；失败原样告诉手机。
func TestNotifierSendsTestNotification(t *testing.T) {
	h := newTestNotifier(t)
	dev := h.phone(t, "手机", "https://web.push.apple.com/a")
	other := h.phone(t, "平板", "")
	sess := newSession(dev)
	h.reg.add(sess, func() {})
	sess.SetVisible(true)
	sess.touch(h.now)

	if err := h.n.Test(context.Background(), dev.ID); err != nil {
		t.Fatalf("Test: %v", err)
	}
	sent := h.sentTo()
	if len(sent) != 1 || len(h.delays) != 0 {
		t.Fatalf("测试通知应立刻发出: %+v", sent)
	}
	if p := payloadOf(t, sent[0]); p["text"] != "这是一条测试通知" || p["name"] != "Hivetty" || p["wid"] != "" || p["kind"] != "notify" {
		t.Fatalf("测试通知的内容不对: %v", p)
	}
	if err := h.n.Test(context.Background(), other.ID); !errors.Is(err, errNoSubscription) {
		t.Fatalf("没开通知的设备应返回 errNoSubscription，实际 %v", err)
	}
	h.fail = errPushGone
	if err := h.n.Test(context.Background(), dev.ID); !errors.Is(err, errPushGone) {
		t.Fatalf("订阅失效应告诉手机，实际 %v", err)
	}
	if h.store.Snapshot().Devices[0].Push != nil {
		t.Fatal("订阅失效后应删除")
	}
	if err := h.store.Update(func(c *Config) error { c.RelayURL = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := h.n.Test(context.Background(), dev.ID); !errors.Is(err, errPushUnavailable) {
		t.Fatalf("没有中继时应返回 errPushUnavailable，实际 %v", err)
	}
}

// Register 保存订阅，Unregister 删除；run 把后端的通知接进来。
func TestNotifierRegistersAndListens(t *testing.T) {
	h := newTestNotifier(t)
	dev := h.phone(t, "手机", "")
	if err := h.n.Register(dev.ID, *testPushSubscription("https://web.push.apple.com/a")); err != nil {
		t.Fatal(err)
	}
	if p := h.store.Snapshot().Devices[0].Push; p == nil || p.Endpoint != "https://web.push.apple.com/a" {
		t.Fatalf("Register 应保存订阅: %+v", p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.n.run(ctx)
	h.fb.notes <- Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"}
	waitUntil(t, "后端的通知进入合并队列", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.timers) == 1
	})
	h.fire()
	h.waitSent(t, 1)
	if err := h.n.Unregister(dev.ID); err != nil {
		t.Fatal(err)
	}
	if p := h.store.Snapshot().Devices[0].Push; p != nil {
		t.Fatalf("Unregister 应删除订阅: %+v", p)
	}
}
```
`remote/push_handlers_test.go`：

```go
package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakePush struct {
	calls []string
	subs  []PushSubscription
	err   error
}

func (f *fakePush) Register(deviceID string, sub PushSubscription) error {
	f.calls = append(f.calls, "Register "+deviceID)
	f.subs = append(f.subs, sub)
	return f.err
}

func (f *fakePush) Unregister(deviceID string) error {
	f.calls = append(f.calls, "Unregister "+deviceID)
	return f.err
}

func (f *fakePush) Test(_ context.Context, deviceID string) error {
	f.calls = append(f.calls, "Test "+deviceID)
	return f.err
}

func registerParams(t *testing.T, change func(map[string]string)) string {
	t.Helper()
	req, _ := newTestSubscription(t)
	p := map[string]string{
		"endpoint": req.Endpoint, "p256dh": req.P256dh, "auth": req.Auth,
		"vapid_public": req.VAPIDPublic, "vapid_private": req.VAPIDPriv,
	}
	if change != nil {
		change(p)
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// 四个推送相关的方法：设备取自这条连接的握手结果，不取自参数；订阅先校验再交给 PushService。
func TestHandlersPushMethods(t *testing.T) {
	fp := &fakePush{}
	h := &Handlers{Backend: newFakeBackend(), Push: fp}
	if !slices.Contains(h.Features(), FeaturePush) {
		t.Fatalf("握手应声明 %q: %v", FeaturePush, h.Features())
	}
	sess := newSession(Device{ID: "dev-9"})
	ctx := withSession(context.Background(), sess)
	do := func(method, params string) *Error {
		t.Helper()
		_, perr := h.Dispatch(ctx, method, json.RawMessage(params))
		return perr
	}

	good := registerParams(t, nil)
	if perr := do("push.register", good); perr != nil {
		t.Fatalf("push.register: %v", perr)
	}
	if len(fp.subs) != 1 || fp.calls[0] != "Register dev-9" || fp.subs[0].Endpoint != "https://web.push.apple.com/QGuH3n1fV0" ||
		!strings.Contains(good, fp.subs[0].VAPIDPrivate) || !strings.Contains(good, fp.subs[0].P256dh) || !strings.Contains(good, fp.subs[0].Auth) {
		t.Fatalf("订阅应原样交给 PushService: %v %+v", fp.calls, fp.subs)
	}

	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPriv, _ := other.Bytes()
	for name, change := range map[string]func(map[string]string){
		"端点不在白名单":    func(p map[string]string) { p["endpoint"] = "https://example.com/push" },
		"端点不是 https": func(p map[string]string) { p["endpoint"] = "http://web.push.apple.com/x" },
		"p256dh 不是合法的点": func(p map[string]string) {
			p["p256dh"] = b64url.EncodeToString(append([]byte{4}, make([]byte, 64)...))
		},
		"auth 不是 16 字节": func(p map[string]string) { p["auth"] = b64url.EncodeToString(make([]byte, 15)) },
		"签名密钥不成对":       func(p map[string]string) { p["vapid_private"] = b64url.EncodeToString(otherPriv) },
		"缺少签名密钥":        func(p map[string]string) { delete(p, "vapid_private") },
	} {
		if perr := do("push.register", registerParams(t, change)); perr == nil || perr.Code != CodeBadParams {
			t.Errorf("%s：应返回 bad_params，实际 %v", name, perr)
		}
	}
	if len(fp.calls) != 1 {
		t.Fatalf("不合法的订阅不应交给 PushService: %v", fp.calls)
	}

	if perr := do("push.unregister", ``); perr != nil {
		t.Fatalf("push.unregister: %v", perr)
	}
	if perr := do("push.test", ``); perr != nil {
		t.Fatalf("push.test: %v", perr)
	}
	if got := strings.Join(fp.calls[1:], ","); got != "Unregister dev-9,Test dev-9" {
		t.Fatalf("调用不对: %s", got)
	}
	fp.err = errNoSubscription
	if perr := do("push.test", ``); perr == nil || perr.Code != CodeBadParams || perr.Message != "这台设备还没有开启通知" {
		t.Fatalf("没开通知时 push.test 应说明原因: %v", perr)
	}

	sess.touch(time.Now())
	if perr := do("client.visibility", `{"visible":true}`); perr != nil || !sess.foreground(time.Now()) {
		t.Fatalf("client.visibility 应记在这条连接上: %v", perr)
	}
	if perr := do("client.visibility", `{"visible":false}`); perr != nil || sess.foreground(time.Now()) {
		t.Fatalf("转到后台后不应算在前台: %v", perr)
	}

	// 不是从 Serve 来的调用没有设备信息。
	if _, perr := h.Dispatch(context.Background(), "push.unregister", nil); perr == nil || perr.Code != CodeInternal {
		t.Fatalf("没有设备信息时应返回 internal: %v", perr)
	}
	// 没接推送的 Handlers 不声明 push，也不认识这些方法。
	plain := &Handlers{Backend: newFakeBackend()}
	if slices.Contains(plain.Features(), FeaturePush) {
		t.Fatalf("没接推送时不应声明 push: %v", plain.Features())
	}
	for _, m := range []string{"push.register", "push.unregister", "push.test", "client.visibility"} {
		if _, perr := plain.Dispatch(ctx, m, nil); perr == nil || perr.Code != CodeUnknownMethod {
			t.Errorf("%s：没接推送时应是未知方法，实际 %v", m, perr)
		}
	}
}

// 网关接上了推送：握手声明 push，手机注册的订阅落到这台设备上。
func TestGatewayRegistersPushOverTheWire(t *testing.T) {
	tg := startTestGateway(t)
	devID, token := tg.pair(t)
	c, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.CloseNow()
	writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": token, "features": []string{}})
	ready := readMsg(t, c)
	if feats, _ := ready["features"].([]any); !slices.Contains(feats, any(FeaturePush)) {
		t.Fatalf("握手应声明 push: %v", ready)
	}
	writeMsg(t, c, map[string]any{"id": 1, "method": "push.register", "params": json.RawMessage(registerParams(t, nil))})
	if resp := readMsg(t, c); resp["error"] != nil {
		t.Fatalf("push.register 应成功: %v", resp)
	}
	for _, d := range tg.store.Snapshot().Devices {
		if d.ID == devID && (d.Push == nil || d.Push.Endpoint != "https://web.push.apple.com/QGuH3n1fV0") {
			t.Fatalf("订阅应存到这台设备上: %+v", d.Push)
		}
	}
	writeMsg(t, c, map[string]any{"id": 2, "method": "client.visibility", "params": map[string]bool{"visible": true}})
	readMsg(t, c)
	if !tg.g.reg.foreground(devID, time.Now()) {
		t.Fatal("报告了在前台的连接应让这台设备算在前台")
	}
}
```
`remote/fakebackend_test.go`：

```diff
--- a/remote/fakebackend_test.go
+++ b/remote/fakebackend_test.go
@@ -12,6 +12,7 @@ type fakeBackend struct {
 	calls  []string
 	err    error
 	events chan Event
+	notes  chan Notification
 	list   []WorkspaceSummary
 	// diffText 非空时作为 Diff 返回的文本，用来测试大消息。
 	diffText string
@@ -20,6 +21,7 @@ type fakeBackend struct {
 func newFakeBackend() *fakeBackend {
 	return &fakeBackend{
 		events: make(chan Event, 16),
+		notes:  make(chan Notification, 16),
 		list:   []WorkspaceSummary{{WID: "ws-1", Name: "修复登录", State: "working", ReviewState: "none", Alive: true}},
 	}
 }
@@ -101,3 +103,5 @@ func (f *fakeBackend) Options() Options {
 }
 
 func (f *fakeBackend) Subscribe() (<-chan Event, func()) { return f.events, func() {} }
+
+func (f *fakeBackend) Notifications() (<-chan Notification, func()) { return f.notes, func() {} }
```
`remote/engine_backend_test.go`：

```diff
--- a/remote/engine_backend_test.go
+++ b/remote/engine_backend_test.go
@@ -490,3 +490,45 @@ func TestEngineBackendListsFolders(t *testing.T) {
 		t.Fatalf("ListFolders: %+v %v", got, err)
 	}
 }
+
+// 只有标了「推到手机」的通知才从 Notifications 出来，带着工作区的名字、agent 和当时的状态。
+func TestEngineBackendForwardsNotificationsMeantForPhones(t *testing.T) {
+	b, wm, dir := newEngineBackendForTest(t)
+	wid := newCatWorkspace(t, wm, dir)
+	notes, stop := b.Notifications()
+	defer stop()
+	next := func(what string) Notification {
+		t.Helper()
+		select {
+		case n := <-notes:
+			return n
+		case <-time.After(3 * time.Second):
+			t.Fatalf("等不到通知: %s", what)
+			return Notification{}
+		}
+	}
+
+	if _, err := wm.NotifyWithoutPush(wid, "Mac", "只在 Mac 上显示"); err != nil {
+		t.Fatal(err)
+	}
+	if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: wid, Agent: "claude", Notify: true, NoPush: true, Title: "Claude", Body: "闲着"}); err != nil {
+		t.Fatal(err)
+	}
+	if _, err := wm.ApplyHookEvent(engine.HookEvent{
+		WorkspaceID: wid, Agent: "claude", State: engine.AgentStateBlocked, Detail: "等待权限确认: Bash",
+		Notify: true, Title: "Claude", Body: "等待权限确认: Bash",
+	}); err != nil {
+		t.Fatal(err)
+	}
+	sum := b.List()[0]
+	if n := next("权限确认"); n.WID != wid || n.Text != "等待权限确认: Bash" || n.State != "blocked" ||
+		n.Name != sum.Name || n.AgentLabel != sum.AgentLabel || n.AgentLabel == "" || n.At.IsZero() {
+		t.Fatalf("第一条出来的应是权限确认（前两条不推）: %+v（工作区 %+v）", n, sum)
+	}
+	if _, err := wm.Notify(wid, "构建通过", ""); err != nil {
+		t.Fatal(err)
+	}
+	if n := next("只有标题的通知"); n.Text != "构建通过" {
+		t.Fatalf("没有正文时用标题: %+v", n)
+	}
+}
```

- [ ] **Step 2: 运行，确认编译失败**

```bash
go test -count=1 -run 'TestNotifier|TestHandlersPushMethods|TestGatewayRegistersPush|TestEngineBackendForwardsNotifications' ./remote/
```

Expected: 编译失败，`undefined: Notifier`、`Notification`、`FeaturePush` 等。

- [ ] **Step 3: 实现**

`remote/notifier.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

// 推送通知（设计见 docs/superpowers/specs/2026-12-05-phone-push-design.md §5.2）。

const (
	// pushCoalesce：同一个工作区这么久之内的几条通知只推最新的一条。
	// Claude 对同一次权限请求会先后发 PermissionRequest 和 Notification(permission_prompt)。
	pushCoalesce    = 1500 * time.Millisecond
	pushPerMinute   = 30
	pushSendTimeout = 10 * time.Second
	pushNameRunes   = 40
	pushTextRunes   = 80
)

var (
	errNoSubscription  = errors.New("这台设备还没有开启通知")
	errPushUnavailable = errors.New("经中继访问时才能推送通知")
)

// Notification 是一条要推到手机的工作区通知。State 是通知发出时工作区的状态。
type Notification struct {
	WID        string
	Name       string
	AgentLabel string
	State      string
	Text       string
	At         time.Time
}

// PushService 是 Handlers 对推送的依赖，由 Notifier 实现。
type PushService interface {
	// Register 保存一台设备的订阅（已经校验过），重复注册覆盖旧的。
	Register(deviceID string, sub PushSubscription) error
	Unregister(deviceID string) error
	// Test 立刻给这台设备发一条测试通知，把失败原样返回。
	Test(ctx context.Context, deviceID string) error
}

// pushPayload 是推送的明文，手机上的 sw.js 据此显示通知。
type pushPayload struct {
	V     int       `json:"v"`
	Mac   string    `json:"mac"` // 这台 Mac 的中继房间号，页面据此找到是哪台 Mac
	WID   string    `json:"wid"`
	Name  string    `json:"name"`
	Agent string    `json:"agent"`
	Kind  string    `json:"kind"` // waiting / done / notify
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
}

// Notifier 把工作区通知推到配对的手机：合并、跳过正开着控制台的手机、限速，订阅失效时删掉它。
type Notifier struct {
	store   *Store
	reg     *connRegistry
	backend Backend
	client  *http.Client
	limit   *hitLimiter

	// 下面三个测试里会换掉。
	now   func() time.Time
	after func(d time.Duration, f func())
	send  func(ctx context.Context, client *http.Client, req pushRequest, now time.Time) error

	mu      sync.Mutex
	ctx     context.Context
	pending map[string]Notification // 每个工作区等着发的最新一条
}

func newNotifier(store *Store, reg *connRegistry, backend Backend) *Notifier {
	return &Notifier{
		store: store, reg: reg, backend: backend,
		// 推送服务不该重定向；跟着跳就可能把请求发到白名单以外的地址。
		client: &http.Client{Timeout: pushSendTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		limit:   newHitLimiter(pushPerMinute, time.Minute),
		now:     time.Now,
		after:   func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		send:    sendPush,
		ctx:     context.Background(),
		pending: map[string]Notification{},
	}
}

// run 接收后端的通知，直到 ctx 取消。
func (n *Notifier) run(ctx context.Context) {
	n.mu.Lock()
	n.ctx = ctx
	n.mu.Unlock()
	notes, stop := n.backend.Notifications()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case note, ok := <-notes:
			if !ok {
				return
			}
			n.queue(note)
		}
	}
}

// queue 记下一个工作区最新的通知；这个工作区没有计时器在等时开一个，到期时发最新的那条。
func (n *Notifier) queue(note Notification) {
	n.mu.Lock()
	_, waiting := n.pending[note.WID]
	n.pending[note.WID] = note
	n.mu.Unlock()
	if waiting {
		return
	}
	wid := note.WID
	n.after(pushCoalesce, func() {
		n.mu.Lock()
		latest, ok := n.pending[wid]
		delete(n.pending, wid)
		n.mu.Unlock()
		if ok {
			n.flush(latest)
		}
	})
}

// target 是推送的公共部分：中继地址（VAPID 的 sub）和房间号。没开远程访问或没配中继时不能推。
func pushTarget(cfg Config) (relayURL, room string, ok bool) {
	if !cfg.Enabled || cfg.RelayURL == "" {
		return "", "", false
	}
	return cfg.RelayURL, relayRoom(cfg.RelaySecret), true
}

func truncateRunes(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}

func pushRequestFor(sub PushSubscription, relayURL, room string, note Notification) (pushRequest, error) {
	p := pushPayload{
		V: 1, Mac: room, WID: note.WID, Name: truncateRunes(note.Name, pushNameRunes), Agent: note.AgentLabel,
		Kind: "notify", Text: firstLine(note.Text, pushTextRunes), At: note.At.UTC().Truncate(time.Second),
	}
	urgency := "normal"
	switch note.State {
	case "blocked":
		p.Kind, urgency = "waiting", "high"
	case "done":
		p.Kind = "done"
	}
	body, err := json.Marshal(p)
	if err != nil {
		return pushRequest{}, err
	}
	return pushRequest{
		Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth,
		VAPIDPublic: sub.VAPIDPublic, VAPIDPriv: sub.VAPIDPrivate,
		Subject: relayURL, Payload: body, Urgency: urgency, Topic: pushTopic(room, note.WID),
	}, nil
}

// flush 把一条通知发给每台开了通知、又没在看控制台的设备。
func (n *Notifier) flush(note Notification) {
	cfg := n.store.Snapshot()
	relayURL, room, ok := pushTarget(cfg)
	if !ok {
		return
	}
	now := n.now()
	for _, d := range cfg.Devices {
		if d.Push == nil || n.reg.foreground(d.ID, now) {
			continue
		}
		if !n.limit.allow(d.ID) {
			log.Printf("hivettyd: 给「%s」的推送超过每分钟 %d 条，丢弃一条", d.Name, pushPerMinute)
			continue
		}
		req, err := pushRequestFor(*d.Push, relayURL, room, note)
		if err != nil {
			continue
		}
		go func() {
			if err := n.deliver(context.Background(), d.ID, req); err != nil {
				log.Printf("hivettyd: 给「%s」推送通知失败: %v", d.Name, err)
			}
		}()
	}
}

// deliver 发一条推送，不重试。推送服务说订阅失效时删掉这台设备的订阅。
func (n *Notifier) deliver(ctx context.Context, deviceID string, req pushRequest) error {
	n.mu.Lock()
	base := n.ctx
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, pushSendTimeout)
	defer cancel()
	stop := context.AfterFunc(base, cancel) // daemon 退出时不等推送服务
	defer stop()
	err := n.send(ctx, n.client, req, n.now())
	if errors.Is(err, errPushGone) {
		if derr := n.store.dropPush(deviceID, req.Endpoint); derr != nil {
			log.Printf("hivettyd: 删除失效的推送订阅失败: %v", derr)
		}
	}
	return err
}

// Register 实现 PushService。
func (n *Notifier) Register(deviceID string, sub PushSubscription) error {
	return n.store.SetPush(deviceID, &sub)
}

// Unregister 实现 PushService。
func (n *Notifier) Unregister(deviceID string) error {
	return n.store.SetPush(deviceID, nil)
}

// Test 实现 PushService：不合并、不看是不是在前台、不计入限速。
func (n *Notifier) Test(ctx context.Context, deviceID string) error {
	cfg := n.store.Snapshot()
	relayURL, room, ok := pushTarget(cfg)
	if !ok {
		return errPushUnavailable
	}
	for _, d := range cfg.Devices {
		if d.ID != deviceID {
			continue
		}
		if d.Push == nil {
			return errNoSubscription
		}
		req, err := pushRequestFor(*d.Push, relayURL, room, Notification{Name: "Hivetty", Text: "这是一条测试通知", At: n.now()})
		if err != nil {
			return err
		}
		return n.deliver(ctx, deviceID, req)
	}
	return ErrDeviceNotFound
}
```
`remote/webpush.go`：

```diff
--- a/remote/webpush.go
+++ b/remote/webpush.go
@@ -165,6 +165,26 @@ func pushHostAllowed(endpoint string) bool {
 	return false
 }
 
+// validatePushSubscription 检查手机注册的订阅：端点在白名单里，p256dh 是合法的 P-256 点（65 字节未压缩），
+// auth 是 16 字节，VAPID 公钥和私钥是一对。
+func validatePushSubscription(sub PushSubscription) error {
+	if len(sub.Endpoint) > 2048 || !pushHostAllowed(sub.Endpoint) {
+		return errBadSubscription
+	}
+	ua, err := decodeB64URL(sub.P256dh)
+	if err != nil {
+		return errBadSubscription
+	}
+	if _, err := ecdh.P256().NewPublicKey(ua); err != nil {
+		return errBadSubscription
+	}
+	if auth, err := decodeB64URL(sub.Auth); err != nil || len(auth) != 16 {
+		return errBadSubscription
+	}
+	_, err = parseVAPID(sub.VAPIDPublic, sub.VAPIDPrivate)
+	return err
+}
+
 // pushRequest 是一条待发的推送。
 type pushRequest struct {
 	Endpoint, P256dh, Auth string
```
`remote/handlers.go`：

```diff
--- a/remote/handlers.go
+++ b/remote/handlers.go
@@ -81,6 +81,9 @@ type ImageUploadResult struct {
 // FeatureImages 在握手时告诉手机：可以上传图片、随消息和新任务发给 agent。
 const FeatureImages = "images"
 
+// FeaturePush 在握手时告诉手机：可以注册推送通知（push.register 等）。
+const FeaturePush = "push"
+
 // FeatureFolders 在握手时告诉手机：新建任务时可以浏览这台 Mac 家目录下的文件夹（fs.list）。
 const FeatureFolders = "fs"
 
@@ -133,13 +136,16 @@ type Backend interface {
 	Options() Options
 	ListFolders(path string) (FolderList, error)
 	Subscribe() (<-chan Event, func())
+	// Notifications 给出要推到手机的工作区通知（只在 Mac 上显示的那些不在其中）；用完调用返回的函数停止。
+	Notifications() (<-chan Notification, func())
 }
 
 // Handlers 把协议方法映射到 Backend，并在调用后端之前做完参数校验。
-// Images 为 nil 时不接受图片（image.upload 是未知方法）。
+// Images 为 nil 时不接受图片（image.upload 是未知方法）；Push 为 nil 时不接受推送相关的方法。
 type Handlers struct {
 	Backend Backend
 	Images  *ImageStore
+	Push    PushService
 }
 
 // Features 是握手时告诉手机的功能列表。
@@ -148,6 +154,9 @@ func (h *Handlers) Features() []string {
 	if h.Images != nil {
 		features = append(features, FeatureImages)
 	}
+	if h.Push != nil {
+		features = append(features, FeaturePush)
+	}
 	return features
 }
 
@@ -191,7 +200,8 @@ func mapBackendError(err error) *Error {
 		return &Error{Code: CodeTerminalExited, Message: "终端已退出，请在 Mac 上重启工作区"}
 	case errors.Is(err, ErrStale):
 		return &Error{Code: CodeStale, Message: "权限请求已变化，请刷新后再试"}
-	case errors.Is(err, ErrBadParams):
+	case errors.Is(err, ErrBadParams), errors.Is(err, errBadSubscription), errors.Is(err, errNoSubscription),
+		errors.Is(err, errPushUnavailable), errors.Is(err, errPushGone):
 		return &Error{Code: CodeBadParams, Message: err.Error()}
 	case errors.Is(err, ErrFolderNotFound):
 		return &Error{Code: CodeNotFound, Message: err.Error()}
@@ -206,9 +216,54 @@ func mapBackendError(err error) *Error {
 	}
 }
 
+// dispatchPush 处理推送相关的方法。设备取自这条连接握手时校验过的 token，不取自参数。
+func (h *Handlers) dispatchPush(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
+	sess := sessionFrom(ctx)
+	if sess == nil {
+		return nil, &Error{Code: CodeInternal, Message: "这条连接没有设备信息"}
+	}
+	switch method {
+	case "push.register":
+		var p struct {
+			Endpoint     string `json:"endpoint"`
+			P256dh       string `json:"p256dh"`
+			Auth         string `json:"auth"`
+			VAPIDPublic  string `json:"vapid_public"`
+			VAPIDPrivate string `json:"vapid_private"`
+		}
+		if perr := decodeParams(params, &p); perr != nil {
+			return nil, perr
+		}
+		sub := PushSubscription{Endpoint: p.Endpoint, P256dh: p.P256dh, Auth: p.Auth, VAPIDPublic: p.VAPIDPublic, VAPIDPrivate: p.VAPIDPrivate}
+		if err := validatePushSubscription(sub); err != nil {
+			return nil, mapBackendError(err)
+		}
+		return nil, mapBackendError(h.Push.Register(sess.Device.ID, sub))
+	case "push.unregister":
+		return nil, mapBackendError(h.Push.Unregister(sess.Device.ID))
+	case "push.test":
+		return nil, mapBackendError(h.Push.Test(ctx, sess.Device.ID))
+	default: // client.visibility
+		var p struct {
+			Visible bool `json:"visible"`
+		}
+		if perr := decodeParams(params, &p); perr != nil {
+			return nil, perr
+		}
+		sess.SetVisible(p.Visible)
+		return nil, nil
+	}
+}
+
 // Dispatch 实现 Dispatcher。
-func (h *Handlers) Dispatch(_ context.Context, method string, params json.RawMessage) (any, *Error) {
+func (h *Handlers) Dispatch(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
 	switch method {
+	case "push.register", "push.unregister", "push.test", "client.visibility":
+		if h.Push != nil {
+			return h.dispatchPush(ctx, method, params)
+		}
+		return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法 " + method}
+
 	case "workspaces.list":
 		return h.Backend.List(), nil
 
```
`remote/engine_backend.go`：

```diff
--- a/remote/engine_backend.go
+++ b/remote/engine_backend.go
@@ -457,3 +457,47 @@ func (b *EngineBackend) Subscribe() (<-chan Event, func()) {
 		})
 	}
 }
+
+// Notifications 实现 Backend：把 engine 里标了「推到手机」的工作区通知转出来。
+// 手机来不及收时丢弃最旧以外的新通知不合适，这里直接丢新的：通道有 64 条的余量，推送本身也有限速。
+func (b *EngineBackend) Notifications() (<-chan Notification, func()) {
+	src, unsub := b.wm.SubscribeEvents()
+	out := make(chan Notification, 64)
+	done := make(chan struct{})
+	go func() {
+		defer close(out)
+		for {
+			select {
+			case <-done:
+				return
+			case ev, ok := <-src:
+				if !ok {
+					return
+				}
+				if ev.Type != engine.EventNotification || ev.Data["push"] != true {
+					continue
+				}
+				ws, err := b.wm.Get(ev.WorkspaceID)
+				if err != nil {
+					continue
+				}
+				sum, _, _, _ := b.summarize(ws)
+				text, _ := ev.Data["body"].(string)
+				if text == "" {
+					text, _ = ev.Data["title"].(string)
+				}
+				select {
+				case out <- Notification{WID: sum.WID, Name: sum.Name, AgentLabel: sum.AgentLabel, State: sum.State, Text: text, At: ev.At}:
+				default:
+				}
+			}
+		}
+	}()
+	var once sync.Once
+	return out, func() {
+		once.Do(func() {
+			close(done)
+			unsub()
+		})
+	}
+}
```
`remote/gateway.go`：

```diff
--- a/remote/gateway.go
+++ b/remote/gateway.go
@@ -163,6 +163,7 @@ type Gateway struct {
 	version    string
 	name       string // 这台 Mac 给人看的名字，握手时告诉手机
 	reg        *connRegistry
+	push       *Notifier // 把工作区通知推到配对的手机
 	pairLimit  *hitLimiter
 	authLimit  *hitLimiter
 	retryEvery time.Duration
@@ -203,12 +204,13 @@ func newGateway(store *Store, backend Backend, version string) *Gateway {
 		updateChecked: make(map[string]bool),
 		secrets:       defaultSecretStore(),
 	}
+	g.push = newNotifier(store, g.reg, backend)
 	store.OnRevoke(g.reg.closeDevice)
 	return g
 }
 
 func (g *Gateway) handlers() *Handlers {
-	return &Handlers{Backend: g.backend, Images: g.images}
+	return &Handlers{Backend: g.backend, Images: g.images, Push: g.push}
 }
 
 // Start 创建网关并在后台按配置维持监听，ctx 取消时关闭。
@@ -217,6 +219,7 @@ func Start(ctx context.Context, store *Store, backend Backend, version string) *
 	g.ctx = ctx
 	go g.run(ctx)
 	go g.runRelay(ctx)
+	go g.push.run(ctx)
 	return g
 }
 
```
`daemontext/english.go`：

```diff
--- a/daemontext/english.go
+++ b/daemontext/english.go
@@ -206,6 +206,10 @@ var English = map[string]string{
 	"推送内容过大":                                        "The push message is too large",
 	"连不上推送服务: %w":                                   "Could not reach the push service: %w",
 	"推送服务返回 HTTP %d":                                "The push service returned HTTP %d",
+	"这条连接没有设备信息":                                    "This connection has no device information",
+	"这台设备还没有开启通知":                                   "Notifications are not turned on for this device",
+	"经中继访问时才能推送通知":                                  "Notifications only work when you connect through a relay",
+	"这是一条测试通知":                                      "This is a test notification",
 	"请选择 agent":                                     "Choose an agent",
 	"请填写任务描述":                                       "Enter a task description",
 	"任务描述过长":                                        "The task description is too long",
```

- [ ] **Step 4: 生成、格式化、运行**

```bash
"$(go env GOROOT)/bin/gofmt" -w daemontext/english.go
go generate ./daemontext
"$(go env GOROOT)/bin/gofmt" -l remote daemontext   # 应无输出
go vet ./remote/
go test -count=1 ./daemontext
go test -count=1 -race ./remote/
```

Expected: 全部 PASS。`-race` 要带上：`Notifier` 的发送在单独的 goroutine 里。

- [ ] **Step 5: 不提交。**

---

### Task 5: Mac 设置里的「通知」标签

**Files:**
- Test: `remote_settings_test.go`、`client/remote_test.go`
- Modify: `client/remote.go`、`remote_settings.go`

**Interfaces:**
- Consumes: Task 3 的 `DeviceView.Push`（`GET /api/v1/remote` 的 `devices[].push`）。
- Produces: `client.RemoteDevice.Push bool`。

`tr("通知")` 的英文在 `i18n_en.go` 里已经有（`"通知": "Notifications"`），不要再加。

- [ ] **Step 1: 写失败的测试**

`remote_settings_test.go`：

```diff
--- a/remote_settings_test.go
+++ b/remote_settings_test.go
@@ -409,3 +409,28 @@ func TestRemoteSettingsRelayUpdateError(t *testing.T) {
 		t.Fatalf("重试后应显示正在更新: %d %v", api.retries, tt.Texts())
 	}
 }
+
+// 开了推送通知的设备，名字旁边标「通知」；没开的不标。
+func TestRemoteSettingsMarksDevicesThatGetNotifications(t *testing.T) {
+	count := func(push bool) int {
+		api := &fakeRemoteAPI{status: client.RemoteStatus{
+			Enabled: true, BindAddr: "100.64.0.1", Port: 18090, Listening: true, ListenAddr: "100.64.0.1:18090",
+			Addresses: []client.RemoteAddress{{IP: "100.64.0.1", Kind: "tailscale"}},
+			Devices: []client.RemoteDevice{
+				{ID: "dev-1", Name: "我的 iPhone", CreatedAt: time.Now(), Push: push},
+				{ID: "dev-2", Name: "平板", CreatedAt: time.Now()},
+			},
+		}}
+		_, tt := newRemoteSettingsTester(t, api)
+		n := 0
+		for _, s := range tt.Texts() {
+			if s == "通知" {
+				n++
+			}
+		}
+		return n
+	}
+	if without, with := count(false), count(true); with != without+1 {
+		t.Fatalf("只有开了通知的那台设备应多出一个「通知」标签: 没开 %d 个，开了 %d 个", without, with)
+	}
+}
```
`client/remote_test.go`：

```diff
--- a/client/remote_test.go
+++ b/client/remote_test.go
@@ -18,14 +18,14 @@ func TestRemoteClientMethods(t *testing.T) {
 		case strings.HasSuffix(r.URL.Path, "/pairing"):
 			_, _ = w.Write([]byte(`{"url":"http://100.64.0.1:18090/#pair=abc&pk=def","expires_at":"2026-11-30T10:00:00Z"}`))
 		default:
-			_, _ = w.Write([]byte(`{"enabled":true,"bind_addr":"100.64.0.1","port":18090,"listening":true,"devices":[{"id":"dev-1","name":"手机"}],"addresses":[{"ip":"100.64.0.1","kind":"tailscale"}]}`))
+			_, _ = w.Write([]byte(`{"enabled":true,"bind_addr":"100.64.0.1","port":18090,"listening":true,"devices":[{"id":"dev-1","name":"手机","push":true}],"addresses":[{"ip":"100.64.0.1","kind":"tailscale"}]}`))
 		}
 	}))
 	defer srv.Close()
 	c := New(srv.URL)
 
 	st, err := c.RemoteStatus()
-	if err != nil || !st.Enabled || len(st.Devices) != 1 || st.Addresses[0].Kind != "tailscale" {
+	if err != nil || !st.Enabled || len(st.Devices) != 1 || !st.Devices[0].Push || st.Addresses[0].Kind != "tailscale" {
 		t.Fatalf("RemoteStatus: %+v err=%v", st, err)
 	}
 	if _, err := c.UpdateRemote(RemoteUpdate{Enabled: true, BindAddr: "100.64.0.1", Port: 18090}); err != nil {
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test -count=1 -run TestRemoteSettingsMarksDevicesThatGetNotifications .
go test -count=1 -run TestRemoteClientMethods ./client/
```

Expected: 编译失败，`client.RemoteDevice` 没有 `Push`。

- [ ] **Step 3: 实现**

`client/remote.go`：

```diff
--- a/client/remote.go
+++ b/client/remote.go
@@ -12,6 +12,8 @@ type RemoteDevice struct {
 	Name       string    `json:"name"`
 	CreatedAt  time.Time `json:"created_at"`
 	LastUsedAt time.Time `json:"last_used_at"`
+	// Push 表示这台设备开了推送通知。
+	Push bool `json:"push"`
 }
 
 // RemoteAddress 是一个可选的绑定地址，Kind 取值 tailscale / lan / other。
```
`remote_settings.go`：

```diff
--- a/remote_settings.go
+++ b/remote_settings.go
@@ -358,7 +358,16 @@ func (a *app) remoteSettingsTab(c *ui.Context, t *ui.Theme) {
 	for _, dev := range st.Devices {
 		ui.Row(c.Key("remote-dev-" + dev.ID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
 			ui.Column(c).Grow(1).Gap(1).Children(func() {
-				ui.Text(c, trDaemon(dev.Name)).FontSize(12)
+				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
+					ui.Text(c, trDaemon(dev.Name)).FontSize(12)
+					if dev.Push {
+						// 这台设备开了推送通知：agent 等你确认或做完时它会收到系统通知。
+						ui.Row(c).Padding(1, 6, 1, 6).Radius(radiusXs).
+							Background(ui.Hex(pal.Accent).Alpha(0.16)).AlignItems(ui.Center).Children(func() {
+							ui.Text(c, tr("通知")).FontSize(10).FontWeight(uiWeightSemibold).TextColor(ui.Hex(pal.Accent)).SingleLine()
+						})
+					}
+				})
 				used := tr("尚未使用")
 				if !dev.LastUsedAt.IsZero() {
 					used = tr("最近使用 ") + dev.LastUsedAt.Local().Format("01-02 15:04")
```

- [ ] **Step 4: 运行，确认通过**

```bash
"$(go env GOROOT)/bin/gofmt" -l .   # 应无输出
go tool mygo vet .
go test -count=1 -run 'TestRemoteSettings|TestEveryUIStringHasEnglish' .
go test -count=1 ./client/
```

Expected: PASS。

- [ ] **Step 5: 不提交。**

---

### Task 6: 手机页面：Service Worker、设置页、粘贴配对链接

**Files:**
- Create: `remote/web/push.js`、`remote/web/sw.js`、`remote/web/icon-192.png`、`remote/web/icon-512.png`、`remote/web/icon-180.png`、`remote/testdata/push_check.js`
- Modify: `remote/web/app.js`、`remote/web/index.html`、`remote/web/app.css`、`remote/web/i18n.js`、`remote/web/manifest.webmanifest`
- Test: `remote/web_test.go`

**Interfaces:**
- Consumes: Task 4 的协议方法名和 `FeaturePush`；`parseVAPID`（Task 2）。
- Produces: `window.HVPush`（`self.HVPush`）：
  - 纯逻辑：`notification(payload, t, td)` → `{ title, options }`；`parsePairLink(text, origin)` → `{ code, pk, room }`、`{ other: true }` 或 `null`；`openHash({ mac, wid })`、`parseOpen(hash)`；`status(env)` → `'insecure' | 'ios-install' | 'unsupported' | 'denied' | 'ready'`；`enabled(store)`、`setEnabled(store, on)`；`vapidKeys(jwk)` → `{ public, private }`
  - 浏览器：`env(win, feature, relay)`、`start(win)`、`params(win, create)` → `push.register` 的参数或 `null`、`unsubscribe(win)`

几处要点：

- `push.js` 同时被页面和 Service Worker 加载，加载时不能碰 `window`、`document`；要用浏览器接口的函数把 `window` 当参数。
- **申请通知权限必须发生在点按里**（iPhone 的要求）：`enablePush` 的第一步就是 `Notification.requestPermission()`，前面不能有别的异步步骤。
- **页面此前没有设置界面**：新增路由 `#/settings`，列表页标题栏在「新建任务」左边加一个「⚙」。
- `pairIfNeeded` 拆出 `pairWith(code, pk, room)`，扫码和粘贴共用；`reconnectFresh(pair)` 多一个参数，带着还没完成的配对重新连。
- 新建任务、设置等页面不拉数据：在前台时每 6 秒报一次 `client.visibility`，免得 Mac 以为页面被挂起了而开始推送。
- 两边的 CSP 都是 `default-src 'self'`，同源的 `sw.js` 和它 `importScripts` 的文件可以加载，不用改响应头。

- [ ] **Step 1: 图标**

```bash
for s in 192 512 180; do sips -z $s $s resources/icon.png --out remote/web/icon-$s.png >/dev/null; done
ls -la remote/web/icon-*.png
```

Expected: 三个 PNG，大小分别约 9 KB、27 KB、8 KB。

- [ ] **Step 2: 写失败的测试**

`remote/testdata/push_check.js`：

```js
'use strict';
// 由 TestWebPushHelpers 启动：检查网页端推送相关的纯逻辑（remote/web/push.js）。
// 用法：node push_check.js <push.js 的路径>；全部通过时输出一行「OK <签名公钥> <签名私钥>」，
// Go 那边再核对这对密钥是 daemon 认的格式。
const assert = require('assert');
const { webcrypto } = require('crypto');
require(process.argv[2]);
const P = globalThis.HVPush;

// t 给文字加上方括号、td 加上尖括号，方便看出哪些文字经过了哪一个。
const t = (s) => '[' + s + ']', td = (s) => (s ? '<' + s + '>' : s);

// 通知的标题是「工作区名 · agent」，正文是 daemon 给的那句话；同一个工作区的通知用同一个 tag，新的替换旧的。
assert.deepStrictEqual(P.notification({ v: 1, mac: 'room1', wid: 'ws-1', name: '修复登录', agent: 'Claude Code', kind: 'waiting', text: '等待权限确认: Bash' }, t, td), {
  title: '修复登录 · <Claude Code>',
  options: { body: '<等待权限确认: Bash>', tag: 'room1:ws-1', renotify: true, icon: 'icon-192.png', data: { mac: 'room1', wid: 'ws-1' } },
});
// 没有正文时按 kind 给一句话；没有 agent 时标题只有名字。
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 'w', name: 'n', agent: '', kind: 'waiting', text: '' }, t, td).options.body, '[等你确认]');
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 'w', name: 'n', agent: '', kind: 'done', text: '' }, t, td).options.body, '[已完成]');
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 'w', name: 'n', agent: '', kind: 'notify', text: '' }, t, td).options.body, '');
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: '', name: 'Hivetty', kind: 'notify', text: 'x' }, t, td).title, 'Hivetty');
// 内容看不懂也要显示一条通知：浏览器要求每条推送都显示。
for (const bad of [null, 'x', {}, { v: 2, mac: 'r' }, { v: 1 }]) {
  assert.deepStrictEqual(P.notification(bad, t, td), { title: 'Hivetty', options: { body: '[Hivetty 有新动态]', icon: 'icon-192.png', data: {} } });
}
// 字段类型不对时当作没有，不抛错。
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 7, name: {}, agent: [], text: 3 }, t, td).title, 'Hivetty');

// 粘贴的配对链接：只取片段里的 pair、pk、room；必须和当前页面同一个来源。
const origin = 'https://relay.example.com';
assert.deepStrictEqual(P.parsePairLink('  https://relay.example.com/#pair=CODE&pk=PK&room=ROOM \n', origin), { code: 'CODE', pk: 'PK', room: 'ROOM' });
assert.deepStrictEqual(P.parsePairLink('https://relay.example.com/#pair=CODE&pk=PK', origin), { code: 'CODE', pk: 'PK', room: '' });
assert.deepStrictEqual(P.parsePairLink('https://other.example.com/#pair=CODE&pk=PK&room=ROOM', origin), { other: true });
assert.deepStrictEqual(P.parsePairLink('http://relay.example.com/#pair=CODE&pk=PK&room=ROOM', origin), { other: true });
for (const bad of ['', '不是链接', 'https://relay.example.com/', 'https://relay.example.com/#pair=CODE', 'https://relay.example.com/#pk=PK&room=R']) {
  assert.strictEqual(P.parsePairLink(bad, origin), null, bad);
}

// 点通知打开的地址：#open=<Mac>:<工作区>，工作区可以为空（测试通知）。
assert.strictEqual(P.openHash({ mac: 'room-1', wid: 'ws-80ed7d39' }), '#open=room-1:ws-80ed7d39');
assert.deepStrictEqual(P.parseOpen('#open=room-1:ws-80ed7d39'), { mac: 'room-1', wid: 'ws-80ed7d39' });
assert.deepStrictEqual(P.parseOpen(P.openHash({ mac: 'r', wid: '' })), { mac: 'r', wid: '' });
assert.deepStrictEqual(P.parseOpen(P.openHash({ mac: 'r', wid: 'a b/c' })), { mac: 'r', wid: 'a b/c' });
for (const bad of ['', '#/', '#open=', '#open=nocolon', '#pair=x', '#open=%E0%A4%A:x']) assert.strictEqual(P.parseOpen(bad), null, bad);

// 设置页「通知」区块显示哪一种情况（设计 §7.1），从上到下第一个符合的。
const ok = { secure: true, relay: true, supported: true, feature: true, ios: false, standalone: false, permission: 'default' };
const st = (over) => P.status(Object.assign({}, ok, over));
assert.strictEqual(st({}), 'ready');
assert.strictEqual(st({ permission: 'granted' }), 'ready');
assert.strictEqual(st({ secure: false }), 'insecure');
assert.strictEqual(st({ relay: false }), 'insecure', '直连（包括 localhost）不能推送');
assert.strictEqual(st({ ios: true, supported: false }), 'ios-install', 'iPhone 的 Safari 标签页里没有推送接口，要先添加到主屏幕');
assert.strictEqual(st({ ios: true, standalone: true }), 'ready');
assert.strictEqual(st({ ios: true, standalone: true, supported: false }), 'unsupported', '主屏幕应用里还没有推送接口：系统太旧');
assert.strictEqual(st({ supported: false }), 'unsupported');
assert.strictEqual(st({ feature: false }), 'unsupported');
assert.strictEqual(st({ permission: 'denied' }), 'denied');

// 开关存在 localStorage 里。
{
  const data = new Map();
  const store = { getItem: (k) => (data.has(k) ? data.get(k) : null), setItem: (k, v) => data.set(k, String(v)), removeItem: (k) => data.delete(k) };
  assert.strictEqual(P.enabled(store), false);
  P.setEnabled(store, true);
  assert.strictEqual(P.enabled(store), true);
  P.setEnabled(store, false);
  assert.strictEqual(P.enabled(store), false);
  assert.strictEqual(data.size, 0);
}

// 签名密钥：公钥是 65 字节的未压缩点，私钥是 32 字节，都是不带填充的 base64url。
(async () => {
  const pair = await webcrypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign']);
  const jwk = await webcrypto.subtle.exportKey('jwk', pair.privateKey);
  const keys = P.vapidKeys(jwk);
  const raw = Buffer.from(await webcrypto.subtle.exportKey('raw', pair.publicKey));
  assert.strictEqual(raw.length, 65);
  assert.strictEqual(keys.public, raw.toString('base64url'));
  assert.strictEqual(Buffer.from(keys.private, 'base64url').length, 32);
  assert.ok(!/[=+/]/.test(keys.public + keys.private));
  console.log('OK ' + keys.public + ' ' + keys.private);
})().catch((e) => { console.error(e); process.exit(1); });
```
`remote/web_test.go`：

```diff
--- a/remote/web_test.go
+++ b/remote/web_test.go
@@ -1,6 +1,8 @@
 package remote
 
 import (
+	"encoding/json"
+	"image/png"
 	"io"
 	"net/http"
 	"os/exec"
@@ -29,6 +31,11 @@ func TestWebAssetsAreServedWithCorrectTypes(t *testing.T) {
 		"/macs.js":              "javascript",
 		"/images.js":            "javascript",
 		"/folders.js":           "javascript",
+		"/push.js":              "javascript",
+		"/sw.js":                "javascript",
+		"/icon-192.png":         "image/png",
+		"/icon-512.png":         "image/png",
+		"/icon-180.png":         "image/png",
 		"/i18n.js":              "javascript",
 		"/app.css":              "text/css",
 		"/manifest.webmanifest": "application/manifest+json",
@@ -58,7 +65,7 @@ func TestWebAssetsAreServedWithCorrectTypes(t *testing.T) {
 
 // 页面只能用文本节点展示 daemon 发来的内容，并且必须满足 CSP（不能有内联脚本或内联事件）。
 func TestWebAppNeverInjectsHTML(t *testing.T) {
-	for _, name := range []string{"app.js", "relay.js", "macs.js", "i18n.js", "images.js", "folders.js"} {
+	for _, name := range []string{"app.js", "relay.js", "macs.js", "i18n.js", "images.js", "folders.js", "push.js", "sw.js"} {
 		js := readAsset(t, name)
 		for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
 			if strings.Contains(js, banned) {
@@ -223,7 +230,8 @@ func TestCleanComputerName(t *testing.T) {
 
 // 控制台页面里每一处 t('…') 的中文原文都要在 i18n.js 里有英文，否则英文手机上会夹着中文。
 func TestWebConsoleStringsAllHaveEnglish(t *testing.T) {
-	app := readAsset(t, "app.js")
+	// 页面的文字在 app.js 里；通知的文字在 push.js 里（Service Worker 也用它）。
+	sources := map[string]string{"app.js": readAsset(t, "app.js"), "push.js": readAsset(t, "push.js"), "sw.js": readAsset(t, "sw.js")}
 	table := readAsset(t, "i18n.js")
 	en := map[string]string{}
 	for _, m := range regexp.MustCompile(`(?m)^\s+("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'): ("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'),$`).FindAllStringSubmatch(table, -1) {
@@ -235,10 +243,12 @@ func TestWebConsoleStringsAllHaveEnglish(t *testing.T) {
 	han := regexp.MustCompile(`\p{Han}`)
 	var missing []string
 	used := map[string]bool{"Hivetty 远程控制台": true}
-	for _, m := range regexp.MustCompile(`\bt\('((?:[^'\\]|\\.)*)'\)`).FindAllStringSubmatch(app, -1) {
-		used[m[1]] = true
-		if _, ok := en[m[1]]; !ok {
-			missing = append(missing, m[1])
+	for _, src := range sources {
+		for _, m := range regexp.MustCompile(`\bt\('((?:[^'\\]|\\.)*)'\)`).FindAllStringSubmatch(src, -1) {
+			used[m[1]] = true
+			if _, ok := en[m[1]]; !ok {
+				missing = append(missing, m[1])
+			}
 		}
 	}
 	if len(missing) > 0 {
@@ -253,14 +263,16 @@ func TestWebConsoleStringsAllHaveEnglish(t *testing.T) {
 		}
 	}
 	// 页面里不应再有绕过 t() 直接写的中文（注释除外）。
-	for i, line := range strings.Split(app, "\n") {
-		code := line
-		if j := strings.Index(code, "//"); j >= 0 && !strings.Contains(code[:j], "http") {
-			code = code[:j]
-		}
-		code = regexp.MustCompile(`\bt\('(?:[^'\\]|\\.)*'\)`).ReplaceAllString(code, "")
-		if han.MatchString(code) {
-			t.Errorf("app.js 第 %d 行有没经过 t() 的中文：%s", i+1, strings.TrimSpace(line))
+	for name, src := range sources {
+		for i, line := range strings.Split(src, "\n") {
+			code := line
+			if j := strings.Index(code, "//"); j >= 0 && !strings.Contains(code[:j], "http") {
+				code = code[:j]
+			}
+			code = regexp.MustCompile(`\bt\('(?:[^'\\]|\\.)*'\)`).ReplaceAllString(code, "")
+			if han.MatchString(code) {
+				t.Errorf("%s 第 %d 行有没经过 t() 的中文：%s", name, i+1, strings.TrimSpace(line))
+			}
 		}
 	}
 	html := readAsset(t, "index.html")
@@ -363,3 +375,78 @@ func TestWebAppBrowsesMacFolders(t *testing.T) {
 		t.Fatalf("folders.js 检查没通过: %v\n%s", err, out)
 	}
 }
+
+// 推送相关的纯逻辑在 web/push.js 里（通知的文字、配对链接、点通知打开的地址、设置页显示哪种情况、签名密钥的格式），
+// 用 node 跑 testdata/push_check.js 检查；它生成的签名密钥必须是 daemon 认的格式。
+func TestWebPushHelpers(t *testing.T) {
+	node, err := exec.LookPath("node")
+	if err != nil {
+		t.Skip("没有 node，跳过网页端逻辑检查")
+	}
+	js, err := filepath.Abs(filepath.Join("web", "push.js"))
+	if err != nil {
+		t.Fatal(err)
+	}
+	out, err := exec.Command(node, filepath.Join("testdata", "push_check.js"), js).CombinedOutput()
+	fields := strings.Fields(string(out))
+	if err != nil || len(fields) != 3 || fields[0] != "OK" {
+		t.Fatalf("push.js 检查没通过: %v\n%s", err, out)
+	}
+	if _, err := parseVAPID(fields[1], fields[2]); err != nil {
+		t.Fatalf("页面生成的签名密钥 daemon 不认: %v", err)
+	}
+}
+
+// 页面接上了推送：Service Worker、设置页、粘贴配对链接、点通知打开工作区，名字都和协议一致。
+func TestWebAppOffersNotifications(t *testing.T) {
+	js := readAsset(t, "app.js")
+	for _, want := range []string{
+		"'push.register'", "'push.unregister'", "'push.test'", "'client.visibility'", "indexOf('" + FeaturePush + "')",
+		"HVPush.start(window)", "HVPush.parsePairLink(", "HVPush.parseOpen(", "#/settings", "serviceWorker.addEventListener('message'",
+	} {
+		if !strings.Contains(js, want) {
+			t.Errorf("app.js 应包含 %s", want)
+		}
+	}
+	sw := readAsset(t, "sw.js")
+	for _, want := range []string{
+		"importScripts('daemon_texts.js', 'i18n.js', 'push.js')", "addEventListener('push'", "showNotification(",
+		"addEventListener('notificationclick'", "postMessage({ open:", "openWindow(",
+	} {
+		if !strings.Contains(sw, want) {
+			t.Errorf("sw.js 应包含 %s", want)
+		}
+	}
+	push := readAsset(t, "push.js")
+	for _, want := range []string{"register('sw.js')", "userVisibleOnly: true", "namedCurve: 'P-256'", "vapid_public", "vapid_private", "p256dh"} {
+		if !strings.Contains(push, want) {
+			t.Errorf("push.js 应包含 %s", want)
+		}
+	}
+	html := readAsset(t, "index.html")
+	if i := strings.Index(html, `src="push.js"`); i < 0 || i > strings.Index(html, `src="app.js"`) || i < strings.Index(html, `src="i18n.js"`) {
+		t.Fatal("index.html 应在 i18n.js 之后、app.js 之前加载 push.js")
+	}
+	if !strings.Contains(html, `<link rel="apple-touch-icon" href="icon-180.png">`) {
+		t.Fatal("index.html 应声明 apple-touch-icon（添加到主屏幕时的图标）")
+	}
+	var manifest struct {
+		ID    string `json:"id"`
+		Icons []struct {
+			Src, Sizes, Type string
+		} `json:"icons"`
+	}
+	if err := json.Unmarshal([]byte(readAsset(t, "manifest.webmanifest")), &manifest); err != nil {
+		t.Fatalf("manifest 不是合法的 JSON: %v", err)
+	}
+	if manifest.ID != "./" || len(manifest.Icons) != 2 || manifest.Icons[0].Src != "icon-192.png" || manifest.Icons[0].Sizes != "192x192" ||
+		manifest.Icons[1].Src != "icon-512.png" || manifest.Icons[1].Sizes != "512x512" || manifest.Icons[0].Type != "image/png" {
+		t.Fatalf("manifest 应有 id 和 192、512 两个图标: %+v", manifest)
+	}
+	for name, size := range map[string]int{"icon-192.png": 192, "icon-512.png": 512, "icon-180.png": 180} {
+		cfg, err := png.DecodeConfig(strings.NewReader(readAsset(t, name)))
+		if err != nil || cfg.Width != size || cfg.Height != size {
+			t.Errorf("%s 应是 %d×%d 的 PNG: %+v %v", name, size, size, cfg, err)
+		}
+	}
+}
```

- [ ] **Step 3: 运行，确认失败**

```bash
go test -count=1 -run 'TestWeb' ./remote/
```

Expected: FAIL，`内嵌资源 push.js 缺失`、`TestWebAppOffersNotifications` 等。

- [ ] **Step 4: `push.js`、`sw.js`、manifest、`index.html`**

`remote/web/push.js`：

```js
'use strict';
// 推送通知在手机这一侧的逻辑（设计见 docs/superpowers/specs/2026-12-05-phone-push-design.md §6、§7）。
//
// 页面和 Service Worker（sw.js）都加载这个文件，所以加载时不碰 window、document：
// 要用浏览器接口的函数都把 window 当参数传进来。前半部分是纯逻辑，remote/testdata/push_check.js 用 node 检查。
(function (root) {
  const ENABLED = 'hv.push', KEYS = 'hv.push.keys', ICON = 'icon-192.png';

  function fromB64(s) {
    const bin = atob(String(s).replace(/-/g, '+').replace(/_/g, '/'));
    return Uint8Array.from(bin, (ch) => ch.charCodeAt(0));
  }

  function toB64(bytes) {
    let bin = '';
    for (const b of bytes) bin += String.fromCharCode(b);
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  const str = (v) => (typeof v === 'string' ? v : '');

  // notification 把 daemon 推来的内容变成一条系统通知。t、td 是 i18n.js 的两个翻译函数。
  // 内容看不懂时也给出一条：浏览器要求每条推送都显示通知。
  function notification(p, t, td) {
    if (!p || typeof p !== 'object' || p.v !== 1 || typeof p.mac !== 'string') {
      return { title: 'Hivetty', options: { body: t('Hivetty 有新动态'), icon: ICON, data: {} } };
    }
    const name = str(p.name) || 'Hivetty', agent = td(str(p.agent)), wid = str(p.wid);
    const fallback = p.kind === 'waiting' ? t('等你确认') : p.kind === 'done' ? t('已完成') : '';
    return {
      title: agent ? name + ' · ' + agent : name,
      // tag 相同的新通知替换旧的：同一个工作区只留最新一条；renotify 让替换时照样提醒。
      options: { body: td(str(p.text)) || fallback, tag: p.mac + ':' + wid, renotify: true, icon: ICON, data: { mac: p.mac, wid: wid } },
    };
  }

  // parsePairLink 解析粘贴进来的配对链接。不是配对链接返回 null；属于别的网址（另一个中继）返回 { other: true }：
  // 配对信息按网址分开存，在这个页面里配不了别的中继上的 Mac。
  function parsePairLink(text, origin) {
    let u;
    try { u = new URL(String(text || '').trim()); } catch (e) { return null; }
    const q = new URLSearchParams(u.hash.slice(1));
    const code = q.get('pair'), pk = q.get('pk');
    if (!code || !pk) return null;
    if (u.origin !== origin) return { other: true };
    return { code: code, pk: pk, room: q.get('room') || '' };
  }

  // 点通知打开的地址：#open=<Mac 的房间号>:<工作区>。房间号是 base64url，里面没有冒号。
  const openHash = (d) => '#open=' + encodeURIComponent(d.mac) + ':' + encodeURIComponent(d.wid || '');

  function parseOpen(hash) {
    const m = /^#open=([^:]+):(.*)$/.exec(hash || '');
    if (!m) return null;
    try { return { mac: decodeURIComponent(m[1]), wid: decodeURIComponent(m[2]) }; } catch (e) { return null; }
  }

  // status 决定设置页「通知」区块显示哪一种情况，env 见下面的 env()。
  function status(env) {
    if (!env.secure || !env.relay) return 'insecure';
    if (env.ios && !env.standalone) return 'ios-install';
    if (!env.supported || !env.feature) return 'unsupported';
    if (env.permission === 'denied') return 'denied';
    return 'ready';
  }

  function enabled(store) {
    try { return store.getItem(ENABLED) === '1'; } catch (e) { return false; }
  }

  function setEnabled(store, on) {
    try { if (on) store.setItem(ENABLED, '1'); else store.removeItem(ENABLED); } catch (e) { /* ignore */ }
  }

  // vapidKeys 把 WebCrypto 导出的 P-256 私钥（JWK）换成 daemon 要的格式：
  // 公钥是 65 字节的未压缩点（0x04 ‖ x ‖ y），私钥是 32 字节的 d，都是 base64url。
  function vapidKeys(jwk) {
    const x = fromB64(jwk.x), y = fromB64(jwk.y), pub = new Uint8Array(65);
    pub[0] = 4;
    pub.set(x, 1);
    pub.set(y, 33);
    return { public: toB64(pub), private: toB64(fromB64(jwk.d)) };
  }

  // ---------- 以下要用浏览器接口 ----------

  // env 收集 status 要看的东西。feature：这台 Mac 声明了 push；relay：当前是经中继连的。
  function env(win, feature, relay) {
    const nav = win.navigator, ua = nav.userAgent || '';
    return {
      secure: !!win.isSecureContext, relay: !!relay, feature: !!feature,
      supported: 'serviceWorker' in nav && 'PushManager' in win && 'Notification' in win,
      // iPadOS 的 Safari 自称 Mac，靠触摸点数认出来。
      ios: /iPhone|iPad|iPod/.test(ua) || (nav.platform === 'MacIntel' && nav.maxTouchPoints > 1),
      standalone: nav.standalone === true || !!(win.matchMedia && win.matchMedia('(display-mode: standalone)').matches),
      permission: 'Notification' in win ? win.Notification.permission : 'default',
    };
  }

  // start 在页面加载时注册 Service Worker。直连（http://IP）不是安全上下文，浏览器不给注册。
  function start(win) {
    if (win.isSecureContext && 'serviceWorker' in win.navigator) win.navigator.serviceWorker.register('sw.js').catch(() => {});
  }

  // keys 取出这部手机的签名密钥，没有就生成一对存起来。所有配对的 Mac 共用这一对：
  // 一个网址只能有一份推送订阅，订阅绑定着签名公钥。
  async function keys(win) {
    const store = win.localStorage;
    let jwk = null;
    try { jwk = JSON.parse(store.getItem(KEYS) || 'null'); } catch (e) { jwk = null; }
    if (!jwk || !jwk.x || !jwk.y || !jwk.d) {
      const pair = await win.crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign']);
      const full = await win.crypto.subtle.exportKey('jwk', pair.privateKey);
      jwk = { kty: full.kty, crv: full.crv, x: full.x, y: full.y, d: full.d };
      store.setItem(KEYS, JSON.stringify(jwk));
    }
    return vapidKeys(jwk);
  }

  // params 给出 push.register 的参数。已有订阅就用它；没有时 create 为真并且用户已经允许通知才新订一份，
  // 否则返回 null。订阅绑定的签名公钥和现在的对不上（比如清过网站数据）时退掉重订。
  async function params(win, create) {
    await win.navigator.serviceWorker.register('sw.js');
    const reg = await win.navigator.serviceWorker.ready;
    const k = await keys(win);
    let sub = await reg.pushManager.getSubscription();
    const bound = sub && sub.options && sub.options.applicationServerKey;
    if (bound && toB64(new Uint8Array(bound)) !== k.public) {
      await sub.unsubscribe();
      sub = null;
    }
    if (!sub) {
      if (!create || win.Notification.permission !== 'granted') return null;
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: fromB64(k.public) });
    }
    const j = sub.toJSON();
    return { endpoint: j.endpoint, p256dh: j.keys.p256dh, auth: j.keys.auth, vapid_public: k.public, vapid_private: k.private };
  }

  async function unsubscribe(win) {
    const reg = await win.navigator.serviceWorker.getRegistration();
    const sub = reg && (await reg.pushManager.getSubscription());
    if (sub) await sub.unsubscribe();
  }

  root.HVPush = {
    notification: notification, parsePairLink: parsePairLink, openHash: openHash, parseOpen: parseOpen,
    status: status, enabled: enabled, setEnabled: setEnabled, vapidKeys: vapidKeys,
    env: env, start: start, params: params, unsubscribe: unsubscribe,
  };
})(typeof globalThis !== 'undefined' ? globalThis : this);
```
`remote/web/sw.js`：

```js
'use strict';
// Service Worker：页面没开着时接收推送、显示通知；点通知打开对应 Mac 的那个工作区。
// 通知的文字由 push.js 的 HVPush.notification 组装，这里只管和浏览器打交道。
importScripts('daemon_texts.js', 'i18n.js', 'push.js');

// 新版本装好就接管，不等旧页面全部关掉：这里没有缓存，换版本没有风险。
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

self.addEventListener('push', (e) => {
  let payload = null;
  try { payload = e.data ? e.data.json() : null; } catch (err) { payload = null; }
  const n = self.HVPush.notification(payload, self.HVI18n.t, self.HVI18n.td);
  e.waitUntil(self.registration.showNotification(n.title, n.options));
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const d = e.notification.data || {};
  e.waitUntil((async () => {
    const pages = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    if (pages.length) {
      // 页面已经开着：让它自己切到那台 Mac 的那个工作区。
      if (d.mac) pages[0].postMessage({ open: { mac: d.mac, wid: d.wid || '' } });
      return pages[0].focus();
    }
    return self.clients.openWindow(d.mac ? './' + self.HVPush.openHash(d) : './');
  })());
});
```
`remote/web/manifest.webmanifest` 整个换成：

```json
{
  "id": "./",
  "name": "Hivetty 远程控制台",
  "short_name": "Hivetty",
  "start_url": ".",
  "display": "standalone",
  "background_color": "#111418",
  "theme_color": "#111418",
  "icons": [
    { "src": "icon-192.png", "sizes": "192x192", "type": "image/png" },
    { "src": "icon-512.png", "sizes": "512x512", "type": "image/png" }
  ]
}
```

`remote/web/index.html`：

```diff
--- a/remote/web/index.html
+++ b/remote/web/index.html
@@ -8,6 +8,7 @@
 <title>Hivetty 远程控制台</title>
 <link rel="icon" href="data:,">
 <link rel="manifest" href="manifest.webmanifest">
+<link rel="apple-touch-icon" href="icon-180.png">
 <link rel="stylesheet" href="app.css">
 </head>
 <body>
@@ -18,6 +19,7 @@
 <script src="macs.js"></script>
 <script src="images.js"></script>
 <script src="folders.js"></script>
+<script src="push.js"></script>
 <script src="app.js"></script>
 </body>
 </html>
```

```bash
node --check remote/web/push.js && node --check remote/web/sw.js
node remote/testdata/push_check.js "$PWD/remote/web/push.js" | cut -c1-2
```

Expected: 输出 `OK`。

- [ ] **Step 5: `app.js`**

`remote/web/app.js`：

```diff
--- a/remote/web/app.js
+++ b/remote/web/app.js
@@ -60,6 +60,12 @@
     if (!code || !pk) return;
     // 立刻把配对码从地址栏拿掉，避免留在历史记录里。
     history.replaceState(null, '', location.pathname);
+    pendingPair = await pairWith(code, pk, room);
+  }
+
+  // pairWith 用配对码配对一台 Mac。经中继时返回还没完成的配对（{ code, name }），要在加密通道里换成 token；
+  // 直连时当场完成，返回 null，失败的原因写在 state.notice 里。
+  async function pairWith(code, pk, room) {
     const ua = navigator.userAgent;
     const name = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? t('Android 手机') : t('浏览器');
     if (room) {
@@ -68,8 +74,7 @@
       // 别的 Mac 的记录原样留着；同一个房间的公钥变了，登记时会把旧 token 作废，
       // 免得配对失败后把它发给链接里的那一方。
       macs.enroll(room, pk);
-      pendingPair = { code: code, name: name };
-      return;
+      return { code: code, name: name };
     }
     const res = await fetch('pair', {
       method: 'POST',
@@ -78,11 +83,24 @@
     });
     if (!res.ok) {
       state.notice = res.status === 429 ? t('尝试次数过多，请一分钟后再试。') : t('配对码无效或已过期，请在 Mac 上重新生成。');
-      return;
+      return null;
     }
     const body = await res.json();
     macs.enroll('', pk);
     macs.update({ token: body.token, device: body.device_id });
+    return null;
+  }
+
+  // pairFromLink 用粘贴进来的配对链接配对：主屏幕应用里扫不了码（扫码打开的是 Safari），靠它把 Mac 加进来。
+  function pairFromLink(text) {
+    const link = window.HVPush.parsePairLink(text, location.origin);
+    if (!link) { toast(t('这不是 Hivetty 的配对链接')); return; }
+    if (link.other) { toast(t('这条链接属于另一个中继，请用手机直接打开它')); return; }
+    state.notice = '';
+    pairWith(link.code, link.pk, link.room).then((pair) => {
+      if (state.notice) { toast(state.notice); state.notice = ''; return; }
+      reconnectFresh(pair);
+    }).catch(() => toast(t('配对失败，请检查网络后在 Mac 上重新生成二维码。')));
   }
 
   // switchMac 切到另一台已配对的 Mac：断开当前连接，清掉上一台的数据，回到列表页重新连。
@@ -100,9 +118,10 @@
     reconnectFresh();
   }
 
-  function reconnectFresh() {
+  // reconnectFresh 丢掉当前连接和上一台 Mac 的数据，回到列表页重新连。pair 是要在新连接里完成的配对（见 pairWith）。
+  function reconnectFresh(pair) {
     connGen++;
-    pendingPair = null;
+    pendingPair = pair || null;
     clearTimeout(retryTimer);
     retry = 0;
     for (const p of pending.values()) { clearTimeout(p.timer); p.reject({ code: 'offline', message: t('已切换到另一台 Mac') }); }
@@ -180,6 +199,7 @@
       // Mac 在握手里报上自己的名字，记下来用于标题和切换列表。
       if (m.server && typeof m.server.name === 'string' && m.server.name) macs.update({ name: m.server.name });
       refreshAll();
+      syncPush();
       return;
     }
     if (m.type === 'paired') {
@@ -286,6 +306,81 @@
     location.hash = '#/new';
   }
 
+  // ---------- 通知 ----------
+
+  // 推送只在经中继访问时可用（页面要是 HTTPS），订阅和签名密钥见 push.js。开关按网址存，所有 Mac 共用。
+  const canPush = () => state.features.indexOf('push') >= 0;
+  const pushOn = () => window.HVPush.enabled(window.localStorage);
+  const pushStatus = () => window.HVPush.status(window.HVPush.env(window, canPush(), !!(macs.current() || {}).room));
+
+  // reportVisible 告诉 Mac 这个页面是不是在前台：在前台时它不给这部手机推送。
+  function reportVisible() {
+    if (state.conn === 'online' && canPush()) rpc('client.visibility', { visible: !document.hidden }).catch(() => {});
+  }
+
+  // syncPush 在每次连上一台 Mac 后调用：通知开着就把订阅再注册一遍（幂等）。
+  // 后来配对的 Mac、浏览器换了订阅、Mac 上的订阅被删掉，都靠这一步补上。
+  function syncPush() {
+    reportVisible();
+    if (!pushOn() || pushStatus() !== 'ready') return;
+    window.HVPush.params(window, true).then((p) => (p ? rpc('push.register', p) : null)).catch(() => {});
+  }
+
+  // registerOthers 临时连一下列表里的其他 Mac，各注册一次订阅后断开。连不上的跳过：下次连上它时 syncPush 会补。
+  function registerOthers(params) {
+    const cur = macs.current();
+    const scheme = location.protocol === 'https:' ? 'wss://' : 'ws://';
+    for (const m of macs.all()) {
+      if (!m.room || !m.token || (cur && m.id === cur.id)) continue;
+      let conn = null;
+      const done = () => { clearTimeout(timer); if (conn) conn.close(); };
+      const timer = setTimeout(done, 10000);
+      conn = window.HVRelay.connect({
+        url: scheme + location.host + '/v1/client/' + encodeURIComponent(m.room),
+        pk: m.pk,
+        room: m.room,
+        onopen: () => conn.send({ type: 'hello', v: 1, token: m.token, features: [] }),
+        onmessage: (msg) => {
+          if (msg.type === 'ready' && Array.isArray(msg.features) && msg.features.indexOf('push') >= 0) {
+            conn.send({ id: 1, method: 'push.register', params: params });
+          } else if (msg.type === 'ready' || msg.type === 'error' || msg.id === 1) {
+            done();
+          }
+        },
+        onclose: () => clearTimeout(timer),
+        onunsupported: done,
+      });
+    }
+  }
+
+  // enablePush 由用户点开关触发：申请通知权限必须发生在点按里（iPhone 的要求），所以第一步不能放到别的回调之后。
+  function enablePush() {
+    window.Notification.requestPermission().then((perm) => {
+      if (perm !== 'granted') { render(); return null; }
+      return window.HVPush.params(window, true).then((p) => rpc('push.register', p).then(() => {
+        window.HVPush.setEnabled(window.localStorage, true);
+        registerOthers(p);
+        toast(t('通知已开启'));
+        render();
+      }));
+    }).catch((e) => { toast((e && e.message) || t('开启通知失败')); render(); });
+  }
+
+  // disablePush 退掉订阅并告诉当前这台 Mac；别的 Mac 下次推送时会被推送服务告知订阅已失效，自己删掉。
+  function disablePush() {
+    window.HVPush.setEnabled(window.localStorage, false);
+    rpc('push.unregister').catch(() => {});
+    window.HVPush.unsubscribe(window).catch(() => {}).then(render);
+  }
+
+  // openWorkspace 打开某台 Mac 的某个工作区：点通知时用。那台 Mac 不在列表里就不理会；wid 为空只切到那台 Mac。
+  function openWorkspace(o) {
+    if (!o || !macs.all().some((m) => m.id === o.mac)) return;
+    const cur = macs.current();
+    if (!cur || cur.id !== o.mac) { macs.select(o.mac); reconnectFresh(); }
+    location.hash = o.wid ? widHash(o.wid) : '#/';
+  }
+
   // ---------- 附图 ----------
 
   const NEW_TASK = '#new';
@@ -479,6 +574,7 @@
     if (hash === '#/new') return { name: 'new' };
     if (hash === '#/new/pick') return { name: 'pick' };
     if (hash === '#/new/browse') return { name: 'browse' };
+    if (hash === '#/settings') return { name: 'settings' };
     return { name: 'list' };
   }
 
@@ -493,15 +589,23 @@
 
   document.addEventListener('visibilitychange', () => {
     if (!document.hidden && (state.conn === 'offline' || state.conn === 'away')) { clearTimeout(retryTimer); retry = 0; connect(); }
+    reportVisible();
   });
 
+  // 页面已经开着时点了通知：Service Worker 发消息过来，切到那个工作区。
+  if ('serviceWorker' in navigator) {
+    navigator.serviceWorker.addEventListener('message', (e) => { if (e.data && e.data.open) openWorkspace(e.data.open); });
+  }
+
   // daemon 只在状态变化时发事件。agent 持续输出时状态一直是「进行中」，没有事件，
   // 屏幕文字和靠输出推断的状态都要靠页面自己定时拉取：详情页每 3 秒，列表页每 6 秒；页面不可见时不拉。
   setInterval(() => {
     if (document.hidden || state.conn !== 'online') return;
     pollTick++;
     if (state.route.name === 'detail') loadDetail();
-    else if (state.route.name === 'list' && pollTick % 2 === 0) refreshList();
+    else if (state.route.name === 'list') { if (pollTick % 2 === 0) refreshList(); }
+    // 别的页面不拉数据：隔 6 秒报一次在前台，免得 Mac 以为页面被挂起了而开始推送。
+    else if (pollTick % 2 === 0) reportVisible();
   }, 3000);
 
   // ---------- 视图 ----------
@@ -554,6 +658,7 @@
     return page(macTitle(), null, h('main', null,
       state.notice ? h('p', { class: 'warn' }, state.notice) : null,
       state.conn === 'unpaired' ? h('p', { class: 'empty' }, t('请在 Mac 上打开 Hivetty → 设置 → 远程访问 → 添加设备，然后用这部手机扫码。')) : null,
+      state.conn === 'unpaired' ? pairBox() : null,
       // 这台配不上了、但还配对着别的 Mac：可以把它从列表里拿掉，上面的下拉框可以切到别的。
       state.conn === 'unpaired' && cur && others
         ? h('p', null, h('button', { onclick: forgetMac }, t('从列表里移除「{name}」').replace('{name}', macs.label(cur)))) : null));
@@ -578,8 +683,40 @@
       }
     }
     if (!state.list.length) body.push(h('p', { class: 'empty' }, state.conn === 'online' ? t('还没有工作区，点右上角新建任务。') : t('正在连接…')));
-    return page(macTitle(), null, h('main', null, body), null,
-      h('button', { class: 'primary', onclick: () => { location.hash = '#/new'; } }, t('新建任务')));
+    return page(macTitle(), null, h('main', null, body), null, [
+      h('a', { class: 'icon', href: '#/settings', 'aria-label': t('设置') }, '⚙'),
+      h('button', { class: 'primary', onclick: () => { location.hash = '#/new'; } }, t('新建任务'))]);
+  }
+
+  // pairBox 是「粘贴配对链接」的输入框：未配对页和设置页都有。
+  function pairBox() {
+    const input = h('textarea', { rows: '2', placeholder: t('粘贴配对链接'), 'aria-label': t('粘贴配对链接'), autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false' });
+    return h('div', { class: 'pairbox' },
+      h('p', { class: 'meta' }, t('在 Mac 的「添加设备」里复制链接，粘贴到这里。')),
+      input,
+      h('button', { onclick: () => pairFromLink(input.value) }, t('配对')));
+  }
+
+  const PUSH_HINT = {
+    insecure: t('经中继访问时才能开启通知'),
+    unsupported: t('这个浏览器或 Mac 上的 Hivetty 不支持通知'),
+    'ios-install': t('先把这个页面添加到主屏幕：点分享按钮 → 添加到主屏幕，然后从主屏幕打开'),
+    denied: t('通知被关掉了，到系统设置里允许 Hivetty 的通知'),
+  };
+
+  function viewSettings() {
+    const st = pushStatus(), on = st === 'ready' && pushOn();
+    const body = [h('h2', { class: 'group' }, t('通知'))];
+    if (st !== 'ready') {
+      body.push(h('p', { class: 'meta' }, PUSH_HINT[st]));
+    } else {
+      body.push(h('label', { class: 'check' },
+        h('input', { type: 'checkbox', checked: on, onchange: (e) => { if (e.target.checked) enablePush(); else disablePush(); } }),
+        t('agent 等你确认或做完时通知这部手机')));
+      if (on) body.push(h('button', { onclick: () => act(rpc('push.test'), t('已发送，几秒内应收到通知')) }, t('发送测试通知')));
+    }
+    body.push(h('h2', { class: 'group' }, t('添加 Mac')), pairBox());
+    return page(t('设置'), '#/', h('main', null, body));
   }
 
   function detailBody() {
@@ -797,6 +934,7 @@
     else if (state.route.name === 'new') view = viewNew();
     else if (state.route.name === 'pick') view = viewPick();
     else if (state.route.name === 'browse') view = viewBrowse();
+    else if (state.route.name === 'settings') view = viewSettings();
     else view = viewList();
     // 事件或定时刷新会重绘当前页面：同一页面内保留滚动位置。
     const key = state.conn === 'online' ? location.hash || '#/' : state.conn;
@@ -808,7 +946,17 @@
     if (next && top) next.scrollTop = top;
   }
 
+  window.HVPush.start(window);
+
+  // takeOpen 处理点通知打开的地址（#open=<Mac>:<工作区>）：读完立刻从地址栏拿掉，切到那台 Mac，把地址换成那个工作区的。
+  function takeOpen() {
+    const open = window.HVPush.parseOpen(location.hash);
+    if (!open) return;
+    const known = macs.select(open.mac);
+    history.replaceState(null, '', location.pathname + (known && open.wid ? widHash(open.wid) : ''));
+  }
+
   pairIfNeeded()
     .catch(() => { state.notice = t('配对失败，请检查网络后在 Mac 上重新生成二维码。'); })
-    .then(() => { state.route = parseRoute(); connect(); });
+    .then(() => { takeOpen(); state.route = parseRoute(); connect(); });
 })();
```

- [ ] **Step 6: 样式与英文**

`remote/web/app.css`：

```diff
--- a/remote/web/app.css
+++ b/remote/web/app.css
@@ -97,4 +97,7 @@ button.card { width: 100%; text-align: left; font: inherit; color: inherit; }
 .crumb { padding: 4px 6px; border: 0; background: none; color: var(--accent); }
 .crumbs .sep { color: var(--muted); }
 main.loading { opacity: .5; pointer-events: none; }
+/* 设置页：通知开关、粘贴配对链接 */
+.icon { flex: none; padding: 0 4px; font-size: 20px; line-height: 1; color: var(--muted); text-decoration: none; }
+.pairbox textarea { margin: 6px 0 8px; font-size: 13px; overflow-wrap: anywhere; }
 [hidden] { display: none !important; }
```
`remote/web/i18n.js`：

```diff
--- a/remote/web/i18n.js
+++ b/remote/web/i18n.js
@@ -108,6 +108,24 @@
     "只显示了前 500 个文件夹": "Showing the first 500 folders",
     "选择": "Choose",
     "选择「{name}」": "Choose “{name}”",
+    "这不是 Hivetty 的配对链接": "This is not a Hivetty pairing link",
+    "这条链接属于另一个中继，请用手机直接打开它": "This link belongs to another relay. Open it directly on the phone.",
+    "通知已开启": "Notifications are on",
+    "开启通知失败": "Could not turn on notifications",
+    "设置": "Settings",
+    "粘贴配对链接": "Paste a pairing link",
+    "在 Mac 的「添加设备」里复制链接，粘贴到这里。": "Copy the link from “Add device” on the Mac and paste it here.",
+    "配对": "Pair",
+    "经中继访问时才能开启通知": "Notifications only work when you connect through a relay",
+    "这个浏览器或 Mac 上的 Hivetty 不支持通知": "This browser, or Hivetty on the Mac, does not support notifications",
+    "先把这个页面添加到主屏幕：点分享按钮 → 添加到主屏幕，然后从主屏幕打开": "Add this page to the Home Screen first: tap Share → Add to Home Screen, then open it from there",
+    "通知被关掉了，到系统设置里允许 Hivetty 的通知": "Notifications are turned off. Allow them for Hivetty in the system settings.",
+    "通知": "Notifications",
+    "agent 等你确认或做完时通知这部手机": "Notify this phone when an agent needs you or finishes",
+    "已发送，几秒内应收到通知": "Sent. The notification should arrive within a few seconds.",
+    "发送测试通知": "Send a test notification",
+    "添加 Mac": "Add a Mac",
+    "Hivetty 有新动态": "Hivetty has an update",
     "任务描述": "Task description",
     "配对失败，请检查网络后在 Mac 上重新生成二维码。": "Pairing failed. Check the network, then create a new QR code on the Mac.",
   };
```

- [ ] **Step 7: 运行**

```bash
node --check remote/web/app.js
"$(go env GOROOT)/bin/gofmt" -l remote   # 应无输出
go test -count=1 ./remote/
```

Expected: 全部 PASS，包括 `TestWebPushHelpers`（页面生成的签名密钥 daemon 认）、`TestWebConsoleStringsAllHaveEnglish`、`TestWebAppNeverInjectsHTML`，以及一键部署中继的资源清单测试（新文件会随部署上传）。

- [ ] **Step 8: 不提交。**

---

### Task 7: 本机端到端、文档与整体验证

**Files:**
- Modify: `docs/superpowers/specs/2026-11-30-remote-console-design.md`（§9）、`README.md`（「远程访问」一节）、`CHANGELOG.md`

- [ ] **Step 1: 本机端到端（先征得用户同意：会开 Chrome 页面、弹系统通知）**

由主会话做。不需要手机：桌面 Chrome 把 `localhost` 当作安全上下文，订阅走 Google 的推送服务。测试 daemon 的 HOME 一定是临时目录（用真实 HOME 会改写正在运行的 Hivetty 共用的 hooks 目录）。

```bash
mkdir -p /tmp/hv-push
go build -o /tmp/hv-push/hivettyd ./cmd/hivettyd
(cd relay && npx wrangler dev --port 8787 > /tmp/hv-push/relay.log 2>&1 & echo $! > /tmp/hv-push/relay.pid)
HV_HOME=$(mktemp -d /tmp/hv-push-home.XXXX); echo "$HV_HOME" > /tmp/hv-push/home
mkdir -p "$HV_HOME/Projects/app"
git -C "$HV_HOME/Projects/app" init -b main
git -C "$HV_HOME/Projects/app" -c user.email=t@example.com -c user.name=t commit --allow-empty -m init
env -i HOME="$HV_HOME" USER="$USER" PATH="$PATH" /tmp/hv-push/hivettyd -port 18282 -repo "$HV_HOME/Projects/app" -no-restore > /tmp/hv-push/daemon.log 2>&1 &
echo $! > /tmp/hv-push/pid
sleep 3
curl -s -X PUT 127.0.0.1:18282/api/v1/remote -d '{"enabled":true,"bind_addr":"127.0.0.1","port":18292,"relay_url":"http://127.0.0.1:8787"}'
curl -s -X POST 127.0.0.1:18282/api/v1/remote/pairing -d '{"via":"relay"}'
```

用 chrome-devtools 在后台新开页面（`background: true`）打开最后一条命令返回的 `url`（`http://127.0.0.1:8787/#pair=…&room=…`）。逐项确认：

1. 配对成功，列表页标题栏有「⚙」。进入设置页：「通知」区块是一个开关（不是提示文字）。
2. 打开开关 → Chrome 弹出通知权限询问，请用户点「允许」（自动化点不到浏览器自己的弹窗）→ 提示「通知已开启」，出现「发送测试通知」。
3. `curl -s 127.0.0.1:18282/api/v1/remote` 里这台设备 `"push": true`。**不要** `cat` 配置文件（里面有签名私钥）。
4. 点「发送测试通知」→ 几秒内 Mac 上弹出 Chrome 的通知，标题「Hivetty」，正文「这是一条测试通知」。
5. 在页面上新建一个任务（或沿用已有的工作区），回到列表页并停留在这个标签页；记下 `curl -s 127.0.0.1:18282/api/v1/workspaces` 第一项的 `id`，然后：

   ```bash
   curl -s -X POST 127.0.0.1:18282/api/v1/workspaces/<id>/notify -d '{"title":"构建","body":"在前台，不该推"}'
   ```

   页面在前台：约 5 秒内**没有**通知。
6. 切到别的标签页（页面转到后台），再发一条正文不同的 → 约 2 秒后弹出通知，标题是「工作区名 · agent」，正文是刚发的那句。连发两条（间隔不到 1 秒）只弹一条，内容是后一条。
7. 关掉控制台页面，再发一条 → 弹出通知；点通知 → Chrome 打开控制台并直接进到那个工作区的详情页，地址栏里没有 `#open=`。
8. 设置页关掉开关 → `curl -s 127.0.0.1:18282/api/v1/remote` 里 `"push": false`；再发通知不再弹。
9. 浏览器控制台没有报错（尤其是 CSP 和 Service Worker 注册）。

两种可能的环境问题，遇到时如实汇报，不要为它改代码：

- **daemon 连不上 `fcm.googleapis.com`**（`/tmp/hv-push/daemon.log` 里有「推送通知失败」，或「发送测试通知」提示连不上推送服务）：测试 daemon 用 `env -i` 启动，没有代理设置。停掉它，在 `env -i` 后面加上 `HTTPS_PROXY=<本机代理地址>` 重新启动再试。
- **推送服务拒绝签名**（提示「推送服务返回 HTTP 400/403」）：这里 VAPID 的 `sub` 是 `http://127.0.0.1:8787`，个别推送服务可能不接受非 `https` 的 `sub`。真实的中继地址一定是 `https`，记下状态码和现象交给用户判断。

收尾：确认两个 PID 的命令行后再停，然后删掉临时目录：

```bash
ps -o command= -p "$(cat /tmp/hv-push/pid)"         # 应是 /tmp/hv-push/hivettyd -port 18282 …
kill "$(cat /tmp/hv-push/pid)"
ps -o command= -p "$(cat /tmp/hv-push/relay.pid)"   # 应是 wrangler dev --port 8787（npm exec / node）
kill "$(cat /tmp/hv-push/relay.pid)"
rm -rf "$(cat /tmp/hv-push/home)" /tmp/hv-push
```

- [ ] **Step 2: iPhone 实测（需要用户的手机和部署了新页面的中继，由用户决定什么时候做）**

列给用户的检查项，不由执行者做：

1. Safari 里打开中继地址，设置页提示「先把这个页面添加到主屏幕…」。
2. 添加到主屏幕后从主屏幕打开：原来的配对还在不在？不在的话，在 Mac 的「添加设备（中继）」里复制链接，粘贴到「粘贴配对链接」里配对。
3. 设置页打开通知开关 → 系统询问 → 允许 → 「发送测试通知」能收到。
4. 锁屏时让 agent 等确认或做完 → 收到通知；点通知进到对应工作区。
5. 控制台开在前台时不推。
6. Mac 的「设置 → 远程访问」里这部手机旁边有「通知」标签。

- [ ] **Step 3: 文档**

`docs/superpowers/specs/2026-11-30-remote-console-design.md` §9 里的

```markdown
- 有了 HTTPS 之后的 Web Push 通知。
```

换成：

```markdown
- Web Push 通知：已实现，见 [手机推送通知](2026-12-05-phone-push-design.md)。
```

`README.md`「不在同一个网络时：中继」一节末尾（「手机和 Mac 之间是端到端加密的……」那一段之后）加：

```markdown
### 手机通知

经中继访问时，可以让手机在 Agent 等你确认或做完时收到系统通知，不用一直开着页面。在手机页面右上角的「⚙」里打开「通知」。

- **iPhone 要先把页面添加到主屏幕**（分享按钮 →「添加到主屏幕」），再从主屏幕打开，才能开启通知。主屏幕上的应用如果没有带上原来的配对，在 Mac 的「添加设备（中继）」里复制链接，粘贴到手机设置页的「粘贴配对链接」里。
- 通知由 Mac 直接发给 Apple / Google 的推送服务，内容是加密的，中继不经手。Mac 睡眠或离线时不会有通知。
- 锁屏上会显示工作区名和 Agent 回复的第一行。
- 手机正开着控制台时不推。子 Agent 做完、Claude 做完后闲置一分钟的提醒也不推。
- 直连（同一 Wi-Fi 或 Tailscale）时没有通知：浏览器只在 HTTPS 页面上提供推送。
- Android 的推送走 Google 的服务，在中国大陆收不到；iPhone 不受影响。
```

`CHANGELOG.md` 的 `## [Unreleased]` → `### Added` 里（「选目录」那一条之前）加：

```markdown
- **手机推送通知**：经中继访问时，在手机页面右上角「⚙」里打开「通知」，Agent 等你确认或做完时手机会收到系统通知，点通知直接进到那个工作区；手机正开着控制台时不推，子 Agent 做完和闲置提醒也不推。同一个工作区短时间内的几条通知合并成一条。通知由 Mac 直接发给 Apple / Google 的推送服务并且端到端加密，中继不经手；Mac 睡眠或离线时没有通知。iPhone 需要先把页面「添加到主屏幕」并从主屏幕打开（iOS 16.4 及以上）；主屏幕应用里可以用新增的「粘贴配对链接」配对。同一部手机配对了几台 Mac 时，开一次通知对每台都生效。「设置 → 远程访问」的设备列表里，开了通知的设备会标「通知」。直连（同一 Wi-Fi 或 Tailscale）时没有通知；Android 手机的推送走 Google 的服务，在中国大陆收不到。自己手动部署中继的需要重新部署一次。
```

- [ ] **Step 4: 整体验证**

```bash
"$(go env GOROOT)/bin/gofmt" -l .        # 应无输出
go vet ./...
go tool mygo vet .
go test -count=1 ./...
go test -race -count=1 ./remote
git status --short                       # 只应有两份计划列出的文件
```

Expected: 全部通过。失败时贴出关键输出，修好再跑。

- [ ] **Step 5: 不提交**，把改动清单、与计划的偏离、每条验证命令的结果、Step 1 每一项的结果交给用户，由用户决定提交与合入。
