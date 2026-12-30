package engine

import (
	"fmt"
	"slices"
	"time"
)

// ── 审查循环 ──
//
// 一个 Agent 写，另一个 Agent 审：必须改的意见发回给作者，改完再审，直到没有必须改的问题。
// 这个文件只管状态和「发生了什么 → 变成什么样」，不碰终端和文件；动手的部分在 review_run.go。

// 循环走到了哪一步。
const (
	LoopReviewing = "reviewing" // 审查方在审
	LoopConfirm   = "confirm"   // 意见等用户看过再发给作者
	LoopFixing    = "fixing"    // 作者在改
	LoopPaused    = "paused"    // 停着，等用户点继续或停止
	LoopDone      = "done"      // 结束了，结果在 Result 里
)

// 循环结束时的结果。
const (
	LoopPassed     = "passed"     // 没有必须改的意见
	LoopUnresolved = "unresolved" // 轮数用完，还有必须改的
	LoopDisagreed  = "disagreed"  // 作者没改，审查方仍然坚持
	LoopStopped    = "stopped"    // 用户停止，或一方的终端没了
)

// 意见的轻重。只有 SeverityMust 会发给作者。
const (
	SeverityMust    = "must"
	SeveritySuggest = "suggest"
)

const (
	DefaultReviewRounds = 3
	MaxReviewRounds     = 5
)

// ReviewFinding 是审查方提的一条意见。
type ReviewFinding struct {
	Severity string `json:"severity"`
	File     string `json:"file"` // 相对仓库根目录
	Line     int    `json:"line"` // 改动后文件里的行号，0 表示说的不是某一行
	Body     string `json:"body"`
}

// ReviewRound 是一轮审查的结果。
type ReviewRound struct {
	N        int             `json:"n"`
	Findings []ReviewFinding `json:"findings"`
	At       time.Time       `json:"at"`
}

// ReviewLoop 是一个工作区的审查循环，给界面和命令行看。
type ReviewLoop struct {
	ID          string        `json:"id"`
	Author      string        `json:"author"`   // "claude" | "codex"
	Reviewer    string        `json:"reviewer"` // "claude" | "codex"
	ReviewerTID string        `json:"reviewer_tid"`
	Round       int           `json:"round"` // 正在进行第几轮，从 1 开始
	MaxRounds   int           `json:"max_rounds"`
	Focus       string        `json:"focus,omitempty"`   // 用户要求重点看什么
	Confirm     bool          `json:"confirm,omitempty"` // 每轮先给用户看
	Phase       string        `json:"phase"`
	Result      string        `json:"result,omitempty"`
	Detail      string        `json:"detail,omitempty"` // 为什么停下、暂停，或在等什么
	Rounds      []ReviewRound `json:"rounds,omitempty"` // 已经审完的各轮
	StartedAt   time.Time     `json:"started_at"`
	EndedAt     time.Time     `json:"ended_at,omitzero"`
}

// Running 报告循环是不是正在自己往下走（不含暂停和结束）。
func (l *ReviewLoop) Running() bool {
	return l != nil && l.Phase != LoopPaused && l.Phase != LoopDone
}

// must 返回最近一轮里必须改的意见。
func (l *ReviewLoop) must() []ReviewFinding {
	if len(l.Rounds) == 0 {
		return nil
	}
	return mustFix(l.Rounds[len(l.Rounds)-1].Findings)
}

func mustFix(fs []ReviewFinding) []ReviewFinding {
	var out []ReviewFinding
	for _, f := range fs {
		if f.Severity == SeverityMust {
			out = append(out, f)
		}
	}
	return out
}

// reviewState 是循环的全部状态，写进状态文件。存进 Workspace 之后不再改动，要变就整份换掉。
type reviewState struct {
	ReviewLoop
	Dir           string    `json:"dir"`  // 仓库根目录
	Base          string    `json:"base"` // 审查范围从哪个提交开始，整个循环不变
	SentAt        time.Time `json:"sent_at,omitzero"`
	SentHead      string    `json:"sent_head,omitempty"`      // 最近发出去的那条消息的第一行，靠它认出哪一轮是回答我们的
	SentThread    string    `json:"sent_thread,omitempty"`    // 发的时候那个终端里的会话，不知道时为空
	WaitSince     time.Time `json:"wait_since,omitzero"`      // 这一步的消息从什么时候开始等着发，发出去就清掉
	Fingerprint   string    `json:"fingerprint,omitempty"`    // 最近一次请人审时改动的指纹
	Retried       bool      `json:"retried,omitempty"`        // 这一轮已经让审查方重答过一次
	AuthorReply   string    `json:"author_reply,omitempty"`   // 作者最后一条回复
	AuthorChanged bool      `json:"author_changed,omitempty"` // 作者收到上一轮意见后改过代码
	PausedFrom    string    `json:"paused_from,omitempty"`    // 暂停前在哪一步
	PausedIdle    bool      `json:"paused_idle,omitempty"`    // 暂停只是猜的（没动静、一直在忙），情况变了就自己接着走
	SilentAt      time.Time `json:"silent_at,omitzero"`       // 什么时候因为没动静暂停的，重发出去之后清掉
}

type reviewEventKind int

const (
	reviewSent       reviewEventKind = iota // 消息发给了轮到的一方，带 head 和 thread；请人审时带 fingerprint
	reviewAnswered                          // 审查方交了意见；changed 表示审的期间代码变了
	reviewUnreadable                        // 审查方的回复解析不了
	reviewAuthorDone                        // 作者答完了；changed 表示改过代码
	reviewSilent                            // 轮到的一方很久没有动静
	reviewStuck                             // 轮到的一方一直在忙，消息等了很久还没发出去
	reviewInterrupt                         // daemon 或主终端重启过；detail 写明是哪个
	reviewSend                              // 用户看过意见，发给作者；findings 是改过以后的
	reviewContinue                          // 用户点了继续
	reviewStop                              // 用户停止，或一方的终端没了；detail 写明原因
)

type reviewEvent struct {
	kind        reviewEventKind
	at          time.Time
	findings    []ReviewFinding
	reply       string
	fingerprint string
	head        string // 消息的第一行，见 messageHead
	thread      string // 消息发到哪个会话
	changed     bool
	detail      string
}

// waiting 报告这一步的消息是不是还没发出去。
func (l reviewState) waiting() bool {
	return l.SentAt.IsZero() && (l.Phase == LoopReviewing || l.Phase == LoopFixing)
}

// next 返回事件发生后的状态。SentAt 为零表示这一步的消息还没发，由执行的一方去发。
func (l reviewState) next(ev reviewEvent) reviewState {
	next := l.step(ev)
	switch {
	case !next.waiting():
		next.WaitSince = time.Time{}
	case !l.waiting():
		next.WaitSince = ev.at
	}
	return next
}

func (l reviewState) step(ev reviewEvent) reviewState {
	if l.Phase == LoopDone {
		return l
	}
	switch ev.kind {
	case reviewStop:
		return l.finish(LoopStopped, ev.detail, ev.at)
	case reviewInterrupt:
		if l.Phase == LoopConfirm { // 等着用户看意见，没有东西会丢
			return l
		}
		return l.pause(ev.detail)
	case reviewContinue:
		if l.Phase != LoopPaused {
			return l
		}
		l = l.resume()
		l.SentAt, l.Retried = time.Time{}, false // 这一步从头再来
		return l
	}
	if l.Phase == LoopPaused {
		if !l.PausedIdle || ev.kind == reviewSilent || ev.kind == reviewStuck {
			return l
		}
		l = l.resume() // 暂停只是猜的，结果来了、消息发出去了就接着走
		l.SilentAt = time.Time{}
	}

	switch {
	case ev.kind == reviewSent:
		l.SentAt, l.SilentAt = ev.at, time.Time{}
		l.SentHead, l.SentThread = ev.head, ev.thread
		if ev.fingerprint != "" {
			l.Fingerprint = ev.fingerprint
		}
	case ev.kind == reviewSilent && (l.Phase == LoopReviewing || l.Phase == LoopFixing):
		l = l.pause(fmt.Sprintf("%s 停了一阵，没有交出结果", l.turnTitle()))
		l.PausedIdle, l.SilentAt = true, ev.at
	case ev.kind == reviewStuck && l.waiting():
		l = l.pause(fmt.Sprintf("%s 一直在忙，等它停下来再发", l.turnTitle()))
		l.PausedIdle = true
	case ev.kind == reviewUnreadable && l.Phase == LoopReviewing:
		if l.Retried {
			return l.pause("审查方两次都没有按格式回答")
		}
		l.Retried, l.SentAt = true, time.Time{}
	case ev.kind == reviewAnswered && l.Phase == LoopReviewing:
		return l.answered(ev)
	case ev.kind == reviewSend && l.Phase == LoopConfirm:
		l.Rounds = slices.Clone(l.Rounds)
		l.Rounds[len(l.Rounds)-1].Findings = ev.findings
		return l.fix()
	case ev.kind == reviewAuthorDone && l.Phase == LoopFixing:
		l.AuthorReply, l.AuthorChanged = ev.reply, ev.changed
		l.Phase, l.Round = LoopReviewing, l.Round+1
		l.SentAt, l.Retried = time.Time{}, false
	}
	return l
}

func (l reviewState) answered(ev reviewEvent) reviewState {
	if ev.changed {
		return l.pause("审查期间代码变了，意见的行号对不上")
	}
	l.Rounds = append(slices.Clip(l.Rounds), ReviewRound{N: l.Round, Findings: ev.findings, At: ev.at})
	must := len(l.must())
	switch {
	case must == 0 && len(ev.findings) == 0:
		return l.finish(LoopPassed, "审查通过", ev.at)
	case must == 0:
		return l.finish(LoopPassed, fmt.Sprintf("审查通过，还有 %d 条建议", len(ev.findings)), ev.at)
	case l.Round > 1 && !l.AuthorChanged:
		return l.finish(LoopDisagreed, "作者没有改代码，审查方仍然坚持，需要你来定", ev.at)
	case l.Round >= l.MaxRounds:
		return l.finish(LoopUnresolved, fmt.Sprintf("审完 %d 轮，还有 %d 个必须改的问题", l.Round, must), ev.at)
	case l.Confirm:
		l.Phase, l.Detail = LoopConfirm, fmt.Sprintf("第 %d 轮有 %d 个必须改的问题，看过再发给作者", l.Round, must)
		return l
	}
	return l.fix()
}

func (l reviewState) fix() reviewState {
	l.Phase, l.Detail, l.SentAt = LoopFixing, "", time.Time{}
	return l
}

func (l reviewState) pause(detail string) reviewState {
	if l.Phase != LoopPaused {
		l.PausedFrom = l.Phase
	}
	l.Phase, l.Detail, l.PausedIdle = LoopPaused, detail, false
	return l
}

func (l reviewState) resume() reviewState {
	l.Phase, l.Detail, l.PausedFrom, l.PausedIdle = l.PausedFrom, "", "", false
	return l
}

func (l reviewState) finish(result, detail string, at time.Time) reviewState {
	l.Phase, l.Result, l.Detail, l.EndedAt = LoopDone, result, detail, at
	l.PausedFrom, l.PausedIdle = "", false
	return l
}

// turnTitle 是轮到的一方给人看的名字。
func (l reviewState) turnTitle() string {
	if l.Phase == LoopFixing {
		return reviewAgentTitle(l.Author)
	}
	return reviewAgentTitle(l.Reviewer)
}

// reviewAgentTitle 是给人看的名字，如 "Claude Code"。
func reviewAgentTitle(name string) string {
	if ent, ok := LookupCatalogEntry(name); ok && ent.DisplayName != "" {
		return ent.DisplayName
	}
	return name
}
