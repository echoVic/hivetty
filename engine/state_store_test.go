package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtractAgentSessionIDAndResumeCmd(t *testing.T) {
	sample := strings.Join([]string{
		"some output",
		"Resume this session with: claude --resume old-session-1",
		"later again: claude --resume 9c3a7d1e-4422-4a9b-8e1f-001122334455",
	}, "\n")
	ag, sid := ExtractAgentSessionID(sample)
	if ag != "claude" || sid != "9c3a7d1e-4422-4a9b-8e1f-001122334455" {
		t.Fatalf("ExtractAgentSessionID claude 异常: ag=%q sid=%q", ag, sid)
	}

	ag2, sid2 := ExtractAgentSessionID("codex resume --last\ncodex resume 019a8877-6655-4433-2211-abcdef012345\n")
	if ag2 != "codex" || sid2 != "019a8877-6655-4433-2211-abcdef012345" {
		t.Fatalf("ExtractAgentSessionID codex 异常: ag=%q sid=%q", ag2, sid2)
	}

	ag3, sid3 := ExtractAgentSessionID("opencode -s ses_98765abc")
	if ag3 != "opencode" || sid3 != "ses_98765abc" {
		t.Fatalf("ExtractAgentSessionID opencode 异常: ag=%q sid=%q", ag3, sid3)
	}

	if !SupportsNativeResume("claude") || !SupportsNativeResume("codex") || !SupportsNativeResume("opencode") || SupportsNativeResume("shell") {
		t.Fatal("SupportsNativeResume 判断异常")
	}

	argv, _ := buildResumeInteractiveCommand(Agent{Name: "claude", Bin: "claude"}, "w", "sess-1", "", "/bin/sh")
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--resume") || !strings.Contains(joined, "sess-1") {
		t.Fatalf("claude resume argv 缺少参数: %v", argv)
	}
	argvCodex, _ := buildResumeInteractiveCommand(Agent{Name: "codex", Bin: "codex"}, "w", "thread-2", "", "/bin/sh")
	joinedCodex := strings.Join(argvCodex, " ")
	if !strings.Contains(joinedCodex, "resume") || !strings.Contains(joinedCodex, "thread-2") {
		t.Fatalf("codex resume argv 缺少参数: %v", argvCodex)
	}
}

func TestDaemonStatePersistenceAndNativeResumeRoundTrip(t *testing.T) {
	repo := newGitRepoForSessions(t)
	localDir := filepath.Join(t.TempDir(), "local-proj")
	subDir := filepath.Join(localDir, "packages", "api")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localDir, _ = filepath.EvalSymlinks(localDir)
	subDir, _ = filepath.EvalSymlinks(subDir)

	// 伪造 claude 与 codex CLI：启动时把自身接收到的命令行参数打印到 stdout 并保持等待。
	binDir := t.TempDir()
	fakeClaude := filepath.Join(binDir, "claude")
	fakeCodex := filepath.Join(binDir, "codex")
	writeExecutableScript(t, fakeClaude, "#!/bin/sh\necho \"CLAUDE_ARGS=$*\"\nsleep 30\n")
	writeExecutableScript(t, fakeCodex, "#!/bin/sh\necho \"CODEX_ARGS=$*\"\nsleep 30\n")

	statePath := filepath.Join(t.TempDir(), "daemon-state.json")
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	agents := []Agent{
		{Name: "shell", Bin: "/bin/sh"},
		{Name: "claude", Bin: fakeClaude, KeepShell: true},
		{Name: "codex", Bin: fakeCodex, KeepShell: true},
	}

	wm1 := NewWorkspaceManager(orch, agents)
	wm1.SetShimDir(filepath.Join(t.TempDir(), "shims"))
	wm1.SetStatePath(statePath)

	wLocal, err := wm1.Create(CreateWorkspaceRequest{Name: "api-dev", Agent: "shell", Kind: WorkspaceKindLocal, Dir: localDir})
	if err != nil {
		t.Fatalf("Create local: %v", err)
	}
	auxTerm, err := wm1.AddTerminalInDir(wLocal.ID, "shell", "sub", subDir, []string{"/bin/sh"})
	if err != nil {
		t.Fatalf("AddTerminalInDir: %v", err)
	}

	wClaude, err := wm1.Create(CreateWorkspaceRequest{Name: "claude-wt", Agent: "claude", Kind: WorkspaceKindWorktree, Branch: "feat/c1"})
	if err != nil {
		t.Fatalf("Create claude wt: %v", err)
	}
	if _, err := wm1.SetReview(wClaude.ID, "approve", "good"); err != nil {
		t.Fatal(err)
	}
	if ok, err := wm1.ApplyHookEvent(HookEvent{
		WorkspaceID: wClaude.ID, TerminalID: MainTerminalID, State: AgentStateDone, SessionID: "claude-sess-xyz", Agent: "claude",
	}); err != nil || !ok {
		t.Fatalf("ApplyHookEvent claude session_id 失败: ok=%v err=%v", ok, err)
	}

	wCodex, err := wm1.Create(CreateWorkspaceRequest{Name: "codex-local", Agent: "codex", Kind: WorkspaceKindLocal, Dir: localDir})
	if err != nil {
		t.Fatalf("Create codex local: %v", err)
	}
	if ok, err := wm1.ApplyHookEvent(HookEvent{
		WorkspaceID: wCodex.ID, TerminalID: MainTerminalID, State: AgentStateDone, SessionID: "codex-thread-789", Agent: "codex",
	}); err != nil || !ok {
		t.Fatalf("ApplyHookEvent codex thread_id 失败: ok=%v err=%v", ok, err)
	}

	// 关闭 wm1（保存持久化状态并终止旧 PTY）。
	wm1.CloseAll()

	// 新建 wm2，从相同 statePath 恢复全部工作区、辅助终端与原生 resume 会话。
	wm2 := NewWorkspaceManager(orch, agents)
	wm2.SetShimDir(filepath.Join(t.TempDir(), "shims2"))
	wm2.SetStatePath(statePath)
	t.Cleanup(wm2.CloseAll)

	n, err := wm2.Restore()
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if n != 3 {
		t.Fatalf("期望恢复 3 个工作区，实际 %d", n)
	}

	rwLocal, err := wm2.Get(wLocal.ID)
	if err != nil {
		t.Fatalf("恢复后找不到 local 工作区 %s: %v", wLocal.ID, err)
	}
	infLocal := rwLocal.Info()
	if infLocal.Name != "api-dev" || len(infLocal.Terminals) != 2 || infLocal.Terminals[1].ID != auxTerm.ID || infLocal.Terminals[1].Cwd != subDir {
		t.Fatalf("恢复 local 工作区/辅助终端异常: %+v", infLocal)
	}

	rwClaude, err := wm2.Get(wClaude.ID)
	if err != nil {
		t.Fatalf("恢复后找不到 claude 工作区 %s: %v", wClaude.ID, err)
	}
	infClaude := rwClaude.Info()
	if infClaude.ReviewState != ReviewApproved || !infClaude.Resumed || infClaude.AgentSessionID != "claude-sess-xyz" {
		t.Fatalf("恢复 claude 元数据异常: %+v", infClaude)
	}
	waitFor(t, 4*time.Second, "claude 携带 --resume claude-sess-xyz 启动", func() bool {
		return strings.Contains(string(rwClaude.PTY().Scrollback()), "CLAUDE_ARGS=--resume claude-sess-xyz")
	})

	rwCodex, err := wm2.Get(wCodex.ID)
	if err != nil {
		t.Fatalf("恢复后找不到 codex 工作区 %s: %v", wCodex.ID, err)
	}
	if !rwCodex.Info().Resumed {
		t.Fatalf("codex 应标记 Resumed=true: %+v", rwCodex.Info())
	}
	waitFor(t, 4*time.Second, "codex 携带 resume codex-thread-789 启动", func() bool {
		return strings.Contains(string(rwCodex.PTY().Scrollback()), "CODEX_ARGS=resume codex-thread-789")
	})

	// 测试主动 RestartWithOptions(resume=true) 从当前 session_id 续接
	if _, err := wm2.RestartWithOptions(wClaude.ID, RestartOptions{Resume: true}); err != nil {
		t.Fatalf("RestartWithOptions(resume): %v", err)
	}
	if w := wm2.workspaces[wClaude.ID]; w.Epoch != 2 || !w.Info().Resumed {
		t.Fatalf("RestartWithOptions 后 epoch/resumed 异常: %+v", w.Info())
	}
	waitFor(t, 4*time.Second, "RestartWithOptions(resume) 再次携带 --resume claude-sess-xyz", func() bool {
		return strings.Contains(string(rwClaude.PTY().Scrollback()), "CLAUDE_ARGS=--resume claude-sess-xyz")
	})
}

func writeExecutableScript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}
