package engine

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// PersistedDaemonState 描述 daemon 重启恢复所需的完整工作区与终端快照。
type PersistedDaemonState struct {
	Version    int                  `json:"version"`
	SavedAt    time.Time            `json:"saved_at"`
	Workspaces []PersistedWorkspace `json:"workspaces"`
}

// PersistedWorkspace 保存单个工作区的持久元数据。
type PersistedWorkspace struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	CustomName     bool                `json:"custom_name,omitempty"`
	Kind           string              `json:"kind"`
	Dir            string              `json:"dir"`
	Cwd            string              `json:"cwd,omitempty"`
	RepoRoot       string              `json:"repo_root,omitempty"`
	Branch         string              `json:"branch,omitempty"`
	BaseBranch     string              `json:"base_branch,omitempty"`
	Agent          string              `json:"agent"`
	SSHHost        string              `json:"ssh_host,omitempty"`
	RemoteDir      string              `json:"remote_dir,omitempty"`
	RemoteRepo     string              `json:"remote_repo,omitempty"`
	KeepRemote     bool                `json:"keep_remote,omitempty"`
	Epoch          int                 `json:"epoch"`
	StatusText     string              `json:"status_text,omitempty"`
	ReviewState    string              `json:"review_state,omitempty"`
	ReviewNote     string              `json:"review_note,omitempty"`
	AgentSessionID string              `json:"agent_session_id,omitempty"`
	ResumeAgent    string              `json:"resume_agent,omitempty"`
	CreatedAt      time.Time           `json:"created_at"`
	Terminals      []PersistedTerminal `json:"terminals,omitempty"`
	Review         *reviewState        `json:"review,omitempty"` // 审查循环，可能已经结束
}

// PersistedTerminal 保存工作区内单个终端窗格/标签页的持久元数据。
type PersistedTerminal struct {
	ID             string    `json:"id"`
	Role           string    `json:"role"`
	Title          string    `json:"title"`
	Dir            string    `json:"dir,omitempty"`
	AgentSessionID string    `json:"agent_session_id,omitempty"`
	ResumeAgent    string    `json:"resume_agent,omitempty"`
	PermissionMode string    `json:"permission_mode,omitempty"`
	ReviewLoop     string    `json:"review_loop,omitempty"`    // 是审查方时，属于哪个审查循环
	RemoteSession  string    `json:"remote_session,omitempty"` // 仅 ssh 工作区：断线后保留的远端会话
	Cols           int       `json:"cols,omitempty"`           // 仅 ssh 工作区：窗口大小
	Rows           int       `json:"rows,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// terminalDir 返回恢复终端 pt 时用的目录：它自己的还在就用，否则用工作区的。
func (pw PersistedWorkspace) terminalDir(pt PersistedTerminal) string {
	if isDirUsable(pt.Dir) {
		return pt.Dir
	}
	return pw.Dir
}

// DefaultDaemonStatePath 返回对应 listenAddr 的 daemon 持久化状态文件路径。
func DefaultDaemonStatePath(listenAddr string) string {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	addr := strings.TrimSpace(listenAddr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimSuffix(addr, "/")
	repl := strings.NewReplacer(":", "_", "/", "_", "\\", "_", " ", "_")
	name := repl.Replace(addr)
	if name == "" {
		name = "default"
	}
	return filepath.Join(dir, "hivetty", "daemon-"+name+".json")
}

// SetStatePath 配置 daemon 持久化状态文件路径；传空禁用持久化。
func (m *WorkspaceManager) SetStatePath(path string) {
	m.mu.Lock()
	m.statePath = strings.TrimSpace(path)
	m.mu.Unlock()
}

// StatePath 返回当前配置的持久化状态文件路径。
func (m *WorkspaceManager) StatePath() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statePath
}

func (m *WorkspaceManager) snapshotState() PersistedDaemonState {
	list := m.List()
	out := PersistedDaemonState{
		Version:    1,
		SavedAt:    time.Now(),
		Workspaces: make([]PersistedWorkspace, 0, len(list)),
	}
	for _, s := range list {
		liveCwd := s.EffectiveDir()
		s.mu.Lock()
		pw := PersistedWorkspace{
			ID:          s.ID,
			Name:        s.Name,
			CustomName:  s.customName,
			Kind:        s.Kind,
			Dir:         s.Dir,
			Cwd:         liveCwd,
			RepoRoot:    s.RepoRoot,
			Branch:      s.Branch,
			BaseBranch:  s.BaseBranch,
			Agent:       s.Agent,
			SSHHost:     s.SSHHost,
			RemoteDir:   s.RemoteDir,
			RemoteRepo:  s.RemoteRepo,
			KeepRemote:  s.KeepRemote,
			Epoch:       s.Epoch,
			StatusText:  s.statusText,
			ReviewState: s.ReviewState,
			ReviewNote:  s.ReviewNote,
			CreatedAt:   s.CreatedAt,
			Review:      s.review,
		}
		terms := append([]*WorkspaceTerminal(nil), s.terminals...)
		for i, t := range terms {
			tDir := ""
			if t.PTY != nil && s.Kind != WorkspaceKindSSH {
				tDir = strings.TrimSpace(t.PTY.Cwd())
			}
			if tDir == "" {
				tDir = t.InitialDir
			}
			if tDir == "" {
				tDir = s.Dir
			}
			sid := t.AgentSessionID
			rAg := t.ResumeAgent
			permMode := t.PermissionMode // 只跟着 hook 报来的会话走，从屏幕上认出来的会话没有
			if sid == "" && t.PTY != nil && s.Kind != WorkspaceKindSSH {
				if exAg, exID := ExtractAgentSessionID(stripANSI(t.PTY.Scrollback())); exID != "" {
					sid = exID
					rAg = exAg
				}
			}
			if rAg == "" && sid != "" {
				if SupportsNativeResume(s.Agent) {
					rAg = s.Agent
				} else if SupportsNativeResume(t.detectedAgent) {
					rAg = t.detectedAgent
				} else if SupportsNativeResume(t.hookAgent) {
					rAg = t.hookAgent
				}
			}
			if i == 0 && sid != "" {
				pw.AgentSessionID = sid
				pw.ResumeAgent = rAg
			}
			cols, rows := 0, 0
			if t.PTY != nil && s.Kind == WorkspaceKindSSH {
				cols, rows = t.PTY.Size()
			}
			role := t.Role
			if role == TerminalRoleDev {
				role = "shell" // 重新启动后不自己把命令再跑一遍；交接时由 HandoffTerminal.DevID 带过去
			}
			pw.Terminals = append(pw.Terminals, PersistedTerminal{
				ID:             t.ID,
				Role:           role,
				Title:          t.Title,
				Dir:            tDir,
				AgentSessionID: sid,
				ResumeAgent:    rAg,
				PermissionMode: permMode,
				ReviewLoop:     t.reviewLoop,
				RemoteSession:  t.RemoteSession,
				Cols:           cols,
				Rows:           rows,
				CreatedAt:      t.CreatedAt,
			})
		}
		s.mu.Unlock()
		out.Workspaces = append(out.Workspaces, pw)
	}
	return out
}

// SaveState 将当前全部工作区与终端元数据原子写入 statePath。
func (m *WorkspaceManager) SaveState() error {
	path := m.StatePath()
	if path == "" {
		return nil
	}
	snap := m.snapshotState()
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicWriteFile(path, raw, 0o600)
}

func (m *WorkspaceManager) saveStateBestEffort() {
	if m.StatePath() == "" {
		return
	}
	if err := m.SaveState(); err != nil {
		log.Printf("hivettyd: 保存状态失败: %v", err)
	}
}

func isDirUsable(dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

func (m *WorkspaceManager) resolveAgentForRestore(name string) Agent {
	if ag, ok := m.lookupAgent(name); ok && ag.Available() {
		return ag
	}
	if ag, ok := m.lookupAgent(name); ok && name == "demo" {
		return ag
	}
	if sh, ok := m.lookupAgent("shell"); ok {
		return sh
	}
	shBin := DefaultShell()
	return Agent{Name: "shell", Bin: shBin, Interactive: ShellInteractiveArgs(shBin)}
}

// Restore 从 statePath 读取持久化的工作区并重建存活 PTY（支持原生 Claude/Codex/OpenCode session resume）。
func (m *WorkspaceManager) Restore() (int, error) {
	path := m.StatePath()
	if path == "" {
		return 0, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	var st PersistedDaemonState
	if err := json.Unmarshal(raw, &st); err != nil {
		return 0, err
	}
	return m.restoreState(st, nil)
}

// restoreState 按持久化状态重建工作区。adopt 非空时（daemon 升级交接），
// 交接里有的终端直接接回仍在运行的进程，其余的照常重新启动。
func (m *WorkspaceManager) restoreState(st PersistedDaemonState, adopt *adoption) (int, error) {
	restored := 0
	var looped []*Workspace
	reviewers, lost := m.reviewerStarts(st, adopt), map[string]error{} // lost 是恢复不了的审查方，按工作区记
	for _, pw := range st.Workspaces {
		// 目录没了的工作区不恢复。但升级交接里它的终端还活着（多半早就 cd 去了别处），那就照样接回来：
		// 跳过它，里面的会话就会被当成没地方放的结束掉。
		if strings.TrimSpace(pw.ID) == "" || !isDirUsable(pw.Dir) && !adopt.holds(pw.ID) {
			continue
		}
		m.mu.Lock()
		_, dup := m.workspaces[pw.ID]
		if !dup && pw.Kind == WorkspaceKindWorktree {
			cleanDir := filepath.Clean(pw.Dir)
			for _, live := range m.workspaces {
				if live.Kind == WorkspaceKindWorktree && filepath.Clean(live.Dir) == cleanDir {
					dup = true
					break
				}
			}
		}
		m.mu.Unlock()
		if dup {
			continue
		}
		if pw.Kind == WorkspaceKindSSH {
			if m.restoreSSH(pw, adopt) {
				restored++
			}
			continue
		}

		wsOrch := m.orch
		if pw.RepoRoot != "" && isDirUsable(pw.RepoRoot) {
			if custom, oerr := New(pw.RepoRoot); oerr == nil {
				wsOrch = custom
			}
		} else if root, ok := DetectMainGitRoot(pw.Dir); ok {
			if custom, oerr := New(root); oerr == nil {
				wsOrch = custom
			}
		}

		kind := pw.Kind
		if kind != WorkspaceKindLocal && kind != WorkspaceKindWorktree {
			kind = WorkspaceKindLocal
		}
		ag := m.resolveAgentForRestore(pw.Agent)
		baseArgv, baseEnv := buildInteractiveCommand(ag, pw.Name, DefaultShell())

		epoch := pw.Epoch
		if epoch < 1 {
			epoch = 1
		}
		reviewState := pw.ReviewState
		if reviewState == "" {
			reviewState = ReviewNone
		}

		// 解析主终端持久化信息
		var mainPT *PersistedTerminal
		for i := range pw.Terminals {
			if pw.Terminals[i].ID == MainTerminalID {
				mainPT = &pw.Terminals[i]
				break
			}
		}
		mainDir := pw.Dir
		if kind == WorkspaceKindLocal {
			if mainPT != nil && isDirUsable(mainPT.Dir) {
				mainDir = mainPT.Dir
			} else if isDirUsable(pw.Cwd) {
				mainDir = pw.Cwd
			}
		}
		if !isDirUsable(mainDir) { // 只有别的终端还活着、主终端要重新启动时才用得上
			if mainDir, _ = os.UserHomeDir(); isDirUsable(pw.RepoRoot) {
				mainDir = pw.RepoRoot
			}
		}
		mainTitle := pw.Agent
		if mainPT != nil && strings.TrimSpace(mainPT.Title) != "" {
			mainTitle = mainPT.Title
		}
		mainCreated := pw.CreatedAt
		if mainPT != nil && !mainPT.CreatedAt.IsZero() {
			mainCreated = mainPT.CreatedAt
		}
		if mainCreated.IsZero() {
			mainCreated = time.Now()
		}

		mainSID := pw.AgentSessionID
		mainResumeAg := pw.ResumeAgent
		mainPermMode := ""
		if mainPT != nil {
			if mainPT.AgentSessionID != "" {
				mainSID = mainPT.AgentSessionID
				mainPermMode = mainPT.PermissionMode
			}
			if mainPT.ResumeAgent != "" {
				mainResumeAg = mainPT.ResumeAgent
			}
		}
		if mainResumeAg == "" && SupportsNativeResume(pw.Agent) {
			mainResumeAg = pw.Agent
		}

		spawnArgv, spawnEnv := baseArgv, baseEnv
		mainResumed := false
		if mainSID != "" && SupportsNativeResume(mainResumeAg) {
			if rAg, ok := m.lookupAgent(mainResumeAg); ok && rAg.Available() {
				spawnArgv, spawnEnv = buildResumeInteractiveCommand(rAg, pw.Name, mainSID, mainPermMode, DefaultShell())
				mainResumed = true
			}
		}

		mainEnv := m.workspaceEnv(spawnEnv, pw.ID, MainTerminalID, epoch)
		ps, mainHT, err := adopt.sessionFor(pw.ID, MainTerminalID, func() (*pty.Session, error) {
			return pty.Spawn(mainDir, mainEnv, defaultCols, defaultRows, spawnArgv)
		})
		if err != nil {
			log.Printf("hivettyd: 恢复工作区 %s 主终端失败: %v", pw.ID, err)
			continue
		}

		branch := pw.Branch
		_, initDirty := wsOrch.BranchStatus(mainDir)
		if kind == WorkspaceKindLocal {
			if curBr, dirty := wsOrch.BranchStatus(mainDir); curBr != "" {
				branch = curBr
				initDirty = dirty
			}
		}

		mainTerm := &WorkspaceTerminal{
			ID:             MainTerminalID,
			Role:           "agent",
			Title:          mainTitle,
			InitialDir:     mainDir,
			PTY:            ps,
			AgentSessionID: mainSID,
			ResumeAgent:    mainResumeAg,
			PermissionMode: mainPermMode,
			Resumed:        mainResumed,
			spawnEpoch:     epoch,
			lastState:      AgentStateIdle,
			CreatedAt:      mainCreated,
		}
		mainHT.applyTo(mainTerm)

		w := &Workspace{
			ID:          pw.ID,
			Name:        pw.Name,
			Kind:        kind,
			Branch:      branch,
			BaseBranch:  pw.BaseBranch,
			RepoRoot:    pw.RepoRoot,
			Dir:         pw.Dir,
			Agent:       pw.Agent,
			CreatedAt:   pw.CreatedAt,
			orch:        wsOrch,
			customName:  pw.CustomName,
			statusText:  pw.StatusText,
			Epoch:       epoch,
			ReviewState: reviewState,
			ReviewNote:  pw.ReviewNote,
			argv:        baseArgv,
			env:         baseEnv,
			dirBranchCache: map[string]cachedBranchEntry{
				mainDir: {branch: branch, dirty: initDirty, at: time.Now()},
			},
			terminals: []*WorkspaceTerminal{mainTerm},
		}

		// 恢复辅助终端，保持原本 tid 与各自工作目录
		reviewerAdopted := false
		for _, pt := range pw.Terminals {
			if pt.ID == "" || pt.ID == MainTerminalID {
				continue
			}
			auxDir := pw.terminalDir(pt)
			role := pt.Role
			if role != "agent" && role != "shell" {
				role = "shell"
			}
			var auxCmd, auxEnv []string
			auxResumed := false
			if pt.AgentSessionID != "" && SupportsNativeResume(pt.ResumeAgent) {
				if rAg, ok := m.lookupAgent(pt.ResumeAgent); ok && rAg.Available() {
					auxCmd, auxEnv = buildResumeInteractiveCommand(rAg, pw.Name, pt.AgentSessionID, pt.PermissionMode, DefaultShell())
					auxResumed = true
				}
			}
			if len(auxCmd) == 0 {
				if role == "agent" {
					auxCmd = append([]string(nil), baseArgv...)
					auxEnv = baseEnv
				} else {
					sh := DefaultShell()
					auxCmd = append([]string{sh}, ShellInteractiveArgs(sh)...)
				}
			}
			if pt.ReviewLoop != "" {
				auxEnv = nil // 和第一次启动一样，不带续接命令的环境变量
			}
			auxSpawnEnv := m.workspaceEnv(auxEnv, pw.ID, pt.ID, epoch)
			auxPS, auxHT, aerr := adopt.sessionFor(pw.ID, pt.ID, func() (*pty.Session, error) {
				if pt.ReviewLoop != "" {
					// 普通的续接命令不带只读参数。做不到只读就不启动，也不能换成 Shell：循环会往里贴话。
					if auxCmd, err = reviewers[terminalKey(pw.ID, pt.ID)](); err != nil {
						return nil, err
					}
				}
				return pty.Spawn(auxDir, auxSpawnEnv, defaultCols, defaultRows, auxCmd)
			})
			if aerr != nil {
				log.Printf("hivettyd: 恢复终端 %s/%s 失败: %v", pw.ID, pt.ID, aerr)
				if pw.Review != nil && pt.ID == pw.Review.ReviewerTID {
					lost[pw.ID] = aerr
				}
				continue
			}
			auxCreated := pt.CreatedAt
			if auxCreated.IsZero() {
				auxCreated = time.Now()
			}
			auxTitle := pt.Title
			if auxTitle == "" {
				auxTitle = role
			}
			auxTerm := &WorkspaceTerminal{
				ID:             pt.ID,
				Role:           role,
				Title:          auxTitle,
				InitialDir:     auxDir,
				PTY:            auxPS,
				AgentSessionID: pt.AgentSessionID,
				ResumeAgent:    pt.ResumeAgent,
				PermissionMode: pt.PermissionMode,
				Resumed:        auxResumed,
				reviewLoop:     pt.ReviewLoop,
				spawnEpoch:     epoch,
				lastState:      AgentStateIdle,
				CreatedAt:      auxCreated,
			}
			auxHT.applyTo(auxTerm)
			w.terminals = append(w.terminals, auxTerm)
			reviewerAdopted = reviewerAdopted || pt.ReviewLoop != "" && auxHT != nil
		}
		adopt.applyWorkspace(w)
		w.review = restoredReview(pw.Review, mainHT != nil && reviewerAdopted)

		m.mu.Lock()
		m.workspaces[w.ID] = w
		m.mu.Unlock()
		for _, tm := range w.terminals {
			m.watchTerminalExit(w, tm)
		}
		if sp := w.main().PTY; w.setup != nil && sp.Setup().Phase == "" && !sp.AgentRunning() {
			w.setup = nil // 终端没接回来，新起的那个直接就是 Agent
		}
		if w.setup != nil || (w.pending != nil && w.main().PTY.Setup().Phase != pty.SetupFailed) {
			go m.superviseLaunch(w, w.main().PTY) // 交接时还没启动完的接着跟
		}
		if w.review != nil {
			looped = append(looped, w)
		}
		restored++
	}

	// 全部恢复完才开始跟循环：它走一步就存盘，早了会把还没恢复的工作区从状态文件里丢掉。
	for _, w := range looped {
		// 没有审查方就走不下去了，要说清楚为什么恢复不了。
		if err := lost[w.ID]; err != nil && m.endReview(w, err.Error()) {
			_, _ = m.Notify(w.ID, "审查", err.Error())
		}
		m.superviseReview(w, w.review.ID)
	}
	if restored > 0 {
		m.ensureWatcher()
	}
	return restored, nil
}
