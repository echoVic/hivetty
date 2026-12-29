package engine

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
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

// sshAgentTimeout 是等远端 Agent 启动、好填入任务的时间，要留够登录时输密码的工夫。
const sshAgentTimeout = 10 * time.Minute

// sshTerminal 是工作区里一个 SSH 终端的启动方式。Agent 和独立分支只归主终端管。
func (m *WorkspaceManager) sshTerminal(w *Workspace, tid, session string) sshTerminal {
	t := sshTerminal{host: w.SSHHost, dir: w.RemoteDir, session: session}
	if tid != MainTerminalID {
		return t
	}
	t.repo, t.branch = w.RemoteRepo, w.Branch
	if w.Agent != "shell" {
		t.agent, t.agentArgv = m.remoteAgent(w.Agent)
	}
	return t
}

// remoteAgent 返回在远端启动 name 的命令。本机的安装路径在远端没有意义，只留程序名。
func (m *WorkspaceManager) remoteAgent(name string) (title string, argv []string) {
	ag, ok := m.lookupAgent(name)
	if !ok {
		if ag, ok = LookupCatalogAgent(name); !ok {
			return "", nil
		}
	}
	title = name
	if ent, ok := LookupCatalogEntry(name); ok && ent.DisplayName != "" {
		title = ent.DisplayName
	}
	return title, append([]string{filepath.Base(ag.Bin)}, ag.Interactive...)
}

// deliverSSHPrompt 等远端 Agent 启动并安静下来，再把任务填进它的输入框，不自动回车。
// 等不到就放弃：另一头可能是密码提示或 shell。
func deliverSSHPrompt(ps *pty.Session, wid, prompt string, submit bool) {
	deadline := time.Now().Add(sshAgentTimeout)
	for time.Now().Before(deadline) {
		if exited, _ := ps.Exited(); exited {
			return
		}
		if !ps.AgentRunning() {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if !ps.WaitForReady(1500*time.Millisecond, 20*time.Second) {
			continue
		}
		if _, ok := waitStartupDialogGone(ps, startupDialogTimeout); !ok {
			break
		}
		if ps.WaitForReady(1500*time.Millisecond, 20*time.Second) && ps.AgentRunning() {
			_ = writePastes(ps, nil, prompt, submit)
			return
		}
	}
	log.Printf("workspace %s: 没有等到远端 Agent，放弃填入 prompt", wid)
}

func (m *WorkspaceManager) createSSH(req CreateWorkspaceRequest) (*Workspace, error) {
	if req.Dir != "" || req.BaseBranch != "" || len(req.PromptImages) > 0 || req.ResumeSessionID != "" || req.ResumeAgent != "" {
		return nil, errors.New("SSH 工作区不支持本机目录、基线分支、图片和续接会话")
	}
	id := NewTaskID("ws")
	w := &Workspace{
		ID: id, Kind: WorkspaceKindSSH, Agent: strings.TrimSpace(req.Agent),
		SSHHost: strings.TrimSpace(req.SSHHost), RemoteDir: strings.TrimSpace(req.RemoteDir), KeepRemote: req.KeepRemote,
	}
	if w.Agent == "" {
		w.Agent = "shell"
	}
	if _, argv := m.remoteAgent(w.Agent); argv == nil && w.Agent != "shell" {
		return nil, fmt.Errorf("未知 agent %q", w.Agent)
	}
	if w.Agent == "shell" && req.Prompt != "" {
		return nil, errors.New("要写任务，请先选一个 Agent")
	}
	if req.RemoteWorktree {
		if w.RemoteDir == "" {
			return nil, errors.New("要开独立分支，请先填远端目录")
		}
		if w.Branch = strings.TrimSpace(req.Branch); w.Branch == "" {
			w.Branch = "feat/" + id
		}
		if !validBranchName(w.Branch) {
			return nil, fmt.Errorf("分支名 %q 无效", w.Branch)
		}
		w.RemoteRepo, w.RemoteDir = w.RemoteDir, remoteWorktreeDir(w.RemoteDir, id)
	} else if req.Branch != "" {
		return nil, errors.New("要用自己的分支名，请选择独立分支")
	}
	session := w.newRemoteSession()
	argv, err := m.sshTerminal(w, MainTerminalID, session).command()
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	ps, err := pty.Spawn(home, m.workspaceEnv(nil, id, MainTerminalID, 1), defaultCols, defaultRows, argv)
	if err != nil {
		return nil, fmt.Errorf("启动终端: %w", err)
	}
	name := strings.TrimSpace(req.Name)
	custom := name != ""
	if !custom {
		name = w.SSHHost
	}
	now := time.Now()
	// orch 留空：分支状态等 Git 查询都会因此跳过。
	w.Name, w.customName, w.Dir, w.CreatedAt, w.Epoch, w.ReviewState = name, custom, home, now, 1, ReviewNone
	w.terminals = []*WorkspaceTerminal{{
		ID: MainTerminalID, Role: "agent", Title: w.Agent, InitialDir: home, PTY: ps, RemoteSession: session,
		spawnEpoch: 1, lastState: AgentStateIdle, CreatedAt: now,
	}}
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
	if req.Prompt != "" {
		go deliverSSHPrompt(ps, id, req.Prompt, req.SubmitPrompt)
	}
	return w, nil
}

// endRemote 在后台结束 terms 在远端的会话；removeWorktree 时再删掉没有改动的 worktree，分支留着。
func (s *Workspace) endRemote(terms []*WorkspaceTerminal, removeWorktree bool) {
	if s.Kind != WorkspaceKindSSH {
		return
	}
	var sessions []string
	for _, t := range terms {
		if t.RemoteSession != "" {
			sessions = append(sessions, t.RemoteSession)
		}
	}
	repo, tree := "", ""
	if removeWorktree && s.RemoteRepo != "" {
		repo, tree = s.RemoteRepo, s.RemoteDir
	}
	endSSHSessions(s.SSHHost, sessions, repo, tree)
}

var badBranchName = regexp.MustCompile(`^[-/.]|[\s\x00-\x1f\x7f~^:?*\[\\]|\.\.|//|/\.|@\{|[/.]$|\.lock(/|$)`)

// validBranchName 按 git 的规则粗查分支名，让明显写错的在本机就报出来。
func validBranchName(name string) bool { return name != "" && !badBranchName.MatchString(name) }

// newRemoteSession 给新终端起一个远端会话名；工作区没开「断线后任务接着跑」时为空。
func (s *Workspace) newRemoteSession() string {
	if !s.KeepRemote {
		return ""
	}
	return newSSHSession()
}

// stop 关掉终端。远端会话要接着跑时不发 Ctrl-C，那会打断里面的 Agent。
func (t *WorkspaceTerminal) stop(timeout time.Duration, keepRemote bool) {
	if keepRemote && t.RemoteSession != "" {
		_ = t.PTY.Hangup()
		return
	}
	_ = t.PTY.StopGraceful(timeout)
}

// restoreSSH 重建一个 SSH 工作区：升级交接里有的终端接回原进程，其余的重新连接。
func (m *WorkspaceManager) restoreSSH(pw PersistedWorkspace, adopt *adoption) bool {
	w := &Workspace{
		ID: pw.ID, Name: pw.Name, Kind: WorkspaceKindSSH, Dir: pw.Dir, Agent: pw.Agent,
		SSHHost: pw.SSHHost, RemoteDir: pw.RemoteDir, RemoteRepo: pw.RemoteRepo, Branch: pw.Branch, KeepRemote: pw.KeepRemote,
		CreatedAt: pw.CreatedAt, customName: pw.CustomName, statusText: pw.StatusText, Epoch: max(pw.Epoch, 1), ReviewState: ReviewNone,
	}
	if w.Agent == "" {
		w.Agent = "shell"
	}
	if pw.ReviewState == ReviewApproved || pw.ReviewState == ReviewRejected {
		w.ReviewState, w.ReviewNote = pw.ReviewState, pw.ReviewNote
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
			argv, err := m.sshTerminal(w, pt.ID, pt.RemoteSession).command()
			if err != nil {
				return nil, err
			}
			// 用关掉前的窗口大小，重放的内容才不会按别的宽度折行。
			cols, rows := defaultCols, defaultRows
			if pt.Cols > 0 && pt.Rows > 0 {
				cols, rows = pt.Cols, pt.Rows
			}
			return pty.Spawn(pw.Dir, m.workspaceEnv(nil, pw.ID, pt.ID, w.Epoch), cols, rows, argv)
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
			ID: pt.ID, Role: role, Title: pt.Title, InitialDir: pw.Dir, PTY: ps, RemoteSession: pt.RemoteSession,
			spawnEpoch: w.Epoch, lastState: AgentStateIdle, CreatedAt: pt.CreatedAt,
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
