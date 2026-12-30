package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// restart 模拟 daemon 冷启动：旧的退出，新的从状态文件恢复。
func (lt *loopTest) restart(agents ...Agent) {
	lt.t.Helper()
	next := newWorkspaceTestManager(lt.t, lt.repo, agents...)
	next.reviewTick = lt.m.reviewTick
	next.SetStatePath(lt.m.StatePath())
	lt.m.CloseAll()
	if n, err := next.Restore(); err != nil || n != 1 {
		lt.t.Fatalf("恢复了 %d 个工作区: %v", n, err)
	}
	lt.adopt(next)
}

func (lt *loopTest) adopt(next *WorkspaceManager) {
	lt.t.Helper()
	w, err := next.Get(lt.w.ID)
	if err != nil {
		lt.t.Fatal(err)
	}
	lt.m, lt.w = next, w
}

func TestReviewLoopPausesAfterColdStart(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.SetStatePath(filepath.Join(t.TempDir(), "state.json"))
	claude, codex := lt.m.agents["claude"], lt.m.agents["codex"]
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, Agent: "codex", SessionID: "thread-r"})

	lt.restart(claude, codex)
	if got := lt.w.ReviewLoop(); got == nil || got.Phase != LoopPaused || got.Detail != "后台服务重启过" {
		t.Fatalf("冷启动后应该暂停: %+v", got)
	}
	lt.waitOutput(l.ReviewerTID, `default_permissions="hivetty_review_`)
	lt.waitOutput(l.ReviewerTID, "resume thread-r")
	waitFor(t, 5*time.Second, "主终端里的 Agent", func() bool { return lt.w.mainAgent() == "claude" })
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	lt.waitOutput(l.ReviewerTID, "round-1.patch")
	lt.findings(l.ReviewerTID)
	lt.waitPhase(LoopDone)

	// 结束以后再重启，审查方还是只读的，结果也还在。
	lt.restart(claude, codex)
	if got := lt.w.ReviewLoop(); got == nil || got.Result != LoopPassed {
		t.Errorf("结果应该还在: %+v", got)
	}
	lt.waitOutput(l.ReviewerTID, `default_permissions="hivetty_review_`) // 重启后是新终端，读不到上一个的输出
	lt.waitOutput(l.ReviewerTID, "resume thread-r")
}

// 做不到只读就不启动审查方，更不能换成一个 Shell 等着循环往里贴话。
func TestReviewerIsNotRestoredWritable(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.SetStatePath(filepath.Join(t.TempDir(), "state.json"))
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, Agent: "codex", SessionID: "thread-r"})
	lt.restart(lt.m.agents["claude"], fakeCodex(t, codexFake{sandbox: "exit 1"}))
	if _, err := lt.w.Terminal(l.ReviewerTID); err == nil {
		t.Errorf("审查方不该恢复: %s", lt.output(l.ReviewerTID))
	}
	if got := lt.waitPhase(LoopDone); got.Result != LoopStopped {
		t.Errorf("%+v", got)
	}
}

// 升级 daemon 时两边的进程都没断，循环接着走。
func TestReviewLoopContinuesAcrossUpgrade(t *testing.T) {
	for name, answered := range map[string]bool{"升级后才答完": false, "刚好在升级前答完": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lt := newLoopTest(t)
			l := lt.start(ReviewLoopRequest{})
			if answered {
				lt.m.reviewsFrozen.Store(true) // 结果已经记在终端上，循环还没来得及看
				lt.findings(l.ReviewerTID, must1)
			}
			h, err := lt.m.PrepareHandoff()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := lt.m.StopReviewLoop(lt.w.ID); err == nil {
				t.Error("交接时旧 daemon 不该再改循环")
			}
			next := newWorkspaceTestManager(t, lt.repo, lt.m.agents["claude"], lt.m.agents["codex"])
			next.reviewTick = lt.m.reviewTick
			if _, adopted, err := next.RestoreHandoff(crossExec(t, h)); err != nil || adopted != 2 {
				t.Fatalf("接回 %d 个终端: %v", adopted, err)
			}
			lt.adopt(next)
			if !answered {
				if got := lt.w.ReviewLoop(); got.Phase != LoopReviewing {
					t.Fatalf("进程没断，不该暂停: %+v", got)
				}
				lt.findings(l.ReviewerTID, must1)
			}
			lt.waitOutput(MainTerminalID, "会崩溃")
			if n := strings.Count(lt.output(MainTerminalID), "[hivetty 审查意见]"); n != 1 {
				t.Errorf("意见发了 %d 遍", n)
			}
		})
	}
}

func TestReviewLoopKeepsGoingWhenUpgradeIsAborted(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	if _, err := lt.m.PrepareHandoff(); err != nil {
		t.Fatal(err)
	}
	lt.m.AbortHandoff()
	lt.findings(l.ReviewerTID)
	lt.waitPhase(LoopDone)
}

// 审查方的终端一开出来就要带着标记存盘：daemon 正好在记下循环之前退出时，
// 没有标记的终端会被当成普通会话恢复，那就能写了。
func TestReviewerTerminalIsMarkedWhenFirstSaved(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.SetStatePath(filepath.Join(t.TempDir(), "state.json"))
	term, err := lt.m.spawnTerminal(lt.w.ID, "agent", "审查", lt.repo, "", []string{"/bin/cat"}, "", "review-unrecorded")
	if err != nil {
		t.Fatal(err)
	}
	lt.restart(lt.m.agents["claude"], lt.m.agents["codex"])
	if _, err := lt.w.Terminal(term.ID); err == nil {
		t.Errorf("没记下循环的审查方不该恢复: %s", lt.output(term.ID))
	}
}

// handOff 用交接内容起一个新的 daemon，换掉 lt 里的。
func (lt *loopTest) handOff(h *DaemonHandoff, adopted int) {
	lt.t.Helper()
	next := newWorkspaceTestManager(lt.t, lt.repo, lt.m.agents["claude"], lt.m.agents["codex"])
	next.reviewTick = lt.m.reviewTick
	if _, n, err := next.RestoreHandoff(h); err != nil || n != adopted {
		lt.t.Fatalf("接回 %d 个终端，应为 %d: %v", n, adopted, err)
	}
	lt.adopt(next)
}

// 恢复到一半时不能开始跟循环：它一走就存盘，还没恢复的工作区就从状态文件里没了。
func TestRestoredReviewLoopDoesNotDropLaterWorkspaces(t *testing.T) {
	lt := newLoopTest(t)
	path := filepath.Join(t.TempDir(), "state.json")
	lt.m.SetStatePath(path)
	l := lt.start(ReviewLoopRequest{})
	want := []string{lt.w.ID}
	for _, name := range []string{"b", "c", "d"} {
		w, err := lt.m.Create(CreateWorkspaceRequest{Name: name, Agent: "cat", Kind: WorkspaceKindLocal, Dir: plainDir(t, name)})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, w.ID)
	}
	claude := lt.m.agents["claude"]
	lt.m.CloseAll()
	next := newWorkspaceTestManager(t, lt.repo, claude, fakeCodex(t, codexFake{sandbox: "exit 1"}))
	next.SetStatePath(path)
	if n, err := next.Restore(); err != nil || n != len(want) {
		t.Fatalf("恢复了 %d 个工作区: %v", n, err)
	}
	lt.adopt(next)
	if _, err := lt.w.Terminal(l.ReviewerTID); err == nil {
		t.Fatal("审查方不该恢复")
	}
	var saved []string
	waitFor(t, 5*time.Second, "停止的循环存盘", func() bool {
		var st PersistedDaemonState
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, &st) != nil {
			return false
		}
		saved = nil
		stopped := false
		for _, w := range st.Workspaces {
			saved = append(saved, w.ID)
			stopped = stopped || w.Review != nil && w.Review.Phase == LoopDone
		}
		return stopped
	})
	slices.Sort(saved)
	slices.Sort(want)
	if !slices.Equal(saved, want) {
		t.Errorf("状态文件里的工作区 %v，应为 %v", saved, want)
	}
}

// 交接开始以后旧 daemon 不能再走循环，不然新旧两边各发一遍。
func TestFrozenReviewLoopDoesNotMove(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	if _, err := lt.m.PrepareHandoff(); err != nil {
		t.Fatal(err)
	}
	defer lt.m.AbortHandoff()
	sent := lt.w.main().PTY.LastInputAt()
	lt.findings(l.ReviewerTID, must1)
	time.Sleep(10 * lt.m.reviewTick)
	if got := lt.w.ReviewLoop(); got.Phase != LoopReviewing {
		t.Errorf("交接时不该往下走: %+v", got)
	}
	if at := lt.w.main().PTY.LastInputAt(); !at.Equal(sent) {
		t.Error("交接时不该给作者发消息")
	}
}

// 交接要等正在走的那一步走完再记状态。
func TestHandoffWaitsForReviewStep(t *testing.T) {
	lt := newLoopTest(t)
	lt.start(ReviewLoopRequest{})
	lt.w.reviewMu.Lock() // 假装正在走一步
	done := make(chan *DaemonHandoff, 1)
	go func() {
		h, err := lt.m.PrepareHandoff()
		if err != nil {
			t.Error(err)
		}
		done <- h
	}()
	time.Sleep(300 * time.Millisecond)
	lt.m.advanceReview(lt.w, *lt.w.reviewSnapshot(), reviewEvent{kind: reviewStop})
	lt.w.reviewMu.Unlock()
	h := <-done
	defer lt.m.AbortHandoff()
	if h == nil {
		t.Fatal("没有交接内容")
	}
	if got := h.State.Workspaces[0].Review.Phase; got != LoopDone {
		t.Errorf("交接内容里是走之前的状态: %s", got)
	}
}

// 只接回来一边时，另一边是新进程，正在做的那一步丢了。
func TestReviewLoopPausesWhenOnlyOneSideIsAdopted(t *testing.T) {
	for name, drop := range map[string]bool{"丢了作者": true, "丢了审查方": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lt := newLoopTest(t)
			lt.start(ReviewLoopRequest{})
			h, err := lt.m.PrepareHandoff()
			if err != nil {
				t.Fatal(err)
			}
			h = crossExec(t, h)
			h.Terminals = slices.DeleteFunc(h.Terminals, func(ht HandoffTerminal) bool { return (ht.TID == MainTerminalID) == drop })
			lt.handOff(h, 1)
			if got := lt.w.ReviewLoop(); got.Phase != LoopPaused || got.Detail != "后台服务重启过" {
				t.Errorf("应该暂停: %+v", got)
			}
		})
	}
}

// 审了很久、正安静着的循环，不能一升级就被当成停住了。
func TestQuietReviewIsNotPausedByUpgrade(t *testing.T) {
	lt := newLoopTest(t)
	lt.start(ReviewLoopRequest{})
	h, err := lt.m.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	h = crossExec(t, h)
	h.State.Workspaces[0].Review.SentAt = time.Now().Add(-3 * time.Minute)
	for i := range h.Terminals { // 几秒没有输出，看上去是闲着，但还没到算停住的时间
		h.Terminals[i].Session.LastOutputAt = time.Now().Add(-10 * time.Second)
	}
	lt.handOff(h, 2)
	time.Sleep(10 * lt.m.reviewTick)
	if got := lt.w.ReviewLoop(); got.Phase != LoopReviewing {
		t.Errorf("升级不该让循环暂停: %+v", got)
	}
}
