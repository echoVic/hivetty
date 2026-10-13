package engine

import (
	"fmt"
	"log"
	"sync"
	"time"

	"agentor/engine/pty"
)

// Session 是 v3 M0 的最小会话模型：一个 worktree + 一个 agent PTY 终端。
type Session struct {
	ID     string
	Name   string
	Branch string
	Dir    string
	Agent  string
	pty    *pty.Session
}

// SessionManager 管理 v3 会话的生命周期。
type SessionManager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	orch     *Orchestrator
	agents   map[string]Agent
}

// NewSessionManager 创建会话管理器。
func NewSessionManager(orch *Orchestrator, agents []Agent) *SessionManager {
	m := &SessionManager{
		sessions: make(map[string]*Session),
		orch:     orch,
		agents:   make(map[string]Agent, len(agents)),
	}
	for _, a := range agents {
		m.agents[a.Name] = a
	}
	return m
}

// CreateSessionRequest 是创建会话的入参。
type CreateSessionRequest struct {
	Name   string
	Agent  string
	Branch string
	Prompt string
}

// Alive 返回进程是否还活着。
func (s *Session) Alive() bool {
	exited, _ := s.pty.Exited()
	return !exited
}

// ExitCode 返回退出码（未退出为 0）。
func (s *Session) ExitCode() int {
	_, code := s.pty.Exited()
	return code
}

// Create 在 worktree 里以交互模式启动 agent。
func (m *SessionManager) Create(req CreateSessionRequest) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ag, ok := m.agents[req.Agent]
	if !ok {
		return nil, fmt.Errorf("未知 agent %q", req.Agent)
	}
	if req.Name == "" {
		req.Name = req.Agent + " session"
	}
	id := NewTaskID("s")
	branch := req.Branch
	if branch == "" {
		branch = "feat/" + id
	}
	specs := []TaskSpec{{ID: id, Name: req.Name, Branch: branch}}
	tasks, err := m.orch.CreateWorktrees(specs)
	if err != nil {
		return nil, err
	}
	tk := tasks[0]

	// 交互模式：用 Agent.Interactive（claude/codex/opencode 默认空，直接跑 bin）。
	// demo 的 Interactive 是脚本路径；任务名作为最后一个参数。
	env := append([]string{}, ag.Env...)
	argv := []string{ag.Bin}
	argv = append(argv, ag.Interactive...)
	if req.Agent == "demo" {
		argv = append(argv, req.Name)
		env = append(env, "AGENTOR_DEMO_INTERACTIVE=1")
	}

	cols, rows := 120, 30
	ps, err := pty.Spawn(tk.Dir, env, cols, rows, argv)
	if err != nil {
		return nil, fmt.Errorf("启动 agent PTY: %w", err)
	}

	s := &Session{
		ID: id, Name: req.Name, Branch: tk.Branch, Dir: tk.Dir,
		Agent: req.Agent, pty: ps,
	}
	m.sessions[id] = s

	// 预填 prompt：等终端就绪（首次输出后连续 1.5s 静默）再 bracketed paste。
	if req.Prompt != "" {
		go func() {
			if !ps.WaitForReady(1500*time.Millisecond, 20*time.Second) {
				log.Printf("session %s: 等待终端就绪超时，放弃注入 prompt", id)
				return
			}
			full := "\x1b[200~" + req.Prompt + "\x1b[201~"
			ps.Write([]byte(full))
		}()
	}
	return s, nil
}

// Get 返回会话。
func (m *SessionManager) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, fmt.Errorf("未知会话 %s", id)
	}
	return s, nil
}

// List 返回所有会话。
func (m *SessionManager) List() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s)
	}
	return out
}

// PTY 返回会话的 PTY。
func (s *Session) PTY() *pty.Session { return s.pty }
