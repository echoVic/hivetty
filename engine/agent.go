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
// 里以该 prompt 开始工作。内置注册表默认提供 demo（模拟 agent），并自动
// 探测 PATH 里的真实 CLI agent（claude / codex / opencode）。
type Agent struct {
	Name        string   // 注册标识，如 "demo"、"claude"
	Bin         string   // 可执行文件名（走 PATH）或绝对路径
	Args        []string // 管道模式（v2）：prompt 之前的固定参数（如 claude: -p）
	Interactive []string // 交互模式（v3 PTY）：交互 TUI 的固定参数（claude/codex/opencode 默认空，直接跑 bin）
	Env         []string // 附加环境变量 "K=V"（可选）
	KeepShell   bool     // 为 true 时，交互式会话里的 agent 退出后不终止 PTY，而是重置 TUI 模式并 exec 进入交互式 login shell
	Desc        string   // 一句话说明（供 UI/CLI 展示）
}

// Command 返回启动命令：bin + 固定参数 + prompt（prompt 恒为最后一个参数）。
func (a *Agent) Command(prompt string) []string {
	cmd := make([]string, 0, 1+len(a.Args)+1)
	cmd = append(cmd, a.Bin)
	cmd = append(cmd, a.Args...)
	cmd = append(cmd, prompt)
	return cmd
}

// Available 探测 agent 是否真的可执行（bin 在 PATH 中，或绝对路径存在）。
func (a *Agent) Available() bool {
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
	Name      string   `json:"name"`
	Bin       string   `json:"bin"`
	Args      []string `json:"args"`
	Desc      string   `json:"desc"`
	Available bool     `json:"available"`
}

// Info 返回对外视图。
func (a *Agent) Info() AgentInfo {
	return AgentInfo{Name: a.Name, Bin: a.Bin, Args: a.Args, Desc: a.Desc, Available: a.Available()}
}

// DefaultAgents 返回内置 agent 注册表：
//   - demo：恒有，即内置的模拟 coding agent 脚本（用于演示，不依赖外部 CLI）
//   - claude / codex / opencode：按 PATH 自动探测，找到才注册
//
// baseDir 是演示环境根目录（demo-agent 脚本写入位置）。
func DefaultAgents(baseDir string) []Agent {
	sh := DefaultShell()
	agents := []Agent{
		{Name: "shell", Bin: sh, Interactive: ShellInteractiveArgs(sh),
			Desc: "本机默认交互式 Shell"},
		{Name: "demo", Bin: "bash", Args: []string{filepath.Join(baseDir, "demo-agent.sh")},
			Interactive: []string{filepath.Join(baseDir, "demo-agent.sh")},
			Desc:        "内置模拟 agent：演示并行编排，不依赖外部 CLI"},
	}

	// 真实 CLI coding agent 的常见非交互用法。
	// prompt 都会作为命令的最后一个参数注入（见 Agent.Command）。
	known := []Agent{
		{Name: "claude", Bin: "claude", Args: []string{"-p"}, KeepShell: true,
			Desc: "Anthropic Claude Code（非交互 -p 模式）；自动写文件需自行加 --permission-mode acceptEdits 或 --dangerously-skip-permissions"},
		{Name: "codex", Bin: "codex", Args: []string{"exec"}, KeepShell: true,
			Desc: "OpenAI Codex CLI（exec 模式）"},
		{Name: "opencode", Bin: "opencode", Args: []string{"run"}, KeepShell: true,
			Desc: "opencode（run 模式）"},
	}
	for _, ag := range known {
		if ag.Available() {
			agents = append(agents, ag)
		}
	}
	return agents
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
