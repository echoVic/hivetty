package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
)

// reviewDaemon 是只管审查循环的假 daemon，工作区是测试工作台里的 s-2，主终端里跑着 Claude。
type reviewDaemon struct {
	mu     sync.Mutex
	old    bool // 旧 daemon，没有审查接口
	refuse string
	ws     client.Workspace
	diffs  int
	starts []client.ReviewLoopRequest
	hold   chan struct{} // 非 nil 时，开始和继续要等它放行才回答
	quit   chan struct{} // 测试结束时放行还等着的请求
	sent   [][]client.ReviewFinding
	stops  int
}

const reviewPatch = "--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,4 @@\n package a\n-var old = 1\n+var x = 1\n+var y = 2\n var z = 3\n"

// longPatch 有一百多行，第 100 行要滚下去才看得到。
var longPatch = "--- a/b.go\n+++ b/b.go\n@@ -1,1 +1,121 @@\n package b\n" + strings.Repeat("+var n int\n", 120)

func reviewDiff() client.Diff {
	return client.Diff{TaskID: "s-2", Files: []client.DiffFile{{Path: "a.go", Content: reviewPatch}, {Path: "b.go", Content: longPatch}}}
}

func (d *reviewDaemon) app(t *testing.T) (*app, *ui.Tester) {
	t.Helper()
	a := newTestWorkbench()
	a.selID = "s-2"
	a.agents = append(a.agents, client.Agent{Name: "codex", Bin: "codex", Available: true})
	ws := a.findWorkspace("s-2")
	ws.AgentState, ws.ReviewState = "idle", "none"
	ws.Terminals[0].DetectedAgent, ws.Terminals[0].AgentState = "claude", "idle"
	d.ws = *ws
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	handle := func(pattern string, fn func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			d.mu.Lock()
			hold := d.hold
			d.mu.Unlock()
			if hold != nil && r.Method == http.MethodPost {
				select {
				case <-hold:
				case <-d.quit:
				}
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.old && strings.Contains(r.URL.Path, "review-loop") {
				http.NotFound(w, r)
				return
			}
			fn(w, r)
		})
	}
	const loop = " /api/v1/workspaces/s-2/review-loop"
	handle("GET /api/v1/workspaces/s-2", func(w http.ResponseWriter, _ *http.Request) { reply(w, d.ws) })
	handle("GET /api/v1/workspaces/s-2/diff", func(w http.ResponseWriter, _ *http.Request) { d.diffs++; reply(w, reviewDiff()) })
	handle("GET"+loop, func(w http.ResponseWriter, _ *http.Request) { reply(w, map[string]any{"loop": d.ws.ReviewLoop}) })
	handle("POST"+loop, func(w http.ResponseWriter, r *http.Request) {
		if d.refuse != "" {
			w.WriteHeader(http.StatusConflict)
			reply(w, map[string]string{"error": d.refuse})
			return
		}
		var req client.ReviewLoopRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		d.starts = append(d.starts, req)
		d.ws.ReviewLoop = &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: req.Reviewer, ReviewerTID: "t-9", Round: 1, MaxRounds: req.MaxRounds, Confirm: req.Confirm, Phase: client.LoopReviewing}
		reply(w, map[string]any{"loop": d.ws.ReviewLoop})
	})
	handle("POST"+loop+"/continue", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Findings []client.ReviewFinding }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if d.refuse != "" {
			w.WriteHeader(http.StatusConflict)
			reply(w, map[string]string{"error": d.refuse})
			return
		}
		d.sent = append(d.sent, body.Findings)
		l := *d.ws.ReviewLoop
		if l.Phase == client.LoopConfirm {
			l.Phase, l.Detail = client.LoopFixing, ""
			l.Rounds = append([]client.ReviewRound(nil), l.Rounds...)
			l.Rounds[len(l.Rounds)-1].Findings = body.Findings
		} else {
			l.Phase, l.Detail = client.LoopReviewing, ""
		}
		d.ws.ReviewLoop = &l
		reply(w, map[string]any{"loop": &l})
	})
	handle("DELETE"+loop, func(w http.ResponseWriter, _ *http.Request) {
		d.stops++
		l := *d.ws.ReviewLoop
		l.Phase, l.Result, l.Detail = client.LoopDone, client.LoopStopped, "已停止"
		d.ws.ReviewLoop = &l
		reply(w, map[string]any{"loop": &l})
	})
	srv := httptest.NewServer(mux)
	d.quit = make(chan struct{})
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(d.quit) }) // 后注册的先执行
	a.cli, a.skipDial = client.New(srv.URL), false
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-2", "agent", "ready\n")
	a.openDiffTab("s-2")
	tt := ui.NewTester(a.view, 1500, 900)
	waitUI(t, tt, "Diff", func() bool { return a.diffMap["s-2"] != nil })
	return a, tt
}

// setLoop 换掉假 daemon 里的审查，并像轮询那样同步到界面。
func (d *reviewDaemon) setLoop(a *app, tt *ui.Tester, l *client.ReviewLoop) {
	d.mu.Lock()
	d.ws.ReviewLoop = l
	ws := d.ws
	d.mu.Unlock()
	a.update(func() { a.upsertWorkspace(ws) })
	tt.Frame()
}

var (
	mustA    = client.ReviewFinding{Severity: client.SeverityMust, File: "a.go", Line: 3, Body: "y 没有初始化就用了"}
	mustB    = client.ReviewFinding{Severity: client.SeverityMust, File: "b.go", Line: 100, Body: "这里会越界"}
	outside  = client.ReviewFinding{Severity: client.SeveritySuggest, File: "docs/c.md", Line: 7, Body: "说明也要跟着改"}
	roundOne = client.ReviewRound{N: 1, Findings: []client.ReviewFinding{mustA, mustB, outside}, At: time.Unix(1, 0)}
)

func confirmLoop() *client.ReviewLoop {
	return &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: "codex", ReviewerTID: "t-9", Round: 1, MaxRounds: 3, Confirm: true,
		Phase: client.LoopConfirm, Detail: "第 1 轮有 2 个必须改的问题，看过再发给作者", Rounds: []client.ReviewRound{roundOne}}
}

func TestReviewDialogStartsAndRemembersChoices(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
	}
	click("让 Agent 审")
	waitUI(t, tt, "弹窗", func() bool { return a.reviewDialog.open })
	if got := a.reviewDialog; !reflect.DeepEqual(got.agents, []string{"claude", "codex"}) || got.agent != 1 || got.rounds != 2 {
		t.Fatalf("默认应由另一个 Agent 审三轮: %+v", got)
	}
	tt.Type(" 并发 ") // 打开时光标就在「重点看什么」里
	saveShot(t, tt, "review-dialog")

	d.mu.Lock()
	d.refuse = "没有改动可审"
	d.mu.Unlock()
	click("开始审查")
	waitUI(t, tt, "错误", func() bool { return tt.HasText("没有改动可审") })
	if !a.reviewDialog.open || a.reviewDialog.busy {
		t.Fatalf("没开始成的时候弹窗应留着，能再点一次: %+v", a.reviewDialog)
	}
	d.mu.Lock()
	d.refuse = ""
	d.mu.Unlock()

	click("Claude Code")
	click("2")
	click("每轮意见先给我看，我点了再发给作者")
	click("开始审查")
	waitUI(t, tt, "开始", func() bool { return !a.reviewDialog.open })
	want := client.ReviewLoopRequest{Reviewer: "claude", MaxRounds: 2, Focus: "并发", Confirm: true}
	if len(d.starts) != 1 || d.starts[0] != want {
		t.Fatalf("开始的参数: %+v", d.starts)
	}
	if !tt.HasText("第 1/2 轮 · Claude Code 正在审") || !tt.HasText("审查 1/2") {
		t.Fatalf("状态条和侧栏应写明进度: %q", tt.Texts())
	}

	// 下次打开沿用上次的选择，重开 app 也一样；重点是这一次的事，不沿用。
	b := newTestWorkbench()
	b.layoutPath = a.layoutPath
	b.loadLayoutState()
	b.agents, b.workspaces, b.selID = a.agents, []client.Workspace{*a.findWorkspace("s-2")}, "s-2"
	b.workspaces[0].ReviewLoop = nil
	b.openReviewDialog("s-2")
	if got := b.reviewDialog; got.agents[got.agent] != "claude" || got.rounds != 1 || !got.confirm || got.focus != "" {
		t.Fatalf("应沿用上次的选择: %+v", got)
	}
}

func TestReviewButtonSaysWhyItCannotStart(t *testing.T) {
	a := newTestWorkbench()
	set := func(change func(*client.Workspace)) string {
		ws := client.Workspace{ID: "s-9", Kind: "local", Terminals: []client.WorkspaceTerminal{{ID: "agent", Alive: true, DetectedAgent: "codex", AgentState: "done"}}}
		change(&ws)
		a.workspaces = []client.Workspace{ws}
		delete(a.diffMap, "s-9")
		return a.reviewBlocker("s-9")
	}
	if got := set(func(*client.Workspace) {}); got != "" {
		t.Fatalf("这时应该能开始: %s", got)
	}
	for want, change := range map[string]func(*client.Workspace){
		"SSH 工作区还不能让 Agent 审":          func(ws *client.Workspace) { ws.Kind, ws.SSHHost = "ssh", "dev" },
		"已经有一个审查在进行":                   func(ws *client.Workspace) { ws.ReviewLoop = &client.ReviewLoop{Phase: client.LoopPaused} },
		"工作区已合并，没有改动可审":                func(ws *client.Workspace) { ws.ReviewState = "merged" },
		"主终端里跑的不是 Claude Code 或 Codex": func(ws *client.Workspace) { ws.Terminals[0].DetectedAgent = "" },
		"作者在等你确认，处理完再开始":               func(ws *client.Workspace) { ws.Terminals[0].AgentState = "blocked" },
		"作者正在干活，停下来再开始":                func(ws *client.Workspace) { ws.Terminals[0].AgentState = "working" },
	} {
		if got := set(change); got != want {
			t.Errorf("应说明「%s」，得到「%s」", want, got)
		}
	}
	// Agent 里总有别的进程，手动启动的 Agent 自己就是正在执行的命令：能不能开始交给 daemon 决定。
	for source, want := range map[string]string{"hook": "作者正在干活，停下来再开始", "heuristic": "作者正在干活，停下来再开始", "process": "", "osc133": ""} {
		if got := set(func(ws *client.Workspace) {
			ws.Terminals[0].AgentState, ws.Terminals[0].StateReason.Source = "working", source
		}); got != want {
			t.Errorf("依据是 %s 的 working: 「%s」，应为「%s」", source, got, want)
		}
	}
	set(func(*client.Workspace) {})
	a.diffMap["s-9"] = &client.Diff{}
	if got := a.reviewBlocker("s-9"); got != "没有改动可审" {
		t.Errorf("没有改动时: %s", got)
	}
	a.openReviewDialog("s-9")
	if a.reviewDialog.open {
		t.Error("不能开始时不该打开弹窗")
	}
	// Diff 可能是改代码之前取的，工作区上的改动数是新的，听它的。
	a.findWorkspace("s-9").DiffFiles = 3
	if got := a.reviewBlocker("s-9"); got != "" {
		t.Errorf("旧的空 Diff 不该挡住审查: %s", got)
	}
}

func TestReviewButtonHiddenOnOldDaemon(t *testing.T) {
	d := &reviewDaemon{old: true}
	a, tt := d.app(t)
	waitUI(t, tt, "隐藏按钮", func() bool { return a.reviewUnsupported })
	if tt.HasText("让 Agent 审") {
		t.Fatal("旧 daemon 没有审查接口，不该显示按钮")
	}
}

func TestReviewNotesShowInListAndDiff(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	before := d.diffs
	l := confirmLoop()
	l.Phase, l.Detail, l.Confirm = client.LoopFixing, "", false
	d.setLoop(a, tt, l)
	waitUI(t, tt, "重新采集 Diff", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.diffs == before+1 && a.diffMap["s-2"] != nil })
	for _, want := range []string{"第 1/3 轮 · Claude Code 正在改", "a.go:3", "b.go:100", "docs/c.md:7", "说明也要跟着改", "Codex · 第 1 轮"} {
		if !tt.HasText(want) {
			t.Errorf("界面上没有 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("发给作者") || tt.HasText("编辑") {
		t.Error("自动发回时没有要用户做的事")
	}
	if st := a.diffFor("s-2", a.diffMap["s-2"].Files[0]).state; len(st.Annotations) != 1 || st.Annotations[0].Line != 2 {
		t.Fatalf("a.go 的意见应挂在第 3 行: %+v", st.Annotations)
	}
	saveShot(t, tt, "review-fixing")

	// 点一条意见，切到那个文件并滚过去。
	if err := tt.Click("b.go:100"); err != nil {
		t.Fatal(err)
	}
	st := a.diffFor("s-2", a.diffMap["s-2"].Files[1]).state
	waitUI(t, tt, "滚到第 100 行", func() bool {
		tt.Advance(20 * time.Millisecond)
		top := st.LineTop(editor.DiffNew, 99) - st.ScrollY()
		return a.diffFile["s-2"] == "b.go" && st.ScrollY() > 0 && top > 0 && top < st.ViewportHeight()
	})
	saveShot(t, tt, "review-jump")

	// 复审时上一轮的行号对不上了，只留列表。
	next := *l
	next.Round, next.Phase = 2, client.LoopReviewing
	d.setLoop(a, tt, &next)
	if len(a.inlineNotes("s-2", "a.go")) != 0 || !tt.HasText("a.go:3") {
		t.Fatalf("复审时意见只在列表里: %q", tt.Texts())
	}

	// 有两轮以后可以往回翻；看着最近一轮时有新结果就跟过去。
	done := next
	done.Phase, done.Result, done.Detail = client.LoopDone, client.LoopPassed, "审查通过，还有 1 条建议"
	done.Rounds = []client.ReviewRound{roundOne, {N: 2, Findings: []client.ReviewFinding{{Severity: client.SeveritySuggest, File: "a.go", Line: 2, Body: "名字可以更清楚"}}, At: time.Unix(2, 0)}}
	d.setLoop(a, tt, &done)
	waitUI(t, tt, "第二轮", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("名字可以更清楚") })
	if tt.HasText("这里会越界") {
		t.Fatal("默认只看最近一轮")
	}
	saveShot(t, tt, "review-passed")
	if err := tt.Click("第 1 轮"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("这里会越界") {
		t.Fatal("应能翻到第一轮")
	}

	// 收起以后不再显示，下一次审查照常显示。
	if err := tt.Click("收起审查结果"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("审查通过，还有 1 条建议") || len(a.inlineNotes("s-2", "a.go")) != 0 {
		t.Fatal("收起后不该再显示")
	}
	again := *l
	again.ID = "review-2"
	d.setLoop(a, tt, &again)
	if !tt.HasText("第 1/3 轮 · Claude Code 正在改") {
		t.Fatal("新的审查应照常显示")
	}
}

func TestReviewNotesEditedBeforeSending(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	d.setLoop(a, tt, confirmLoop())
	waitUI(t, tt, "意见", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("发给作者") })
	click := func(k string) {
		t.Helper()
		if err := tt.Click(k); err != nil {
			t.Fatal(err)
		}
	}
	click("编辑 a.go:3")
	if a.reviewSendBlocker("s-2") == "" {
		t.Fatal("有意见正在改，先不能发")
	}
	saveShot(t, tt, "review-confirm")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("y 要先初始化")
	click("保存")
	click("建议 docs/c.md:7") // 建议改成必须改
	click("删除 b.go:100")
	a.update(func() {
		a.comments["s-2"] = []*diffComment{
			{ID: "cm-1", File: "a.go", Side: editor.DiffNew, FileLine: 2, Body: "x 换个名字"},
			{ID: "cm-2", File: "a.go", Side: editor.DiffOld, FileLine: 2, Snippet: "var old = 1", Body: "别删"},
			{ID: "cm-3", File: "a.go", Side: editor.DiffNew, FileLine: 4, Draft: "没写完", Editing: true},
		}
	})
	tt.Frame()
	if tt.HasText("⏎ 回传并发送") {
		t.Fatal("等确认时批注和意见一起发，不该再有一个发送按钮")
	}

	// 轮询带来同样的意见时，改过的不能丢。
	d.setLoop(a, tt, confirmLoop())
	if !tt.HasText("y 要先初始化") {
		t.Fatalf("改过的意见丢了: %q", tt.Texts())
	}
	if err := tt.Click("发给作者"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "发出", func() bool { return tt.HasText("第 1/3 轮 · Claude Code 正在改") })
	edited, changed := mustA, outside
	edited.Body, changed.Severity = "y 要先初始化", client.SeverityMust
	want := []client.ReviewFinding{edited, changed,
		{Severity: client.SeverityMust, File: "a.go", Line: 2, Body: "x 换个名字"},
		{Severity: client.SeverityMust, File: "a.go", Body: "别删\n（说的是改动前的第 2 行：var old = 1）"}}
	if len(d.sent) != 1 || !reflect.DeepEqual(d.sent[0], want) {
		t.Fatalf("发出去的意见:\n%+v\n应为\n%+v", d.sent, want)
	}
	if left := a.comments["s-2"]; len(left) != 1 || left[0].ID != "cm-3" {
		t.Fatalf("发出去的批注应清掉，没写完的留着: %+v", left)
	}
}

func TestReviewPauseContinueAndStop(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	l := &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: "codex", Round: 1, MaxRounds: 3, Phase: client.LoopPaused, Detail: "Codex 停了一阵，没有交出结果"}
	d.setLoop(a, tt, l)
	if !tt.HasText("审查已暂停：Codex 停了一阵，没有交出结果") || !tt.HasText("审查 1/3 · 已暂停") {
		t.Fatalf("暂停要写明原因: %q", tt.Texts())
	}
	saveShot(t, tt, "review-paused")
	if err := tt.Click("继续"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "继续", func() bool { return tt.HasText("第 1/3 轮 · Codex 正在审") })
	if len(d.sent) != 1 || d.sent[0] != nil {
		t.Fatalf("暂停后继续不带意见: %+v", d.sent)
	}
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}
	waitUI(t, tt, "停止", func() bool { return tt.HasText("审查已停止") })
	if d.stops != 1 || tt.HasText("审查 1/3") {
		t.Fatalf("停止后侧栏不再显示进度: %d %q", d.stops, tt.Texts())
	}
}

func TestReviewUnsentEditsDroppedWithRound(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	d.setLoop(a, tt, confirmLoop())
	waitUI(t, tt, "意见", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("发给作者") })
	if err := tt.Click("删除 b.go:100"); err != nil {
		t.Fatal(err)
	}
	// 别处（命令行）照原样发出去了，再看到时已经是下一轮在等确认。
	next := confirmLoop()
	next.Round, next.Rounds = 2, []client.ReviewRound{roundOne, {N: 2, Findings: []client.ReviewFinding{mustA}, At: time.Unix(2, 0)}}
	d.setLoop(a, tt, next)
	waitUI(t, tt, "第二轮", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("第 1 轮") })
	if err := tt.Click("第 1 轮"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("这里会越界") {
		t.Fatalf("第一轮应按 daemon 记的显示，没发出去的改动要丢掉: %q", tt.Texts())
	}
}

func TestReviewFindingJumpsOnEveryClick(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	d.setLoop(a, tt, confirmLoop())
	waitUI(t, tt, "意见", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("b.go:100") })
	click := func(k string) {
		t.Helper()
		if err := tt.Click(k); err != nil {
			t.Fatal(err)
		}
	}
	st := a.diffFor("s-2", a.diffMap["s-2"].Files[1]).state
	scrolled := func() bool { tt.Advance(20 * time.Millisecond); return st.ScrollY() > 0 }
	top := func() {
		st.SetScrollY(0)
		tt.Frame()
	}
	click("b.go:100")
	waitUI(t, tt, "第一次跳", scrolled)
	top()
	click("b.go:100") // 中间没有别的刷新
	waitUI(t, tt, "第二次跳", scrolled)
	top()
	a.update(func() {})
	tt.Frame()
	click("b.go:100")
	waitUI(t, tt, "刷新后再跳", scrolled)

	// 换个文件再换回来，编辑器重建了，跳过的不能再跳一次。
	top()
	click("a.go:3")
	a.update(func() { a.diffFile["s-2"] = "b.go" })
	for range 10 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	if st.ScrollY() != 0 {
		t.Fatalf("重建编辑器不该重跳: %v", st.ScrollY())
	}
}

func TestReviewSendRefusedKeepsEditsAndSendsOnce(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	d.setLoop(a, tt, confirmLoop())
	waitUI(t, tt, "意见", func() bool { return a.diffMap["s-2"] != nil && tt.HasText("发给作者") })
	click := func(k string) {
		t.Helper()
		if err := tt.Click(k); err != nil {
			t.Fatal(err)
		}
	}
	click("删除 b.go:100")
	a.update(func() {
		a.comments["s-2"] = []*diffComment{{ID: "cm-1", File: "a.go", Side: editor.DiffNew, FileLine: 2, Body: "x 换个名字"}}
	})
	tt.Frame()
	d.mu.Lock()
	d.refuse = "终端没有反应"
	d.mu.Unlock()
	click("发给作者")
	waitUI(t, tt, "被拒", func() bool { return !a.reviewBusy["s-2"] && tt.HasText("终端没有反应") })
	if len(a.comments["s-2"]) != 1 || tt.HasText("这里会越界") || !a.notesEditable("s-2") {
		t.Fatalf("没发出去时批注和改动都要留着: %+v %q", a.comments["s-2"], tt.Texts())
	}

	hold := make(chan struct{})
	d.mu.Lock()
	d.refuse, d.hold = "", hold
	d.mu.Unlock()
	click("发给作者")
	if !a.reviewBusy["s-2"] {
		t.Fatal("应在等回答")
	}
	_, edit := tt.Find("编辑 a.go:3") // 批注自己的编辑按钮不算
	_, del := tt.Find("删除 a.go:3")
	if edit || del {
		t.Errorf("发送途中改的东西会丢，不该能改: %q", tt.Texts())
	}
	_ = tt.Click("发给作者") // 按钮是灰的
	a.update(func() { a.sendReviewNotes("s-2") })
	tt.Frame()
	close(hold)
	waitUI(t, tt, "发出", func() bool { return !a.reviewBusy["s-2"] && len(a.comments["s-2"]) == 0 })
	time.Sleep(50 * time.Millisecond)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.sent) != 1 || len(d.sent[0]) != 3 {
		t.Fatalf("应只发一次，带上改动和批注: %+v", d.sent)
	}
}

func TestReviewDialogStaysWhileStarting(t *testing.T) {
	d := &reviewDaemon{}
	a, tt := d.app(t)
	hold := make(chan struct{})
	d.mu.Lock()
	d.hold, d.refuse = hold, "没有改动可审"
	d.mu.Unlock()
	click := func(k string) {
		t.Helper()
		if err := tt.Click(k); err != nil {
			t.Fatal(err)
		}
	}
	click("让 Agent 审")
	waitUI(t, tt, "弹窗", func() bool { return tt.HasText("开始审查") })
	click("开始审查")
	for _, try := range []struct {
		what    string
		dismiss func()
	}{
		{"取消", func() { _ = tt.Click("取消") }},
		{"关闭", func() { _ = tt.Click("关闭") }},
		{"Esc", func() { tt.Key(0, ui.KeyEscape) }},
		{"点外面", func() { tt.ClickAt(ui.Point{X: 10, Y: 890}) }},
	} {
		what, dismiss := try.what, try.dismiss
		dismiss()
		tt.Frame()
		tt.Frame()
		if !a.reviewDialog.open || !tt.HasText("正在准备…") {
			t.Fatalf("开始途中按%s不该关掉弹窗", what)
		}
	}
	close(hold)
	waitUI(t, tt, "错误", func() bool { return !a.reviewDialog.busy })
	click("取消") // 没开始成，可以关了
	if a.reviewDialog.open || tt.HasText("开始审查") {
		t.Fatal("应能关掉")
	}

	// 开始成功时照常关掉。
	d.mu.Lock()
	d.hold, d.refuse = nil, ""
	d.mu.Unlock()
	click("让 Agent 审")
	waitUI(t, tt, "弹窗", func() bool { return tt.HasText("开始审查") })
	click("开始审查")
	waitUI(t, tt, "开始", func() bool { return !a.reviewDialog.open && !tt.HasText("谁来审") })
}

func TestReviewLoopKeepsAgentAlertsQuiet(t *testing.T) {
	alerted := func(phase, tid string) bool {
		a := newTestWorkbench()
		a.selID = "s-1"
		ws := a.findWorkspace("s-2")
		ws.ReviewLoop = &client.ReviewLoop{Phase: phase, ReviewerTID: "t-9"}
		a.handleTerminalAlert("s-2", tid, "", "终端提醒", true)
		a.runPendingUpdates()
		return len(a.notifyHistory) > 0
	}
	for _, phase := range []string{client.LoopReviewing, client.LoopFixing, client.LoopConfirm} {
		if alerted(phase, "agent") || alerted(phase, "t-9") {
			t.Errorf("%s: 循环进行中两边的响铃不该提醒", phase)
		}
		if !alerted(phase, "t-2") {
			t.Errorf("%s: 别的终端照常提醒", phase)
		}
	}
	for _, phase := range []string{client.LoopPaused, client.LoopDone} {
		if !alerted(phase, "agent") || !alerted(phase, "t-9") {
			t.Errorf("%s: 循环没在走时照常提醒", phase)
		}
	}
}

func TestSessionSnapshotSkipsReviewer(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces = []client.Workspace{{ID: "s-1", Dir: "/tmp/demo", ReviewLoop: &client.ReviewLoop{ReviewerTID: "t-9"}, Terminals: []client.WorkspaceTerminal{
		{ID: "agent", Role: "agent"}, {ID: "t-9", Role: "agent", AgentSessionID: "reviewer", ResumeAgent: "codex"}}}}
	if got := a.captureSessionSnapshots(); len(got) != 1 || len(got[0].Terminals) != 1 || got[0].Terminals[0].ID != "agent" {
		t.Fatalf("审查方不能当普通会话恢复，那样它就能改代码了: %+v", got)
	}
}

// 审查停下来时 daemon 发一条标题为「审查」的通知，Mac 上要弹出来。提示和系统通知在同一处发出，
// 测试里系统通知不会真的发，所以只看提示。
func TestReviewStopNotifies(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces[0].LastNotify = &client.WorkspaceNotification{Title: "审查", Body: "审查通过", At: time.Unix(100, 0)}
	poll := func(want int) {
		t.Helper()
		a.pendingToasts = nil
		a.recordStates(a.workspaces, true)
		if len(a.pendingToasts) != want {
			t.Fatalf("应弹 %d 条提示: %+v", want, a.pendingToasts)
		}
	}
	// s-2 本来就在等确认，和审查无关的那条提示先过掉。
	a.recordStates(a.workspaces, false)
	poll(0) // 头一次见到时就有的通知，是早先停下的审查
	history, unread := len(a.notifyHistory), a.workspaces[0].UnreadCount

	a.workspaces[0].LastNotify = &client.WorkspaceNotification{Title: "审查", Body: "审查通过", At: time.Unix(200, 0)}
	poll(1)
	if got := a.pendingToasts[0].Title; got != "demo-repo 审查：审查通过" {
		t.Fatalf("提示文字不对: %q", got)
	}
	poll(0) // 同一条只弹一次
	// 列表和未读数由别处和 daemon 记，这里不能再加一份。
	if len(a.notifyHistory) != history || a.workspaces[0].UnreadCount != unread {
		t.Fatalf("不应多记通知: history=%d unread=%d", len(a.notifyHistory), a.workspaces[0].UnreadCount)
	}

	// 别的通知不弹，它之后再轮询到旧的审查通知也不重复。
	review := a.workspaces[0].LastNotify
	a.workspaces[0].LastNotify = &client.WorkspaceNotification{Title: "Agent", Body: "做完了", At: time.Unix(300, 0)}
	poll(0)
	a.workspaces[0].LastNotify = review
	poll(0)

	// 见过但还没有通知的工作区，第一条审查通知照样弹。
	a.workspaces[1].LastNotify = &client.WorkspaceNotification{Title: "审查", Body: "审查方的终端已经关了", At: time.Unix(400, 0)}
	poll(1)

	// 界面开着时才出现的工作区，带来的审查通知是早先的，不弹。
	added := a.workspaces[0]
	added.ID, added.LastNotify = "s-new", &client.WorkspaceNotification{Title: "审查", Body: "审查通过", At: time.Unix(500, 0)}
	a.workspaces = append(a.workspaces, added)
	poll(0)
}
