package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
	"github.com/echoVic/hivetty/engine/vtscreen"
)

func isBusy(err error) bool {
	var busy *TerminalBusyError
	return errors.As(err, &busy)
}

func TestInputRefusedWhileWaitingForAnswer(t *testing.T) {
	m := newWorkspaceTestManager(t, newGitRepoForSessions(t))
	w, err := m.Create(CreateWorkspaceRequest{Agent: "cat", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	report := func(state, tool string) {
		t.Helper()
		if ok, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, State: state, Detail: "等待权限确认: Bash", PermissionTool: tool}); err != nil || !ok {
			t.Fatalf("hook: %v %v", ok, err)
		}
	}
	out := func() string { return string(w.PTY().Scrollback()) }
	report(AgentStateBlocked, "Bash")

	for name, req := range map[string]InputRequest{
		"文字加回车": {Data: "REFUSED", Paste: true, Submit: true},
		"只有回车":  {Submit: true},
		"只有文字":  {Data: "1"},
		"图片":    {Images: []string{"/tmp/REFUSED.png"}},
	} {
		err := m.Input(w.ID, "", req)
		if !isBusy(err) || !strings.Contains(err.Error(), "等待权限确认: Bash") {
			t.Fatalf("%s：应拒绝并说明在等什么，实际 %v", name, err)
		}
	}
	if _, err := m.SendBack(w.ID, nil, "REFUSED", true); !isBusy(err) {
		t.Fatalf("评审意见也不该发进确认框: %v", err)
	}
	if w.Info().ReviewState != ReviewNone {
		t.Fatal("没发出去就不该记成已打回")
	}
	if err := m.Input(w.ID, "", InputRequest{Data: "ANSWER", Submit: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "明说要回答时照发", func() bool { return strings.Contains(out(), "ANSWER") })

	// 等不到就超时，也不发。
	start := time.Now()
	err = m.InputWhenReady(context.Background(), w.ID, "", InputRequest{Data: "TOO-LATE", Submit: true}, 500*time.Millisecond)
	if !errors.Is(err, ErrInputTimeout) || !isBusy(err) || time.Since(start) > 3*time.Second {
		t.Fatalf("应超时并说明原因: %v", err)
	}
	// 处理完以后自己发出去。
	done := make(chan error, 1)
	go func() {
		done <- m.InputWhenReady(context.Background(), w.ID, "", InputRequest{Data: "QUEUED", Submit: true}, 20*time.Second)
	}()
	time.Sleep(500 * time.Millisecond)
	if strings.Contains(out(), "QUEUED") {
		t.Fatal("还在等确认就发了")
	}
	report(AgentStateWorking, "")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "消息发出去", func() bool { return strings.Contains(out(), "QUEUED") })
	if s := out(); strings.Contains(s, "REFUSED") || strings.Contains(s, "TOO-LATE") {
		t.Fatalf("拒绝的内容不该出现在终端里: %q", s)
	}
}

// Claude 的确认框被拒绝后没有 hook 上报，要靠屏幕看出它已经处理完了。
func TestAnsweredDialogIsNoLongerBlocked(t *testing.T) {
	if err := vtscreen.Register(); err != nil {
		t.Skipf("libghostty-vt 不可用: %v", err)
	}
	defer pty.SetScreenFactory(nil)
	script := `stty -echo -icanon min 1; printf 'Do you want to proceed?\r\n > 1. Yes\r\n   4. No\r\nEsc to cancel\r\n'; dd bs=1 count=1 2>/dev/null; printf 'MOVED\r\n'; dd bs=1 count=1 2>/dev/null; printf '\033[2J\033[HWhat should I do instead?\r\n'; exec cat`
	m := newWorkspaceTestManager(t, newGitRepoForSessions(t), Agent{Name: "dialog", Bin: "sh", Interactive: []string{"-c", script}})
	w, err := m.Create(CreateWorkspaceRequest{Agent: "dialog", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	screen := func() string { s, _ := m.ScreenText(w.ID, "", 50); return s }
	waitFor(t, 5*time.Second, "确认框", func() bool { return strings.Contains(screen(), "Esc to cancel") })
	if _, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, Agent: "claude", State: AgentStateBlocked, PermissionTool: "Bash"}); err != nil {
		t.Fatal(err)
	}
	press := func() {
		t.Helper()
		if err := m.Input(w.ID, "", InputRequest{Data: "x", Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	press() // 只是移动选项，确认框还在
	waitFor(t, 5*time.Second, "确认框重画", func() bool { return strings.Contains(screen(), "MOVED") })
	time.Sleep(dialogSettle + 200*time.Millisecond)
	if st := w.Info().AgentState; st != AgentStateBlocked {
		t.Fatalf("确认框还在，应仍在等确认，实际 %q", st)
	}
	press()
	waitFor(t, 5*time.Second, "回答以后不再算等确认", func() bool { return w.Info().AgentState != AgentStateBlocked })
	if _, perm := w.AgentReply(); perm != nil {
		t.Fatalf("回答过的请求不该还留着: %+v", perm)
	}
	if err := m.Input(w.ID, "", InputRequest{Data: "next task", Submit: true}); err != nil {
		t.Fatalf("回答以后应能发消息: %v", err)
	}
}

// 普通程序问的 [y/N] 回答完以后，问题还留在屏幕上，但已经不在等人了。
func TestAnsweredYesNoPromptIsNoLongerBlocked(t *testing.T) {
	if err := vtscreen.Register(); err != nil {
		t.Skipf("libghostty-vt 不可用: %v", err)
	}
	defer pty.SetScreenFactory(nil)
	m := newWorkspaceTestManager(t, newGitRepoForSessions(t), Agent{Name: "shell", Bin: "/bin/sh"})
	w, err := m.Create(CreateWorkspaceRequest{Agent: "shell", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Input(w.ID, "", InputRequest{Data: `printf 'Proceed? [y/%s] ' N; read a; echo installed`, Submit: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "在等回答", func() bool { return w.Info().AgentState == AgentStateBlocked })
	if err := m.Input(w.ID, "", InputRequest{Data: "message", Submit: true}); !isBusy(err) {
		t.Fatalf("还在等回答，不该发: %v", err)
	}
	if err := m.Input(w.ID, "", InputRequest{Data: "y", Submit: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "回答以后不再拦着", func() bool { return m.Input(w.ID, "", InputRequest{Data: "echo next", Submit: true}) == nil })
	if screen, _ := m.ScreenText(w.ID, "", 50); !strings.Contains(screen, "[y/N]") {
		t.Fatalf("问题应该还在屏幕上，否则没测到: %q", screen)
	}
}

func TestPromptAnswered(t *testing.T) {
	for text, want := range map[string]bool{
		"proceed? [y/n] ":                  false,
		"proceed? [y/n]: y":                false, // 还没回车
		"proceed? [y/n]\n> ":               false,
		"proceed? [y/n] y\n":               true,
		"proceed? [y/n] \ninstalled\n$ ":   true,
		"one [y/n] y\nagain, sure? [y/n] ": false,
	} {
		if got := promptAnswered(text, "[y/n]"); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}
