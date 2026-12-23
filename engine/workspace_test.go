package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
	"github.com/echoVic/hivetty/engine/vtscreen"
)

// newGitRepoForSessions 在临时目录里建一个带初始提交的 git 仓库，worktree 落在其兄弟目录（同属 t.TempDir）。
func newGitRepoForSessions(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "init", "-b", "main")
	gitCmd(t, repo, "config", "user.email", "t@example.com")
	gitCmd(t, repo, "config", "user.name", "t")
	writeFile(t, filepath.Join(repo, "README.md"), "# t\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "init")
	return repo
}

func newWorkspaceTestManager(t *testing.T, repo string, extra ...Agent) *WorkspaceManager {
	t.Helper()
	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	agents := append([]Agent{
		{Name: "sh", Bin: "sh", Desc: "测试用 sh"},
		{Name: "cat", Bin: "cat", Desc: "回显 stdin"},
	}, extra...)
	wm := NewWorkspaceManager(orch, agents)
	t.Cleanup(wm.CloseAll)
	return wm
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// 本地工作区：直接在目录开终端，绝不对非 git 目录 git init，也不建 worktree。
func TestWorkspaceLocalShellDoesNotTouchDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "notes.txt"), "hello\n") // 非空、非 git
	sm := newWorkspaceTestManager(t, dir)

	s, err := sm.Create(CreateWorkspaceRequest{Name: "local", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create local: %v", err)
	}
	if s.Kind != WorkspaceKindLocal || s.Dir != dir || s.Epoch != 1 {
		t.Fatalf("local 工作区字段异常: %+v", s.Info())
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatal("不应在用户目录里 git init")
	}
	if !s.Alive() {
		t.Fatal("主终端应存活")
	}
	// worktree 工作区在非 git 非空目录应被拒绝
	if _, err := sm.Create(CreateWorkspaceRequest{Name: "wt", Agent: "sh", Kind: WorkspaceKindWorktree}); err == nil {
		t.Fatal("非 git 非空目录创建 worktree 工作区应报错")
	}
	// shell 默认 local
	s2, err := sm.Create(CreateWorkspaceRequest{Agent: "sh"})
	if err != nil || s2.Kind != WorkspaceKindWorktree {
		// agent 名不是 "shell"，默认走 worktree，因目录非 git 应报错
		if err == nil {
			t.Fatalf("sh 默认应走 worktree: %+v", s2.Info())
		}
	}
}

func TestWorkspaceWorktreeTerminalsRestartArchive(t *testing.T) {
	repo := newGitRepoForSessions(t)
	sm := newWorkspaceTestManager(t, repo)

	s, err := sm.Create(CreateWorkspaceRequest{Name: "feat", Agent: "sh", Branch: "feat/x", Kind: WorkspaceKindWorktree})
	if err != nil {
		t.Fatalf("Create worktree: %v", err)
	}
	if s.Kind != WorkspaceKindWorktree || s.Branch != "feat/x" {
		t.Fatalf("worktree 工作区字段异常: %+v", s.Info())
	}
	if _, err := os.Stat(filepath.Join(s.Dir, ".git")); err != nil {
		t.Fatalf("worktree 未创建: %v", err)
	}

	// 多终端
	tm, err := sm.AddTerminal(s.ID, "shell", "辅助", []string{"sh"})
	if err != nil {
		t.Fatalf("AddTerminal: %v", err)
	}
	if got := len(s.Info().Terminals); got != 2 {
		t.Fatalf("终端数应为 2，实际 %d", got)
	}
	if got, err := s.Terminal(tm.ID); err != nil || got != tm {
		t.Fatalf("按 ID 找终端失败: %v", err)
	}
	if got, _ := s.Terminal("agent"); got.ID != MainTerminalID {
		t.Fatalf("agent 别名应指向主终端")
	}
	if err := sm.CloseTerminal(s.ID, MainTerminalID); err == nil {
		t.Fatal("主终端不应可关闭")
	}
	if err := sm.CloseTerminal(s.ID, tm.ID); err != nil {
		t.Fatalf("CloseTerminal: %v", err)
	}
	if got := len(s.Info().Terminals); got != 1 {
		t.Fatalf("关闭后终端数应为 1，实际 %d", got)
	}

	// 重启：epoch+1、gen+1、评审清零、新终端存活
	if _, err := sm.SetReview(s.ID, "approve", "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.Restart(s.ID); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	info := s.Info()
	if info.Epoch != 2 || info.Terminals[0].Gen != 1 || info.ReviewState != ReviewNone || !info.Alive {
		t.Fatalf("Restart 后状态异常: %+v", info)
	}

	// 脏 worktree：归档被拒绝，会话与终端保持原样
	dirty := filepath.Join(s.Dir, "wip.txt")
	writeFile(t, dirty, "wip\n")
	err = sm.Archive(s.ID)
	var de *DirtyWorktreeError
	if !errors.As(err, &de) || len(de.Files) == 0 {
		t.Fatalf("脏 worktree 应返回 DirtyWorktreeError，实际 %v", err)
	}
	if _, err := sm.Get(s.ID); err != nil {
		t.Fatalf("归档被拒后会话应仍在: %v", err)
	}
	if !s.Alive() {
		t.Fatal("归档被拒后终端不应被关闭")
	}

	// 清理脏改动后归档成功，worktree 被删除
	if err := os.Remove(dirty); err != nil {
		t.Fatal(err)
	}
	if err := sm.Archive(s.ID); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if _, err := os.Stat(s.Dir); err == nil {
		t.Fatal("归档后 worktree 目录应已删除")
	}
	if _, err := sm.Get(s.ID); err == nil {
		t.Fatal("归档后会话应已移除")
	}
}

func TestWorkspaceSendBackPastesAndBumpsEpoch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain")
	_ = os.MkdirAll(dir, 0o755)
	sm := newWorkspaceTestManager(t, dir)
	s, err := sm.Create(CreateWorkspaceRequest{Name: "cat", Agent: "cat", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sm.SendBack(s.ID, nil, "", false); err == nil {
		t.Fatal("空批注空备注应报错")
	}
	_, err = sm.SendBack(s.ID, []SendBackComment{
		{File: "src/a.go", Line: 12, Snippet: "x := 1", Body: "这里要处理错误"},
	}, "整体再检查一下", true)
	if err != nil {
		t.Fatalf("SendBack: %v", err)
	}
	waitFor(t, 3*time.Second, "回显批注", func() bool {
		out := string(s.PTY().Scrollback())
		return strings.Contains(out, "src/a.go:12") && strings.Contains(out, "这里要处理错误")
	})
	info := s.Info()
	if info.Epoch != 2 || info.ReviewState != ReviewRejected || info.ReviewNote != "整体再检查一下" {
		t.Fatalf("SendBack 后状态异常: %+v", info)
	}
	text := FormatSendBack([]SendBackComment{{File: "a.go", Line: 3, Side: "old", Body: "b"}}, "")
	if !strings.Contains(text, "- a.go:3（旧版本）") {
		t.Fatalf("格式化缺少旧版本标记: %q", text)
	}
}

func TestWorkspaceStateDetection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain")
	_ = os.MkdirAll(dir, 0o755)
	blocked := Agent{Name: "blk", Bin: "sh", Interactive: []string{"-c", "echo 'Do you want to proceed? (y/n)'; sleep 30"}}
	quiet := Agent{Name: "quiet", Bin: "sh", Interactive: []string{"-c", "echo hello; sleep 30"}}
	gone := Agent{Name: "gone", Bin: "sh", Interactive: []string{"-c", "exit 3"}}
	sm := newWorkspaceTestManager(t, dir, blocked, quiet, gone)

	sb, err := sm.Create(CreateWorkspaceRequest{Agent: "blk", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "blocked 启发式", func() bool {
		st, _ := sb.DetectState()
		return st == AgentStateBlocked
	})
	if _, r := sb.DetectState(); r.Source != "heuristic" || r.Rule == "" {
		t.Fatalf("blocked 应带启发式规则: %+v", r)
	}

	sq, err := sm.Create(CreateWorkspaceRequest{Agent: "quiet", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "working", func() bool {
		st, _ := sq.DetectState()
		return st == AgentStateWorking
	})
	waitFor(t, 8*time.Second, "idle", func() bool {
		st, _ := sq.DetectState()
		return st == AgentStateIdle
	})

	// hook：epoch 正确才生效；过期丢弃；blocked hook 优先于启发式
	if ok, _ := sm.Hook(sq.ID, 99, AgentStateBlocked, "过期"); ok {
		t.Fatal("过期 epoch 的 hook 应被丢弃")
	}
	if ok, err := sm.Hook(sq.ID, 1, AgentStateBlocked, "需要写权限"); err != nil || !ok {
		t.Fatalf("有效 hook 应被采纳: ok=%v err=%v", ok, err)
	}
	if st, r := sq.DetectState(); st != AgentStateBlocked || r.Source != "hook" || r.Detail != "需要写权限" {
		t.Fatalf("hook 状态异常: %s %+v", st, r)
	}
	if _, err := sm.Hook(sq.ID, 1, "merge", ""); err == nil {
		t.Fatal("hook 不能上报非状态动作")
	}

	sg, err := sm.Create(CreateWorkspaceRequest{Agent: "gone", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "exited", func() bool {
		st, _ := sg.DetectState()
		return st == AgentStateExited
	})
	if _, r := sg.DetectState(); r.Source != "process" || !strings.Contains(r.Detail, "code=3") {
		t.Fatalf("exited 依据异常: %+v", r)
	}
}

func TestWorkspaceListOrderAndMergeGate(t *testing.T) {
	repo := newGitRepoForSessions(t)
	sm := newWorkspaceTestManager(t, repo)

	local, err := sm.Create(CreateWorkspaceRequest{Name: "L", Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := sm.Create(CreateWorkspaceRequest{Name: "W", Agent: "sh", Kind: WorkspaceKindWorktree})
	if err != nil {
		t.Fatal(err)
	}
	list := sm.List()
	if len(list) != 2 || list[0].ID != local.ID || list[1].ID != wt.ID {
		t.Fatalf("List 应按创建顺序稳定排序: %v", list)
	}

	if _, err := sm.Merge(local.ID); err == nil {
		t.Fatal("本地会话不应可合并")
	}
	writeFile(t, filepath.Join(wt.Dir, "feature.txt"), "feature\n")
	if _, err := sm.Merge(wt.ID); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("未评审通过应拒绝合并，实际 %v", err)
	}
	res, err := sm.Diff(wt.ID)
	if err != nil || !strings.Contains(res.Text, "+feature") || res.TaskID != wt.ID {
		t.Fatalf("Diff 异常: err=%v taskID=%q text=%q", err, res.TaskID, res.Text)
	}
	if _, err := sm.SetReview(wt.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.Merge(wt.ID); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "feature.txt")); err != nil {
		t.Fatalf("main 上应存在 feature.txt: %v", err)
	}
	if got := wt.Info().ReviewState; got != ReviewMerged {
		t.Fatalf("合并后评审状态应为 merged，实际 %s", got)
	}
	if _, err := sm.Merge(wt.ID); err == nil {
		t.Fatal("重复合并应报错")
	}
}

func TestDefaultAgentsIncludeShell(t *testing.T) {
	var found bool
	for _, a := range DefaultAgents(t.TempDir()) {
		if a.Name == "shell" {
			found = true
			if !a.Available() {
				t.Fatal("shell 应可用")
			}
		}
	}
	if !found {
		t.Fatal("DefaultAgents 应包含 shell")
	}
	if got := ShellInteractiveArgs("/bin/zsh"); len(got) != 1 || got[0] != "-l" {
		t.Fatalf("zsh 应以登录 shell 启动: %v", got)
	}
	if ShellInteractiveArgs("/bin/sh") != nil {
		t.Fatal("sh 不加参数")
	}
}

func TestWorkspaceAgentKeepShellFallback(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", "/bin/sh")
	ks := Agent{
		Name:        "mock-claude",
		Bin:         "/bin/sh",
		Interactive: []string{"-c", "echo agent-done; kill -INT $$"},
		KeepShell:   true,
	}
	sm := newWorkspaceTestManager(t, dir, ks)
	s, err := sm.Create(CreateWorkspaceRequest{Name: "ks", Agent: "mock-claude", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create KeepShell: %v", err)
	}
	waitFor(t, 5*time.Second, "回落到交互式 Shell 提示", func() bool {
		return strings.Contains(string(s.PTY().Scrollback()), "已回到交互式 Shell")
	})
	if !s.Alive() {
		t.Fatalf("agent SIGINT 退出后回落 Shell 应保持存活，scrollback=%q", string(s.PTY().Scrollback()))
	}
	if _, err := s.PTY().Write([]byte("echo still-alive\n")); err != nil {
		t.Fatalf("Write to fallback shell: %v", err)
	}
	waitFor(t, 3*time.Second, "回落 Shell 响应命令", func() bool {
		return strings.Contains(string(s.PTY().Scrollback()), "still-alive")
	})
	_, _ = s.PTY().Write([]byte("exit\n"))
	waitFor(t, 3*time.Second, "Shell 退出后标记 exited", func() bool {
		st, _ := s.DetectState()
		return !s.Alive() && st == AgentStateExited
	})
}

func TestWorkspaceMetadataNotifyRenameStatus(t *testing.T) {
	repoA := newGitRepoForSessions(t)
	repoB := filepath.Join(t.TempDir(), "other-proj")
	if err := os.MkdirAll(repoB, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repoB, "init", "-b", "dev")
	gitCmd(t, repoB, "config", "user.email", "t@example.com")
	gitCmd(t, repoB, "config", "user.name", "t")
	writeFile(t, filepath.Join(repoB, "f.txt"), "hi\n")
	gitCmd(t, repoB, "add", ".")
	gitCmd(t, repoB, "commit", "-m", "init")

	sm := newWorkspaceTestManager(t, repoA, Agent{Name: "shell", Bin: "sh", Desc: "sh"})
	// 不传 Name 的 shell 默认随初始目录命名为 "repo"，且指定 Dir 可打开任意项目
	s, err := sm.Create(CreateWorkspaceRequest{Agent: "shell", Kind: WorkspaceKindLocal, Dir: repoA})
	if err != nil {
		t.Fatalf("Create local shell: %v", err)
	}
	info := s.Info()
	if info.Name != "repo" || info.Cwd != repoA || info.Branch != "main" {
		t.Fatalf("初始元数据异常: %+v", info)
	}

	// 通过 OSC 7 切目录到 repoB：Name、Cwd 与 Branch 自动更新
	_, _ = s.PTY().Write([]byte("printf '\\033]7;file://localhost" + repoB + "\\007'\n"))
	waitFor(t, 3*time.Second, "OSC 7 更新 CWD/Branch", func() bool {
		inf := s.Info()
		return inf.Cwd == repoB && inf.Branch == "dev" && inf.Name == "other-proj" && !inf.Dirty
	})

	// 写入未跟踪文件，验证 Dirty 标记与 DirEntries 多终端去重聚合
	writeFile(t, filepath.Join(repoB, "dirty.txt"), "wip\n")
	if _, err := sm.AddTerminal(s.ID, "shell", "aux", []string{"sh"}); err != nil {
		t.Fatalf("AddTerminal: %v", err)
	}
	// aux 默认继承 repoB；把它切到 repoA（并再发应用标题）
	terms := s.Terminals()
	_, _ = terms[1].PTY.Write([]byte("printf '\\033]7;file://localhost" + repoA + "\\007'\n"))
	waitFor(t, 3*time.Second, "多窗格 DirEntries 聚合并标记 dirty", func() bool {
		s.mu.Lock()
		s.dirBranchCache = nil
		s.mu.Unlock()
		inf := s.Info()
		return len(inf.DirEntries) == 2 && inf.Dirty
	})

	// 验证 meaningfulTermTitle 过滤 user@host:path，采纳应用标题
	if got := meaningfulTermTitle("dev@MacBook:~/Documents/GitHub/hivetty"); got != "" {
		t.Fatalf("user@host:path 应过滤: %q", got)
	}
	if got := meaningfulTermTitle("agy --conversation=abc"); got != "agy --conversation=abc" {
		t.Fatalf("应用标题应保留: %q", got)
	}

	// Rename 后锁定名称，再设自定义状态与通知
	if _, err := sm.Rename(s.ID, "后端联调"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, err := sm.SetStatus(s.ID, "API running"); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if _, err := sm.Notify(s.ID, "Claude", "等待权限确认"); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	info = s.Info()
	if info.Name != "后端联调" || info.StatusText != "API running" || info.UnreadCount != 1 || info.LastNotify == nil || info.LastNotify.Body != "等待权限确认" {
		t.Fatalf("重命名/状态/通知元数据异常: %+v", info)
	}
	if _, err := sm.ClearUnread(s.ID); err != nil {
		t.Fatalf("ClearUnread: %v", err)
	}
	if got := s.Info().UnreadCount; got != 0 {
		t.Fatalf("ClearUnread 后 unread 应为 0，实际 %d", got)
	}
}

func TestParseLsofListeningPortsAndDescendants(t *testing.T) {
	children := map[int][]int{
		100: {101, 102},
		102: {103},
		200: {201},
	}
	desc := collectDescendantPIDs([]int{100}, children)
	if len(desc) != 4 || desc[0] != 100 || desc[1] != 101 || desc[2] != 102 || desc[3] != 103 {
		t.Fatalf("collectDescendantPIDs 结果异常: %v", desc)
	}

	raw := strings.Join([]string{
		"p101",
		"f5",
		"n127.0.0.1:3000",
		"n*:5173",
		"p103",
		"f8",
		"n[::1]:3000",
		"n[::]:8080",
	}, "\n")
	ports := parseLsofListeningPorts(raw)
	if len(ports) != 3 || ports[0] != 3000 || ports[1] != 5173 || ports[2] != 8080 {
		t.Fatalf("parseLsofListeningPorts 结果异常: %v", ports)
	}
}

func TestAddTerminalInDir(t *testing.T) {
	baseDir := t.TempDir()
	subDir := filepath.Join(baseDir, "sub-repo")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subDir, _ = filepath.EvalSymlinks(subDir)

	orch, err := New(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	sm := NewWorkspaceManager(orch, []Agent{{
		Name: "shell", Bin: "/bin/sh",
	}})
	t.Cleanup(sm.CloseAll)

	s, err := sm.Create(CreateWorkspaceRequest{Name: "ws", Agent: "shell", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	tm, err := sm.AddTerminalInDir(s.ID, "shell", "sub", subDir, []string{"/bin/sh"})
	if err != nil {
		t.Fatalf("AddTerminalInDir: %v", err)
	}
	_, _ = tm.PTY.Write([]byte("pwd && printf '\\033]7;file://localhost'\"$PWD\"'\\007'\n"))
	waitFor(t, 3*time.Second, "新终端 Cwd 落在指定子目录", func() bool {
		for _, ti := range s.Info().Terminals {
			if ti.ID == tm.ID && ti.Cwd == subDir {
				return true
			}
		}
		return false
	})
}

func TestWorkspaceEnvInjectionAndHookEvents(t *testing.T) {
	baseDir := t.TempDir()
	orch, err := New(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	sm := NewWorkspaceManager(orch, []Agent{{
		Name: "shell", Bin: "/bin/sh",
	}})
	shimDir := filepath.Join(t.TempDir(), "shims")
	sm.SetShimDir(shimDir)
	sm.SetDaemonAddr("127.0.0.1:19999")
	t.Cleanup(sm.CloseAll)

	s, err := sm.Create(CreateWorkspaceRequest{Name: "env-test", Agent: "shell", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	_, _ = s.PTY().Write([]byte("echo ENV=$HIVETTY_ADDR,$HIVETTY_WORKSPACE_ID,$HIVETTY_TERMINAL_ID,$TERM_PROGRAM,$(command -v claude)\n"))
	wantEnv := "ENV=127.0.0.1:19999," + s.ID + ",agent,hivetty," + filepath.Join(shimDir, "claude")
	waitFor(t, 3*time.Second, "主终端注入 HIVETTY_* 环境变量与前置 shim", func() bool {
		return strings.Contains(string(s.PTY().Scrollback()), wantEnv)
	})

	// Hook 事件驱动状态与通知控制
	if ok, err := sm.ApplyHookEvent(HookEvent{
		WorkspaceID: s.ID, State: AgentStateWorking, Detail: "Running Bash", Agent: "claude",
	}); err != nil || !ok {
		t.Fatalf("ApplyHookEvent working 失败: ok=%v err=%v", ok, err)
	}
	inf := s.Info()
	if inf.AgentState != AgentStateWorking || inf.DetectedAgent != "claude" || inf.StateReason.Source != "hook" || inf.StateReason.Detail != "Running Bash" {
		t.Fatalf("working hook 状态异常: %+v", inf)
	}

	if ok, err := sm.ApplyHookEvent(HookEvent{
		WorkspaceID: s.ID, State: AgentStateIdle, Detail: "Task completed", Agent: "claude",
		Notify: true, Title: "Claude", Body: "Done fixing test",
	}); err != nil || !ok {
		t.Fatalf("ApplyHookEvent stop 失败: ok=%v err=%v", ok, err)
	}
	inf = s.Info()
	if inf.AgentState != AgentStateIdle || inf.UnreadCount != 1 || inf.LastNotify == nil || inf.LastNotify.Body != "Done fixing test" {
		t.Fatalf("stop hook 状态/通知异常: %+v", inf)
	}

	// 新一轮 UserPromptSubmit 应清除未读计数和旧通知并转为 working
	if ok, err := sm.ApplyHookEvent(HookEvent{
		WorkspaceID: s.ID, State: AgentStateWorking, Detail: "思考中", Agent: "claude",
		ClearRead: true, ClearNotify: true,
	}); err != nil || !ok {
		t.Fatalf("ApplyHookEvent ClearRead/ClearNotify 失败: ok=%v err=%v", ok, err)
	}
	inf = s.Info()
	if inf.UnreadCount != 0 || inf.LastNotify != nil || inf.AgentState != AgentStateWorking {
		t.Fatalf("ClearRead/ClearNotify 后状态异常: %+v", inf)
	}
}

func TestMultiRepoWorktreeDiffStatMergeAndArchive(t *testing.T) {
	// 启动目录是非 Git 普通目录，验证不依赖全局单 -repo 也能操作多个独立 Git 仓库
	startDir := filepath.Join(t.TempDir(), "plain-home")
	if err := os.MkdirAll(startDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(startDir, "hello.txt"), "non-git\n")

	repoMain := newGitRepoForSessions(t)
	repoMaster := filepath.Join(t.TempDir(), "repo-master")
	if err := os.MkdirAll(repoMaster, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repoMaster, "init", "-b", "master")
	gitCmd(t, repoMaster, "config", "user.email", "t@example.com")
	gitCmd(t, repoMaster, "config", "user.name", "t")
	writeFile(t, filepath.Join(repoMaster, "README.md"), "# master\n")
	gitCmd(t, repoMaster, "add", ".")
	gitCmd(t, repoMaster, "commit", "-m", "init master")

	sm := newWorkspaceTestManager(t, startDir)

	w1, err := sm.Create(CreateWorkspaceRequest{
		Name: "proj-main", Agent: "sh", Kind: WorkspaceKindWorktree, Dir: repoMain, Branch: "feat/m1",
	})
	if err != nil {
		t.Fatalf("Create worktree in repoMain: %v", err)
	}
	w2, err := sm.Create(CreateWorkspaceRequest{
		Name: "proj-master", Agent: "sh", Kind: WorkspaceKindWorktree, Dir: repoMaster, Branch: "feat/m2",
	})
	if err != nil {
		t.Fatalf("Create worktree in repoMaster: %v", err)
	}

	resolvedMain, _ := filepath.EvalSymlinks(repoMain)
	if (w1.RepoRoot != repoMain && w1.RepoRoot != resolvedMain) || w1.BaseBranch != "main" {
		t.Fatalf("w1 仓库元数据异常: root=%q base=%q", w1.RepoRoot, w1.BaseBranch)
	}
	resolvedMaster, _ := filepath.EvalSymlinks(repoMaster)
	if (w2.RepoRoot != repoMaster && w2.RepoRoot != resolvedMaster) || w2.BaseBranch != "master" {
		t.Fatalf("w2 仓库元数据异常: root=%q base=%q", w2.RepoRoot, w2.BaseBranch)
	}

	// 各自工作区产生改动后，异步 Info() 应统计 DiffAdd/DiffFiles
	writeFile(t, filepath.Join(w1.Dir, "a.txt"), "alpha\nbeta\n")
	writeFile(t, filepath.Join(w2.Dir, "b.txt"), "gamma\n")
	waitFor(t, 5*time.Second, "异步 DiffStat 刷新", func() bool {
		i1, i2 := w1.Info(), w2.Info()
		return i1.DiffFiles == 1 && i1.DiffAdd == 2 && i2.DiffFiles == 1 && i2.DiffAdd == 1
	})

	// w2 评审通过并合并回 master
	if _, err := sm.SetReview(w2.ID, "approve", "lgtm"); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.Merge(w2.ID); err != nil {
		t.Fatalf("Merge w2 to master: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoMaster, "b.txt")); err != nil {
		t.Fatalf("repoMaster master 分支应包含 b.txt: %v", err)
	}
	if got := w2.Info().ReviewState; got != ReviewMerged {
		t.Fatalf("合并后 ReviewState 应为 merged，实际 %q", got)
	}
	if err := sm.Archive(w2.ID); err != nil {
		t.Fatalf("Archive w2: %v", err)
	}
	if _, err := os.Stat(w2.Dir); err == nil {
		t.Fatalf("Archive 后应清理 w2 worktree 目录: %s", w2.Dir)
	}

	// 清理 w1 改动并归档
	_ = os.Remove(filepath.Join(w1.Dir, "a.txt"))
	if err := sm.Archive(w1.ID); err != nil {
		t.Fatalf("Archive w1: %v", err)
	}
}

func TestPermissionLifecycleAndStaleKeys(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t))
	ws, err := wm.Create(CreateWorkspaceRequest{Agent: "cat", Kind: WorkspaceKindLocal, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if msg, perm := ws.AgentReply(); msg != "" || perm != nil {
		t.Fatalf("初始不应有回复或权限请求: %q %+v", msg, perm)
	}

	apply := func(ev HookEvent) {
		t.Helper()
		ev.WorkspaceID = ws.ID
		if _, err := wm.ApplyHookEvent(ev); err != nil {
			t.Fatalf("ApplyHookEvent: %v", err)
		}
	}

	apply(HookEvent{State: AgentStateDone, FullMessage: "第一轮做完了"})
	if msg, _ := ws.AgentReply(); msg != "第一轮做完了" {
		t.Fatalf("应保存回复全文，实际 %q", msg)
	}

	apply(HookEvent{State: AgentStateBlocked, PermissionTool: "Bash", PermissionInput: "ls"})
	_, perm := ws.AgentReply()
	if perm == nil || perm.Seq != 1 || perm.Tool != "Bash" || perm.Input != "ls" {
		t.Fatalf("应记录第 1 次权限请求: %+v", perm)
	}

	// 同一次请求随后到达的「等待输入」通知不带工具名，不应清掉也不应递增序号。
	apply(HookEvent{State: AgentStateBlocked})
	if _, again := ws.AgentReply(); again == nil || again.Seq != 1 {
		t.Fatalf("不带工具名的 blocked 不应改变权限请求: %+v", again)
	}

	if err := wm.SendPermissionKeys(ws.ID, 99, []byte("STALEKEY\n")); !errors.Is(err, ErrPermissionStale) {
		t.Fatalf("序号不匹配应返回 ErrPermissionStale，实际 %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if text, _ := wm.ScreenText(ws.ID, "", 50); strings.Contains(text, "STALEKEY") {
		t.Fatalf("序号不匹配时终端不应收到任何字节: %q", text)
	}

	if err := wm.SendPermissionKeys(ws.ID, 1, []byte("OKKEY\n")); err != nil {
		t.Fatalf("序号匹配应发送成功: %v", err)
	}
	waitFor(t, 3*time.Second, "终端收到 OKKEY", func() bool {
		text, _ := wm.ScreenText(ws.ID, "", 50)
		return strings.Contains(text, "OKKEY")
	})
	if err := wm.SendPermissionKeys(ws.ID, 1, []byte("TWICE\n")); !errors.Is(err, ErrPermissionStale) {
		t.Fatalf("同一次请求只能应答一次，实际 %v", err)
	}

	apply(HookEvent{State: AgentStateBlocked, PermissionTool: "Edit", PermissionInput: "/tmp/a.go"})
	if _, p2 := ws.AgentReply(); p2 == nil || p2.Seq != 2 {
		t.Fatalf("新的权限请求序号应为 2: %+v", p2)
	}
	apply(HookEvent{State: AgentStateWorking})
	if _, p3 := ws.AgentReply(); p3 != nil {
		t.Fatalf("离开 blocked 后应清空权限请求: %+v", p3)
	}
	if err := wm.SendPermissionKeys(ws.ID, 2, []byte("LATE\n")); !errors.Is(err, ErrPermissionStale) {
		t.Fatalf("已清空的请求不能再应答，实际 %v", err)
	}
}

// readyCatAgent 先输出一行（让终端判定为就绪），再回显 stdin。
// cat 在行缓冲下：输入的字符先被终端回显一次，按回车后 cat 再原样输出一次。
var readyCatAgent = Agent{Name: "readycat", Bin: "sh", Interactive: []string{"-c", "echo agent-ready; exec cat"}, Desc: "先输出一行再回显 stdin"}

func TestCreateSubmitPromptPressesEnter(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t), readyCatAgent)
	count := func(wid, s string) int {
		text, _ := wm.ScreenText(wid, "", 100)
		return strings.Count(text, s)
	}

	pending, err := wm.Create(CreateWorkspaceRequest{Agent: "readycat", Kind: WorkspaceKindLocal, Dir: t.TempDir(), Prompt: "only-prefilled"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	submitted, err := wm.Create(CreateWorkspaceRequest{Agent: "readycat", Kind: WorkspaceKindLocal, Dir: t.TempDir(), Prompt: "auto-submitted", SubmitPrompt: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	waitFor(t, 10*time.Second, "提交后的任务被回显第二遍", func() bool { return count(submitted.ID, "auto-submitted") >= 2 })
	waitFor(t, 10*time.Second, "预填的任务出现在终端", func() bool { return count(pending.ID, "only-prefilled") >= 1 })
	time.Sleep(300 * time.Millisecond)
	if n := count(pending.ID, "only-prefilled"); n != 1 {
		t.Fatalf("默认只预填不提交，任务描述应只出现 1 次，实际 %d 次", n)
	}
}

func TestStartupDialogVisibleOnlyLooksAtCurrentScreen(t *testing.T) {
	dialog := "Quick safety check\n ❯ No, exit\n   Yes, I trust this folder\n\n Enter to confirm · Esc to cancel"
	if !startupDialogVisible(dialog, 30) {
		t.Fatal("当前屏幕上有信任目录对话框时应判定为可见")
	}
	if startupDialogVisible("❯ Try \"write a test\"\n  ? for shortcuts", 30) {
		t.Fatal("普通输入界面不应被判定为对话框")
	}
	// 对话框已经滚出当前屏幕（留在回滚区里）时不算可见。
	scrolled := dialog + strings.Repeat("\nline", 40)
	if startupDialogVisible(scrolled, 30) {
		t.Fatal("只留在回滚区里的对话框不应判定为可见")
	}
}

// 新目录里 Claude Code 会先问「是否信任此目录」，默认选中「No, exit」。
// 此时投递任务描述会被对话框吃掉，自动提交的回车还会直接选中「退出」。
// 必须等用户回答完对话框，再投递并提交。
func TestCreateHoldsPromptWhileStartupDialogIsShown(t *testing.T) {
	if err := vtscreen.Register(); err != nil {
		t.Skipf("libghostty-vt 不可用，无法读取当前屏幕: %v", err)
	}
	defer pty.SetScreenFactory(nil)

	dialogAgent := Agent{Name: "trustdialog", Bin: "sh", Desc: "模拟启动时的信任目录对话框", Interactive: []string{"-c",
		`printf 'Quick safety check\n > No, exit\n   Yes, I trust this folder\n'; read answer; printf '\033[2J\033[H'; echo dialog-answered; exec cat`}}
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t), dialogAgent)
	ws, err := wm.Create(CreateWorkspaceRequest{Agent: "trustdialog", Kind: WorkspaceKindLocal, Dir: t.TempDir(), Prompt: "held-task", SubmitPrompt: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	screen := func() string {
		text, _ := wm.ScreenText(ws.ID, "", 100)
		return text
	}

	// 终端静默 1.5 秒后本该投递；对话框还在，所以不能投递。
	time.Sleep(4 * time.Second)
	if text := screen(); strings.Contains(text, "held-task") || strings.Contains(text, "dialog-answered") {
		t.Fatalf("对话框还在时不应投递任务描述，屏幕: %q", text)
	}

	// 用户回答对话框（在 Mac 上或手机上按键）。
	if err := wm.Input(ws.ID, "", InputRequest{Data: "\r"}); err == nil {
		t.Fatal("对话框还在时，没说明要回答它就不该发送")
	}
	if err := wm.Input(ws.ID, "", InputRequest{Data: "\r", Force: true}); err != nil {
		t.Fatalf("Input: %v", err)
	}
	waitFor(t, 15*time.Second, "对话框关闭后任务描述被投递并提交", func() bool {
		return strings.Count(screen(), "held-task") >= 2
	})
	if !strings.Contains(screen(), "dialog-answered") {
		t.Fatalf("对话框应只收到用户的那一次回车，屏幕: %q", screen())
	}
}

// Worktree 有未提交改动时归档会被拒；「仅关闭」是不丢东西的出口：
// 工作区消失、终端结束，目录、分支和没提交的文件原样留着。
func TestCloseKeepingWorktreeLeavesDirtyFilesOnDisk(t *testing.T) {
	repo := newGitRepoForSessions(t)
	sm := newWorkspaceTestManager(t, repo)
	s, err := sm.Create(CreateWorkspaceRequest{Name: "feat", Agent: "sh", Branch: "feat/keep", Kind: WorkspaceKindWorktree})
	if err != nil {
		t.Fatalf("Create worktree: %v", err)
	}
	dirty := filepath.Join(s.Dir, "draft_folder", "draft.xml")
	if err := os.MkdirAll(filepath.Dir(dirty), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dirty, "<draft/>\n")

	var de *DirtyWorktreeError
	if err := sm.Archive(s.ID); !errors.As(err, &de) {
		t.Fatalf("脏 worktree 归档应被拒，实际 %v", err)
	}
	pty := s.PTY()
	if err := sm.CloseKeepingWorktree(s.ID); err != nil {
		t.Fatalf("CloseKeepingWorktree: %v", err)
	}
	if _, err := sm.Get(s.ID); err == nil {
		t.Fatal("关闭后工作区应已从列表移除")
	}
	select {
	case <-pty.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("关闭后终端里的进程应已结束")
	}
	if b, err := os.ReadFile(dirty); err != nil || string(b) != "<draft/>\n" {
		t.Fatalf("没提交的文件应原样留着: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, ".git")); err != nil {
		t.Fatalf("worktree 目录应保留: %v", err)
	}
	if !sm.Orchestrator().HasBranch("feat/keep") {
		t.Fatal("分支应保留")
	}
}
