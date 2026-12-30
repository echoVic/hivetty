package engine

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/echoVic/hivetty/engine/pty"
)

// 工作区类型、运行状态与评审状态常量。
const (
	WorkspaceKindLocal    = "local"    // 直接在目录里开终端，不建 worktree
	WorkspaceKindWorktree = "worktree" // 独立 git worktree + 分支
	WorkspaceKindSSH      = "ssh"      // 终端里跑 ssh，内容都在远端，不涉及本机目录

	AgentStateWorking = "working"
	AgentStateBlocked = "blocked"
	AgentStateError   = "error"
	AgentStateDone    = "done"
	AgentStateIdle    = "idle"
	AgentStateExited  = "exited"

	ReviewNone     = "none"
	ReviewApproved = "approved"
	ReviewRejected = "rejected"
	ReviewMerged   = "merged"

	// MainTerminalID 是工作区主终端的固定 ID（兼容 /terminals/agent/ws）。
	MainTerminalID = "agent"
)

// ProgramStatus 透出经 OSC 7501 上报的结构化状态。
type ProgramStatus = pty.ProgramStatus

// ErrNotApproved 表示工作区尚未评审通过，不允许合并（合并闸永远在人）。
var ErrNotApproved = errors.New("engine: 工作区尚未评审通过，不能合并")

// StateReason 解释一次 agent_state 判定的依据（供 GUI 悬停查看）。
type StateReason struct {
	Source string `json:"source"` // "osc7501" | "hook" | "heuristic" | "process" | "osc133"
	Rule   string `json:"rule,omitempty"`
	Detail string `json:"detail"`
	// Subject 是在等用户对什么点头，比如要运行的命令，只有一行；不知道时为空。
	Subject string    `json:"subject,omitempty"`
	At      time.Time `json:"at"`
}

// WorkspaceTerminal 是工作区里的一个 PTY 终端。
type WorkspaceTerminal struct {
	ID             string
	Role           string // "agent" | "shell" | "dev"
	DevID          string // 仅 dev 终端：跑的是哪条启动命令
	Title          string
	InitialDir     string
	PTY            *pty.Session
	Gen            int // 主终端每次重启 +1，客户端据此重连
	AgentSessionID string
	ResumeAgent    string
	// PermissionMode 是 AgentSessionID 那个 Claude 会话最近一次上报的权限模式，接回对话时沿用。
	PermissionMode string
	Resumed        bool
	RemoteSession  string // 仅 ssh 工作区：断线后保留的远端会话，空表示不保留
	CreatedAt      time.Time

	detectedAgent string
	activeCmd     string
	spawnEpoch    int // 启动这个进程时写进它环境里的派活编号，它上报 hook 时会带回来；0 表示不知道
	hookState     string
	hookAt        time.Time
	hookInfo      string
	hookAgent     string
	lastState     string
	stateSince    time.Time // lastState 是从什么时候开始的
	lastProgRev   uint64
	turns         []finishedTurn // 最近答完的几轮，旧的在前
	reviewLoop    string         // 是审查方时，属于哪个审查循环；重新启动时要带上只读参数
	devURL        string         // 仅 dev 终端：开发服务器的网址，还没启动好时为空
	devPortAt     time.Time      // 仅 dev 终端：什么时候看到它开始监听端口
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
	ID             string
	Role           string
	Title          string
	Cwd            string
	Branch         string
	Dirty          bool
	LiveTitle      string
	Alive          bool
	ExitCode       int
	Gen            int
	Cols           int
	Rows           int
	AgentState     string
	ActiveCmd      string
	DetectedAgent  string
	StateReason    StateReason
	StatusKind     string
	StatusProgress *int
	SubTasks       []ProgramStatus
	AgentSessionID string
	ResumeAgent    string
	Resumed        bool
	DevID          string // 仅 dev 终端：跑的是哪条启动命令
	URL            string // 仅 dev 终端：开发服务器的网址，还没启动好时为空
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

// PermissionRequest 是主终端 agent 当前等待用户确认的一次权限请求。只在内存中保留，不写入状态文件。
type PermissionRequest struct {
	Seq   uint64    `json:"seq"`
	Tool  string    `json:"tool"`
	Input string    `json:"input,omitempty"`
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
	Ahead, Behind                      int // 仅 worktree：比 BaseBranch 多、少几个提交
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
	StatusKind                         string
	StatusProgress                     *int
	SubTasks                           []ProgramStatus
	Review                             *ReviewLoop // 审查循环，可能已经结束；没有则为 nil
	AgentSessionID                     string
	ResumeAgent                        string
	Resumed                            bool
	SSHHost                            string // 仅 ssh 工作区：用户填的主机
	RemoteDir                          string // 仅 ssh 工作区：远端目录，可空
	KeepRemote                         bool   // 仅 ssh 工作区：断线后远端任务接着跑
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
	SSHHost    string // 仅 ssh 工作区：用户填的主机
	RemoteDir  string // 仅 ssh 工作区：远端目录，可空
	RemoteRepo string // 仅 ssh 工作区：RemoteDir 是独立分支的 worktree 时，它来自哪个目录
	KeepRemote bool   // 仅 ssh 工作区：断线后远端任务接着跑
	CreatedAt  time.Time

	orch *Orchestrator

	mu               sync.Mutex
	customName       bool
	statusText       string
	unread           int
	lastNotify       *WorkspaceNotification
	lastAgentMessage string
	permission       *PermissionRequest
	permissionSeq    uint64
	Epoch            int
	ReviewState      string
	ReviewNote       string
	terminals        []*WorkspaceTerminal
	argv             []string
	env              []string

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
	hookAt    time.Time
	hookInfo  string
	hookAgent string

	setup    *worktreeSetup // 新建时要在 Agent 之前跑的命令，没有则为 nil
	setupSeq uint64         // 「要不要运行 setup」这个问题的序号，和 permission 的共用一个计数
	pending  *pendingPrompt // 还没交给 Agent 的任务描述

	review     *reviewState  // 审查循环，见 review_run.go
	reviewMu   sync.Mutex    // 循环一次只走一步；要先于 mu 拿
	reviewWake chan struct{} // 叫醒跟着循环走的 goroutine
}

// WorkspaceManager 管理工作区的生命周期。
type WorkspaceManager struct {
	mu          sync.Mutex
	workspaces  map[string]*Workspace
	orch        *Orchestrator
	agentsMu    sync.RWMutex
	agents      map[string]Agent
	order       []string
	daemonAddr  string
	shimDir     string
	shimsSynced bool
	statePath   string
	repos       repoSettingsStore
	awake       keepAwake
	devMu       sync.Mutex // 连点两次 ▶ 只启动一个

	reviewTick       time.Duration
	reviewSilence    time.Duration
	reviewWait       time.Duration
	reviewWriteLimit time.Duration // 发一条消息最多写多久
	reviewsFrozen    atomic.Bool   // 正在交接给新的 daemon，审查循环先停住

	eventMu     sync.Mutex
	eventSeq    uint64
	eventSubs   map[chan Event]struct{}
	watcherStop chan struct{}
	watcherOnce sync.Once
	closed      bool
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

		reviewTick:       defaultReviewTick,
		reviewSilence:    defaultReviewSilence,
		reviewWait:       defaultReviewWait,
		reviewWriteLimit: defaultReviewWriteLimit,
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
	m.agentsMu.RLock()
	defer m.agentsMu.RUnlock()
	out := make([]AgentInfo, 0, len(m.order))
	for _, n := range m.order {
		a := m.agents[n]
		out = append(out, a.Info())
	}
	return out
}

func (m *WorkspaceManager) lookupAgent(name string) (Agent, bool) {
	m.agentsMu.RLock()
	defer m.agentsMu.RUnlock()
	ag, ok := m.agents[name]
	return ag, ok
}

// RescanAgents 重新探测本机已安装的主流 CLI agent 并补充注册，保留已有的自定义与 -agentenv 配置。
func (m *WorkspaceManager) RescanAgents() []AgentInfo {
	discovered := DefaultAgents("")
	m.agentsMu.Lock()
	for _, ag := range discovered {
		if _, exists := m.agents[ag.Name]; exists {
			continue
		}
		m.order = append(m.order, ag.Name)
		m.agents[ag.Name] = ag
	}
	m.agentsMu.Unlock()
	return m.Agents()
}

// CreateWorkspaceRequest 是创建工作区的入参。
type CreateWorkspaceRequest struct {
	Name            string
	Agent           string
	Branch          string
	BaseBranch      string // worktree 基础分支（空则自动探测仓库默认主分支）
	Prompt          string
	SubmitPrompt    bool   // 预填 Prompt 后自动回车提交（远程派任务用）；默认只预填、不提交
	Kind            string // "local" | "worktree"；空则 shell 为 local，其余为 worktree
	Dir             string // 可选工作目录（local 与 worktree 均支持直接指定任意项目路径，空则回退 repoDir）
	DirIsLiteral    bool   // Dir 已由目录选择器校验，保留文件名中的空白
	ResumeSessionID string // 可选：恢复已有会话时原生 --resume 注入
	ResumeAgent     string // 可选：指定 resume 使用的 agent
	SSHHost         string // 仅 ssh 工作区：用户填的主机
	RemoteDir       string // 仅 ssh 工作区：远端目录，可空
	RemoteWorktree  bool   // 仅 ssh 工作区：从 RemoteDir 开一个独立分支，分支名取 Branch
	KeepRemote      bool   // 仅 ssh 工作区：断线后远端任务接着跑

	// PromptImages 是随任务描述一起交给 agent 的图片（绝对路径），在 Prompt 之前逐张单独粘贴。
	PromptImages []string
}

const (
	defaultCols = 120
	defaultRows = 30
)

// startupDialogMarkers 是 agent 启动时可能弹出的、必须由用户亲自回答的确认对话框的特征文字（小写）。
var startupDialogMarkers = []string{
	"yes, i trust this folder", // Claude Code：是否信任此目录（默认选中的是「No, exit」）
}

// startupDialogVisible 判断当前屏幕（文字的最后 rows 行）上是否正显示启动确认对话框。
// 只看当前屏幕：对话框关闭后它的文字可能还留在回滚区里。
func startupDialogVisible(screenText string, rows int) bool {
	if rows <= 0 {
		rows = defaultRows
	}
	text := strings.TrimRight(strings.ReplaceAll(screenText, "\r\n", "\n"), "\n \t")
	current, _, _ := tailLinesText(text, rows)
	current = strings.ToLower(current)
	for _, marker := range startupDialogMarkers {
		if strings.Contains(current, marker) {
			return true
		}
	}
	return false
}

// startupDialogTimeout 是等待用户回答启动确认对话框的最长时间，超时后放弃投递任务描述。
const startupDialogTimeout = 30 * time.Minute

// waitStartupDialogGone 等到终端当前屏幕上不再显示启动确认对话框。
// waited 表示确实等过对话框；ok 为 false 表示超时或进程已退出。
// 没有屏幕仿真器时读不到「当前屏幕」，无法判断，直接放行（保持原有行为）。
func waitStartupDialogGone(ps *pty.Session, timeout time.Duration) (waited, ok bool) {
	deadline := time.Now().Add(timeout)
	for {
		text, hasScreen := ps.ScreenText()
		if !hasScreen {
			return waited, true
		}
		_, rows := ps.Size()
		if !startupDialogVisible(text, rows) {
			return waited, true
		}
		waited = true
		if exited, _ := ps.Exited(); exited || time.Now().After(deadline) {
			return waited, false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// bracketedPaste 把 text 包成一次粘贴。控制字符（换行、回车、制表符除外）一律去掉：
// 粘贴的内容可能是别的 Agent 写的，里面带着结束标记的话，后面的字就变成了按键。
func bracketedPaste(text string) []byte {
	return []byte("\x1b[200~" + pasteText(text) + "\x1b[201~")
}

func pasteText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, text)
}

// agentKeepShellScript 先跑 Agent，退出后提示一句再回到交互式 Shell。提示按界面语言写。
func agentKeepShellScript() string {
	note := `[%s 已退出 (code=%d) · 已回到交互式 Shell，输入 exit 可结束终端]`
	if englishUI() {
		note = `[%s exited (code=%d) · back in the interactive shell; type exit to close the terminal]`
	}
	return strings.Replace(agentKeepShellTemplate, "{{note}}", note, 1)
}

// agentKeepShellTemplate 本地工作区的 Agent 都经过它启动，改动要小心。
//
// Agent 卡死时，发给它的话没人读，留在终端里；它一没，后面的 shell 就会读到，bash 3.2 和 sh 会逐行当成
// 命令执行。所以先读掉丢弃，再还原 Agent 启动前的终端设置（Agent 被结束时，终端还停在它设的样子）。
// 连着 0.1 秒没有新的就算读完；一直有输入进来时最多读几秒，不能让 shell 出不来。
// 鼠标上报之类要在这之前关掉，免得动一下鼠标又进来一批；提示要在这之后打印，看到它再打的字都有用。
const agentKeepShellTemplate = `trap ':' INT
sh_bin="$1"; ag_name="$2"; shift 2
hv_tty=
[ ! -t 0 ] || hv_tty=$(stty -g 2>/dev/null)
"$@"
ec=$?
printf '\033[?9;1000;1002;1003;1004;1005;1006;1015;1016l\033[=0;1u\033[>4;0m\033[?25h'
if [ -n "$hv_tty" ]; then
  if stty -icanon -echo -isig min 0 time 1 2>/dev/null; then
    hv_end=$(($(date +%s) + 3))
    while [ "$(dd bs=4096 count=16 2>/dev/null | wc -c)" -gt 0 ] && [ "$(date +%s)" -lt "$hv_end" ]; do :; done
  fi
  stty "$hv_tty" 2>/dev/null
fi
printf '\r\n\033[2m{{note}}\033[0m\r\n' "$ag_name" "$ec"
` + interactiveShellTail

// interactiveShellTail 是启动脚本的最后一段：换成交互式 shell，程序是 $sh_bin。
const interactiveShellTail = `if [ -n "${HIVETTY_FALLBACK_ZDOTDIR:-}" ]; then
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
	argv = append(argv, "/bin/sh", "-c", agentKeepShellScript(), "_", shellBin, ag.Name)
	argv = append(argv, baseArgv...)
	return argv, env
}

// Create 创建工作区并启动主终端。
func (m *WorkspaceManager) Create(req CreateWorkspaceRequest) (*Workspace, error) {
	if req.Kind == WorkspaceKindSSH {
		return m.createSSH(req)
	}
	ag, ok := m.lookupAgent(req.Agent)
	if !ok {
		if catAg, found := LookupCatalogAgent(req.Agent); found {
			if resolved, avail := ResolveAgentBinary(catAg.Bin); avail {
				catAg.Bin = resolved
				if entry, hasEnt := LookupCatalogEntry(req.Agent); hasEnt && entry.SupportsHooks {
					catAg.Bin = entry.Bin
				}
				m.agentsMu.Lock()
				if existing, exists := m.agents[catAg.Name]; exists {
					ag = existing
				} else {
					m.order = append(m.order, catAg.Name)
					m.agents[catAg.Name] = catAg
					ag = catAg
				}
				m.agentsMu.Unlock()
				ok = true
			}
		}
	}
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
	reqDir := req.Dir
	if !req.DirIsLiteral {
		reqDir = ExpandHomePath(reqDir)
	}
	if reqDir != "" {
		reqDir = filepath.Clean(reqDir)
	}
	var (
		wtHookCfg *WorktreeHookConfig
		wtHookErr error
	)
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
		// 若 reqDir 本身已经是一个独立 git worktree 目录（含 .git 文件且目录不同于主仓库），直接复用而非重新 worktree add（供会话恢复使用）。
		reusedWorktree := false
		if reqDir != "" && repoRoot != "" && filepath.Clean(reqDir) != filepath.Clean(repoRoot) {
			if st, gErr := os.Stat(filepath.Join(reqDir, ".git")); gErr == nil && !st.IsDir() {
				reusedWorktree = true
				dir = reqDir
				branch = strings.TrimSpace(wsOrch.CurrentBranch(dir))
				if branch == "" {
					branch = strings.TrimSpace(req.Branch)
				}
			}
		}
		if !reusedWorktree {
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

			wtHookCfg, wtHookErr = LoadWorktreeHookConfig(repoRoot)
			if wtHookCfg != nil {
				if _, warnings := ApplyWorktreeFiles(repoRoot, dir, wtHookCfg); len(warnings) > 0 {
					for _, warn := range warnings {
						log.Printf("workspace %s worktree hook 警告: %s", id, warn)
					}
				}
			}
		}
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

	// 交互模式：用 Agent.Interactive（claude/codex/opencode 默认空，直接跑 bin；KeepShell 时退出后回落交互式 Shell）；
	// 若指定了 ResumeSessionID 且支持原生 --resume，则直接以续接命令启动。
	argv, env := buildInteractiveCommand(ag, name, DefaultShell())
	var initSessionID, initResumeAgent string
	var initResumed bool
	if sid := strings.TrimSpace(req.ResumeSessionID); sid != "" {
		rAgName := strings.TrimSpace(req.ResumeAgent)
		if rAgName == "" {
			rAgName = ag.Name
		}
		if SupportsNativeResume(rAgName) {
			if rAg, ok := m.lookupAgent(rAgName); ok && rAg.Available() {
				argv, env = buildResumeInteractiveCommand(rAg, name, sid, "", DefaultShell())
				initSessionID = sid
				initResumeAgent = rAgName
				initResumed = true
			}
		}
	}
	var pending *pendingPrompt
	if req.Prompt != "" || len(req.PromptImages) > 0 {
		pending = &pendingPrompt{Text: req.Prompt, Images: req.PromptImages, Submit: req.SubmitPrompt}
	}
	var setup *worktreeSetup
	launchArgv, launchEnv := argv, env
	if wtHookCfg != nil && len(wtHookCfg.Setup) > 0 {
		setup = &worktreeSetup{RepoRoot: repoRoot, Cmds: wtHookCfg.Setup}
		shellBin := DefaultShell()
		if filepath.Base(shellBin) == "zsh" && !slices.Contains(env, "HIVETTY_PREPARE_ZSH=1") {
			launchEnv = append(slices.Clone(env), "HIVETTY_PREPARE_ZSH=1")
		}
		ask := !m.commandsApproved(repoRoot, approvalSetup, setup.Cmds)
		launchArgv = wrapWithSetup(*setup, &Workspace{Dir: dir, Branch: branch, BaseBranch: baseBranch}, ask, shellBin, req.Agent == "shell", argv)
	}
	spawnEnv := m.workspaceEnv(launchEnv, id, MainTerminalID, 1)
	ps, err := pty.Spawn(dir, spawnEnv, defaultCols, defaultRows, launchArgv)
	if err != nil {
		if kind == WorkspaceKindWorktree && reqDir == "" {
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
		argv: argv, env: env, setup: setup, pending: pending,
		dirBranchCache: map[string]cachedBranchEntry{
			dir: {branch: branch, dirty: initDirty, at: now},
		},
		terminals: []*WorkspaceTerminal{{
			ID: MainTerminalID, Role: "agent", Title: req.Agent, InitialDir: dir, PTY: ps,
			AgentSessionID: initSessionID, ResumeAgent: initResumeAgent, Resumed: initResumed,
			spawnEpoch: 1, lastState: AgentStateIdle, CreatedAt: now,
		}},
	}
	m.mu.Lock()
	m.workspaces[id] = w
	m.mu.Unlock()

	m.watchTerminalExit(w, w.main())
	m.ensureWatcher()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventWorkspaceCreated,
		WorkspaceID: w.ID,
		TerminalID:  MainTerminalID,
		State:       AgentStateIdle,
		At:          now,
		Data:        map[string]any{"name": w.Name, "agent": w.Agent, "kind": w.Kind, "dir": w.Dir},
	})

	if wtHookErr != nil {
		_, _ = m.Notify(w.ID, ".hivetty.json 解析失败", wtHookErr.Error())
	}
	if w.setup != nil || w.pending != nil {
		go m.superviseLaunch(w, ps)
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
	m.stopWatcher()
	m.saveStateBestEffort()
	for _, w := range m.List() {
		for _, t := range w.Terminals() {
			t.stop(300*time.Millisecond, true)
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

// AgentReply 返回主终端 agent 最后一条回复的全文，以及当前待确认的权限请求（没有则为 nil）。
func (s *Workspace) AgentReply() (lastMessage string, perm *PermissionRequest) {
	asking := s.setupProgress(s.main())
	s.mu.Lock()
	defer s.mu.Unlock()
	if asking.Phase == pty.SetupAsking && s.setup != nil {
		return "", &PermissionRequest{Seq: s.setupSeq, Tool: SetupTool, Input: s.setup.listing(), At: asking.At}
	}
	if s.permission != nil && s.hookState == AgentStateBlocked {
		p := *s.permission
		perm = &p
	}
	return s.lastAgentMessage, perm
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

// terminalLocked 按 ID 找终端，空 ID 是主终端，找不到返回 nil。调用时要持有 s.mu。
func (s *Workspace) terminalLocked(tid string) *WorkspaceTerminal {
	if tid == "" || tid == MainTerminalID {
		return s.terminals[0]
	}
	for _, t := range s.terminals {
		if t.ID == tid {
			return t
		}
	}
	return nil
}

// maxFinishedTurns 是每个终端记最近几轮。Codex 的子 agent 答完也占一轮，可能排在真正的回答后面。
const maxFinishedTurns = 4

// finishedTurn 是 agent 答完的一轮。
type finishedTurn struct {
	At     time.Time `json:"at"`
	Reply  string    `json:"reply,omitempty"`
	Thread string    `json:"thread,omitempty"` // 在哪个会话里答的
	Input  string    `json:"input,omitempty"`  // 这一轮收到的话，agent 没报时为空
}

// answers 报告这一轮是不是回答我们发的那条消息：head 是它的第一行，thread 是发的时候终端里的会话。
// 分不清时算是。用户在同一个会话里自己说了一句的也算：那边已经停下来，不会再另外回答我们了。
func (u finishedTurn) answers(head, thread string) bool {
	return u.Input == "" || head == "" || strings.Contains(u.Input, head) || thread != "" && u.Thread == thread
}

// turnSince 返回终端里的 agent 在 since 之后答完、又是回答我们的最后一轮的回复；还没答完时 ok 为 false。
// 到读的时候才分辨，不在上报时分辨：回答可能比「发了什么」先记下来。
func (s *Workspace) turnSince(t *WorkspaceTerminal, since time.Time, head, thread string) (reply string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range slices.Backward(t.turns) {
		if u.At.After(since) && u.answers(head, thread) {
			return u.Reply, true
		}
	}
	return "", false
}

// acceptsHook 报告带着编号 epoch 的上报是不是终端里现在这个进程发的，用来挡掉重启前的旧进程晚到的上报。
// 只和进程启动时的编号比：打回会让工作区的编号变大，但进程没有换。
func (t *WorkspaceTerminal) acceptsHook(epoch int) bool {
	return epoch <= 0 || t.spawnEpoch == 0 || epoch == t.spawnEpoch
}

// ApplyHook 记录主终端的 agent 经 hook 上报的状态；不是现在这个进程发的整条丢弃。
func (s *Workspace) ApplyHook(epoch int, state, detail string) bool {
	switch state {
	case AgentStateWorking, AgentStateBlocked, AgentStateError, AgentStateDone, AgentStateIdle:
	default:
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.terminals[0]
	if !t.acceptsHook(epoch) {
		return false
	}
	s.hookState, s.hookAt, s.hookInfo = state, now, detail
	t.hookState, t.hookAt, t.hookInfo = state, now, detail
	return true
}

// ApplyHookEvent 处理完整的 HookEvent（支持按 TerminalID 路由 state、session_id 捕获、通知、状态文案与已读控制）。
func (m *WorkspaceManager) ApplyHookEvent(ev HookEvent) (bool, error) {
	if ev.State != "" {
		switch ev.State {
		case AgentStateWorking, AgentStateBlocked, AgentStateError, AgentStateDone, AgentStateIdle:
		default:
			return false, fmt.Errorf("hook 只能上报 working / blocked / error / done / idle，收到 %q", ev.State)
		}
	}
	s, err := m.Get(strings.TrimSpace(ev.WorkspaceID))
	if err != nil {
		return false, err
	}
	now := time.Now()
	var (
		target         *WorkspaceTerminal
		prevState      string
		sessionChanged bool
		notified       bool
		notifyTitle    string
		notifyBody     string
	)
	s.mu.Lock()
	target = s.terminalLocked(strings.TrimSpace(ev.TerminalID))
	if target == nil || !target.acceptsHook(ev.Epoch) { // 终端已经关了，或者进程已经换了
		s.mu.Unlock()
		return false, nil
	}
	prevState = target.lastState
	if ev.State != "" {
		detail := strings.TrimSpace(ev.Detail)
		target.hookState = ev.State
		target.hookAt = now
		target.hookInfo = detail
		if ag := strings.TrimSpace(ev.Agent); ag != "" {
			target.hookAgent = ag
		} else if ev.State == AgentStateIdle && target.hookInfo == "" {
			target.hookAgent = ""
		}
		if target == s.terminals[0] {
			s.hookState = ev.State
			s.hookAt = now
			s.hookInfo = detail
			s.hookAgent = target.hookAgent
		}
	}
	if ev.TurnEnd {
		// 换一份新的，不改旧的：交接时拿走的那份可能还在用。
		target.turns = append(slices.Clone(target.turns), finishedTurn{At: now, Reply: ev.FullMessage, Thread: strings.TrimSpace(ev.SessionID), Input: ev.TurnInput})
		target.turns = target.turns[max(0, len(target.turns)-maxFinishedTurns):]
	}
	// 给手机看的回复全文与权限请求只跟主终端的 agent 走。
	if target == s.terminals[0] {
		if ev.FullMessage != "" {
			s.lastAgentMessage = ev.FullMessage
		}
		switch {
		case ev.State == AgentStateBlocked && ev.PermissionTool != "":
			s.permissionSeq++
			s.permission = &PermissionRequest{Seq: s.permissionSeq, Tool: ev.PermissionTool, Input: ev.PermissionInput, At: now}
		case ev.State != "" && ev.State != AgentStateBlocked:
			s.permission = nil
		}
	}
	if sid := strings.TrimSpace(ev.SessionID); sid != "" {
		if target.AgentSessionID != sid {
			target.AgentSessionID = sid
			target.PermissionMode = "" // 换了会话，旧会话的模式不再适用
			sessionChanged = true
		}
		rAg := strings.TrimSpace(ev.Agent)
		if rAg == "" || !SupportsNativeResume(rAg) {
			if SupportsNativeResume(s.Agent) {
				rAg = s.Agent
			} else if SupportsNativeResume(target.detectedAgent) {
				rAg = target.detectedAgent
			} else if SupportsNativeResume(target.hookAgent) {
				rAg = target.hookAgent
			}
		}
		if rAg != "" && target.ResumeAgent != rAg {
			target.ResumeAgent = rAg
			sessionChanged = true
		}
	}
	// 只有部分 hook 事件带权限模式，没带的不动已记下的值。
	if pm := strings.TrimSpace(ev.PermissionMode); pm != "" && target.AgentSessionID != "" && target.PermissionMode != pm {
		target.PermissionMode = pm
		sessionChanged = true
	}
	if s.mutesNotify(target, ev.State) {
		ev.Notify = false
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
		notifyTitle = strings.TrimSpace(ev.Title)
		notifyBody = strings.TrimSpace(ev.Body)
		if notifyTitle != "" || notifyBody != "" {
			s.unread++
			s.lastNotify = &WorkspaceNotification{Title: notifyTitle, Body: notifyBody, At: now}
			notified = true
		}
	}
	s.mu.Unlock()

	if sessionChanged {
		m.saveStateBestEffort()
	}
	if ev.TurnEnd {
		s.wakeReview()
	}
	cur, reason := s.DetectTerminalState(target)
	s.mu.Lock()
	target.lastState, target.stateSince = cur, now
	s.mu.Unlock()
	if cur != prevState || ev.State != "" {
		m.PublishEvent(Event{
			Type:        EventTerminalState,
			WorkspaceID: s.ID,
			TerminalID:  target.ID,
			State:       cur,
			PrevState:   prevState,
			Detail:      reason.Detail,
			At:          reason.At,
		})
	}
	if notified {
		m.PublishEvent(Event{
			Type:        EventNotification,
			WorkspaceID: s.ID,
			TerminalID:  strings.TrimSpace(ev.TerminalID),
			Detail:      notifyBody,
			At:          now,
			Data:        map[string]any{"title": notifyTitle, "body": notifyBody, "push": !ev.NoPush},
		})
	}
	return true, nil
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b[=>78DEHMc]`)

	// inline 的问题在同一行里等回答，回答完还留在屏幕上。
	blockedRules = []struct {
		match, reason string
		inline        bool
	}{
		{"do you want to proceed?", "等待权限确认", false},
		{"(y/n)", "等待是否确认", true},
		{"[y/n]", "等待是否确认", true},
		{"yes, i trust this folder", "等待信任目录确认", false},
		{"❯ 1. yes", "等待在选项中确认", false},
		{"allow once", "等待授权确认", false},
		{"press enter to continue", "等待按回车继续", true},
	}
)

// stripANSI 去掉 CSI/OSC 等终端转义序列并把回车规整为换行。
func stripANSI(b []byte) string {
	s := ansiRe.ReplaceAllString(string(b), "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func osc7501Reason(ps ProgramStatus) StateReason {
	rule := ps.Kind
	if rule == "" {
		rule = ps.ID
	}
	if rule == "" {
		rule = ps.App
	}
	var detailParts []string
	if t := strings.TrimSpace(ps.Title); t != "" {
		detailParts = append(detailParts, t)
	}
	if m := strings.TrimSpace(ps.Message); m != "" && m != strings.TrimSpace(ps.Title) {
		detailParts = append(detailParts, m)
	}
	detail := strings.Join(detailParts, " · ")
	if detail == "" {
		switch ps.State {
		case AgentStateBlocked:
			switch ps.Kind {
			case "permission":
				detail = "等待权限授权"
			case "question":
				detail = "等待回答问题"
			case "auth":
				detail = "需要认证登录"
			default:
				detail = "等待确认"
			}
		case AgentStateError:
			detail = "执行出错"
		case AgentStateDone:
			detail = "任务已完成"
		case AgentStateWorking:
			if ps.Progress != nil {
				detail = fmt.Sprintf("执行中 (%d%%)", *ps.Progress)
			} else {
				detail = "执行中"
			}
		default:
			detail = "等待输入"
		}
	}
	return StateReason{
		Source: "osc7501",
		Rule:   rule,
		Detail: detail,
		At:     ps.UpdatedAt,
	}
}

// blockedOnScreen 从屏幕末尾几行的文字猜终端是不是在等人回答。
// lineByLine 表示里面跑的是逐行输出的普通程序，不是整屏重画的 Agent。
func blockedOnScreen(t *WorkspaceTerminal, now time.Time, lineByLine bool) (StateReason, bool) {
	raw := strings.ToLower(stripANSI(t.PTY.Tail(2048)))
	var lines []string
	for _, l := range strings.Split(raw, "\n") {
		if tr := strings.TrimSpace(l); tr != "" {
			lines = append(lines, tr)
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	tail := strings.Join(lines, "\n")
	for _, r := range blockedRules {
		if strings.Contains(tail, r.match) {
			// 输出里还有这句，但屏幕上已经没了：确认框回答过、擦掉了。
			if screen, ok := currentScreen(t); ok && !strings.Contains(screen, r.match) {
				continue
			}
			if lineByLine && r.inline && promptAnswered(raw, r.match) {
				continue
			}
			return StateReason{Source: "heuristic", Rule: r.match, Detail: "疑似" + r.reason, At: now}, true
		}
	}
	return StateReason{}, false
}

// promptAnswered 判断 [y/n] 这类问题是不是回答过了：回车以后，问题那一行结束，后面又有了别的内容。
func promptAnswered(text, prompt string) bool {
	i := strings.LastIndex(text, prompt)
	if i < 0 {
		return false
	}
	rest := text[i+len(prompt):]
	return strings.Contains(rest, "\n") && strings.Trim(rest, " \t\n:?>❯›") != ""
}

// DetectTerminalState 判定工作区内单个终端窗格当前在做什么：
// 进程退出 > OSC 7501 协议 > hook 上报（含 done/blocked/error/working/idle）> 屏幕阻塞启发式 > OSC 133 命令完成 > 输出活跃度 / 前台进程 > idle。
func (s *Workspace) DetectTerminalState(t *WorkspaceTerminal) (string, StateReason) {
	now := time.Now()
	if t == nil || t.PTY == nil {
		return AgentStateExited, StateReason{Source: "process", Detail: "终端未初始化", At: now}
	}
	if exited, code := t.PTY.Exited(); exited {
		return AgentStateExited, StateReason{Source: "process", Detail: fmt.Sprintf("进程已退出 (code=%d)", code), At: now}
	}
	sp := s.setupProgress(t)
	switch sp.Phase {
	case pty.SetupAsking:
		return AgentStateBlocked, StateReason{Source: "setup", Rule: "confirm", Detail: "等你确认要不要运行 setup 命令", Subject: s.setupSubject(), At: sp.At}
	case pty.SetupFailed:
		return AgentStateError, StateReason{Source: "setup", Rule: "failed", Detail: fmt.Sprintf("setup 第 %d 条没有成功 (code=%d)，Agent 没有启动", sp.Step, sp.Code), At: sp.At}
	case pty.SetupRunning:
		if reason, ok := blockedOnScreen(t, now, true); ok {
			return AgentStateBlocked, reason
		}
		return AgentStateWorking, StateReason{Source: "setup", Rule: SetupRunningRule, Detail: s.setupText(sp), At: now}
	}
	if t.Role == TerminalRoleDev {
		// 日志里什么话都可能有，不拿来猜状态。
		return AgentStateIdle, StateReason{Source: "process", Detail: "开发服务器正在运行", At: now}
	}
	lastOut := t.PTY.LastOutputAt()
	lastIn := t.PTY.LastInputAt()
	cmdRunning, hasCmdDone, cmdExit, cmdDoneAt, cmdDur := t.PTY.CommandState()
	progRoot, progSubs := t.PTY.ProgramStatus()

	if s.Kind == WorkspaceKindSSH && sshAgentStatusStale(progRoot, lastIn, lastOut, now) {
		t.PTY.ClearProgramStatus(progRoot.State)
		progRoot = nil
	}
	if progRoot != nil {
		if (progRoot.State == AgentStateDone || progRoot.State == AgentStateError) &&
			!lastIn.IsZero() && lastIn.After(progRoot.UpdatedAt) &&
			!lastOut.IsZero() && lastOut.After(lastIn) {
			t.PTY.ClearProgramStatus(AgentStateDone, AgentStateError)
		} else {
			return progRoot.State, osc7501Reason(*progRoot)
		}
	}
	if len(progSubs) > 0 {
		best := progSubs[0]
		bestRank := statePriority(best.State)
		for _, sub := range progSubs[1:] {
			if r := statePriority(sub.State); r > bestRank {
				best = sub
				bestRank = r
			}
		}
		return best.State, osc7501Reason(best)
	}

	s.mu.Lock()
	hs, hat, hinfo := t.hookState, t.hookAt, t.hookInfo
	activeCmd, detectedAgent, hookAgent := t.activeCmd, t.detectedAgent, t.hookAgent
	isMain := len(s.terminals) > 0 && s.terminals[0] == t
	wsAgent := s.Agent
	subject := ""
	if hs == AgentStateBlocked && isMain && s.permission != nil {
		subject = truncateOneLine(s.permission.Input, 160)
	}
	if hs == AgentStateDone && !lastIn.IsZero() && lastIn.After(hat) && !lastOut.IsZero() && lastOut.After(lastIn) {
		t.hookState = ""
		t.hookInfo = ""
		hs = ""
	}
	s.mu.Unlock()

	if hs != "" {
		valid := false
		switch hs {
		case AgentStateBlocked:
			valid = !(hookAgent == "claude" || hookAgent == "codex") || !hookDialogAnswered(t, hat, lastIn, now)
			if !valid {
				s.clearAnsweredHook(t, hat)
			}
		case AgentStateDone:
			valid = true
		case AgentStateWorking:
			valid = now.Sub(hat) < 5*time.Minute && (detectedAgent != "" || activeCmd != "" || (isMain && wsAgent != "shell") || now.Sub(hat) < 10*time.Second)
		case AgentStateIdle:
			valid = lastOut.IsZero() || !lastOut.After(hat.Add(2*time.Second))
		}
		if valid {
			if hinfo == "" {
				if hs == AgentStateDone {
					hinfo = "任务已完成"
				} else {
					hinfo = "agent 经 hook 上报"
				}
			}
			return hs, StateReason{Source: "hook", Detail: hinfo, Subject: subject, At: hat}
		}
	}

	if reason, ok := blockedOnScreen(t, now, detectedAgent == "" && !(isMain && wsAgent != "shell")); ok {
		return AgentStateBlocked, reason
	}

	oscDone := hasCmdDone && !cmdRunning && cmdDur >= 1500*time.Millisecond &&
		now.Sub(cmdDoneAt) < 60*time.Second && (lastIn.IsZero() || !lastIn.After(cmdDoneAt))
	oscDoneDetail := func() string {
		if cmdExit == 0 {
			return fmt.Sprintf("命令已完成 (%.1fs)", cmdDur.Seconds())
		}
		return fmt.Sprintf("命令已结束 (code=%d, %.1fs)", cmdExit, cmdDur.Seconds())
	}

	if oscDone && activeCmd == "" && (lastOut.IsZero() || !lastOut.After(cmdDoneAt.Add(500*time.Millisecond))) {
		return AgentStateDone, StateReason{Source: "osc133", Rule: "command_done", Detail: oscDoneDetail(), At: cmdDoneAt}
	}
	if !lastOut.IsZero() && now.Sub(lastOut) < 3*time.Second {
		return AgentStateWorking, StateReason{Source: "heuristic", Rule: "recent_output", Detail: "终端持续输出中", At: now}
	}
	if cmdRunning {
		return AgentStateWorking, StateReason{Source: "osc133", Rule: "command_running", Detail: "命令执行中", At: now}
	}
	if activeCmd != "" && activeCmd != detectedAgent && matchKnownAgentToken(activeCmd) == "" {
		return AgentStateWorking, StateReason{Source: "process", Detail: "运行中: " + activeCmd, At: now}
	}
	if oscDone {
		return AgentStateDone, StateReason{Source: "osc133", Rule: "command_done", Detail: oscDoneDetail(), At: cmdDoneAt}
	}
	return AgentStateIdle, StateReason{Source: "heuristic", Rule: "no_output", Detail: "等待输入", At: now}
}

func statePriority(st string) int {
	switch st {
	case AgentStateBlocked:
		return 6
	case AgentStateError:
		return 5
	case AgentStateWorking:
		return 4
	case AgentStateDone:
		return 3
	case AgentStateIdle:
		return 2
	default:
		return 1
	}
}

// DetectState 聚合工作区所有终端窗格的状态（优先级：blocked > error > working > done > idle > exited）。
func (s *Workspace) DetectState() (string, StateReason) {
	terms := s.Terminals()
	if len(terms) == 0 {
		return AgentStateExited, StateReason{Source: "process", Detail: "无活跃终端", At: time.Now()}
	}
	bestState, bestReason := s.DetectTerminalState(terms[0])
	bestRank := statePriority(bestState)
	for _, t := range terms[1:] {
		st, reason := s.DetectTerminalState(t)
		rank := statePriority(st)
		if rank > bestRank {
			bestState, bestReason, bestRank = st, reason, rank
		}
	}
	return bestState, bestReason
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
	termPIDs := make(map[string]int, len(terms))
	for _, t := range terms {
		exited, code := t.PTY.Exited()
		cols, rows := t.PTY.Size()
		tCwd := ""
		if s.Kind != WorkspaceKindSSH { // 远端路径不能当本机的用
			tCwd = t.PTY.Cwd()
		}
		if tCwd == "" {
			tCwd = t.InitialDir
		}
		if tCwd == "" {
			tCwd = s.Dir
		}
		tTitle := t.PTY.Title()
		tBranch, tDirty := s.branchStatusCached(tCwd)
		if !exited {
			if pid := t.PTY.Pid(); pid > 0 {
				termPIDs[t.ID] = pid
			}
		}
		tState, tReason := s.DetectTerminalState(t)
		progRoot, progSubs := t.PTY.ProgramStatus()
		var tStatusKind string
		var tStatusProg *int
		if progRoot != nil {
			tStatusKind = progRoot.Kind
			if progRoot.Progress != nil {
				pv := *progRoot.Progress
				tStatusProg = &pv
			}
		} else if len(progSubs) > 0 {
			best := progSubs[0]
			bestRank := statePriority(best.State)
			for _, sub := range progSubs[1:] {
				if r := statePriority(sub.State); r > bestRank {
					best = sub
					bestRank = r
				}
			}
			tStatusKind = best.Kind
			if best.Progress != nil {
				pv := *best.Progress
				tStatusProg = &pv
			}
		}
		s.mu.Lock()
		tActiveCmd := t.activeCmd
		tDetAgent := t.detectedAgent
		if tDetAgent == "" && progRoot != nil && progRoot.App != "" {
			tDetAgent = progRoot.App
			if name, ok := knownAgents[strings.ToLower(tDetAgent)]; ok { // Claude Code 上报时自称 claude-code
				tDetAgent = name
			}
		}
		if tDetAgent == "" {
			tDetAgent = t.hookAgent
		}
		tSID := t.AgentSessionID
		tResumeAg := t.ResumeAgent
		tResumed := t.Resumed
		tURL := t.devURL
		s.mu.Unlock()

		termInfos = append(termInfos, TerminalInfo{
			ID: t.ID, Role: t.Role, Title: t.Title,
			Cwd: tCwd, Branch: tBranch, Dirty: tDirty, LiveTitle: tTitle,
			Alive: !exited, ExitCode: code, Gen: t.Gen, Cols: cols, Rows: rows,
			AgentState: tState, ActiveCmd: tActiveCmd, DetectedAgent: tDetAgent, StateReason: tReason,
			StatusKind: tStatusKind, StatusProgress: tStatusProg, SubTasks: progSubs,
			AgentSessionID: tSID, ResumeAgent: tResumeAg, Resumed: tResumed,
			DevID: t.DevID, URL: tURL,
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
		if s.Kind == WorkspaceKindSSH {
			break
		}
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
	if len(termPIDs) == 0 {
		s.cachedPorts = nil
		s.detectedAgent = ""
		s.activeCmd = ""
		for _, t := range terms {
			t.detectedAgent = ""
			t.activeCmd = ""
		}
	} else if s.Kind != WorkspaceKindSSH && !s.portsRefreshing && (s.cachedPortsAt.IsZero() || time.Since(s.cachedPortsAt) > 2500*time.Millisecond) {
		s.portsRefreshing = true
		pidsCopy := make(map[string]int, len(termPIDs))
		for k, v := range termPIDs {
			pidsCopy[k] = v
		}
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
	activeCmd := s.activeCmd
	var wsSID, wsResumeAg string
	var wsResumed bool
	if len(termInfos) > 0 {
		wsSID = termInfos[0].AgentSessionID
		wsResumeAg = termInfos[0].ResumeAgent
		wsResumed = termInfos[0].Resumed
	}
	for _, ti := range termInfos {
		if detAgent == "" && ti.DetectedAgent != "" {
			detAgent = ti.DetectedAgent
		}
		if activeCmd == "" && ti.ActiveCmd != "" {
			activeCmd = ti.ActiveCmd
		}
		if wsSID == "" && ti.AgentSessionID != "" {
			wsSID = ti.AgentSessionID
			wsResumeAg = ti.ResumeAgent
		}
		if ti.Resumed {
			wsResumed = true
		}
	}
	statusText := s.statusText
	s.mu.Unlock()
	if statusText == "" && len(terms) > 0 {
		statusText = s.setupText(s.setupProgress(terms[0]))
	}
	s.mu.Lock()
	info := WorkspaceInfo{
		ID: s.ID, Name: s.Name, Kind: s.Kind, Branch: branch, Dirty: dirty,
		RepoRoot: s.RepoRoot, BaseBranch: s.BaseBranch,
		DiffAdd: s.cachedDiffStat.Add, DiffDel: s.cachedDiffStat.Del, DiffFiles: s.cachedDiffStat.Files,
		Dir: s.Dir, Cwd: liveCwd, DirEntries: dirEntries, Agent: s.Agent,
		SSHHost: s.SSHHost, RemoteDir: s.RemoteDir, KeepRemote: s.KeepRemote,
		Ports:          append([]int(nil), s.cachedPorts...),
		StatusText:     statusText,
		UnreadCount:    s.unread,
		LastNotify:     lastNotify,
		ActiveCmd:      activeCmd,
		DetectedAgent:  detAgent,
		AgentSessionID: wsSID,
		ResumeAgent:    wsResumeAg,
		Resumed:        wsResumed,
		Epoch:          s.Epoch, ReviewState: s.ReviewState, ReviewNote: s.ReviewNote, CreatedAt: s.CreatedAt,
		Terminals: termInfos,
	}
	if s.review != nil {
		info.Review = &s.review.ReviewLoop
	}
	if s.Kind == WorkspaceKindWorktree {
		info.Ahead, info.Behind = s.cachedDiffStat.Ahead, s.cachedDiffStat.Behind
	}
	s.mu.Unlock()

	if len(info.Terminals) > 0 {
		info.Alive = info.Terminals[0].Alive
		info.ExitCode = info.Terminals[0].ExitCode
		win := info.Terminals[0]
		winRank := statePriority(win.AgentState)
		for _, ti := range info.Terminals[1:] {
			if r := statePriority(ti.AgentState); r > winRank {
				win = ti
				winRank = r
			}
		}
		info.AgentState = win.AgentState
		info.StateReason = win.StateReason
		info.StatusKind = win.StatusKind
		if win.StatusProgress != nil {
			pv := *win.StatusProgress
			info.StatusProgress = &pv
		}
		for _, ti := range info.Terminals {
			for _, sub := range ti.SubTasks {
				info.SubTasks = append(info.SubTasks, sub)
			}
		}
	} else {
		info.AgentState, info.StateReason = s.DetectState()
	}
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

func (s *Workspace) refreshRuntime(termPIDs map[string]int) {
	ports, perTerm := collectWorkspaceRuntimeMetrics(termPIDs)
	now := time.Now()
	s.mu.Lock()
	s.cachedPorts = ports
	s.cachedPortsAt = now
	s.portsRefreshing = false

	var wsAgent, wsCmd string
	for _, t := range s.terminals {
		if m, ok := perTerm[t.ID]; ok {
			t.detectedAgent = m.detectedAgent
			t.activeCmd = m.activeCmd
			t.updateDevURL(m.ports, now)
		} else {
			t.detectedAgent = ""
			t.activeCmd = ""
		}
		if wsAgent == "" && t.detectedAgent != "" {
			wsAgent = t.detectedAgent
		}
		if wsCmd == "" && t.activeCmd != "" {
			wsCmd = t.activeCmd
		}
		if t.hookState == AgentStateWorking && s.Agent == "shell" && t.detectedAgent == "" && t.activeCmd == "" && now.Sub(t.hookAt) > 10*time.Second {
			t.hookState = ""
			t.hookInfo = ""
			t.hookAgent = ""
		}
	}
	s.detectedAgent = wsAgent
	s.activeCmd = wsCmd
	if s.hookState == AgentStateWorking && s.Agent == "shell" && wsAgent == "" && wsCmd == "" && now.Sub(s.hookAt) > 10*time.Second {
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
	return m.AddTerminalSplit(wid, role, title, dir, "", cmd)
}

func normalizeSplitDir(split string) string {
	switch strings.ToLower(strings.TrimSpace(split)) {
	case "h", "horizontal", "right", "lr":
		return "horizontal"
	case "v", "vertical", "down", "tb":
		return "vertical"
	default:
		return ""
	}
}

// AddTerminalSplit 在指定目录新开终端，并通过 SSE 广播可选的 GUI 分屏方向（horizontal / vertical）。
func (m *WorkspaceManager) AddTerminalSplit(wid, role, title, dir, split string, cmd []string) (*WorkspaceTerminal, error) {
	if role == "" {
		role = "shell"
	}
	if role != "shell" && role != "agent" {
		return nil, fmt.Errorf("未知终端角色 %q（可选 shell / agent）", role)
	}
	return m.spawnTerminal(wid, role, title, dir, split, cmd, "", "")
}

func (m *WorkspaceManager) spawnTerminal(wid, role, title, dir, split string, cmd []string, devID, reviewLoop string) (*WorkspaceTerminal, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	if s.Kind == WorkspaceKindSSH {
		if strings.TrimSpace(dir) != "" || len(cmd) > 0 {
			return nil, ErrSSHUnsupported
		}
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
	normSplit := normalizeSplitDir(split)
	tid := NewTaskID("t")
	session := ""
	if s.Kind == WorkspaceKindSSH {
		session = s.newRemoteSession()
		if cmd, err = m.sshTerminal(s, tid, session).command(); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	epoch := s.Epoch
	s.mu.Unlock()
	spawnEnv := m.workspaceEnv(env, s.ID, tid, epoch)
	ps, err := pty.Spawn(spawnDir, spawnEnv, defaultCols, defaultRows, cmd)
	if err != nil {
		return nil, fmt.Errorf("启动终端: %w", err)
	}
	now := time.Now()
	t := &WorkspaceTerminal{ID: tid, Role: role, DevID: devID, Title: title, InitialDir: spawnDir, PTY: ps, RemoteSession: session, reviewLoop: reviewLoop, spawnEpoch: epoch, lastState: AgentStateIdle, CreatedAt: now}
	s.mu.Lock()
	s.terminals = append(s.terminals, t)
	s.mu.Unlock()
	m.watchTerminalExit(s, t)
	m.ensureWatcher()
	m.saveStateBestEffort()
	evData := map[string]any{"role": role, "title": title, "dir": spawnDir}
	if normSplit != "" {
		evData["split"] = normSplit
	}
	m.PublishEvent(Event{
		Type:        EventTerminalCreated,
		WorkspaceID: s.ID,
		TerminalID:  t.ID,
		State:       AgentStateIdle,
		At:          now,
		Data:        evData,
	})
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
	s.wakeReview()
	_ = t.PTY.StopGraceful(time.Second)
	s.endRemote([]*WorkspaceTerminal{t}, false)
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventTerminalClosed,
		WorkspaceID: s.ID,
		TerminalID:  tid,
		At:          time.Now(),
	})
	return nil
}

// Restart 优雅停止主终端并重新拉起（新派活：epoch+1，评审状态清零）。
func (m *WorkspaceManager) Restart(wid string) (*Workspace, error) {
	return m.RestartWithOptions(wid, RestartOptions{})
}

// Archive 结束工作区：worktree 工作区先预检未提交改动，有改动直接拒绝（终端保持原样，
// 让人回终端里提交或丢弃）；干净才关闭终端并删除 worktree。
func (m *WorkspaceManager) Archive(wid string) error {
	_, err := m.ArchiveWith(wid, ArchiveOptions{})
	return err
}

// CloseKeepingWorktree 关闭工作区但不动它的目录：终端结束、工作区从列表里消失，
// Worktree 目录、分支和里面没提交的改动原样留在磁盘上。Worktree 有未提交改动（或检查本身出错）
// 导致归档被拒时，这是不丢东西的出口；之后可以把那个目录当本地目录重新打开。
func (m *WorkspaceManager) CloseKeepingWorktree(wid string) error {
	_, err := m.ArchiveWith(wid, ArchiveOptions{KeepWorktree: true})
	return err
}

// ArchiveWith 按 opts 归档工作区。分支没删成不算归档失败，原因写在结果里。
func (m *WorkspaceManager) ArchiveWith(wid string, opts ArchiveOptions) (ArchiveResult, error) {
	var res ArchiveResult
	keepWorktree := opts.KeepWorktree
	s, err := m.Get(wid)
	if err != nil {
		return res, err
	}
	if opts.DeleteBranchAt != "" {
		if keepWorktree {
			return res, fmt.Errorf("保留 Worktree 时不能删除它的分支")
		}
		if err := s.checkBranchHead(opts.DeleteBranchAt); err != nil {
			return res, err
		}
		if name := m.basedOn(s); name != "" {
			return res, fmt.Errorf("工作区「%s」以分支 %s 为基准，不能删除这条分支", name, s.Branch)
		}
	}
	wsOrch := s.orch
	if wsOrch == nil {
		wsOrch = m.orch
	}
	if s.Kind == WorkspaceKindWorktree && !keepWorktree {
		files, err := wsOrch.DirtyFiles(s.Dir)
		if err != nil {
			return res, err
		}
		if len(files) > 0 {
			return res, &DirtyWorktreeError{Dir: s.Dir, Files: files}
		}
	}
	m.endReview(s, "工作区已归档")
	for _, t := range s.Terminals() {
		_ = t.PTY.StopGraceful(time.Second)
	}
	s.endRemote(s.Terminals(), !keepWorktree)
	if s.Kind == WorkspaceKindWorktree && !keepWorktree {
		if err := wsOrch.RemoveWorktree(s.Dir); err != nil {
			return res, err
		}
	}
	if opts.DeleteBranchAt != "" {
		if err := wsOrch.deleteBranch(s.Branch, opts.DeleteBranchAt); err != nil {
			res.BranchError = err.Error()
		} else {
			res.DeletedBranch = s.Branch
		}
	}
	m.mu.Lock()
	delete(m.workspaces, wid)
	m.mu.Unlock()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventWorkspaceArchived,
		WorkspaceID: wid,
		At:          time.Now(),
	})
	return res, nil
}

// Diff 采集工作区当前生效目录相对默认主分支的全部改动（local 工作区跟随实时 CWD）。
func (m *WorkspaceManager) Diff(wid string) (DiffResult, error) {
	s, err := m.Get(wid)
	if err != nil {
		return DiffResult{}, err
	}
	if err := s.RequireLocal(); err != nil {
		return DiffResult{}, err
	}
	dir, base := s.diffBase()
	res, err := CollectDiffAgainst(dir, s.Info().Branch, base)
	res.TaskID = s.ID
	return res, err
}

// diffBase 返回改动在哪个目录里算、和哪条分支比；base 为空表示用默认主分支。
func (s *Workspace) diffBase() (dir, base string) {
	dir, base = s.EffectiveDir(), s.BaseBranch
	if s.Kind == WorkspaceKindLocal && dir != s.Dir {
		base = ""
		if root, ok := DetectMainGitRoot(dir); ok {
			base = DetectDefaultBranch(root)
		}
	}
	return dir, base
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
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventWorkspaceUpdated,
		WorkspaceID: s.ID,
		Detail:      "重命名为 " + trimmed,
		At:          time.Now(),
	})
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
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventWorkspaceUpdated,
		WorkspaceID: s.ID,
		Detail:      strings.TrimSpace(status),
		At:          time.Now(),
	})
	return s, nil
}

// Notify 为工作区记录一条新通知并递增未读计数；远程访问开着时也推到配对的手机。
func (m *WorkspaceManager) Notify(wid, title, body string) (*Workspace, error) {
	return m.notify(wid, title, body, true)
}

// NotifyWithoutPush 与 Notify 相同，但不推到手机：Mac 上的界面转述它已经显示过的通知时用。
func (m *WorkspaceManager) NotifyWithoutPush(wid, title, body string) (*Workspace, error) {
	return m.notify(wid, title, body, false)
}

func (m *WorkspaceManager) notify(wid, title, body string, push bool) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" && body == "" {
		return nil, fmt.Errorf("通知标题与内容不能同时为空")
	}
	now := time.Now()
	n := &WorkspaceNotification{Title: title, Body: body, At: now}
	s.mu.Lock()
	s.unread++
	s.lastNotify = n
	s.mu.Unlock()
	m.PublishEvent(Event{
		Type:        EventNotification,
		WorkspaceID: s.ID,
		Detail:      body,
		At:          now,
		Data:        map[string]any{"title": title, "body": body, "push": push},
	})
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
		// 打回之后意见要发给远端 Agent，发不了就别留下一个它永远看不到的「已打回」。
		if s.Kind == WorkspaceKindSSH && !s.remoteAgentReady(s.main()) {
			return nil, ErrNoRemoteAgent
		}
		state = ReviewRejected
	}
	s.mu.Lock()
	if s.ReviewState == ReviewMerged && state != ReviewNone {
		s.mu.Unlock()
		return nil, fmt.Errorf("工作区已合并，请重新开始一轮工作后再评审")
	}
	s.ReviewState, s.ReviewNote = state, note
	s.mu.Unlock()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventReviewUpdated,
		WorkspaceID: s.ID,
		State:       state,
		Detail:      note,
		At:          time.Now(),
	})
	return s, nil
}

// FormatSendBack 把批注与打回备注格式化成给 agent 看的 Markdown 文本。
func FormatSendBack(comments []SendBackComment, note string) string {
	var b strings.Builder
	header, oldSide := "[hivetty 评审回传] 请根据以下评审意见继续修改：\n", "（旧版本）"
	if englishUI() {
		header, oldSide = "[hivetty review feedback] Please keep working based on the review comments below:\n", " (old version)"
	}
	b.WriteString(header)
	if strings.TrimSpace(note) != "" {
		b.WriteString("\n" + strings.TrimSpace(note) + "\n")
	}
	for _, c := range comments {
		side := ""
		if c.Side == "old" {
			side = oldSide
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
	if s.Kind == WorkspaceKindSSH && !s.remoteAgentReady(main) {
		return nil, ErrNoRemoteAgent
	}
	if reason, blocked := s.inputBlock(main); blocked {
		return nil, &TerminalBusyError{Reason: reason}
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
	main.hookState = ""
	main.hookInfo = ""
	s.mu.Unlock()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventReviewUpdated,
		WorkspaceID: s.ID,
		TerminalID:  MainTerminalID,
		State:       ReviewRejected,
		Detail:      strings.TrimSpace(note),
		At:          time.Now(),
	})
	return s, nil
}

// Merge 把 worktree 工作区的分支合并回默认主分支（冲突自动回滚）。必须先评审通过。
func (m *WorkspaceManager) Merge(wid string) (string, error) {
	s, err := m.Get(wid)
	if err != nil {
		return "", err
	}
	if err := s.RequireLocal(); err != nil {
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
	m.saveStateBestEffort()
	m.endReview(s, "工作区已合并") // 合并过的改动不用再审，也不能接着往里发意见
	m.PublishEvent(Event{
		Type:        EventMergeCompleted,
		WorkspaceID: s.ID,
		State:       ReviewMerged,
		Detail:      s.Branch + " -> " + base,
		At:          time.Now(),
	})
	return out, nil
}

// InvalidateDiffStat 清除工作区的 diff 统计缓存（供还原 hunk 或 git commit 后立即刷新侧栏徽章）。
func (w *Workspace) InvalidateDiffStat() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.cachedDiffStat = DiffStat{}
	w.cachedDiffAt = time.Time{}
	w.dirBranchCache = nil
	w.mu.Unlock()
}

// Hook 处理 agent 上报的状态；返回 false 表示 epoch 过期被丢弃。
func (m *WorkspaceManager) Hook(wid string, epoch int, state, detail string) (bool, error) {
	s, err := m.Get(wid)
	if err != nil {
		return false, err
	}
	switch state {
	case AgentStateWorking, AgentStateBlocked, AgentStateDone, AgentStateIdle:
	default:
		return false, fmt.Errorf("hook 只能上报 working / blocked / done / idle，收到 %q", state)
	}
	return s.ApplyHook(epoch, state, detail), nil
}
