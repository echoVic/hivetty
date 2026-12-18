package engine

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	claudeResumeRe   = regexp.MustCompile(`claude\s+--resume\s+([A-Za-z0-9._-]+)`)
	codexResumeRe    = regexp.MustCompile(`codex\s+resume\s+([A-Za-z0-9._-]+)`)
	opencodeResumeRe = regexp.MustCompile(`opencode\s+(?:-s|--session)\s+([A-Za-z0-9._-]+)`)
)

// SupportsNativeResume 报告该 agent 是否支持通过原生 session_id 参数无损续接对话。
func SupportsNativeResume(agentName string) bool {
	switch strings.ToLower(strings.TrimSpace(agentName)) {
	case "claude", "codex", "opencode":
		return true
	default:
		return false
	}
}

// ExtractAgentSessionID 从清理过 ANSI 的终端 scrollback 中提取最近一条原生 resume 命令的 agent 与 session ID。
func ExtractAgentSessionID(text string) (agentName, sessionID string) {
	if m := claudeResumeRe.FindAllStringSubmatch(text, -1); len(m) > 0 {
		id := strings.TrimSpace(m[len(m)-1][1])
		if id != "" && !strings.HasPrefix(id, "-") {
			return "claude", id
		}
	}
	if m := codexResumeRe.FindAllStringSubmatch(text, -1); len(m) > 0 {
		for i := len(m) - 1; i >= 0; i-- {
			id := strings.TrimSpace(m[i][1])
			if id != "" && id != "--last" && !strings.HasPrefix(id, "-") {
				return "codex", id
			}
		}
	}
	if m := opencodeResumeRe.FindAllStringSubmatch(text, -1); len(m) > 0 {
		id := strings.TrimSpace(m[len(m)-1][1])
		if id != "" && !strings.HasPrefix(id, "-") {
			return "opencode", id
		}
	}
	return "", ""
}

// claudePermissionArgs 把 Claude Code 的权限模式换成接回对话时要带的启动参数。
// 只恢复用户为整个会话选的模式：计划模式是一次性的，auto、dontAsk 不一定在每个账号上可用，
// 带上不认的模式 claude 会起不来，所以都不带。
func claudePermissionArgs(mode string) []string {
	switch strings.TrimSpace(mode) {
	case "bypassPermissions":
		return []string{"--dangerously-skip-permissions"}
	case "acceptEdits":
		return []string{"--permission-mode", "acceptEdits"}
	}
	return nil
}

// buildResumeInteractiveCommand 构建带原生 session_id 续接参数的交互式启动命令（并按需包装 KeepShell）。
// permissionMode 是会话原来的权限模式（见 HookEvent.PermissionMode），只对 Claude 生效。
func buildResumeInteractiveCommand(ag Agent, wsName, sessionID, permissionMode, shellBin string) ([]string, []string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return buildInteractiveCommand(ag, wsName, shellBin)
	}

	var baseArgv []string
	switch strings.ToLower(strings.TrimSpace(ag.Name)) {
	case "claude":
		baseArgv = append(append([]string{ag.Bin}, claudePermissionArgs(permissionMode)...), "--resume", sessionID)
	case "codex":
		baseArgv = []string{ag.Bin, "resume", sessionID}
	case "opencode":
		baseArgv = []string{ag.Bin, "-s", sessionID}
	default:
		return buildInteractiveCommand(ag, wsName, shellBin)
	}

	env := append([]string{}, ag.Env...)
	keep := ag.KeepShell || SupportsNativeResume(ag.Name)
	if !keep {
		return baseArgv, env
	}
	if shellBin == "" {
		shellBin = DefaultShell()
	}
	if filepath.Base(shellBin) == "zsh" {
		env = append(env, "HIVETTY_PREPARE_ZSH=1")
	}
	argv := make([]string, 0, 5+len(baseArgv))
	argv = append(argv, "/bin/sh", "-c", agentKeepShellScript(), "_", shellBin, ag.Name)
	argv = append(argv, baseArgv...)
	return argv, env
}
