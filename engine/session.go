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

	"agentor/engine/pty"
)

// 会话类型、运行状态与评审状态常量。
const (
	SessionKindLocal    = "local"    // 直接在仓库目录里开终端，不建 worktree
	SessionKindWorktree = "worktree" // 独立 git worktree + 分支

	AgentStateWorking = "working"
	AgentStateBlocked = "blocked"
	AgentStateIdle    = "idle"
	AgentStateExited  = "exited"

	ReviewNone     = "none"
	ReviewApproved = "approved"
	ReviewRejected = "rejected"
	ReviewMerged   = "merged"

	// MainTerminalID 是会话主终端的固定 ID（兼容 M0 的 /terminals/agent/ws）。
	MainTerminalID = "agent"
)

// ErrNotApproved 表示会话尚未评审通过，不允许合并（合并闸永远在人）。
var ErrNotApproved = errors.New("engine: 会话尚未评审通过，不能合并")

// StateReason 解释一次 agent_state 判定的依据（供 GUI 悬停查看）。
type StateReason struct {
	Source string    `json:"source"` // "hook" | "heuristic" | "process"
	Rule   string    `json:"rule,omitempty"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

// SessionTerminal 是会话里的一个 PTY 终端。
type SessionTerminal struct {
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
	ID       string
	Role     string
	Title    string
	Alive    bool
	ExitCode int
	Gen      int
	Cols     int
	Rows     int
}

// SessionInfo 是会话的只读快照（可安全复制，供 API/GUI 使用）。
type SessionInfo struct {
	ID, Name, Kind, Branch, Dir, Agent string
	Epoch                              int
	ReviewState, ReviewNote            string
	AgentState                         string
	StateReason                        StateReason
	Terminals                          []TerminalInfo
	Alive                              bool
	ExitCode                           int
	CreatedAt                          time.Time
}

// Session 是一个工作会话：目录（仓库或 worktree）+ 一个主 agent 终端 + 若干辅助终端 + 评审状态。
// ID/Name/Kind/Branch/Dir/Agent/CreatedAt 创建后不变；其余字段由 mu 保护，请用 Info() 读取。
type Session struct {
	ID        string
	Name      string
	Kind      string
	Branch    string
	Dir       string
	Agent     string
	CreatedAt time.Time

	mu          sync.Mutex
	Epoch       int
	ReviewState string
	ReviewNote  string
	terminals   []*SessionTerminal
	argv        []string
	env         []string

	hookState string
	hookEpoch int
	hookAt    time.Time
	hookInfo  string
}

// SessionManager 管理会话的生命周期。
type SessionManager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	orch     *Orchestrator
	agents   map[string]Agent
	order    []string
}

// NewSessionManager 创建会话管理器。
func NewSessionManager(orch *Orchestrator, agents []Agent) *SessionManager {
	m := &SessionManager{
		sessions: make(map[string]*Session),
		orch:     orch,
		agents:   make(map[string]Agent, len(agents)),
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
func (m *SessionManager) Orchestrator() *Orchestrator { return m.orch }

// Agents 返回注册表（按注册顺序）的只读视图。
func (m *SessionManager) Agents() []AgentInfo {
	out := make([]AgentInfo, 0, len(m.order))
	for _, n := range m.order {
		a := m.agents[n]
		out = append(out, a.Info())
	}
	return out
}

// CreateSessionRequest 是创建会话的入参。
type CreateSessionRequest struct {
	Name   string
	Agent  string
	Branch string
	Prompt string
	Kind   string // "local" | "worktree"；空则 shell 为 local，其余为 worktree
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
if [ -n "${AGENTOR_FALLBACK_ZDOTDIR:-}" ]; then
  if [ "${ZDOTDIR+x}" = "x" ]; then
    export AGENTOR_ORIG_ZDOTDIR="$ZDOTDIR"
  fi
  export ZDOTDIR="$AGENTOR_FALLBACK_ZDOTDIR"
  unset AGENTOR_FALLBACK_ZDOTDIR
fi
case "${sh_bin##*/}" in
  zsh|bash|fish) exec "$sh_bin" -l ;;
  *) exec "$sh_bin" ;;
esac`

func buildInteractiveCommand(ag Agent, sessionName, shellBin string) ([]string, []string) {
	env := append([]string{}, ag.Env...)
	baseArgv := make([]string, 0, 1+len(ag.Interactive)+1)
	baseArgv = append(baseArgv, ag.Bin)
	baseArgv = append(baseArgv, ag.Interactive...)
	if ag.Name == "demo" {
		baseArgv = append(baseArgv, sessionName)
		env = append(env, "AGENTOR_DEMO_INTERACTIVE=1")
	}
	if !ag.KeepShell {
		return baseArgv, env
	}
	if shellBin == "" {
		shellBin = DefaultShell()
	}
	if filepath.Base(shellBin) == "zsh" {
		env = append(env, "AGENTOR_PREPARE_ZSH=1")
	}
	argv := make([]string, 0, 5+len(baseArgv))
	argv = append(argv, "/bin/sh", "-c", agentKeepShellScript, "_", shellBin, ag.Name)
	argv = append(argv, baseArgv...)
	return argv, env
}

// Create 创建会话并启动主终端。
func (m *SessionManager) Create(req CreateSessionRequest) (*Session, error) {
	ag, ok := m.agents[req.Agent]
	if !ok {
		return nil, fmt.Errorf("未知 agent %q", req.Agent)
	}
	if req.Name == "" {
		req.Name = req.Agent + " session"
	}
	kind := req.Kind
	switch kind {
	case "":
		if req.Agent == "shell" {
			kind = SessionKindLocal
		} else {
			kind = SessionKindWorktree
		}
	case SessionKindLocal, SessionKindWorktree:
	default:
		return nil, fmt.Errorf("未知会话类型 %q（可选 local / worktree）", kind)
	}

	id := NewTaskID("s")
	var dir, branch string
	switch kind {
	case SessionKindLocal:
		dir = m.orch.RepoDir()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		branch = m.orch.CurrentBranch(dir)
	default:
		if !m.orch.IsGitRepo() {
			// 只允许在空目录里初始化演示仓库；绝不对用户已有的非 git 目录 git init。
			if entries, err := os.ReadDir(m.orch.RepoDir()); err == nil && len(entries) > 0 {
				return nil, fmt.Errorf("%s 不是 git 仓库，无法创建 worktree 会话（请改用本地目录会话）", m.orch.RepoDir())
			}
		}
		branch = req.Branch
		if branch == "" {
			branch = "feat/" + id
		}
		tasks, err := m.orch.CreateWorktrees([]TaskSpec{{ID: id, Name: req.Name, Branch: branch}})
		if err != nil {
			return nil, err
		}
		dir = tasks[0].Dir
		branch = tasks[0].Branch
	}

	// 交互模式：用 Agent.Interactive（claude/codex/opencode 默认空，直接跑 bin；KeepShell 时退出后回落交互式 Shell）。
	argv, env := buildInteractiveCommand(ag, req.Name, DefaultShell())
	ps, err := pty.Spawn(dir, env, defaultCols, defaultRows, argv)
	if err != nil {
		if kind == SessionKindWorktree {
			_ = m.orch.RemoveWorktree(dir)
		}
		return nil, fmt.Errorf("启动 agent PTY: %w", err)
	}

	now := time.Now()
	s := &Session{
		ID: id, Name: req.Name, Kind: kind, Branch: branch, Dir: dir, Agent: req.Agent,
		CreatedAt: now, Epoch: 1, ReviewState: ReviewNone,
		argv: argv, env: env,
		terminals: []*SessionTerminal{{
			ID: MainTerminalID, Role: "agent", Title: req.Agent, PTY: ps, CreatedAt: now,
		}},
	}
	m.mu.Lock()
	m.sessions[id] = s
	m.mu.Unlock()

	// 预填 prompt：等终端就绪（首次输出后连续静默）再 bracketed paste，不自动回车。
	if req.Prompt != "" {
		go func() {
			if !ps.WaitForReady(1500*time.Millisecond, 20*time.Second) {
				log.Printf("session %s: 等待终端就绪超时，放弃注入 prompt", id)
				return
			}
			ps.Write(bracketedPaste(req.Prompt))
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

// List 按创建时间（再按 ID）稳定排序返回所有会话。
func (m *SessionManager) List() []*Session {
	m.mu.Lock()
	out := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s)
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

// CloseAll 停止全部会话的所有终端（daemon 退出、测试清理用）。
func (m *SessionManager) CloseAll() {
	for _, s := range m.List() {
		for _, t := range s.Terminals() {
			_ = t.PTY.StopGraceful(300 * time.Millisecond)
		}
	}
}

// ── Session 方法 ──

func (s *Session) main() *SessionTerminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminals[0]
}

// PTY 返回主终端的 PTY（M0 兼容）。
func (s *Session) PTY() *pty.Session { return s.main().PTY }

// Alive 返回主终端进程是否还活着。
func (s *Session) Alive() bool {
	exited, _ := s.PTY().Exited()
	return !exited
}

// ExitCode 返回主终端退出码（未退出为 0）。
func (s *Session) ExitCode() int {
	_, code := s.PTY().Exited()
	return code
}

// Terminals 返回终端列表快照（主终端在首位）。
func (s *Session) Terminals() []*SessionTerminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*SessionTerminal(nil), s.terminals...)
}

// Terminal 按 ID 查找终端；空 ID 与 "agent" 返回主终端。
func (s *Session) Terminal(tid string) (*SessionTerminal, error) {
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

// ApplyHook 记录 agent 经 hook 上报的状态；epoch 与当前派活编号不符时整条丢弃。
func (s *Session) ApplyHook(epoch int, state, detail string) bool {
	switch state {
	case AgentStateWorking, AgentStateBlocked, AgentStateIdle:
	default:
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.Epoch {
		return false
	}
	s.hookState, s.hookEpoch, s.hookAt, s.hookInfo = state, epoch, time.Now(), detail
	return true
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

// DetectState 判定主终端里 agent 当前在做什么，并给出依据：
// 进程状态（权威）> hook 上报 > 屏幕启发式（blocked）> 输出活跃度（working/idle）。
func (s *Session) DetectState() (string, StateReason) {
	now := time.Now()
	main := s.main()
	if exited, code := main.PTY.Exited(); exited {
		return AgentStateExited, StateReason{Source: "process", Detail: fmt.Sprintf("进程已退出 (code=%d)", code), At: now}
	}
	lastOut := main.PTY.LastOutputAt()

	s.mu.Lock()
	hs, he, hat, hinfo, epoch := s.hookState, s.hookEpoch, s.hookAt, s.hookInfo, s.Epoch
	s.mu.Unlock()
	if hs != "" && he == epoch && (hs == AgentStateBlocked || lastOut.IsZero() || !lastOut.After(hat.Add(2*time.Second))) {
		if hinfo == "" {
			hinfo = "agent 经 hook 上报"
		}
		return hs, StateReason{Source: "hook", Detail: hinfo, At: hat}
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
	return AgentStateIdle, StateReason{Source: "heuristic", Rule: "no_output", Detail: "等待输入", At: now}
}

// Info 返回会话的只读快照（含实时判定的 agent_state）。
func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	info := SessionInfo{
		ID: s.ID, Name: s.Name, Kind: s.Kind, Branch: s.Branch, Dir: s.Dir, Agent: s.Agent,
		Epoch: s.Epoch, ReviewState: s.ReviewState, ReviewNote: s.ReviewNote, CreatedAt: s.CreatedAt,
	}
	terms := append([]*SessionTerminal(nil), s.terminals...)
	s.mu.Unlock()

	for _, t := range terms {
		exited, code := t.PTY.Exited()
		cols, rows := t.PTY.Size()
		info.Terminals = append(info.Terminals, TerminalInfo{
			ID: t.ID, Role: t.Role, Title: t.Title, Alive: !exited, ExitCode: code, Gen: t.Gen, Cols: cols, Rows: rows,
		})
	}
	if len(info.Terminals) > 0 {
		info.Alive = info.Terminals[0].Alive
		info.ExitCode = info.Terminals[0].ExitCode
	}
	info.AgentState, info.StateReason = s.DetectState()
	return info
}

// ── SessionManager：终端 / 生命周期 / 评审 ──

// AddTerminal 在会话目录里新开一个 PTY 终端。cmd 为空时 shell 角色用默认 shell，agent 角色用会话 agent 的命令。
func (m *SessionManager) AddTerminal(sid, role, title string, cmd []string) (*SessionTerminal, error) {
	s, err := m.Get(sid)
	if err != nil {
		return nil, err
	}
	if role == "" {
		role = "shell"
	}
	if role != "shell" && role != "agent" {
		return nil, fmt.Errorf("未知终端角色 %q（可选 shell / agent）", role)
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
	ps, err := pty.Spawn(s.Dir, env, defaultCols, defaultRows, cmd)
	if err != nil {
		return nil, fmt.Errorf("启动终端: %w", err)
	}
	t := &SessionTerminal{ID: NewTaskID("t"), Role: role, Title: title, PTY: ps, CreatedAt: time.Now()}
	s.mu.Lock()
	s.terminals = append(s.terminals, t)
	s.mu.Unlock()
	return t, nil
}

// CloseTerminal 关闭一个辅助终端；主终端不可关（请用重启或归档）。
func (m *SessionManager) CloseTerminal(sid, tid string) error {
	s, err := m.Get(sid)
	if err != nil {
		return err
	}
	if tid == "" || tid == MainTerminalID {
		return fmt.Errorf("主终端不能关闭，请使用重启或归档会话")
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
			return fmt.Errorf("主终端不能关闭，请使用重启或归档会话")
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
func (m *SessionManager) Restart(sid string) (*Session, error) {
	s, err := m.Get(sid)
	if err != nil {
		return nil, err
	}
	old := s.main()
	_ = old.PTY.StopGraceful(time.Second)
	ps, err := pty.Spawn(s.Dir, s.env, defaultCols, defaultRows, s.argv)
	if err != nil {
		return nil, fmt.Errorf("重启主终端: %w", err)
	}
	s.mu.Lock()
	s.terminals[0] = &SessionTerminal{
		ID: MainTerminalID, Role: "agent", Title: old.Title, PTY: ps, Gen: old.Gen + 1, CreatedAt: time.Now(),
	}
	s.Epoch++
	s.ReviewState, s.ReviewNote = ReviewNone, ""
	s.hookState, s.hookInfo = "", ""
	s.mu.Unlock()
	return s, nil
}

// Archive 结束会话：worktree 会话先预检未提交改动，有改动直接拒绝（终端保持原样，
// 让人回终端里提交或丢弃）；干净才关闭终端并删除 worktree。
func (m *SessionManager) Archive(sid string) error {
	s, err := m.Get(sid)
	if err != nil {
		return err
	}
	if s.Kind == SessionKindWorktree {
		files, err := m.orch.DirtyFiles(s.Dir)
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
	if s.Kind == SessionKindWorktree {
		if err := m.orch.RemoveWorktree(s.Dir); err != nil {
			return err
		}
	}
	m.mu.Lock()
	delete(m.sessions, sid)
	m.mu.Unlock()
	return nil
}

// Diff 采集会话目录相对 main 的全部改动。
func (m *SessionManager) Diff(sid string) (DiffResult, error) {
	s, err := m.Get(sid)
	if err != nil {
		return DiffResult{}, err
	}
	res, err := CollectDiff(s.Dir, s.Branch)
	res.TaskID = s.ID
	return res, err
}

// SetReview 记录评审结论。
func (m *SessionManager) SetReview(sid, verdict, note string) (*Session, error) {
	s, err := m.Get(sid)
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
		return nil, fmt.Errorf("会话已合并，请重新开始一轮工作后再评审")
	}
	s.ReviewState, s.ReviewNote = state, note
	s.mu.Unlock()
	return s, nil
}

// FormatSendBack 把批注与打回备注格式化成给 agent 看的 Markdown 文本。
func FormatSendBack(comments []SendBackComment, note string) string {
	var b strings.Builder
	b.WriteString("[agentor 评审回传] 请根据以下评审意见继续修改：\n")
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
func (m *SessionManager) SendBack(sid string, comments []SendBackComment, note string, submit bool) (*Session, error) {
	s, err := m.Get(sid)
	if err != nil {
		return nil, err
	}
	if len(comments) == 0 && strings.TrimSpace(note) == "" {
		return nil, fmt.Errorf("没有可回传的批注或备注")
	}
	main := s.main()
	if exited, _ := main.PTY.Exited(); exited {
		return nil, fmt.Errorf("主终端已退出，请先重启会话再回传")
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

// Merge 把 worktree 会话的分支合并回 main（冲突自动回滚）。必须先评审通过。
func (m *SessionManager) Merge(sid string) (string, error) {
	s, err := m.Get(sid)
	if err != nil {
		return "", err
	}
	if s.Kind != SessionKindWorktree {
		return "", fmt.Errorf("本地目录会话没有独立分支，无需合并")
	}
	s.mu.Lock()
	state := s.ReviewState
	s.mu.Unlock()
	if state == ReviewMerged {
		return "", fmt.Errorf("会话 %s 已合并", sid)
	}
	if state != ReviewApproved {
		return "", ErrNotApproved
	}
	out, err := m.orch.MergeDir(s.Dir, s.Branch, s.Name)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	s.ReviewState = ReviewMerged
	s.mu.Unlock()
	return out, nil
}

// Hook 处理 agent 上报的状态；返回 false 表示 epoch 过期被丢弃。
func (m *SessionManager) Hook(sid string, epoch int, state, detail string) (bool, error) {
	s, err := m.Get(sid)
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
