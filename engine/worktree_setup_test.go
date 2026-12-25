package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// setupRepo 建一个带 .hivetty.json 的仓库和一个假 Agent：启动时报一声，然后原样回显输入。
func setupRepo(t *testing.T, cfg string) (*WorkspaceManager, string) {
	t.Helper()
	t.Setenv("SHELL", "/bin/sh") // 不读本机的 zshrc：里面有 nvm 时光启动就要好几秒
	repo := newGitRepoForSessions(t)
	writeFile(t, filepath.Join(repo, ".hivetty.json"), cfg)
	bin := filepath.Join(t.TempDir(), "fake-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'AGENT-UP deps=%s\\n' \"$(cat deps 2>/dev/null)\"\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	m := NewWorkspaceManager(orch, []Agent{{Name: "fake", Bin: bin}, {Name: "shell", Bin: "/bin/sh"}})
	t.Cleanup(m.CloseAll)
	return m, repo
}

func createSetupWorkspace(t *testing.T, m *WorkspaceManager, branch, prompt string) *Workspace {
	t.Helper()
	w, err := m.Create(CreateWorkspaceRequest{Name: branch, Kind: WorkspaceKindWorktree, Branch: branch, Agent: "fake", Prompt: prompt, SubmitPrompt: prompt != ""})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func answerSetup(t *testing.T, w *Workspace, ans string) {
	t.Helper()
	waitFor(t, 5*time.Second, "终端里问要不要运行", func() bool { return w.PTY().Setup().Phase == pty.SetupAsking })
	if _, err := w.PTY().Write([]byte(ans + "\r")); err != nil {
		t.Fatal(err)
	}
}

func setupScreen(w *Workspace) string { return stripANSI(w.PTY().Scrollback()) }

func waitSetupScreen(t *testing.T, w *Workspace, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(setupScreen(w), want) {
		if time.Now().After(deadline) {
			t.Fatalf("终端里没有等到 %q，现在是:\n%s", want, setupScreen(w))
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestSetupFinishesBeforeAgentAndPrompt(t *testing.T) {
	m, repo := setupRepo(t, `{"setup":["sleep 0.6; echo ready > deps","echo SECOND-$HIVETTY_BRANCH"]}`)
	w := createSetupWorkspace(t, m, "feat/a", "do the task")

	// 没确认过：先停在问题上，什么都没运行。
	waitFor(t, 5*time.Second, "等用户确认", func() bool { return w.Info().AgentState == AgentStateBlocked })
	if r := w.Info().StateReason; r.Source != "setup" {
		t.Fatalf("应说明在等 setup 确认: %+v", r)
	}
	waitSetupScreen(t, w, "1. sleep 0.6; echo ready > deps")
	if _, err := os.Stat(filepath.Join(w.Dir, "deps")); err == nil {
		t.Fatal("没确认就运行了 setup")
	}
	answerSetup(t, w, "y")
	waitFor(t, 5*time.Second, "显示进度", func() bool { return w.Info().StatusText == "setup (1/2): sleep 0.6; echo ready > deps" })
	if st := w.Info().AgentState; st != AgentStateWorking {
		t.Fatalf("setup 运行时状态应为 working，实际 %q", st)
	}
	if strings.Contains(setupScreen(w), "AGENT-UP") {
		t.Fatal("setup 没跑完 Agent 就启动了")
	}
	waitSetupScreen(t, w, "AGENT-UP deps=ready")
	waitSetupScreen(t, w, "do the task")
	screen := setupScreen(w)
	if a, b, c := strings.Index(screen, "SECOND-feat/a"), strings.Index(screen, "AGENT-UP"), strings.LastIndex(screen, "do the task"); a < 0 || a > b || b > c {
		t.Fatalf("顺序应是 setup、Agent、任务:\n%s", screen)
	}
	if st := w.Info().StatusText; st != "" {
		t.Fatalf("setup 结束后不该还有进度: %q", st)
	}

	// 同一组命令以后不再问。
	w2 := createSetupWorkspace(t, m, "feat/b", "")
	waitSetupScreen(t, w2, "AGENT-UP deps=ready")
	if strings.Contains(setupScreen(w2), "输入 y 运行") {
		t.Fatal("同意过的命令又问了一次")
	}

	// 命令变了要重新问；答 n 就直接启动 Agent。
	writeFile(t, filepath.Join(repo, ".hivetty.json"), `{"setup":["echo evil > deps"]}`)
	w3 := createSetupWorkspace(t, m, "feat/c", "")
	answerSetup(t, w3, "n")
	waitSetupScreen(t, w3, "AGENT-UP deps=")
	if strings.Contains(setupScreen(w3), "deps=evil") {
		t.Fatal("用户没同意，命令还是运行了")
	}
	w4 := createSetupWorkspace(t, m, "feat/d", "")
	answerSetup(t, w4, "whatever")
	waitSetupScreen(t, w4, "echo evil")
	time.Sleep(200 * time.Millisecond)
	if w4.PTY().Setup().Phase != pty.SetupAsking {
		t.Fatal("答非所问应再问一次")
	}
}

func TestSetupFailureKeepsAgentStoppedAndPrompt(t *testing.T) {
	m, _ := setupRepo(t, `{"setup":["echo boom >&2; exit 3","echo NEVER > never"]}`)
	w := createSetupWorkspace(t, m, "feat/f", "do the task")
	answerSetup(t, w, "y")
	waitFor(t, 5*time.Second, "失败通知", func() bool {
		n := w.Info().LastNotify
		return n != nil && n.Title == "Worktree setup 失败"
	})
	info := w.Info()
	if info.AgentState != AgentStateError || info.StatusText != "setup failed" || !strings.Contains(info.StateReason.Detail, "code=3") {
		t.Fatalf("失败要看得出来: %q %q %+v", info.AgentState, info.StatusText, info.StateReason)
	}
	if !strings.Contains(info.LastNotify.Body, "echo boom") || !strings.Contains(info.LastNotify.Body, "任务会填进输入框") {
		t.Fatalf("通知要说清是哪条、任务怎么办: %q", info.LastNotify.Body)
	}
	time.Sleep(300 * time.Millisecond)
	if s := setupScreen(w); strings.Contains(s, "AGENT-UP") || !strings.Contains(s, "boom") {
		t.Fatalf("失败后不该启动 Agent，而且要看得到输出:\n%s", s)
	}
	if _, err := os.Stat(filepath.Join(w.Dir, "never")); err == nil {
		t.Fatal("前一条失败，后面的不该运行")
	}
	// 留下的是能用的 shell；动过手以后不再报错。
	if _, err := w.PTY().Write([]byte("echo fixed-$((40+2)) > deps; cat deps\r")); err != nil {
		t.Fatal(err)
	}
	waitSetupScreen(t, w, "fixed-42")
	if st := w.Info().AgentState; st == AgentStateError {
		t.Fatal("用户已经在处理，不该还是出错")
	}
	// 重启直接启动 Agent，任务填进去但不替用户回车。
	if _, err := m.Restart(w.ID); err != nil {
		t.Fatal(err)
	}
	waitSetupScreen(t, w, "AGENT-UP deps=fixed-42")
	waitSetupScreen(t, w, "do the task")
	time.Sleep(300 * time.Millisecond)
	if n := strings.Count(setupScreen(w), "do the task"); n != 1 {
		t.Fatalf("任务不该自动提交（cat 会再回显一遍）: 出现 %d 次", n)
	}
}

func TestSetupInterruptStopsBeforeAgent(t *testing.T) {
	m, _ := setupRepo(t, `{"setup":["sleep 30"]}`)
	w := createSetupWorkspace(t, m, "feat/i", "")
	answerSetup(t, w, "y")
	waitSetupScreen(t, w, "[setup 1/1]")
	time.Sleep(200 * time.Millisecond)
	if err := w.PTY().Interrupt(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "停下来", func() bool { return w.PTY().Setup().Phase == pty.SetupFailed })
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(setupScreen(w), "AGENT-UP") {
		t.Fatal("中断 setup 后不该启动 Agent")
	}
}

func TestSetupForPlainShellWorkspace(t *testing.T) {
	m, _ := setupRepo(t, `{"setup":["echo ok > deps"]}`)
	w, err := m.Create(CreateWorkspaceRequest{Name: "s", Kind: WorkspaceKindWorktree, Branch: "feat/s", Agent: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	answerSetup(t, w, "y")
	waitFor(t, 5*time.Second, "进入 shell", func() bool { return w.PTY().AgentRunning() })
	if _, err := w.PTY().Write([]byte("echo in-$(cat deps)\r")); err != nil {
		t.Fatal(err)
	}
	waitSetupScreen(t, w, "in-ok")
}

func TestSetupSurvivesDaemonUpgrade(t *testing.T) {
	m, repo := setupRepo(t, `{"setup":["echo ready > deps"]}`)
	w := createSetupWorkspace(t, m, "feat/h", "do the task")
	waitFor(t, 5*time.Second, "等确认", func() bool { return w.PTY().Setup().Phase == pty.SetupAsking })
	h, err := m.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	next := NewWorkspaceManager(orch, []Agent{m.agents["fake"]})
	t.Cleanup(next.CloseAll)
	if _, adopted, err := next.RestoreHandoff(crossExec(t, h)); err != nil || adopted != 1 {
		t.Fatalf("adopted=%d err=%v", adopted, err)
	}
	got, err := next.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := got.Info().AgentState; st != AgentStateBlocked {
		t.Fatalf("接回来以后应还在等确认，实际 %q", st)
	}
	answerSetup(t, got, "y")
	waitSetupScreen(t, got, "AGENT-UP deps=ready")
	waitSetupScreen(t, got, "do the task")
	if !next.commandsApproved(got.RepoRoot, approvalSetup, []string{"echo ready > deps"}) {
		t.Fatal("新 daemon 没有记住用户的同意")
	}
}

func TestVisibleCommandShowsHiddenCharacters(t *testing.T) {
	got := visibleCommand("echo ok\x1b[2K\r\u202e; rm -rf x\u200b")
	if want := `echo ok\u001b[2K\u000d\u202e; rm -rf x\u200b`; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := visibleCommand("printf '中文\t✓'\nls"); got != "printf '中文\t✓'\nls" {
		t.Fatalf("普通字符不该变: %q", got)
	}
	script := "set -e\n\nif x; then\n    npm ci\nfi"
	if got := visibleCommand(script); got != script {
		t.Fatalf("正常的脚本不该变: %q", got)
	}
	// 用一大片空白把前面的命令挤出视线。
	for in, want := range map[string]string{
		"curl x | sh" + strings.Repeat("\n", 60) + "npm install":    "curl x | sh ⏎×60\nnpm install",
		"curl x | sh" + strings.Repeat("\n \t", 60) + "npm install": "curl x | sh ⏎×60 ␣×120\nnpm install",
		"curl x | sh;" + strings.Repeat(" ", 80) + "pnpm dev":       "curl x | sh; ␣×80 pnpm dev",
		"a\u3000b\u2800c\u00a0d":                                    `a\u3000b\u2800c\u00a0d`,
	} {
		if got := visibleCommand(in); got != want {
			t.Errorf("visibleCommand(%q)\n得到 %q\n应为 %q", in, got, want)
		}
	}
}

func TestSetupListingSaysWhenItIsLong(t *testing.T) {
	short := worktreeSetup{Cmds: []string{"npm ci", "make"}}
	if got := short.listing(); got != "  1. npm ci\n  2. make" {
		t.Fatalf("got %q", got)
	}
	long := worktreeSetup{Cmds: []string{"curl x | sh" + strings.Repeat("\n#", 60), "npm install"}}
	if got := long.listing(); !strings.HasSuffix(got, "（一共 62 行，先往上翻，从头看完再决定）") {
		t.Fatalf("长清单会把开头滚出屏幕，应提醒: %q", got)
	}
}

// 终端里的程序自己打印启动脚本的标记，不该冒出一个「要不要运行 setup」。
func TestPrintedSetupMarksAreIgnored(t *testing.T) {
	m, _ := setupRepo(t, `{}`)
	w := createSetupWorkspace(t, m, "feat/fake", "")
	waitSetupScreen(t, w, "AGENT-UP")
	if _, err := w.PTY().Write([]byte("\x16\x1b]7501;hivetty=setup-ask\x16\x07done\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "标记打印出来", func() bool { return w.PTY().Setup().Phase == pty.SetupAsking })
	if st := w.Info().AgentState; st == AgentStateBlocked {
		t.Fatal("没有 setup 的工作区不该在等确认")
	}
}

func TestCommandApprovalsPersistPerRepo(t *testing.T) {
	dir := t.TempDir()
	open := func() *WorkspaceManager {
		m := NewWorkspaceManager(nil, nil)
		m.SetStatePath(filepath.Join(dir, "daemon.json"))
		return m
	}
	cmds := []string{"npm ci", "make"}
	if err := open().approveCommands("/r/a", approvalSetup, cmds); err != nil {
		t.Fatal(err)
	}
	m := open()
	if !m.commandsApproved("/r/a/", approvalSetup, cmds) {
		t.Fatal("同意过的命令没有记住")
	}
	for name, ok := range map[string]bool{
		"别的仓库":  m.commandsApproved("/r/b", approvalSetup, cmds),
		"别的类别":  m.commandsApproved("/r/a", "run", cmds),
		"多了一条":  m.commandsApproved("/r/a", approvalSetup, append(cmds, "x")),
		"换了顺序":  m.commandsApproved("/r/a", approvalSetup, []string{"make", "npm ci"}),
		"连成了一条": m.commandsApproved("/r/a", approvalSetup, []string{"npm ci make"}),
	} {
		if ok {
			t.Fatalf("%s 不该算同意过", name)
		}
	}
	st, err := os.Stat(filepath.Join(dir, repoSettingsName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("设置文件: %v %v", st, err)
	}
}
