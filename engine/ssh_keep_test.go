package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
	"github.com/echoVic/hivetty/engine/vtscreen"
)

// useLocalSSH 的假 ssh 在本机执行远端命令，并把自己的进程号写进 SSH_PID_FILE，测试杀掉它来模拟断线。
// 被杀时和真的 ssh 断线一样以 255 退出，远端那头收到 SIGHUP。
func useLocalSSH(t *testing.T) (disconnect func()) {
	t.Helper()
	if exec.Command("python3", "-I", "-c", "import pty").Run() != nil {
		t.Skip("没有 python3")
	}
	// 屏幕仿真库缓存在真的家目录里，换 HOME 之前先载入，免得重新下载。
	if screen, err := vtscreen.New(2, 2); err == nil {
		screen.Close()
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PS1", "$ ")
	pidFile := filepath.Join(home, "ssh.pid")
	t.Setenv("SSH_PID_FILE", pidFile)
	useFakeSSH(t, `case " $* " in *" -O "*) exit 1 ;; esac
for a; do last=$a; done
if [ "$1" = -T ]; then exec sh -c "$last"; fi
if [ -e "$HOME/offline" ]; then echo "ssh: connect to host dev port 22: Network is unreachable" >&2; exit 255; fi
if [ -e "$HOME/denied" ]; then echo "me@dev: Permission denied (publickey)." >&2; exit 255; fi
echo x >> "$HOME/connects"
sh -c "$last" <&0 &
child=$!
trap 'pkill -HUP -P $child; kill -HUP $child; echo "client_loop: send disconnect: Broken pipe" >&2; exit 255' TERM
echo $$ > "$SSH_PID_FILE"
wait $child
exit $?`)
	return func() {
		t.Helper()
		b, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		fmt.Sscan(string(b), &pid)
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
}

func screenOf(t *testing.T, ps *pty.Session) string {
	t.Helper()
	cols, rows := ps.Size()
	screen, err := vtscreen.New(cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	screen.Write(ps.Scrollback())
	return screen.Text()
}

func typeLine(t *testing.T, ps *pty.Session, line string) {
	t.Helper()
	if _, err := ps.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
}

func waitScreen(t *testing.T, ps *pty.Session, want string) string {
	t.Helper()
	text := ""
	re := regexp.MustCompile("(?m)" + want)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if text = screenOf(t, ps); re.MatchString(text) {
			return text
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("屏幕上没有等到 %q:\n%s\n原始输出 %q", want, text, ps.Tail(3000))
	return ""
}

func createKept(t *testing.T, m *WorkspaceManager, req CreateWorkspaceRequest) *Workspace {
	t.Helper()
	req.Kind, req.SSHHost, req.KeepRemote = WorkspaceKindSSH, "dev", true
	w, err := m.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, tm := range w.Terminals() {
			killSession(tm.RemoteSession)
		}
	})
	return w
}

func killSession(name string) {
	if name != "" {
		_ = exec.Command("sh", "-c", endSSHScript([]string{name}, "", "")).Run()
	}
}

func sessionSocket(name string) string {
	return fmt.Sprintf("/tmp/hivetty-%d/%s.sock", os.Getuid(), name)
}

// 断线期间远端的命令接着跑，连回来能看到断线前后的全部输出，shell 还是原来那个。
func TestSSHKeepSurvivesDisconnect(t *testing.T) {
	disconnect := useLocalSSH(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{})
	ps := w.PTY()
	waitScreen(t, ps, `\$$`)
	typeLine(t, ps, "MARK=still-$((40+2)); echo before-$MARK")
	waitScreen(t, ps, `^before-still-42`)
	home := os.Getenv("HOME")
	typeLine(t, ps, `while [ ! -e "$HOME/go" ]; do sleep 0.1; done; echo during-$MARK; touch "$HOME/done"`)
	time.Sleep(200 * time.Millisecond)

	if err := os.WriteFile(filepath.Join(home, "offline"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	disconnect()
	waitScreen(t, ps, "正在自动重连")
	_ = os.WriteFile(filepath.Join(home, "go"), nil, 0o600)
	waitFor(t, 5*time.Second, "断线后命令接着跑完", func() bool { _, err := os.Stat(filepath.Join(home, "done")); return err == nil })
	_ = os.Remove(filepath.Join(home, "offline"))

	text := waitScreen(t, ps, `^during-still-42`) // 不按回车，自己连回来
	if !strings.Contains(text, "before-still-42") || strings.Contains(text, "正在自动重连") || strings.Count(text, "during-still-42") != 1 {
		t.Fatalf("重放后的屏幕不对:\n%s", text)
	}
	typeLine(t, ps, "echo again-$MARK; exit 7")
	select {
	case <-ps.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("exit 后终端没有结束: %q", ps.Tail(500))
	}
	if _, code := ps.Exited(); code != 7 {
		t.Fatalf("退出码 = %d, want 7", code)
	}
	if text := screenOf(t, ps); !strings.Contains(text, "again-still-42") {
		t.Fatalf("最后的输出丢了:\n%s", text)
	}
	if _, err := os.Stat(sessionSocket(w.main().RemoteSession)); !os.IsNotExist(err) {
		t.Fatalf("会话结束后 socket 还在: %v", err)
	}
}

// 重启 daemon 接回原来的会话：退出时不打断远端程序，恢复时用原来的窗口大小。
func TestSSHKeepSurvivesDaemonRestart(t *testing.T) {
	useLocalSSH(t)
	repo := t.TempDir()
	m := newWorkspaceTestManager(t, repo)
	state := filepath.Join(t.TempDir(), "state.json")
	m.SetStatePath(state)
	w := createKept(t, m, CreateWorkspaceRequest{})
	ps := w.PTY()
	waitScreen(t, ps, `\$$`)
	if err := ps.Resize(101, 33); err != nil {
		t.Fatal(err)
	}
	// 收到 Ctrl-C 就会留下 interrupted。
	typeLine(t, ps, `trap 'echo interrupted' INT; echo ready-$((1+1)); while :; do read -r x; echo "got $x"; done`)
	waitScreen(t, ps, `^ready-2`)
	m.CloseAll()

	next := newWorkspaceTestManager(t, repo)
	next.SetStatePath(state)
	if n, err := next.Restore(); err != nil || n != 1 {
		t.Fatalf("Restore = %d, %v", n, err)
	}
	got, err := next.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.KeepRemote || got.main().RemoteSession != w.main().RemoteSession {
		t.Fatalf("恢复的会话不对: %+v", got.main())
	}
	if cols, rows := got.PTY().Size(); cols != 101 || rows != 33 {
		t.Fatalf("恢复的窗口大小 = %d×%d", cols, rows)
	}
	waitScreen(t, got.PTY(), `^ready-2`)
	typeLine(t, got.PTY(), "hello")
	if text := waitScreen(t, got.PTY(), `^got hello`); regexp.MustCompile(`(?m)^interrupted`).MatchString(text) {
		t.Fatalf("退出 daemon 时打断了远端程序:\n%s", text)
	}
	// 归档要把远端会话也结束掉。
	sock := sessionSocket(got.main().RemoteSession)
	if _, err := os.Stat(sock); err != nil {
		t.Fatal(err)
	}
	if err := next.Archive(got.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "远端会话结束", func() bool { _, err := os.Stat(sock); return os.IsNotExist(err) })
}

func TestSSHKeepClosesAndRestartsSessions(t *testing.T) {
	useLocalSSH(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{})
	waitScreen(t, w.PTY(), `\$$`)
	aux, err := m.AddTerminalSplit(w.ID, "shell", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killSession(aux.RemoteSession) })
	waitScreen(t, aux.PTY, `\$$`)
	first := w.main().RemoteSession
	if first == "" || aux.RemoteSession == "" || first == aux.RemoteSession {
		t.Fatalf("会话名 %q %q", first, aux.RemoteSession)
	}
	gone := func(name string) func() bool {
		return func() bool { _, err := os.Stat(sessionSocket(name)); return os.IsNotExist(err) }
	}
	if err := m.CloseTerminal(w.ID, aux.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "关掉的标签页在远端结束", gone(aux.RemoteSession))
	typeLine(t, w.PTY(), "OLD=1")
	if _, err := m.Restart(w.ID); err != nil {
		t.Fatal(err)
	}
	if w.main().RemoteSession == first {
		t.Fatal("重启后应该是新会话")
	}
	waitScreen(t, w.PTY(), `\$$`)
	typeLine(t, w.PTY(), "echo old=[$OLD]")
	waitScreen(t, w.PTY(), `^old=\[\]`)
	waitFor(t, 10*time.Second, "旧会话结束", gone(first))
}

// 要登录的主机不反复试；按回车才走正常登录。
func TestSSHKeepStopsRetryingWhenLoginIsNeeded(t *testing.T) {
	disconnect := useLocalSSH(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{})
	ps := w.PTY()
	waitScreen(t, ps, `\$$`)
	typeLine(t, ps, "echo kept-$((1+1))")
	waitScreen(t, ps, `^kept-2`)
	denied := filepath.Join(os.Getenv("HOME"), "denied")
	_ = os.WriteFile(denied, nil, 0o600)
	disconnect()
	waitScreen(t, ps, "要登录才能重连")
	_ = os.Remove(denied)
	time.Sleep(time.Second)
	if text := screenOf(t, ps); !strings.Contains(text, "要登录才能重连") {
		t.Fatalf("没按回车就连上了:\n%s", text)
	}
	typeLine(t, ps, "")
	waitFor(t, 10*time.Second, "登录后清屏重放", func() bool {
		text := screenOf(t, ps)
		return strings.Contains(text, "kept-2") && !strings.Contains(text, "要登录")
	})
}

// 没有 python3 时退回普通终端，并说清楚。
func TestSSHKeepFallsBackWithoutPython(t *testing.T) {
	useLocalSSH(t)
	bin := t.TempDir()
	for _, name := range []string{"sh", "uname", "pkill", "cat", "wc", "dd", "stty", "grep", "mktemp", "rm", "sleep", "mkdir", "chmod"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	m := newWorkspaceTestManager(t, t.TempDir())
	t.Setenv("PATH", bin)
	w := createKept(t, m, CreateWorkspaceRequest{})
	waitScreen(t, w.PTY(), "远端没有可用的 python3")
	typeLine(t, w.PTY(), "echo plain-$((1+1))")
	waitScreen(t, w.PTY(), `^plain-2`)
}

// 重放不能触发通知、改剪贴板、回答查询；状态只留最后的，断线前见过的不再通知。
func TestSSHKeepReplayHasNoSideEffects(t *testing.T) {
	disconnect := useLocalSSH(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{})
	ps := w.PTY()
	waitScreen(t, ps, `\$$`)
	typeLine(t, ps, `printf '\033]9;note\007\033]52;c;aGk=\007\033[6n\033[c\033]11;?\007\033]7501;state=working:app=claude\007\033]7501;state=done:app=claude\007\033[?2004h\033[31mred\033[0m-text\n'`)
	waitScreen(t, ps, `^red-text`)
	waitFor(t, 5*time.Second, "完成通知", func() bool { return w.Info().UnreadCount == 1 })
	before := len(ps.Scrollback())
	disconnect()
	waitFor(t, 15*time.Second, "重连", func() bool {
		root, _ := ps.ProgramStatus()
		return root != nil && root.Replayed && root.State == AgentStateDone
	})
	time.Sleep(time.Second) // 等状态巡检看过
	replay := string(ps.Scrollback()[before:])
	replay = replay[strings.Index(replay, "\x1bc"):]
	for _, bad := range []string{"\x1b]9;", "\x1b]52;", "\x1b[6n", "\x1b[c", "\x1b]11;?", "\x1b]7501;state=working"} {
		if strings.Contains(replay, bad) {
			t.Errorf("重放里还有 %q: %q", bad, replay)
		}
	}
	if !strings.Contains(replay, "\x1b[31mred\x1b[0m-text") || !strings.Contains(replay, "\x1b[?2004h") {
		t.Errorf("重放丢了内容: %q", replay)
	}
	if n := w.Info().UnreadCount; n != 1 {
		t.Errorf("重连后又通知了一次: %d", n)
	}
}

// 断线期间才做完的，连回来要通知。
func TestSSHKeepNotifiesWhatHappenedOffline(t *testing.T) {
	disconnect := useLocalSSH(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{})
	ps := w.PTY()
	waitScreen(t, ps, `\$$`)
	home := os.Getenv("HOME")
	typeLine(t, ps, `printf '\033]7501;state=working:app=claude\007'; while [ ! -e "$HOME/go" ]; do sleep 0.1; done; printf '\033]7501;state=done:app=claude\007'; touch "$HOME/done"`)
	waitFor(t, 5*time.Second, "开始工作", func() bool { return w.Info().AgentState == AgentStateWorking })
	_ = os.WriteFile(filepath.Join(home, "offline"), nil, 0o600)
	disconnect()
	waitScreen(t, ps, "正在自动重连")
	_ = os.WriteFile(filepath.Join(home, "go"), nil, 0o600)
	waitFor(t, 5*time.Second, "离线时做完", func() bool { _, err := os.Stat(filepath.Join(home, "done")); return err == nil })
	_ = os.Remove(filepath.Join(home, "offline"))
	waitFor(t, 15*time.Second, "离线时的完成通知", func() bool { return w.Info().UnreadCount == 1 })
}

// 输出超过留存上限时，早先设置的终端模式仍然要补上。
func TestSSHKeepRestoresModesAfterOverflow(t *testing.T) {
	disconnect := useLocalSSH(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{})
	ps := w.PTY()
	waitScreen(t, ps, `\$$`)
	typeLine(t, ps, `printf '\033[?1049h\033[?1000h\033[>5u'; yes 0123456789012345678901234567890123456789 | head -n 60000; printf 'the-end\n'`)
	waitScreen(t, ps, `^the-end`)
	disconnect()
	waitFor(t, 15*time.Second, "重放", func() bool { return strings.Contains(string(ps.Scrollback()), "\x1bc") })
	waitScreen(t, ps, `^the-end`)
	out := string(ps.Scrollback())
	i := strings.LastIndex(out, "\x1bc")
	if i < 0 {
		t.Fatalf("重放的开头被挤掉了，本机留了 %d 字节，结尾 %q", len(out), out[len(out)-300:])
	}
	if head := out[i:min(i+400, len(out))]; !strings.Contains(head, "\x1b[?1000h") || !strings.Contains(head, "\x1b[?1049h\x1b[>5u") {
		t.Fatalf("没有补上全屏、鼠标和键盘模式: %q", head)
	}
}

// installRemoteAgent 在假的远端放一个 claude：显示收到的输入，读到 quit 就退出。
func installRemoteAgent(t *testing.T) {
	t.Helper()
	bin := filepath.Join(os.Getenv("HOME"), "bin")
	mkdirAll(t, bin)
	writeExecutableScript(t, filepath.Join(bin, "claude"), `#!/bin/sh
printf '\033[?2004hagent in %s\n' "$PWD"
while IFS= read -r line; do
  [ "$line" = quit ] && exit 0
  echo "asked: $line"
done
`)
	// PATH 只在登录配置里设，启动方式不对就找不到。
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".profile"), []byte("PATH=$HOME/bin:$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func remoteGitRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(os.Getenv("HOME"), "code", "api")
	mkdirAll(t, repo)
	for _, args := range [][]string{
		{"init", "-q", "-b", "trunk"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "t"},
		{"commit", "-q", "--allow-empty", "-m", "first"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return repo
}

func TestSSHLaunchAgentInOwnBranch(t *testing.T) {
	disconnect := useLocalSSH(t)
	installRemoteAgent(t)
	repo := remoteGitRepo(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{
		Agent: "claude", RemoteDir: "~/code/api", RemoteWorktree: true, Branch: "feat/login", Prompt: "write tests",
	})
	tree := filepath.Join(os.Getenv("HOME"), strings.TrimPrefix(w.RemoteDir, "~/"))
	if !strings.HasPrefix(w.RemoteDir, "~/.hivetty/worktrees/api-") || w.RemoteRepo != "~/code/api" || w.Info().Branch != "feat/login" {
		t.Fatalf("字段异常: %+v", w.Info())
	}
	ps := w.PTY()
	waitScreen(t, ps, `^agent in .*/\.hivetty/worktrees/api-`)
	waitScreen(t, ps, `write tests`)
	if text := screenOf(t, ps); strings.Contains(text, "asked:") {
		t.Fatalf("任务被自动提交了:\n%s", text)
	}
	// 重连接回同一个 agent，不重跑，也不再填一遍任务。
	disconnect()
	waitFor(t, 15*time.Second, "重放", func() bool { return strings.Contains(string(ps.Scrollback()), "\x1bc") })
	if text := waitScreen(t, ps, `write tests`); strings.Count(text, "agent in") != 1 {
		t.Fatalf("重连后 agent 又启动了一次:\n%s", text)
	}
	typeLine(t, ps, "")
	waitScreen(t, ps, `^asked: .*write tests`)
	typeLine(t, ps, "quit")
	waitScreen(t, ps, "Claude Code 已退出")
	waitFor(t, 3*time.Second, "标记清掉", func() bool { return !ps.AgentRunning() })
	typeLine(t, ps, "git branch --show-current")
	waitScreen(t, ps, `^feat/login`)

	// 新标签页进同一个目录，只开 shell。
	aux, err := m.AddTerminalSplit(w.ID, "shell", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killSession(aux.RemoteSession) })
	waitScreen(t, aux.PTY, `\$$`)
	typeLine(t, aux.PTY, "git branch --show-current")
	if text := waitScreen(t, aux.PTY, `^feat/login`); strings.Contains(text, "agent in") {
		t.Fatalf("新标签页也启动了 agent:\n%s", text)
	}

	if err := m.Archive(w.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "归档后删掉干净的 worktree", func() bool { _, err := os.Stat(tree); return os.IsNotExist(err) })
	if out, err := exec.Command("git", "-C", repo, "branch", "--list", "feat/login").Output(); err != nil || !strings.Contains(string(out), "feat/login") {
		t.Fatalf("分支应保留: %q, %v", out, err)
	}
}

// 有没提交的改动时，归档不能删目录。
func TestSSHArchiveKeepsDirtyWorktree(t *testing.T) {
	useLocalSSH(t)
	remoteGitRepo(t)
	m := newWorkspaceTestManager(t, t.TempDir())
	w := createKept(t, m, CreateWorkspaceRequest{RemoteDir: "~/code/api", RemoteWorktree: true})
	waitScreen(t, w.PTY(), `\$$`)
	tree := filepath.Join(os.Getenv("HOME"), strings.TrimPrefix(w.RemoteDir, "~/"))
	if err := os.WriteFile(filepath.Join(tree, "draft.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := sessionSocket(w.main().RemoteSession)
	if err := m.Archive(w.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "远端会话结束", func() bool { _, err := os.Stat(sock); return os.IsNotExist(err) })
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(tree, "draft.txt")); err != nil {
		t.Fatalf("没提交的改动被删了: %v", err)
	}
}

// 分支建不成、目录进不去、没装 agent：都要说清楚，任务不能落进 shell。
func TestSSHLaunchFailuresStayInShell(t *testing.T) {
	useLocalSSH(t)
	remoteGitRepo(t)
	mkdirAll(t, filepath.Join(os.Getenv("HOME"), "plain"))
	m := newWorkspaceTestManager(t, t.TempDir(), Agent{Name: "ghost", Bin: "/opt/local/bin/hivetty-no-such-agent"})
	var all []*Workspace
	for _, c := range []struct {
		req        CreateWorkspaceRequest
		want, tail string
	}{
		{CreateWorkspaceRequest{RemoteDir: "~/plain", RemoteWorktree: true}, "没有建成独立分支", "/plain"},
		{CreateWorkspaceRequest{RemoteDir: "~/nope"}, "进不去远端目录，已留在家目录，Agent 没有启动", ""},
		{CreateWorkspaceRequest{RemoteDir: "~/nope", RemoteWorktree: true}, "进不去远端目录，已留在家目录，Agent 没有启动", ""},
		{CreateWorkspaceRequest{RemoteDir: "~/code/api"}, "远端没有找到 hivetty-no-such-agent", "/code/api"},
	} {
		c.req.Agent, c.req.Prompt = "ghost", "rm-everything"
		w := createKept(t, m, c.req)
		all = append(all, w)
		waitScreen(t, w.PTY(), c.want)
		waitScreen(t, w.PTY(), `\$$`)
		typeLine(t, w.PTY(), `echo "at [${PWD#$HOME}]"`)
		waitScreen(t, w.PTY(), regexp.QuoteMeta("at ["+c.tail+"]"))
	}
	time.Sleep(2 * time.Second)
	for _, w := range all {
		if text := screenOf(t, w.PTY()); strings.Contains(text, "rm-everything") {
			t.Fatalf("任务被填进了 shell:\n%s", text)
		}
	}
}
