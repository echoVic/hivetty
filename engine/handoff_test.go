package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

var handoffCounterRE = regexp.MustCompile(`(?m)^line (\d+)\r?$`)

func handoffCounterLines(raw []byte) []int {
	var out []int
	for _, m := range handoffCounterRE.FindAllStringSubmatch(string(raw), -1) {
		n, _ := strconv.Atoi(m[1])
		out = append(out, n)
	}
	return out
}

func plainDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, _ = filepath.EvalSymlinks(dir)
	return dir
}

// crossExec 模拟 exec：交接内容过一遍 JSON（真实流程里是写文件再读），
// fd 各复制一份给「新进程」用（同一进程里旧会话还占着原来那个）。
func crossExec(t *testing.T, h *DaemonHandoff) *DaemonHandoff {
	t.Helper()
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var out DaemonHandoff
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	for i := range out.Terminals {
		nfd, err := syscall.Dup(out.Terminals[i].Session.FD)
		if err != nil {
			t.Fatal(err)
		}
		out.Terminals[i].Session.FD = nfd
	}
	return &out
}

func TestHandoffKeepsTerminalsRunning(t *testing.T) {
	dir := plainDir(t, "proj")
	old := newWorkspaceTestManager(t, dir)
	ws, err := old.Create(CreateWorkspaceRequest{Name: "local", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	aux, err := old.AddTerminal(ws.ID, "shell", "aux", []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	mainPTY := ws.PTY()
	if _, err := mainPTY.Write([]byte("i=0; while :; do echo \"line $i\"; i=$((i+1)); sleep 0.002; done\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "主终端开始数数", func() bool { return len(handoffCounterLines(mainPTY.Scrollback())) >= 30 })
	if _, err := old.Notify(ws.ID, "Claude", "等你确认"); err != nil {
		t.Fatal(err)
	}
	if ok, err := old.Hook(ws.ID, 1, AgentStateBlocked, "需要写权限"); err != nil || !ok {
		t.Fatalf("Hook: ok=%v err=%v", ok, err)
	}
	mainPID, auxPID := mainPTY.Pid(), aux.PTY.Pid()

	h, err := old.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Terminals) != 2 {
		t.Fatalf("应交接 2 个终端，实际 %d", len(h.Terminals))
	}
	before := len(handoffCounterLines(mainPTY.Scrollback()))
	time.Sleep(150 * time.Millisecond)
	if got := len(handoffCounterLines(mainPTY.Scrollback())); got != before {
		t.Fatalf("交接准备好之后旧 daemon 还在读终端：%d → %d 行", before, got)
	}

	next := newWorkspaceTestManager(t, dir)
	restored, adopted, err := next.RestoreHandoff(crossExec(t, h))
	if err != nil || restored != 1 || adopted != 2 {
		t.Fatalf("RestoreHandoff: restored=%d adopted=%d err=%v", restored, adopted, err)
	}
	got, err := next.Get(ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PTY().Pid() != mainPID {
		t.Fatalf("主终端的进程被换掉了：%d → %d", mainPID, got.PTY().Pid())
	}
	gotAux, err := got.Terminal(aux.ID)
	if err != nil || gotAux.PTY.Pid() != auxPID {
		t.Fatalf("辅助终端的进程被换掉了：%d → %v (%v)", auxPID, gotAux, err)
	}
	// 接回来后接着数，而且和交接前一路连续。
	waitFor(t, 10*time.Second, "接回来的终端继续输出", func() bool {
		return len(handoffCounterLines(got.PTY().Scrollback())) >= before+80
	})
	nums := handoffCounterLines(got.PTY().Scrollback())
	for i := 1; i < len(nums); i++ {
		if nums[i] != nums[i-1]+1 {
			t.Fatalf("跨交接输出不连续：%d 之后是 %d", nums[i-1], nums[i])
		}
	}
	info := got.Info()
	if info.UnreadCount != 1 || info.AgentState != AgentStateBlocked {
		t.Fatalf("运行时状态没带过来：unread=%d state=%q", info.UnreadCount, info.AgentState)
	}
	// 接回来的终端照常可写。
	if _, err := gotAux.PTY.Write([]byte("echo handoff-$((40+2))\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "辅助终端响应输入", func() bool {
		return regexp.MustCompile(`(?m)^handoff-42\r?$`).Match(gotAux.PTY.Scrollback())
	})
}

func TestAbortHandoffResumesReading(t *testing.T) {
	dir := plainDir(t, "proj")
	sm := newWorkspaceTestManager(t, dir)
	ws, err := sm.Create(CreateWorkspaceRequest{Name: "local", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	p := ws.PTY()
	if _, err := p.Write([]byte("i=0; while :; do echo \"line $i\"; i=$((i+1)); sleep 0.002; done\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "开始数数", func() bool { return len(handoffCounterLines(p.Scrollback())) >= 20 })
	if _, err := sm.PrepareHandoff(); err != nil {
		t.Fatal(err)
	}
	before := len(handoffCounterLines(p.Scrollback()))
	sm.AbortHandoff()
	waitFor(t, 10*time.Second, "放弃交接后继续输出", func() bool { return len(handoffCounterLines(p.Scrollback())) >= before+50 })
	nums := handoffCounterLines(p.Scrollback())
	for i := 1; i < len(nums); i++ {
		if nums[i] != nums[i-1]+1 {
			t.Fatalf("放弃交接后输出不连续：%d 之后是 %d", nums[i-1], nums[i])
		}
	}
}

// 工作区的目录可能早就删了（比如清掉的 worktree），终端却 cd 去了别处接着干活。
// 升级不能因此把里面活着的会话杀掉。
func TestHandoffKeepsTerminalsWhoseFolderIsGone(t *testing.T) {
	keep, gone, elsewhere := plainDir(t, "keep"), plainDir(t, "gone"), plainDir(t, "elsewhere")
	old := newWorkspaceTestManager(t, keep)
	ws, err := old.Create(CreateWorkspaceRequest{Name: "gone", Agent: "sh", Kind: WorkspaceKindLocal, Dir: gone})
	if err != nil {
		t.Fatal(err)
	}
	aux, err := old.AddTerminal(ws.ID, "shell", "aux", []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*pty.Session{ws.PTY(), aux.PTY} {
		if _, err := p.Write([]byte("cd '" + elsewhere + "' && echo moved-$((40+2))\n")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, "终端换了目录", func() bool {
			return regexp.MustCompile(`(?m)^moved-42\r?$`).Match(p.Scrollback())
		})
	}
	mainPID, auxPID := ws.PTY().Pid(), aux.PTY.Pid()
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	h, err := old.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}

	next := newWorkspaceTestManager(t, keep)
	restored, adopted, err := next.RestoreHandoff(crossExec(t, h))
	if err != nil || restored != 1 || adopted != 2 {
		t.Fatalf("RestoreHandoff: restored=%d adopted=%d err=%v", restored, adopted, err)
	}
	got, err := next.Get(ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PTY().Pid() != mainPID {
		t.Fatalf("主终端的进程被换掉了：%d → %d", mainPID, got.PTY().Pid())
	}
	if gotAux, err := got.Terminal(aux.ID); err != nil || gotAux.PTY.Pid() != auxPID {
		t.Fatalf("辅助终端的进程被换掉了：%d → %v (%v)", auxPID, gotAux, err)
	}
}

// 主终端已经退出、目录也没了，辅助终端还活着：主终端得换个地方重新启动，不能连累辅助终端。
func TestHandoffKeepsLiveTerminalWhenMainExitedAndFolderIsGone(t *testing.T) {
	keep, gone := plainDir(t, "keep"), plainDir(t, "gone")
	old := newWorkspaceTestManager(t, keep)
	ws, err := old.Create(CreateWorkspaceRequest{Name: "gone", Agent: "sh", Kind: WorkspaceKindLocal, Dir: gone})
	if err != nil {
		t.Fatal(err)
	}
	aux, err := old.AddTerminal(ws.ID, "shell", "aux", []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	auxPID := aux.PTY.Pid()
	h, err := old.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	h = crossExec(t, h)
	h.Terminals = slices.DeleteFunc(h.Terminals, func(ht HandoffTerminal) bool {
		if ht.TID == MainTerminalID {
			_ = syscall.Close(ht.Session.FD)
			return true
		}
		return false
	})
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}

	next := newWorkspaceTestManager(t, keep)
	restored, adopted, err := next.RestoreHandoff(h)
	if err != nil || restored != 1 || adopted != 1 {
		t.Fatalf("RestoreHandoff: restored=%d adopted=%d err=%v", restored, adopted, err)
	}
	got, err := next.Get(ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotAux, err := got.Terminal(aux.ID); err != nil || gotAux.PTY.Pid() != auxPID {
		t.Fatalf("辅助终端的进程被换掉了：%d → %v (%v)", auxPID, gotAux, err)
	}
}

// 不是升级交接（daemon 重启过、终端都不在了）时，目录没了的工作区照旧不恢复。
func TestRestoreSkipsWorkspaceWhoseFolderIsGone(t *testing.T) {
	keep, gone := plainDir(t, "keep"), plainDir(t, "gone")
	old := newWorkspaceTestManager(t, keep)
	if _, err := old.Create(CreateWorkspaceRequest{Name: "gone", Agent: "sh", Kind: WorkspaceKindLocal, Dir: gone}); err != nil {
		t.Fatal(err)
	}
	st := old.snapshotState()
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	if n, err := newWorkspaceTestManager(t, keep).restoreState(st, nil); err != nil || n != 0 {
		t.Fatalf("restoreState: %d, %v", n, err)
	}
}

func TestRestoreHandoffEndsTerminalsItCannotPlace(t *testing.T) {
	keep, other := plainDir(t, "keep"), plainDir(t, "other")
	old := newWorkspaceTestManager(t, keep)
	kept, err := old.Create(CreateWorkspaceRequest{Name: "keep", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	lost, err := old.Create(CreateWorkspaceRequest{Name: "lost", Agent: "sh", Kind: WorkspaceKindLocal, Dir: other})
	if err != nil {
		t.Fatal(err)
	}
	lostPID := lost.PTY().Pid()
	h, err := old.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	h.State.Workspaces = slices.DeleteFunc(h.State.Workspaces, func(pw PersistedWorkspace) bool { return pw.ID == lost.ID })

	next := newWorkspaceTestManager(t, keep)
	restored, adopted, err := next.RestoreHandoff(crossExec(t, h))
	if err != nil || restored != 1 || adopted != 1 {
		t.Fatalf("RestoreHandoff: restored=%d adopted=%d err=%v", restored, adopted, err)
	}
	if _, err := next.Get(kept.ID); err != nil {
		t.Fatalf("状态里有的工作区应恢复: %v", err)
	}
	// 状态里没有这个工作区，它的终端没有地方可放，进程不能留着没人管。
	// 真实流程里 exec 之后只有新进程拿着这个 PTY，关掉它进程就能退干净；这里旧会话还占着
	// 同一个 PTY 而且不读，会话组长退出时要等输出排空，所以让旧会话接着读。
	lost.PTY().Thaw()
	select {
	case <-lost.PTY().Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("没能安置的终端进程 %d 还活着", lostPID)
	}

	bad := *h
	bad.Version = HandoffVersion + 1
	if _, _, err := newWorkspaceTestManager(t, keep).RestoreHandoff(&bad); err == nil {
		t.Fatalf("交接格式版本不一致应拒绝")
	}
}
