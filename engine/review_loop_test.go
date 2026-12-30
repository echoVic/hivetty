package engine

import (
	"testing"
	"time"
)

var (
	must1    = ReviewFinding{Severity: SeverityMust, File: "a.go", Line: 3, Body: "会崩溃"}
	must2    = ReviewFinding{Severity: SeverityMust, File: "b.go", Line: 0, Body: "没写"}
	suggest1 = ReviewFinding{Severity: SeveritySuggest, File: "a.go", Line: 9, Body: "可以更短"}
)

func newLoop(max int, confirm bool) reviewState {
	return reviewState{ReviewLoop: ReviewLoop{
		ID: "r1", Author: "claude", Reviewer: "codex", Round: 1, MaxRounds: max, Confirm: confirm, Phase: LoopReviewing,
	}}
}

func TestReviewLoopSteps(t *testing.T) {
	at := time.Now()
	sent := reviewEvent{kind: reviewSent, at: at, fingerprint: "f1"}
	sentAuthor := reviewEvent{kind: reviewSent, at: at}
	answer := func(fs ...ReviewFinding) reviewEvent {
		return reviewEvent{kind: reviewAnswered, at: at, findings: fs}
	}
	bad := reviewEvent{kind: reviewUnreadable, at: at}
	fixed := reviewEvent{kind: reviewAuthorDone, at: at, reply: "改了", changed: true}
	refused := reviewEvent{kind: reviewAuthorDone, at: at, reply: "不该改"}
	silent := reviewEvent{kind: reviewSilent, at: at}
	stuck := reviewEvent{kind: reviewStuck, at: at}
	cont := reviewEvent{kind: reviewContinue, at: at}
	restarted := reviewEvent{kind: reviewInterrupt, at: at, detail: "主终端重启过"}
	stop := reviewEvent{kind: reviewStop, at: at, detail: "已停止"}

	for _, c := range []struct {
		name    string
		max     int
		confirm bool
		events  []reviewEvent
		phase   string
		result  string
		detail  string
		round   int
		pending bool // 有消息还没发
	}{
		{"没有意见就通过", 3, false, []reviewEvent{sent, answer()}, LoopDone, LoopPassed, "审查通过", 1, false},
		{"只有建议也算通过", 3, false, []reviewEvent{sent, answer(suggest1)}, LoopDone, LoopPassed, "审查通过，还有 1 条建议", 1, false},
		{"必须改的发给作者", 3, false, []reviewEvent{sent, answer(must1, suggest1)}, LoopFixing, "", "", 1, true},
		{"作者改完进下一轮", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed}, LoopReviewing, "", "", 2, true},
		{"改了再过", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed, sent, answer()}, LoopDone, LoopPassed, "审查通过", 2, false},
		{"最后一轮不再发给作者", 2, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed, sent, answer(must1, must2)}, LoopDone, LoopUnresolved, "审完 2 轮，还有 2 个必须改的问题", 2, false},
		{"只审一轮", 1, false, []reviewEvent{sent, answer(must1)}, LoopDone, LoopUnresolved, "审完 1 轮，还有 1 个必须改的问题", 1, false},
		{"没改又坚持就是谈不拢", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, refused, sent, answer(must1)}, LoopDone, LoopDisagreed, "作者没有改代码，审查方仍然坚持，需要你来定", 2, false},
		{"没改但审查方接受理由", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, refused, sent, answer()}, LoopDone, LoopPassed, "审查通过", 2, false},
		{"格式不对先重答一次", 3, false, []reviewEvent{sent, bad}, LoopReviewing, "", "", 1, true},
		{"两次格式不对就暂停", 3, false, []reviewEvent{sent, bad, sent, bad}, LoopPaused, "", "审查方两次都没有按格式回答", 1, false},
		{"继续后重审这一轮，又有一次重答机会", 3, false, []reviewEvent{sent, bad, sent, bad, cont, sent, bad}, LoopReviewing, "", "", 1, true},
		{"审的时候代码变了", 3, false, []reviewEvent{sent, {kind: reviewAnswered, at: at, changed: true}}, LoopPaused, "", "审查期间代码变了，意见的行号对不上", 1, false},
		{"审查方没动静", 3, false, []reviewEvent{sent, silent}, LoopPaused, "", "Codex 停了一阵，没有交出结果", 1, false},
		{"没动静之后又交了结果", 3, false, []reviewEvent{sent, silent, answer()}, LoopDone, LoopPassed, "审查通过", 1, false},
		{"作者没动静", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, silent}, LoopPaused, "", "Claude Code 停了一阵，没有交出结果", 1, false},
		{"作者没动静，继续就重发", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, silent, cont}, LoopFixing, "", "", 1, true},
		{"发给作者的意见一直发不出去", 3, false, []reviewEvent{sent, answer(must1), stuck}, LoopPaused, "", "Claude Code 一直在忙，等它停下来再发", 1, false},
		{"请人复审一直发不出去", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, fixed, stuck}, LoopPaused, "", "Codex 一直在忙，等它停下来再发", 2, false},
		{"一直在忙，停下来就发出去了", 3, false, []reviewEvent{sent, answer(must1), stuck, sentAuthor}, LoopFixing, "", "", 1, false},
		{"一直在忙，点了继续接着等", 3, false, []reviewEvent{sent, answer(must1), stuck, cont}, LoopFixing, "", "", 1, true},
		{"一直在忙时重启过，不再自己发", 3, false, []reviewEvent{sent, answer(must1), stuck, restarted, sentAuthor}, LoopPaused, "", "主终端重启过", 1, false},
		{"已经暂停了就不换原因", 3, false, []reviewEvent{sent, answer(must1), stuck, stuck, silent}, LoopPaused, "", "Claude Code 一直在忙，等它停下来再发", 1, false},
		{"发出去以后不算在等", 3, false, []reviewEvent{sent, stuck}, LoopReviewing, "", "", 1, false},
		{"重启后暂停，迟到的结果不算", 3, false, []reviewEvent{sent, restarted, answer()}, LoopPaused, "", "主终端重启过", 1, false},
		{"先给用户看", 3, true, []reviewEvent{sent, answer(must1)}, LoopConfirm, "", "第 1 轮有 1 个必须改的问题，看过再发给作者", 1, false},
		{"等用户看时重启不受影响", 3, true, []reviewEvent{sent, answer(must1), restarted}, LoopConfirm, "", "第 1 轮有 1 个必须改的问题，看过再发给作者", 1, false},
		{"看过再发", 3, true, []reviewEvent{sent, answer(must1), {kind: reviewSend, at: at, findings: []ReviewFinding{must2}}}, LoopFixing, "", "", 1, true},
		{"随时能停", 3, false, []reviewEvent{sent, answer(must1), sentAuthor, stop}, LoopDone, LoopStopped, "已停止", 1, false},
		{"暂停时也能停", 3, false, []reviewEvent{sent, restarted, stop}, LoopDone, LoopStopped, "已停止", 1, false},
		{"结束后不再变", 3, false, []reviewEvent{sent, answer(), stop, cont}, LoopDone, LoopPassed, "审查通过", 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLoop(c.max, c.confirm)
			for _, ev := range c.events {
				l = l.next(ev)
			}
			if l.Phase != c.phase || l.Result != c.result || l.Detail != c.detail || l.Round != c.round {
				t.Errorf("得到 %s/%s 第 %d 轮 %q，应为 %s/%s 第 %d 轮 %q", l.Phase, l.Result, l.Round, l.Detail, c.phase, c.result, c.round, c.detail)
			}
			if l.Running() && l.Phase != LoopConfirm && l.SentAt.IsZero() != c.pending {
				t.Errorf("还没发的消息: %v，应为 %v", l.SentAt.IsZero(), c.pending)
			}
		})
	}
}

// 状态是整份换掉的，旧的那份可能正被界面读着。
func TestReviewStepLeavesOldStateAlone(t *testing.T) {
	l := newLoop(3, true).next(reviewEvent{kind: reviewSent, at: time.Now()}).next(reviewEvent{kind: reviewAnswered, findings: []ReviewFinding{must1}})
	next := l.next(reviewEvent{kind: reviewSend, findings: []ReviewFinding{must2}})
	if got := l.must(); len(got) != 1 || got[0] != must1 {
		t.Errorf("旧状态被改了: %+v", got)
	}
	if got := next.must(); len(got) != 1 || got[0] != must2 {
		t.Errorf("发给作者的应是用户改过的: %+v", got)
	}
}

// 因为没动静暂停时记下时刻，重发这一步时还要用；这一步有了下文就不再作数。
func TestReviewLoopRemembersSilence(t *testing.T) {
	at := time.Now()
	sent := reviewEvent{kind: reviewSent, at: at}
	quiet := at.Add(time.Minute)
	paused := newLoop(3, false).next(sent).next(reviewEvent{kind: reviewSilent, at: quiet})
	if !paused.SilentAt.Equal(quiet) {
		t.Errorf("暂停时记下: %v", paused.SilentAt)
	}
	resumed := paused.next(reviewEvent{kind: reviewContinue, at: at})
	if !resumed.SilentAt.Equal(quiet) {
		t.Errorf("继续后还在: %v", resumed.SilentAt)
	}
	if got := resumed.next(sent); !got.SilentAt.IsZero() {
		t.Errorf("重发以后清掉: %v", got.SilentAt)
	}
	late := paused.next(reviewEvent{kind: reviewAnswered, at: at, findings: []ReviewFinding{must1}})
	if late.Phase != LoopFixing || !late.SilentAt.IsZero() {
		t.Errorf("结果来了就清掉: %s %v", late.Phase, late.SilentAt)
	}
}

// 每次轮到发消息时记下从什么时候开始等的，发出去就清掉，点「继续」重新算。
func TestReviewLoopRemembersWait(t *testing.T) {
	at := time.Now()
	n := 0
	step := func(l reviewState, ev reviewEvent) (reviewState, time.Time) {
		n++
		ev.at = at.Add(time.Duration(n) * time.Minute)
		return l.next(ev), ev.at
	}
	l := newLoop(3, false)
	check := func(what string, want time.Time) {
		t.Helper()
		if !l.WaitSince.Equal(want) {
			t.Errorf("%s: %v，应为 %v", what, l.WaitSince, want)
		}
	}
	var now time.Time
	l, _ = step(l, reviewEvent{kind: reviewSent})
	check("发出去了，没有在等", time.Time{})
	l, now = step(l, reviewEvent{kind: reviewUnreadable})
	check("让审查方重答", now)
	l, _ = step(l, reviewEvent{kind: reviewSent})
	check("重答的话发出去了", time.Time{})
	l, now = step(l, reviewEvent{kind: reviewAnswered, findings: []ReviewFinding{must1}})
	check("意见要发给作者", now)
	silentAt := at.Add(-time.Hour)
	l.SilentAt = silentAt
	l, _ = step(l, reviewEvent{kind: reviewStuck})
	check("等太久暂停了", time.Time{})
	if !l.PausedIdle || !l.SilentAt.Equal(silentAt) {
		t.Errorf("还要自己发，SilentAt 不动: %v %v", l.PausedIdle, l.SilentAt)
	}
	l, now = step(l, reviewEvent{kind: reviewContinue})
	check("点了继续，重新算", now)
	l, _ = step(l, reviewEvent{kind: reviewSent})
	check("意见发出去了", time.Time{})
	l, now = step(l, reviewEvent{kind: reviewAuthorDone, reply: "改了", changed: true})
	check("请人复审", now)

	c := newLoop(3, true).next(reviewEvent{kind: reviewSent, at: at}).next(reviewEvent{kind: reviewAnswered, at: at, findings: []ReviewFinding{must1}})
	if !c.WaitSince.IsZero() {
		t.Errorf("等用户看意见时没有消息要发: %v", c.WaitSince)
	}
	if c = c.next(reviewEvent{kind: reviewSend, at: at.Add(time.Hour), findings: []ReviewFinding{must1}}); !c.WaitSince.Equal(at.Add(time.Hour)) {
		t.Errorf("用户看完要发给作者: %v", c.WaitSince)
	}
}

// 旧版本的状态没有记开始等的时间，daemon 停着的那段也不算在内，都从接回来时算起。
func TestRestoredReviewStartsWaitingAgain(t *testing.T) {
	waiting := newLoop(3, false)
	waiting.Phase = LoopFixing
	for name, since := range map[string]time.Time{"没有记": {}, "记的是升级前": time.Now().Add(-time.Hour)} {
		l := waiting
		l.WaitSince = since
		got := restoredReview(&l, true)
		if got.Phase != LoopFixing || time.Since(got.WaitSince) > time.Minute {
			t.Errorf("%s: %s %v", name, got.Phase, got.WaitSince)
		}
		if !l.WaitSince.Equal(since) {
			t.Errorf("%s: 旧的那份被改了", name)
		}
	}
	sent := waiting
	sent.SentAt = time.Now()
	if got := restoredReview(&sent, true); !got.WaitSince.IsZero() {
		t.Errorf("已经发出去了: %v", got.WaitSince)
	}
}
