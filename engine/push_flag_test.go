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
