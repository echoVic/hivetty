package engine

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ── 审查循环的执行 ──
//
// 每个进行中的循环有一个 goroutine，定时（或被 hook 叫醒）看一眼现状：该发消息就发，
// 有结果就交给 reviewState.next。只看现状、不攒事件，所以升级 daemon 期间错过的结果接上后还能看到。
//
// Workspace.review 存进去之后不再改动，读的人拿 mu 取指针就行；改的人先拿 reviewMu，一次只走一步。

const (
	defaultReviewTick       = time.Second      // 多久看一次现状
	defaultReviewSilence    = 2 * time.Minute  // 轮到的一方多久没动静就暂停
	defaultReviewWait       = 10 * time.Minute // 轮到的一方一直在忙，消息等多久还没发出去就暂停
	defaultReviewWriteLimit = 5 * time.Second  // 终端这么久收不进消息，就当 Agent 卡死了
)

// ReviewLoopRequest 是开始一个审查循环的参数。
type ReviewLoopRequest struct {
	Reviewer  string `json:"reviewer,omitempty"`   // "claude" | "codex"，空表示和作者不同的那个
	MaxRounds int    `json:"max_rounds,omitempty"` // 1 到 5，0 表示默认
	Focus     string `json:"focus,omitempty"`
	Confirm   bool   `json:"confirm,omitempty"`
}

// ReviewLoop 返回工作区的审查循环（可能已经结束），没有则为 nil。
func (s *Workspace) ReviewLoop() *ReviewLoop {
	if l := s.reviewSnapshot(); l != nil {
		return &l.ReviewLoop
	}
	return nil
}

func (s *Workspace) reviewSnapshot() *reviewState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.review
}

// mainAgent 看进程，返回主终端前台正在跑的 Agent，没有则为空。
// 被挂起（Ctrl-Z）或在后台的不算：这时接收输入的是 Shell。
func (s *Workspace) mainAgent() string {
	t := s.main()
	if exited, _ := t.PTY.Exited(); exited {
		return ""
	}
	snap, ok := snapshotProcesses() // 不用共用的快照：那份可能是一秒前的，Agent 刚好在这一秒里退出
	if !ok {
		return ""
	}
	for pid, p := range snap.procs {
		if !strings.Contains(p.Stat, "+") { // 进程树保持原样，只是不认后台进程的命令
			p.Cmd = ""
			snap.procs[pid] = p
		}
	}
	name, _ := detectActiveProcess([]int{t.PTY.Pid()}, snap)
	return name
}

var errNoReviewAuthor = errors.New("主终端里跑的不是 Claude Code 或 Codex")

// StartReviewLoop 在工作区里打开一个只读的审查方，开始第一轮。
func (m *WorkspaceManager) StartReviewLoop(wid string, req ReviewLoopRequest) (ReviewLoop, error) {
	s, err := m.Get(wid)
	if err != nil {
		return ReviewLoop{}, err
	}
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	l, ag, err := m.prepareReview(s, req)
	if err != nil {
		return ReviewLoop{}, err
	}
	patch, fingerprint, err := collectReviewPatch(l.Dir, l.Base)
	if err != nil {
		return ReviewLoop{}, err
	}
	if patch == "" {
		return ReviewLoop{}, errors.New("没有改动可审")
	}
	file, err := writeReviewPatch(l.ID, l.Round, patch)
	if err != nil {
		return ReviewLoop{}, err
	}
	// 第一句话作为启动参数带过去，「是否信任此目录」的弹窗不会吃掉它。
	prompt := reviewPrompt(l, file)
	cmd, err := reviewerCommand(ag, l.Dir, reviewDir(l.ID), "", prompt)
	if err != nil {
		_ = os.RemoveAll(reviewDir(l.ID))
		return ReviewLoop{}, err
	}
	if old := s.reviewSnapshot(); old != nil {
		_ = m.CloseTerminal(s.ID, old.ReviewerTID) // 用户可能早就关了
	}
	l.StartedAt = time.Now()
	// 标记要在终端第一次存盘前就带上，见 restoreState。
	t, err := m.spawnTerminal(s.ID, "agent", bilingual("审查 · ", "Review · ")+reviewAgentTitle(l.Reviewer), l.Dir, "horizontal", cmd, "", l.ID)
	if err != nil {
		_ = os.RemoveAll(reviewDir(l.ID))
		return ReviewLoop{}, err
	}
	l.ReviewerTID = t.ID
	l = l.next(reviewEvent{kind: reviewSent, at: l.StartedAt, fingerprint: fingerprint, head: messageHead(prompt)})
	s.mu.Lock()
	approved := s.ReviewState == ReviewApproved
	if approved { // 接下来代码还会变，以前的「已通过」不算数了
		s.ReviewState, s.ReviewNote = ReviewNone, ""
	}
	s.mu.Unlock()
	m.storeReview(s, l)
	if approved {
		m.PublishEvent(Event{Type: EventReviewUpdated, WorkspaceID: s.ID, State: ReviewNone})
	}
	m.superviseReview(s, l.ID)
	return l.ReviewLoop, nil
}

// prepareReview 检查能不能开始，填好循环的初始状态。
func (m *WorkspaceManager) prepareReview(s *Workspace, req ReviewLoopRequest) (l reviewState, reviewer Agent, err error) {
	if err := s.RequireLocal(); err != nil {
		return l, reviewer, err
	}
	if m.reviewsFrozen.Load() {
		return l, reviewer, errors.New("后台服务正在升级，稍后再试")
	}
	s.mu.Lock()
	merged, prev := s.ReviewState == ReviewMerged, s.review
	s.mu.Unlock()
	if prev != nil && prev.Phase != LoopDone {
		return l, reviewer, errors.New("已经有一个审查在进行")
	}
	if merged {
		return l, reviewer, errors.New("工作区已合并，没有改动可审")
	}
	author := s.mainAgent()
	if !slices.Contains(reviewAgents, author) {
		return l, reviewer, errNoReviewAuthor
	}
	st, reason := s.DetectTerminalState(s.main())
	if st == AgentStateBlocked {
		return l, reviewer, errors.New("作者在等你确认，处理完再开始")
	}
	if agentWorking(st, reason) {
		return l, reviewer, errors.New("作者正在干活，停下来再开始")
	}
	name := strings.ToLower(strings.TrimSpace(req.Reviewer))
	if name == "" {
		name = m.defaultReviewer(author)
	}
	if !slices.Contains(reviewAgents, name) {
		return l, reviewer, errors.New("审查方只支持 Claude Code 和 Codex")
	}
	reviewer, ok := m.lookupAgent(name)
	if !ok {
		return l, reviewer, fmt.Errorf("没有安装 %s", reviewAgentTitle(name))
	}
	rounds := req.MaxRounds
	if rounds == 0 {
		rounds = DefaultReviewRounds
	}
	if rounds < 1 || rounds > MaxReviewRounds {
		return l, reviewer, fmt.Errorf("轮数要在 1 到 %d 之间", MaxReviewRounds)
	}
	dir, base, err := s.reviewScope()
	if err != nil {
		return l, reviewer, err
	}
	reply, _ := s.AgentReply()
	return reviewState{
		ReviewLoop: ReviewLoop{
			ID: NewTaskID("review"), Author: author, Reviewer: name, Round: 1, MaxRounds: rounds,
			Focus: strings.TrimSpace(req.Focus), Confirm: req.Confirm, Phase: LoopReviewing,
		},
		Dir: dir, Base: base, AuthorReply: reply,
	}, reviewer, nil
}

// defaultReviewer 选和作者不同的那个，没装就用同一个，另开一个会话。
func (m *WorkspaceManager) defaultReviewer(author string) string {
	for _, name := range reviewAgents {
		if ag, ok := m.lookupAgent(name); ok && name != author && ag.Available() {
			return name
		}
	}
	return author
}

// ContinueReviewLoop 让暂停的循环接着走；停在「先给我看」时把意见发给作者，
// findings 是用户改过以后的意见，nil 表示照原样发。
func (m *WorkspaceManager) ContinueReviewLoop(wid string, findings []ReviewFinding) (ReviewLoop, error) {
	return m.commandReview(wid, func(s *Workspace, l *reviewState) (reviewEvent, error) {
		switch l.Phase {
		case LoopConfirm:
			if findings == nil {
				findings = l.Rounds[len(l.Rounds)-1].Findings
			} else {
				checked, err := checkFindings(findings, l.Dir)
				if err != nil {
					return reviewEvent{}, err
				}
				findings = checked
			}
			if len(mustFix(findings)) == 0 {
				return reviewEvent{}, errors.New("没有要发给作者的意见")
			}
			return reviewEvent{kind: reviewSend, findings: findings}, nil
		case LoopPaused:
			if !slices.Contains(reviewAgents, s.mainAgent()) {
				return reviewEvent{}, errNoReviewAuthor
			}
			return reviewEvent{kind: reviewContinue}, nil
		}
		return reviewEvent{}, errors.New("审查正在进行，没有暂停")
	})
}

// StopReviewLoop 停止循环。正在干活的一方不打断，只是不再往下走。
func (m *WorkspaceManager) StopReviewLoop(wid string) (ReviewLoop, error) {
	return m.commandReview(wid, func(*Workspace, *reviewState) (reviewEvent, error) {
		return reviewEvent{kind: reviewStop, detail: "已停止"}, nil
	})
}

func (m *WorkspaceManager) commandReview(wid string, decide func(*Workspace, *reviewState) (reviewEvent, error)) (ReviewLoop, error) {
	s, err := m.Get(wid)
	if err != nil {
		return ReviewLoop{}, err
	}
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if m.reviewsFrozen.Load() {
		return ReviewLoop{}, errors.New("后台服务正在升级，稍后再试")
	}
	l := s.reviewSnapshot()
	if l == nil || l.Phase == LoopDone {
		return ReviewLoop{}, errors.New("没有正在进行的审查")
	}
	ev, err := decide(s, l)
	if err != nil {
		return ReviewLoop{}, err
	}
	next := m.advanceReview(s, *l, ev)
	s.wakeReview()
	return next.ReviewLoop, nil
}

// interruptReview 在主终端重启之前把循环暂停，免得把旧进程退出当成作者走了。
func (m *WorkspaceManager) interruptReview(s *Workspace, detail string) {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if l := s.reviewSnapshot(); l != nil && l.Phase != LoopDone {
		m.advanceReview(s, *l, reviewEvent{kind: reviewInterrupt, detail: detail})
	}
}

// endReview 结束循环，删掉导出的 patch。没有正在进行的循环时什么都不做，返回 false。
func (m *WorkspaceManager) endReview(s *Workspace, detail string) bool {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	l := s.reviewSnapshot()
	if l == nil || l.Phase == LoopDone {
		return false
	}
	m.advanceReview(s, *l, reviewEvent{kind: reviewStop, detail: detail})
	return true
}

// advanceReview 记下发生的事，返回新的状态。调用时要持有 s.reviewMu。
func (m *WorkspaceManager) advanceReview(s *Workspace, l reviewState, ev reviewEvent) reviewState {
	if ev.at.IsZero() {
		ev.at = time.Now()
	}
	next := l.next(ev)
	m.storeReview(s, next)
	return next
}

func (m *WorkspaceManager) storeReview(s *Workspace, l reviewState) {
	s.mu.Lock()
	s.review = &l
	s.mu.Unlock()
	if l.Phase == LoopDone {
		_ = os.RemoveAll(reviewDir(l.ID))
	}
	m.saveStateBestEffort()
	m.PublishEvent(Event{Type: EventReviewLoop, WorkspaceID: s.ID, State: l.Phase, Detail: l.Detail})
}

// superviseReview 跟着一个循环走，直到它结束。
func (m *WorkspaceManager) superviseReview(s *Workspace, id string) {
	wake := make(chan struct{}, 1)
	s.mu.Lock()
	s.reviewWake = wake
	s.mu.Unlock()
	go func() {
		tick := time.NewTicker(m.reviewTick)
		defer tick.Stop()
		for m.stepReview(s, id) {
			select {
			case <-wake:
			case <-tick.C:
			}
		}
	}()
}

// wakeReview 让循环马上看一眼现状，不等下一次定时检查。
func (s *Workspace) wakeReview() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.reviewWake <- struct{}{}:
	default:
	}
}

// stepReview 看一眼现状，走一步。返回 false 表示不用再跟了。
func (m *WorkspaceManager) stepReview(s *Workspace, id string) bool {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	l := s.reviewSnapshot()
	if l == nil || l.ID != id || l.Phase == LoopDone || m.isClosed() {
		return false
	}
	if m.reviewsFrozen.Load() {
		return true
	}
	ev, ok := m.observeReview(s, *l)
	if !ok {
		return true
	}
	if m.isClosed() { // daemon 正在退出，终端是它关的，下次启动后是「暂停」
		return false
	}
	next := m.advanceReview(s, *l, ev)
	// 已经暂停着、原因却变了的也要说：本来会自己接着走，现在要等用户了。
	if (next.Phase != l.Phase || next.Detail != l.Detail) && (!next.Running() || next.Phase == LoopConfirm) {
		_, _ = m.Notify(s.ID, "审查", next.Detail)
	}
	return next.Phase != LoopDone
}

// observeReview 看现在发生了什么；该发消息时在这里发。没有新情况时 ok 为 false。
func (m *WorkspaceManager) observeReview(s *Workspace, l reviewState) (ev reviewEvent, ok bool) {
	reviewer, err := s.Terminal(l.ReviewerTID)
	if err != nil || terminalExited(reviewer) {
		return reviewEvent{kind: reviewStop, detail: "审查方的终端已经关了"}, true
	}
	phase := l.Phase
	if l.PausedIdle { // 暂停只是猜的，还要留意结果，该发的也照样发
		phase = l.PausedFrom
	}
	if phase != LoopReviewing && phase != LoopFixing {
		return ev, false
	}
	author := s.main()
	if terminalExited(author) {
		return reviewEvent{kind: reviewStop, detail: "作者的终端已经退出"}, true
	}
	turn := reviewer
	if phase == LoopFixing {
		turn = author
	}
	if l.SentAt.IsZero() {
		if st, reason := s.DetectTerminalState(turn); l.busy(st, reason) {
			// 等用户确认时不算：那已经列在「等你处理」里了。
			stuck := st != AgentStateBlocked && l.Phase != LoopPaused && time.Since(l.WaitSince) >= m.reviewWait
			return reviewEvent{kind: reviewStuck}, stuck
		}
		if phase == LoopFixing {
			return m.askAuthor(s, l)
		}
		return m.askReviewer(s, l, reviewer)
	}
	if reply, done := s.turnSince(turn, l.SentAt, l.SentHead, l.SentThread); done {
		if phase == LoopFixing {
			return reviewEvent{kind: reviewAuthorDone, reply: reply, changed: l.codeChanged()}, true
		}
		findings, err := parseFindings(reply, l.Dir)
		if err != nil {
			return reviewEvent{kind: reviewUnreadable}, true
		}
		return reviewEvent{kind: reviewAnswered, findings: findings, changed: l.codeChanged()}, true
	}
	if l.Phase != LoopPaused && m.turnSilent(s, l, turn) {
		return reviewEvent{kind: reviewSilent}, true
	}
	return ev, false
}

// busy 报告轮到的一方是不是还腾不出手收消息。
//
// 按 Esc 打断没有 hook，状态会停在 working 好几分钟。因为没动静暂停时已经认定它停了，
// 所以比那一刻更早的 working 依据不算数，否则点了「继续」也发不出去。之后新报的 working
// 是它又接了别的活。看最近的输出猜的，依据时间总是现在，所以也算忙；但 hook 报的状态还有效时
// 只看 hook，这时有没有输出都不影响。
func (l reviewState) busy(st string, reason StateReason) bool {
	return st == AgentStateBlocked || agentWorking(st, reason) && !reason.At.Before(l.SilentAt)
}

// agentWorking 报告跑着 Agent 的终端是不是真的在干活。前台有别的进程、有命令正在执行都不算：
// Agent 里总有别的进程（MCP 服务也是），在 Shell 里手动启动的 Agent 自己就是那条正在执行的命令。
func agentWorking(st string, reason StateReason) bool {
	return st == AgentStateWorking && reason.Source != "process" && reason.Source != "osc133"
}

func terminalExited(t *WorkspaceTerminal) bool {
	exited, _ := t.PTY.Exited()
	return exited
}

// codeChanged 报告请人审之后代码变没变。
func (l reviewState) codeChanged() bool {
	_, now, err := collectReviewPatch(l.Dir, l.Base)
	return err != nil || now != l.Fingerprint
}

func (m *WorkspaceManager) askAuthor(s *Workspace, l reviewState) (reviewEvent, bool) {
	if !slices.Contains(reviewAgents, s.mainAgent()) { // 可能已经回到 Shell，贴进去会被当成命令执行
		return reviewEvent{kind: reviewInterrupt, detail: "主终端里的 Agent 已经退出"}, true
	}
	return m.sendReview(s, MainTerminalID, authorPrompt(l), "")
}

func (m *WorkspaceManager) askReviewer(s *Workspace, l reviewState, t *WorkspaceTerminal) (reviewEvent, bool) {
	if l.Retried {
		reply, _ := s.turnSince(t, time.Time{}, l.SentHead, l.SentThread)
		_, problem := parseFindings(reply, l.Dir)
		if problem == nil {
			problem = errors.New(bilingual("看不懂", "unreadable"))
		}
		return m.sendReview(s, t.ID, reviewRetryPrompt(problem), "")
	}
	patch, fingerprint, err := collectReviewPatch(l.Dir, l.Base)
	if err != nil {
		return reviewEvent{kind: reviewInterrupt, detail: err.Error()}, true
	}
	if patch == "" {
		return reviewEvent{kind: reviewStop, detail: "改动已经全部撤回，没有可审的了"}, true
	}
	file, err := writeReviewPatch(l.ID, l.Round, patch)
	if err != nil {
		return reviewEvent{kind: reviewInterrupt, detail: err.Error()}, true
	}
	return m.sendReview(s, t.ID, reviewPrompt(l, file), fingerprint)
}

func (m *WorkspaceManager) sendReview(s *Workspace, tid, text, fingerprint string) (reviewEvent, bool) {
	t, err := s.Terminal(tid)
	if err != nil {
		return reviewEvent{}, false
	}
	// 写的时候拿着 reviewMu，重启和归档都在等它：Agent 卡死不读输入时不能一直等下去。
	lift := t.PTY.LimitWrites(m.reviewWriteLimit)
	defer lift()
	s.mu.Lock()
	thread := t.AgentSessionID
	s.mu.Unlock()
	at := time.Now()
	if err := m.Input(s.ID, tid, InputRequest{Data: text, Paste: true, Submit: true}); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) { // 可能已经写进去一部分，自动重发会重复
			return reviewEvent{kind: reviewInterrupt, detail: "终端没有反应，消息没有发出去"}, true
		}
		return reviewEvent{}, false // 正好弹出确认框，或刚退出：下次再看
	}
	return reviewEvent{kind: reviewSent, at: at, fingerprint: fingerprint, head: messageHead(text), thread: thread}, true
}

// messageHead 是一条消息的第一行，最多 200 字节，写法和粘贴进终端的一样。
func messageHead(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(pasteText(text)), "\n")
	n := min(len(line), 200)
	for n < len(line) && !utf8.RuneStart(line[n]) {
		n--
	}
	return strings.TrimSpace(line[:n])
}

// turnSilent 判断轮到的一方是不是停住了。在 Claude Code 里按 Esc 打断时没有 hook，靠这条发现。
// Agent 干活时屏幕上一直有计时在走，所以很久没有输出就是停了；有的状态栏闲着也会刷新，那就看状态。
func (m *WorkspaceManager) turnSilent(s *Workspace, l reviewState, t *WorkspaceTerminal) bool {
	now := time.Now()
	if now.Sub(l.SentAt) < m.reviewSilence {
		return false
	}
	st, _ := s.DetectTerminalState(t)
	if st == AgentStateBlocked { // 在等用户确认，回答后会接着走
		return false
	}
	if now.Sub(t.PTY.LastOutputAt()) >= m.reviewSilence {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// 发出去以后答完、又不是回答我们的，是 Codex 的子 agent：状态是它报的，说明不了轮到的一方也停了。
	if n := len(t.turns); n > 0 && t.turns[n-1].At.After(l.SentAt) {
		return false
	}
	return st != AgentStateWorking && now.Sub(t.stateSince) >= m.reviewSilence
}

// mutesNotify 报告循环进行中这条通知要不要省掉：两边每轮都会「做完了」，全弹出来太吵。
// 因为没动静暂停时也省掉：结果晚到了会自己接着走。等确认和出错照常通知。调用时要持有 s.mu。
func (s *Workspace) mutesNotify(t *WorkspaceTerminal, state string) bool {
	return s.review != nil && (s.review.Running() || s.review.PausedIdle) && (t.ID == MainTerminalID || t.ID == s.review.ReviewerTID) &&
		(state == AgentStateDone || state == AgentStateIdle)
}

// restoredReview 是 daemon 重新启动后循环的状态。adopted 表示两边的进程都接了回来（升级交接），
// 接着走就行；否则进程是新的，正在做的那一步丢了，先暂停。
func restoredReview(l *reviewState, adopted bool) *reviewState {
	if l == nil {
		return nil
	}
	next := *l
	if !adopted {
		next = l.next(reviewEvent{kind: reviewInterrupt, detail: "后台服务重启过"})
	} else if next.waiting() { // 旧版本没有记，交接的那段时间也不该算在内
		next.WaitSince = time.Now()
	}
	return &next
}

// reviewerStarts 让各个审查方的启动命令同时准备：Codex 每次要检查将近一秒，一个等一个会拖慢整个恢复。
// 返回的函数等到准备好为止。升级交接里能接回来的用不着，等接不回来、真的问到时再准备。
func (m *WorkspaceManager) reviewerStarts(st PersistedDaemonState, adopt *adoption) map[string]func() ([]string, error) {
	starts := map[string]func() ([]string, error){}
	for _, pw := range st.Workspaces {
		for _, pt := range pw.Terminals {
			key := terminalKey(pw.ID, pt.ID)
			if pt.ReviewLoop == "" || starts[key] != nil {
				continue
			}
			start := sync.OnceValues(func() ([]string, error) { return m.resumeReviewer(pw.Review, pt, pw.terminalDir(pt)) })
			starts[key] = start
			if isDirUsable(pw.Dir) && (adopt == nil || adopt.terminals[key] == nil) {
				go start()
			}
		}
	}
	return starts
}

// resumeReviewer 组装重新启动审查方的命令，和第一次一样只读。
func (m *WorkspaceManager) resumeReviewer(l *reviewState, pt PersistedTerminal, dir string) ([]string, error) {
	if l == nil || l.ID != pt.ReviewLoop {
		return nil, errors.New("找不到这个审查方属于哪个审查")
	}
	ag, ok := m.lookupAgent(l.Reviewer)
	if !ok {
		return nil, fmt.Errorf("没有安装 %s", reviewAgentTitle(l.Reviewer))
	}
	patchDir := reviewDir(l.ID)
	if l.Phase == LoopDone { // patch 已经删了，终端留着只是方便接着问
		patchDir = ""
	} else if err := os.MkdirAll(patchDir, 0o700); err != nil {
		return nil, err
	}
	return reviewerCommand(ag, dir, patchDir, pt.AgentSessionID, "")
}

// freezeReviews 停住所有循环，并等正在走的那一步走完。升级交接时用，免得两个 daemon 各发一遍。
func (m *WorkspaceManager) freezeReviews() {
	m.reviewsFrozen.Store(true)
	for _, w := range m.List() {
		w.reviewMu.Lock()
		w.reviewMu.Unlock()
	}
}
