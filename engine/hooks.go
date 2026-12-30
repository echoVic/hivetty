package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// HookEvent 表示来自 Claude Code / Codex 或自定义脚本上报的状态与通知事件。
type HookEvent struct {
	WorkspaceID string  `json:"workspace_id,omitempty"`
	TerminalID  string  `json:"terminal_id,omitempty"`
	Epoch       int     `json:"epoch,omitempty"`
	State       string  `json:"state,omitempty"`
	Detail      string  `json:"detail,omitempty"`
	Agent       string  `json:"agent,omitempty"`
	SessionID   string  `json:"session_id,omitempty"`
	Notify      bool    `json:"notify,omitempty"`
	Title       string  `json:"title,omitempty"`
	Body        string  `json:"body,omitempty"`
	ClearRead   bool    `json:"clear_read,omitempty"`
	ClearNotify bool    `json:"clear_notify,omitempty"`
	StatusText  *string `json:"status_text,omitempty"`
	// FullMessage 是 agent 回合结束时最后一条回复的全文（上限 32 KB），供远程控制台展示。
	FullMessage string `json:"full_message,omitempty"`
	// TurnEnd 表示 agent 答完了一轮，正在等下一句话，FullMessage 就是这一轮的回复。
	// 和 State 是 done 不同：子 agent 做完时状态也是 done，但这一轮还没完。
	TurnEnd bool `json:"turn_end,omitempty"`
	// PermissionTool / PermissionInput 描述一次等待用户确认的权限请求。
	PermissionTool  string `json:"permission_tool,omitempty"`
	PermissionInput string `json:"permission_input,omitempty"`
	// NoPush 表示这条通知只在 Mac 上显示，不推到手机（子 agent 做完、做完后闲置的提醒）。
	NoPush bool `json:"no_push,omitempty"`
	// PermissionMode 是 Claude Code 当前的权限模式（hook 输入里的 permission_mode），
	// 接回对话时据此恢复原来的模式（见 claudePermissionArgs）。空表示这次事件没带。
	PermissionMode string `json:"permission_mode,omitempty"`
}

var claudeHookEvents = []string{
	"SessionStart",
	"UserPromptSubmit",
	"PreToolUse",
	"PermissionRequest",
	"Notification",
	"Stop",
	"SessionEnd",
}

func quoteShellArg(p string) string {
	if p == "" {
		return `""`
	}
	if strings.ContainsAny(p, " \t\n\"'\\$") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(p) + `"`
	}
	return p
}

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

func truncateOneLine(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return shortenCmdLabel(s, maxRunes)
}

// ParseClaudeHookPayload 解析 Claude Code hook 标准输入 JSON 并映射为 HookEvent。
func ParseClaudeHookPayload(eventArg string, stdin []byte) HookEvent {
	var payload struct {
		HookEventName        string          `json:"hook_event_name"`
		ToolName             string          `json:"tool_name"`
		ToolInput            json.RawMessage `json:"tool_input"`
		NotificationType     string          `json:"notification_type"`
		Message              string          `json:"message"`
		Title                string          `json:"title"`
		LastAssistantMessage string          `json:"last_assistant_message"`
		SessionID            string          `json:"session_id"`
		PermissionMode       string          `json:"permission_mode"`
	}
	if trimmed := bytes.TrimSpace(stdin); len(trimmed) > 0 {
		_ = json.Unmarshal(trimmed, &payload)
	}
	evName := strings.TrimSpace(payload.HookEventName)
	if evName == "" {
		evName = strings.TrimSpace(eventArg)
	}
	tool := strings.TrimSpace(payload.ToolName)

	ev := HookEvent{
		Agent:          "claude",
		SessionID:      strings.TrimSpace(payload.SessionID),
		PermissionMode: strings.TrimSpace(payload.PermissionMode),
	}
	switch evName {
	case "SessionStart":
		ev.State = AgentStateIdle
		ev.Detail = ""
	case "UserPromptSubmit":
		ev.State = AgentStateWorking
		ev.Detail = "思考中"
		ev.ClearRead = true
		ev.ClearNotify = true
	case "PreToolUse":
		ev.State = AgentStateWorking
		if tool != "" {
			ev.Detail = "Running " + tool
		} else {
			ev.Detail = "执行工具中"
		}
		ev.ClearRead = true
	case "PostToolUse":
		ev.State = AgentStateWorking
		ev.Detail = "处理结果中"
	case "PermissionRequest":
		ev.State = AgentStateBlocked
		if tool != "" {
			ev.Detail = "等待权限确认: " + tool
			ev.Body = "等待权限确认: " + tool
		} else {
			ev.Detail = "等待权限确认"
			ev.Body = "Claude is waiting for your input"
		}
		ev.Notify = true
		ev.Title = "Claude"
		ev.PermissionTool = tool
		ev.PermissionInput = summarizePermissionInput(payload.ToolInput)
	case "Notification":
		nt := strings.ToLower(strings.TrimSpace(payload.NotificationType))
		switch nt {
		case "permission_prompt", "elicitation_dialog":
			ev.State = AgentStateBlocked
			ev.Detail = "等待输入确认"
		case "idle_prompt":
			ev.State = AgentStateIdle
			ev.Detail = "等待输入"
			ev.NoPush = true
		}
		ev.Notify = true
		ev.Title = strings.TrimSpace(payload.Title)
		if ev.Title == "" {
			ev.Title = "Claude"
		}
		ev.Body = truncateOneLine(payload.Message, 80)
		if ev.Body == "" {
			ev.Body = "Claude is waiting for your input"
		}
	case "Stop", "SubagentStop":
		ev.State = AgentStateDone
		ev.Detail = "Task completed"
		ev.Notify = true
		ev.Title = "Claude"
		ev.Body = truncateOneLine(payload.LastAssistantMessage, 80)
		if ev.Body == "" {
			ev.Body = "Task completed"
		}
		if evName == "Stop" {
			ev.TurnEnd = true
			ev.FullMessage = capBytes(payload.LastAssistantMessage, maxHookFullMessage)
		} else {
			ev.NoPush = true
		}
	case "SessionEnd":
		ev.State = AgentStateIdle
		ev.Detail = ""
		ev.Agent = ""
		ev.ClearNotify = true
	default:
		ev.State = AgentStateIdle
	}
	return ev
}

// isCodexTitleTurn 认出 Codex 给新会话取标题的那一轮。它另起一个线程，答完也会触发 notify，
// 不忽略的话，最后一条回复和会话 ID 都会被它换掉，还会多弹一条通知。
func isCodexTitleTurn(input []string, reply string) bool {
	if len(input) == 0 || !strings.Contains(strings.ToLower(input[0]), "task title") {
		return false
	}
	var obj map[string]any
	if json.Unmarshal([]byte(reply), &obj) != nil || len(obj) != 1 {
		return false
	}
	_, ok := obj["title"].(string)
	return ok
}

// codexThreadID 是能拿来找会话文件的会话 ID。它是外面给的，不能当成通配符或路径用。
var codexThreadID = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// maxCodexSessionHead 是会话文件的第一行最多读多少，平常有 20 到 30 KB。
const maxCodexSessionHead = 1 << 20

// codexSubAgent 返回 Codex 会话文件的第一行里 source.subagent 写了什么：主会话没有这一项；Codex 派出去的
// 子 agent 是带 thread_spawn 的对象，/review 是 "review"。找不到文件或看不懂时也是 nil。
// 不能靠这一轮的内容分辨：子 agent 收到的话里可能有主会话的全部消息，也可能什么都没有。
func codexSubAgent(thread string) any {
	if !codexThreadID.MatchString(thread) {
		return nil
	}
	// Codex 启动 notify 时会带上自己的环境变量，设了 CODEX_HOME 就一定看得到。
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = filepath.Dir(DefaultCodexConfigPath())
	}
	sessions := os.DirFS(filepath.Join(home, "sessions")) // 路径里的特殊字符不会当成通配符
	files, err := fs.Glob(sessions, "*/*/*/rollout-*-"+thread+".jsonl")
	if err != nil || len(files) == 0 {
		return nil
	}
	f, err := sessions.Open(files[0])
	if err != nil {
		return nil
	}
	defer f.Close()
	// 没读到换行也不要紧：不完整的 JSON 下面解析不了。
	line, _ := bufio.NewReader(io.LimitReader(f, maxCodexSessionHead)).ReadBytes('\n')
	var head struct {
		Type    string `json:"type"`
		Payload struct {
			Source any `json:"source"` // 主会话是字符串，如 "cli"
		} `json:"payload"`
	}
	if json.Unmarshal(line, &head) != nil || head.Type != "session_meta" {
		return nil
	}
	source, _ := head.Payload.Source.(map[string]any)
	return source["subagent"]
}

// ParseCodexHookPayload 解析 Codex notify 末参 JSON 或 stdin JSON 并映射为 HookEvent。
func ParseCodexHookPayload(jsonArg string, stdin []byte) HookEvent {
	raw := strings.TrimSpace(jsonArg)
	if raw == "" {
		raw = strings.TrimSpace(string(stdin))
	}
	var payload struct {
		Type                 string   `json:"type"`
		LastAssistantMessage string   `json:"last-assistant-message"`
		LastAssistantCamel   string   `json:"lastAssistantMessage"`
		Message              string   `json:"message"`
		Title                string   `json:"title"`
		ThreadID             string   `json:"thread-id"`
		ThreadIDSnake        string   `json:"thread_id"`
		SessionID            string   `json:"session_id"`
		InputMessages        []string `json:"input-messages"`
		Client               string   `json:"client"` // 如 "codex-tui"；子 agent 和 /review 的上报里没有
	}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &payload)
	}
	typ := strings.ToLower(strings.TrimSpace(payload.Type))
	lastMsg := payload.LastAssistantMessage
	if lastMsg == "" {
		lastMsg = payload.LastAssistantCamel
	}
	if isCodexTitleTurn(payload.InputMessages, lastMsg) {
		return HookEvent{Agent: "codex"}
	}
	sid := strings.TrimSpace(payload.ThreadID)
	if sid == "" {
		sid = strings.TrimSpace(payload.ThreadIDSnake)
	}
	if sid == "" {
		sid = strings.TrimSpace(payload.SessionID)
	}
	// 只看答完了这一种：子 agent 要审批时，用户还是得处理。
	// 有 client 就是用户发起的，不用找会话文件；用户接着子 agent 的会话说话时也算数。
	if typ == "agent-turn-complete" && payload.Client == "" {
		sub := codexSubAgent(sid)
		by, _ := sub.(map[string]any)
		if _, spawned := by["thread_spawn"]; spawned { // 派它的会话还在干活
			return HookEvent{Agent: "codex"}
		}
		if sub != nil { // /review 只有它自己的会话会报，但「续接对话」要接的是主会话
			sid = ""
		}
	}

	ev := HookEvent{Agent: "codex", SessionID: sid}
	switch {
	case typ == "agent-turn-complete":
		ev.State = AgentStateDone
		ev.Detail = "Task completed"
		ev.Notify = true
		ev.Title = "Codex"
		ev.Body = truncateOneLine(lastMsg, 80)
		if ev.Body == "" {
			ev.Body = "Task completed"
		}
		ev.TurnEnd = true
		ev.FullMessage = capBytes(lastMsg, maxHookFullMessage)
	case strings.Contains(typ, "approval") || strings.Contains(typ, "permission"):
		ev.State = AgentStateBlocked
		ev.Detail = "等待审批确认"
		ev.Notify = true
		ev.Title = strings.TrimSpace(payload.Title)
		if ev.Title == "" {
			ev.Title = "Codex"
		}
		ev.Body = truncateOneLine(payload.Message, 80)
		if ev.Body == "" {
			ev.Body = "Codex is waiting for approval"
		}
	default:
		ev.State = AgentStateIdle
		if msg := truncateOneLine(payload.Message, 80); msg != "" {
			ev.Notify = true
			ev.Title = "Codex"
			ev.Body = msg
		}
	}
	return ev
}

// PostHookEvent 将 HookEvent 以 1 秒超时发送到指定 daemon 地址。
func PostHookEvent(addr string, ev HookEvent) error {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimSuffix(addr, "/")
	if addr == "" {
		return fmt.Errorf("hivetty daemon 地址为空")
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	cli := &http.Client{Timeout: time.Second}
	resp, err := cli.Post("http://"+addr+"/api/v1/hook", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// DefaultClaudeSettingsPath 返回当前用户的 Claude Code settings.json 路径。
func DefaultClaudeSettingsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".claude", "settings.json")
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// DefaultCodexConfigPath 返回当前用户的 Codex config.toml 路径。
func DefaultCodexConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".codex", "config.toml")
	}
	return filepath.Join(home, ".codex", "config.toml")
}

// ResolveHookBinary 返回用于外部 agent hook 回调的可执行文件：
// 当前进程本身若是 hivetty / hivettyctl（大小写不敏感，如 .app 内的 Hivetty）则优先复用同版本二进制，
// 否则依次查找同目录兄弟文件、PATH 中的 hivettyctl / hivetty，最后回退自身路径。
func ResolveHookBinary() string {
	exe, err := os.Executable()
	if err == nil && exe != "" {
		base := filepath.Base(exe)
		if strings.EqualFold(base, "hivetty") || strings.EqualFold(base, "hivettyctl") {
			return exe
		}
		dir := filepath.Dir(exe)
		for _, name := range []string{"hivettyctl", "hivetty", "Hivetty"} {
			cand := filepath.Join(dir, name)
			if st, serr := os.Stat(cand); serr == nil && !st.IsDir() {
				return cand
			}
		}
	}
	for _, name := range []string{"hivettyctl", "hivetty"} {
		if p, lerr := exec.LookPath(name); lerr == nil && p != "" {
			return p
		}
	}
	if exe != "" {
		return exe
	}
	return "hivettyctl"
}

func isHivettyHookCommand(cmd string) bool {
	low := strings.ToLower(cmd)
	return strings.Contains(low, "hook claude") || strings.Contains(low, "hook codex") ||
		strings.Contains(low, "hivettyctl hook") || strings.Contains(low, "hivetty hook")
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hivetty-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func readJSONObject(path string) (map[string]any, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, false, nil
		}
		return nil, false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]any{}, true, nil
	}
	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil, true, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	if root == nil {
		root = map[string]any{}
	}
	return root, true, nil
}

func extractHookMatcherCommands(entry any) ([]string, bool) {
	m, ok := entry.(map[string]any)
	if !ok {
		return nil, false
	}
	hs, ok := m["hooks"].([]any)
	if !ok {
		return nil, false
	}
	var cmds []string
	for _, h := range hs {
		hm, ok := h.(map[string]any)
		if !ok {
			continue
		}
		if c, ok := hm["command"].(string); ok {
			cmds = append(cmds, c)
		}
	}
	return cmds, true
}

func isHivettyMatcherEntry(entry any) bool {
	cmds, ok := extractHookMatcherCommands(entry)
	if !ok || len(cmds) == 0 {
		return false
	}
	for _, c := range cmds {
		if isHivettyHookCommand(c) {
			return true
		}
	}
	return false
}

// InstallClaudeHooks 无损幂等地写入 Claude Code settings.json 中的 hivetty hook 条目。
func InstallClaudeHooks(settingsPath, binPath string) (bool, error) {
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = DefaultClaudeSettingsPath()
	}
	if strings.TrimSpace(binPath) == "" {
		binPath = ResolveHookBinary()
	}
	root, existed, err := readJSONObject(settingsPath)
	if err != nil {
		return false, err
	}

	hooksMap, ok := root["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		hooksMap = map[string]any{}
	}

	changed := !existed
	quotedBin := quoteShellArg(binPath)
	for _, evName := range claudeHookEvents {
		wantCmd := quotedBin + " hook claude " + evName
		desiredEntry := map[string]any{
			"hooks": []any{
				map[string]any{
					"type":    "command",
					"command": wantCmd,
					"timeout": 5,
				},
			},
		}

		existingList, _ := hooksMap[evName].([]any)
		kept := make([]any, 0, len(existingList)+1)
		matchedExact := false
		removedStale := false
		for _, item := range existingList {
			if isHivettyMatcherEntry(item) {
				cmds, _ := extractHookMatcherCommands(item)
				if !matchedExact && len(cmds) == 1 && cmds[0] == wantCmd {
					matchedExact = true
					kept = append(kept, item)
				} else {
					removedStale = true
				}
				continue
			}
			kept = append(kept, item)
		}
		if !matchedExact {
			kept = append(kept, desiredEntry)
			changed = true
		} else if removedStale {
			changed = true
		}
		hooksMap[evName] = kept
	}

	if !changed {
		return false, nil
	}
	root["hooks"] = hooksMap
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, err
	}
	data = append(data, '\n')
	return true, atomicWriteFile(settingsPath, data, 0o644)
}

// UninstallClaudeHooks 从 Claude Code settings.json 中移除由 hivetty 安装的 hook 条目，其余设置保持不变。
func UninstallClaudeHooks(settingsPath string) (bool, error) {
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = DefaultClaudeSettingsPath()
	}
	root, existed, err := readJSONObject(settingsPath)
	if err != nil || !existed {
		return false, err
	}
	hooksMap, ok := root["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		return false, nil
	}
	changed := false
	for evName, rawList := range hooksMap {
		list, ok := rawList.([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(list))
		for _, item := range list {
			if isHivettyMatcherEntry(item) {
				changed = true
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(hooksMap, evName)
		} else {
			hooksMap[evName] = kept
		}
	}
	if !changed {
		return false, nil
	}
	if len(hooksMap) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"] = hooksMap
	}
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, err
	}
	data = append(data, '\n')
	return true, atomicWriteFile(settingsPath, data, 0o644)
}

// ClaudeHooksStatus 检查 Claude Code settings.json 中已安装的 hivetty hook 事件列表。
func ClaudeHooksStatus(settingsPath string) (bool, []string, error) {
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = DefaultClaudeSettingsPath()
	}
	root, existed, err := readJSONObject(settingsPath)
	if err != nil || !existed {
		return false, nil, err
	}
	hooksMap, ok := root["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		return false, nil, nil
	}
	var events []string
	for _, evName := range claudeHookEvents {
		list, _ := hooksMap[evName].([]any)
		for _, item := range list {
			if isHivettyMatcherEntry(item) {
				events = append(events, evName)
				break
			}
		}
	}
	return len(events) > 0, events, nil
}

func isCodexTopLevelSection(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]")
}

func parseCodexNotifyRange(lines []string) (start, end int, found bool) {
	for i := 0; i < len(lines); i++ {
		if isCodexTopLevelSection(lines[i]) {
			// notify 属于顶层 key，必须在第一个 [table] 之前；表内的 notify 不是顶层 notify。
			break
		}
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if !strings.HasPrefix(t, "notify") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(t, "notify"))
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		valPart := strings.TrimSpace(strings.TrimPrefix(rest, "="))
		j := i
		if strings.HasPrefix(valPart, "[") && !strings.Contains(valPart, "]") {
			for j+1 < len(lines) {
				j++
				if strings.Contains(lines[j], "]") {
					break
				}
			}
		}
		return i, j, true
	}
	return -1, -1, false
}

func isHivettyCodexNotifyBlock(block string) bool {
	low := strings.ToLower(block)
	return strings.Contains(low, "hivetty") && strings.Contains(low, "codex")
}

func codexNotifyLine(binPath string) string {
	b1, _ := json.Marshal(binPath)
	return fmt.Sprintf("notify = [%s, \"hook\", \"codex\"]", string(b1))
}

// InstallCodexHooks 安装 Codex 顶层 notify hook；若用户已有非 hivetty notify 且 !force，返回错误不覆盖。
func InstallCodexHooks(configPath, binPath string, force bool) (bool, error) {
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultCodexConfigPath()
	}
	if strings.TrimSpace(binPath) == "" {
		binPath = ResolveHookBinary()
	}
	wantLine := codexNotifyLine(binPath)

	raw, err := os.ReadFile(configPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return true, atomicWriteFile(configPath, []byte(wantLine+"\n"), 0o644)
	}

	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	start, end, found := parseCodexNotifyRange(lines)
	if found {
		block := strings.Join(lines[start:end+1], "\n")
		if strings.TrimSpace(block) == wantLine {
			return false, nil
		}
		if !isHivettyCodexNotifyBlock(block) && !force {
			return false, fmt.Errorf("%s 已配置自定义 notify（如需覆盖请加 -force）", configPath)
		}
		updated := make([]string, 0, len(lines)-(end-start))
		updated = append(updated, lines[:start]...)
		updated = append(updated, wantLine)
		updated = append(updated, lines[end+1:]...)
		return true, atomicWriteFile(configPath, []byte(strings.Join(updated, "\n")+"\n"), 0o644)
	}

	// 插入到第一个 [table] 之前，保证它是 TOML 顶层键。
	insertAt := len(lines)
	for i, l := range lines {
		if isCodexTopLevelSection(l) {
			insertAt = i
			break
		}
	}
	updated := make([]string, 0, len(lines)+2)
	updated = append(updated, lines[:insertAt]...)
	updated = append(updated, wantLine)
	if insertAt < len(lines) {
		updated = append(updated, "")
		updated = append(updated, lines[insertAt:]...)
	}
	return true, atomicWriteFile(configPath, []byte(strings.Join(updated, "\n")+"\n"), 0o644)
}

// UninstallCodexHooks 从 Codex config.toml 中移除由 hivetty 写入的顶层 notify 行。
func UninstallCodexHooks(configPath string) (bool, error) {
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultCodexConfigPath()
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	start, end, found := parseCodexNotifyRange(lines)
	if !found {
		return false, nil
	}
	block := strings.Join(lines[start:end+1], "\n")
	if !isHivettyCodexNotifyBlock(block) {
		return false, nil
	}
	updated := make([]string, 0, len(lines)-(end-start+1))
	updated = append(updated, lines[:start]...)
	updated = append(updated, lines[end+1:]...)
	for len(updated) > 0 && strings.TrimSpace(updated[0]) == "" {
		updated = updated[1:]
	}
	out := ""
	if len(updated) > 0 {
		out = strings.Join(updated, "\n") + "\n"
	}
	return true, atomicWriteFile(configPath, []byte(out), 0o644)
}

// CodexHooksStatus 检查 Codex config.toml 是否配置了 hivetty notify hook。
func CodexHooksStatus(configPath string) (installed bool, customOther bool, err error) {
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultCodexConfigPath()
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, false, nil
		}
		return false, false, err
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	start, end, found := parseCodexNotifyRange(lines)
	if !found {
		return false, false, nil
	}
	block := strings.Join(lines[start:end+1], "\n")
	if isHivettyCodexNotifyBlock(block) {
		return true, false, nil
	}
	return false, true, nil
}

// RunHookCLI 提供 `hook` 与 `hooks` 子命令的统一实现（供 hivettyctl 与 hivetty 单二进制共用）。
func RunHookCLI(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法: hook <claude|codex|report> | hooks <status|install|uninstall>")
	}
	switch args[0] {
	case "hook":
		return runHookSubcommand(args[1:])
	case "hooks":
		return runHooksManageSubcommand(args[1:])
	default:
		return fmt.Errorf("未知 hook 命令 %q", args[0])
	}
}

func readStdinNonEmpty() []byte {
	info, err := os.Stdin.Stat()
	if err != nil {
		return nil
	}
	if info.Mode()&os.ModeCharDevice != 0 {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(os.Stdin, 256*1024))
	return data
}

func hookEnvContext() (addr, wid, tid string, epoch int) {
	addr = strings.TrimSpace(os.Getenv("HIVETTY_ADDR"))
	wid = strings.TrimSpace(os.Getenv("HIVETTY_WORKSPACE_ID"))
	tid = strings.TrimSpace(os.Getenv("HIVETTY_TERMINAL_ID"))
	if ep := strings.TrimSpace(os.Getenv("HIVETTY_EPOCH")); ep != "" {
		epoch, _ = strconv.Atoi(ep)
	}
	return
}

func runHookSubcommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法: hook <claude [event]|codex [json]|report -state ...>")
	}
	sub := args[0]
	rest := args[1:]

	if sub == "report" {
		fs := flag.NewFlagSet("hook report", flag.ContinueOnError)
		var (
			addrFlag      = fs.String("addr", "", "daemon 地址（默认 HIVETTY_ADDR）")
			widFlag       = fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
			tidFlag       = fs.String("tid", "", "终端 ID（默认 HIVETTY_TERMINAL_ID）")
			epochFlag     = fs.Int("epoch", 0, "派活 epoch（默认 HIVETTY_EPOCH）")
			stateFlag     = fs.String("state", "", "状态：working|blocked|done|idle")
			detailFlag    = fs.String("detail", "", "状态详情")
			agentFlag     = fs.String("agent", "", "agent 名")
			sessionIDFlag = fs.String("session-id", "", "原生 agent session_id（用于续接）")
			notifyFlag    = fs.Bool("notify", false, "是否发送通知")
			titleFlag     = fs.String("title", "", "通知标题")
			bodyFlag      = fs.String("body", "", "通知正文")
		)
		if err := fs.Parse(rest); err != nil {
			return err
		}
		addr, wid, tid, epoch := hookEnvContext()
		if *addrFlag != "" {
			addr = *addrFlag
		}
		if *widFlag != "" {
			wid = *widFlag
		}
		if *tidFlag != "" {
			tid = *tidFlag
		}
		if *epochFlag > 0 {
			epoch = *epochFlag
		}
		if wid == "" || addr == "" {
			return nil
		}
		return PostHookEvent(addr, HookEvent{
			WorkspaceID: wid,
			TerminalID:  tid,
			Epoch:       epoch,
			State:       *stateFlag,
			Detail:      *detailFlag,
			Agent:       *agentFlag,
			SessionID:   *sessionIDFlag,
			Notify:      *notifyFlag,
			Title:       *titleFlag,
			Body:        *bodyFlag,
		})
	}

	addr, wid, tid, epoch := hookEnvContext()
	if wid == "" || addr == "" {
		// 不在 hivetty 终端内时静默返回 0，绝不影响外部 Claude / Codex 使用。
		return nil
	}

	stdin := readStdinNonEmpty()
	var ev HookEvent
	switch sub {
	case "claude":
		eventArg := ""
		if len(rest) > 0 {
			eventArg = rest[0]
		}
		ev = ParseClaudeHookPayload(eventArg, stdin)
	case "codex":
		jsonArg := ""
		if len(rest) > 0 {
			jsonArg = rest[len(rest)-1]
		}
		ev = ParseCodexHookPayload(jsonArg, stdin)
		// 要忽略的不发：daemon 每收到一次上报，都会从头算终端在现在这个状态多久了。
		if ev == (HookEvent{Agent: "codex"}) {
			return nil
		}
	default:
		return fmt.Errorf("未知 hook 类型 %q（支持 claude / codex / report）", sub)
	}
	ev.WorkspaceID = wid
	ev.TerminalID = tid
	ev.Epoch = epoch
	// 上报失败时不阻塞或弄脏 agent 会话输出。
	_ = PostHookEvent(addr, ev)
	return nil
}

func runHooksManageSubcommand(args []string) error {
	if len(args) == 0 || args[0] == "status" {
		shimDir := DefaultShimDir()
		claudeShim := filepath.Join(shimDir, "claude")
		codexShim := filepath.Join(shimDir, "codex")
		if _, err1 := os.Stat(claudeShim); err1 == nil {
			if _, err2 := os.Stat(codexShim); err2 == nil {
				fmt.Printf("零配置运行时 Shim (claude, codex): ✔ 开箱已启用（不改用户配置，HIVETTY_HOOKS_DISABLED=1 可关闭）\n  路径: %s\n", shimDir)
			} else {
				fmt.Printf("零配置运行时 Shim (claude): ✔ 已准备 (%s)\n", shimDir)
			}
		} else {
			fmt.Printf("零配置运行时 Shim: 将在首次启动终端时自动生成 (%s)\n", shimDir)
		}

		claudePath := DefaultClaudeSettingsPath()
		codexPath := DefaultCodexConfigPath()
		cInst, cEvents, cErr := ClaudeHooksStatus(claudePath)
		xInst, xOther, xErr := CodexHooksStatus(codexPath)
		if cErr != nil {
			fmt.Printf("Claude Code (%s): 读取失败 (%v)\n", claudePath, cErr)
		} else if cInst {
			fmt.Printf("Claude Code (%s): ✔ 已安装 (%s)\n", claudePath, strings.Join(cEvents, ", "))
		} else {
			fmt.Printf("Claude Code (%s): ✗ 未安装全局 hook（零配置 Shim 已覆盖）\n", claudePath)
		}
		if xErr != nil {
			fmt.Printf("Codex (%s): 读取失败 (%v)\n", codexPath, xErr)
		} else if xInst {
			fmt.Printf("Codex (%s): ✔ 已安装\n", codexPath)
		} else if xOther {
			fmt.Printf("Codex (%s): ! 已有用户自定义 notify（未覆盖；零配置 Shim 按会话生效）\n", codexPath)
		} else {
			fmt.Printf("Codex (%s): ✗ 未安装全局 hook（零配置 Shim 已覆盖）\n", codexPath)
		}
		return nil
	}

	sub := args[0]
	fs := flag.NewFlagSet("hooks "+sub, flag.ContinueOnError)
	claudeOn := fs.Bool("claude", true, "操作 Claude Code settings.json")
	codexOn := fs.Bool("codex", false, "操作 Codex config.toml")
	force := fs.Bool("force", false, "覆盖 Codex 已有自定义 notify")
	binPath := fs.String("bin", "", "指定 hook 回调二进制路径")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	switch sub {
	case "install":
		bin := *binPath
		if bin == "" {
			bin = ResolveHookBinary()
		}
		if *claudeOn {
			ch, err := InstallClaudeHooks(DefaultClaudeSettingsPath(), bin)
			if err != nil {
				return err
			}
			if ch {
				fmt.Printf("✔ Claude Code Hook 已写入 %s（bin=%s）\n", DefaultClaudeSettingsPath(), bin)
			} else {
				fmt.Printf("✔ Claude Code Hook 已是最新（%s）\n", DefaultClaudeSettingsPath())
			}
		}
		if *codexOn {
			ch, err := InstallCodexHooks(DefaultCodexConfigPath(), bin, *force)
			if err != nil {
				return err
			}
			if ch {
				fmt.Printf("✔ Codex Hook 已写入 %s（bin=%s）\n", DefaultCodexConfigPath(), bin)
			} else {
				fmt.Printf("✔ Codex Hook 已是最新（%s）\n", DefaultCodexConfigPath())
			}
		}
		return nil
	case "uninstall":
		if *claudeOn {
			ch, err := UninstallClaudeHooks(DefaultClaudeSettingsPath())
			if err != nil {
				return err
			}
			if ch {
				fmt.Printf("✔ 已从 %s 移除 hivetty Claude Code Hook\n", DefaultClaudeSettingsPath())
			} else {
				fmt.Printf("— %s 中未发现 hivetty Claude Code Hook\n", DefaultClaudeSettingsPath())
			}
		}
		if *codexOn {
			ch, err := UninstallCodexHooks(DefaultCodexConfigPath())
			if err != nil {
				return err
			}
			if ch {
				fmt.Printf("✔ 已从 %s 移除 hivetty Codex Hook\n", DefaultCodexConfigPath())
			} else {
				fmt.Printf("— %s 中未发现 hivetty Codex Hook\n", DefaultCodexConfigPath())
			}
		}
		return nil
	default:
		return fmt.Errorf("未知 hooks 子命令 %q（可选 status / install / uninstall）", sub)
	}
}
