package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Agent 描述一个可用的 CLI coding agent（BYO agent 适配器）。
//
// hivetty 对 agent 的唯一要求是"能在 worktree 目录里运行的命令行程序"：
// 引擎把 prompt 作为命令的最后一个参数注入，agent 在任务自己的 worktree
// 里以该 prompt 开始工作。内置注册表默认提供 shell，并自动探测 PATH 里的
// 真实 CLI agent（claude / codex / opencode）。
type Agent struct {
	Name        string   // 注册标识，如 "claude"、"codex"、"shell"
	DisplayName string   // UI 展示名称，如 "Claude Code"
	Bin         string   // 可执行文件名（走 PATH）或绝对路径
	Args        []string // 管道模式（v2）：prompt 之前的固定参数（如 claude: -p）
	Interactive []string // 交互模式（v3 PTY）：交互 TUI 的固定参数（claude/codex/opencode 默认空，直接跑 bin）
	Env         []string // 附加环境变量 "K=V"（可选）
	KeepShell   bool     // 为 true 时，交互式会话里的 agent 退出后不终止 PTY，而是重置 TUI 模式并 exec 进入交互式 login shell
	Desc        string   // 一句话说明（供 UI/CLI 展示）
	InstallCmd  string   // 一键安装命令（可选）
	DocsURL     string   // 官方文档 URL（可选）
}

// Command 返回启动命令：bin + 固定参数 + prompt（prompt 恒为最后一个参数）。
func (a *Agent) Command(prompt string) []string {
	cmd := make([]string, 0, 1+len(a.Args)+1)
	cmd = append(cmd, a.Bin)
	cmd = append(cmd, a.Args...)
	cmd = append(cmd, prompt)
	return cmd
}

// Available 探测 agent 是否真的可执行（bin 在 PATH / 常见目录中，或绝对路径存在且非 shim）。
func (a *Agent) Available() bool {
	if _, ok := ResolveAgentBinary(a.Bin); ok {
		return true
	}
	if strings.ContainsRune(a.Bin, '/') {
		_, err := os.Stat(a.Bin)
		return err == nil
	}
	_, err := exec.LookPath(a.Bin)
	return err == nil
}

// ParseAgentSpec 解析 daemon -agent 参数的自定义 agent 规格：
//
//	name=bin[:arg[:arg…]]
//
// 例如 "myagent=/opt/bin/agent:-p:--verbose"。bin 与参数中不允许包含
// ':'（macOS/Linux 路径一般不含），prompt 仍由引擎在运行时追加为最后一个参数。
func ParseAgentSpec(s string) (Agent, error) {
	name, rest, ok := strings.Cut(s, "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" || rest == "" {
		return Agent{}, fmt.Errorf("agent 规格 %q 无效，格式应为 name=bin[:arg…]", s)
	}
	parts := strings.Split(rest, ":")
	ag := Agent{Name: name, Bin: parts[0]}
	if len(parts) > 1 {
		ag.Args = parts[1:]
	}
	return ag, nil
}

// AgentInfo 是 Agent 的对外只读视图（API/UI 使用，纯数据）。
type AgentInfo struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Bin         string   `json:"bin"`
	Args        []string `json:"args"`
	Desc        string   `json:"desc"`
	InstallCmd  string   `json:"install_cmd,omitempty"`
	DocsURL     string   `json:"docs_url,omitempty"`
	Available   bool     `json:"available"`
}

// Info 返回对外视图。
func (a *Agent) Info() AgentInfo {
	return AgentInfo{
		Name:        a.Name,
		DisplayName: a.DisplayName,
		Bin:         a.Bin,
		Args:        a.Args,
		Desc:        a.Desc,
		InstallCmd:  a.InstallCmd,
		DocsURL:     a.DocsURL,
		Available:   a.Available(),
	}
}

// DefaultAgents 返回内置 agent 注册表：
//   - shell：本机默认交互式 Shell
//   - 主流 CLI coding agent（Claude Code / Codex / Gemini CLI / OpenCode / ...）：按本机环境自动探测，已安装即注册
func DefaultAgents(_ string) []Agent {
	sh := DefaultShell()
	agents := []Agent{
		{Name: "shell", DisplayName: "Shell", Bin: sh, Interactive: ShellInteractiveArgs(sh),
			Desc: "本机默认交互式 Shell"},
	}

	for _, entry := range MainstreamAgentCatalog() {
		if resolved, ok := ResolveAgentBinary(entry.Bin); ok {
			agents = append(agents, catalogEntryToAgent(entry, resolved))
		}
	}
	return agents
}

// DemoAgent 返回仅在 `hivettyd -demo` 演示模式下注册的模拟 agent。
func DemoAgent(baseDir string) Agent {
	return Agent{
		Name:        "demo",
		Bin:         "bash",
		Args:        []string{filepath.Join(baseDir, "demo-agent.sh")},
		Interactive: []string{filepath.Join(baseDir, "demo-agent.sh")},
		Desc:        "内置模拟 agent：仅在 -demo 演示模式下启用",
	}
}

// NewTaskID 生成一个稳定的短任务 ID（前缀 + 时间戳十六进制，如 task-1a2b3c4d）。
func NewTaskID(prefix string) string {
	if prefix == "" {
		prefix = "task"
	}
	return prefix + "-" + randHex()
}

func randHex() string {
	// 用纳秒时间戳的低位生成足够唯一的短 ID（daemon 单进程内够用）。
	const hexDigit = "0123456789abcdef"
	n := time.Now().UnixNano()
	var b [8]byte
	for i := 0; i < 8; i++ {
		b[i] = hexDigit[n&0xf]
		n >>= 4
	}
	return string(b[:])
}

// DefaultShell 返回本机默认交互式 shell：$SHELL 优先，其次 zsh / bash / sh。
func DefaultShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}
	for _, p := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "sh"
}

// ShellInteractiveArgs 返回以登录 shell 启动该 shell 所需的参数（读取用户 profile）。
func ShellInteractiveArgs(bin string) []string {
	switch filepath.Base(bin) {
	case "zsh", "bash", "fish":
		return []string{"-l"}
	}
	return nil
}
