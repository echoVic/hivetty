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
func newSSHTestManager(t *testing.T) (*WorkspaceManager, string) {
	t.Helper()
	repo := newGitRepoForSessions(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FAKE_REMOTE_DIR", repo)
	useFakeSSH(t, `printf '\033]7;file://localhost%s\007' "$FAKE_REMOTE_DIR"
echo "claude --resume 9c3a7d1e-4422-4a9b-8e1f-001122334455"
echo "ARGS=$*"
exec /bin/sh`)
	return newWorkspaceTestManager(t, repo), repo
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
	if _, err := w.PTY().Write([]byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	<-w.PTY().Done()
	waitFor(t, 5*time.Second, "退出处理完", func() bool { return w.Info().AgentState == AgentStateExited })
	if sid := w.Info().AgentSessionID; sid != "" {
		t.Fatalf("退出时记下了远端会话 %q", sid)
	}
}

func TestSSHWorkspaceTerminalsAndRestart(t *testing.T) {
	m, repo := newSSHTestManager(t)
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
	if _, err := m.RestartWithOptions(w.ID, RestartOptions{Resume: true}); err != nil {
		t.Fatal(err)
	}
	waitForSSH(t, w.PTY())
	if info := w.Info(); info.Resumed || info.AgentSessionID != "" {
		t.Fatalf("SSH 工作区不应续接本机会话: %+v", info)
	}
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

// Ctrl-C 要走真的 PTY，才能由终端驱动发出 SIGINT。
func TestSSHWorkspaceCtrlCAtReconnectPrompt(t *testing.T) {
	// 和 hivettyd 一样接管 SIGINT，子进程拿到默认处置。测试被脚本放到后台时 SIGINT 是忽略的，sh 改不回来。
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	t.Cleanup(func() { signal.Stop(sigs) })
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
	runs, err := os.ReadFile(count)
	if err != nil || string(runs) != "x\n" {
		t.Fatalf("Ctrl-C 后不应再连: ssh 运行记录 %q, %v", runs, err)
	}
}
