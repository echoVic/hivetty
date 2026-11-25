package engine

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// 工作区类型、运行状态与评审状态常量。
const (
	WorkspaceKindLocal    = "local"    // 直接在目录里开终端，不建 worktree
	WorkspaceKindWorktree = "worktree" // 独立 git worktree + 分支

	AgentStateWorking = "working"
	AgentStateBlocked = "blocked"
	AgentStateIdle    = "idle"
	AgentStateExited  = "exited"

	ReviewNone     = "none"
	ReviewApproved = "approved"
	ReviewRejected = "rejected"
	ReviewMerged   = "merged"

	// MainTerminalID 是工作区主终端的固定 ID（兼容 /terminals/agent/ws）。
	MainTerminalID = "agent"
)

// ErrNotApproved 表示工作区尚未评审通过，不允许合并（合并闸永远在人）。
var ErrNotApproved = errors.New("engine: 工作区尚未评审通过，不能合并")

// StateReason 解释一次 agent_state 判定的依据（供 GUI 悬停查看）。
type StateReason struct {
	Source string    `json:"source"` // "hook" | "heuristic" | "process"
	Rule   string    `json:"rule,omitempty"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

// WorkspaceTerminal 是工作区里的一个 PTY 终端。
type WorkspaceTerminal struct {
	ID        string
	Role      string // "agent" | "shell"
	Title     string
	PTY       *pty.Session
	Gen       int // 主终端每次重启 +1，客户端据此重连
	CreatedAt time.Time
}

// SendBackComment 是评审时挂在 diff 某行上的批注。
type SendBackComment struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Side    string `json:"side,omitempty"` // "old" | "new"
	Snippet string `json:"snippet,omitempty"`
	Body    string `json:"body"`
}

// TerminalInfo 是终端的只读快照。
type TerminalInfo struct {
	ID        string
	Role      string
	Title     string
	Cwd       string
	Branch    string
	Dirty     bool
	LiveTitle string
	Alive     bool
	ExitCode  int
	Gen       int
	Cols      int
	Rows      int
}

// DirEntry 记录工作区里各窗格聚合去重后的目录、Git 分支与脏状态。
type DirEntry struct {
	Cwd    string `json:"cwd"`
	Branch string `json:"branch,omitempty"`
	Dirty  bool   `json:"dirty,omitempty"`
}

// WorkspaceNotification 表示工作区收到的一条最近通知（OSC 9/777、Bell、blocked 确认或 CLI 推送）。
type WorkspaceNotification struct {
	Title string    `json:"title,omitempty"`
	Body  string    `json:"body"`
	At    time.Time `json:"at"`
}

// WorkspaceInfo 是工作区的只读快照（可安全复制，供 API/GUI 使用）。
type WorkspaceInfo struct {
	ID, Name, Kind, Branch, Dir, Agent string
	RepoRoot                           string
	BaseBranch                         string
	Cwd                                string
	Dirty                              bool
	DiffAdd                            int
	DiffDel                            int
	DiffFiles                          int
	DirEntries                         []DirEntry
	Ports                              []int
	StatusText                         string
	UnreadCount                        int
	LastNotify                         *WorkspaceNotification
	Epoch                              int
	ReviewState, ReviewNote            string
	AgentState                         string
	ActiveCmd                          string
	DetectedAgent                      string
	StateReason                        StateReason
	Terminals                          []TerminalInfo
	Alive                              bool
	ExitCode                           int
	CreatedAt                          time.Time
}

type cachedBranchEntry struct {
	branch string
	dirty  bool
	at     time.Time
}

// Workspace 是一个终端工作区：目录（项目目录或 worktree）+ 一个主终端 + 若干辅助终端 + 评审状态。
// ID/Kind/Dir/Agent/CreatedAt 创建后不变；Name/Branch 及动态元数据由 mu 保护，请用 Info() 读取。
type Workspace struct {
	ID         string
	Name       string
	Kind       string
	Branch     string
	BaseBranch string
	RepoRoot   string
	Dir        string
	Agent      string
	CreatedAt  time.Time

	orch *Orchestrator

	mu          sync.Mutex
	customName  bool
	statusText  string
	unread      int
	lastNotify  *WorkspaceNotification
	Epoch       int
	ReviewState string
	ReviewNote  string
	terminals   []*WorkspaceTerminal
	argv        []string
	env         []string

	dirBranchCache  map[string]cachedBranchEntry
	cachedPorts     []int
	cachedPortsAt   time.Time
	portsRefreshing bool
	cachedDiffStat  DiffStat
	cachedDiffDir   string
	cachedDiffAt    time.Time
	diffRefreshing  bool
	detectedAgent   string
	activeCmd       string

	hookState string
	hookEpoch int
	hookAt    time.Time
	hookInfo  string
	hookAgent string
}

// WorkspaceManager 管理工作区的生命周期。
type WorkspaceManager struct {
	mu          sync.Mutex
	workspaces  map[string]*Workspace
	orch        *Orchestrator
	agents      map[string]Agent
	order       []string
	daemonAddr  string
	shimDir     string
	shimsSynced bool
}

// SetDaemonAddr 记录 daemon 对外 HTTP 地址，用于向新建 PTY 注入 HIVETTY_ADDR 环境变量。
func (m *WorkspaceManager) SetDaemonAddr(addr string) {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimSuffix(addr, "/")
	m.mu.Lock()
	m.daemonAddr = addr
	m.mu.Unlock()
}

// DaemonAddr 返回当前记录的 daemon HTTP 地址。
func (m *WorkspaceManager) DaemonAddr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.daemonAddr
}

// SetShimDir 指定运行时 PATH shim 目录（主要用于测试隔离；空则使用 DefaultShimDir）。
func (m *WorkspaceManager) SetShimDir(dir string) {
	m.mu.Lock()
	m.shimDir = strings.TrimSpace(dir)
	m.shimsSynced = false
	m.mu.Unlock()
}

func isGoTestProcess() bool {
	if len(os.Args) > 0 && strings.HasSuffix(filepath.Base(os.Args[0]), ".test") {
		return true
	}
	if exe, err := os.Executable(); err == nil && strings.HasSuffix(filepath.Base(exe), ".test") {
		return true
	}
	return false
}

func (m *WorkspaceManager) ensureShimDir() string {
	m.mu.Lock()
	dir := m.shimDir
	synced := m.shimsSynced
	m.mu.Unlock()

	if synced && dir != "" {
		return dir
	}
	if dir == "" && isGoTestProcess() {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("hivetty-test-shims-%d", os.Getpid()))
	}
	prepared, err := PrepareRuntimeShims(dir, "")
	if err != nil {
		return ""
	}
	m.mu.Lock()
	m.shimDir = prepared
	m.shimsSynced = true
	m.mu.Unlock()
	return prepared
}

func (m *WorkspaceManager) workspaceEnv(base []string, wid, tid string, epoch int) []string {
	env := make([]string, 0, len(base)+6)
	env = append(env, base...)
	if addr := m.DaemonAddr(); addr != "" {
		env = append(env, "HIVETTY_ADDR="+addr)
	}
	if shimDir := m.ensureShimDir(); shimDir != "" {
		env = append(env, "HIVETTY_BIN_DIR="+shimDir)
	}
	if wid != "" {
		env = append(env, "HIVETTY_WORKSPACE_ID="+wid)
	}
	if tid != "" {
		env = append(env, "HIVETTY_TERMINAL_ID="+tid)
	}
	if epoch > 0 {
		env = append(env, fmt.Sprintf("HIVETTY_EPOCH=%d", epoch))
	}
	env = append(env, "TERM_PROGRAM=hivetty")
	return env
}

// NewWorkspaceManager 创建工作区管理器。
func NewWorkspaceManager(orch *Orchestrator, agents []Agent) *WorkspaceManager {
	m := &WorkspaceManager{
		workspaces: make(map[string]*Workspace),
		orch:       orch,
		agents:     make(map[string]Agent, len(agents)),
	}
	for _, a := range agents {
		if _, dup := m.agents[a.Name]; !dup {
			m.order = append(m.order, a.Name)
		}
		m.agents[a.Name] = a
	}
	return m
}

// Orchestrator 返回底层编排器。
func (m *WorkspaceManager) Orchestrator() *Orchestrator { return m.orch }

// Agents 返回注册表（按注册顺序）的只读视图。
func (m *WorkspaceManager) Agents() []AgentInfo {
	out := make([]AgentInfo, 0, len(m.order))
	for _, n := range m.order {
		a := m.agents[n]
		out = append(out, a.Info())
	}
	return out
}

// CreateWorkspaceRequest 是创建工作区的入参。
type CreateWorkspaceRequest struct {
	Name       string
	Agent      string
	Branch     string
	BaseBranch string // worktree 基础分支（空则自动探测仓库默认主分支）
	Prompt     string
	Kind       string // "local" | "worktree"；空则 shell 为 local，其余为 worktree
	Dir        string // 可选工作目录（local 与 worktree 均支持直接指定任意项目路径，空则回退 repoDir）
}

const (
	defaultCols = 120
	defaultRows = 30
)

func bracketedPaste(text string) []byte {
	return []byte("\x1b[200~" + text + "\x1b[201~")
}

const agentKeepShellScript = `trap ':' INT
sh_bin="$1"; ag_name="$2"; shift 2
"$@"
ec=$?
printf '\033[?9;1000;1002;1003;1004;1005;1006;1015;1016l\033[=0;1u\033[>4;0m\033[?25h\r\n\033[2m[%s 已退出 (code=%d) · 已回到交互式 Shell，输入 exit 可结束终端]\033[0m\r\n' "$ag_name" "$ec"
if [ -n "${HIVETTY_FALLBACK_ZDOTDIR:-}" ]; then
  if [ "${ZDOTDIR+x}" = "x" ]; then
    export HIVETTY_ORIG_ZDOTDIR="$ZDOTDIR"
  fi
  export ZDOTDIR="$HIVETTY_FALLBACK_ZDOTDIR"
  unset HIVETTY_FALLBACK_ZDOTDIR
fi
case "${sh_bin##*/}" in
  zsh|bash|fish) exec "$sh_bin" -l ;;
  *) exec "$sh_bin" ;;
esac`

func buildInteractiveCommand(ag Agent, wsName, shellBin string) ([]string, []string) {
	env := append([]string{}, ag.Env...)
	baseArgv := make([]string, 0, 1+len(ag.Interactive)+1)
	baseArgv = append(baseArgv, ag.Bin)
	baseArgv = append(baseArgv, ag.Interactive...)
	if ag.Name == "demo" {
		baseArgv = append(baseArgv, wsName)
		env = append(env, "HIVETTY_DEMO_INTERACTIVE=1")
	}
	if !ag.KeepShell {
		return baseArgv, env
	}
	if shellBin == "" {
		shellBin = DefaultShell()
	}
	if filepath.Base(shellBin) == "zsh" {
		env = append(env, "HIVETTY_PREPARE_ZSH=1")
	}
	argv := make([]string, 0, 5+len(baseArgv))
	argv = append(argv, "/bin/sh", "-c", agentKeepShellScript, "_", shellBin, ag.Name)
	argv = append(argv, baseArgv...)
	return argv, env
}

// Create 创建工作区并启动主终端。
func (m *WorkspaceManager) Create(req CreateWorkspaceRequest) (*Workspace, error) {
	ag, ok := m.agents[req.Agent]
	if !ok {
		return nil, fmt.Errorf("未知 agent %q", req.Agent)
	}
	kind := req.Kind
	switch kind {
	case "":
		if req.Agent == "shell" {
			kind = WorkspaceKindLocal
		} else {
			kind = WorkspaceKindWorktree
		}
	case WorkspaceKindLocal, WorkspaceKindWorktree:
	default:
		return nil, fmt.Errorf("未知工作区类型 %q（可选 local / worktree）", kind)
	}

	id := NewTaskID("ws")
	var dir, branch, repoRoot, baseBranch string
	wsOrch := m.orch
	reqDir := ExpandHomePath(req.Dir)
	if reqDir != "" {
		reqDir = filepath.Clean(reqDir)
	}
	switch kind {
	case WorkspaceKindLocal:
		if reqDir != "" {
			dir = reqDir
			st, err := os.Stat(dir)
			if err != nil || !st.IsDir() {
				return nil, fmt.Errorf("工作目录 %s 不存在或不是目录", dir)
			}
		} else {
			dir = m.orch.RepoDir()
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
		if root, ok := DetectMainGitRoot(dir); ok {
			repoRoot = root
			baseBranch = DetectDefaultBranch(root)
			if root != m.orch.RepoDir() {
				if customOrch, oerr := New(root); oerr == nil {
					wsOrch = customOrch
				}
			}
		}
		branch = wsOrch.CurrentBranch(dir)
	default:
		targetDir := reqDir
		if targetDir == "" {
			targetDir = m.orch.RepoDir()
		} else {
			st, err := os.Stat(targetDir)
			if err != nil || !st.IsDir() {
				return nil, fmt.Errorf("工作目录 %s 不存在或不是目录", targetDir)
			}
		}
		if root, ok := DetectMainGitRoot(targetDir); ok {
			repoRoot = root
			if root != m.orch.RepoDir() {
				customOrch, oerr := New(root)
				if oerr != nil {
					return nil, oerr
				}
				wsOrch = customOrch
			}
		} else {
			// 只允许在默认空目录里初始化演示仓库；绝不对用户已有的非 git 目录 git init。
			if targetDir != m.orch.RepoDir() {
				return nil, fmt.Errorf("%s 不是 git 仓库，无法创建 worktree 工作区（请改用本地目录工作区）", targetDir)
			}
			if entries, err := os.ReadDir(m.orch.RepoDir()); err == nil && len(entries) > 0 {
				return nil, fmt.Errorf("%s 不是 git 仓库，无法创建 worktree 工作区（请改用本地目录工作区）", m.orch.RepoDir())
			}
			repoRoot = m.orch.RepoDir()
		}
		baseBranch = strings.TrimSpace(req.BaseBranch)
		if baseBranch == "" {
			if wsOrch.IsGitRepo() {
				baseBranch = wsOrch.DefaultBranch()
			} else {
				baseBranch = "main"
			}
		}
		branch = req.Branch
		if branch == "" {
			branch = "feat/" + id
		}
		taskName := strings.TrimSpace(req.Name)
		if taskName == "" {
			taskName = req.Agent + " workspace"
		}
		tasks, err := wsOrch.CreateWorktrees([]TaskSpec{{ID: id, Name: taskName, Branch: branch, BaseBranch: baseBranch}})
		if err != nil {
			return nil, err
		}
		dir = tasks[0].Dir
		branch = tasks[0].Branch
	}

	name := strings.TrimSpace(req.Name)
	customName := true
	if name == "" {
		if req.Agent == "shell" {
			name = dirDisplayName(dir)
			customName = false
		} else {
			name = req.Agent + " workspace"
		}
	}

	// 交互模式：用 Agent.Interactive（claude/codex/opencode 默认空，直接跑 bin；KeepShell 时退出后回落交互式 Shell）。
	argv, env := buildInteractiveCommand(ag, name, DefaultShell())
	spawnEnv := m.workspaceEnv(env, id, MainTerminalID, 1)
	ps, err := pty.Spawn(dir, spawnEnv, defaultCols, defaultRows, argv)
	if err != nil {
		if kind == WorkspaceKindWorktree {
			_ = wsOrch.RemoveWorktree(dir)
		}
		return nil, fmt.Errorf("启动 agent PTY: %w", err)
	}

	now := time.Now()
	_, initDirty := wsOrch.BranchStatus(dir)
	w := &Workspace{
		ID: id, Name: name, Kind: kind, Branch: branch, BaseBranch: baseBranch, RepoRoot: repoRoot,
		Dir: dir, Agent: req.Agent,
		CreatedAt: now, orch: wsOrch, customName: customName,
		Epoch: 1, ReviewState: ReviewNone,
		argv: argv, env: env,
		dirBranchCache: map[string]cachedBranchEntry{
			dir: {branch: branch, dirty: initDirty, at: now},
		},
		terminals: []*WorkspaceTerminal{{
			ID: MainTerminalID, Role: "agent", Title: req.Agent, PTY: ps, CreatedAt: now,
		}},
	}
	m.mu.Lock()
	m.workspaces[id] = w
	m.mu.Unlock()

	// 预填 prompt：等终端就绪（首次输出后连续静默）再 bracketed paste，不自动回车。
	if req.Prompt != "" {
		go func() {
			if !ps.WaitForReady(1500*time.Millisecond, 20*time.Second) {
				log.Printf("workspace %s: 等待终端就绪超时，放弃注入 prompt", id)
				return
			}
			ps.Write(bracketedPaste(req.Prompt))
		}()
	}
	return w, nil
}

func dirDisplayName(dir string) string {
	base := filepath.Base(filepath.Clean(dir))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "shell"
	}
	return base
}

// Get 返回工作区。
func (m *WorkspaceManager) Get(id string) (*Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.workspaces[id]
	if !ok {
		return nil, fmt.Errorf("未知工作区 %s", id)
	}
	return w, nil
}

// List 按创建时间（再按 ID）稳定排序返回所有工作区。
func (m *WorkspaceManager) List() []*Workspace {
	m.mu.Lock()
	out := make([]*Workspace, 0, len(m.workspaces))
	for _, w := range m.workspaces {
		out = append(out, w)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// CloseAll 停止全部工作区的所有终端（daemon 退出、测试清理用）。
func (m *WorkspaceManager) CloseAll() {
	for _, w := range m.List() {
		for _, t := range w.Terminals() {
			_ = t.PTY.StopGraceful(300 * time.Millisecond)
		}
	}
}

// ── Workspace 方法 ──

func (s *Workspace) main() *WorkspaceTerminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminals[0]
}

// PTY 返回主终端的 PTY（兼容快捷访问）。
func (s *Workspace) PTY() *pty.Session { return s.main().PTY }

// Alive 返回主终端进程是否还活着。
func (s *Workspace) Alive() bool {
	exited, _ := s.PTY().Exited()
	return !exited
}

// ExitCode 返回主终端退出码（未退出为 0）。
func (s *Workspace) ExitCode() int {
	_, code := s.PTY().Exited()
	return code
}

// Terminals 返回终端列表快照（主终端在首位）。
func (s *Workspace) Terminals() []*WorkspaceTerminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*WorkspaceTerminal(nil), s.terminals...)
}

// Terminal 按 ID 查找终端；空 ID 与 "agent" 返回主终端。
func (s *Workspace) Terminal(tid string) (*WorkspaceTerminal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tid == "" || tid == MainTerminalID {
		return s.terminals[0], nil
	}
	for _, t := range s.terminals {
		if t.ID == tid {
			return t, nil
		}
	}
	return nil, fmt.Errorf("未知终端 %s", tid)
}

// ApplyHook 记录 agent 经 hook 上报的状态；epoch > 0 且与当前派活编号不符时整条丢弃。
func (s *Workspace) ApplyHook(epoch int, state, detail string) bool {
	switch state {
	case AgentStateWorking, AgentStateBlocked, AgentStateIdle:
	default:
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch > 0 && epoch != s.Epoch {
		return false
	}
	if epoch <= 0 {
		epoch = s.Epoch
	}
	s.hookState, s.hookEpoch, s.hookAt, s.hookInfo = state, epoch, time.Now(), detail
	return true
}

// ApplyHookEvent 处理完整的 HookEvent（支持 state 上报、agent 识别、通知、状态文案与已读控制）。
func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
	if ev.State != "" {
		switch ev.State {
		case AgentStateWorking, AgentStateBlocked, AgentStateIdle:
		default:
			return false, fmt.Errorf("hook 只能上报 working / blocked / idle，收到 %q", ev.State)
		}
	}
	s, err := m.Get(strings.TrimSpace(ev.WorkspaceID))
	if err != nil {
		return false, err
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev.Epoch > 0 && ev.Epoch != s.Epoch {
		return false, nil
	}
	if ev.State != "" {
		s.hookState = ev.State
		s.hookEpoch = s.Epoch
		s.hookAt = now
		s.hookInfo = strings.TrimSpace(ev.Detail)
		if ag := strings.TrimSpace(ev.Agent); ag != "" {
			s.hookAgent = ag
		} else if ev.State == AgentStateIdle && s.hookInfo == "" {
			s.hookAgent = ""
		}
	}
	if ev.ClearRead {
		s.unread = 0
	}
	if ev.ClearNotify {
		s.lastNotify = nil
	}
	if ev.StatusText != nil {
		s.statusText = strings.TrimSpace(*ev.StatusText)
	}
	if ev.Notify {
		title := strings.TrimSpace(ev.Title)
		body := strings.TrimSpace(ev.Body)
		if title != "" || body != "" {
			s.unread++
			s.lastNotify = &WorkspaceNotification{Title: title, Body: body, At: now}
		}
	}
	return true, nil
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b[=>78DEHMc]`)

	blockedRules = []struct{ match, reason string }{
		{"do you want to proceed?", "等待权限确认"},
		{"(y/n)", "等待是否确认"},
		{"[y/n]", "等待是否确认"},
		{"yes, i trust this folder", "等待信任目录确认"},
		{"❯ 1. yes", "等待在选项中确认"},
		{"allow once", "等待授权确认"},
		{"press enter to continue", "等待按回车继续"},
	}
)

// stripANSI 去掉 CSI/OSC 等终端转义序列并把回车规整为换行。
func stripANSI(b []byte) string {
	s := ansiRe.ReplaceAllString(string(b), "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// DetectState 判定终端里 agent/命令当前在做什么，并给出依据：
// 进程退出 > hook 上报 > 屏幕启发式（blocked）> 输出活跃度（working）> 前台子进程 > idle。
func (s *Workspace) DetectState() (string, StateReason) {
	now := time.Now()
	main := s.main()
	if exited, code := main.PTY.Exited(); exited {
		return AgentStateExited, StateReason{Source: "process", Detail: fmt.Sprintf("进程已退出 (code=%d)", code), At: now}
	}
	lastOut := main.PTY.LastOutputAt()

	s.mu.Lock()
	hs, he, hat, hinfo, epoch := s.hookState, s.hookEpoch, s.hookAt, s.hookInfo, s.Epoch
	activeCmd, detectedAgent := s.activeCmd, s.detectedAgent
	s.mu.Unlock()
	if hs != "" && he == epoch {
		valid := false
		switch hs {
		case AgentStateBlocked:
			valid = true
		case AgentStateWorking:
			valid = now.Sub(hat) < 5*time.Minute && (detectedAgent != "" || activeCmd != "" || s.Agent != "shell" || now.Sub(hat) < 10*time.Second)
		case AgentStateIdle:
			valid = lastOut.IsZero() || !lastOut.After(hat.Add(2*time.Second))
		}
		if valid {
			if hinfo == "" {
				hinfo = "agent 经 hook 上报"
			}
			return hs, StateReason{Source: "hook", Detail: hinfo, At: hat}
		}
	}

	var lines []string
	for _, l := range strings.Split(stripANSI(main.PTY.Tail(2048)), "\n") {
		if t := strings.TrimSpace(l); t != "" {
			lines = append(lines, strings.ToLower(t))
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	tail := strings.Join(lines, "\n")
	for _, r := range blockedRules {
		if strings.Contains(tail, r.match) {
			return AgentStateBlocked, StateReason{Source: "heuristic", Rule: r.match, Detail: "疑似" + r.reason, At: now}
		}
	}
	if !lastOut.IsZero() && now.Sub(lastOut) < 3*time.Second {
		return AgentStateWorking, StateReason{Source: "heuristic", Rule: "recent_output", Detail: "终端持续输出中", At: now}
	}
	if activeCmd != "" && activeCmd != detectedAgent && matchKnownAgentToken(activeCmd) == "" {
		return AgentStateWorking, StateReason{Source: "process", Detail: "运行中: " + activeCmd, At: now}
	}
	return AgentStateIdle, StateReason{Source: "heuristic", Rule: "no_output", Detail: "等待输入", At: now}
}

// EffectiveDir 返回工作区当前生效的工作目录（local 工作区优先取主终端实时 OSC 7 CWD）。
func (s *Workspace) EffectiveDir() string {
	if s.Kind == WorkspaceKindLocal {
		if cwd := s.main().PTY.Cwd(); cwd != "" {
			return cwd
		}
	}
	return s.Dir
}

func (s *Workspace) branchStatusCached(cwd string) (string, bool) {
	if cwd == "" || s.orch == nil {
		return "", false
	}
	s.mu.Lock()
	if s.dirBranchCache != nil {
		if ent, ok := s.dirBranchCache[cwd]; ok && time.Since(ent.at) <= 3*time.Second {
			s.mu.Unlock()
			return ent.branch, ent.dirty
		}
	}
	s.mu.Unlock()

	branch, dirty := s.orch.BranchStatus(cwd)
	now := time.Now()
	s.mu.Lock()
	if s.dirBranchCache == nil {
		s.dirBranchCache = make(map[string]cachedBranchEntry)
	}
	s.dirBranchCache[cwd] = cachedBranchEntry{branch: branch, dirty: dirty, at: now}
	s.mu.Unlock()
	return branch, dirty
}

// meaningfulTermTitle 过滤 shell 默认的 "user@host:path"、纯路径和通用 shell 名，只保留真实应用/任务标题。
func meaningfulTermTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	low := strings.ToLower(t)
	switch low {
	case "zsh", "-zsh", "bash", "-bash", "fish", "-fish", "sh", "-sh", "shell":
		return ""
	}
	if strings.Contains(t, "@") && strings.Contains(t, ":") {
		return ""
	}
	if strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~/") || t == "~" || strings.HasPrefix(t, "..") {
		return ""
	}
	return t
}

// Info 返回工作区的只读快照（含多窗格实时 CWD/Git 分支+脏状态/OSC 标题/监听端口/未读通知与 agent_state）。
func (s *Workspace) Info() WorkspaceInfo {
	liveCwd := s.EffectiveDir()

	s.mu.Lock()
	terms := append([]*WorkspaceTerminal(nil), s.terminals...)
	s.mu.Unlock()

	termInfos := make([]TerminalInfo, 0, len(terms))
	var rootPIDs []int
	for _, t := range terms {
		exited, code := t.PTY.Exited()
		cols, rows := t.PTY.Size()
		tCwd := t.PTY.Cwd()
		if tCwd == "" {
			tCwd = s.Dir
		}
		tTitle := t.PTY.Title()
		tBranch, tDirty := s.branchStatusCached(tCwd)
		if !exited {
			if pid := t.PTY.Pid(); pid > 0 {
				rootPIDs = append(rootPIDs, pid)
			}
		}
		termInfos = append(termInfos, TerminalInfo{
			ID: t.ID, Role: t.Role, Title: t.Title,
			Cwd: tCwd, Branch: tBranch, Dirty: tDirty, LiveTitle: tTitle,
			Alive: !exited, ExitCode: code, Gen: t.Gen, Cols: cols, Rows: rows,
		})
	}

	// 聚合该工作区所有活跃终端的 (Cwd, Branch, Dirty)，按 Cwd 去重保持顺序。
	seenDirs := make(map[string]struct{}, len(termInfos))
	var dirEntries []DirEntry
	hasAlive := false
	for _, ti := range termInfos {
		if ti.Alive {
			hasAlive = true
			break
		}
	}
	for i, ti := range termInfos {
		if hasAlive && !ti.Alive {
			continue
		}
		if !hasAlive && i > 0 {
			continue
		}
		if ti.Cwd == "" {
			continue
		}
		if _, ok := seenDirs[ti.Cwd]; ok {
			continue
		}
		seenDirs[ti.Cwd] = struct{}{}
		dirEntries = append(dirEntries, DirEntry{Cwd: ti.Cwd, Branch: ti.Branch, Dirty: ti.Dirty})
	}

	branch := s.Branch
	dirty := false
	if len(termInfos) > 0 {
		if s.Kind == WorkspaceKindLocal {
			branch = termInfos[0].Branch
			dirty = termInfos[0].Dirty
		} else {
			_, dirty = s.branchStatusCached(s.Dir)
		}
	}

	statDir := liveCwd
	if s.Kind == WorkspaceKindWorktree {
		statDir = s.Dir
	}
	statBase := s.BaseBranch

	s.mu.Lock()
	if s.Kind == WorkspaceKindLocal && !s.customName {
		smart := ""
		for _, ti := range termInfos {
			if ti.Alive {
				if mt := meaningfulTermTitle(ti.LiveTitle); mt != "" {
					smart = mt
					break
				}
			}
		}
		if smart != "" {
			s.Name = smart
		} else {
			s.Name = dirDisplayName(liveCwd)
		}
	}
	if len(rootPIDs) == 0 {
		s.cachedPorts = nil
		s.detectedAgent = ""
		s.activeCmd = ""
	} else if !s.portsRefreshing && (s.cachedPortsAt.IsZero() || time.Since(s.cachedPortsAt) > 2500*time.Millisecond) {
		s.portsRefreshing = true
		pidsCopy := append([]int(nil), rootPIDs...)
		go s.refreshRuntime(pidsCopy)
	}
	if branch == "" && s.Kind != WorkspaceKindWorktree {
		s.cachedDiffStat = DiffStat{}
		s.cachedDiffDir = statDir
		s.cachedDiffAt = time.Now()
	} else if s.Kind == WorkspaceKindLocal && !dirty && branch != "" && statBase != "" && branch == statBase {
		s.cachedDiffStat = DiffStat{}
		s.cachedDiffDir = statDir
		s.cachedDiffAt = time.Now()
	} else if !s.diffRefreshing && (s.cachedDiffAt.IsZero() || s.cachedDiffDir != statDir || time.Since(s.cachedDiffAt) > 4*time.Second) {
		s.diffRefreshing = true
		go s.refreshDiffStat(statDir, statBase)
	}
	var lastNotify *WorkspaceNotification
	if s.lastNotify != nil {
		cp := *s.lastNotify
		lastNotify = &cp
	}
	detAgent := s.detectedAgent
	if detAgent == "" {
		detAgent = s.hookAgent
	}
	info := WorkspaceInfo{
		ID: s.ID, Name: s.Name, Kind: s.Kind, Branch: branch, Dirty: dirty,
		RepoRoot: s.RepoRoot, BaseBranch: s.BaseBranch,
		DiffAdd: s.cachedDiffStat.Add, DiffDel: s.cachedDiffStat.Del, DiffFiles: s.cachedDiffStat.Files,
		Dir: s.Dir, Cwd: liveCwd, DirEntries: dirEntries, Agent: s.Agent,
		Ports:         append([]int(nil), s.cachedPorts...),
		StatusText:    s.statusText,
		UnreadCount:   s.unread,
		LastNotify:    lastNotify,
		ActiveCmd:     s.activeCmd,
		DetectedAgent: detAgent,
		Epoch:         s.Epoch, ReviewState: s.ReviewState, ReviewNote: s.ReviewNote, CreatedAt: s.CreatedAt,
		Terminals: termInfos,
	}
	s.mu.Unlock()

	if len(info.Terminals) > 0 {
		info.Alive = info.Terminals[0].Alive
		info.ExitCode = info.Terminals[0].ExitCode
	}
	info.AgentState, info.StateReason = s.DetectState()
	return info
}

func (s *Workspace) refreshDiffStat(dir, baseBranch string) {
	stat, err := CollectDiffStat(dir, baseBranch)
	now := time.Now()
	s.mu.Lock()
	if err == nil {
		s.cachedDiffStat = stat
		s.cachedDiffDir = dir
	}
	s.cachedDiffAt = now
	s.diffRefreshing = false
	s.mu.Unlock()
}

func (s *Workspace) refreshRuntime(pids []int) {
	ports, detectedAgent, activeCmd := collectRuntimeMetrics(pids)
	now := time.Now()
	s.mu.Lock()
	s.cachedPorts = ports
	s.cachedPortsAt = now
	s.portsRefreshing = false
	s.detectedAgent = detectedAgent
	s.activeCmd = activeCmd
	if s.hookState != "" && s.Agent == "shell" && detectedAgent == "" && activeCmd == "" && now.Sub(s.hookAt) > 10*time.Second {
		s.hookState = ""
		s.hookInfo = ""
		s.hookAgent = ""
	}
	s.mu.Unlock()
}

// ── WorkspaceManager：终端 / 生命周期 / 评审 ──

// AddTerminal 在工作区目录里新开一个 PTY 终端。cmd 为空时 shell 角色用默认 shell，agent 角色用工作区 agent 的命令。
func (m *WorkspaceManager) AddTerminal(wid, role, title string, cmd []string) (*WorkspaceTerminal, error) {
	return m.AddTerminalInDir(wid, role, title, "", cmd)
}

// AddTerminalInDir 在指定目录（空则回退工作区当前生效目录）里新开一个 PTY 终端。
func (m *WorkspaceManager) AddTerminalInDir(wid, role, title, dir string, cmd []string) (*WorkspaceTerminal, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	if role == "" {
		role = "shell"
	}
	if role != "shell" && role != "agent" {
		return nil, fmt.Errorf("未知终端角色 %q（可选 shell / agent）", role)
	}
	spawnDir := strings.TrimSpace(dir)
	if spawnDir != "" {
		spawnDir = filepath.Clean(spawnDir)
		st, err := os.Stat(spawnDir)
		if err != nil || !st.IsDir() {
			return nil, fmt.Errorf("工作目录 %s 不存在或不是目录", spawnDir)
		}
	} else {
		spawnDir = s.EffectiveDir()
	}
	var env []string
	if len(cmd) == 0 {
		if role == "agent" {
			cmd = append([]string(nil), s.argv...)
			env = s.env
		} else {
			sh := DefaultShell()
			cmd = append([]string{sh}, ShellInteractiveArgs(sh)...)
		}
	}
	if title == "" {
		title = role
	}
	tid := NewTaskID("t")
	s.mu.Lock()
	epoch := s.Epoch
	s.mu.Unlock()
	spawnEnv := m.workspaceEnv(env, s.ID, tid, epoch)
	ps, err := pty.Spawn(spawnDir, spawnEnv, defaultCols, defaultRows, cmd)
	if err != nil {
		return nil, fmt.Errorf("启动终端: %w", err)
	}
	t := &WorkspaceTerminal{ID: tid, Role: role, Title: title, PTY: ps, CreatedAt: time.Now()}
	s.mu.Lock()
	s.terminals = append(s.terminals, t)
	s.mu.Unlock()
	return t, nil
}

// CloseTerminal 关闭一个辅助终端；主终端不可关（请用重启或归档）。
func (m *WorkspaceManager) CloseTerminal(wid, tid string) error {
	s, err := m.Get(wid)
	if err != nil {
		return err
	}
	if tid == "" || tid == MainTerminalID {
		return fmt.Errorf("主终端不能关闭，请使用重启或归档工作区")
	}
	s.mu.Lock()
	idx := -1
	for i, t := range s.terminals {
		if t.ID == tid {
			idx = i
			break
		}
	}
	if idx <= 0 {
		s.mu.Unlock()
		if idx == 0 {
			return fmt.Errorf("主终端不能关闭，请使用重启或归档工作区")
		}
		return fmt.Errorf("未知终端 %s", tid)
	}
	t := s.terminals[idx]
	s.terminals = append(s.terminals[:idx:idx], s.terminals[idx+1:]...)
	s.mu.Unlock()
	_ = t.PTY.StopGraceful(time.Second)
	return nil
}

// Restart 优雅停止主终端并重新拉起（新派活：epoch+1，评审状态清零）。
func (m *WorkspaceManager) Restart(wid string) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	old := s.main()
	_ = old.PTY.StopGraceful(time.Second)
	s.mu.Lock()
	newEpoch := s.Epoch + 1
	s.mu.Unlock()
	spawnEnv := m.workspaceEnv(s.env, s.ID, MainTerminalID, newEpoch)
	ps, err := pty.Spawn(s.Dir, spawnEnv, defaultCols, defaultRows, s.argv)
	if err != nil {
		return nil, fmt.Errorf("重启主终端: %w", err)
	}
	s.mu.Lock()
	s.terminals[0] = &WorkspaceTerminal{
		ID: MainTerminalID, Role: "agent", Title: old.Title, PTY: ps, Gen: old.Gen + 1, CreatedAt: time.Now(),
	}
	s.Epoch = newEpoch
	s.ReviewState, s.ReviewNote = ReviewNone, ""
	s.hookState, s.hookInfo, s.hookAgent = "", "", ""
	s.detectedAgent, s.activeCmd = "", ""
	s.cachedDiffAt = time.Time{}
	s.mu.Unlock()
	return s, nil
}

// Archive 结束工作区：worktree 工作区先预检未提交改动，有改动直接拒绝（终端保持原样，
// 让人回终端里提交或丢弃）；干净才关闭终端并删除 worktree。
func (m *WorkspaceManager) Archive(wid string) error {
	s, err := m.Get(wid)
	if err != nil {
		return err
	}
	wsOrch := s.orch
	if wsOrch == nil {
		wsOrch = m.orch
	}
	if s.Kind == WorkspaceKindWorktree {
		files, err := wsOrch.DirtyFiles(s.Dir)
		if err != nil {
			return err
		}
		if len(files) > 0 {
			return &DirtyWorktreeError{Dir: s.Dir, Files: files}
		}
	}
	for _, t := range s.Terminals() {
		_ = t.PTY.StopGraceful(time.Second)
	}
	if s.Kind == WorkspaceKindWorktree {
		if err := wsOrch.RemoveWorktree(s.Dir); err != nil {
			return err
		}
	}
	m.mu.Lock()
	delete(m.workspaces, wid)
	m.mu.Unlock()
	return nil
}

// Diff 采集工作区当前生效目录相对默认主分支的全部改动（local 工作区跟随实时 CWD）。
func (m *WorkspaceManager) Diff(wid string) (DiffResult, error) {
	s, err := m.Get(wid)
	if err != nil {
		return DiffResult{}, err
	}
	info := s.Info()
	effectiveDir := s.EffectiveDir()
	base := s.BaseBranch
	if s.Kind == WorkspaceKindLocal && effectiveDir != s.Dir {
		if root, ok := DetectMainGitRoot(effectiveDir); ok {
			base = DetectDefaultBranch(root)
		} else {
			base = ""
		}
	}
	res, err := CollectDiffAgainst(effectiveDir, info.Branch, base)
	res.TaskID = s.ID
	return res, err
}

// Rename 重命名工作区并锁定自定义名称（不再随 CWD 自动变化）。
func (m *WorkspaceManager) Rename(wid, name string) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, fmt.Errorf("工作区名称不能为空")
	}
	s.mu.Lock()
	s.Name = trimmed
	s.customName = true
	s.mu.Unlock()
	return s, nil
}

// SetStatus 设置或清空工作区的自定义状态标签（如 "dev server :3000"）。
func (m *WorkspaceManager) SetStatus(wid, status string) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.statusText = strings.TrimSpace(status)
	s.mu.Unlock()
	return s, nil
}

// Notify 为工作区记录一条新通知并递增未读计数。
func (m *WorkspaceManager) Notify(wid, title, body string) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" && body == "" {
		return nil, fmt.Errorf("通知标题与内容不能同时为空")
	}
	n := &WorkspaceNotification{Title: title, Body: body, At: time.Now()}
	s.mu.Lock()
	s.unread++
	s.lastNotify = n
	s.mu.Unlock()
	return s, nil
}

// ClearUnread 清空工作区的未读通知计数。
func (m *WorkspaceManager) ClearUnread(wid string) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.unread = 0
	s.mu.Unlock()
	return s, nil
}

// SetReview 记录评审结论。
func (m *WorkspaceManager) SetReview(wid, verdict, note string) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	v, err := ParseVerdict(verdict)
	if err != nil {
		return nil, err
	}
	state := ReviewNone
	switch v {
	case VerdictApproved:
		state = ReviewApproved
	case VerdictRejected:
		state = ReviewRejected
	}
	s.mu.Lock()
	if s.ReviewState == ReviewMerged && state != ReviewNone {
		s.mu.Unlock()
		return nil, fmt.Errorf("工作区已合并，请重新开始一轮工作后再评审")
	}
	s.ReviewState, s.ReviewNote = state, note
	s.mu.Unlock()
	return s, nil
}

// FormatSendBack 把批注与打回备注格式化成给 agent 看的 Markdown 文本。
func FormatSendBack(comments []SendBackComment, note string) string {
	var b strings.Builder
	b.WriteString("[hivetty 评审回传] 请根据以下评审意见继续修改：\n")
	if strings.TrimSpace(note) != "" {
		b.WriteString("\n" + strings.TrimSpace(note) + "\n")
	}
	for _, c := range comments {
		side := ""
		if c.Side == "old" {
			side = "（旧版本）"
		}
		fmt.Fprintf(&b, "\n- %s:%d%s\n", c.File, c.Line, side)
		if sn := strings.TrimSpace(c.Snippet); sn != "" {
			fmt.Fprintf(&b, "  > %s\n", strings.ReplaceAll(sn, "\n", "\n  > "))
		}
		fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(strings.TrimSpace(c.Body), "\n", "\n  "))
	}
	return b.String()
}

// SendBack 把批注/打回理由以 bracketed paste 写进主终端（submit 时自动回车），
// 开启新一轮派活：epoch+1，并把评审状态置为已打回。
func (m *WorkspaceManager) SendBack(wid string, comments []SendBackComment, note string, submit bool) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	if len(comments) == 0 && strings.TrimSpace(note) == "" {
		return nil, fmt.Errorf("没有可回传的批注或备注")
	}
	main := s.main()
	if exited, _ := main.PTY.Exited(); exited {
		return nil, fmt.Errorf("主终端已退出，请先重启工作区再回传")
	}
	payload := bracketedPaste(FormatSendBack(comments, note))
	if submit {
		payload = append(payload, '\r')
	}
	if _, err := main.PTY.Write(payload); err != nil {
		return nil, fmt.Errorf("写入终端: %w", err)
	}
	s.mu.Lock()
	s.Epoch++
	s.ReviewState, s.ReviewNote = ReviewRejected, strings.TrimSpace(note)
	s.hookState = ""
	s.mu.Unlock()
	return s, nil
}

// Merge 把 worktree 工作区的分支合并回默认主分支（冲突自动回滚）。必须先评审通过。
func (m *WorkspaceManager) Merge(wid string) (string, error) {
	s, err := m.Get(wid)
	if err != nil {
		return "", err
	}
	if s.Kind != WorkspaceKindWorktree {
		return "", fmt.Errorf("本地目录工作区没有独立分支，无需合并")
	}
	s.mu.Lock()
	state, name, base := s.ReviewState, s.Name, s.BaseBranch
	s.mu.Unlock()
	if state == ReviewMerged {
		return "", fmt.Errorf("工作区 %s 已合并", wid)
	}
	if state != ReviewApproved {
		return "", ErrNotApproved
	}
	wsOrch := s.orch
	if wsOrch == nil {
		wsOrch = m.orch
	}
	out, err := wsOrch.MergeDirTo(s.Dir, s.Branch, base, name)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	s.ReviewState = ReviewMerged
	s.cachedDiffStat = DiffStat{}
	s.cachedDiffAt = time.Time{}
	s.mu.Unlock()
	return out, nil
}

// Hook 处理 agent 上报的状态；返回 false 表示 epoch 过期被丢弃。
func (m *WorkspaceManager) Hook(wid string, epoch int, state, detail string) (bool, error) {
	s, err := m.Get(wid)
	if err != nil {
		return false, err
	}
	switch state {
	case AgentStateWorking, AgentStateBlocked, AgentStateIdle:
	default:
		return false, fmt.Errorf("hook 只能上报 working / blocked / idle，收到 %q", state)
	}
	return s.ApplyHook(epoch, state, detail), nil
}
