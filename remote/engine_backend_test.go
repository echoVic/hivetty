package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
)

func newEngineBackendForTest(t *testing.T) (*EngineBackend, *engine.WorkspaceManager, string) {
	t.Helper()
	dir := t.TempDir()
	orch, err := engine.New(dir)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{
		{Name: "cat", Bin: "cat", Desc: "回显 stdin"},
		{Name: "sh", Bin: "sh", Desc: "测试用 sh"},
		// 先输出一行让终端判定为就绪，再回显 stdin：新建任务时 daemon 等终端就绪后才投递任务描述。
		{Name: "readycat", Bin: "sh", Interactive: []string{"-c", "echo agent-ready; exec cat"}, Desc: "先输出一行再回显 stdin"},
	})
	t.Cleanup(wm.CloseAll)
	return NewEngineBackend(wm), wm, dir
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	eventuallyWithin(t, 3*time.Second, what, cond)
}

func eventuallyWithin(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func newCatWorkspace(t *testing.T, wm *engine.WorkspaceManager, dir string) string {
	t.Helper()
	ws, err := wm.Create(engine.CreateWorkspaceRequest{Agent: "cat", Kind: engine.WorkspaceKindLocal, Dir: dir})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return ws.ID
}

func TestEngineBackendSendTextShowsUpInDetail(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)

	if list := b.List(); len(list) != 1 || list[0].WID != wid || list[0].Agent != "cat" || !list[0].Alive {
		t.Fatalf("List 应返回这个工作区: %+v", list)
	}
	if err := b.SendText(wid, "hello-remote"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	eventually(t, "屏幕文字出现 hello-remote", func() bool {
		d, err := b.Detail(wid)
		return err == nil && strings.Contains(d.ScreenText, "hello-remote")
	})
	if err := b.SendKey(wid, "enter", 0); err != nil {
		t.Fatalf("普通按键应可发送: %v", err)
	}

	if _, err := b.Detail("ws-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知工作区应返回 ErrNotFound，实际 %v", err)
	}
	if err := b.SendText("ws-nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知工作区应返回 ErrNotFound，实际 %v", err)
	}
}

func TestEngineBackendPermissionDecisionIsGuarded(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)
	block := func() {
		t.Helper()
		if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: wid, State: engine.AgentStateBlocked, PermissionTool: "Bash", PermissionInput: "ls -la"}); err != nil {
			t.Fatalf("ApplyHookEvent: %v", err)
		}
	}
	block()

	d, err := b.Detail(wid)
	if err != nil || d.Permission == nil || d.Permission.Tool != "Bash" || d.Permission.Input != "ls -la" {
		t.Fatalf("详情应带权限请求: %+v err=%v", d.Permission, err)
	}
	if d.Permission.CanDecide {
		t.Fatal("按键表里没有的 agent 不应显示允许/拒绝")
	}
	if err := b.SendKey(wid, "allow", d.Permission.Seq); !errors.Is(err, ErrBadParams) {
		t.Fatalf("按键表里没有的 agent 应拒绝 allow，实际 %v", err)
	}

	permissionKeys["cat"] = permissionKeySet{allow: []byte("ALLOWED\n"), deny: []byte("DENIED\n")}
	t.Cleanup(func() { delete(permissionKeys, "cat") })

	d, _ = b.Detail(wid)
	if !d.Permission.CanDecide {
		t.Fatal("按键表里有的 agent 应显示允许/拒绝")
	}
	if err := b.SendKey(wid, "allow", d.Permission.Seq+1); !errors.Is(err, ErrStale) {
		t.Fatalf("序号不匹配应返回 ErrStale，实际 %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if cur, _ := b.Detail(wid); strings.Contains(cur.ScreenText, "ALLOWED") {
		t.Fatalf("序号不匹配时终端不应收到按键: %q", cur.ScreenText)
	}
	if err := b.SendKey(wid, "allow", d.Permission.Seq); err != nil {
		t.Fatalf("序号匹配应发送成功: %v", err)
	}
	eventually(t, "终端收到 ALLOWED", func() bool {
		cur, _ := b.Detail(wid)
		return strings.Contains(cur.ScreenText, "ALLOWED")
	})

	block()
	d, _ = b.Detail(wid)
	if err := b.SendKey(wid, "deny", d.Permission.Seq); err != nil {
		t.Fatalf("deny 应发送成功: %v", err)
	}
	eventually(t, "终端收到 DENIED", func() bool {
		cur, _ := b.Detail(wid)
		return strings.Contains(cur.ScreenText, "DENIED")
	})
}

func TestEngineBackendReviewRejectedSendsNoteToAgent(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)

	if err := b.Review(wid, "approved", ""); err != nil {
		t.Fatalf("approved: %v", err)
	}
	if d, _ := b.Detail(wid); d.ReviewState != engine.ReviewApproved {
		t.Fatalf("评审状态应为 approved，实际 %q", d.ReviewState)
	}
	if err := b.Review(wid, "rejected", "请把变量名改成-xyz"); err != nil {
		t.Fatalf("rejected: %v", err)
	}
	eventually(t, "打回意见出现在终端", func() bool {
		d, _ := b.Detail(wid)
		return d.ReviewState == engine.ReviewRejected && strings.Contains(d.ScreenText, "请把变量名改成-xyz")
	})
}

func TestEngineBackendCreateOnlyAcceptsKnownRepoAndAgent(t *testing.T) {
	b, _, _ := newEngineBackendForTest(t)
	opts := b.Options()
	if len(opts.Repos) != 1 || opts.Repos[0].ID == "" || opts.Repos[0].Git {
		t.Fatalf("应列出默认目录（非 git）: %+v", opts.Repos)
	}
	names := map[string]bool{}
	for _, a := range opts.Agents {
		names[a.Name] = true
	}
	if !names["cat"] || !names["sh"] || !names["readycat"] {
		t.Fatalf("应列出可用 agent: %+v", opts.Agents)
	}

	if _, err := b.Create(CreateRequest{RepoID: "/etc", Agent: "cat", Prompt: "x"}); !errors.Is(err, ErrBadParams) {
		t.Fatalf("不能把路径当 repo_id 传进来，实际 %v", err)
	}
	if _, err := b.Create(CreateRequest{RepoID: opts.Repos[0].ID, Agent: "rm", Prompt: "x"}); !errors.Is(err, ErrBadParams) {
		t.Fatalf("未知 agent 应被拒绝，实际 %v", err)
	}
	sum, err := b.Create(CreateRequest{RepoID: opts.Repos[0].ID, Agent: "readycat", Worktree: true, Prompt: "task-from-phone"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if sum.WID == "" || sum.Name != "task-from-phone" {
		t.Fatalf("工作区名应取任务描述第一行: %+v", sum)
	}
	// 出现两次 = 终端回显一次 + 回车后 cat 输出一次，说明任务描述不只是预填，而是已经提交。
	eventuallyWithin(t, 10*time.Second, "任务描述被提交给 agent", func() bool {
		d, err := b.Detail(sum.WID)
		return err == nil && strings.Count(d.ScreenText, "task-from-phone") >= 2
	})
}

func TestEngineBackendSubscribeTranslatesEvents(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	events, unsub := b.Subscribe()
	defer unsub()

	wid := newCatWorkspace(t, wm, dir)
	seen := map[string]bool{}
	wait := func(want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for !seen[want] {
			select {
			case ev := <-events:
				seen[ev.Type] = true
				if ev.Type != "workspace.removed" {
					if s, ok := ev.Data.(WorkspaceSummary); !ok || s.WID != wid {
						t.Fatalf("%s 应携带完整摘要: %#v", ev.Type, ev.Data)
					}
				}
			case <-deadline:
				t.Fatalf("没有等到 %s，已收到 %v", want, seen)
			}
		}
	}
	wait("workspace.added")
	if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: wid, State: engine.AgentStateWorking}); err != nil {
		t.Fatal(err)
	}
	wait("workspace.changed")
	if err := wm.Archive(wid); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	wait("workspace.removed")
}

func TestTruncateDiffAndFirstLine(t *testing.T) {
	text, cut := truncateUTF8(strings.Repeat("好", 100000), maxDiffFileBytes)
	if !cut || len(text) > maxDiffFileBytes {
		t.Fatalf("超过 200 KB 应截断: len=%d cut=%v", len(text), cut)
	}
	if strings.ContainsRune(text, '�') {
		t.Fatal("截断不应切坏 UTF-8 字符")
	}
	if text, cut := truncateUTF8("short", maxDiffFileBytes); cut || text != "short" {
		t.Fatalf("短文本不应截断: %q %v", text, cut)
	}
	if got := firstLine("\n\n  第一行内容  \n第二行", 4); got != "第一行内…" {
		t.Fatalf("firstLine 应取第一条非空行并按字符截断，实际 %q", got)
	}
}

// 同一个目录经符号链接可以有两种写法（macOS 上 /tmp 就是指向 /private/tmp 的链接），
// 仓库列表里只能出现一次。
func TestEngineBackendOptionsDedupesSymlinkedRepos(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real-repo")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link-repo")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	orch, err := engine.New(link)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{{Name: "cat", Bin: "cat", Desc: "回显 stdin"}})
	t.Cleanup(wm.CloseAll)
	if _, err := wm.Create(engine.CreateWorkspaceRequest{Agent: "cat", Kind: engine.WorkspaceKindLocal, Dir: realDir}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	b := NewEngineBackend(wm)
	repos := b.Options().Repos
	if len(repos) != 1 {
		t.Fatalf("同一个目录只应列出一次，实际 %+v", repos)
	}
	if _, err := b.Create(CreateRequest{RepoID: repos[0].ID, Agent: "cat", Prompt: "x"}); err != nil {
		t.Fatalf("用列表里的仓库应能新建任务: %v", err)
	}
}

// 按键表里的每一项都必须同时有「允许」和「拒绝」，且互不相同。
func TestPermissionKeyTableIsWellFormed(t *testing.T) {
	if _, ok := permissionKeys["claude"]; !ok {
		t.Fatal("Claude Code 的按键已实测，应在表里")
	}
	for agent, set := range permissionKeys {
		if agent != strings.ToLower(agent) {
			t.Fatalf("按键表的 agent 名必须小写: %q", agent)
		}
		if len(set.allow) == 0 || len(set.deny) == 0 {
			t.Fatalf("%s 的允许/拒绝按键都不能为空", agent)
		}
		if string(set.allow) == string(set.deny) {
			t.Fatalf("%s 的允许与拒绝不能是同一个按键", agent)
		}
	}
}

// 手机上要看得出是哪个 agent 在干活：用 shell 工作区手动启动的 agent（hook 上报的名字）
// 要盖过工作区创建时的 "shell"，并带上给人看的名字。
func TestEngineBackendSummaryNamesTheWorkingAgent(t *testing.T) {
	b, wm, dir := newEngineBackendForTest(t)
	wid := newCatWorkspace(t, wm, dir)

	find := func() WorkspaceSummary {
		t.Helper()
		for _, s := range b.List() {
			if s.WID == wid {
				return s
			}
		}
		t.Fatalf("列表里没有 %s", wid)
		return WorkspaceSummary{}
	}

	if s := find(); s.Agent != "cat" || s.AgentLabel != "cat" {
		t.Fatalf("没有上报时应显示创建时的 agent: agent=%q label=%q", s.Agent, s.AgentLabel)
	}

	if _, err := wm.ApplyHookEvent(engine.HookEvent{WorkspaceID: wid, State: engine.AgentStateWorking, Agent: "claude"}); err != nil {
		t.Fatalf("ApplyHookEvent: %v", err)
	}
	if s := find(); s.Agent != "claude" || s.AgentLabel != "Claude Code" {
		t.Fatalf("hook 上报的 agent 应盖过创建时的: agent=%q label=%q", s.Agent, s.AgentLabel)
	}
	d, err := b.Detail(wid)
	if err != nil || d.AgentLabel != "Claude Code" {
		t.Fatalf("详情也应带 agent 名: %q err=%v", d.AgentLabel, err)
	}
}

func TestAgentLabel(t *testing.T) {
	for in, want := range map[string]string{
		"claude": "Claude Code", "Codex": "Codex", "shell": "终端", "": "终端", "my-tool": "my-tool",
	} {
		if got := agentLabel(in); got != want {
			t.Errorf("agentLabel(%q) = %q，应为 %q", in, got, want)
		}
	}
}
