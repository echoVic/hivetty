package engine

import (
	"path/filepath"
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
