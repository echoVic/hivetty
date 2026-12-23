package remote

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// Agent 在等确认时，从手机发一段话会带着回车，等于替用户点头：先让用户处理确认。
func TestPhoneTextWaitsForPendingConfirmation(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	ws, err := wm.Create(engine.CreateWorkspaceRequest{Agent: "sh", Kind: engine.WorkspaceKindLocal, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: ws.ID, State: engine.AgentStateBlocked, PermissionTool: "Bash"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "记下从什么时候开始等", func() bool {
		_, since, blocked := wm.InputBlock(ws.ID)
		return blocked && time.Since(since) > 50*time.Millisecond
	})
	err = b.SendText(ws.ID, "echo SNEAKED", nil)
	if e := mapBackendError(err); e == nil || e.Code != CodeStale || !strings.Contains(e.Message, "等你确认") {
		t.Fatalf("应拒绝并说清原因: %+v (%v)", e, err)
	}
	if err := b.Review(ws.ID, "rejected", "echo SNEAKED"); err == nil {
		t.Fatal("打回意见也不该发进确认框")
	}
	if ws.Info().ReviewState == engine.ReviewRejected {
		t.Fatal("没发出去就不该记成已打回")
	}
	if strings.Contains(string(ws.PTY().Scrollback()), "SNEAKED") {
		t.Fatal("内容不该写进终端")
	}
	// 用户按过键，说明正对着确认框操作（比如选了「自己输入」），接下来的文字照发。
	if err := b.SendKey(ws.ID, "enter", 0); err != nil {
		t.Fatal(err)
	}
	if err := b.SendText(ws.ID, "echo TYPED", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "文字送达", func() bool { return strings.Contains(string(ws.PTY().Scrollback()), "TYPED") })
}

func TestPhoneAnswersSetupQuestion(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	repo := filepath.Join(dir, "setup-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hivetty.json"), []byte(`{"setup":["sleep 1; echo ready > deps"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	create := func(branch string) *engine.Workspace {
		t.Helper()
		ws, err := wm.Create(engine.CreateWorkspaceRequest{Agent: "sh", Kind: engine.WorkspaceKindWorktree, Dir: repo, Branch: branch})
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	ask := func(ws *engine.Workspace) *PermissionView {
		t.Helper()
		var p *PermissionView
		eventually(t, "手机上看到要运行的命令", func() bool {
			d, err := b.Detail(ws.ID)
			p = d.Permission
			return err == nil && p != nil && p.Seq > 0
		})
		if p.Tool != "setup" || !p.CanDecide || !strings.Contains(p.Input, "echo ready > deps") {
			t.Fatalf("%+v", p)
		}
		return p
	}

	no := create("feat/no")
	p := ask(no)
	if err := b.SendText(no.ID, "y", nil); err == nil {
		t.Fatal("问要不要运行时，发一段话不该算回答")
	}
	if err := b.SendKey(no.ID, "allow", p.Seq+7); !errors.Is(err, ErrStale) {
		t.Fatalf("序号不对应拒绝: %v", err)
	}
	if err := b.SendKey(no.ID, "deny", p.Seq); err != nil {
		t.Fatal(err)
	}
	eventually(t, "跳过后启动 Agent", func() bool { return no.PTY().AgentRunning() })
	if _, err := os.Stat(filepath.Join(no.Dir, "deps")); err == nil {
		t.Fatal("拒绝后不该运行")
	}

	yes := create("feat/yes")
	if err := b.SendKey(yes.ID, "allow", ask(yes).Seq); err != nil {
		t.Fatal(err)
	}
	eventually(t, "setup 开始", func() bool { return yes.Info().StateReason.Rule == engine.SetupRunningRule })
	if e := mapBackendError(b.SendText(yes.ID, "hello", nil)); e == nil || !strings.Contains(e.Message, "setup 还没跑完") {
		t.Fatalf("setup 没跑完时应说清楚: %+v", e)
	}
	eventually(t, "跑完", func() bool {
		_, err := os.Stat(filepath.Join(yes.Dir, "deps"))
		return err == nil && yes.PTY().AgentRunning()
	})
}
