package ctl

import (
	"bytes"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

// reviewServer 开一个工作区，主终端里是假的 Claude，仓库里有一处改动。
func reviewServer(t *testing.T) (addr, wid string) {
	t.Helper()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/bash\nstty raw -echo\nexec -a claude cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	orch, err := engine.New(repo)
	if err != nil {
		t.Fatal(err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{{Name: "claude", Bin: bin}})
	t.Cleanup(wm.CloseAll)
	ts := httptest.NewServer(server.NewStandaloneMux(orch, wm))
	t.Cleanup(ts.Close)
	ws, err := client.New(ts.URL).CreateWorkspace(client.CreateWorkspaceRequest{Name: "review", Agent: "claude", Kind: "local"})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(ts.URL, "http://"), ws.ID
}

func TestReviewCommand(t *testing.T) {
	reviewPoll = 20 * time.Millisecond
	addr, wid := reviewServer(t)
	t.Setenv("HIVETTY_WORKSPACE_ID", wid)
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := Run(addr, append([]string{"review"}, args...), &out, &out)
		return code, out.String()
	}
	answer := func(tid, text string) {
		t.Helper()
		if err := engine.PostHookEvent(addr, engine.HookEvent{WorkspaceID: wid, TerminalID: tid, State: engine.AgentStateDone, TurnEnd: true, FullMessage: text}); err != nil {
			t.Fatal(err)
		}
	}
	loop := func() *client.ReviewLoop {
		t.Helper()
		ws, err := client.New(addr).GetWorkspace(wid)
		if err != nil {
			t.Fatal(err)
		}
		return ws.ReviewLoop
	}

	if code, out := run("status"); code != 0 || !strings.Contains(out, "还没有审查过") {
		t.Fatalf("status: %d %s", code, out)
	}
	if code, out := run("stop"); code != 1 || !strings.Contains(out, "没有正在进行的审查") {
		t.Fatalf("stop: %d %s", code, out)
	}
	if code, _ := run("begin"); code != 2 {
		t.Fatalf("不认识的动作应该报用法错误: %d", code)
	}

	answer("agent", "写好了")
	var code int
	var out string
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) { // 假 Agent 可能还没起来
		if code, out = run("start", "-by", "claude", "-confirm", "-rounds", "2"); code == 0 || time.Now().After(end) {
			break
		}
	}
	if code != 0 || !strings.Contains(out, "第 1/2 轮 · claude 正在审") {
		t.Fatalf("start: %d %s", code, out)
	}
	answer(loop().ReviewerTID, `{"findings":[{"severity":"must","file":"a.go","line":1,"body":"缺少注释"},{"severity":"suggest","file":"","line":0,"body":"补测试"}]}`)
	for end := time.Now().Add(10 * time.Second); loop().Phase != client.LoopConfirm; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("没有等到意见: %+v", loop())
		}
	}
	if code, out = run("status"); code != 0 || !strings.Contains(out, "[必须改] a.go:1\n  缺少注释") {
		t.Fatalf("status: %d %s", code, out)
	}
	if !strings.Contains(out, "[建议] 整体\n  补测试") {
		t.Fatalf("说的不是某个文件时写「整体」: %s", out)
	}
	// 空列表不等于「照原样发」；不合格的意见被拒绝。两种都接着等用户。
	for want, fs := range map[string][]client.ReviewFinding{
		"没有要发给作者的意见": {},
		"severity":   {{Severity: "blocker", Body: "x"}},
	} {
		if _, err := client.New(addr).ContinueReviewLoop(wid, fs); err == nil || !strings.Contains(err.Error(), want) || loop().Phase != client.LoopConfirm {
			t.Fatalf("应该被拒绝（%s）: %v", want, err)
		}
	}
	if code, out = run("continue"); code != 0 || !strings.Contains(out, "claude 正在改") {
		t.Fatalf("continue: %d %s", code, out)
	}
	if code, out = run("stop"); code != 0 || !strings.Contains(out, "已停止") {
		t.Fatalf("stop: %d %s", code, out)
	}

	// -wait 等到停下来，用退出码说明通过没有。
	for reply, want := range map[string]int{`{"findings":[]}`: 0, `{"findings":[{"severity":"must","file":"a.go","line":1,"body":"还是不对"}]}`: 1} {
		answer("agent", "好了")
		old := loop().ID
		done := make(chan int, 1)
		go func() {
			var out bytes.Buffer
			done <- Run(addr, []string{"review", "start", "-by", "claude", "-rounds", "1", "-wait"}, &out, &out)
		}()
		for end := time.Now().Add(10 * time.Second); loop().ID == old; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("没有开始新的审查")
			}
		}
		answer(loop().ReviewerTID, reply)
		select {
		case code := <-done:
			if code != want {
				t.Errorf("回答 %s 时退出码是 %d，应为 %d", reply, code, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("-wait 没有返回")
		}
	}

	// 在 hivetty 终端外面要写明工作区，写在选项前面时后面的选项照样生效。
	t.Setenv("HIVETTY_WORKSPACE_ID", "")
	if code, out := run("status"); code != 2 || !strings.Contains(out, "缺少工作区 ID") {
		t.Fatalf("status: %d %s", code, out)
	}
	if code, out := run("status", wid, "-json"); code != 0 || !strings.Contains(out, `"result": "unresolved"`) && !strings.Contains(out, `"result": "passed"`) {
		t.Fatalf("status -json: %d %s", code, out)
	}
	if code, out := run("status", wid, "claude"); code != 2 || !strings.Contains(out, "多余的参数") {
		t.Fatalf("多余的参数应该报用法错误: %d %s", code, out)
	}
}
