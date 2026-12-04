// Hivetty — 终端优先的轻量并行 agent 工作台（MyGo v0.10.0 native UI）。
//
// 定位：开箱即用的原生工作区终端（多 Tab、递归分屏与统一 Panel Tab 架构），
// 内置持久化 daemon（托管 PTY、关窗不中断、语义状态检测与会话恢复），
// 结合按需 Git Worktree 隔离、Diff 行内批注回流终端、安全合并与归档。
//
// 用法：
//
//	hivetty                      # 单命令直接启动：自动连接/拉起 daemon 并打开本地终端
//	hivetty -repo /path/to/repo  # 指定仓库或目录
//	hivetty -daemon              # 仅以无头 daemon 模式运行
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/sfsymbols"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/ctl"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/mcp"
)

const (
	confirmTTL          = 3 * time.Second
	blockedCooldown     = 30 * time.Second
	defaultWindowWidth  = 1240
	defaultWindowHeight = 780
	titleBarHeight      = 38

	sidebarDefaultWidth = float32(240)
	sidebarMinWidth     = float32(200)
	sidebarMaxWidth     = float32(440)
	paneMinPct          = float32(15)
	paneMaxPct          = float32(85)
)

func clampFloat32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampSidebarWidth(v float32) float32 {
	if v <= 0 {
		return sidebarDefaultWidth
	}
	return clampFloat32(v, sidebarMinWidth, sidebarMaxWidth)
}

func clampPanePct(v float32) float32 {
	if v <= 0 || v >= 100 {
		return 50
	}
	return clampFloat32(v, paneMinPct, paneMaxPct)
}

func parallelTheme() *ui.Theme {
	return parallelThemeFor(true)
}

func parallelTerminalTheme() *terminal.Theme {
	return parallelTerminalThemeFor(true)
}

func agentBadgeColor(name string) ui.Color {
	return agentBadgeColorFor(darkPalette, name)
}

func filterVisibleAgents(ags []client.Agent) []client.Agent {
	out := make([]client.Agent, 0, len(ags))
	for _, ag := range ags {
		if strings.EqualFold(strings.TrimSpace(ag.Name), "demo") {
			continue
		}
		out = append(out, ag)
	}
	return out
}

// app 是窗口状态的唯一权威来源。view 是它的纯函数：
// MyGo 在主线程上每帧调用 view；从其他 goroutine 改状态必须经 a.update / mygo.RunOnMain。
type app struct {
	cli        *client.Client
	listenAddr string
	repoDir    string
	homeDir    string
	repoIsGit  bool
	autostart  bool
	stopDaemon func()
	skipDial   bool // 单测中跳过 WS 实际网络拨号

	workspaces     []client.Workspace
	workspaceOrder []string
	agents         []client.Agent
	selID          string
	selRow         int
	listSt         ui.ListState
	groupedSelRow  int
	groupedListSt  ui.ListState
	openExternal   func(string) error

	// 布局状态
	sidebarOpen bool
	leftSize    float32

	// 终端与统一 Panel Tab（Diff / WebView / 文件）及字体排版偏好
	termViews          map[string]*termEntry
	workspaceUIs       map[string]*workspaceUI
	panelTabs          map[string]map[string]*panelTab
	panelTabSeq        int
	termFontFamily     string
	termFontSize       float32
	termLineHeight     float32
	termLigaturesOff   bool
	termFontThicken    bool // 终端文字加粗（见 font_smoothing_darwin.go）；默认关
	fontOpen           bool
	fontCatalog        []string
	fontCatalogLoaded  bool
	fontCatalogLoading bool

	// 终端搜索栏
	termFinding   bool
	termQuery     string
	termLastQuery string
	termSearch    terminal.SearchStatus
	termMatchIdx  int

	// Diff 抽屉缓存与批注
	diffMap        map[string]*client.Diff
	diffFile       map[string]string
	diffCwd        map[string]string
	diffLoad       map[string]bool
	diffStates     map[string]*parsedFileDiff
	diffLayout     int
	diffWrap       bool
	diffFileList   ui.ListState
	diffFileRow    int
	diffFileFilter string
	diffTreeView   bool
	diffOutline    ui.OutlineState[string]
	diffOutlineRow int
	diffTreeSig    string
	comments       map[string][]*diffComment
	commentSeq     int

	// 新建 Worktree / Agent 工作区弹窗（⇧⌘N）
	createOpen     bool
	fKind          int
	fName          string
	fAgent         string
	fBranch        string
	fBaseBranch    string
	fDir           string
	fPrompt        string
	fErr           string
	fDirChecked    string
	fDirProbing    string
	fDirIsGit      bool
	fDirRepoRoot   string
	fDirBaseBranch string
	fDirBranches   []string

	// 工作区重命名弹窗（⇧⌘R）
	renameOpen bool
	renameSID  string
	renameName string
	renameErr  string

	// 布局持久化
	layoutPath     string
	lastLayoutJSON string

	// 快速切换 / 命令面板（⌘P / ⇧⌘P）与通知历史
	paletteOpen       bool
	paletteQuery      string
	paletteIdx        int
	paletteScroll     ui.ScrollState
	paletteNeedScroll bool
	notifyOpen        bool
	notifyHistory     []notifyRecord

	// 内联二次确认（c.Now/c.After 驱动）
	confirmMerge bool
	confirmUntil time.Time

	// daemon 版本：和应用版本不一致时提示升级（见 daemon_upgrade_ui.go）
	// langChoice 是设置里选的界面语言：空表示跟随系统，否则 langZH / langEN（见 i18n.go）
	langChoice string

	daemonChecked     bool
	daemonVersion     string
	daemonHandoff     int
	daemonExeChanged  bool
	daemonUpgrading   bool
	daemonUpgradeOpen bool

	// 脏 Worktree 归档警告弹窗
	dirtyArchiveOpen bool
	dirtyArchiveWID  string
	dirtyArchiveMsg  string

	// 连接与反馈
	connOK        bool
	connecting    bool
	errMsg        string
	pendingToasts []ui.Toast
	// 无窗口（单测）时 a.update 投递的回调，由下一帧 view 在渲染 goroutine 中执行。
	updateMu       sync.Mutex
	pendingUpdates []func()
	prevStates     map[string]string
	blockedNotify  map[string]time.Time
	errorNotify    map[string]time.Time
	pendingSplits  map[string]splitDir

	// 原生自动更新状态
	appUpdater  updateBackend
	updateOff   func()
	updateSub   uint64
	updatePrefs updatePreferences
	winClosed   bool

	// Agent 扫描与接入设置状态
	settingsTab int

	// 远程访问设置状态
	remoteAPI     remoteAPI // 测试注入；为 nil 时用 a.cli
	remoteStatus  client.RemoteStatus
	remoteLoaded  bool
	remoteBusy    bool
	remoteErr     string
	remotePairing *client.RemotePairing
	remoteQR      ui.ImageSource
	remoteQRFor   string
	// 中继设置的输入框草稿；remoteRelayFor 记下草稿是照哪个已保存的地址填的，地址变了就重新带入。
	remoteRelayURL string
	remoteRelayKey string
	remoteRelayFor string
	remoteRelaySet bool
	// 监听或中继还没就绪时，定时重新读取状态；这里记下一次读取的时间。
	remoteNextPoll time.Time
	// 一键部署中继的表单：是否展开、填的 Token 和域名、Token 能访问多个账号时选中的账号。
	// remoteDeploySent 记下这次表单已经发出过部署，用来和 daemon 里上一次部署留下的结果区分开。
	remoteDeployOpen    bool
	remoteDeployToken   string
	remoteDeployDomain  string
	remoteDeployAccount string
	remoteDeploySent    bool
	remoteDeployPending bool // 部署成功但中继还没能访问，收起表单后提示一句
	remoteDeployErr     string

	agentScan             []engine.AgentScanResult
	agentScanning         bool
	agentScanned          bool
	agentsShowUninstalled bool
	disabledAgents        map[string]bool

	// 会话恢复、多仓库分组、外观主题与快捷提交/PR
	restoringSession bool
	savedSessions    []persistedSessionWorkspace
	sidebarGrouped   bool
	collapsedRepos   map[string]bool
	themeMode        string
	activeDark       bool
	// 终端配色方案：termScheme 为空表示跟随外观，此时 scheme 为 nil。
	termScheme        string
	scheme            *loadedScheme
	termSchemeOptions []string
	diffCommitMsg     string
	prModalOpen       bool
	prModalWID        string
	prTitle           string
	prBase            string
	prBody            string
	prErr             string
	prSubmitting      bool
	prMap             map[string]*client.PRStatus
	prCheckedAt       map[string]time.Time
	prChecking        map[string]bool
	detectedMRs       map[string][]reviewLink

	win    *mygo.Window
	ctx    context.Context
	cancel context.CancelFunc
}

// update 把 fn 投递到 UI 线程执行。无窗口时（单测）先排队，由下一帧 view 统一执行，
// 避免后台 goroutine 直接改写 app 状态、与渲染并发读写 map。
func (a *app) update(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	a.updateMu.Lock()
	a.pendingUpdates = append(a.pendingUpdates, fn)
	a.updateMu.Unlock()
}

func (a *app) runPendingUpdates() {
	a.updateMu.Lock()
	fns := a.pendingUpdates
	a.pendingUpdates = nil
	a.updateMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

func (a *app) notify(message string) {
	a.pendingToasts = append(a.pendingToasts, ui.Toast{ID: message, Title: message})
}

func (a *app) notifyErr(title string, err error) {
	a.pendingToasts = append(a.pendingToasts, ui.Toast{
		Title:       title,
		Description: trErr(err),
		Type:        "error",
	})
}

func (a *app) clearConfirm() {
	a.confirmMerge = false
	a.confirmUntil = time.Time{}
}

// ── 状态表达 ──

func stateColor(st string) ui.Color {
	return stateColorFor(darkPalette, st)
}

func stateSymbol(st string) string {
	switch st {
	case "working", "idle":
		return "●"
	case "blocked":
		return "⚠"
	case "done":
		return "✓"
	case "exited":
		return "○"
	default:
		return "·"
	}
}

func statusLabel(st string) string {
	switch st {
	case "working":
		return tr("工作中")
	case "blocked":
		return tr("待确认")
	case "idle":
		return tr("空闲")
	case "exited":
		return tr("已退出")
	case "pending":
		return tr("待启动")
	case "running":
		return tr("运行中")
	case "done":
		return tr("已完成")
	case "failed":
		return tr("失败")
	default:
		return st
	}
}

func reviewMini(v string) (string, ui.Color) {
	return reviewMiniFor(darkPalette, v)
}

func (a *app) findWorkspace(sid string) *client.Workspace {
	for i := range a.workspaces {
		if a.workspaces[i].ID == sid {
			return &a.workspaces[i]
		}
	}
	return nil
}

func (a *app) selWorkspace() *client.Workspace {
	if s := a.findWorkspace(a.selID); s != nil {
		return s
	}
	if len(a.workspaces) > 0 {
		return &a.workspaces[0]
	}
	return nil
}

func (a *app) selectWorkspace(sid string) {
	a.selID = sid
	a.clearConfirm()
	a.resetTermSearch()
	a.diffFileFilter = ""

	if s := a.findWorkspace(sid); s != nil && s.UnreadCount > 0 {
		s.UnreadCount = 0
		if !a.skipDial && a.cli != nil {
			go func() {
				if updated, err := a.cli.MarkWorkspaceRead(sid); err == nil {
					a.update(func() { a.upsertWorkspace(updated) })
				}
			}()
		}
	}
	a.saveLayoutIfChanged()
}

func (a *app) upsertWorkspace(s client.Workspace) {
	for i := range a.workspaces {
		if a.workspaces[i].ID == s.ID {
			a.workspaces[i] = s
			return
		}
	}
	a.workspaces = append(a.workspaces, s)
	if !slices.Contains(a.workspaceOrder, s.ID) {
		a.workspaceOrder = append(a.workspaceOrder, s.ID)
	}
}

func (a *app) removeWorkspaceLocal(sid string) {
	a.closeWorkspaceTermEntries(sid)
	a.closeWorkspacePanelTabs(sid)
	delete(a.workspaceUIs, sid)
	delete(a.comments, sid)
	delete(a.diffCwd, sid)
	delete(a.prMap, sid)
	delete(a.detectedMRs, sid)
	a.invalidateDiff(sid)
	out := a.workspaces[:0]
	for _, s := range a.workspaces {
		if s.ID != sid {
			out = append(out, s)
		}
	}
	a.workspaces = out
	a.workspaceOrder = workspaceIDs(out)
	if a.selID == sid {
		a.selID = ""
		if len(a.workspaces) > 0 {
			a.selID = a.workspaces[0].ID
		}
	}
	a.saveLayoutIfChanged()
}

// ── 连接 / 自举 / 轮询 ──

func (a *app) connect() {
	if a.cancel != nil {
		a.cancel()
	}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	ctx := a.ctx
	a.connecting = true
	a.errMsg = ""

	go func() {
		stopFn, err := ensureDaemon(a.cli, a.listenAddr, a.repoDir, a.autostart)
		if err != nil {
			a.update(func() {
				a.connecting = false
				a.connOK = false
				a.errMsg = trErr(err)
			})
			return
		}
		h, herr := a.cli.HealthInfo()
		ags, _ := a.cli.Agents()
		ss, lerr := a.cli.ListWorkspaces()
		if lerr != nil {
			a.update(func() {
				a.connecting = false
				a.connOK = false
				a.errMsg = trErr(lerr)
			})
			return
		}

		// 终端优先：若 daemon 里还没有任何工作区，自动在当前目录开一个默认 shell 终端！
		if len(ss) == 0 && herr == nil {
			dir := a.repoDir
			if dir == "" {
				dir = h.Repo
			}
			name := filepath.Base(dir)
			if name == "" || name == "." || name == string(filepath.Separator) {
				name = "shell"
			}
			if created, cerr := a.cli.CreateWorkspace(client.CreateWorkspaceRequest{
				Name: name, Agent: "shell", Kind: "local", Dir: dir,
			}); cerr == nil {
				ss = []client.Workspace{created}
			}
		}

		a.update(func() {
			if ctx.Err() != nil {
				if stopFn != nil {
					stopFn()
				}
				return
			}
			if stopFn != nil {
				a.stopDaemon = stopFn
			}
			a.connecting = false
			a.connOK = true
			a.errMsg = ""
			if herr == nil {
				a.daemonConnected(h)
			}
			if h.Repo != "" {
				a.repoDir = h.Repo
				a.repoIsGit = h.Git
			}
			a.agents = filterVisibleAgents(ags)
			ss = applyWorkspaceOrder(ss, a.workspaceOrder)
			a.workspaces = ss
			a.reconcileLoadedLayout(ss)
			a.syncWorkspaceNotifications(ss)
			a.recordStates(ss, false)
			a.saveLayoutIfChanged()
			a.scanAgentsAsync()
		})
		a.startPolling(ctx)
	}()
}

func (a *app) startPolling(ctx context.Context) {
	refreshCh := make(chan struct{}, 1)
	trigger := func() {
		select {
		case refreshCh <- struct{}{}:
		default:
		}
	}

	// SSE 实时事件流监听：hook / 控制面 / 进程退出在数十毫秒内触发 UI 同步，同时保留 3 秒兜底轮询。
	if !a.skipDial && a.cli != nil {
		go func() {
			for ctx.Err() == nil {
				evCh, err := a.cli.SubscribeEvents(ctx, "")
				if err != nil {
					select {
					case <-ctx.Done():
						return
					case <-time.After(1500 * time.Millisecond):
					}
					continue
				}
				for ev := range evCh {
					if ev.Type == "terminal.created" && ev.WorkspaceID != "" && ev.TerminalID != "" {
						if sp, _ := ev.Data["split"].(string); sp == "horizontal" || sp == "vertical" {
							dir := splitHorizontal
							if sp == "vertical" {
								dir = splitVertical
							}
							wid, tid := ev.WorkspaceID, ev.TerminalID
							a.update(func() {
								if a.pendingSplits == nil {
									a.pendingSplits = map[string]splitDir{}
								}
								a.pendingSplits[termKey(wid, tid)] = dir
							})
						}
					}
					trigger()
				}
				if ctx.Err() != nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(800 * time.Millisecond):
				}
			}
		}()
	}

	doRefresh := func() {
		ss, err := a.cli.ListWorkspaces()
		if a.win == nil {
			return
		}
		mygo.RunOnMain(func() {
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if a.connOK {
					a.connOK = false
					a.errMsg = trErr(err)
					a.win.Invalidate()
				}
				return
			}
			ss = applyWorkspaceOrder(ss, a.workspaceOrder)
			changed := !a.connOK || a.errMsg != "" || !workspacesEqual(a.workspaces, ss)
			a.connOK = true
			a.errMsg = ""
			a.workspaces = ss
			a.workspaceOrder = workspaceIDs(ss)
			if a.selID == "" && len(ss) > 0 {
				a.selID = ss[0].ID
				changed = true
			}
			a.syncWorkspaceNotifications(ss)
			if !a.skipDial && a.cli != nil && a.win.IsFocused() {
				if s := a.selWorkspace(); s != nil && s.UnreadCount > 0 {
					sid := s.ID
					s.UnreadCount = 0
					changed = true
					go func() {
						if updated, mErr := a.cli.MarkWorkspaceRead(sid); mErr == nil {
							a.update(func() { a.upsertWorkspace(updated) })
						}
					}()
				}
			}
			a.recordStates(ss, true)
			a.saveLayoutIfChanged()
			if changed {
				a.win.Invalidate()
			}
		})
	}

	go func() {
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				doRefresh()
			case <-refreshCh:
				doRefresh()
			}
		}
	}()
}

func notifyEqual(a, b *client.WorkspaceNotification) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Title == b.Title && a.Body == b.Body && a.At.Equal(b.At)
}

func intPtrEqual(a, b *int) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func subTasksEqual(a, b []client.ProgramStatus) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ID != y.ID || x.State != y.State || x.Kind != y.Kind || !intPtrEqual(x.Progress, y.Progress) ||
			x.App != y.App || x.Title != y.Title || x.Message != y.Message || !x.UpdatedAt.Equal(y.UpdatedAt) {
			return false
		}
	}
	return true
}

func terminalsEqual(a, b []client.WorkspaceTerminal) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ID != y.ID || x.Role != y.Role || x.Title != y.Title ||
			x.Cwd != y.Cwd || x.Branch != y.Branch || x.Dirty != y.Dirty || x.LiveTitle != y.LiveTitle ||
			x.Alive != y.Alive || x.ExitCode != y.ExitCode || x.Gen != y.Gen || x.Cols != y.Cols || x.Rows != y.Rows ||
			x.AgentState != y.AgentState || x.ActiveCmd != y.ActiveCmd || x.DetectedAgent != y.DetectedAgent ||
			x.StateReason.Source != y.StateReason.Source || x.StateReason.Rule != y.StateReason.Rule || x.StateReason.Detail != y.StateReason.Detail ||
			x.StatusKind != y.StatusKind || !intPtrEqual(x.StatusProgress, y.StatusProgress) || !subTasksEqual(x.SubTasks, y.SubTasks) ||
			x.AgentSessionID != y.AgentSessionID || x.ResumeAgent != y.ResumeAgent || x.Resumed != y.Resumed {
			return false
		}
	}
	return true
}

func workspacesEqual(a, b []client.Workspace) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ID != y.ID || x.Name != y.Name || x.Alive != y.Alive || x.ExitCode != y.ExitCode ||
			x.Epoch != y.Epoch || x.AgentState != y.AgentState || x.ReviewState != y.ReviewState ||
			x.Cwd != y.Cwd || x.Branch != y.Branch || x.BaseBranch != y.BaseBranch || x.RepoRoot != y.RepoRoot ||
			x.Dirty != y.Dirty || x.DiffAdd != y.DiffAdd || x.DiffDel != y.DiffDel || x.DiffFiles != y.DiffFiles ||
			x.StatusText != y.StatusText ||
			x.ActiveCmd != y.ActiveCmd || x.DetectedAgent != y.DetectedAgent ||
			x.StatusKind != y.StatusKind || !intPtrEqual(x.StatusProgress, y.StatusProgress) || !subTasksEqual(x.SubTasks, y.SubTasks) ||
			x.AgentSessionID != y.AgentSessionID || x.ResumeAgent != y.ResumeAgent || x.Resumed != y.Resumed ||
			x.StateReason.Source != y.StateReason.Source || x.StateReason.Rule != y.StateReason.Rule || x.StateReason.Detail != y.StateReason.Detail ||
			x.UnreadCount != y.UnreadCount || !notifyEqual(x.LastNotify, y.LastNotify) ||
			!slices.Equal(x.DirEntries, y.DirEntries) || !slices.Equal(x.Ports, y.Ports) || !terminalsEqual(x.Terminals, y.Terminals) {
			return false
		}
	}
	return true
}

func (a *app) markLocalUnread(sid, title, body string) {
	if s := a.findWorkspace(sid); s != nil {
		s.UnreadCount++
		s.LastNotify = &client.WorkspaceNotification{
			Title: title,
			Body:  body,
			At:    time.Now(),
		}
	}
}

func (a *app) recordStates(ss []client.Workspace, notifyBlocked bool) {
	if a.prevStates == nil {
		a.prevStates = map[string]string{}
	}
	if a.blockedNotify == nil {
		a.blockedNotify = map[string]time.Time{}
	}
	if a.errorNotify == nil {
		a.errorNotify = map[string]time.Time{}
	}
	now := time.Now()
	for _, s := range ss {
		prev := a.prevStates[s.ID]
		if notifyBlocked && s.AgentState == "blocked" && prev != "blocked" {
			if now.Sub(a.blockedNotify[s.ID]) >= blockedCooldown {
				a.blockedNotify[s.ID] = now
				detail := tr("等待确认")
				if s.StateReason.Detail != "" {
					detail = trDaemon(s.StateReason.Detail)
				}
				a.notify(s.Name + tr(" 需要确认：") + detail)
				a.recordNotification(s.ID, "", s.Name, detail, now)
				a.sendDesktopNotification(s.ID, s.Name, detail)
				if s.ID != a.selID {
					a.markLocalUnread(s.ID, s.Name, detail)
					if !a.skipDial && a.cli != nil {
						sid, sName := s.ID, s.Name
						go func() {
							if updated, err := a.cli.NotifyWorkspace(sid, sName, detail); err == nil {
								a.update(func() { a.upsertWorkspace(updated) })
							}
						}()
					}
				}
			}
		} else if notifyBlocked && s.AgentState == "error" && prev != "error" {
			if now.Sub(a.errorNotify[s.ID]) >= blockedCooldown {
				a.errorNotify[s.ID] = now
				detail := tr("执行出错")
				if s.StateReason.Detail != "" {
					detail = trDaemon(s.StateReason.Detail)
				}
				a.notify(s.Name + tr(" 执行出错：") + detail)
				a.recordNotification(s.ID, "", s.Name, detail, now)
				a.sendDesktopNotification(s.ID, s.Name, detail)
			}
		}
		a.prevStates[s.ID] = s.AgentState
	}
}

// quickNewWorkspace 零弹窗在当前聚焦窗格目录直接秒开一个新的本地 Shell 工作区（⌘N）。
func (a *app) quickNewWorkspace() {
	if !a.connOK || a.cli == nil || a.skipDial {
		return
	}
	dir := a.repoDir
	if cur := a.selWorkspace(); cur != nil {
		if d := a.paneLiveDir(cur, ""); d != "" {
			dir = d
		}
	}
	go func() {
		s, err := a.cli.CreateWorkspace(client.CreateWorkspaceRequest{
			Agent: "shell",
			Kind:  "local",
			Dir:   dir,
		})
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("新建工作区失败"), err)
				return
			}
			a.upsertWorkspace(s)
			a.selectWorkspace(s.ID)
		})
	}()
}

type attentionTarget struct {
	wid      string
	tid      string
	priority int
	notifyAt time.Time
	wsIdx    int
	termIdx  int
}

func (a *app) attentionTargets() []attentionTarget {
	var out []attentionTarget
	for wi := range a.workspaces {
		s := &a.workspaces[wi]
		hasMatchedTerm := false
		for ti := range s.Terminals {
			tm := &s.Terminals[ti]
			prio := 0
			switch tm.AgentState {
			case "blocked":
				prio = 4
			case "error":
				prio = 3
			case "done":
				prio = 1
			}
			if prio > 0 {
				var nt time.Time
				if s.LastNotify != nil {
					nt = s.LastNotify.At
				}
				out = append(out, attentionTarget{
					wid: s.ID, tid: tm.ID, priority: prio, notifyAt: nt, wsIdx: wi, termIdx: ti,
				})
				hasMatchedTerm = true
			}
		}
		if s.UnreadCount > 0 {
			tid := "agent"
			if len(s.Terminals) > 0 {
				tid = s.Terminals[0].ID
			}
			var nt time.Time
			if s.LastNotify != nil {
				nt = s.LastNotify.At
			}
			out = append(out, attentionTarget{
				wid: s.ID, tid: tid, priority: 2, notifyAt: nt, wsIdx: wi, termIdx: 0,
			})
		} else if !hasMatchedTerm {
			prio := 0
			switch s.AgentState {
			case "blocked":
				prio = 4
			case "error":
				prio = 3
			case "done":
				prio = 1
			}
			if prio > 0 {
				tid := "agent"
				if len(s.Terminals) > 0 {
					tid = s.Terminals[0].ID
				}
				out = append(out, attentionTarget{
					wid: s.ID, tid: tid, priority: prio, wsIdx: wi, termIdx: 0,
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].priority != out[j].priority {
			return out[i].priority > out[j].priority
		}
		if !out[i].notifyAt.Equal(out[j].notifyAt) {
			return out[i].notifyAt.After(out[j].notifyAt)
		}
		if out[i].wsIdx != out[j].wsIdx {
			return out[i].wsIdx < out[j].wsIdx
		}
		return out[i].termIdx < out[j].termIdx
	})
	return out
}

// jumpToLatestUnread（Attention Cycle，⇧⌘U）按 blocked > error > unread > done 优先级循环定位需要处理的窗格。
func (a *app) jumpToLatestUnread() {
	targets := a.attentionTargets()
	if len(targets) == 0 {
		a.notify(tr("当前没有待确认、报错、未读或刚完成的工作区"))
		return
	}

	curTID := ""
	if cur := a.selWorkspace(); cur != nil {
		su := a.workspaceViewState(cur)
		curTID = su.activeTID()
	}

	pick := 0
	for i, tg := range targets {
		if tg.wid == a.selID && (curTID == "" || tg.tid == curTID) {
			pick = (i + 1) % len(targets)
			break
		}
	}
	if pick == 0 && targets[0].wid == a.selID && len(targets) > 1 {
		for i, tg := range targets {
			if tg.wid == a.selID {
				pick = (i + 1) % len(targets)
				break
			}
		}
	}

	chosen := targets[pick]
	a.selectWorkspace(chosen.wid)
	if s := a.findWorkspace(chosen.wid); s != nil && chosen.tid != "" {
		su := a.workspaceViewState(s)
		if leaf := su.findLeafByTID(chosen.tid); leaf != nil {
			leaf.activeTID = chosen.tid
			su.focusedPaneID = leaf.id
			if su.zoomedPaneID != "" && su.zoomedPaneID != leaf.id {
				su.zoomedPaneID = ""
			}
			a.saveLayoutIfChanged()
		}
	}
}

func (a *app) openRename(sid string) {
	s := a.findWorkspace(sid)
	if s == nil {
		return
	}
	a.renameSID = s.ID
	a.renameName = s.Name
	a.renameErr = ""
	a.renameOpen = true
}

func (a *app) openRenameCurrent() {
	if s := a.selWorkspace(); s != nil {
		a.openRename(s.ID)
	}
}

func (a *app) renameModal(c *ui.Context, t *ui.Theme) {
	pal := a.dialogPalette()
	winW, winH := c.Size()
	maxW := max(float32(320), winW-40)
	maxH := max(float32(280), winH-40)
	shadowAlpha := float32(0.45)
	if !pal.Dark {
		shadowAlpha = 0.20
	}
	ui.Modal(c, &a.renameOpen, func() {
		ui.Row(c).FillWidth().Padding(14, 18, 12, 18).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, tr("重命名工作区")).FontSize(15).FontWeight(uiWeightSemibold).Grow(1)
			iconButton(c, "rn-close", iconClose, 12, 24, 24, tr("关闭"), tr("关闭 (Esc)"),
				t.TextMuted, ui.Transparent, false, func() { a.renameOpen = false })
		})
		ui.Column(c).FillWidth().Padding(14, 18, 14, 18).Gap(10).Children(func() {
			in := ui.TextInput(c.Key("rn-name"), &a.renameName).
				Placeholder(tr("输入工作区名称…")).AutoFocus().FillWidth()
			if in.Submitted() {
				a.submitRename()
			}
			if a.renameErr != "" {
				ui.Text(c, a.renameErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
			}
		})
		ui.Row(c).FillWidth().Padding(10, 18, 12, 18).Gap(8).Justify(ui.End).
			Background(ui.Hex(pal.SidebarBg)).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			ui.Button(c.Key("rn-cancel"), tr("取消")).OnClick(func() {
				a.renameOpen = false
			})
			ui.PrimaryButton(c.Key("rn-save"), tr("保存")).
				Disabled(strings.TrimSpace(a.renameName) == "").
				OnClick(a.submitRename)
		})
	}).Padding(0).Gap(0).Width(min(420, maxW)).MaxWidth(maxW).MaxHeight(maxH).
		Background(ui.Hex(pal.Surface)).Border(1, ui.Hex(pal.BorderStrong)).
		Radius(radiusLg).Clip().NoShadow().Shadow(0, 18, 42, 0, ui.RGBA(0, 0, 0, shadowAlpha))
}

func (a *app) submitRename() {
	name := strings.TrimSpace(a.renameName)
	if name == "" {
		a.renameErr = tr("工作区名称不能为空")
		return
	}
	sid := a.renameSID
	if a.skipDial || a.cli == nil {
		if s := a.findWorkspace(sid); s != nil {
			s.Name = name
		}
		a.renameOpen = false
		return
	}
	go func() {
		updated, err := a.cli.RenameWorkspace(sid, name)
		a.update(func() {
			if err != nil {
				a.renameErr = trErr(err)
				return
			}
			a.renameOpen = false
			a.renameErr = ""
			a.upsertWorkspace(updated)
		})
	}()
}

func (a *app) renameWorkspaceInline(sid, rawName string) {
	name := strings.TrimSpace(rawName)
	if name == "" {
		return
	}
	s := a.findWorkspace(sid)
	if s == nil || s.Name == name {
		return
	}
	prev := s.Name
	s.Name = name
	if a.skipDial || a.cli == nil {
		return
	}
	go func() {
		updated, err := a.cli.RenameWorkspace(sid, name)
		a.update(func() {
			if err != nil {
				if cur := a.findWorkspace(sid); cur != nil && cur.Name == name {
					cur.Name = prev
				}
				a.notifyErr(tr("重命名失败"), err)
				return
			}
			a.upsertWorkspace(updated)
		})
	}()
}

func (a *app) totalUnread() int {
	n := 0
	for i := range a.workspaces {
		if a.workspaces[i].UnreadCount > 0 {
			n++
		}
	}
	return n
}

func liveWorkspaceDir(s *client.Workspace) string {
	if s == nil {
		return ""
	}
	if s.Cwd != "" {
		return s.Cwd
	}
	return s.Dir
}

func (a *app) shortHomePath(p string) string {
	return a.shortPathN(p, 38)
}

func (a *app) shortPathN(p string, maxLen int) string {
	if p == "" {
		return ""
	}
	home := a.homeDir
	if home == "" {
		home, _ = os.UserHomeDir()
		a.homeDir = home
	}
	if home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			p = "~" + p[len(home):]
		}
	}
	if maxLen <= 1 {
		return p
	}
	rs := []rune(p)
	if len(rs) <= maxLen {
		return p
	}
	return "…" + string(rs[len(rs)-maxLen+1:])
}

func formatPortsCompact(ports []int) string {
	if len(ports) == 0 {
		return ""
	}
	limit := len(ports)
	if limit > 3 {
		limit = 3
	}
	var parts []string
	for i := 0; i < limit; i++ {
		parts = append(parts, fmt.Sprintf(":%d", ports[i]))
	}
	if len(ports) > 3 {
		parts = append(parts, fmt.Sprintf("+%d", len(ports)-3))
	}
	return strings.Join(parts, " ")
}

func latestNotifyLine(s *client.Workspace) string {
	if s == nil || s.LastNotify == nil {
		return ""
	}
	title := strings.TrimSpace(s.LastNotify.Title)
	body := strings.TrimSpace(s.LastNotify.Body)
	msg := body
	if title != "" && body != "" && title != s.Name {
		msg = title + ": " + body
	} else if msg == "" {
		msg = title
	}
	if msg == "" {
		return ""
	}
	return "🔔 " + shortenTabTitle(msg, 30)
}

func (a *app) act(okMsg, failLabel string, fn func() error) {
	go func() {
		err := fn()
		a.update(func() {
			if err != nil {
				a.notifyErr(failLabel+tr("失败"), err)
			} else if okMsg != "" {
				a.notify(okMsg)
			}
		})
	}()
}

func (a *app) archiveWorkspace(sid string) {
	a.archiveWorkspaceWithFeedback(sid, true)
}

func (a *app) archiveWorkspaceQuiet(sid string) {
	a.archiveWorkspaceWithFeedback(sid, false)
}

func (a *app) openDirtyArchiveAlert(sid, detail string) {
	label := sid
	if s := a.findWorkspace(sid); s != nil {
		if s.Name != "" {
			label = s.Name
		}
		if s.Branch != "" {
			label += " (" + s.Branch + ")"
		}
	}
	msg := trf("工作区「%s」的 Worktree 仍有未提交改动，为避免丢失代码已阻止归档。", label)
	if d := strings.TrimSpace(detail); d != "" {
		msg += "\n\n" + d
	}
	msg += tr("\n\n可以先在 Diff 评审里提交或清理改动再归档；也可以只关闭工作区：Worktree 目录、分支和里面的改动都原样留在磁盘上，之后能当本地目录重新打开。")
	a.dirtyArchiveWID = sid
	a.dirtyArchiveMsg = msg
	a.dirtyArchiveOpen = true
}

// closeWorkspaceKeepingWorktree 关闭工作区但保留它的 Worktree 目录（脏 Worktree 归档被拒后的选择）。
func (a *app) closeWorkspaceKeepingWorktree(sid string) {
	if sid == "" {
		return
	}
	dir := ""
	if s := a.findWorkspace(sid); s != nil {
		dir = a.shortHomePath(s.Dir)
	}
	done := func() {
		a.removeWorkspaceLocal(sid)
		a.notify(trf("已关闭工作区，Worktree 保留在 %s", dir))
	}
	if a.skipDial || a.cli == nil {
		done()
		return
	}
	go func() {
		err := a.cli.CloseWorkspaceKeepingWorktree(sid)
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("关闭工作区失败"), err)
				return
			}
			done()
		})
	}()
}

func (a *app) archiveWorkspaceWithFeedback(sid string, showToast bool) {
	if sid == "" {
		return
	}
	if a.skipDial || a.cli == nil {
		a.removeWorkspaceLocal(sid)
		if showToast {
			a.notify(tr("已关闭工作区"))
		}
		return
	}
	go func() {
		err := a.cli.ArchiveWorkspace(sid)
		a.update(func() {
			if err != nil {
				var de *client.DirtyWorktreeError
				if errors.As(err, &de) {
					a.openDirtyArchiveAlert(sid, trErr(de))
					return
				}
				if showToast {
					a.notifyErr(tr("归档失败"), err)
				}
				return
			}
			a.removeWorkspaceLocal(sid)
			if showToast {
				a.notify(tr("已关闭工作区"))
			}
		})
	}()
}

func (a *app) refreshAll() {
	if !a.connOK {
		a.connect()
		return
	}
	a.act(tr("已刷新"), tr("刷新 "), func() error {
		ss, err := a.cli.ListWorkspaces()
		if err != nil {
			return err
		}
		ags, _ := a.cli.Agents()
		a.update(func() {
			ss = applyWorkspaceOrder(ss, a.workspaceOrder)
			a.workspaces = ss
			a.workspaceOrder = workspaceIDs(ss)
			if len(ags) > 0 {
				a.agents = filterVisibleAgents(ags)
			}
			if s := a.selWorkspace(); s != nil && a.hasDiffTab(s.ID) {
				a.invalidateDiff(s.ID)
			}
		})
		return nil
	})
}

// ── 品牌标记：终端提示符 > + 蜜色蜂巢格子 ──
//
// 标记把“prompt 进入一个工作区”画成一个符号：薄荷色 > 是终端提示符，
// 蜂蜜色六边形是等待被点亮的蜂巢工作格（也是跟随提示符的光标）。
// resources/logo-dark.svg 为同一份矢量源，App 内直接复用，避免手绘漂移。
//
//go:embed resources/logo-dark.svg
var brandMarkSVG []byte

//go:embed resources/logo.svg
var brandMarkLightSVG []byte

var (
	brandMark      = ui.MustParseSVG(brandMarkSVG)
	brandMarkLight = ui.MustParseSVG(brandMarkLightSVG)
)

func logoMark(c *ui.Context, size float32) {
	img := brandMark
	if t := c.Theme(); t != nil && !t.Dark {
		img = brandMarkLight
	}
	ui.Image(c, img).Size(size, size)
}

func svgIcon(shapes string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round">` + shapes + `</svg>`))
}

type uiIcon struct {
	sf  string
	svg *ui.SVG
}

var (
	svgSidebar      = svgIcon(`<rect x="1.5" y="2.5" width="13" height="11" rx="2"/><path d="M5.5 2.5v11"/>`)
	svgPlus         = svgIcon(`<path d="M8 3.2v9.6M3.2 8h9.6"/>`)
	svgBell         = svgIcon(`<path d="M11.8 6.5a3.8 3.8 0 1 0-7.6 0c0 4-1.7 5.2-1.7 5.2h11s-1.7-1.2-1.7-5.2"/><path d="M6.7 13.3a1.5 1.5 0 0 0 2.6 0"/>`)
	svgSplitRight   = svgIcon(`<rect x="1.5" y="2.5" width="13" height="11" rx="2"/><path d="M8 2.5v11"/>`)
	svgSplitDown    = svgIcon(`<rect x="1.5" y="2.5" width="13" height="11" rx="2"/><path d="M1.5 8h13"/>`)
	svgClose        = svgIcon(`<path d="M4.2 4.2l7.6 7.6M11.8 4.2l-7.6 7.6"/>`)
	svgRefresh      = svgIcon(`<path d="M13 8a5 5 0 1 1-1.46-3.54L13 6"/><path d="M13 2.5V6H9.5"/>`)
	svgFolder       = svgIcon(`<path d="M2 4.5A1.5 1.5 0 0 1 3.5 3h3l1.5 1.5h4.5A1.5 1.5 0 0 1 14 6v5.5A1.5 1.5 0 0 1 12.5 13h-9A1.5 1.5 0 0 1 2 11.5z"/>`)
	svgGroup        = svgIcon(`<rect x="2" y="2.5" width="12" height="4" rx="1"/><rect x="2" y="9.5" width="12" height="4" rx="1"/>`)
	svgDocText      = svgIcon(`<path d="M4 2.5h5.5L12.5 5.5v8a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1v-10a1 1 0 0 1 1-1z"/><path d="M9.5 2.5v3h3"/><path d="M5.5 8.5h5M5.5 11h3.5"/>`)
	svgChevronUp    = svgIcon(`<path d="M4 10l4-4 4 4"/>`)
	svgChevronDown  = svgIcon(`<path d="M4 6l4 4 4-4"/>`)
	svgTree         = svgIcon(`<path d="M3 4h10M5.5 8h7.5M5.5 12h7.5M3 4v8"/>`)
	svgPreview      = svgIcon(`<path d="M2 8s2.5-4 6-4 6 4 6 4-2.5 4-6 4-6-4-6-4z"/><circle cx="8" cy="8" r="1.8"/>`)
	svgGlobe        = svgIcon(`<circle cx="8" cy="8" r="6"/><path d="M2 8h12M8 2a9 9 0 0 1 0 12M8 2a9 9 0 0 0 0 12"/>`)
	svgChevronLeft  = svgIcon(`<path d="M10 4L6 8l4 4"/>`)
	svgChevronRight = svgIcon(`<path d="M6 4l4 4-4 4"/>`)
	svgExternal     = svgIcon(`<path d="M9.5 2.5h4v4M13.5 2.5L7.5 8.5M12 9v3.5a1 1 0 0 1-1 1H3.5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1H7"/>`)
	svgGear         = svgIcon(`<circle cx="8" cy="8" r="2.2"/><path d="M8 2.2v1.3M8 12.5v1.3M3.9 3.9l.9.9M11.2 11.2l.9.9M2.2 8h1.3M12.5 8h1.3M3.9 12.1l.9-.9M11.2 4.8l.9-.9"/>`)
	svgGitDiff      = svgIcon(`<path d="M5 4.2v4.6M2.7 6.5h4.6M2.7 11.5h4.6M10.5 3.5v9M13.5 5.5l-3 2.5 3 2.5"/>`)

	iconSidebar      = uiIcon{sf: "sidebar.left", svg: svgSidebar}
	iconPlus         = uiIcon{sf: "plus", svg: svgPlus}
	iconBell         = uiIcon{sf: "bell", svg: svgBell}
	iconBellBadge    = uiIcon{sf: "bell.badge", svg: svgBell}
	iconSplitRight   = uiIcon{sf: "rectangle.split.2x1", svg: svgSplitRight}
	iconSplitDown    = uiIcon{sf: "rectangle.split.1x2", svg: svgSplitDown}
	iconClose        = uiIcon{sf: "xmark", svg: svgClose}
	iconRefresh      = uiIcon{sf: "arrow.clockwise", svg: svgRefresh}
	iconFolder       = uiIcon{sf: "folder.fill", svg: svgFolder}
	iconGroup        = uiIcon{sf: "square.stack.3d.up", svg: svgGroup}
	iconDocText      = uiIcon{sf: "doc.text", svg: svgDocText}
	iconChevronUp    = uiIcon{sf: "chevron.up", svg: svgChevronUp}
	iconChevronDown  = uiIcon{sf: "chevron.down", svg: svgChevronDown}
	iconTree         = uiIcon{sf: "list.bullet.indent", svg: svgTree}
	iconPreview      = uiIcon{sf: "eye", svg: svgPreview}
	iconGlobe        = uiIcon{sf: "globe", svg: svgGlobe}
	iconChevronLeft  = uiIcon{sf: "chevron.left", svg: svgChevronLeft}
	iconChevronRight = uiIcon{sf: "chevron.right", svg: svgChevronRight}
	iconExternal     = uiIcon{sf: "arrow.up.right.square", svg: svgExternal}
	iconGear         = uiIcon{sf: "gearshape", svg: svgGear}
	iconGitDiff      = uiIcon{sf: "plus.forwardslash.minus", svg: svgGitDiff}
)

func renderUIIcon(c *ui.Context, ic uiIcon, size float32, col ui.Color) {
	sfsymbols.Symbol(c, ic.sf).Size(size).Color(col).Weight(sfsymbols.Medium).Fallback(ic.svg)
}

func iconButton(c *ui.Context, key string, ic uiIcon, iconSize, w, h float32, label, tip string, fg, bg ui.Color, disabled bool, onClick func()) ui.Element {
	btn := ui.ButtonBase(c.Key(key)).Size(w, h).Radius(radiusSm).Center().TextColor(fg).Label(label).Tooltip(tip)
	if disabled {
		btn.Disabled(true)
	}
	if bg != ui.Transparent {
		btn.Background(bg)
	} else if !disabled && btn.Hovered() {
		if th := c.Theme(); th != nil {
			btn.Background(th.SurfaceHover)
		}
	}
	btn.Children(func() { renderUIIcon(c, ic, iconSize, fg) })
	if btn.Clicked() {
		onClick()
	}
	return btn
}

// ── 主视图 ──

func (a *app) view(c *ui.Context) {
	a.runPendingUpdates()
	isDark := a.resolveDarkMode(c)
	t := parallelThemeFor(isDark)
	c.SetTheme(t)

	a.leftSize = clampSidebarWidth(a.leftSize)

	// 在 UI 主线程安全排空异步入队的 Toast。
	for _, toast := range a.pendingToasts {
		c.AddToast(toast)
	}
	a.pendingToasts = a.pendingToasts[:0]

	// 二次确认到期自动复位（c.Now/c.After 驱动，兼容 Tester 虚拟时钟）。
	if a.confirmMerge && !a.confirmUntil.IsZero() {
		if rem := a.confirmUntil.Sub(c.Now()); rem <= 0 {
			a.clearConfirm()
		} else {
			c.After(rem)
		}
	}

	a.registerShortcuts(c)

	// 主窗口跟随终端配色方案，下面的弹窗跟随外观主题（t）。
	mt := a.mainTheme(t)
	ui.Themed(c, mt).Fill().Children(func() {
		if a.sidebarOpen {
			sp := ui.Split(c.Key("main-split"), &a.leftSize,
				func() { a.sidebar(c, mt) },
				func() { a.rightColumn(c, mt) },
			).SplitReset(sidebarDefaultWidth).Fill()
			if sp.Changed() {
				a.leftSize = clampSidebarWidth(a.leftSize)
				a.saveLayoutIfChanged()
			}
		} else {
			a.rightColumn(c, mt)
		}
	})

	if a.createOpen {
		a.newWorkspaceModal(c, t)
	}
	if a.renameOpen {
		a.renameModal(c, t)
	}
	if a.paletteOpen {
		a.commandPaletteModal(c, t)
	}
	if a.fontOpen {
		a.fontSettingsModal(c, t)
	}
	if a.prModalOpen {
		a.prCreateModal(c, t)
	}

	a.daemonUpgradeDialog(c)

	switch ui.AlertDialog(c, &a.dirtyArchiveOpen,
		tr("Worktree 有未提交改动，无法归档"),
		a.dirtyArchiveMsg,
		tr("取消"), tr("查看 Diff 评审"), tr("仅关闭，保留 Worktree"),
	) {
	case 2:
		wid := a.dirtyArchiveWID
		a.dirtyArchiveWID = ""
		a.dirtyArchiveMsg = ""
		a.closeWorkspaceKeepingWorktree(wid)
	case 1:
		wid := a.dirtyArchiveWID
		a.dirtyArchiveWID = ""
		a.dirtyArchiveMsg = ""
		if wid != "" && a.findWorkspace(wid) != nil {
			a.selectWorkspace(wid)
			a.invalidateDiff(wid)
			a.openDiffTab(wid)
		}
	case 0, ui.AlertDismissed:
		a.dirtyArchiveWID = ""
		a.dirtyArchiveMsg = ""
	}
}

func (a *app) registerShortcuts(c *ui.Context) {
	c.OnWindowShortcut(ui.Cmd, ui.KeyB, func() {
		a.sidebarOpen = !a.sidebarOpen
		a.saveLayoutIfChanged()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyComma, func() {
		a.openFontModal()
	})
	// ⌘= / ⌘- / ⌘0 是菜单项的快捷键，macOS 会先交给菜单，这里不重复绑。
	// 带 Shift 的 ⌘+ 菜单项表达不了（一个菜单项只有一个快捷键），以前靠终端组件自己的
	// 按键绑定；现在组件的缩放不接了（见 onTerminalZoom），所以单独绑这一个。
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyEqual, func() {
		a.applyTermZoom(terminal.Zoom{Steps: 1})
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyP, func() {
		a.openCommandPalette()
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyP, func() {
		a.openCommandPalette()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyD, func() {
		a.splitFocusedPane(splitHorizontal)
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyD, func() {
		a.splitFocusedPane(splitVertical)
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyEnter, func() {
		a.togglePaneZoom()
	})
	c.OnWindowShortcut(ui.Alt|ui.Cmd, ui.KeyLeft, func() {
		a.focusPaneDirection(-1, 0)
	})
	c.OnWindowShortcut(ui.Alt|ui.Cmd, ui.KeyRight, func() {
		a.focusPaneDirection(1, 0)
	})
	c.OnWindowShortcut(ui.Alt|ui.Cmd, ui.KeyUp, func() {
		a.focusPaneDirection(0, -1)
	})
	c.OnWindowShortcut(ui.Alt|ui.Cmd, ui.KeyDown, func() {
		a.focusPaneDirection(0, 1)
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyG, func() {
		a.toggleDiffTab()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyN, func() {
		a.quickNewWorkspace()
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyN, func() {
		a.openCreate()
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyU, func() {
		a.jumpToLatestUnread()
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyR, func() {
		a.openRenameCurrent()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyT, func() {
		if s := a.selWorkspace(); s != nil {
			a.addShellTab(s.ID)
		}
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyW, func() {
		a.closeActivePaneOrTab()
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyBracketLeft, func() {
		a.switchTabDelta(-1)
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyBracketRight, func() {
		a.switchTabDelta(1)
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyBracketLeft, func() {
		a.focusPaneDelta(-1)
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyBracketRight, func() {
		a.focusPaneDelta(1)
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyBackslash, func() {
		a.splitFocusedPane(splitHorizontal)
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyBackslash, func() {
		a.splitFocusedPane(splitVertical)
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyR, func() {
		a.refreshAll()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyF, func() {
		if a.activeTerminal() != nil {
			a.termFinding = true
		} else if pt := a.activePanelTab(); pt != nil {
			switch pt.Kind {
			case panelTabDiff:
				if s := a.selWorkspace(); s != nil {
					if path := a.diffFile[s.ID]; path != "" {
						if pd := a.diffStates[s.ID+"\x00"+path]; pd != nil && pd.state != nil {
							pd.state.Run(editor.Find)
						}
					}
				}
			case panelTabFile:
				if pt.FileIsMD && pt.FileMDMode == 0 {
					pt.FileMDMode = 1
				}
				if pt.FileEditor != nil {
					pt.FileEditor.Run(editor.Find)
				}
			}
		}
	})
	for i := range 9 {
		idx := i
		c.OnWindowShortcut(ui.Cmd, ui.Key1+ui.Key(idx), func() {
			if idx < len(a.workspaces) {
				a.selectWorkspace(a.workspaces[idx].ID)
			}
		})
	}
}

func (a *app) titleBarQuickControls(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	sbBg := ui.Transparent
	sbFg := t.TextMuted
	if a.sidebarOpen {
		sbBg = ui.Hex(pal.SurfaceHov)
		sbFg = ui.Hex(pal.Text)
	}
	iconButton(c, "tb-sidebar", iconSidebar, 14, 26, 26, tr("切换工作区栏"), tr("展开/收起工作区栏 ⌘B"),
		sbFg, sbBg, false, func() {
			a.sidebarOpen = !a.sidebarOpen
			a.saveLayoutIfChanged()
		})

	if a.sidebarOpen {
		grpBg := ui.Transparent
		grpFg := t.TextMuted
		if a.sidebarGrouped {
			grpBg = ui.Hex(pal.SurfaceHov)
			grpFg = ui.Hex(pal.Accent)
		}
		iconButton(c, "tb-repo-group", iconGroup, 13, 26, 26, tr("按仓库分组"), tr("切换侧栏平铺 / 按仓库分组"),
			grpFg, grpBg, false, a.toggleSidebarGrouped)
	}

	iconButton(c, "tb-new", iconPlus, 14, 26, 26, tr("新建工作区"), tr("秒开新终端工作区 ⌘N"),
		t.TextMuted, ui.Transparent, !a.connOK, a.quickNewWorkspace)

	unread := a.totalUnread()
	var bellEl ui.Element
	if unread == 0 {
		bellEl = iconButton(c, "tb-unread", iconBell, 14, 26, 26, tr("通知历史"), tr("查看通知历史（⇧⌘U 跳到未读）"),
			t.TextMuted, ui.Transparent, false, func() { a.notifyOpen = !a.notifyOpen })
	} else {
		bellBtn := ui.ButtonBase(c.Key("tb-unread")).Height(26).Padding(0, 8, 0, 7).Gap(4).Radius(radiusSm).Center().
			Background(ui.Hex(pal.NotifyBg)).TextColor(ui.Hex(pal.Notify)).
			Label(fmt.Sprintf("🔔 %d", unread)).Tooltip(tr("查看通知历史（⇧⌘U 跳到未读）"))
		bellBtn.Children(func() {
			renderUIIcon(c, iconBellBadge, 13, ui.Hex(pal.Notify))
			ui.Textf(c, "%d", unread).FontSize(11).FontWeight(uiWeightSemibold).FontFeatures("tnum")
		})
		if bellBtn.Clicked() {
			a.notifyOpen = !a.notifyOpen
		}
		bellEl = bellBtn
	}
	ui.Popover(c, bellEl, &a.notifyOpen, func() {
		a.notifyPopoverContent(c, t)
	})
}

func (a *app) rightColumn(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	cur := a.selWorkspace()
	ui.Column(c).Fill().Background(ui.Hex(pal.Bg)).Children(func() {
		// 非终端状态且侧栏收起时，保留透明顶栏用于避让红绿灯、拖拽窗口和展开侧栏；
		// 进入终端后顶部高度全部交给终端标签栏（38px，与左侧栏红绿灯行齐平）。
		if (!a.connOK || cur == nil) && !a.sidebarOpen {
			bar := c.TitleBar()
			leftPad := float32(12)
			if bar.Left > 0 {
				leftPad = bar.Left + 8
			}
			ui.Row(c).FillWidth().Height(titleBarHeight).Shrink(0).
				Padding(0, 12, 0, leftPad).Gap(8).AlignItems(ui.Center).
				DragWindow().Children(func() {
				a.titleBarQuickControls(c, t)
			})
		}

		ui.Box(c).Grow(1).FillWidth().Children(func() {
			a.mainArea(c, t)
		})
	})
}

func (a *app) sidebar(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	bar := c.TitleBar()
	leftPad := float32(10)
	if bar.Left > 0 {
		leftPad = bar.Left + 8
	}

	ui.Column(c).FillHeight().Background(ui.Hex(pal.SidebarBg)).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).Children(func() {
		// 统一窗口顶部左半边：红绿灯安全区 + 极简图标按钮
		ui.Row(c).FillWidth().Height(titleBarHeight).Shrink(0).
			Padding(0, 8, 0, leftPad).Gap(4).AlignItems(ui.Center).
			DragWindow().Children(func() {
			ui.Spacer(c)
			a.titleBarQuickControls(c, t)
		})

		if len(a.workspaces) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				if a.connecting {
					ui.Spinner(c)
					ui.Text(c, tr("启动工作区中…")).FontSize(12).TextColor(t.TextMuted)
				} else {
					ui.Text(c, tr("暂无工作区")).FontSize(13).TextColor(t.TextMuted)
					ui.Button(c.Key("sb-empty-new"), tr("＋ 新建工作区")).Height(28).
						Disabled(!a.connOK).OnClick(a.quickNewWorkspace)
					if len(a.savedSessions) > 0 {
						ui.Button(c.Key("sb-empty-restore"), trf("↺ 恢复上次会话 (%d)", len(a.savedSessions))).Height(28).
							Disabled(!a.connOK || a.restoringSession).OnClick(a.restoreSavedSessionAction)
					}
				}
			})
		} else if a.sidebarGrouped {
			rows := buildGroupedSidebarRows(a.workspaces, a.collapsedRepos)
			a.groupedSelRow = -1
			for i, item := range rows {
				if !item.isHeader && a.workspaces[item.wsIdx].ID == a.selID {
					a.groupedSelRow = i
					break
				}
			}
			a.groupedListSt.Selected = &a.groupedSelRow
			a.groupedListSt.Header = func(i int) bool {
				return i >= 0 && i < len(rows) && rows[i].isHeader
			}
			a.groupedListSt.Key = func(i int) any {
				if i < 0 || i >= len(rows) {
					return nil
				}
				if rows[i].isHeader {
					return "hdr:" + rows[i].group.key
				}
				return "ws:" + a.workspaces[rows[i].wsIdx].ID
			}
			a.groupedListSt.Label = func(i int) string {
				if i < 0 || i >= len(rows) {
					return ""
				}
				if rows[i].isHeader {
					return rows[i].group.label
				}
				return a.workspaces[rows[i].wsIdx].Name
			}

			list := ui.List(c.Key("workspace-grouped-list"), &a.groupedListSt, len(rows)).
				Grow(1).FillWidth().Padding(4, 8, 4, 8).Gap(2).
				Rows(func(row ui.ListRow) {
					item := rows[row.Index]
					if item.isHeader {
						a.repoGroupHeaderRow(row.Context, t, item.group)
						return
					}
					a.workspaceRow(row, t, &a.workspaces[item.wsIdx])
				})

			if list.Changed() && a.groupedSelRow >= 0 && a.groupedSelRow < len(rows) && !rows[a.groupedSelRow].isHeader {
				a.selectWorkspace(a.workspaces[rows[a.groupedSelRow].wsIdx].ID)
			}
		} else {
			a.selRow = -1
			for i, s := range a.workspaces {
				if s.ID == a.selID {
					a.selRow = i
					break
				}
			}
			a.listSt.Selected = &a.selRow
			a.listSt.Key = func(i int) any { return a.workspaces[i].ID }
			a.listSt.Label = func(i int) string { return a.workspaces[i].Name }
			a.listSt.Reorder = func(rows []int, to int) {
				a.workspaces = moveWorkspaces(a.workspaces, rows, to)
				a.workspaceOrder = workspaceIDs(a.workspaces)
				a.saveLayoutIfChanged()
			}

			list := ui.List(c.Key("workspace-list"), &a.listSt, len(a.workspaces)).
				Grow(1).FillWidth().Padding(4, 8, 4, 8).Gap(2).
				Rows(func(row ui.ListRow) {
					a.workspaceRow(row, t, &a.workspaces[row.Index])
				})

			if list.Changed() && a.selRow >= 0 && a.selRow < len(a.workspaces) {
				a.selectWorkspace(a.workspaces[a.selRow].ID)
			}
		}

		// 极简底栏：按需 Worktree SplitButton + daemon 状态点 + 刷新
		ui.Row(c).FillWidth().Height(32).Padding(0, 8, 2, 8).Gap(6).AlignItems(ui.Center).Children(func() {
			wtBtn := ui.SplitButton(c.Key("sb-new-wt"), "＋ Worktree")
			wtBtn.Group.Height(24).Radius(radiusSm).Disabled(!a.connOK)
			wtBtn.Button.FontSize(11).TextColor(t.TextMuted).Padding(0, 8, 0, 8).
				Tooltip(tr("新建 Worktree / Agent 工作区 ⇧⌘N"))
			wtBtn.Arrow.Label(tr("新建工作区选项")).Padding(0, 5, 0, 5).Tooltip(tr("选择新建工作区方式"))
			wtBtn.Arrow.PopoverMenuButton(func(m *ui.Menu) {
				if m.Item(tr("新建本地终端 (⌘N)")).Chosen() {
					a.quickNewWorkspace()
				}
				if m.Item(tr("新建 Worktree / Agent… (⇧⌘N)")).Chosen() {
					a.openCreate()
				}
				var availAgents []client.Agent
				for _, ag := range a.visibleSelectableAgents() {
					if ag.Available && ag.Name != "" && ag.Name != "shell" && !strings.EqualFold(strings.TrimSpace(ag.Name), "demo") {
						availAgents = append(availAgents, ag)
					}
				}
				if len(availAgents) > 0 {
					m.Separator()
					for _, ag := range availAgents {
						name := ag.Name
						if m.Item(tr("新建 ") + name + tr(" 工作区…")).Chosen() {
							a.openCreateWithAgent(name)
						}
					}
				}
				m.Separator()
				if m.Item(tr("管理 Agent 接入…")).Chosen() {
					a.openAgentSettingsModal()
				}
			}, ui.PopoverMenuButtonOptions{At: ui.AnchorTopStart, Self: ui.AnchorBottomStart})
			if wtBtn.Button.Clicked() {
				a.openCreate()
			}
			ui.Spacer(c)

			dotCol := ui.Hex(pal.Danger)
			dotTip := a.errMsg
			if a.connecting {
				dotCol = ui.Hex(pal.Warn)
				dotTip = tr("正在连接 daemon…")
			} else if a.connOK {
				dotCol = ui.Hex(pal.Success)
				dotTip = a.cli.Base + " · " + a.repoDir
			}
			a.daemonUpgradeButton(c)
			ui.Text(c, "●").FontSize(9).TextColor(dotCol).Tooltip(dotTip)

			iconButton(c, "sb-settings", iconGear, 12, 22, 22, tr("设置与 Agent 接入"), tr("打开设置与 Agent 接入面板"),
				t.TextMuted, ui.Transparent, false, a.openAgentSettingsModal)
			iconButton(c, "sb-refresh", iconRefresh, 12, 22, 22, tr("刷新"), tr("刷新工作区 ⌘R"),
				t.TextMuted, ui.Transparent, false, a.refreshAll)
		})
	})
}

func agentStateMeta(st, kind string, progress *int) (sym, label string, col ui.Color) {
	return agentStateMetaFor(darkPalette, st, kind, progress)
}

func (a *app) repoGroupHeaderRow(c *ui.Context, t *ui.Theme, group repoGroup) {
	pal := a.palette()
	collapsed := a.collapsedRepos[group.key]
	chev := iconChevronDown
	if collapsed {
		chev = iconChevronRight
	}
	bg := ui.Hex(pal.SidebarBg)
	hdr := ui.ButtonBase(c.Key("sb-repo-hdr-"+group.key)).
		FillWidth().Height(24).Padding(0, 6, 0, 6).Gap(5).Radius(radiusSm).
		Background(bg).AlignItems(ui.Center).Label(group.label).Tooltip(group.key)
	if hdr.Hovered() {
		hdr.Background(ui.Hex(pal.SurfaceHov))
	}
	hdr.Children(func() {
		renderUIIcon(c, chev, 10, t.TextMuted)
		renderUIIcon(c, iconFolder, 12, ui.Hex(pal.Branch))
		ui.Text(c, group.label).FontSize(11).FontWeight(uiWeightSemibold).
			TextColor(t.TextMuted).SingleLine().Grow(1)
		ui.Textf(c, "%d", len(group.indices)).FontSize(10).Font(uiMonoFontFamily).
			FontFeatures("tnum").TextColor(ui.Hex(pal.TextFaint)).Shrink(0)
	})
	if hdr.Clicked() {
		a.toggleRepoCollapsed(group.key)
	}
}

func (a *app) workspaceRow(row ui.ListRow, t *ui.Theme, s *client.Workspace) {
	a.renderWorkspaceCard(row.Context, t, s, row.Selected(), row.Hovered())
}

func (a *app) renderWorkspaceCard(c *ui.Context, t *ui.Theme, s *client.Workspace, sel, hovered bool) {
	pal := a.palette()
	unread := s.UnreadCount > 0 && !sel
	if a.connOK && !a.skipDial && (s.Kind == "worktree" || strings.TrimSpace(s.Branch) != "") {
		a.refreshPRStatusAsync(s)
	}

	tip := trDaemon(s.StateReason.Detail)
	if s.StateReason.Source != "" {
		tip = fmt.Sprintf("[%s] %s", s.StateReason.Source, tip)
	}
	if s.StateReason.Rule != "" {
		tip += " (" + s.StateReason.Rule + ")"
	}

	card := ui.Row(c.Key("sb-card-"+s.ID)).FillWidth().Radius(t.Radius).Padding(10, 12, 10, 12).Tooltip(tip)
	isHover := hovered || card.Hovered()
	bg := ui.Transparent
	switch {
	case sel:
		bg = ui.Hex(pal.SurfaceSel)
	case s.AgentState == "blocked":
		bg = ui.Hex(pal.HoneyBg)
	case isHover:
		bg = ui.Hex(pal.SurfaceHov)
	}
	card = card.Background(bg)
	switch {
	case sel:
		card = card.Border(1, ui.Hex(pal.SelTrack))
	case s.AgentState == "blocked":
		card = card.BorderWidth(0, 0, 0, 2).BorderColor(ui.Hex(pal.Honey))
	}
	_ = unread
	card.PopoverMenu(func(m *ui.Menu) {
		if m.Item(tr("新开终端标签页")).Chosen() {
			a.addShellTab(s.ID)
		}
		if m.Item(tr("重命名工作区…")).Chosen() {
			a.openRename(s.ID)
		}
		if m.Item(tr("新建 Worktree 隔离工作区…")).Chosen() {
			a.openCreate()
		}
		if m.Item(tr("查看 Diff 评审")).Chosen() {
			a.selectWorkspace(s.ID)
			a.openDiffTab(s.ID)
		}
		if s.AgentSessionID != "" {
			if m.Item(tr("续接 Agent 对话 (Resume)")).Chosen() {
				a.resumeWorkspaceMain(s.ID)
			}
		}
		if m.Item(tr("重启主终端")).Chosen() {
			a.restartWorkspaceMain(s.ID)
		}
		m.Separator()
		archLabel := tr("关闭工作区")
		if s.Kind == "worktree" {
			archLabel = tr("归档并清理 Worktree")
		}
		if m.Item(archLabel).Danger().Chosen() {
			a.archiveWorkspace(s.ID)
		}
	})

	titleCol := ui.Hex(pal.Text)
	subCol := ui.Hex(pal.Muted)
	branchCol := ui.Hex(pal.Branch)
	if sel {
		titleCol = ui.Hex(pal.SelTitle)
		subCol = ui.Hex(pal.SelSub)
		branchCol = ui.Hex(pal.SelBranch)
	}
	portCol := subCol
	notifyCol := subCol

	notifySummary := ""
	if s.LastNotify != nil {
		nt := strings.TrimSpace(s.LastNotify.Title)
		nb := strings.TrimSpace(s.LastNotify.Body)
		if nt != "" && nb != "" && nt != s.Name {
			notifySummary = nt + ": " + nb
		} else if nb != "" {
			notifySummary = nb
		} else {
			notifySummary = nt
		}
		notifySummary = shortenTabTitle(notifySummary, 34)
	}

	dirs := s.DirEntries
	if len(dirs) == 0 {
		if d := liveWorkspaceDir(s); d != "" || s.Branch != "" {
			dirs = []client.DirEntry{{Cwd: d, Branch: s.Branch, Dirty: s.Dirty}}
		}
	}
	if len(dirs) > 4 {
		dirs = dirs[:4]
	}
	portsStr := formatPortsCompact(s.Ports)
	pr := a.workspacePrimaryPR(s.ID)

	card.Children(func() {
		ui.Column(c).Gap(4).Grow(1).Children(func() {
			// 第 1 行：粗体工作区标题（支持行内重命名）+ 右侧未读/多标签/评审角标 + 悬浮关闭按钮
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				title := s.Name
				if title == "" {
					title = s.Branch
				}
				titleDraft := title
				ed := ui.EditableText(c.Key("sb-title-"+s.ID), &titleDraft).
					FontSize(13).FontWeight(uiWeightSemibold).TextColor(titleCol).Grow(1)
				if ed.Changed() {
					a.renameWorkspaceInline(s.ID, titleDraft)
				}

				if s.UnreadCount > 0 {
					ui.Badge(c, fmt.Sprintf("● %d", s.UnreadCount)).
						Background(ui.Hex(pal.NotifyBg)).TextColor(ui.Hex(pal.Notify)).
						FontWeight(uiWeightSemibold).FontFeatures("tnum")
				} else if len(s.Terminals) > 1 {
					ui.Textf(c, "×%d", len(s.Terminals)).FontSize(10).FontWeight(uiWeightMedium).
						Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(subCol)
				}
				if symRV, colRV := reviewMiniFor(pal, s.ReviewState); symRV != "" {
					ui.Text(c, symRV).FontSize(11).TextColor(colRV)
				}
				if isHover {
					archTip := tr("关闭工作区")
					if s.Kind == "worktree" {
						archTip = tr("归档并清理 Worktree")
					}
					iconButton(c, "sb-close-"+s.ID, iconClose, 10, 18, 18, tr("关闭工作区 ")+s.Name, archTip,
						subCol, ui.Transparent, false, func() { a.archiveWorkspace(s.ID) })
				}
			})

			// 第 2 行（按需）：最新通知摘要（如 Claude 等待确认 / Task completed，选中态同样保留展示）
			if notifySummary != "" {
				ui.Text(c, notifySummary).FontSize(11).TextColor(notifyCol).SingleLine()
			}

			// 第 3 行：语义状态（🔐 Permission / ✕ Error / ✳ Working 65% / ✓ Done / ● Idle）+ 中性 Agent 徽标 + Hook/7501/进程摘要
			sym, stLabel, stCol := agentStateMetaFor(pal, s.AgentState, s.StatusKind, s.StatusProgress)
			if sel && (s.AgentState == "" || s.AgentState == "idle" || s.AgentState == "exited") {
				stCol = subCol
			}
			badgeAgent := s.Agent
			if badgeAgent == "" || badgeAgent == "shell" {
				badgeAgent = s.DetectedAgent
			}
			extra := strings.TrimSpace(s.StatusText)
			if extra == "" && (s.StateReason.Source == "hook" || s.StateReason.Source == "osc7501") {
				extra = trDaemon(strings.TrimSpace(s.StateReason.Detail))
			}
			if extra == "" && s.ActiveCmd != "" && !strings.EqualFold(s.ActiveCmd, badgeAgent) {
				extra = s.ActiveCmd
			}
			ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).Children(func() {
				ui.Text(c, sym+" "+stLabel).FontSize(11).FontWeight(uiWeightMedium).TextColor(stCol).SingleLine().Shrink(0)
				if badgeAgent != "" && badgeAgent != "shell" {
					ui.Text(c, "["+badgeAgent+"]").FontSize(10).FontWeight(uiWeightMedium).
						Font(uiMonoFontFamily).TextColor(subCol).SingleLine().Shrink(0)
				}
				if extra != "" {
					ui.Text(c, "· "+shortenTabTitle(extra, 28)).FontSize(11).TextColor(subCol).SingleLine().Grow(1)
				}
			})

			// 进度条（OSC 7501 working / blocked 上报 progress 时展示）
			if s.StatusProgress != nil && (s.AgentState == "working" || s.AgentState == "blocked") {
				pct := max(0, min(100, *s.StatusProgress))
				fillCol := stCol
				trackCol := ui.Hex(pal.Border)
				if sel {
					trackCol = ui.Hex(pal.SelTrack)
				}
				ui.Row(c).FillWidth().Height(2).Radius(1).Background(trackCol).Children(func() {
					if pct > 0 {
						ui.Box(c).FillHeight().Grow(float32(pct)).Radius(1).Background(fillCol)
					}
					if pct < 100 {
						ui.Box(c).FillHeight().Grow(float32(100 - pct))
					}
				})
			}

			// 子任务指示条（OSC 7501 带 id 上报多个 sub-agent/子任务时展示）
			if len(s.SubTasks) > 0 {
				limit := min(3, len(s.SubTasks))
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					for i := 0; i < limit; i++ {
						sub := s.SubTasks[i]
						_, _, subCol := agentStateMetaFor(pal, sub.State, sub.Kind, sub.Progress)
						lbl := sub.Title
						if lbl == "" {
							lbl = sub.ID
						}
						lbl = shortenTabTitle(lbl, 12)
						ui.Row(c).Gap(3).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "●").FontSize(7).TextColor(subCol).Shrink(0)
							ui.Text(c, lbl).FontSize(10).TextColor(subCol).SingleLine()
						})
					}
					if len(s.SubTasks) > limit {
						ui.Textf(c, "+%d", len(s.SubTasks)-limit).FontSize(10).TextColor(subCol).Shrink(0)
					}
				})
			}

			// 第 4..N 行：每个活跃窗格的分支（含 dirty * + PR 徽标 + Diff 计数）与完整路径
			for idx, ent := range dirs {
				if ent.Branch != "" {
					br := ent.Branch
					if ent.Dirty {
						br += "*"
					}
					hasDiff := idx == 0 && (s.DiffAdd > 0 || s.DiffDel > 0 || s.DiffFiles > 0)
					hasPR := idx == 0 && pr != nil && pr.Number > 0
					if hasDiff || hasPR {
						ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, br).FontSize(11).Font(uiMonoFontFamily).TextColor(branchCol).SingleLine().Grow(1)
							if hasPR {
								a.sidebarPRBadge(c, s.ID, pr, sel)
							}
							if hasDiff {
								a.sidebarDiffBadge(c, s, sel)
							}
						})
					} else {
						ui.Text(c, br).FontSize(11).Font(uiMonoFontFamily).TextColor(branchCol).SingleLine()
					}
				}
				if ent.Cwd != "" {
					ui.Text(c, a.shortHomePath(ent.Cwd)).FontSize(11).
						TextColor(subCol).SingleLine()
				}
			}

			// 末行：监听端口，独占一行，可点击直接在右侧内嵌 WebView 预览
			if portsStr != "" {
				a.sidebarPortsRow(c, s, portsStr, portCol)
			}
		})
	})

	if card.RowClicked() {
		a.selectWorkspace(s.ID)
	}
}

func (a *app) sidebarPRBadge(c *ui.Context, wid string, pr *client.PRStatus, sel bool) {
	if pr == nil || pr.Number <= 0 {
		return
	}
	pal := a.palette()
	prCol := ui.Hex(pal.Muted)
	switch strings.ToUpper(strings.TrimSpace(pr.State)) {
	case "OPEN":
		if pr.IsDraft {
			prCol = ui.Hex(pal.Warn)
		} else {
			prCol = ui.Hex(pal.Success)
		}
	case "MERGED":
		prCol = ui.Hex(pal.Accent)
	}
	if sel {
		prCol = ui.Hex(pal.SelTitle)
	}
	lbl := formatReviewLabel(pr.URL, pr.Number)
	var tip string
	if strings.TrimSpace(pr.Title) != "" {
		tip = fmt.Sprintf("%s (%s)", pr.Title, pr.State)
	} else {
		tip = lbl
	}
	if pr.URL != "" {
		tip += " · " + pr.URL + tr(" · 点击在浏览器打开（右键更多）")
	}
	btn := ui.ButtonBase(c.Key("sb-pr-"+wid)).Height(16).Shrink(0).Padding(0, 5, 0, 5).Radius(radiusXs).
		Background(prCol.Alpha(0.14)).AlignItems(ui.Center).Label(lbl).Tooltip(tip)
	btn.Children(func() {
		ui.Text(c, lbl).FontSize(10).FontWeight(uiWeightMedium).
			Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(prCol)
	})
	if pr.URL != "" {
		btn.ContextMenu(func(m *ui.Menu) {
			if m.Item(tr("在浏览器打开 ")+lbl).Chosen() && !a.skipDial {
				_ = mygo.Shell.OpenExternal(pr.URL)
			}
			if m.Item(tr("复制链接")).Chosen() {
				a.copyReviewURL(c, pr.URL)
			}
			if m.Item(tr("在 Web Tab 打开")).Chosen() {
				a.openWebPreview(pr.URL)
			}
		})
	}
	if btn.Clicked() && !a.skipDial && pr.URL != "" {
		_ = mygo.Shell.OpenExternal(pr.URL)
	}
}

func (a *app) sidebarPortsRow(c *ui.Context, s *client.Workspace, portsStr string, portCol ui.Color) {
	pal := a.palette()
	wid := s.ID
	limit := min(3, len(s.Ports))
	ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Label(portsStr).Children(func() {
		for i := 0; i < limit; i++ {
			port := s.Ports[i]
			lbl := fmt.Sprintf(":%d", port)
			targetURL := fmt.Sprintf("http://127.0.0.1:%d", port)
			btn := ui.ButtonBase(c.Key(fmt.Sprintf("sb-port-%s-%d", wid, port))).
				Height(16).Padding(0, 4, 0, 4).Radius(radiusXs).AlignItems(ui.Center).
				Label(lbl).Tooltip(tr("内嵌 WebView 预览 ") + targetURL)
			if btn.Hovered() {
				btn.Background(ui.Hex(pal.SurfaceHov))
			}
			btn.Children(func() {
				ui.Text(c, lbl).FontSize(11).Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(portCol).SingleLine()
			})
			if btn.Clicked() {
				a.selectWorkspace(wid)
				a.openWebPreview(targetURL)
			}
		}
		if len(s.Ports) > limit {
			ui.Textf(c, "+%d", len(s.Ports)-limit).FontSize(10).Font(uiMonoFontFamily).
				FontFeatures("tnum").TextColor(portCol).SingleLine()
		}
	})
}

func (a *app) sidebarDiffBadge(c *ui.Context, s *client.Workspace, sel bool) {
	pal := a.palette()
	wid := s.ID
	txtCol := ui.Hex(pal.Muted)
	if sel {
		txtCol = ui.Hex(pal.SelSub)
	}
	label := trf("%d 文件", s.DiffFiles)
	if s.DiffAdd > 0 || s.DiffDel > 0 {
		label = fmt.Sprintf("+%d −%d", s.DiffAdd, s.DiffDel)
	}
	tip := trf("%d 个文件改动 (+%d −%d) · 点击打开 Diff 评审", s.DiffFiles, s.DiffAdd, s.DiffDel)
	btn := ui.ButtonBase(c.Key("sb-diff-"+wid)).Height(16).Shrink(0).Padding(0, 4, 0, 4).Gap(3).Radius(radiusXs).
		Background(ui.Transparent).AlignItems(ui.Center).Label(label).Tooltip(tip)
	btn.Children(func() {
		ui.Text(c, label).FontSize(10).FontWeight(uiWeightMedium).
			Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(txtCol)
	})
	if btn.Clicked() {
		a.selectWorkspace(wid)
		a.invalidateDiff(wid)
		a.openDiffTab(wid)
	}
}

func (a *app) mainArea(c *ui.Context, t *ui.Theme) {
	if a.connecting && len(a.workspaces) == 0 {
		ui.Column(c).Fill().Center().Gap(10).Children(func() {
			ui.Spinner(c)
			ui.Text(c, tr("正在启动本地终端工作台…")).FontSize(13).TextColor(t.TextMuted)
		})
		return
	}
	if !a.connOK {
		a.errorState(c, t)
		return
	}
	s := a.selWorkspace()
	if s == nil {
		ui.Column(c).Fill().Center().Gap(12).Children(func() {
			logoMark(c, 56)
			ui.Text(c, tr("还没有活跃工作区")).FontSize(15).FontWeight(uiWeightSemibold)
			ui.Text(c, tr("按 ⌘N 秒开终端工作区，或按 ⇧⌘N 新建 Worktree / Agent 工作区")).FontSize(12).TextColor(t.TextMuted)
			ui.Row(c).Gap(8).Children(func() {
				if len(a.savedSessions) > 0 {
					restoreLbl := trf("↺ 恢复上次会话 (%d 个工作区)", len(a.savedSessions))
					if a.restoringSession {
						restoreLbl = tr("正在恢复会话…")
					}
					ui.PrimaryButton(c.Key("empty-restore-session"), restoreLbl).
						Disabled(a.restoringSession).
						OnClick(a.restoreSavedSessionAction)
					ui.Button(c.Key("empty-new-ws"), tr("＋ 新建工作区")).OnClick(a.quickNewWorkspace)
				} else {
					ui.PrimaryButton(c.Key("empty-new-ws"), tr("＋ 新建工作区")).OnClick(a.quickNewWorkspace)
				}
				ui.Button(c.Key("empty-new-wt"), tr("新建 Worktree / Agent…")).OnClick(a.openCreate)
			})
		})
		return
	}

	a.terminalWorkspace(c, t, s)
}

func (a *app) errorState(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	ui.Column(c).Fill().Center().Gap(12).Children(func() {
		ui.Text(c, tr("✘ 无法连接 daemon")).FontSize(16).FontWeight(uiWeightSemibold).TextColor(ui.Hex(pal.Danger))
		if a.errMsg != "" {
			ui.Text(c, a.errMsg).FontSize(12).TextColor(t.TextMuted)
		}
		ui.Text(c, "hivetty -daemon -addr "+a.listenAddr).
			FontSize(12).Font(a.codeFontFamily()).Background(ui.Hex(pal.Surface)).Radius(radiusSm).Padding(6, 10, 6, 10)
		ui.PrimaryButton(c.Key("err-reconnect"), tr("重连")).OnClick(a.connect)
	})
}

// daemonConn 是兼容保留的虚拟连接（供 main_feed_test.go 与只读回放使用）：
// Read 阻塞直到 Close，Write 丢弃。
type daemonConn struct {
	closed chan struct{}
}

func (c *daemonConn) Read(p []byte) (int, error)  { <-c.closed; return 0, io.EOF }
func (c *daemonConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *daemonConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

func looksLikeDirArg(arg string) bool {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return false
	}
	if arg == "." || arg == ".." || arg == "~" ||
		strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "~/") ||
		strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../") {
		return true
	}
	exp := engine.ExpandHomePath(arg)
	st, err := os.Stat(exp)
	return err == nil && st.IsDir()
}

func main() {
	if len(os.Args) > 1 && ctl.IsSubcommand(os.Args[1]) {
		os.Exit(ctl.Run(ctl.DefaultAddr(), os.Args[1:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && (os.Args[1] == "hook" || os.Args[1] == "hooks") {
		if err := engine.RunHookCLI(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "install-cli" {
		msg, err := runInstallCLICommand()
		if err != nil {
			fmt.Fprintln(os.Stderr, "hivetty:", err)
			os.Exit(1)
		}
		fmt.Println(msg)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		fs := flag.NewFlagSet("mcp", flag.ExitOnError)
		mcpAddr := fs.String("addr", "127.0.0.1:18080", "daemon 地址")
		_ = fs.Parse(os.Args[2:])
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := mcp.ServeStdio(ctx, client.New(normalizeListenAddr(*mcpAddr)), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "hivetty mcp:", err)
			os.Exit(1)
		}
		return
	}

	bootstrapProcessEnv()
	os.Args = filterMacOSLaunchArgs(os.Args)

	var (
		addrFlag    = flag.String("addr", "127.0.0.1:18080", "daemon 地址")
		repoFlag    = flag.String("repo", "", "工作目录或 git 仓库路径（默认当前目录）")
		daemonMode  = flag.Bool("daemon", false, "以无头后台 daemon 模式运行")
		noAutostart = flag.Bool("no-autostart", false, "禁止 GUI 自动拉起本地 daemon")
		handoffChk  = flag.Bool("daemon-handoff-check", false, "报告本程序支持的 daemon 升级交接格式后退出")
	)
	flag.Parse()

	if *handoffChk {
		fmt.Println(daemonHandoffCheckLine())
		return
	}

	addr := *addrFlag
	repoArg := *repoFlag
	if flag.NArg() > 0 && strings.TrimSpace(flag.Arg(0)) != "" {
		pos := strings.TrimSpace(flag.Arg(0))
		if repoArg == "" && looksLikeDirArg(pos) {
			repoArg = pos
		} else {
			addr = pos
		}
	}
	addr = normalizeListenAddr(addr)

	if *daemonMode {
		if err := runDaemonMode(addr, repoArg); err != nil {
			log.Fatal(err)
		}
		return
	}

	layoutPath := defaultLayoutPath(addr)
	repoDir := resolveRepoDir(repoArg, layoutPath)
	homeDir, _ := os.UserHomeDir()
	a := &app{
		cli:                   newGUIClient(addr),
		listenAddr:            addr,
		repoDir:               repoDir,
		homeDir:               homeDir,
		layoutPath:            layoutPath,
		autostart:             !*noAutostart,
		sidebarOpen:           true,
		leftSize:              240,
		termViews:             map[string]*termEntry{},
		workspaceUIs:          map[string]*workspaceUI{},
		panelTabs:             map[string]map[string]*panelTab{},
		termFontSize:          defaultTermFontSize,
		termLineHeight:        defaultTermLineHeight,
		diffMap:               map[string]*client.Diff{},
		diffFile:              map[string]string{},
		diffCwd:               map[string]string{},
		diffLoad:              map[string]bool{},
		diffStates:            map[string]*parsedFileDiff{},
		diffTreeView:          true,
		comments:              map[string][]*diffComment{},
		prevStates:            map[string]string{},
		blockedNotify:         map[string]time.Time{},
		errorNotify:           map[string]time.Time{},
		pendingSplits:         map[string]splitDir{},
		agentsShowUninstalled: true,
		disabledAgents:        map[string]bool{},
		themeMode:             themeModeDark,
		activeDark:            true,
		collapsedRepos:        map[string]bool{},
		prMap:                 map[string]*client.PRStatus{},
		prCheckedAt:           map[string]time.Time{},
		prChecking:            map[string]bool{},
		detectedMRs:           map[string][]reviewLink{},
	}
	a.loadLayoutState()
	mygo.Theme.SetSource(themeSourceFor(a.themeMode))

	configureNativeUpdater()

	if os.Getenv("HIVETTY_FONT_SMOOTHING") != "system" {
		disableFontSmoothingByDefault()
	}
	mygo.App.SetLanguages(appLanguages...)
	mygo.App.WhenReady(func() {
		mygo.App.OnNotificationClick(func(id string) {
			sid := strings.TrimPrefix(id, "hivetty:")
			a.update(func() {
				if sid != "" && a.findWorkspace(sid) != nil {
					a.selectWorkspace(sid)
				}
				if a.win != nil {
					a.win.Focus()
				}
			})
		})

		// 菜单项的文字在建菜单时就定下来了，所以语言一变要重建一次。
		buildMenu := func() {
			mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
				{Label: "Hivetty", Submenu: []*mygo.MenuItem{
					{Role: mygo.RoleAbout},
					updaterMenuItem(),
					mygo.Separator(),
					{Label: tr("字体与排版设置…"), Accelerator: "CmdOrCtrl+,", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openFontModal)
					}},
					{Label: tr("Agent 接入设置…"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openAgentSettingsModal)
					}},
					{Label: tr("远程访问设置…"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openRemoteSettingsModal)
					}},
					mygo.Separator(),
					{Role: mygo.RoleServices},
					mygo.Separator(),
					{Role: mygo.RoleHide},
					{Role: mygo.RoleHideOthers},
					{Role: mygo.RoleUnhide},
					mygo.Separator(),
					{Role: mygo.RoleQuit},
				}},
				{Label: tr("工作区与终端"), Submenu: []*mygo.MenuItem{
					{Label: tr("快速切换 / 命令面板…"), Accelerator: "CmdOrCtrl+P", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openCommandPalette)
					}},
					{Label: tr("新建终端工作区"), Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.quickNewWorkspace)
					}},
					{Label: tr("新建 Worktree / Agent 工作区…"), Accelerator: "CmdOrCtrl+Shift+N", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openCreate)
					}},
					{Label: tr("新建终端标签页"), Accelerator: "CmdOrCtrl+T", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() {
							if s := a.selWorkspace(); s != nil {
								a.addShellTab(s.ID)
							}
						})
					}},
					{Label: tr("重命名当前工作区…"), Accelerator: "CmdOrCtrl+Shift+R", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openRenameCurrent)
					}},
					{Label: tr("跳到最新未读工作区"), Accelerator: "CmdOrCtrl+Shift+U", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.jumpToLatestUnread)
					}},
					mygo.Separator(),
					{Label: tr("上一个终端标签"), Accelerator: "CmdOrCtrl+Shift+[", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.switchTabDelta(-1) })
					}},
					{Label: tr("下一个终端标签"), Accelerator: "CmdOrCtrl+Shift+]", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.switchTabDelta(1) })
					}},
					mygo.Separator(),
					{Label: tr("左右分屏"), Accelerator: "CmdOrCtrl+D", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.splitFocusedPane(splitHorizontal) })
					}},
					{Label: tr("上下分屏"), Accelerator: "CmdOrCtrl+Shift+D", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.splitFocusedPane(splitVertical) })
					}},
					{Label: tr("放大/还原当前窗格"), Accelerator: "CmdOrCtrl+Shift+Enter", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.togglePaneZoom)
					}},
					{Label: tr("上一个分屏窗格"), Accelerator: "CmdOrCtrl+[", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.focusPaneDelta(-1) })
					}},
					{Label: tr("下一个分屏窗格"), Accelerator: "CmdOrCtrl+]", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.focusPaneDelta(1) })
					}},
					{Label: tr("聚焦左侧窗格"), Accelerator: "Alt+CmdOrCtrl+Left", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.focusPaneDirection(-1, 0) })
					}},
					{Label: tr("聚焦右侧窗格"), Accelerator: "Alt+CmdOrCtrl+Right", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.focusPaneDirection(1, 0) })
					}},
					{Label: tr("聚焦上方窗格"), Accelerator: "Alt+CmdOrCtrl+Up", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.focusPaneDirection(0, -1) })
					}},
					{Label: tr("聚焦下方窗格"), Accelerator: "Alt+CmdOrCtrl+Down", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.focusPaneDirection(0, 1) })
					}},
					mygo.Separator(),
					{Label: tr("关闭当前终端 / 窗格"), Accelerator: "CmdOrCtrl+W", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.closeActivePaneOrTab)
					}},
					{Label: tr("刷新"), Accelerator: "CmdOrCtrl+R", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.refreshAll)
					}},
					{Label: tr("恢复上次工作区会话…"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.restoreSavedSessionAction)
					}},
					{Label: tr("保存工作区会话快照"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.saveSessionSnapshotAction)
					}},
					mygo.Separator(),
					{Label: tr("安装 / 更新 Claude Code Hook"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.installClaudeHooksAction)
					}},
					{Label: tr("检查 Agent Hook 状态"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.checkAgentHooksAction)
					}},
					{Label: tr("安装 CLI 命令到 PATH (hivetty)"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.installCLICommandAction)
					}},
					mygo.Separator(),
					{Label: tr("关闭窗口"), Accelerator: "CmdOrCtrl+Shift+W", Click: func(_ *mygo.MenuItem, w *mygo.Window) {
						if w != nil {
							w.Close()
						}
					}},
				}},
				{Role: mygo.RoleEditMenu},
				{Label: tr("视图"), Submenu: []*mygo.MenuItem{
					{Label: tr("切换工作区栏"), Accelerator: "CmdOrCtrl+B", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() {
							a.sidebarOpen = !a.sidebarOpen
							a.saveLayoutIfChanged()
						})
					}},
					{Label: tr("切换侧栏多仓库分组"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.toggleSidebarGrouped)
					}},
					{Label: tr("切换外观主题（深色 / 浅色 / 跟随系统）"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.cycleThemeMode)
					}},
					{Label: tr("打开/关闭 Diff 评审标签页"), Accelerator: "CmdOrCtrl+Shift+G", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.toggleDiffTab)
					}},
					mygo.Separator(),
					{Label: tr("字体与排版设置…"), Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(a.openFontModal)
					}},
					mygo.Separator(),
					{Label: tr("放大字体"), Accelerator: "CmdOrCtrl+=", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.applyTermZoom(terminal.Zoom{Steps: 1}) })
					}},
					{Label: tr("缩小字体"), Accelerator: "CmdOrCtrl+-", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.applyTermZoom(terminal.Zoom{Steps: -1}) })
					}},
					{Label: tr("重置字体大小"), Accelerator: "CmdOrCtrl+0", Click: func(*mygo.MenuItem, *mygo.Window) {
						a.update(func() { a.applyTermZoom(terminal.Zoom{Reset: true}) })
					}},
				}},
				{Role: mygo.RoleWindowMenu},
			}))
		}
		setUILang(mygo.App.Locale())
		a.langChoice = languageChoiceForTag(mygo.App.ChosenLocale())
		buildMenu()
		mygo.App.OnLocaleChanged(func(locale string) {
			setUILang(locale)
			buildMenu()
			if a.win != nil {
				a.win.Invalidate()
			}
		})

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                "Hivetty",
			Width:                defaultWindowWidth,
			Height:               defaultWindowHeight,
			MinWidth:             880,
			MinHeight:            560,
			BackgroundColor:      a.palette().Bg,
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TitleBarHeight:       titleBarHeight,
			TrafficLightPosition: &mygo.Point{X: 12, Y: 12},
			StateKey:             "main",
			Content:              ui.View(a.view),
		})
		win.Center()
		a.win = win
		a.attachUpdater(nativeUpdateBackend{})
		a.connect()

		win.OnClosed(func() {
			a.winClosed = true
			a.detachUpdater()
			a.saveLayoutIfChanged()
			if a.cancel != nil {
				a.cancel()
			}
			for wid := range a.panelTabs {
				a.closeWorkspacePanelTabs(wid)
			}
			for k := range a.termViews {
				a.closeTermEntry(k)
			}
			if a.stopDaemon != nil {
				a.stopDaemon()
			}
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
