package engine

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// ErrSSHUnsupported 表示这个操作需要本机目录，SSH 工作区没有。
var ErrSSHUnsupported = errors.New("SSH 工作区不支持此操作")

// RequireLocal 在操作需要本机目录、而这是 SSH 工作区时返回 ErrSSHUnsupported。
func (s *Workspace) RequireLocal() error {
	if s.Kind == WorkspaceKindSSH {
		return ErrSSHUnsupported
	}
	return nil
}

func (m *WorkspaceManager) createSSH(req CreateWorkspaceRequest) (*Workspace, error) {
	if (req.Agent != "" && req.Agent != "shell") || req.Dir != "" || req.Branch != "" || req.BaseBranch != "" ||
		req.Prompt != "" || len(req.PromptImages) > 0 || req.ResumeSessionID != "" || req.ResumeAgent != "" {
		return nil, errors.New("SSH 工作区只接受主机、远端目录和名称")
	}
	host, remoteDir := strings.TrimSpace(req.SSHHost), strings.TrimSpace(req.RemoteDir)
	argv, err := buildSSHCommand(host, remoteDir)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	id := NewTaskID("ws")
	ps, err := pty.Spawn(home, m.workspaceEnv(nil, id, MainTerminalID, 1), defaultCols, defaultRows, argv)
	if err != nil {
		return nil, fmt.Errorf("启动终端: %w", err)
	}
	name := strings.TrimSpace(req.Name)
	custom := name != ""
	if !custom {
		name = host
	}
	now := time.Now()
	// orch 留空：分支状态等 Git 查询都会因此跳过。
	w := &Workspace{
		ID: id, Name: name, Kind: WorkspaceKindSSH, Dir: home, Agent: "shell", SSHHost: host, RemoteDir: remoteDir,
		CreatedAt: now, customName: custom, Epoch: 1, ReviewState: ReviewNone, argv: argv,
		terminals: []*WorkspaceTerminal{{
			ID: MainTerminalID, Role: "agent", Title: "shell", InitialDir: home, PTY: ps,
			lastState: AgentStateIdle, CreatedAt: now,
		}},
	}
	m.mu.Lock()
	m.workspaces[id] = w
	m.mu.Unlock()
	m.watchTerminalExit(w, w.main())
	m.ensureWatcher()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type: EventWorkspaceCreated, WorkspaceID: id, TerminalID: MainTerminalID, State: AgentStateIdle, At: now,
		Data: map[string]any{"name": name, "agent": w.Agent, "kind": w.Kind, "dir": w.Dir},
	})
	return w, nil
}

// restoreSSH 重建一个 SSH 工作区：升级交接里有的终端接回原进程，其余的重新连接。
func (m *WorkspaceManager) restoreSSH(pw PersistedWorkspace, adopt *adoption) bool {
	argv, err := buildSSHCommand(pw.SSHHost, pw.RemoteDir)
	if err != nil {
		log.Printf("hivettyd: 恢复 SSH 工作区 %s 失败: %v", pw.ID, err)
		return false
	}
	w := &Workspace{
		ID: pw.ID, Name: pw.Name, Kind: WorkspaceKindSSH, Dir: pw.Dir, Agent: "shell",
		SSHHost: pw.SSHHost, RemoteDir: pw.RemoteDir, CreatedAt: pw.CreatedAt,
		customName: pw.CustomName, statusText: pw.StatusText, Epoch: max(pw.Epoch, 1), ReviewState: ReviewNone, argv: argv,
	}
	mainPT := PersistedTerminal{ID: MainTerminalID, Title: "shell", CreatedAt: pw.CreatedAt}
	var rest []PersistedTerminal
	for _, pt := range pw.Terminals {
		if pt.ID == MainTerminalID {
			mainPT = pt
		} else if pt.ID != "" {
			rest = append(rest, pt)
		}
	}
	mainPT.Role = "agent"
	for i, pt := range append([]PersistedTerminal{mainPT}, rest...) {
		ps, ht, err := adopt.sessionFor(pw.ID, pt.ID, func() (*pty.Session, error) {
			return pty.Spawn(pw.Dir, m.workspaceEnv(nil, pw.ID, pt.ID, w.Epoch), defaultCols, defaultRows, argv)
		})
		if err != nil {
			log.Printf("hivettyd: 恢复终端 %s/%s 失败: %v", pw.ID, pt.ID, err)
			if i == 0 {
				return false
			}
			continue
		}
		role := pt.Role
		if role != "agent" {
			role = "shell"
		}
		term := &WorkspaceTerminal{
			ID: pt.ID, Role: role, Title: pt.Title, InitialDir: pw.Dir, PTY: ps,
			lastState: AgentStateIdle, CreatedAt: pt.CreatedAt,
		}
		ht.applyTo(term)
		w.terminals = append(w.terminals, term)
	}
	adopt.applyWorkspace(w)
	m.mu.Lock()
	m.workspaces[w.ID] = w
	m.mu.Unlock()
	for _, t := range w.terminals {
		m.watchTerminalExit(w, t)
	}
	return true
}
