package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// fakeReviewAgent 在进程列表里看起来就是 name，启动时打印收到的参数，之后把收到的话原样打出来。
// 回答由测试经 hook 代它上报。
func fakeReviewAgent(t *testing.T, name string) Agent {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	writeExecutableScript(t, bin, `#!/bin/bash
case "$*" in
  --version) echo "codex-cli 0.179.0"; exit ;;
  *"features list") echo "apps stable true"; exit ;;
  *"mcp list --json") echo "[]"; exit ;;
  *" sandbox -- "*) echo ok; exit ;;
  --help) exit ;;
esac
stty raw -echo
printf 'ARGS<%s>\r\n' "$*"
exec -a `+name+` cat
`)
	return Agent{Name: name, Bin: bin}
}

type loopTest struct {
	t    *testing.T
	m    *WorkspaceManager
	w    *Workspace
	repo string
}

// newLoopTest 准备一个 Claude 写了改动、停下来等着的工作区。
func newLoopTest(t *testing.T) *loopTest {
	t.Helper()
	return newLoopTestWith(t, fakeReviewAgent(t, "claude"), fakeReviewAgent(t, "codex"))
}

// newLoopTestWith 用给定的作者和审查方，其余和 newLoopTest 一样。
func newLoopTestWith(t *testing.T, author, reviewer Agent) *loopTest {
	t.Helper()
	repo := newGitRepoForSessions(t)
	repo, _ = filepath.EvalSymlinks(repo)
	m, w := reviewWorkspace(t, repo, author.Name, author, reviewer)
	m.reviewTick = 30 * time.Millisecond
	lt := &loopTest{t: t, m: m, w: w, repo: repo}
	lt.waitOutput(MainTerminalID, "ARGS<")
	waitFor(t, 5*time.Second, "认出主终端里的 Agent", func() bool { return w.mainAgent() == author.Name })
	lt.edit("a.go", "package a\n")
	lt.reply(MainTerminalID, "写好了 a.go")
	return lt
}

func (lt *loopTest) edit(name, content string) {
	lt.t.Helper()
	writeFile(lt.t, filepath.Join(lt.repo, name), content)
}

func (lt *loopTest) start(req ReviewLoopRequest) ReviewLoop {
	lt.t.Helper()
	l, err := lt.m.StartReviewLoop(lt.w.ID, req)
	if err != nil {
		lt.t.Fatal(err)
	}
	lt.waitOutput(l.ReviewerTID, "ARGS<")
	return l
}

func (lt *loopTest) hook(ev HookEvent) {
	lt.t.Helper()
	ev.WorkspaceID = lt.w.ID
	if ok, err := lt.m.ApplyHookEvent(ev); err != nil || !ok {
		lt.t.Fatalf("上报没有收下: %v %v", ok, err)
	}
}

func (lt *loopTest) reply(tid, text string) {
	lt.t.Helper()
	lt.hook(HookEvent{TerminalID: tid, State: AgentStateDone, TurnEnd: true, Notify: true, Title: "Agent", Body: "做完了", FullMessage: text})
}

func (lt *loopTest) findings(tid string, fs ...ReviewFinding) {
	lt.t.Helper()
	raw, _ := json.Marshal(map[string]any{"findings": append([]ReviewFinding{}, fs...)})
	lt.reply(tid, string(raw))
}

func (lt *loopTest) output(tid string) string {
	term, err := lt.w.Terminal(tid)
	if err != nil {
		return ""
	}
	return string(term.PTY.Scrollback())
}

func (lt *loopTest) waitOutput(tid, want string) {
	lt.t.Helper()
	waitFor(lt.t, 10*time.Second, tid+" 收到 "+want, func() bool { return strings.Contains(lt.output(tid), want) })
}

func (lt *loopTest) waitPhase(phase string) *ReviewLoop {
	lt.t.Helper()
	waitFor(lt.t, 10*time.Second, "循环到 "+phase, func() bool { return lt.w.ReviewLoop().Phase == phase })
	return lt.w.ReviewLoop()
}

func (lt *loopTest) notified() (string, int) {
	info := lt.w.Info()
	if info.LastNotify == nil {
		return "", info.UnreadCount
	}
	return info.LastNotify.Body, info.UnreadCount
}

// waitNotified 等通知发出来：循环的新状态先能看到，通知随后才发。
func (lt *loopTest) waitNotified(want string) {
	lt.t.Helper()
	waitFor(lt.t, 5*time.Second, "通知 "+want, func() bool { body, _ := lt.notified(); return body == want })
}

// noisyClaude 是带着一个 MCP 子进程的假 Claude；busy 文件在的时候一直有输出。
func noisyClaude(t *testing.T) (ag Agent, busy string) {
	t.Helper()
	dir := t.TempDir()
	bin, busy := filepath.Join(dir, "claude"), filepath.Join(dir, "busy")
	writeExecutableScript(t, bin, `#!/bin/bash
stty raw -echo
printf 'ARGS<%s>\r\n' "$*"
while :; do [ ! -e "`+busy+`" ] || printf .; sleep 0.2; done &
(exec -a mcp-server-demo sleep 300) &
exec -a claude cat
`)
	return Agent{Name: "claude", Bin: bin}, busy
}

// waitState 等主终端的状态变成 state，依据是 source。先在输入框里打一个字，让 hook 报的「做完了」不再作数。
func (lt *loopTest) waitState(state, source string) {
	lt.t.Helper()
	if _, err := lt.w.PTY().Write([]byte("x")); err != nil {
		lt.t.Fatal(err)
	}
	waitFor(lt.t, 15*time.Second, state+" 依据 "+source, func() bool {
		lt.w.Info() // 顺便认一遍前台进程
		st, reason := lt.w.DetectTerminalState(lt.w.main())
		return st == state && reason.Source == source
	})
}

// Agent 里面总有前台进程（MCP 服务也是），不能因此一直等着不发。
func TestReviewLoopIgnoresChildProcesses(t *testing.T) {
	claude, _ := noisyClaude(t)
	lt := newLoopTestWith(t, claude, fakeReviewAgent(t, "codex"))
	lt.waitState(AgentStateWorking, "process")
	l := lt.start(ReviewLoopRequest{})
	lt.findings(l.ReviewerTID, must1)
	lt.waitOutput(MainTerminalID, "会崩溃")
}

// 作者一直停不下来时要告诉用户，它停下来以后消息自己发出去。
func TestReviewLoopPausesWhenAuthorStaysBusy(t *testing.T) {
	claude, busy := noisyClaude(t)
	lt := newLoopTestWith(t, claude, fakeReviewAgent(t, "codex"))
	lt.m.reviewWait = time.Second
	l := lt.start(ReviewLoopRequest{})
	writeFile(t, busy, "")
	lt.waitState(AgentStateWorking, "heuristic")
	if _, err := lt.m.ClearUnread(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	lt.findings(l.ReviewerTID, must1)
	const why = "Claude Code 一直在忙，等它停下来再发"
	if got := lt.waitPhase(LoopPaused); got.Detail != why {
		t.Errorf("暂停的原因: %q", got.Detail)
	}
	lt.waitNotified(why)
	time.Sleep(time.Second)
	if strings.Contains(lt.output(MainTerminalID), "会崩溃") {
		t.Error("作者在忙，不该发")
	}
	if err := os.Remove(busy); err != nil {
		t.Fatal(err)
	}
	lt.waitOutput(MainTerminalID, "会崩溃")
	lt.waitPhase(LoopFixing)
	if body, n := lt.notified(); body != why || n != 1 {
		t.Errorf("只通知一次: %q，共 %d 条", body, n)
	}
}

// 作者在等用户确认时已经列在「等你处理」里，等多久都不暂停。
func TestReviewLoopDoesNotPauseWhileAuthorIsBlocked(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.reviewWait = 200 * time.Millisecond
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateBlocked, Detail: "等待权限确认"})
	lt.findings(l.ReviewerTID, must1)
	lt.waitPhase(LoopFixing)
	time.Sleep(time.Second)
	if got := lt.w.ReviewLoop(); got.Phase != LoopFixing {
		t.Fatalf("等用户确认时不该暂停: %+v", got)
	}
	lt.reply(MainTerminalID, "确认过了")
	lt.waitOutput(MainTerminalID, "会崩溃")
}

func TestReviewLoopPassesInOneRound(t *testing.T) {
	lt := newLoopTest(t)
	if _, err := lt.m.SetReview(lt.w.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := lt.m.ClearUnread(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	l := lt.start(ReviewLoopRequest{Focus: "并发"})
	if l.Author != "claude" || l.Reviewer != "codex" || l.MaxRounds != DefaultReviewRounds || l.Phase != LoopReviewing {
		t.Fatalf("默认找另一个 Agent 审: %+v", l)
	}
	if st := lt.w.Info().ReviewState; st != ReviewNone {
		t.Errorf("以前的「已通过」要清掉，现在是 %q", st)
	}
	patch := filepath.Join(reviewDir(l.ID), "round-1.patch")
	for _, want := range []string{"default_permissions=", patch, "写好了 a.go", "并发"} {
		lt.waitOutput(l.ReviewerTID, want)
	}
	if raw, err := os.ReadFile(patch); err != nil || !strings.Contains(string(raw), "+package a") {
		t.Errorf("patch 里没有改动: %s %v", raw, err)
	}
	lt.findings(l.ReviewerTID, suggest1)
	got := lt.waitPhase(LoopDone)
	if got.Result != LoopPassed || len(got.Rounds) != 1 || len(got.Rounds[0].Findings) != 1 {
		t.Errorf("只有建议就算通过: %+v", got)
	}
	waitFor(t, 5*time.Second, "通知", func() bool { _, n := lt.notified(); return n > 0 })
	if body, n := lt.notified(); body != "审查通过，还有 1 条建议" || n != 1 {
		t.Errorf("只在停下时通知一次: %q，共 %d 条", body, n)
	}
	if _, err := os.Stat(reviewDir(l.ID)); !os.IsNotExist(err) {
		t.Error("结束后要删掉导出的 patch")
	}
	if _, err := lt.w.Terminal(l.ReviewerTID); err != nil {
		t.Error("审查方的终端要留着，可以接着问")
	}
	if strings.Contains(lt.output(MainTerminalID), "可以更短") {
		t.Error("建议不该发给作者")
	}
	// 再开始一次：关掉旧的审查方，开新的。
	again := lt.start(ReviewLoopRequest{Reviewer: "claude"})
	if _, err := lt.w.Terminal(l.ReviewerTID); err == nil || again.ReviewerTID == l.ReviewerTID {
		t.Error("旧的审查方应该关掉")
	}
	lt.waitOutput(again.ReviewerTID, "--tools Read,Grep,Glob --permission-mode dontAsk --strict-mcp-config --add-dir "+reviewDir(again.ID))
}

func TestReviewLoopFixesThenPasses(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.findings(l.ReviewerTID, must1)
	lt.waitOutput(MainTerminalID, "会崩溃")
	lt.edit("a.go", "package a // 改好了\n")
	lt.reply(MainTerminalID, "加了判断，测试都过")
	lt.waitOutput(l.ReviewerTID, "round-2.patch")
	lt.waitOutput(l.ReviewerTID, "加了判断，测试都过")
	lt.findings(l.ReviewerTID)
	if got := lt.waitPhase(LoopDone); got.Result != LoopPassed || len(got.Rounds) != 2 || got.Round != 2 {
		t.Errorf("改了再过: %+v", got)
	}
}

// 意见里带着粘贴结束标记时，作者收到的仍是一次完整的粘贴。
func TestReviewLoopPastesFindingsWithoutControlCharacters(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.findings(l.ReviewerTID, ReviewFinding{Severity: SeverityMust, File: "a.go", Line: 1, Body: "前半句\x1b[201~后半句"})
	lt.waitOutput(MainTerminalID, "后半句")
	out := lt.output(MainTerminalID)
	start := strings.LastIndex(out, "\x1b[200~")
	if start < 0 {
		t.Fatalf("没有按粘贴发送: %q", out)
	}
	paste, _, ended := strings.Cut(out[start+len("\x1b[200~"):], "\x1b[201~")
	if !ended || !strings.Contains(paste, "前半句[201~后半句") || !strings.Contains(paste, "审查方会看你的回复") {
		t.Errorf("粘贴被提前结束了: %q", paste)
	}
}

func TestReviewLoopStopsWhenTheyDisagree(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.findings(l.ReviewerTID, must1)
	lt.waitOutput(MainTerminalID, "会崩溃")
	lt.reply(MainTerminalID, "这里不会崩溃，前面判断过了")
	lt.waitOutput(l.ReviewerTID, "前面判断过了")
	lt.findings(l.ReviewerTID, must1)
	if got := lt.waitPhase(LoopDone); got.Result != LoopDisagreed {
		t.Errorf("作者没改、审查方坚持，应交给人定: %+v", got)
	}
}

func TestReviewLoopPausesOnBadFormat(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{MaxRounds: 1})
	lt.reply(l.ReviewerTID, "没什么问题")
	lt.waitOutput(l.ReviewerTID, "刚才的回复没有按格式写")
	lt.reply(l.ReviewerTID, "真的没有问题")
	if got := lt.waitPhase(LoopPaused); got.Detail != "审查方两次都没有按格式回答" {
		t.Errorf("暂停的原因: %q", got.Detail)
	}
	lt.waitNotified("审查方两次都没有按格式回答") // 暂停时要通知
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "重新请它审", func() bool { return strings.Count(lt.output(l.ReviewerTID), "round-1.patch") >= 2 })
	lt.findings(l.ReviewerTID, must1)
	if got := lt.waitPhase(LoopDone); got.Result != LoopUnresolved || strings.Contains(lt.output(MainTerminalID), "会崩溃") {
		t.Errorf("最后一轮的意见只列出来，不发给作者: %+v", got)
	}
}

func TestReviewLoopPausesWhenCodeChanges(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	lt.edit("a.go", "package a // 用户自己改了\n")
	lt.findings(l.ReviewerTID, must1)
	if got := lt.waitPhase(LoopPaused); got.Detail != "审查期间代码变了，意见的行号对不上" || len(got.Rounds) != 0 {
		t.Errorf("%+v", got)
	}
}

// 等用户确认不算停住；真的停住了才暂停，之后结果来了还接着走。
func TestReviewLoopWaitsForConfirmationButNotForever(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.reviewSilence = 400 * time.Millisecond
	l := lt.start(ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, State: AgentStateBlocked, Detail: "等待权限确认", Notify: true, Title: "Codex", Body: "等待权限确认"})
	if body, _ := lt.notified(); body != "等待权限确认" {
		t.Errorf("等确认照常通知: %q", body)
	}
	time.Sleep(time.Second)
	if got := lt.w.ReviewLoop(); got.Phase != LoopReviewing {
		t.Fatalf("等用户确认时不该暂停: %+v", got)
	}
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, State: AgentStateIdle})
	if got := lt.waitPhase(LoopPaused); got.Detail != "Codex 停了一阵，没有交出结果" {
		t.Errorf("暂停的原因: %q", got.Detail)
	}
	lt.waitNotified("Codex 停了一阵，没有交出结果")
	_, before := lt.notified()
	lt.findings(l.ReviewerTID)
	if got := lt.waitPhase(LoopDone); got.Result != LoopPassed {
		t.Errorf("结果来了就接着走: %+v", got)
	}
	lt.waitNotified("审查通过")
	if _, n := lt.notified(); n != before+1 {
		t.Errorf("晚到的结果只通知「审查通过」，不另说做完了: 多了 %d 条", n-before)
	}
}

// 合并以后工作区里的改动不再有人看，循环不能接着往里发意见。
func TestMergeEndsReviewLoop(t *testing.T) {
	repo := newGitRepoForSessions(t)
	m := newWorkspaceTestManager(t, repo, fakeReviewAgent(t, "claude"), fakeReviewAgent(t, "codex"))
	m.reviewTick = 30 * time.Millisecond
	w, err := m.Create(CreateWorkspaceRequest{Name: "W", Agent: "claude", Kind: WorkspaceKindWorktree})
	if err != nil {
		t.Fatal(err)
	}
	lt := &loopTest{t: t, m: m, w: w, repo: w.Dir}
	waitFor(t, 5*time.Second, "认出主终端里的 Agent", func() bool { return w.mainAgent() == "claude" })
	lt.edit("a.go", "package a\n")
	lt.reply(MainTerminalID, "写好了 a.go")
	l := lt.start(ReviewLoopRequest{})
	if _, err := m.Merge(w.ID); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("还没通过应拒绝合并: %v", err)
	}
	if got := w.ReviewLoop(); got.Phase != LoopReviewing {
		t.Fatalf("没有合并成，循环照常: %+v", got)
	}
	if _, err := m.SetReview(w.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Merge(w.ID); err != nil {
		t.Fatal(err)
	}
	if got := w.ReviewLoop(); got.Phase != LoopDone || got.Result != LoopStopped || got.Detail != "工作区已合并" {
		t.Fatalf("合并后循环应该结束: %+v", got)
	}
	if got := w.Info().ReviewState; got != ReviewMerged {
		t.Errorf("评审状态 %s", got)
	}
	lt.findings(l.ReviewerTID, must1)
	time.Sleep(10 * m.reviewTick)
	if out := lt.output(MainTerminalID); strings.Contains(out, "会崩溃") {
		t.Errorf("合并后还把意见发给了作者: %s", out)
	}
}

func TestReviewLoopShowsFindingsFirst(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{Confirm: true})
	lt.findings(l.ReviewerTID, must1, suggest1)
	lt.waitPhase(LoopConfirm)
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, []ReviewFinding{suggest1}); err == nil {
		t.Error("没有必须改的意见，没有东西可发")
	}
	// 用户改过的意见和审查方交的一样要检查，不合格就什么都不发，接着等。
	for name, bad := range map[string]ReviewFinding{
		"不认识的 severity": {Severity: "blocker", Body: "x"},
		"body 为空":       {Severity: SeverityMust, Body: " \n "},
	} {
		if _, err := lt.m.ContinueReviewLoop(lt.w.ID, []ReviewFinding{must2, bad}); err == nil || !strings.Contains(err.Error(), "第 2 条") {
			t.Errorf("%s 应该被拒绝: %v", name, err)
		}
	}
	if got := lt.w.ReviewLoop(); got.Phase != LoopConfirm {
		t.Fatalf("意见不合格时接着等用户: %+v", got)
	}
	edited := must2
	edited.Severity = " MUST "
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, []ReviewFinding{edited}); err != nil {
		t.Fatal(err)
	}
	lt.waitOutput(MainTerminalID, "没写")
	if strings.Contains(lt.output(MainTerminalID), "会崩溃") {
		t.Error("用户删掉的意见不该发给作者")
	}
}

func TestReviewLoopStops(t *testing.T) {
	for name, c := range map[string]struct {
		do     func(lt *loopTest, l ReviewLoop) error
		detail string
	}{
		"用户停止":  {func(lt *loopTest, _ ReviewLoop) error { _, err := lt.m.StopReviewLoop(lt.w.ID); return err }, "已停止"},
		"关掉审查方": {func(lt *loopTest, l ReviewLoop) error { return lt.m.CloseTerminal(lt.w.ID, l.ReviewerTID) }, "审查方的终端已经关了"},
		"作者退出":  {func(lt *loopTest, _ ReviewLoop) error { return lt.w.PTY().StopGraceful(time.Second) }, "作者的终端已经退出"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lt := newLoopTest(t)
			l := lt.start(ReviewLoopRequest{})
			if err := c.do(lt, l); err != nil {
				t.Fatal(err)
			}
			if got := lt.waitPhase(LoopDone); got.Result != LoopStopped || got.Detail != c.detail {
				t.Errorf("%+v", got)
			}
			if _, err := lt.m.StopReviewLoop(lt.w.ID); err == nil {
				t.Error("已经结束了，没有可停的")
			}
		})
	}
}

func TestReviewLoopSurvivesMainRestart(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	if _, err := lt.m.Restart(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := lt.w.ReviewLoop(); got.Phase != LoopPaused || got.Detail != "主终端重启过" {
		t.Fatalf("重启主终端只是暂停: %+v", got)
	}
	waitFor(t, 5*time.Second, "新的主终端", func() bool { return lt.w.mainAgent() == "claude" })
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "重新请它审", func() bool { return strings.Count(lt.output(l.ReviewerTID), "round-1.patch") >= 2 })
}

// Agent 退出后主终端回到 Shell，这时贴进去的话会被当成命令执行。
func TestReviewLoopNeverPastesIntoShell(t *testing.T) {
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{Confirm: true})
	lt.findings(l.ReviewerTID, must1)
	lt.waitPhase(LoopConfirm)
	shell, err := lt.m.AddTerminal(lt.w.ID, "shell", "sh", []string{"/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	lt.w.mu.Lock()
	lt.w.terminals[0].PTY, shell.PTY = shell.PTY, lt.w.terminals[0].PTY
	lt.w.mu.Unlock()
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := lt.waitPhase(LoopPaused); got.Detail != "主终端里的 Agent 已经退出" {
		t.Errorf("%+v", got)
	}
	if out := lt.output(MainTerminalID); strings.Contains(out, "会崩溃") {
		t.Errorf("意见被贴进了 Shell: %s", out)
	}
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != errNoReviewAuthor {
		t.Errorf("主终端里没有 Agent 时不能继续: %v", err)
	}
}

// 机器很忙时（比如刚从睡眠里醒来）ps 会超时。读不到进程不等于 Agent 退出了：等读得到了再发。
func TestReviewLoopWaitsWhenProcessesCannotBeRead(t *testing.T) {
	for name, script := range map[string]string{
		"超时":    "#!/bin/sh\nexec sleep 5\n",
		"只读到一半": "#!/bin/sh\necho '1 0 Ss /sbin/launchd'\nexec sleep 5\n",
	} {
		t.Run(name, func(t *testing.T) {
			lt := newLoopTest(t)
			l := lt.start(ReviewLoopRequest{Confirm: true})
			lt.findings(l.ReviewerTID, must1)
			lt.waitPhase(LoopConfirm)
			path, slow := os.Getenv("PATH"), t.TempDir()
			writeExecutableScript(t, filepath.Join(slow, "ps"), script)
			t.Setenv("PATH", slow+":"+path)
			if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Second) // 够 ps 超时两次
			if got := lt.w.ReviewLoop(); got.Phase != LoopFixing {
				t.Fatalf("Agent 还在，不该停下: %s %q", got.Phase, got.Detail)
			}
			if out := lt.output(MainTerminalID); strings.Contains(out, "会崩溃") {
				t.Fatalf("还不知道前台是谁就发了: %s", out)
			}
			t.Setenv("PATH", path)
			lt.waitOutput(MainTerminalID, "会崩溃")
		})
	}
}

// 一直读不到进程时也不能无限等下去。
func TestReviewLoopPausesWhenProcessesStayUnreadable(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.reviewWait = 500 * time.Millisecond
	l := lt.start(ReviewLoopRequest{Confirm: true})
	lt.findings(l.ReviewerTID, must1)
	lt.waitPhase(LoopConfirm)
	path, slow := os.Getenv("PATH"), t.TempDir()
	writeExecutableScript(t, filepath.Join(slow, "ps"), "#!/bin/sh\nexec sleep 5\n")
	t.Setenv("PATH", slow+":"+path)
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := lt.waitPhase(LoopPaused); got.Detail == "主终端里的 Agent 已经退出" {
		t.Errorf("Agent 还在: %q", got.Detail)
	}
	t.Setenv("PATH", path)
	lt.waitOutput(MainTerminalID, "会崩溃") // 读得到了就自己接着走
}

// Agent 被挂起或放到后台时进程还在，但前台是 Shell。
func TestMainAgentMustBeInForeground(t *testing.T) {
	_, w := reviewWorkspace(t, newGitRepoForSessions(t), "cat")
	for name, c := range map[string]struct{ script, want string }{
		"前台": {`set -m; (exec -a claude sleep 30); true`, "claude"},
		"后台": {`set -m; (exec -a claude sleep 30) & cat`, ""},
	} {
		bg, err := pty.Spawn(w.Dir, os.Environ(), defaultCols, defaultRows, []string{"/bin/bash", "-c", c.script})
		if err != nil {
			t.Fatal(err)
		}
		w.mu.Lock()
		old := w.terminals[0]
		w.terminals[0] = &WorkspaceTerminal{ID: MainTerminalID, PTY: bg}
		w.mu.Unlock()
		waitFor(t, 5*time.Second, "起好进程", func() bool {
			snap, _ := snapshotProcesses()
			agent, _ := detectActiveProcess([]int{bg.Pid()}, snap)
			return agent == "claude"
		})
		if got := w.mainAgent(); got != c.want {
			t.Errorf("%s: %q，应为 %q", name, got, c.want)
		}
		w.mu.Lock()
		w.terminals[0] = old
		w.mu.Unlock()
		_ = bg.StopGraceful(time.Second)
	}
}

// Agent 卡死不读输入时，循环暂停，重启仍然能做。
func TestReviewLoopPausesWhenAuthorIsFrozen(t *testing.T) {
	lt := newLoopTest(t)
	lt.m.reviewWriteLimit = time.Second
	l := lt.start(ReviewLoopRequest{Confirm: true})
	lt.findings(l.ReviewerTID, ReviewFinding{Severity: SeverityMust, File: "a.go", Line: 1, Body: strings.Repeat("长意见 ", 600)})
	lt.waitPhase(LoopConfirm)
	// 主终端换成一个在前台、认得出是 claude、但从不读输入的进程。
	frozen, err := pty.Spawn(lt.repo, os.Environ(), defaultCols, defaultRows, []string{"/bin/bash", "-c", "stty raw -echo; exec -a claude sleep 60"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = frozen.StopGraceful(time.Second) })
	lt.w.mu.Lock()
	old := lt.w.terminals[0]
	lt.w.terminals[0] = &WorkspaceTerminal{ID: MainTerminalID, Role: "agent", PTY: frozen}
	lt.w.mu.Unlock()
	t.Cleanup(func() { _ = old.PTY.StopGraceful(time.Second) })
	waitFor(t, 5*time.Second, "起好卡住的进程", func() bool { return lt.w.mainAgent() == "claude" })
	if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
		t.Fatal(err)
	}
	got := lt.waitPhase(LoopPaused)
	if got.Detail != "终端没有反应，消息没有发出去" {
		t.Errorf("暂停的原因: %q", got.Detail)
	}
	lt.waitNotified(got.Detail)
	done := make(chan error, 1)
	go func() {
		_, err := lt.m.Restart(lt.w.ID)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("重启卡住了")
	}
}

// 在 Claude Code 里按 Esc 打断时没有 hook，状态停在 working。暂停后点「继续」要照样重发；
// 暂停之后新报的 working 说明它在忙别的，要等它做完。
func TestReviewLoopResendsAfterSilence(t *testing.T) {
	for name, busyAgain := range map[string]bool{"停在旧的 working 上": false, "暂停后又开始干活": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lt := newLoopTest(t)
			lt.m.reviewSilence = time.Second
			l := lt.start(ReviewLoopRequest{})
			sent := func() int { return strings.Count(lt.output(MainTerminalID), "会崩溃") }
			lt.findings(l.ReviewerTID, must1)
			waitFor(t, 10*time.Second, "意见发给作者", func() bool { return sent() == 1 })
			lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateWorking})
			lt.waitPhase(LoopPaused)
			if busyAgain {
				lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateWorking})
			}
			if _, err := lt.m.ContinueReviewLoop(lt.w.ID, nil); err != nil {
				t.Fatal(err)
			}
			if busyAgain {
				time.Sleep(time.Second)
				if n := sent(); n != 1 {
					t.Fatalf("作者在忙，不该发: %d 次", n)
				}
				lt.reply(MainTerminalID, "忙完了")
			}
			waitFor(t, 5*time.Second, "意见重发给作者", func() bool { return sent() == 2 })
		})
	}
}

func TestReviewLoopStartRefusals(t *testing.T) {
	lt := newLoopTest(t)
	refused := func(name, want string, req ReviewLoopRequest) {
		t.Helper()
		if _, err := lt.m.StartReviewLoop(lt.w.ID, req); err == nil || err.Error() != want {
			t.Errorf("%s: %v，应为 %q", name, err, want)
		}
	}
	refused("轮数太多", "轮数要在 1 到 5 之间", ReviewLoopRequest{MaxRounds: 6})
	refused("不支持的 Agent", "审查方只支持 Claude Code 和 Codex", ReviewLoopRequest{Reviewer: "opencode"})
	lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateWorking})
	refused("作者在干活", "作者正在干活，停下来再开始", ReviewLoopRequest{})
	lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateBlocked})
	refused("作者在等确认", "作者在等你确认，处理完再开始", ReviewLoopRequest{})
	lt.reply(MainTerminalID, "好了")
	if err := os.Remove(filepath.Join(lt.repo, "a.go")); err != nil {
		t.Fatal(err)
	}
	refused("没有改动", "没有改动可审", ReviewLoopRequest{})
	lt.edit("a.go", "package a\n")
	l := lt.start(ReviewLoopRequest{})
	refused("已经在审", "已经有一个审查在进行", ReviewLoopRequest{})
	if err := lt.m.Archive(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(reviewDir(l.ID)); !os.IsNotExist(err) {
		t.Error("归档时要删掉导出的 patch")
	}
	if got := lt.w.ReviewLoop(); got.Detail != "工作区已归档" { // 不是当成「审查方的终端已经关了」再通知一次
		t.Errorf("%+v", got)
	}

	m, w := reviewWorkspace(t, lt.repo, "cat")
	if _, err := m.StartReviewLoop(w.ID, ReviewLoopRequest{}); err != errNoReviewAuthor {
		t.Errorf("主终端不是 Claude 或 Codex: %v", err)
	}
}

// codexSessions 准备两个 Codex 会话的文件：main-thread 是用户开的，child-thread 是它的子 agent。
func codexSessions(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writeCodexSession(t, home, "main-thread", codexMeta(codexUserSource))
	writeCodexSession(t, home, "child-thread", codexMeta(codexChildSource))
}

// codexTurn 代 Codex 上报它的一个会话答完了一轮，input 是这个会话收到过的话。
func (lt *loopTest) codexTurn(tid, thread, reply string, input ...string) {
	lt.t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "agent-turn-complete", "thread-id": thread, "input-messages": input, "last-assistant-message": reply})
	ev := ParseCodexHookPayload(string(raw), nil)
	ev.TerminalID = tid
	lt.hook(ev)
}

// childTurn 上报子 agent 答完了一轮，并确认终端的会话、状态和未读都没有变。
func (lt *loopTest) childTurn(tid, reply string, input ...string) {
	lt.t.Helper()
	term, err := lt.w.Terminal(tid)
	if err != nil {
		lt.t.Fatal(err)
	}
	type seen struct {
		session, state, notify string
		unread                 int
	}
	look := func() (s seen) {
		s.notify, s.unread = lt.notified()
		s.state, _ = lt.w.DetectTerminalState(term)
		lt.w.mu.Lock()
		s.session = term.AgentSessionID
		lt.w.mu.Unlock()
		return s
	}
	before := look()
	lt.codexTurn(tid, "child-thread", reply, input...)
	if after := look(); after != before {
		lt.t.Errorf("子 agent 做完，终端不该变: %+v，之前是 %+v", after, before)
	}
}

// quiet 确认过一阵循环还停在 phase。
func (lt *loopTest) quiet(phase, why string) {
	lt.t.Helper()
	time.Sleep(10 * lt.m.reviewTick)
	if got := lt.w.ReviewLoop(); got.Phase != phase {
		lt.t.Fatalf("%s: %+v", why, got)
	}
}

// 没有审查时也一样：子 agent 做完，Codex 还在干活，「续接对话」也不能接到子 agent 的会话。
func TestCodexSubAgentLeavesTerminalAlone(t *testing.T) {
	codexSessions(t)
	lt := newLoopTestWith(t, fakeReviewAgent(t, "codex"), fakeReviewAgent(t, "claude"))
	lt.codexTurn(MainTerminalID, "main-thread", "写好了", "写 a.go")
	if _, err := lt.m.ClearUnread(lt.w.ID); err != nil {
		t.Fatal(err)
	}
	lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateWorking})
	lt.childTurn(MainTerminalID, "用到三处", "写 a.go")
	if sid := lt.w.main().AgentSessionID; sid != "main-thread" {
		t.Errorf("会话应该还是主会话: %q", sid)
	}
	if reply, _ := lt.w.AgentReply(); reply != "写好了" {
		t.Errorf("最后一条回复变成了 %q", reply)
	}
}

// Codex 的子 agent 做完时也会报「答完了」，不能当成作者改完了。它收到的话里有主会话的全部消息，也有我们那条。
func TestCodexSubAgentDoesNotEndAuthorTurn(t *testing.T) {
	for name, childLast := range map[string]bool{"子 agent 先做完": false, "子 agent 后做完": true} {
		t.Run(name, func(t *testing.T) {
			codexSessions(t)
			lt := newLoopTestWith(t, fakeReviewAgent(t, "codex"), fakeReviewAgent(t, "claude"))
			lt.codexTurn(MainTerminalID, "main-thread", "写好了", "写 a.go")
			l := lt.start(ReviewLoopRequest{})
			lt.findings(l.ReviewerTID, must1)
			waitFor(t, 10*time.Second, "意见发给作者", func() bool { return !lt.w.reviewSnapshot().SentAt.IsZero() && lt.w.ReviewLoop().Phase == LoopFixing })
			input := []string{"写 a.go", authorPrompt(*lt.w.reviewSnapshot())}
			child := func() { lt.childTurn(MainTerminalID, "用到三处", input...) }
			answer := func() { lt.codexTurn(MainTerminalID, "main-thread", "加了判断", input...) }
			lt.hook(HookEvent{TerminalID: MainTerminalID, State: AgentStateWorking})
			if childLast { // 两条都到了，循环才来得及看
				lt.m.reviewsFrozen.Store(true)
				answer()
				child()
				lt.m.reviewsFrozen.Store(false)
			} else {
				child()
				lt.quiet(LoopFixing, "子 agent 做完不算作者改完")
				answer()
			}
			lt.waitPhase(LoopReviewing)
			if got := lt.w.reviewSnapshot(); got.AuthorReply != "加了判断" || got.Round != 2 {
				t.Errorf("第 %d 轮，作者的回复 %q", got.Round, got.AuthorReply)
			}
		})
	}
}

// 审查方的子 agent 说没有问题，不能当成审查结果。
func TestCodexSubAgentDoesNotEndReview(t *testing.T) {
	codexSessions(t)
	lt := newLoopTest(t)
	l := lt.start(ReviewLoopRequest{})
	prompt := reviewPrompt(*lt.w.reviewSnapshot(), filepath.Join(reviewDir(l.ID), "round-1.patch"))
	lt.hook(HookEvent{TerminalID: l.ReviewerTID, State: AgentStateWorking})
	lt.childTurn(l.ReviewerTID, `{"findings":[]}`, prompt)
	lt.quiet(LoopReviewing, "子 agent 的结论不算审查结果")
	raw, _ := json.Marshal(map[string]any{"findings": []ReviewFinding{must1}})
	lt.codexTurn(l.ReviewerTID, "main-thread", string(raw), prompt)
	lt.waitOutput(MainTerminalID, "会崩溃")
}
