package engine

import (
	"regexp"
	"strconv"
	"testing"
	"time"
)

var printedEpochRE = regexp.MustCompile(`epoch=(\d+)\.`)

// epochAgent 启动时打印自己环境里的派活编号，真实的 hook 上报时带的就是它。
var epochAgent = Agent{Name: "epoch", Bin: "sh", Interactive: []string{"-c", `echo "epoch=$HIVETTY_EPOCH."; exec cat`}}

func printedEpoch(t *testing.T, term *WorkspaceTerminal) int {
	t.Helper()
	var epoch int
	waitFor(t, 5*time.Second, "终端打印派活编号", func() bool {
		m := printedEpochRE.FindSubmatch(term.PTY.Scrollback())
		if m == nil {
			return false
		}
		epoch, _ = strconv.Atoi(string(m[1]))
		return true
	})
	return epoch
}

func epochWorkspace(t *testing.T) (*WorkspaceManager, *Workspace) {
	t.Helper()
	m := newWorkspaceTestManager(t, plainDir(t, "proj"), epochAgent)
	w, err := m.Create(CreateWorkspaceRequest{Name: "epoch", Agent: "epoch", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	return m, w
}

func report(t *testing.T, m *WorkspaceManager, w *Workspace, tid string, epoch int, state, message string) bool {
	t.Helper()
	ok, err := m.ApplyHookEvent(HookEvent{
		WorkspaceID: w.ID, TerminalID: tid, Epoch: epoch, Agent: "other", State: state, Detail: message, FullMessage: message,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// 打回不换进程，Agent 之后上报的状态和回复都要照收。
func TestHooksStillCountAfterSendBack(t *testing.T) {
	m, w := epochWorkspace(t)
	epoch := printedEpoch(t, w.main())
	if _, err := m.SendBack(w.ID, nil, "再改改", true); err != nil {
		t.Fatal(err)
	}
	if !report(t, m, w, MainTerminalID, epoch, AgentStateBlocked, "改好了") {
		t.Fatal("打回之后 Agent 的上报被丢掉了")
	}
	if st, _ := w.DetectTerminalState(w.main()); st != AgentStateBlocked {
		t.Errorf("状态是 %q，应为 blocked", st)
	}
	if msg, _ := w.AgentReply(); msg != "改好了" {
		t.Errorf("最后一条回复是 %q", msg)
	}
}

// 重启换了进程，旧进程晚到的上报不能算到新进程头上。
func TestHooksFromBeforeRestartAreDropped(t *testing.T) {
	m, w := epochWorkspace(t)
	before := printedEpoch(t, w.main())
	if _, err := m.SendBack(w.ID, nil, "再改改", true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Restart(w.ID); err != nil {
		t.Fatal(err)
	}
	after := printedEpoch(t, w.main())
	if report(t, m, w, MainTerminalID, before, AgentStateBlocked, "旧进程") {
		t.Error("收下了重启前那个进程的上报")
	}
	if !report(t, m, w, MainTerminalID, after, AgentStateBlocked, "新进程") {
		t.Error("丢掉了重启后这个进程的上报")
	}
}

// 打回和重启都只动主终端，别的终端里的 Agent 不受影响。
func TestOtherTerminalsKeepReportingWhenMainMovesOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(m *WorkspaceManager, wid string) error
	}{
		{"send back", func(m *WorkspaceManager, wid string) error {
			_, err := m.SendBack(wid, nil, "再改改", true)
			return err
		}},
		{"restart", func(m *WorkspaceManager, wid string) error {
			_, err := m.Restart(wid)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, w := epochWorkspace(t)
			aux, err := m.AddTerminal(w.ID, "agent", "reviewer", nil)
			if err != nil {
				t.Fatal(err)
			}
			epoch := printedEpoch(t, aux)
			report(t, m, w, aux.ID, epoch, AgentStateBlocked, "等你确认")
			if err := tc.do(m, w.ID); err != nil {
				t.Fatal(err)
			}
			if st, _ := w.DetectTerminalState(aux); st != AgentStateBlocked {
				t.Errorf("主终端动过之后，另一个终端的状态变成了 %q", st)
			}
			if !report(t, m, w, aux.ID, epoch, AgentStateDone, "审完了") {
				t.Error("主终端动过之后，另一个终端的上报被丢掉了")
			}
		})
	}
}

// 升级 daemon 时进程接着跑，环境里还是旧编号。
func TestHooksStillCountAfterSendBackAndHandoff(t *testing.T) {
	m, w := epochWorkspace(t)
	epoch := printedEpoch(t, w.main())
	if _, err := m.SendBack(w.ID, nil, "再改改", true); err != nil {
		t.Fatal(err)
	}
	h, err := m.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	next := newWorkspaceTestManager(t, plainDir(t, "other"), epochAgent)
	if _, _, err := next.RestoreHandoff(crossExec(t, h)); err != nil {
		t.Fatal(err)
	}
	nw, err := next.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !report(t, next, nw, MainTerminalID, epoch, AgentStateBlocked, "改好了") {
		t.Error("升级之后 Agent 的上报被丢掉了")
	}
}
