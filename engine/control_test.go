package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPerPaneIndependentStateDoneAndAggregation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "proj")
	writeExecutableScript(t, filepath.Join(t.TempDir(), "noop"), "#!/bin/sh\n")
	sm := newWorkspaceTestManager(t, dir)
	_ = writeExecutableScript

	s, err := sm.Create(CreateWorkspaceRequest{Name: "pane-test", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t2, err := sm.AddTerminal(s.ID, "shell", "aux-1", []string{"/bin/sh"})
	if err != nil {
		t.Fatalf("AddTerminal t2: %v", err)
	}
	t3, err := sm.AddTerminal(s.ID, "shell", "aux-2", []string{"/bin/sh"})
	if err != nil {
		t.Fatalf("AddTerminal t3: %v", err)
	}

	// Hook 分别上报各窗格独立状态：main=idle, t2=done, t3=working -> 聚合为 working；再让 t2 变 blocked -> 聚合为 blocked
	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: MainTerminalID, State: AgentStateIdle, Detail: "待命"})
	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: t2.ID, State: AgentStateDone, Detail: "测试跑完"})
	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: t3.ID, State: AgentStateWorking, Detail: "编译中"})

	inf := s.Info()
	if inf.AgentState != AgentStateWorking {
		t.Fatalf("工作区聚合应优先 working > done > idle，实际 %q", inf.AgentState)
	}
	if len(inf.Terminals) != 3 {
		t.Fatalf("期望 3 个终端，实际 %d", len(inf.Terminals))
	}
	if inf.Terminals[0].AgentState != AgentStateIdle || inf.Terminals[1].AgentState != AgentStateDone || inf.Terminals[2].AgentState != AgentStateWorking {
		t.Fatalf("各窗格独立状态异常: %+v", inf.Terminals)
	}

	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: t2.ID, State: AgentStateBlocked, Detail: "等待确认"})
	if st, _ := s.DetectState(); st != AgentStateBlocked {
		t.Fatalf("blocked 应最高优先级覆盖 working，实际 %q", st)
	}

	// t3 恢复 idle，t2 通过 Input(Submit=true) 清除粘性 done/hook
	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: t3.ID, State: AgentStateIdle})
	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: t2.ID, State: AgentStateDone, Detail: "done-ok"})
	if st, _ := s.DetectState(); st != AgentStateDone {
		t.Fatalf("仅剩 done 与 idle 时工作区应聚合为 done，实际 %q", st)
	}

	if err := sm.Input(s.ID, t2.ID, InputRequest{Data: "echo next-step", Submit: true}); err != nil {
		t.Fatalf("Input: %v", err)
	}
	waitFor(t, 4*time.Second, "Wait 捕获 pattern=next-step 且不再保持 done", func() bool {
		out, err := sm.Output(s.ID, t2.ID, OutputOptions{Lines: 20})
		return err == nil && strings.Contains(out.Text, "next-step")
	})
}

func TestControlPlaneOutputInputWaitAndEvents(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ctrl")
	sm := newWorkspaceTestManager(t, dir)

	evCh, unsub := sm.SubscribeEvents()
	defer unsub()

	s, err := sm.Create(CreateWorkspaceRequest{Name: "ctrl", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 应收到 workspace.created 事件
	select {
	case ev := <-evCh:
		if ev.Type != EventWorkspaceCreated || ev.WorkspaceID != s.ID {
			t.Fatalf("首个事件期望 workspace.created，实际 %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时未收到 workspace.created 事件")
	}

	// 发送命令 + Wait 正则等待（拼接参数避免匹配到 PTY 回显字面量）
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{
		Data: "printf '\\033[32mBUILD_%s\\033[0m\\n' GREEN", Submit: true,
	}); err != nil {
		t.Fatalf("Input: %v", err)
	}

	res, err := sm.Wait(context.Background(), s.ID, MainTerminalID, WaitOptions{
		States:  []string{AgentStateWorking, AgentStateDone, AgentStateIdle},
		Pattern: `BUILD_GREEN`,
		Timeout: 5 * time.Second,
	})
	if err != nil || !res.Matched || res.TimedOut || !strings.Contains(res.Output, "BUILD_GREEN") {
		t.Fatalf("Wait 匹配失败: err=%v res=%+v", err, res)
	}

	// Output 默认去除 ANSI，Raw=true 保留 ANSI
	cleanOut, err := sm.Output(s.ID, MainTerminalID, OutputOptions{Lines: 50})
	if err != nil || strings.Contains(cleanOut.Text, "\x1b[32m") || !strings.Contains(cleanOut.Text, "BUILD_GREEN") {
		t.Fatalf("Output 去 ANSI 异常: err=%v out=%+v", err, cleanOut)
	}
	rawOut, err := sm.Output(s.ID, MainTerminalID, OutputOptions{Lines: 50, Raw: true})
	if err != nil || !strings.Contains(rawOut.Text, "\x1b[32m") {
		t.Fatalf("Output raw=true 应保留 ANSI: err=%v out=%+v", err, rawOut)
	}

	// Wait 超时返回结构化 TimedOut=true（不返回 err）
	timeoutRes, err := sm.Wait(context.Background(), s.ID, MainTerminalID, WaitOptions{
		States:  []string{AgentStateBlocked},
		Timeout: 120 * time.Millisecond,
	})
	if err != nil || timeoutRes.Matched || !timeoutRes.TimedOut {
		t.Fatalf("Wait 超时返回异常: err=%v res=%+v", err, timeoutRes)
	}

	// 发送 Ctrl-C (Interrupt) 不报错且退出命令能触发 terminal.exited 事件
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: "sleep 30", Submit: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Interrupt: true}); err != nil {
		t.Fatalf("Input Interrupt 失败: %v", err)
	}
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: "exit 0", Submit: true}); err != nil {
		t.Fatal(err)
	}
	exitRes, err := sm.Wait(context.Background(), s.ID, MainTerminalID, WaitOptions{
		States:  []string{AgentStateExited},
		Timeout: 4 * time.Second,
	})
	if err != nil || !exitRes.Matched || exitRes.State != AgentStateExited {
		t.Fatalf("等待 exited 失败: err=%v res=%+v", err, exitRes)
	}
}

func TestOSC7501StateDetectionPriorityAndSubTasks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "osc7501")
	sm := newWorkspaceTestManager(t, dir)

	s, err := sm.Create(CreateWorkspaceRequest{Name: "osc-ws", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// 先通过 Hook 置为 working，再通过 OSC 7501 上报 blocked(permission) + progress + title，验证 OSC 7501 优先于 Hook
	_, _ = sm.ApplyHookEvent(HookEvent{WorkspaceID: s.ID, TerminalID: MainTerminalID, State: AgentStateWorking, Detail: "hook working"})
	b64Title := base64.StdEncoding.EncodeToString([]byte("Approve Bash"))
	cmd := fmt.Sprintf("printf '\\033]7501;state=blocked:kind=permission:app=claude-code:progress=65:title=%s\\007'\n", b64Title)
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: cmd, Submit: true}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 4*time.Second, "OSC 7501 blocked(permission) 生效", func() bool {
		inf := s.Info()
		return inf.AgentState == AgentStateBlocked && inf.StatusKind == "permission" &&
			inf.StatusProgress != nil && *inf.StatusProgress == 65 && inf.StateReason.Source == "osc7501"
	})
	// Claude Code 上报时自称 claude-code，接口里统一叫 claude，和按进程认出来的一样。
	if got := s.Info().Terminals[0].DetectedAgent; got != "claude" {
		t.Fatalf("Agent 的名字应统一成 claude: %q", got)
	}

	// 上报子任务后清理根状态，工作区应由子任务驱动（error > working）
	subCmd := "printf '\\033]7501;state=working:id=sub/read:progress=50\\007\\033]7501;state=error:id=sub/test:app=go\\007\\033]7501;state=clear\\007'\n"
	// 注意 state=clear 会清理 root + subTasks，所以先清 root 再写 subTasks
	_ = subCmd
	subCmd2 := "printf '\\033]7501;state=clear\\007\\033]7501;state=working:id=sub/read:progress=50\\007\\033]7501;state=error:id=sub/test:app=go\\007'\n"
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: subCmd2, Submit: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "OSC 7501 子任务聚合为 error", func() bool {
		inf := s.Info()
		return inf.AgentState == AgentStateError && len(inf.SubTasks) == 2
	})

	// Input(Submit=true) 应对粘性 error / done 清理，以便回到正常执行态
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: "printf '\\033]7501;state=done:app=claude\\007'\n", Submit: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "OSC 7501 切换为 done", func() bool {
		st, _ := s.DetectState()
		return st == AgentStateDone
	})
	if err := sm.Input(s.ID, MainTerminalID, InputRequest{Data: "echo cleared-done", Submit: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "Submit 后清除粘性 done", func() bool {
		root, _ := s.main().PTY.ProgramStatus()
		out, oErr := sm.Output(s.ID, MainTerminalID, OutputOptions{Lines: 20})
		return root == nil && oErr == nil && strings.Contains(out.Text, "cleared-done")
	})
}

func TestRunCommandWaitAndSplit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run-test")
	sm := newWorkspaceTestManager(t, dir)

	evCh, unsub := sm.SubscribeEvents()
	defer unsub()

	s, err := sm.Create(CreateWorkspaceRequest{Name: "run-ws", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	res, err := sm.Run(context.Background(), s.ID, RunOptions{
		ShellCmd: "printf 'RUN_%s\\n' OK && exit 7",
		Split:    "h",
		Wait:     true,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !res.Exited || res.ExitCode != 7 || res.Split != "horizontal" || !strings.Contains(res.Output, "RUN_OK") {
		t.Fatalf("Run 结果异常: %+v", res)
	}

	// 验证 SSE 事件中 terminal.created 携带 split=horizontal
	sawSplitEvent := false
	deadline := time.After(2 * time.Second)
	for !sawSplitEvent {
		select {
		case ev := <-evCh:
			if ev.Type == EventTerminalCreated && ev.TerminalID == res.TerminalID {
				if sp, _ := ev.Data["split"].(string); sp == "horizontal" {
					sawSplitEvent = true
				}
			}
		case <-deadline:
			t.Fatalf("未在 EventTerminalCreated 中观测到 split=horizontal")
		}
	}
}

func TestScreenTextFallsBackToStrippedOutput(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t))
	ws, err := wm.Create(CreateWorkspaceRequest{Agent: "sh", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := wm.Input(ws.ID, "", InputRequest{Data: "printf '\\033[31mscreen-%s\\033[0m\\n' probe", Submit: true}); err != nil {
		t.Fatalf("Input: %v", err)
	}
	waitFor(t, 3*time.Second, "屏幕文字出现 screen-probe", func() bool {
		text, err := wm.ScreenText(ws.ID, "", 50)
		return err == nil && strings.Contains(text, "screen-probe")
	})
	text, _ := wm.ScreenText(ws.ID, "", 50)
	if strings.Contains(text, "\x1b") {
		t.Fatalf("回退路径应去掉 ANSI 序列: %q", text)
	}
	if strings.HasSuffix(text, "\n") {
		t.Fatalf("末尾空行应被裁掉: %q", text)
	}
	if _, err := wm.ScreenText("ws-nope", "", 50); err == nil {
		t.Fatal("未知工作区应返回错误")
	}
}
