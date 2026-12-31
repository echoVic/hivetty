package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// fakeDaemon 是一个只会报版本、接受升级请求的 daemon。
type fakeDaemon struct {
	mu          sync.Mutex
	version     string
	handoff     int
	exeChanged  bool
	upgrades    int
	upgradeErr  string   // 非空时升级请求返回这个错误
	upgradeTo   string   // 升级请求成功后报的版本
	exe         string   // health 里报的程序路径；空表示不报（0.5.0 及更早的 daemon）
	upgradeExes []string // 每次升级请求里界面要求换成的程序
	closedTerms int
	keptClosed  []string // 以「保留 Worktree」方式关闭的工作区
}

func (f *fakeDaemon) serve(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "repo": "/tmp/demo-repo", "version": f.version, "handoff": f.handoff, "exe_changed": f.exeChanged, "exe": f.exe})
	})
	mux.HandleFunc("POST /api/v1/daemon/upgrade", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.upgrades++
		var body struct {
			Exe string `json:"exe"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.upgradeExes = append(f.upgradeExes, body.Exe)
		if f.upgradeErr != "" {
			http.Error(w, f.upgradeErr, http.StatusInternalServerError)
			return
		}
		f.version = f.upgradeTo
		f.exeChanged = false
		if f.exe != "" && body.Exe != "" {
			f.exe = body.Exe
		}
	})
	mux.HandleFunc("DELETE /api/v1/workspaces/{wid}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Query().Get("keep_worktree") == "1" {
			f.keptClosed = append(f.keptClosed, r.PathValue("wid"))
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "dirty_worktree", "message": "engine: worktree 有 1 个未提交改动（draft_folder/）", "files": []string{"draft_folder/"}})
	})
	mux.HandleFunc("DELETE /api/v1/workspaces/{wid}/terminals/{tid}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.closedTerms++
		f.mu.Unlock()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func waitUpgradeDone(t *testing.T, a *app, tt *ui.Tester) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if !a.daemonUpgrading {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("升级 10 秒没有结束")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOutdatedDaemonOffersUpgradeWithoutInterruptingSessions(t *testing.T) {
	fd := &fakeDaemon{version: "0.0.1", handoff: 1, upgradeTo: applicationVersion()}
	srv := fd.serve(t)

	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)

	// 版本一致时不出现升级入口。
	a.setDaemonInfo(client.HealthInfo{Version: applicationVersion(), Handoff: 1})
	a.publish()
	tt.Frame()
	if tt.HasText("升级 daemon") {
		t.Fatalf("daemon 和应用同版本时不应提示升级")
	}

	a.setDaemonInfo(client.HealthInfo{Version: "0.0.1", Handoff: 1})
	a.publish()
	tt.Frame()
	oldView := a.termViews[termKey("s-1", "agent")]
	if err := tt.Click("升级 daemon"); err != nil {
		t.Fatalf("daemon 版本落后时侧栏应有升级入口: %v（文本 %q）", err, tt.Texts())
	}
	if !tt.HasText("升级后台 daemon") || !strings.Contains(strings.Join(tt.Texts(), "\n"), "不会中断终端会话") {
		t.Fatalf("确认弹窗应说明不会中断会话，文本: %q", tt.Texts())
	}
	if err := tt.Click("升级"); err != nil {
		t.Fatal(err)
	}
	waitUpgradeDone(t, a, tt)

	if fd.upgrades != 1 {
		t.Fatalf("应向 daemon 发一次升级请求，实际 %d 次", fd.upgrades)
	}
	if a.daemonVersion != applicationVersion() || a.daemonOutdated() {
		t.Fatalf("升级后 daemon 版本 = %q，仍被认为落后", a.daemonVersion)
	}
	if cur := a.termViews[termKey("s-1", "agent")]; cur == oldView {
		t.Fatalf("升级后应丢掉旧的终端连接，换成重新连接的视图")
	}
	tt.Frame()
	if tt.HasText("升级 daemon") {
		t.Fatalf("升级完成后入口应消失")
	}
}

func TestDaemonUpgradeFailureKeepsOfferAndReportsReason(t *testing.T) {
	fd := &fakeDaemon{version: "0.0.1", handoff: 1, upgradeErr: "终端 ws-1/agent 无法交接"}
	srv := fd.serve(t)

	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)
	a.setDaemonInfo(client.HealthInfo{Version: "0.0.1", Handoff: 1})
	a.publish()
	tt.Frame()

	a.upgradeDaemon()
	waitUpgradeDone(t, a, tt)
	if !a.daemonOutdated() {
		t.Fatalf("升级失败后仍应提示升级")
	}
	if len(a.termViews) != 1 {
		t.Fatalf("升级失败不应动现有的终端连接")
	}
	found := false
	for _, toast := range a.pendingToasts {
		if strings.Contains(toast.Description, "无法交接") {
			found = true
		}
	}
	tt.Frame()
	if !found && !strings.Contains(strings.Join(tt.Texts(), "\n"), "无法交接") {
		t.Fatalf("应把 daemon 给的失败原因告诉用户，文本: %q", tt.Texts())
	}
}

func TestOldDaemonWithoutHandoffExplainsRestart(t *testing.T) {
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)
	// 0.4.2 及更早的 daemon：不报版本，也不支持交接。
	a.setDaemonInfo(client.HealthInfo{})
	a.publish()
	tt.Frame()
	if err := tt.Click("升级 daemon"); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(text, "重启后台 daemon") || !strings.Contains(text, "会中断所有终端会话") || !tt.HasText("重启 daemon") {
		t.Fatalf("不支持交接的旧 daemon 应明确告知需要重启且会中断会话，文本: %q", tt.Texts())
	}
}

// 连接断开（daemon 重启、升级）不是终端退出：不能触发「干净退出就关标签页」。
func TestDroppedConnectionIsNotTreatedAsExit(t *testing.T) {
	fd := &fakeDaemon{version: applicationVersion(), handoff: 1}
	srv := fd.serve(t)

	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	attachFakeTerm(t, a, "s-1", "t-2", "aux\n")
	key := termKey("s-1", "t-2")
	e := a.termViews[key]

	// 断线：没有收到 exit 消息。
	e.conn = &wsConn{cancel: func() {}}
	a.terminalConnEnded(key, e.gen, "s-1", "t-2", 0)
	time.Sleep(100 * time.Millisecond)
	if n := fd.closedTermsCount(); n != 0 {
		t.Fatalf("连接断开时向 daemon 发了 %d 次关闭终端的请求", n)
	}
	if e.exited || e.autoClosed {
		t.Fatalf("断线不应被标成退出")
	}
	if _, still := a.termViews[key]; still {
		t.Fatalf("断线的终端视图应被丢掉以便重连")
	}

	// 真的退出：daemon 发了 exit 0，辅助终端的标签页按原来的行为关掉。
	attachFakeTerm(t, a, "s-1", "t-2", "aux\n")
	e = a.termViews[key]
	e.conn = &wsConn{cancel: func() {}, hasExit: true, exitCode: 0}
	a.terminalConnEnded(key, e.gen, "s-1", "t-2", 0)
	if cur := a.termViews[key]; cur != nil && !cur.exited {
		t.Fatalf("收到 exit 消息的终端应按退出处理")
	}
}

func (f *fakeDaemon) closedTermsCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closedTerms
}

// 连上需要升级的 daemon：能不中断会话就直接升，不用用户点；只能重启的才弹窗让用户决定。
func TestConnectingToOutdatedDaemonUpgradesOrAsks(t *testing.T) {
	t.Run("支持交接的旧版本自动升级", func(t *testing.T) {
		fd := &fakeDaemon{version: "0.0.1", handoff: 1, upgradeTo: applicationVersion()}
		srv := fd.serve(t)
		a := newTestWorkbench()
		a.cli = client.New(srv.URL)
		attachFakeTerm(t, a, "s-1", "agent", "ready\n")
		tt := ui.NewTester(a.view, 1100, 700)

		a.daemonConnected(client.HealthInfo{Version: "0.0.1", Handoff: 1})
		waitUpgradeDone(t, a, tt)
		if fd.upgrades != 1 || a.daemonOutdated() || a.daemonUpgradeOpen {
			t.Fatalf("应不经确认直接升级：请求 %d 次，仍落后=%v，弹窗=%v", fd.upgrades, a.daemonOutdated(), a.daemonUpgradeOpen)
		}
	})
	t.Run("版本相同但程序文件被换掉也要升级", func(t *testing.T) {
		fd := &fakeDaemon{version: applicationVersion(), handoff: 1, exeChanged: true, upgradeTo: applicationVersion()}
		srv := fd.serve(t)
		a := newTestWorkbench()
		a.cli = client.New(srv.URL)
		attachFakeTerm(t, a, "s-1", "agent", "ready\n")
		tt := ui.NewTester(a.view, 1100, 700)

		a.daemonConnected(client.HealthInfo{Version: applicationVersion(), Handoff: 1, ExeChanged: true})
		waitUpgradeDone(t, a, tt)
		if fd.upgrades != 1 || a.daemonOutdated() {
			t.Fatalf("程序文件被换掉的 daemon 应升级：请求 %d 次，仍落后=%v", fd.upgrades, a.daemonOutdated())
		}
	})
	t.Run("不支持交接的只弹窗不动手", func(t *testing.T) {
		fd := &fakeDaemon{version: "", handoff: 0}
		srv := fd.serve(t)
		a := newTestWorkbench()
		a.cli = client.New(srv.URL)
		attachFakeTerm(t, a, "s-1", "agent", "ready\n")
		tt := ui.NewTester(a.view, 1100, 700)

		a.daemonConnected(client.HealthInfo{})
		a.publish()
		tt.Frame()
		if a.daemonUpgrading || fd.upgrades != 0 || !a.daemonUpgradeOpen {
			t.Fatalf("需要重启的升级不能自动做：升级中=%v 请求=%d 弹窗=%v", a.daemonUpgrading, fd.upgrades, a.daemonUpgradeOpen)
		}
		if !tt.HasText("重启 daemon") {
			t.Fatalf("应弹窗说明需要重启，文本: %q", tt.Texts())
		}
	})
	t.Run("版本一致且程序文件没变时什么都不做", func(t *testing.T) {
		a := newTestWorkbench()
		a.daemonConnected(client.HealthInfo{Version: applicationVersion(), Handoff: 1})
		if a.daemonOutdated() || a.daemonUpgrading || a.daemonUpgradeOpen {
			t.Fatalf("不需要升级时不应有任何动作")
		}
	})
}

func TestExeIdentityNoticesReplacedProgram(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prog")
	if err := os.WriteFile(path, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	id := exeIdentity{path: path, info: info}
	if id.changed() {
		t.Fatalf("文件没动时不应报已替换")
	}
	// 应用更新的做法：写一个新文件再改名盖上去。
	tmp := filepath.Join(dir, "prog.new")
	if err := os.WriteFile(tmp, []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if !id.changed() {
		t.Fatalf("文件被替换后应报已替换")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !id.changed() {
		t.Fatalf("文件被删除后应报已替换")
	}
	if (exeIdentity{}).changed() {
		t.Fatalf("启动时没取到文件信息就无从判断，不应报已替换")
	}
}

// clientHealthOutdated 是一个需要重启才能升级的旧 daemon 报出来的信息。
func clientHealthOutdated() client.HealthInfo { return client.HealthInfo{} }

// 脏 Worktree 归档被拒后，弹窗要给出不丢东西的出口：只关闭工作区、保留目录。
func TestDirtyWorktreeDialogOffersCloseKeepingWorktree(t *testing.T) {
	fd := &fakeDaemon{version: applicationVersion(), handoff: 1}
	srv := fd.serve(t)
	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	a.skipDial = false
	a.workspaces[0].Kind = "worktree"
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)

	a.archiveWorkspace("s-1")
	deadline := time.Now().Add(5 * time.Second)
	for !a.dirtyArchiveOpen && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(20 * time.Millisecond)
	}
	tt.Frame()
	text := strings.Join(tt.Texts(), "\n")
	if !a.dirtyArchiveOpen || !strings.Contains(text, "draft_folder/") || !tt.HasText("仅关闭，保留 Worktree") || !tt.HasText("查看 Diff 评审") {
		t.Fatalf("归档被拒后应弹窗并提供「仅关闭，保留 Worktree」，文本: %q", tt.Texts())
	}
	if err := tt.Click("仅关闭，保留 Worktree"); err != nil {
		t.Fatal(err)
	}
	for a.findWorkspace("s-1") != nil && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(20 * time.Millisecond)
	}
	if a.findWorkspace("s-1") != nil {
		t.Fatalf("点「仅关闭」后工作区应从列表消失")
	}
	if len(fd.keptClosed) != 1 || fd.keptClosed[0] != "s-1" {
		t.Fatalf("应以保留 Worktree 的方式关闭 s-1，实际 %v", fd.keptClosed)
	}
}

func (f *fakeDaemon) upgradeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.upgrades
}

// 升级时让 daemon 换成这个应用自己的程序：daemon 可能是从另一份 Hivetty（开发构建、旧位置）启动的。
func TestDaemonUpgradeAsksForAppsOwnProgram(t *testing.T) {
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDaemon{version: "0.0.1", handoff: 1, upgradeTo: applicationVersion(), exe: "/elsewhere/Hivetty.app/Contents/MacOS/Hivetty"}
	srv := fd.serve(t)
	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)

	a.daemonConnected(client.HealthInfo{Version: "0.0.1", Handoff: 1, Exe: fd.exe})
	waitUpgradeDone(t, a, tt)
	if len(fd.upgradeExes) != 1 || !sameExecutable(fd.upgradeExes[0], own) {
		t.Fatalf("升级请求应带上应用自己的程序 %q，实际 %q", own, fd.upgradeExes)
	}
	if a.daemonOutdated() || !sameExecutable(a.daemonExe, own) {
		t.Fatalf("升级后 daemon 应是应用自己的程序：落后=%v 路径=%q", a.daemonOutdated(), a.daemonExe)
	}
}

// 旧 daemon 不认升级请求里的程序路径，只会换回自己启动时的那一份。交接成功了版本却还不对，
// 说明那一份不是这个版本：重试没有用，要说明原因、改为提供重启，也不在重连时再自动试。
func TestHandoffOntoAnotherCopyOffersRestart(t *testing.T) {
	old := daemonUpgradeWait
	daemonUpgradeWait = 300 * time.Millisecond
	t.Cleanup(func() { daemonUpgradeWait = old })

	fd := &fakeDaemon{version: "0.0.1", handoff: 1, upgradeTo: "0.0.2"}
	srv := fd.serve(t)
	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)

	a.daemonConnected(client.HealthInfo{Version: "0.0.1", Handoff: 1})
	waitUpgradeDone(t, a, tt)
	if fd.upgradeCount() != 1 {
		t.Fatalf("应先试一次不中断会话的升级，实际 %d 次", fd.upgradeCount())
	}
	if a.daemonVersion != "0.0.2" {
		t.Fatalf("界面应记下 daemon 现在的版本，实际 %q", a.daemonVersion)
	}
	if !a.daemonOutdated() || !a.daemonUpgradeOpen {
		t.Fatalf("仍落后时应弹窗：落后=%v 弹窗=%v", a.daemonOutdated(), a.daemonUpgradeOpen)
	}
	a.publish()
	tt.Frame()
	text := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(text, "v0.0.2") || !strings.Contains(text, "另一份 Hivetty") || !tt.HasText("重启 daemon") {
		t.Fatalf("弹窗应说明 daemon 来自另一份程序、只能重启，文本: %q", tt.Texts())
	}

	// 重连（比如窗口重开）时不再自动交接，只提示重启。
	a.daemonUpgradeOpen = false
	a.daemonConnected(client.HealthInfo{Version: "0.0.2", Handoff: 1})
	if a.daemonUpgrading || fd.upgradeCount() != 1 || !a.daemonUpgradeOpen {
		t.Fatalf("重连时不应再自动交接：升级中=%v 请求=%d 弹窗=%v", a.daemonUpgrading, fd.upgradeCount(), a.daemonUpgradeOpen)
	}

	// 换了一个 daemon 进程（重启过）之后，按新的情况重新判断。
	a.daemonUpgradeOpen = false
	a.daemonConnected(client.HealthInfo{Version: "0.0.2", Handoff: 1, PID: 4242})
	waitUpgradeDone(t, a, tt)
	if fd.upgradeCount() != 2 {
		t.Fatalf("新的 daemon 进程应重新尝试不中断会话的升级，实际 %d 次", fd.upgradeCount())
	}
}

// daemon 拒绝交接时，重连不再自动重试，避免每次连上都报一次错。
func TestRefusedUpgradeIsNotRetriedOnReconnect(t *testing.T) {
	fd := &fakeDaemon{version: "0.0.1", handoff: 1, upgradeErr: "终端 ws-1/agent 无法交接"}
	srv := fd.serve(t)
	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 700)

	a.daemonConnected(client.HealthInfo{Version: "0.0.1", Handoff: 1})
	waitUpgradeDone(t, a, tt)
	a.daemonConnected(client.HealthInfo{Version: "0.0.1", Handoff: 1})
	if a.daemonUpgrading || fd.upgradeCount() != 1 {
		t.Fatalf("被拒绝过的升级不应在重连时自动重试：升级中=%v 请求=%d", a.daemonUpgrading, fd.upgradeCount())
	}
	if !a.daemonOutdated() {
		t.Fatalf("仍应保留升级入口")
	}
	// 用户手动点升级仍会再试（不需要重启）。
	a.publish()
	tt.Frame()
	if err := tt.Click("升级 daemon"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("升级后台 daemon") {
		t.Fatalf("手动升级仍走不中断会话的升级，文本: %q", tt.Texts())
	}
}

// 从自己的副本运行的 daemon 不怕应用的包被换掉，升级提示就不该再说它的终端会出权限问题。
func TestUpgradePromptWarnsOnlyWhenTheDaemonIsAtRisk(t *testing.T) {
	for _, ownCopy := range []bool{false, true} {
		a := newTestWorkbench()
		tt := ui.NewTester(a.view, 1100, 700)
		a.setDaemonInfo(client.HealthInfo{Version: "0.0.1", Handoff: 1, OwnCopy: ownCopy})
		a.publish()
		tt.Frame()
		if err := tt.Click("升级 daemon"); err != nil {
			t.Fatal(err)
		}
		text := strings.Join(tt.Texts(), "\n")
		if !strings.Contains(text, "不会中断终端会话") || strings.Contains(text, "Operation not permitted") == ownCopy {
			t.Fatalf("ownCopy=%v 时弹窗说的不对: %q", ownCopy, text)
		}
	}
}
