package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// OutputOptions 控制终端输出快照的裁剪方式。
type OutputOptions struct {
	Lines    int
	MaxBytes int
	Raw      bool
}

// TerminalOutput 是终端末尾文本输出的快照视图。
type TerminalOutput struct {
	WorkspaceID string `json:"workspace_id"`
	TerminalID  string `json:"terminal_id"`
	Text        string `json:"text"`
	Lines       int    `json:"lines"`
	TotalBytes  int    `json:"total_bytes"`
	Truncated   bool   `json:"truncated,omitempty"`
	Alive       bool   `json:"alive"`
	ExitCode    int    `json:"exit_code"`
	AgentState  string `json:"agent_state"`
}

// InputRequest 描述向指定终端发送的输入或控制信号。
type InputRequest struct {
	Data      string `json:"data,omitempty"`
	Paste     bool   `json:"paste,omitempty"`
	Submit    bool   `json:"submit,omitempty"`
	Interrupt bool   `json:"interrupt,omitempty"`
	BumpEpoch bool   `json:"bump_epoch,omitempty"`

	// Images 是图片文件的绝对路径，在 Data 之前逐张单独粘贴（见 writePastes），给 agent 附图用。
	// 非空时 Data 也按 bracketed paste 写入。
	Images []string `json:"images,omitempty"`

	// Force 表示调用方知道终端在等人回答，就是要把这些内容发给那个确认框。
	// 不带时遇到确认框不发送，返回 *TerminalBusyError。
	Force bool `json:"force,omitempty"`
}

// WaitOptions 描述阻塞等待终端状态或输出模式的条件。
type WaitOptions struct {
	States    []string
	Pattern   string
	Timeout   time.Duration
	TailLines int
}

// WaitResult 是 Wait 返回的结构化等待结果。
type WaitResult struct {
	Matched     bool        `json:"matched"`
	TimedOut    bool        `json:"timed_out,omitempty"`
	WorkspaceID string      `json:"workspace_id"`
	TerminalID  string      `json:"terminal_id"`
	State       string      `json:"state"`
	StateReason StateReason `json:"state_reason"`
	Alive       bool        `json:"alive"`
	ExitCode    int         `json:"exit_code"`
	Output      string      `json:"output"`
	ElapsedMs   int64       `json:"elapsed_ms"`
}

// RestartOptions 控制主终端重启策略，可选通过原生 session ID 续接对话。
type RestartOptions struct {
	Resume    bool   `json:"resume,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// RunOptions 描述在工作区内以可见窗格执行一条命令的参数。
type RunOptions struct {
	Command   []string
	ShellCmd  string
	Title     string
	Dir       string
	Split     string // "" | "horizontal" | "vertical"
	Wait      bool
	Timeout   time.Duration
	TailLines int
}

// RunResult 是 Run 返回的结构化命令启动/完成结果。
type RunResult struct {
	WorkspaceID string `json:"workspace_id"`
	TerminalID  string `json:"terminal_id"`
	Title       string `json:"title,omitempty"`
	Split       string `json:"split,omitempty"`
	Alive       bool   `json:"alive"`
	Exited      bool   `json:"exited"`
	ExitCode    int    `json:"exit_code"`
	TimedOut    bool   `json:"timed_out,omitempty"`
	Output      string `json:"output,omitempty"`
	ElapsedMs   int64  `json:"elapsed_ms,omitempty"`
}

func tailLinesText(text string, limit int) (string, int, bool) {
	if text == "" {
		return "", 0, false
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	lines := strings.Split(norm, "\n")
	truncated := false
	if limit > 0 && len(lines) > limit {
		lines = lines[len(lines)-limit:]
		truncated = true
	}
	return strings.Join(lines, "\n"), len(lines), truncated
}

// Output 读取工作区内指定终端的尾部输出（默认去除 ANSI 控制符并按行数截断）。
func (m *WorkspaceManager) Output(wid, tid string, opts OutputOptions) (TerminalOutput, error) {
	s, err := m.Get(wid)
	if err != nil {
		return TerminalOutput{}, err
	}
	term, err := s.Terminal(tid)
	if err != nil {
		return TerminalOutput{}, err
	}
	linesLimit := opts.Lines
	if linesLimit <= 0 {
		linesLimit = 100
	} else if linesLimit > 5000 {
		linesLimit = 5000
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 65536
	} else if maxBytes > 1<<20 {
		maxBytes = 1 << 20
	}

	raw := term.PTY.Tail(maxBytes)
	totalBytes := len(term.PTY.Scrollback())
	truncated := totalBytes > len(raw)

	text := string(raw)
	if !opts.Raw {
		text = stripANSI(raw)
	}
	trimmed, lineCount, lineTrunc := tailLinesText(text, linesLimit)
	if lineTrunc {
		truncated = true
	}
	exited, exitCode := term.PTY.Exited()
	st, _ := s.DetectTerminalState(term)
	return TerminalOutput{
		WorkspaceID: s.ID,
		TerminalID:  term.ID,
		Text:        trimmed,
		Lines:       lineCount,
		TotalBytes:  totalBytes,
		Truncated:   truncated,
		Alive:       !exited,
		ExitCode:    exitCode,
		AgentState:  st,
	}, nil
}

// ScreenText 返回终端渲染后的屏幕文字末尾 lines 行（默认 200，上限 2000）。
// 有无头屏幕仿真器时读渲染结果，全屏 TUI 也可读；否则回退为去 ANSI 的原始输出。
func (m *WorkspaceManager) ScreenText(wid, tid string, lines int) (string, error) {
	s, err := m.Get(wid)
	if err != nil {
		return "", err
	}
	term, err := s.Terminal(tid)
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 200
	} else if lines > 2000 {
		lines = 2000
	}
	text, ok := term.PTY.ScreenText()
	if !ok {
		text = stripANSI(term.PTY.Tail(65536))
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimRight(text, "\n \t")
	out, _, _ := tailLinesText(text, lines)
	return out, nil
}

// Input 向指定终端写入文本/bracketed paste、回车提交或 Ctrl-C 中断，并按需同步派活状态。
func (m *WorkspaceManager) Input(wid, tid string, req InputRequest) error {
	s, err := m.Get(wid)
	if err != nil {
		return err
	}
	term, err := s.Terminal(tid)
	if err != nil {
		return err
	}
	if exited, _ := term.PTY.Exited(); exited {
		return fmt.Errorf("终端 %s/%s 已退出", s.ID, term.ID)
	}
	if !req.Force && !req.Interrupt && (req.Submit || req.Data != "" || len(req.Images) > 0) {
		if reason, blocked := s.inputBlock(term); blocked {
			return &TerminalBusyError{Reason: reason}
		}
	}
	if len(req.Images) > 0 && s.Kind == WorkspaceKindSSH { // 图片是本机路径，先传到远端
		ctx, cancel := context.WithTimeout(context.Background(), sshInputUploadTimeout)
		defer cancel()
		if req.Images, err = UploadSSHFiles(ctx, s.SSHHost, req.Images); err != nil {
			return err
		}
	}
	if req.Interrupt {
		if err := term.PTY.Interrupt(); err != nil {
			return fmt.Errorf("发送中断失败: %w", err)
		}
	}
	if len(req.Images) > 0 || (req.Data != "" && req.Paste) {
		if err := writePastes(term.PTY, req.Images, req.Data, req.Submit); err != nil {
			return fmt.Errorf("写入粘贴数据失败: %w", err)
		}
	} else if req.Data != "" {
		payload := []byte(req.Data)
		if req.Submit && !strings.HasSuffix(req.Data, "\r") && !strings.HasSuffix(req.Data, "\n") {
			payload = append(payload, '\r')
		}
		if _, err := term.PTY.Write(payload); err != nil {
			return fmt.Errorf("写入终端失败: %w", err)
		}
	} else if req.Submit {
		if _, err := term.PTY.Write([]byte("\r")); err != nil {
			return fmt.Errorf("提交回车失败: %w", err)
		}
	}

	if req.Submit || req.Interrupt {
		term.PTY.ClearProgramStatus(AgentStateDone, AgentStateError)
	}

	var prevState string
	clearedDone := false
	s.mu.Lock()
	if req.Submit || req.Interrupt {
		if term.hookState == AgentStateDone {
			term.hookState = ""
			term.hookInfo = ""
			prevState = term.lastState
			clearedDone = true
		}
	}
	if req.BumpEpoch {
		s.Epoch++
		term.hookState = ""
		term.hookInfo = ""
	}
	s.mu.Unlock()

	if clearedDone {
		cur, reason := s.DetectTerminalState(term)
		if cur != prevState {
			s.mu.Lock()
			term.lastState = cur
			s.mu.Unlock()
			m.PublishEvent(Event{
				Type:        EventTerminalState,
				WorkspaceID: s.ID,
				TerminalID:  term.ID,
				State:       cur,
				PrevState:   prevState,
				Detail:      reason.Detail,
				At:          reason.At,
			})
		}
	}
	return nil
}

// Wait 阻塞等待指定终端达到目标状态或匹配输出正则，直到条件满足、超时或 ctx 取消。
func (m *WorkspaceManager) Wait(ctx context.Context, wid, tid string, opts WaitOptions) (WaitResult, error) {
	s, err := m.Get(wid)
	if err != nil {
		return WaitResult{}, err
	}
	term, err := s.Terminal(tid)
	if err != nil {
		return WaitResult{}, err
	}

	states := opts.States
	if len(states) == 0 {
		states = []string{AgentStateBlocked, AgentStateError, AgentStateDone, AgentStateIdle, AgentStateExited}
	}
	var re *regexp.Regexp
	if strings.TrimSpace(opts.Pattern) != "" {
		re, err = regexp.Compile(opts.Pattern)
		if err != nil {
			return WaitResult{}, fmt.Errorf("pattern 正则无效: %w", err)
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	} else if timeout > 30*time.Minute {
		timeout = 30 * time.Minute
	}
	tailLines := opts.TailLines
	if tailLines <= 0 {
		tailLines = 40
	}

	start := time.Now()
	evaluate := func() (WaitResult, bool) {
		st, reason := s.DetectTerminalState(term)
		exited, code := term.PTY.Exited()
		clean := stripANSI(term.PTY.Tail(32 * 1024))
		tail, _, _ := tailLinesText(clean, tailLines)

		stateOK := slices.Contains(states, st)
		patOK := re == nil || re.MatchString(clean)
		matched := stateOK && patOK
		return WaitResult{
			Matched:     matched,
			WorkspaceID: s.ID,
			TerminalID:  term.ID,
			State:       st,
			StateReason: reason,
			Alive:       !exited,
			ExitCode:    code,
			Output:      tail,
			ElapsedMs:   time.Since(start).Milliseconds(),
		}, matched
	}

	if res, ok := evaluate(); ok {
		return res, nil
	}

	evCh, unsub := m.SubscribeEvents()
	defer unsub()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			res, ok := evaluate()
			res.TimedOut = !ok
			return res, ctx.Err()
		case <-timer.C:
			res, ok := evaluate()
			res.TimedOut = !ok
			return res, nil
		case ev := <-evCh:
			if ev.WorkspaceID == s.ID && (ev.TerminalID == "" || ev.TerminalID == term.ID) {
				if res, ok := evaluate(); ok {
					return res, nil
				}
			}
		case <-tick.C:
			if res, ok := evaluate(); ok {
				return res, nil
			}
		}
	}
}

// RestartWithOptions 优雅停止主终端并重新拉起；opts.Resume 为 true 且存在可用 session ID 时优先原生续接对话。
func (m *WorkspaceManager) RestartWithOptions(wid string, opts RestartOptions) (*Workspace, error) {
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	if s.Kind == WorkspaceKindSSH {
		opts = RestartOptions{} // 会话在远端，不能在本机续接
	}
	m.interruptReview(s, "主终端重启过")
	old := s.main()
	_ = old.PTY.StopGraceful(time.Second)

	s.mu.Lock()
	newEpoch := s.Epoch + 1
	oldSID := old.AgentSessionID
	oldResumeAg := old.ResumeAgent
	oldPermMode := old.PermissionMode
	wsName := s.Name
	wsAgent := s.Agent
	baseArgv := append([]string(nil), s.argv...)
	baseEnv := append([]string(nil), s.env...)
	s.mu.Unlock()
	session := ""
	if s.Kind == WorkspaceKindSSH {
		s.endRemote([]*WorkspaceTerminal{old}, false)
		session = s.newRemoteSession()
		if baseArgv, err = m.sshTerminal(s, MainTerminalID, session).command(); err != nil {
			return nil, err
		}
	}

	spawnArgv := baseArgv
	spawnEnv := baseEnv
	sid := strings.TrimSpace(opts.SessionID)
	resumeAg := ""
	permMode := ""
	resumed := false

	if opts.Resume || sid != "" {
		if sid == "" {
			sid = oldSID
			resumeAg = oldResumeAg
		}
		if sid == oldSID {
			permMode = oldPermMode
		}
		if sid == "" {
			exAg, exID := ExtractAgentSessionID(stripANSI(old.PTY.Scrollback()))
			if exID != "" {
				sid = exID
				resumeAg = exAg
			}
		}
		if resumeAg == "" {
			if oldResumeAg != "" {
				resumeAg = oldResumeAg
			} else if SupportsNativeResume(wsAgent) {
				resumeAg = wsAgent
			} else if SupportsNativeResume(old.detectedAgent) {
				resumeAg = old.detectedAgent
			}
		}
		if sid != "" && SupportsNativeResume(resumeAg) {
			if ag, ok := m.lookupAgent(resumeAg); ok && ag.Available() {
				spawnArgv, spawnEnv = buildResumeInteractiveCommand(ag, wsName, sid, permMode, DefaultShell())
				resumed = true
			}
		}
	}

	finalEnv := m.workspaceEnv(spawnEnv, s.ID, MainTerminalID, newEpoch)
	ps, err := pty.Spawn(s.Dir, finalEnv, defaultCols, defaultRows, spawnArgv)
	if err != nil {
		return nil, fmt.Errorf("重启主终端: %w", err)
	}

	nextSID, nextResumeAg, nextPermMode := "", "", ""
	if resumed {
		nextSID, nextResumeAg, nextPermMode = sid, resumeAg, permMode
	}

	now := time.Now()
	s.mu.Lock()
	newMain := &WorkspaceTerminal{
		ID:             MainTerminalID,
		Role:           "agent",
		Title:          old.Title,
		InitialDir:     s.Dir,
		PTY:            ps,
		RemoteSession:  session,
		Gen:            old.Gen + 1,
		AgentSessionID: nextSID,
		ResumeAgent:    nextResumeAg,
		PermissionMode: nextPermMode,
		Resumed:        resumed,
		spawnEpoch:     newEpoch,
		lastState:      AgentStateIdle,
		CreatedAt:      now,
	}
	s.terminals[0] = newMain
	s.Epoch = newEpoch
	s.ReviewState, s.ReviewNote = ReviewNone, ""
	s.hookState, s.hookInfo, s.hookAgent = "", "", ""
	s.detectedAgent, s.activeCmd = "", ""
	s.cachedDiffAt = time.Time{}
	// 重启不再跑 setup。还没交出去的任务接着交，但不替用户回车；续接会话时不需要它了。
	s.setup = nil
	if p := s.pending; p != nil {
		s.pending = nil
		if !resumed {
			s.pending = &pendingPrompt{Text: p.Text, Images: p.Images}
		}
	}
	pending := s.pending != nil
	s.mu.Unlock()

	if pending {
		go m.superviseLaunch(s, ps)
	}
	m.watchTerminalExit(s, newMain)
	m.ensureWatcher()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type:        EventWorkspaceUpdated,
		WorkspaceID: s.ID,
		TerminalID:  MainTerminalID,
		State:       AgentStateIdle,
		At:          now,
		Data:        map[string]any{"resumed": resumed, "session_id": nextSID, "epoch": newEpoch},
	})
	m.PublishEvent(Event{
		Type:        EventTerminalState,
		WorkspaceID: s.ID,
		TerminalID:  MainTerminalID,
		State:       AgentStateIdle,
		At:          now,
	})
	return s, nil
}

// Run 在工作区内新开一个可见终端/分屏执行指定命令，可选阻塞等待其退出并返回退出码与尾部输出。
func (m *WorkspaceManager) Run(ctx context.Context, wid string, opts RunOptions) (RunResult, error) {
	var argv []string
	var rawLabel string
	switch {
	case len(opts.Command) > 0:
		argv = append([]string(nil), opts.Command...)
		rawLabel = strings.Join(opts.Command, " ")
	case strings.TrimSpace(opts.ShellCmd) != "":
		argv = []string{"/bin/sh", "-c", opts.ShellCmd}
		rawLabel = opts.ShellCmd
	default:
		return RunResult{}, fmt.Errorf("command 不能为空")
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = shortenCmdLabel(rawLabel, 24)
	}
	normSplit := normalizeSplitDir(opts.Split)
	start := time.Now()
	term, err := m.AddTerminalSplit(wid, "shell", title, opts.Dir, normSplit, argv)
	if err != nil {
		return RunResult{}, err
	}
	res := RunResult{
		WorkspaceID: wid,
		TerminalID:  term.ID,
		Title:       title,
		Split:       normSplit,
		Alive:       true,
	}
	if !opts.Wait {
		return res, nil
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	} else if timeout > 30*time.Minute {
		timeout = 30 * time.Minute
	}
	tailLines := opts.TailLines
	if tailLines <= 0 {
		tailLines = 100
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-term.PTY.Done():
	case <-timer.C:
		res.TimedOut = true
	case <-ctx.Done():
		res.TimedOut = true
		err = ctx.Err()
	}

	// waitLoop 在 close(done) 前写入 exited 与 exitCode。
	exited, exitCode := term.PTY.Exited()
	clean := stripANSI(term.PTY.Tail(64 * 1024))
	tail, _, _ := tailLinesText(clean, tailLines)
	res.Alive = !exited
	res.Exited = exited
	res.ExitCode = exitCode
	res.Output = tail
	res.ElapsedMs = time.Since(start).Milliseconds()
	return res, err
}

// ErrPermissionStale 表示要应答的权限请求已不是当前这一次（已被处理，或已换成新的请求）。
var ErrPermissionStale = errors.New("权限请求已变化")

// SendPermissionKeys 在确认 seq 仍是主终端当前待确认的权限请求后，把应答按键写入主终端。
// 核对与写入在同一把工作区锁内完成，避免屏幕已变化时按键落到别处；同一次请求只能应答一次。
func (m *WorkspaceManager) SendPermissionKeys(wid string, seq uint64, keys []byte) error {
	s, err := m.Get(wid)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.terminals) == 0 || s.permission == nil || s.permission.Seq != seq || s.hookState != AgentStateBlocked {
		return ErrPermissionStale
	}
	main := s.terminals[0]
	if exited, _ := main.PTY.Exited(); exited {
		return fmt.Errorf("终端 %s/%s 已退出", s.ID, main.ID)
	}
	if _, err := main.PTY.Write(keys); err != nil {
		return fmt.Errorf("写入终端失败: %w", err)
	}
	s.permission = nil
	return nil
}
