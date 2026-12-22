package engine

import (
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newSSHTestManager 的假 ssh 上报一个本机真实存在的 git 目录和一个 Claude 会话 ID，然后变成交互 shell。
func newSSHTestManager(t *testing.T, extra ...Agent) (*WorkspaceManager, string) {
	t.Helper()
	repo := newGitRepoForSessions(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FAKE_REMOTE_DIR", repo)
	useFakeSSH(t, `printf '\033]7;file://localhost%s\007' "$FAKE_REMOTE_DIR"
echo "claude --resume 9c3a7d1e-4422-4a9b-8e1f-001122334455"
echo "ARGS=$*"
exec /bin/sh`)
	return newWorkspaceTestManager(t, repo, extra...), repo
}

func createSSH(t *testing.T, m *WorkspaceManager) *Workspace {
	t.Helper()
	w, err := m.Create(CreateWorkspaceRequest{Agent: "shell", Kind: WorkspaceKindSSH, SSHHost: "me@dev", RemoteDir: "~/work"})
	if err != nil {
		t.Fatal(err)
	}
	waitForSSH(t, w.PTY())
	return w
}

func waitForSSH(t *testing.T, ps interface{ Scrollback() []byte }) {
	t.Helper()
	waitFor(t, 5*time.Second, "假 ssh 启动", func() bool { return strings.Contains(string(ps.Scrollback()), "ARGS=") })
}

func TestSSHWorkspaceIgnoresRemotePathsAndSessions(t *testing.T) {
	m, repo := newSSHTestManager(t)
	w := createSSH(t, m)
	waitFor(t, 5*time.Second, "收到远端 CWD", func() bool { return w.PTY().Cwd() == repo })

	info := w.Info()
	if info.Name != "me@dev" || info.SSHHost != "me@dev" || info.RemoteDir != "~/work" || info.Agent != "shell" {
		t.Fatalf("字段异常: %+v", info)
	}
	if info.Cwd == repo || info.Terminals[0].Cwd == repo || info.Branch != "" || len(info.DirEntries) != 0 || len(info.Ports) != 0 {
		t.Fatalf("远端路径被当成了本机的: %+v", info)
	}
	if st := m.snapshotState().Workspaces[0]; st.AgentSessionID != "" || st.Cwd == repo || st.Terminals[0].Dir == repo || st.Terminals[0].AgentSessionID != "" {
		t.Fatalf("持久化了远端路径或会话: %+v", st)
	}
	if _, err := m.Diff(w.ID); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("Diff 应拒绝，实际 %v", err)
	}
	if err := m.Input(w.ID, "", InputRequest{Images: []string{"/tmp/a.png"}}); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("图片应拒绝，实际 %v", err)
	}
	// 退出事件发出时，退出处理已经看过屏幕内容了。
	events, unsub := m.SubscribeEvents()
	defer unsub()
	if _, err := w.PTY().Write([]byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(5 * time.Second)
	for exited := false; !exited; {
		select {
		case ev := <-events:
			if ev.Type != EventTerminalExited || ev.WorkspaceID != w.ID || ev.TerminalID != MainTerminalID {
				continue
			}
			if sid := ev.Data["session_id"]; sid != "" {
				t.Fatalf("退出事件带了远端会话 %q", sid)
			}
			exited = true
		case <-timeout:
			t.Fatal("没等到退出事件")
		}
	}
	if sid := w.Info().AgentSessionID; sid != "" {
		t.Fatalf("退出时记下了远端会话 %q", sid)
	}
}

func TestSSHWorkspaceTerminalsAndRestart(t *testing.T) {
	// 本机装着可续接的 claude，重启时仍然不能用它接远端会话。
	dir := t.TempDir()
	ran, bin := filepath.Join(dir, "ran"), filepath.Join(dir, "claude")
	writeExecutableScript(t, bin, "#!/bin/sh\n: > \"$FAKE_CLAUDE_RAN\"\n")
	t.Setenv("FAKE_CLAUDE_RAN", ran)
	m, repo := newSSHTestManager(t, Agent{Name: "claude", Bin: bin})
	w := createSSH(t, m)
	aux, err := m.AddTerminalSplit(w.ID, "shell", "", "", "right", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForSSH(t, aux.PTY)
	if _, err := m.AddTerminalSplit(w.ID, "shell", "", repo, "", nil); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("指定本机目录应拒绝，实际 %v", err)
	}
	if _, err := m.AddTerminalSplit(w.ID, "shell", "", "", "", []string{"ls"}); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("自定义命令应拒绝，实际 %v", err)
	}
	claudeRan := func() bool { _, err := os.Stat(ran); return err == nil }
	restart := func(opts RestartOptions) {
		t.Helper()
		if _, err := m.RestartWithOptions(w.ID, opts); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, "重启后的终端启动", func() bool {
			return claudeRan() || strings.Contains(string(w.PTY().Scrollback()), "ARGS=")
		})
		if claudeRan() {
			t.Fatalf("SSH 工作区按 %+v 重启时跑了本机的 claude", opts)
		}
		if info := w.Info(); info.Resumed || info.AgentSessionID != "" {
			t.Fatalf("SSH 工作区不应续接本机会话: %+v", info)
		}
	}
	// 第一条路：agent 和会话 ID 从屏幕上的 claude --resume 提示里认出来。
	restart(RestartOptions{Resume: true})
	// 第二条路：终端上已经记着 hook 报来的会话，请求里也带着它。
	const sid = "9c3a7d1e-4422-4a9b-8e1f-001122334455"
	if _, err := m.ApplyHookEvent(HookEvent{WorkspaceID: w.ID, Agent: "claude", SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	restart(RestartOptions{Resume: true, SessionID: sid})
	if err := m.Archive(w.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSSHWorkspaceRejectsLocalOptions(t *testing.T) {
	m, repo := newSSHTestManager(t)
	for _, req := range []CreateWorkspaceRequest{
		{SSHHost: ""}, {SSHHost: "-oX"}, {SSHHost: "dev", Agent: "claude"}, {SSHHost: "dev", Dir: repo},
		{SSHHost: "dev", Branch: "b"}, {SSHHost: "dev", BaseBranch: "b"}, {SSHHost: "dev", Prompt: "p"},
		{SSHHost: "dev", PromptImages: []string{"a"}}, {SSHHost: "dev", ResumeSessionID: "s"},
	} {
		req.Kind = WorkspaceKindSSH
		if _, err := m.Create(req); err == nil {
			t.Errorf("应拒绝 %+v", req)
		}
	}
	if len(m.List()) != 0 {
		t.Fatal("被拒绝的请求不应留下工作区")
	}
}

func TestSSHWorkspaceColdRestore(t *testing.T) {
	m, repo := newSSHTestManager(t)
	state := filepath.Join(t.TempDir(), "state.json")
	m.SetStatePath(state)
	w := createSSH(t, m)
	aux, err := m.AddTerminalSplit(w.ID, "shell", "第二个", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SaveState(); err != nil {
		t.Fatal(err)
	}

	next := newWorkspaceTestManager(t, repo)
	next.SetStatePath(state)
	if n, err := next.Restore(); err != nil || n != 1 {
		t.Fatalf("Restore = %d, %v", n, err)
	}
	got, err := next.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != WorkspaceKindSSH || got.SSHHost != "me@dev" || got.RemoteDir != "~/work" {
		t.Fatalf("恢复的字段异常: %+v", got.Info())
	}
	term, err := got.Terminal(aux.ID)
	if err != nil || term.Title != "第二个" {
		t.Fatalf("辅助终端没恢复: %+v, %v", term, err)
	}
	waitForSSH(t, got.PTY())
	waitForSSH(t, term.PTY)
}

func TestSSHWorkspaceHandoffKeepsConnection(t *testing.T) {
	m, repo := newSSHTestManager(t)
	w := createSSH(t, m)
	pid := w.PTY().Pid()
	h, err := m.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	next := newWorkspaceTestManager(t, repo)
	restored, adopted, err := next.RestoreHandoff(crossExec(t, h))
	if err != nil || restored != 1 || adopted != 1 {
		t.Fatalf("RestoreHandoff = %d, %d, %v", restored, adopted, err)
	}
	got, err := next.Get(w.ID)
	if err != nil || got.Kind != WorkspaceKindSSH || got.PTY().Pid() != pid {
		t.Fatalf("升级后 ssh 进程被换掉了: %v", err)
	}
}

// catchSIGINT 和 hivettyd 一样接管 SIGINT，子进程拿到默认处置。
// 测试被脚本放到后台时 SIGINT 是忽略的，sh 改不回来。
func catchSIGINT(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	t.Cleanup(func() { signal.Stop(sigs) })
}

// Ctrl-C 要走真的 PTY，才能由终端驱动发出 SIGINT。
func TestSSHWorkspaceCtrlCAtReconnectPrompt(t *testing.T) {
	catchSIGINT(t)
	m, _ := newSSHTestManager(t)
	count := filepath.Join(t.TempDir(), "n")
	t.Setenv("COUNT_FILE", count)
	useFakeSSH(t, `echo x >> "$COUNT_FILE"
exit 255`)
	w, err := m.Create(CreateWorkspaceRequest{Kind: WorkspaceKindSSH, SSHHost: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	ps := w.PTY()
	waitFor(t, 5*time.Second, "重连提示", func() bool { return strings.Contains(string(ps.Scrollback()), "按回车重连") })
	if _, err := ps.Write([]byte{0x03}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ps.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("Ctrl-C 后终端没有结束: %q", ps.Scrollback())
	}
	if _, code := ps.Exited(); code != 130 {
		t.Errorf("退出码 = %d, want 130", code)
	}
	runs, err := os.ReadFile(count)
	if err != nil || string(runs) != "x\n" {
		t.Fatalf("Ctrl-C 后不应再连: ssh 运行记录 %q, %v", runs, err)
	}
}

// 保活查询可能卡在配置的 Match exec 上，这时 Ctrl-C 要能直接结束终端。
func TestSSHWorkspaceCtrlCDuringKeepAliveProbe(t *testing.T) {
	m, _ := newSSHTestManager(t)
	catchSIGINT(t)
	dir := t.TempDir()
	probing, connected := filepath.Join(dir, "probing"), filepath.Join(dir, "connected")
	t.Setenv("PROBING_FILE", probing)
	t.Setenv("CONNECTED_FILE", connected)
	useScriptSSH(t, `if [ "$1" = -G ]; then : > "$PROBING_FILE"; exec sleep 30; fi
: > "$CONNECTED_FILE"`)
	w, err := m.Create(CreateWorkspaceRequest{Kind: WorkspaceKindSSH, SSHHost: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	ps := w.PTY()
	waitFor(t, 5*time.Second, "保活查询开始", func() bool { _, err := os.Stat(probing); return err == nil })
	if _, err := ps.Write([]byte{0x03}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ps.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("Ctrl-C 没能结束卡住的查询: %q", ps.Scrollback())
	}
	if _, err := os.Stat(connected); !os.IsNotExist(err) {
		t.Fatalf("Ctrl-C 后不应再连接: %v", err)
	}
}

// 掉线前远端上报的状态不能一直挂着。
func TestSSHWorkspaceDisconnectClearsProgramStatus(t *testing.T) {
	m, _ := newSSHTestManager(t)
	useFakeSSH(t, `printf '\033]7501;state=blocked:kind=permission\007'
read -r _
exit 255`)
	w, err := m.Create(CreateWorkspaceRequest{Kind: WorkspaceKindSSH, SSHHost: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "远端上报 blocked", func() bool { return w.Info().AgentState == AgentStateBlocked })
	ps := w.PTY()
	if _, err := ps.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "重连提示", func() bool { return strings.Contains(string(ps.Scrollback()), "按回车重连") })
	if info := w.Info(); info.AgentState == AgentStateBlocked || info.StatusKind != "" {
		t.Fatalf("断线后状态还是 %q %q", info.AgentState, info.StatusKind)
	}
}

// 在重连提示上粘贴多行时，只有第一个回车算数，其余的不能被新的远端 shell 执行。
func TestSSHWorkspaceDiscardsPendingInputBeforeReconnect(t *testing.T) {
	m, _ := newSSHTestManager(t)
	dir := t.TempDir()
	got := filepath.Join(dir, "got")
	t.Setenv("COUNT_FILE", filepath.Join(dir, "n"))
	t.Setenv("GOT_FILE", got)
	useFakeSSH(t, `echo x >> "$COUNT_FILE"
[ "$(wc -l < "$COUNT_FILE")" -lt 2 ] && exit 255
echo SECOND
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$GOT_FILE"
  [ "$line" = after ] && exit 0
done`)
	w, err := m.Create(CreateWorkspaceRequest{Kind: WorkspaceKindSSH, SSHHost: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	ps := w.PTY()
	waitFor(t, 5*time.Second, "重连提示", func() bool { return strings.Contains(string(ps.Scrollback()), "按回车重连") })
	if _, err := ps.Write([]byte("\nline2\nline3\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "重新连上", func() bool { return strings.Contains(string(ps.Scrollback()), "SECOND") })
	if _, err := ps.Write([]byte("after\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ps.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("第二次连接没有结束: %q", ps.Scrollback())
	}
	if b, err := os.ReadFile(got); err != nil || string(b) != "after\n" {
		t.Fatalf("第二次连接读到了 %q, %v; want %q", b, err, "after\n")
	}
}

// 评审意见会贴进主终端，SSH 终端的另一头是远端 shell，贴过去就被执行了。
func TestSSHWorkspaceRefusesReview(t *testing.T) {
	m, _ := newSSHTestManager(t)
	w := createSSH(t, m)
	if _, err := m.SetReview(w.ID, "reject", "REVIEWMARK"); !errors.Is(err, ErrSSHUnsupported) {
		t.Errorf("SetReview 应拒绝，实际 %v", err)
	}
	if _, err := m.SendBack(w.ID, nil, "REVIEWMARK", true); !errors.Is(err, ErrSSHUnsupported) {
		t.Errorf("SendBack 应拒绝，实际 %v", err)
	}
	// 后写的回显出来时，之前写进去的早该出现了。
	if _, err := w.PTY().Write([]byte("echo sent''inel\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "哨兵输出", func() bool { return strings.Contains(string(w.PTY().Scrollback()), "sentinel") })
	if out := string(w.PTY().Scrollback()); strings.Contains(out, "REVIEWMARK") {
		t.Errorf("评审意见写进了终端: %q", out)
	}
	if info := w.Info(); info.ReviewState != ReviewNone || info.ReviewNote != "" || info.Epoch != 1 {
		t.Errorf("评审状态变了: %q %q epoch=%d", info.ReviewState, info.ReviewNote, info.Epoch)
	}
}
