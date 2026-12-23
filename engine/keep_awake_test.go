package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeHold struct {
	on, starts int
	ended      chan struct{}
}

func (f *fakeHold) hold() (*sleepHold, error) {
	f.on++
	f.starts++
	f.ended = make(chan struct{})
	return &sleepHold{stop: func() { f.on-- }, ended: f.ended}, nil
}

func TestKeepAwakeFollowsAgents(t *testing.T) {
	m := newWorkspaceTestManager(t, newGitRepoForSessions(t))
	m.SetStatePath(filepath.Join(t.TempDir(), "daemon.json"))
	f := &fakeHold{}
	m.awake.hold = f.hold
	w, err := m.Create(CreateWorkspaceRequest{Agent: "cat", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.PTY().Write([]byte("hi\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "有输出", func() bool { return !w.PTY().LastOutputAt().IsZero() })
	report := func(state string) {
		t.Helper()
		if _, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, State: state}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	report(AgentStateWorking)
	m.keepAwakeTick(now, time.Minute)
	if f.on != 1 || !m.KeepAwake().Active {
		t.Fatal("Agent 在干活时应防止睡眠")
	}
	// caffeinate 被别人结束了，要发现并重新拉起来。
	f.on--
	close(f.ended)
	if m.KeepAwake().Active {
		t.Fatal("caffeinate 已经没了，不该还说在防止睡眠")
	}
	m.keepAwakeTick(now, time.Minute)
	if f.on != 1 || f.starts != 2 || !m.KeepAwake().Active {
		t.Fatalf("应重新拉起来: %+v", f)
	}
	report(AgentStateBlocked)
	m.keepAwakeTick(now.Add(30*time.Second), time.Minute)
	if f.on != 1 || f.starts != 2 {
		t.Fatalf("刚停下时不该来回开关: %+v", f)
	}
	m.keepAwakeTick(now.Add(2*time.Minute), 30*time.Minute)
	if f.on != 1 {
		t.Fatal("配对了手机时应多等一阵")
	}
	m.keepAwakeTick(now.Add(2*time.Minute), time.Minute)
	if f.on != 0 {
		t.Fatal("停下以后应恢复正常睡眠")
	}
	// 很久没有输出，就算还报着「干活中」也不算。
	report(AgentStateWorking)
	if m.agentWorking(time.Now().Add(keepAwakeSilent + time.Minute)) {
		t.Fatal("很久没有输出不该算在干活")
	}
	// 关掉以后马上放开，而且记得住。
	m.keepAwakeTick(time.Now(), time.Minute)
	if f.on != 1 {
		t.Fatal("应再次防止睡眠")
	}
	if err := m.SetKeepAwake(false); err != nil {
		t.Fatal(err)
	}
	m.keepAwakeTick(time.Now(), time.Minute)
	if f.on != 0 {
		t.Fatal("关掉以后不该再防止睡眠")
	}
	again := NewWorkspaceManager(nil, nil)
	again.SetStatePath(m.StatePath())
	if again.KeepAwake().Enabled {
		t.Fatal("重启以后应记得已经关掉")
	}
	// 换成新 daemon 之前要放开，换失败了再接着防。
	if err := m.SetKeepAwake(true); err != nil {
		t.Fatal(err)
	}
	m.keepAwakeTick(time.Now(), time.Minute)
	if _, err := m.PrepareHandoff(); err != nil {
		t.Fatal(err)
	}
	m.keepAwakeTick(time.Now(), time.Minute)
	if f.on != 0 {
		t.Fatal("交接期间不该留着 caffeinate")
	}
	m.AbortHandoff()
	m.keepAwakeTick(time.Now(), time.Minute)
	if f.on != 1 {
		t.Fatal("交接没成，应接着防止睡眠")
	}
}

func TestKeepAwakeIgnoresPlainCommands(t *testing.T) {
	m := newWorkspaceTestManager(t, newGitRepoForSessions(t), Agent{Name: "shell", Bin: "/bin/sh"})
	w, err := m.Create(CreateWorkspaceRequest{Agent: "shell", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Input(w.ID, "", InputRequest{Data: "while :; do echo serving; sleep 0.2; done", Submit: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "命令在跑", func() bool { return w.Info().AgentState == AgentStateWorking })
	if m.agentWorking(time.Now()) {
		t.Fatal("dev server 之类的命令不该让电脑一直醒着")
	}
}

func TestHoldIdleSleepRunsCaffeinate(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("只有 macOS 有 caffeinate")
	}
	held, err := holdIdleSleep()
	if err != nil {
		t.Fatal(err)
	}
	find := func() string {
		out, _ := exec.Command("pgrep", "-fl", "caffeinate -i -w "+strconv.Itoa(os.Getpid())).Output()
		return strings.TrimSpace(string(out))
	}
	waitFor(t, 5*time.Second, "caffeinate 运行", func() bool { return find() != "" })
	held.stop()
	if got := find(); got != "" {
		t.Fatalf("应已结束: %s", got)
	}
}
