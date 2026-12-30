package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseClaudeAndCodexHookPayloads(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	ev := ParseClaudeHookPayload("UserPromptSubmit", []byte(`{"hook_event_name":"UserPromptSubmit"}`))
	if ev.State != AgentStateWorking || ev.Detail != "思考中" || ev.Agent != "claude" || !ev.ClearRead || !ev.ClearNotify {
		t.Fatalf("UserPromptSubmit 解析异常: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"PreToolUse","tool_name":"Bash"}`))
	if ev.State != AgentStateWorking || ev.Detail != "Running Bash" || !ev.ClearRead {
		t.Fatalf("PreToolUse 解析异常: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"PermissionRequest","tool_name":"Write"}`))
	if ev.State != AgentStateBlocked || !ev.Notify || !strings.Contains(ev.Body, "Write") {
		t.Fatalf("PermissionRequest 解析异常: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Notification","notification_type":"permission_prompt","title":"Claude Code","message":"Approve Bash command?"}`))
	if ev.State != AgentStateBlocked || !ev.Notify || ev.Title != "Claude Code" || ev.Body != "Approve Bash command?" {
		t.Fatalf("Notification permission_prompt 解析异常: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"SessionStart","session_id":"sess-claude-001"}`))
	if ev.State != AgentStateIdle || ev.SessionID != "sess-claude-001" {
		t.Fatalf("SessionStart 解析异常: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Notification","notification_type":"idle_prompt","message":"Idle"}`))
	if ev.State != AgentStateIdle {
		t.Fatalf("Notification idle_prompt 应保持 idle: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"SessionEnd"}`))
	if ev.State != AgentStateIdle {
		t.Fatalf("SessionEnd 应保持 idle: %+v", ev)
	}

	ev = ParseClaudeHookPayload("", []byte(`{"hook_event_name":"Stop","session_id":"sess-claude-001","last_assistant_message":"已修复测试并验证通过。\n补充说明"}`))
	if ev.State != AgentStateDone || ev.Detail != "Task completed" || ev.SessionID != "sess-claude-001" || !ev.Notify || ev.Body != "已修复测试并验证通过。" {
		t.Fatalf("Stop 解析异常: %+v", ev)
	}

	ev = ParseCodexHookPayload(`{"type":"agent-turn-complete","thread-id":"thread-codex-99","last-assistant-message":"Done building feature\nsecond line"}`, nil)
	if ev.State != AgentStateDone || ev.Agent != "codex" || ev.SessionID != "thread-codex-99" || !ev.Notify || ev.Body != "Done building feature" {
		t.Fatalf("Codex agent-turn-complete 解析异常: %+v", ev)
	}

	ev = ParseCodexHookPayload(`{"type":"approval-requested","message":"Need approval to run rm"}`, nil)
	if ev.State != AgentStateBlocked || ev.Agent != "codex" || !ev.Notify || ev.Body != "Need approval to run rm" {
		t.Fatalf("Codex approval-requested 解析异常: %+v", ev)
	}
}

func TestParseProcessSnapshotAndDetectActiveProcess(t *testing.T) {
	raw := strings.Join([]string{
		"  100     1 Ss   -zsh",
		"  101   100 S    node /usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js --resume",
		"  102   101 S+   /usr/local/bin/python3 -m pytest tests/test_app.py",
		"  200     1 Ss   -zsh",
		"  201   200 S+   go test -v ./...",
		"  202   200 S    ps -eo pid=,ppid=,stat=,args=",
	}, "\n")

	snap := parseProcessSnapshot(raw)
	ag, cmd := detectActiveProcess([]int{100}, snap)
	if ag != "claude" || cmd != "python3 pytest" {
		t.Fatalf("期望 detectedAgent=claude activeCmd='python3 pytest'，实际 ag=%q cmd=%q", ag, cmd)
	}

	ag2, cmd2 := detectActiveProcess([]int{200}, snap)
	if ag2 != "" || cmd2 != "go test" {
		t.Fatalf("期望普通命令 ag='' cmd='go test'，实际 ag=%q cmd=%q", ag2, cmd2)
	}

	// 纯空闲 shell（仅有 Ss+ zsh 与后台 ps/gitstatusd）不应误判 activeCmd
	idleRaw := strings.Join([]string{
		"  300     1 Ss+  -zsh",
		"  301   300 S    /Users/test/.cache/gitstatusd-darwin-arm64",
		"  302   300 R+   ps -eo pid=,ppid=,stat=,args=",
	}, "\n")
	snapIdle := parseProcessSnapshot(idleRaw)
	ag3, cmd3 := detectActiveProcess([]int{300}, snapIdle)
	if ag3 != "" || cmd3 != "" {
		t.Fatalf("空闲 shell 不应误判进程状态，实际 ag=%q cmd=%q", ag3, cmd3)
	}
}

func TestInstallAndUninstallClaudeHooksIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	initial := `{
  "theme": "dark",
  "permissions": {"allow": ["Read"]},
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "/usr/local/bin/my-audit"}]}
    ]
  }
}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	bin := "/tmp/My Tools/hivettyctl"
	changed, err := InstallClaudeHooks(path, bin)
	if err != nil || !changed {
		t.Fatalf("首次安装失败: changed=%v err=%v", changed, err)
	}

	// 第二次安装应幂等且不重复追加
	changed2, err := InstallClaudeHooks(path, bin)
	if err != nil || changed2 {
		t.Fatalf("重复安装应为 no-op: changed=%v err=%v", changed2, err)
	}

	installed, events, err := ClaudeHooksStatus(path)
	if err != nil || !installed || len(events) != len(claudeHookEvents) {
		t.Fatalf("Hook 状态异常: installed=%v events=%v err=%v", installed, events, err)
	}

	// 原有用户配置与自定义 hook 必须无损保留
	raw, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" || !strings.Contains(string(raw), "/usr/local/bin/my-audit") {
		t.Fatalf("用户原有配置或自定义 hook 丢失: %s", string(raw))
	}

	// 卸载只删 hivetty hook，保留用户设置与自定义 PreToolUse
	unch, err := UninstallClaudeHooks(path)
	if err != nil || !unch {
		t.Fatalf("卸载失败: changed=%v err=%v", unch, err)
	}
	installedAfter, _, err := ClaudeHooksStatus(path)
	if err != nil || installedAfter {
		t.Fatalf("卸载后仍检测到 hivetty hook: installed=%v err=%v", installedAfter, err)
	}
	rawAfter, _ := os.ReadFile(path)
	if !strings.Contains(string(rawAfter), "/usr/local/bin/my-audit") || !strings.Contains(string(rawAfter), `"dark"`) {
		t.Fatalf("卸载破坏了用户原有配置: %s", string(rawAfter))
	}
}

func TestInstallAndUninstallCodexHooksRespectCustom(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	custom := "model = \"gpt-5\"\nnotify = [\"/usr/local/bin/custom-notify\"]\n\n[projects.\"/tmp/a\"]\ntrust_level = \"trusted\"\n"
	if err := os.WriteFile(path, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}

	// 不传 force 时拒绝覆盖用户自定义 notify
	if _, err := InstallCodexHooks(path, "/tmp/hivettyctl", false); err == nil {
		t.Fatal("已有用户自定义 notify 时不应无 force 覆盖")
	}

	// 空白配置或干净文件应自动插入到第一个 [table] 之前，并支持幂等与安全卸载
	cleanPath := filepath.Join(dir, "clean.toml")
	if err := os.WriteFile(cleanPath, []byte("model = \"gpt-5\"\n\n[tui]\nnotifications = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch, err := InstallCodexHooks(cleanPath, "/tmp/hivettyctl", false)
	if err != nil || !ch {
		t.Fatalf("安装 Codex hook 失败: ch=%v err=%v", ch, err)
	}
	ch2, err := InstallCodexHooks(cleanPath, "/tmp/hivettyctl", false)
	if err != nil || ch2 {
		t.Fatalf("重复安装 Codex hook 应幂等: ch=%v err=%v", ch2, err)
	}
	inst, customOther, err := CodexHooksStatus(cleanPath)
	if err != nil || !inst || customOther {
		t.Fatalf("Codex status 异常: inst=%v customOther=%v err=%v", inst, customOther, err)
	}
	raw, _ := os.ReadFile(cleanPath)
	idxNotify := strings.Index(string(raw), "notify =")
	idxTui := strings.Index(string(raw), "[tui]")
	if idxNotify < 0 || idxTui < 0 || idxNotify > idxTui {
		t.Fatalf("Codex notify 必须位于第一个 [table] 之前:\n%s", string(raw))
	}

	if uch, err := UninstallCodexHooks(cleanPath); err != nil || !uch {
		t.Fatalf("卸载 Codex hook 失败: ch=%v err=%v", uch, err)
	}
	rawAfter, _ := os.ReadFile(cleanPath)
	if strings.Contains(string(rawAfter), "notify =") || !strings.Contains(string(rawAfter), "[tui]") {
		t.Fatalf("卸载 Codex hook 后内容异常:\n%s", string(rawAfter))
	}
}

func TestAppBundleCaseInsensitiveHookInstallAndUninstall(t *testing.T) {
	dir := t.TempDir()
	claudePath := filepath.Join(dir, "settings.json")
	codexPath := filepath.Join(dir, "config.toml")
	appBin := "/Applications/Hivetty.app/Contents/MacOS/Hivetty"

	ch, err := InstallClaudeHooks(claudePath, appBin)
	if err != nil || !ch {
		t.Fatalf("App bundle 安装 Claude hook 失败: ch=%v err=%v", ch, err)
	}
	inst, _, err := ClaudeHooksStatus(claudePath)
	if err != nil || !inst {
		t.Fatalf("App bundle 应被识别为已安装 Claude hook: inst=%v err=%v", inst, err)
	}
	if uch, err := UninstallClaudeHooks(claudePath); err != nil || !uch {
		t.Fatalf("App bundle 卸载 Claude hook 失败: ch=%v err=%v", uch, err)
	}

	chX, err := InstallCodexHooks(codexPath, appBin, false)
	if err != nil || !chX {
		t.Fatalf("App bundle 安装 Codex hook 失败: ch=%v err=%v", chX, err)
	}
	instX, customOther, err := CodexHooksStatus(codexPath)
	if err != nil || !instX || customOther {
		t.Fatalf("App bundle 应被识别为已安装 Codex hook: inst=%v other=%v err=%v", instX, customOther, err)
	}
	if uchX, err := UninstallCodexHooks(codexPath); err != nil || !uchX {
		t.Fatalf("App bundle 卸载 Codex hook 失败: ch=%v err=%v", uchX, err)
	}
}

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
