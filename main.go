// Hivetty — 终端优先的轻量并行 agent 工作台（MyGo v1.0.0-beta.9 native UI）。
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
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/sfsymbols"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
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

func agentBadgeColor(name string) style.Color {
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

// app owns the window model. Background work posts mutations through update.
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
	workspaceTabs  map[string]workspaceTabState
	agents         []client.Agent
	selID          string

	openExternal func(string) error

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
	diffMap      map[string]*client.Diff
	diffFile     map[string]string
	diffCwd      map[string]string
	diffLoad     map[string]bool
	diffRequests map[string]*diffRequest
	diffStates   map[string]*parsedFileDiff
	diffLayout   int
	diffWrap     bool

	diffFileFilter string
	diffTreeView   bool

	comments   map[string][]*diffComment
	commentSeq int

	// 新建 Worktree / Agent 工作区弹窗（⇧⌘N）
	createDialogGeneration uint64
	createProbeGeneration  uint64
	createOpen             bool
	fKind                  int
	fName                  string
	fAgent                 string
	fBranch                string
	fBaseBranch            string
	fDir                   string
	fPrompt                string
	fErr                   string
	fDirChecked            string
	fDirProbing            string
	fDirIsGit              bool
	fDirRepoRoot           string
	fDirBaseBranch         string
	fDirBranches           []string
	baseCheck              baseBranchCheck
	fetchForBase           func(ctx context.Context, dir, branch string) (string, error) // 测试用，空则真的去获取
	fSSHHost               string
	fRemoteDir             string
	fSSHAgent              string // 远端启动什么，和本机的选择分开记
	fSSHWorktree           bool
	fSSHKeep               bool
	sshNoKeep              bool     // 上次新建时关掉了「断线后任务接着跑」
	sshConfigHosts         []string // ~/.ssh/config 里的主机，每次打开弹窗时重新读
	sshRecentHosts         []string // 最近成功创建过工作区的主机，新的在前

	// 工作区重命名弹窗（⇧⌘R）
	renameOpen bool
	renameSID  string
	renameName string
	renameErr  string

	// 布局持久化
	layoutPath     string
	lastLayoutJSON string

	// 快速切换 / 命令面板（⌘P / ⇧⌘P）与通知历史
	paletteOpen   bool
	paletteQuery  string
	paletteIdx    int
	paletteScroll *ui.ScrollState

	notifyOpen    bool
	notifyHistory []notifyRecord

	// 内联二次确认（c.Now/c.After 驱动）
	confirmMerge  bool
	confirmUntil  time.Time
	cancelConfirm func()

	// daemon 版本：和应用版本不一致时提示升级（见 daemon_upgrade_ui.go）
	// langChoice 是设置里选的界面语言：空表示跟随系统，否则 langZH / langEN（见 i18n.go）
	langChoice string

	daemonChecked     bool
	daemonPID         int
	daemonVersion     string
	daemonHandoff     int
	daemonExeChanged  bool
	daemonOwnCopy     bool   // daemon 从自己的副本运行，应用更新不影响它的权限
	daemonExe         string // daemon 运行的程序；旧 daemon 不报，为空
	daemonUpgrading   bool
	daemonUpgradeOpen bool
	// daemonNeedsRestart：交接做完了 daemon 还不是应用的版本（它是从另一份 Hivetty 启动的），只能重启。
	// daemonUpgradeFailed：这个 daemon 进程升级失败过，连上时不再自动重试。换了 daemon 进程就清掉。
	daemonNeedsRestart  bool
	daemonUpgradeFailed bool

	// 审查循环，见 review_loop_ui.go
	reviewDialog      reviewDialog
	reviewPrefs       reviewPrefs
	reviewUnsupported bool                    // daemon 太旧，没有审查接口
	reviewBusy        map[string]bool         // 工作区 → 正在等 daemon 回答「继续」「停止」
	reviewRound       map[string]int          // 审查 → 往回翻到了第几轮，没有就是最近一轮
	reviewNotes       map[string]*reviewNotes // 工作区和轮次 → 意见
	reviewDiffSeen    map[string]string       // 工作区 → 现在的 Diff 是哪一轮结果出来后取的
	diffJump          diffJump
	diffJumps         int // 跳过几次，给 diffJump 编号

	// 脏 Worktree 归档警告弹窗
	archive          archiveDialog
	devDialog        devDialog
	devInfo          map[string]client.DevServer // 各工作区的启动命令，给右键菜单用
	devStarting      map[string]bool             // 刚启动、还没给出网址的开发服务器，值为要不要打开预览
	dirtyArchiveOpen bool
	dirtyArchiveWID  string
	dirtyArchiveMsg  string
	sshHooksOpen     bool
	sshHooksHost     string
	sshHooksEnable   bool
	sshHooksBusy     bool
	// 测试里换成假的，不去连真的主机。
	sshSetHooks func(ctx context.Context, host string, enable bool) (engine.SSHAgentHooks, error)
	sshDiff     func(ctx context.Context, host, remoteDir string) (engine.DiffResult, error)
	sshCommit   func(ctx context.Context, host, remoteDir, branch, message string) (string, error)
	sshRevert   func(ctx context.Context, host, remoteDir, patch string) error
	sshPR       func(ctx context.Context, host, remoteDir, branch, title, body, base string) (*engine.PRStatus, error)
	sshPorts    sshPortsState
	sshGitInfo  map[string]sshGitInfo // 侧栏显示的远端分支和改动数
	sshGitBusy  map[string]bool       // 正在提交或还原的工作区
	sshPRBranch map[string]string     // prMap 里的 PR 属于哪个远端分支
	sshUpload   func(ctx context.Context, host string, paths []string) ([]string, error)

	// 连接与反馈
	connOK        bool
	connecting    bool
	errMsg        string
	pendingToasts []ui.Toast
	// Headless updates are drained by the mounted tester or its caller.
	updateMu       sync.Mutex
	pendingUpdates []func()
	postedWin      *mygo.Window
	postedContext  *ui.Context
	uiCtx          *ui.Context
	uiRevision     *ui.Signal[uint64]
	uiLocale       *ui.Signal[string]
	widgetBindings map[any]widgetBinding
	prevStates     map[string]string
	blockedNotify  map[string]time.Time
	errorNotify    map[string]time.Time
	reviewNotified map[string]time.Time // 工作区 → 处理过的最后一条审查通知的时间，零值表示见过但还没有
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
	keepAwake             client.KeepAwake // 零值表示还没读到，或者 daemon 不支持
	agentCheckingUpdates  bool
	agentUpdates          map[string]engine.AgentUpdate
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
	termScheme         string
	scheme             *loadedScheme
	termSchemeOptions  []string
	diffCommitMsg      string
	prDialogGeneration uint64
	prModalOpen        bool
	prModalWID         string
	prTitle            string
	prBase             string
	prBody             string
	prErr              string
	prSubmitting       bool
	prMap              map[string]*client.PRStatus
	prCheckedAt        map[string]time.Time
	prChecking         map[string]bool
	detectedMRs        map[string][]reviewLink

	win    *mygo.Window
	ctx    context.Context
	cancel context.CancelFunc
}

// update serializes background results with input events. Headless fixtures can
// drain results directly, or let the mounted tester run the posted drain.
func (a *app) update(fn func()) {
	a.updateMu.Lock()
	win, c := a.postedWin, a.postedContext
	if win == nil {
		a.pendingUpdates = append(a.pendingUpdates, fn)
	}
	a.updateMu.Unlock()
	if win != nil {
		win.Update(func() {
			if !a.winClosed {
				onUI(a, fn)()
			}
		})
	} else if c != nil {
		c.Post(a.runPendingUpdates)
	}
}

func (a *app) runPendingUpdates() {
	a.updateMu.Lock()
	fns := a.pendingUpdates
	a.pendingUpdates = nil
	a.updateMu.Unlock()
	for _, fn := range fns {
		onUI(a, fn)()
	}
}

func (a *app) addToast(toast ui.Toast) {
	if a.uiCtx != nil {
		a.uiCtx.AddToast(toast)
		return
	}
	a.pendingToasts = append(a.pendingToasts, toast)
}

func (a *app) notify(message string) {
	a.addToast(ui.Toast{ID: message, Title: message})
}

func (a *app) notifyErr(title string, err error) {
	a.addToast(ui.Toast{Title: title, Description: trErr(err), Type: "error"})
}

func (a *app) clearConfirm() {
	if a.cancelConfirm != nil {
		a.cancelConfirm()
		a.cancelConfirm = nil
	}
	a.confirmMerge = false
	a.confirmUntil = time.Time{}
}

// ── 状态表达 ──

func stateColor(st string) style.Color {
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

func reviewMini(v string) (string, style.Color) {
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
	a.followDevServers()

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
	a.setWorkspaceList(append(a.workspaces, s))
}

func (a *app) removeWorkspaceLocal(sid string) {
	a.stopSSHTunnels(sid)
	delete(a.sshGitInfo, sid)
	a.closeWorkspaceTermEntries(sid)
	a.closeWorkspacePanelTabs(sid)
	delete(a.workspaceUIs, sid)
	delete(a.comments, sid)
	a.forgetReview(sid)
	delete(a.diffCwd, sid)
	delete(a.prMap, sid)
	delete(a.detectedMRs, sid)
	delete(a.workspaceTabs, sid)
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
	hasSavedSessions := len(a.savedSessions) > 0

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

		// 有可恢复的工作区时保留空状态和会话快照；首次启动仍自动打开 shell。
		if len(ss) == 0 && herr == nil && !hasSavedSessions {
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
			a.reconcileLoadedLayout(ss)
			a.syncWorkspaceNotifications(a.workspaces)
			a.followDevServers()
			a.recordStates(a.workspaces, false)
			a.saveLayoutIfChanged()
			a.refreshSidebarPRs()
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
		a.update(func() {
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if a.connOK {
					a.connOK = false
					a.errMsg = trErr(err)

				}
				return
			}
			a.connOK = true
			a.errMsg = ""
			a.setWorkspaceList(ss)
			a.syncWorkspaceNotifications(a.workspaces)
			if !a.skipDial && a.cli != nil && a.win != nil && a.win.IsFocused() {
				if s := a.selWorkspace(); s != nil && s.UnreadCount > 0 {
					sid := s.ID
					s.UnreadCount = 0
					go func() {
						if updated, mErr := a.cli.MarkWorkspaceRead(sid); mErr == nil {
							a.update(func() { a.upsertWorkspace(updated) })
						}
					}()
				}
			}
			a.recordStates(a.workspaces, true)
			a.saveLayoutIfChanged()
			a.refreshSidebarPRs()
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
			x.StateReason.Source != y.StateReason.Source || x.StateReason.Rule != y.StateReason.Rule || x.StateReason.Detail != y.StateReason.Detail || x.StateReason.Subject != y.StateReason.Subject ||
			x.StatusKind != y.StatusKind || !intPtrEqual(x.StatusProgress, y.StatusProgress) || !subTasksEqual(x.SubTasks, y.SubTasks) ||
			x.AgentSessionID != y.AgentSessionID || x.ResumeAgent != y.ResumeAgent || x.Resumed != y.Resumed || x.DevID != y.DevID || x.URL != y.URL {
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
			x.Dirty != y.Dirty || x.DiffAdd != y.DiffAdd || x.DiffDel != y.DiffDel || x.DiffFiles != y.DiffFiles || x.Ahead != y.Ahead || x.Behind != y.Behind ||
			x.StatusText != y.StatusText ||
			x.ActiveCmd != y.ActiveCmd || x.DetectedAgent != y.DetectedAgent ||
			x.StatusKind != y.StatusKind || !intPtrEqual(x.StatusProgress, y.StatusProgress) || !subTasksEqual(x.SubTasks, y.SubTasks) ||
			x.AgentSessionID != y.AgentSessionID || x.ResumeAgent != y.ResumeAgent || x.Resumed != y.Resumed ||
			x.StateReason.Source != y.StateReason.Source || x.StateReason.Rule != y.StateReason.Rule || x.StateReason.Detail != y.StateReason.Detail || x.StateReason.Subject != y.StateReason.Subject ||
			x.UnreadCount != y.UnreadCount || !notifyEqual(x.LastNotify, y.LastNotify) ||
			!reflect.DeepEqual(x.ReviewLoop, y.ReviewLoop) ||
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
	if a.reviewNotified == nil {
		a.reviewNotified = map[string]time.Time{}
	}
	now := time.Now()
	for _, s := range ss {
		// 审查停下来时 daemon 发一条标题为「审查」的通知。列表和未读数别处已经记了，这里只弹出来。
		// 头一次见到的工作区只记时间：那是早先停下的审查。
		last, seen := a.reviewNotified[s.ID]
		at := last
		if n := s.LastNotify; n != nil && n.Title == "审查" {
			at = n.At
		}
		a.reviewNotified[s.ID] = at
		if seen && notifyBlocked && !at.Equal(last) {
			message := trDaemon(s.LastNotify.Body)
			a.notify(s.Name + tr(" 审查：") + message)
			a.sendDesktopNotification(s.ID, s.Name, tr("审查：")+message)
		}
		prev := a.prevStates[s.ID]
		if prev == "working" && (s.AgentState == "done" || s.AgentState == "idle") {
			a.refreshSSHGitInfo(s.ID)
		}
		if notifyBlocked && s.AgentState == "blocked" && prev != "blocked" {
			if now.Sub(a.blockedNotify[s.ID]) >= blockedCooldown {
				a.blockedNotify[s.ID] = now
				detail := s.StateReason.Detail
				message := trDaemon(detail)
				if detail == "" {
					detail, message = "等待确认", tr("等待确认")
				}
				a.notify(s.Name + tr(" 需要确认：") + message)
				a.recordNotification(s.ID, "", s.Name, detail, now)
				a.sendDesktopNotification(s.ID, s.Name, message)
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
				detail := s.StateReason.Detail
				message := trDaemon(detail)
				if detail == "" {
					detail, message = "执行出错", tr("执行出错")
				}
				a.notify(s.Name + tr(" 执行出错：") + message)
				a.recordNotification(s.ID, "", s.Name, detail, now)
				a.sendDesktopNotification(s.ID, s.Name, message)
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

	a.jumpToTerminal(targets[pick].wid, targets[pick].tid)
}

// jumpToTerminal 切到某个工作区，并把焦点放到指定的终端上。
func (a *app) jumpToTerminal(wid, tid string) {
	a.selectWorkspace(wid)
	if s := a.findWorkspace(wid); s != nil && tid != "" {
		su := a.workspaceViewState(s)
		if leaf := su.findLeafByTID(tid); leaf != nil {
			leaf.activeTID = tid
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

func (a *app) renameModal(t *ui.Theme) {
	c := ui.Current()
	open, name := binding(a, &a.renameOpen), binding(a, &a.renameName)
	a.trackOverlay(&a.renameOpen, nil)
	ui.Dialog(open, func(panel ui.Element) {
		maxWidth := func() float32 { return max(320, c.Size().Get().Width-40) }
		panel.Style(style.Padding(0), style.Gap(0), style.Width(func() float32 { return min(420, maxWidth()) }), style.MaxWidth(maxWidth),
			style.MaxHeight(func() float32 { return max(280, c.Size().Get().Height-40) }), style.Background(t.Surface),
			style.BorderWidth(1), style.BorderColor(style.Palette.BorderStrong), style.Radius(radiusLg), style.Overflow(style.Clip),
			style.Shadow(style.BoxShadow{Y: 18, Blur: 42, Color: style.LightDark(style.RGBA(0, 0, 0, 0.20), style.RGBA(0, 0, 0, 0.45))}))
		close := onUI(a, func() { a.renameOpen = false })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(t.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("重命名工作区")).Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.Grow(1))
			ui.ButtonBase().Key("rn-close").Label(a.localeText("关闭")).Tooltip(a.localeText("关闭 (Esc)")).OnClick(close).
				Style(style.Width(24), style.Height(24), style.Align(style.Center), style.Justify(style.Center), style.Hover(style.Background(t.SurfaceHover))).
				Children(func() { renderUIIcon(iconClose, 12, t.TextMuted) })
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(10)).Children(func() {
			ui.TextInput(name).Placeholder(a.localeText("输入工作区名称…")).OnSubmit(onUI(a, a.submitRename)).
				Key("rn-name").AutoFocus().Style(style.Width(style.Fill))
			message := func() string { a.observe(); return a.renameErr }
			ui.Text(message).Hidden(func() bool { return message() == "" }).Style(style.FontSize(12), style.TextColor(t.Danger))
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Justify(style.End), style.Background(t.Background), style.BorderColor(t.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Button(a.localeText("取消")).Key("rn-cancel").OnClick(close)
			ui.PrimaryButton(a.localeText("保存")).Key("rn-save").Disabled(func() bool { return strings.TrimSpace(name.Get()) == "" }).OnClick(onUI(a, a.submitRename))
		})
	})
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
	if s == nil || isSSHWorkspace(s) {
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
			a.setWorkspaceList(ss)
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

func logoMark(size float32) {
	c := ui.Current()
	ui.Image(func() ui.ImageSource {
		if !c.Theme().Dark {
			return brandMarkLight
		}
		return brandMark
	}).Style(style.Width(size), style.Height(size))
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
	svgPlay         = svgIcon(`<path d="M5 3.2v9.6L12.5 8z" fill="currentColor"/>`)
	svgStop         = svgIcon(`<rect x="4" y="4" width="8" height="8" rx="1" fill="currentColor"/>`)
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
	iconPlay         = uiIcon{sf: "play.fill", svg: svgPlay}
	iconStop         = uiIcon{sf: "stop.fill", svg: svgStop}
	iconGitDiff      = uiIcon{sf: "plus.forwardslash.minus", svg: svgGitDiff}
)

func renderUIIcon(ic uiIcon, size float32, col style.Color) {
	sfsymbols.Symbol(ic.sf).Size(size).Color(col).Weight(sfsymbols.Medium).Fallback(ic.svg)
}

func iconButton(key string, ic uiIcon, iconSize, w, h float32, label, tip string, fg, bg style.Color, disabled bool, onClick func()) ui.Element {
	attrs := []style.Attr{style.Width(w), style.Height(h), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center), style.TextColor(fg), style.Background(bg)}
	if bg == style.Transparent && !disabled {
		attrs = append(attrs, style.Hover(style.Background(style.Palette.SurfaceHover)))
	}
	btn := ui.ButtonBase().Key(key).Style(attrs...).Label(label).Tooltip(tip).Disabled(disabled)
	btn.Children(func() { renderUIIcon(ic, iconSize, fg) })
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn
}

// ── 主视图 ──

func (a *app) view() {
	c := ui.Current()
	a.ensureSignals()
	a.uiCtx = c
	a.updateMu.Lock()
	a.postedContext = c
	a.updateMu.Unlock()
	ui.OnCleanup(func() {
		a.clearConfirm()
		a.uiCtx = nil
		a.updateMu.Lock()
		a.postedContext = nil
		a.updateMu.Unlock()
	})

	a.leftSize = clampSidebarWidth(a.leftSize)
	if a.skipDial {
		a.uiLocale = ui.NewSignal(currentLang())
	}
	light, dark := parallelThemeFor(false), parallelThemeFor(true)
	ui.Watch(func() string { a.observe(); return normalizeThemeMode(a.themeMode) }, func(mode, _ string) {
		switch mode {
		case themeModeLight:
			c.SetTheme(light)
		case themeModeDark:
			c.SetTheme(dark)
		default:
			c.SetThemes(light, dark)
		}
	})
	ui.Watch(func() bool { return c.Theme().Dark }, func(dark, _ bool) {
		a.activeDark = dark
		a.applyTerminalThemeAll()
		a.publish()
	})
	ui.Watch(c.Locale, func(locale, _ string) {
		if locale != "" {
			a.syncUILocale(locale)
			a.publish()
		}
	})
	ui.Watch(func() string { a.observe(); return a.palette().Bg }, func(bg, _ string) {
		if a.win != nil {
			_ = a.win.SetBackgroundColor(bg)
		}
	})
	for _, toast := range a.pendingToasts {
		c.AddToast(toast)
	}
	a.pendingToasts = nil
	c.Post(a.runPendingUpdates)

	a.registerShortcuts()
	a.trackOverlay(&a.notifyOpen, nil)
	t := &ui.Theme{Background: style.Palette.Background, Surface: style.Palette.Surface, SurfaceHover: style.Palette.SurfaceHover,
		Text: style.Palette.Text, TextMuted: style.Palette.TextMuted, Border: style.Palette.Border, Accent: style.Palette.Accent,
		Warning: style.Palette.Warning, Danger: style.Palette.Danger, Success: style.Palette.Success, Radius: radiusMd}
	mainTheme := func() *ui.Theme { a.observe(); return a.mainTheme(c.Theme()) }
	ui.Themed(mainTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		open := binding(a, &a.sidebarOpen)
		width := binding(a, &a.leftSize)
		ui.Row().Key("main-split").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Hidden(func() bool { return !open.Get() }).Style(style.Width(func() float32 { return width.Get() }), style.Height(style.Fill), style.NoShrink(true)).Children(func() {
				a.sidebar(t)
			})
			a.sidebarDivider(open)
			a.rightColumn(t)
		})
	})

	a.newWorkspaceModal(t)
	a.renameModal(t)
	a.commandPaletteModal(t)
	a.fontSettingsModal(t)
	a.prCreateModal(t)
	a.daemonUpgradeDialog()
	a.archiveModal()
	a.devServerModal()
	a.reviewModal()
	a.dirtyArchiveAlert()
	a.sshHooksAlert()
	a.sshPortsModal()
}

func (a *app) sidebarDivider(open *ui.Signal[bool]) {
	var pressX, start float32
	dragging := false
	resize := func(width float32) {
		a.leftSize = clampSidebarWidth(width)
		a.publish()
	}
	ui.Box().Hidden(func() bool { return !open.Get() }).Key("sidebar-divider").Focusable().Role(ui.RoleSplitter).Label(a.localeText("切换工作区栏")).
		Style(style.Width(4), style.NoShrink(true), style.Height(style.Fill), style.Cursor(style.CursorResizeEW), style.Hover(style.Background(style.Palette.Accent))).
		OnKey(func(ev ui.KeyEvent) bool {
			switch ev.Key {
			case ui.KeyLeft:
				resize(a.leftSize - 10)
			case ui.KeyRight:
				resize(a.leftSize + 10)
			default:
				return false
			}
			a.saveLayoutIfChanged()
			return true
		}).OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			if ev.Clicks == 2 {
				resize(sidebarDefaultWidth)
				a.saveLayoutIfChanged()
				return
			}
			pressX, start, dragging = ev.Window.X, a.leftSize, true
		case ui.PointerMove:
			if dragging {
				resize(start + ev.Window.X - pressX)
			}
		case ui.PointerRelease, ui.PointerCancel:
			if dragging {
				dragging = false
				a.saveLayoutIfChanged()
			}
		}
	})
}

func (a *app) dirtyArchiveAlert() {
	clear := func() {
		a.dirtyArchiveWID, a.dirtyArchiveMsg = "", ""
	}
	open := binding(a, &a.dirtyArchiveOpen)
	a.trackOverlay(&a.dirtyArchiveOpen, clear)
	ui.Show(open.Get, func() {
		ui.AlertDialog(open, a.localeText("Worktree 有未提交改动，无法归档"), func() string { a.observe(); return a.dirtyArchiveMsg },
			ui.AlertButton{Label: tr("取消"), OnClick: onUI(a, clear)},
			ui.AlertButton{Label: tr("查看 Diff 评审"), OnClick: onUI(a, func() {
				wid := a.dirtyArchiveWID
				clear()
				if wid != "" && a.findWorkspace(wid) != nil {
					a.selectWorkspace(wid)
					a.invalidateDiff(wid)
					a.openDiffTab(wid)
				}
			})},
			ui.AlertButton{Label: tr("仅关闭，保留 Worktree"), Destructive: true, OnClick: onUI(a, func() {
				wid := a.dirtyArchiveWID
				clear()
				a.closeWorkspaceKeepingWorktree(wid)
			})},
		)
	})
}

func (a *app) registerShortcuts() {
	shortcut := func(mods ui.Modifiers, key ui.Key, fn func()) { ui.Shortcut(mods, key, onUI(a, fn)) }

	shortcut(ui.Cmd, ui.KeyB, func() {
		a.sidebarOpen = !a.sidebarOpen
		a.saveLayoutIfChanged()
	})
	shortcut(ui.Cmd, ui.KeyComma, func() {
		a.openFontModal()
	})
	// ⌘= / ⌘- / ⌘0 是菜单项的快捷键，macOS 会先交给菜单，这里不重复绑。
	// 带 Shift 的 ⌘+ 菜单项表达不了（一个菜单项只有一个快捷键），以前靠终端组件自己的
	// 按键绑定；现在组件的缩放不接了（见 onTerminalZoom），所以单独绑这一个。
	shortcut(ui.Cmd|ui.Shift, ui.KeyEqual, func() {
		a.applyTermZoom(terminal.Zoom{Steps: 1})
	})
	shortcut(ui.Cmd, ui.KeyP, func() {
		a.openCommandPalette()
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyP, func() {
		a.openCommandPalette()
	})
	shortcut(ui.Cmd, ui.KeyD, func() {
		a.splitFocusedPane(splitHorizontal)
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyD, func() {
		a.splitFocusedPane(splitVertical)
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyEnter, func() {
		a.togglePaneZoom()
	})
	shortcut(ui.Alt|ui.Cmd, ui.KeyLeft, func() {
		a.focusPaneDirection(-1, 0)
	})
	shortcut(ui.Alt|ui.Cmd, ui.KeyRight, func() {
		a.focusPaneDirection(1, 0)
	})
	shortcut(ui.Alt|ui.Cmd, ui.KeyUp, func() {
		a.focusPaneDirection(0, -1)
	})
	shortcut(ui.Alt|ui.Cmd, ui.KeyDown, func() {
		a.focusPaneDirection(0, 1)
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyG, func() {
		a.toggleDiffTab()
	})
	shortcut(ui.Cmd, ui.KeyN, func() {
		a.quickNewWorkspace()
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyN, func() {
		a.openCreate()
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyU, func() {
		a.jumpToLatestUnread()
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyR, func() {
		a.openRenameCurrent()
	})
	shortcut(ui.Cmd, ui.KeyT, func() {
		if s := a.selWorkspace(); s != nil {
			a.addShellTab(s.ID)
		}
	})
	shortcut(ui.Cmd, ui.KeyW, func() {
		a.closeActivePaneOrTab()
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyBracketLeft, func() {
		a.switchTabDelta(-1)
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyBracketRight, func() {
		a.switchTabDelta(1)
	})
	shortcut(ui.Cmd, ui.KeyBracketLeft, func() {
		a.focusPaneDelta(-1)
	})
	shortcut(ui.Cmd, ui.KeyBracketRight, func() {
		a.focusPaneDelta(1)
	})
	shortcut(ui.Cmd, ui.KeyBackslash, func() {
		a.splitFocusedPane(splitHorizontal)
	})
	shortcut(ui.Cmd|ui.Shift, ui.KeyBackslash, func() {
		a.splitFocusedPane(splitVertical)
	})
	shortcut(ui.Cmd, ui.KeyR, func() {
		a.refreshAll()
	})
	shortcut(ui.Cmd, ui.KeyF, func() {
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
		shortcut(ui.Cmd, ui.Key1+ui.Key(idx), func() {
			if idx < len(a.workspaces) {
				a.selectWorkspace(a.workspaces[idx].ID)
			}
		})
	}
}

func (a *app) titleBarQuickControls(t *ui.Theme) {
	a.titleBarControls(t, func() bool {
		a.observe()
		return !a.sidebarOpen && a.connOK && a.selWorkspace() != nil
	})
}

func (a *app) titleBarControls(t *ui.Theme, active func() bool) {
	open := binding(a, &a.sidebarOpen)
	button := func(key string, icon uiIcon, label, tip string, click func()) ui.Element {
		btn := ui.ButtonBase().Key(key).Label(a.localeText(label)).Tooltip(a.localeText(tip)).OnClick(onUI(a, click)).
			Style(style.Width(26), style.Height(26), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center), style.Hover(style.Background(t.SurfaceHover)))
		btn.Children(func() { renderUIIcon(icon, 14, t.TextMuted) })
		return btn
	}
	button("tb-sidebar", iconSidebar, "切换工作区栏", "展开/收起工作区栏 ⌘B", func() {
		a.sidebarOpen = !a.sidebarOpen
		a.saveLayoutIfChanged()
	}).Style(style.Background(func() style.Color {
		if open.Get() {
			return t.SurfaceHover
		}
		return style.Transparent
	}))
	button("tb-repo-group", iconGroup, "按仓库分组", "切换侧栏平铺 / 按仓库分组", a.toggleSidebarGrouped).
		Hidden(func() bool { return !open.Get() }).Style(style.Background(func() style.Color {
		a.observe()
		if a.sidebarGrouped {
			return t.SurfaceHover
		}
		return style.Transparent
	}))
	button("tb-new", iconPlus, "新建工作区", "秒开新终端工作区 ⌘N（右键可连接 SSH 主机）", a.quickNewWorkspace).
		ContextMenu(a.newWorkspaceMenu).
		Disabled(func() bool { a.observe(); return !a.connOK })

	unread := ui.NewMemo(func() int { a.observe(); return a.totalUnread() })
	bell := ui.ButtonBase().Key("tb-unread").Label(func() string {
		if count := unread.Get(); count > 0 {
			return fmt.Sprintf("🔔 %d", count)
		}
		return a.localeText("通知历史")()
	}).Tooltip(a.localeText("查看通知历史（⇧⌘U 跳到未读）")).
		Style(style.Height(26), style.MinWidth(26), style.Padding(0, 6), style.Gap(4), style.Align(style.Center), style.Justify(style.Center), style.Radius(radiusSm),
			style.Background(func() style.Color {
				a.observe()
				if unread.Get() > 0 {
					return style.Hex(a.palette().NotifyBg)
				}
				return style.Transparent
			}), style.Hover(style.Background(t.SurfaceHover)))
	bell.Children(func() {
		ui.DynamicOn(func() bool { return unread.Get() != 0 }, func(badged bool) {
			if badged {
				renderUIIcon(iconBellBadge, 13, t.Accent)
			} else {
				renderUIIcon(iconBell, 14, t.TextMuted)
			}
		})
		ui.Text(func() string { return fmt.Sprint(unread.Get()) }).Hidden(func() bool { return unread.Get() == 0 }).
			Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightSemibold)), style.FontFeatures("tnum"), style.TextColor(t.Accent))
	})
	bellOpen := binding(a, &a.notifyOpen)
	bell.OnClick(onUI(a, func() { a.notifyOpen = !a.notifyOpen }))
	ui.Show(active, func() {
		ui.Popover(bell, bellOpen, func(panel ui.Element) {
			a.notifyPopoverContent(t, func() { a.notifyOpen = false })
		})
	})
}

func titleBarPadding(c *ui.Context, fallback, right float32) func() style.Edges {
	return func() style.Edges {
		left := c.TitleBar().Get().Left
		if left > 0 {
			return style.Pad(0, right, 0, left+8)
		}
		return style.Pad(0, right, 0, fallback)
	}
}

func (a *app) rightColumn(t *ui.Theme) {
	c := ui.Current()
	ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(t.Background)).Children(func() {
		ui.Show(func() bool { a.observe(); return (!a.connOK || a.selWorkspace() == nil) && !a.sidebarOpen }, func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(titleBarHeight), style.NoShrink(true), style.Padding(titleBarPadding(c, 12, 12)), style.Gap(8), style.Align(style.Center)).
				DragWindow().Children(func() { a.titleBarControls(t, func() bool { return true }) })
		})
		ui.Box().Style(style.Grow(1), style.Width(style.Fill)).Children(func() { a.mainArea(t) })
	})
}

func (a *app) sidebar(t *ui.Theme) {
	c := ui.Current()
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(func() style.Color { a.observe(); return style.Hex(a.palette().SidebarBg) }), style.BorderColor(t.Border), style.BorderWidth(0, 1, 0, 0)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(titleBarHeight), style.NoShrink(true), style.Padding(titleBarPadding(c, 10, 8)), style.Gap(4), style.Align(style.Center)).DragWindow().Children(func() {
			ui.Spacer()
			a.titleBarControls(t, binding(a, &a.sidebarOpen).Get)
		})
		a.needsYouSection(t)
		ui.DynamicOn(func() int {
			a.observe()
			switch {
			case len(a.workspaces) == 0:
				return 0
			case a.sidebarGrouped:
				return 1
			default:
				return 2
			}
		}, func(kind int) {
			if kind == 0 {
				a.emptySidebar(t)
				return
			}
			a.workspaceList(t, kind == 1)
		})
		a.sidebarFooter(t)
	})
}

func (a *app) emptySidebar(t *ui.Theme) {
	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
		ui.Show(func() bool { a.observe(); return a.connecting }, func() {
			ui.Spinner()
			ui.Text(a.localeText("启动工作区中…")).Style(style.FontSize(12), style.TextColor(t.TextMuted))
		}, func() {
			ui.Text(a.localeText("暂无工作区")).Style(style.FontSize(13), style.TextColor(t.TextMuted))
			ui.Button(a.localeText("＋ 新建工作区")).Key("sb-empty-new").Style(style.Height(28)).
				Disabled(func() bool { a.observe(); return !a.connOK }).OnClick(onUI(a, a.quickNewWorkspace))
			ui.Show(func() bool { a.observe(); return len(a.savedSessions) > 0 }, func() {
				ui.Button(func() string { a.observe(); return trf("↺ 恢复上次会话 (%d)", len(a.savedSessions)) }).Key("sb-empty-restore").Style(style.Height(28)).
					Disabled(func() bool { a.observe(); return !a.connOK || a.restoringSession }).OnClick(onUI(a, a.restoreSavedSessionAction))
			})
		})
	})
}

type workspaceListItem struct {
	key, sid, label string
	header          bool
}

func (a *app) workspaceList(t *ui.Theme, grouped bool) {
	items := ui.NewMemoFunc(func() []workspaceListItem {
		a.observe()
		out := make([]workspaceListItem, 0, len(a.workspaces))
		appendRow := func(ws client.Workspace) {
			out = append(out, workspaceListItem{key: ws.ID, sid: ws.ID, label: ws.Name})
		}
		if !grouped {
			for _, ws := range a.workspaces {
				appendRow(ws)
			}
			return out
		}
		boundary := a.pinnedWorkspaceCount()
		for _, ws := range a.workspaces[:boundary] {
			appendRow(ws)
		}
		unpinned := a.workspaces[boundary:]
		for _, row := range buildGroupedSidebarRows(unpinned, a.collapsedRepos) {
			if row.isHeader {
				out = append(out, workspaceListItem{key: "hdr:" + row.group.key, label: row.group.label, header: true})
			} else {
				appendRow(unpinned[row.wsIdx])
			}
		}
		return out
	}, slices.Equal[[]workspaceListItem])
	selected := binding(a, &a.selID)
	list := ui.List(items, func(it workspaceListItem) string { return it.key }, func(it workspaceListItem, row ui.ListRow) {
		if it.header {
			ui.DynamicOn(func() struct {
				count     int
				label     string
				collapsed bool
				pal       themePalette
			} {
				a.observe()
				key := strings.TrimPrefix(it.key, "hdr:")
				for _, g := range groupWorkspacesByRepo(a.workspaces[a.pinnedWorkspaceCount():]) {
					if g.key == key {
						return struct {
							count     int
							label     string
							collapsed bool
							pal       themePalette
						}{len(g.indices), g.label, a.collapsedRepos[key], a.palette()}
					}
				}
				return struct {
					count     int
					label     string
					collapsed bool
					pal       themePalette
				}{}
			}, func(snapshot struct {
				count     int
				label     string
				collapsed bool
				pal       themePalette
			}) {
				if snapshot.count > 0 {
					a.repoGroupHeaderRow(t, repoGroup{key: strings.TrimPrefix(it.key, "hdr:"), label: snapshot.label}, snapshot.count)
				}
			})
			return
		}
		a.workspaceRow(row, t, it.sid)
	}).Header(func(it workspaceListItem) bool { return it.header }).RowLabel(func(it workspaceListItem) string { return it.label }).Select(selected)
	if grouped {
		list.Key("workspace-grouped-list")
	} else {
		list.Key("workspace-list")
		list.Reorder(func(rows []int, to int) {
			a.reorderWorkspaceTabs(rows, to)
			a.publish()
		})
	}
	list.Style(style.Grow(1), style.Width(style.Fill), style.Padding(4, 8, 4, 8), style.Gap(2)).OnChange(onUI(a, func() { a.selectWorkspace(selected.Peek()) }))
}

func (a *app) sidebarFooter(t *ui.Theme) {
	ui.Row().Style(style.Width(style.Fill), style.Height(32), style.Padding(0, 8, 2, 8), style.Gap(6), style.Align(style.Center)).Children(func() {
		wtBtn := ui.SplitButton("＋ Worktree")
		wtBtn.Group.Style(style.Height(24), style.Radius(radiusSm)).Disabled(func() bool { a.observe(); return !a.connOK })
		wtBtn.Button.Style(style.FontSize(11), style.TextColor(t.TextMuted), style.Padding(0, 8)).Tooltip(a.localeText("新建 Worktree / Agent 工作区 ⇧⌘N"))
		wtBtn.Arrow.Label(a.localeText("新建工作区选项")).Style(style.Padding(0, 5)).Tooltip(a.localeText("选择新建工作区方式"))
		wtBtn.Arrow.PopoverMenuButton(func(m *ui.Menu) {
			a.newWorkspaceMenu(m)
			var available []string
			for _, ag := range a.visibleSelectableAgents() {
				if ag.Available && ag.Name != "" && ag.Name != "shell" && !strings.EqualFold(strings.TrimSpace(ag.Name), "demo") {
					available = append(available, ag.Name)
				}
			}
			if len(available) != 0 {
				m.Separator()
				for _, name := range available {
					m.Item(tr("新建 ") + name + tr(" 工作区…")).OnClick(onUI(a, func() { a.openCreateWithAgent(name) }))
				}
			}
			m.Separator()
			m.Item(tr("管理 Agent 接入…")).OnClick(onUI(a, a.openAgentSettingsModal))
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Side: ui.SideTop, Align: style.End}})
		wtBtn.Button.OnClick(onUI(a, a.openCreate))
		ui.Spacer()
		a.daemonUpgradeButton()
		ui.Text("●").Style(style.FontSize(9), style.TextColor(func() style.Color {
			a.observe()
			if a.connecting {
				return t.Warning
			}
			if a.connOK {
				return t.Success
			}
			return t.Danger
		})).Tooltip(func() string {
			a.observe()
			if a.connecting {
				return a.localeText("正在连接 daemon…")()
			}
			if a.connOK && a.cli != nil {
				return a.cli.Base + " · " + a.repoDir
			}
			return a.errMsg
		})
		ui.DynamicOn(a.uiLocale.Get, func(string) {
			iconButton("sb-settings", iconGear, 12, 22, 22, tr("设置与 Agent 接入"), tr("打开设置与 Agent 接入面板"), t.TextMuted, style.Transparent, false, onUI(a, a.openAgentSettingsModal))
			iconButton("sb-refresh", iconRefresh, 12, 22, 22, tr("刷新"), tr("刷新工作区 ⌘R"), t.TextMuted, style.Transparent, false, onUI(a, a.refreshAll))
		})
	})
}

func (a *app) refreshSidebarPRs() {
	for i := range a.workspaces {
		a.refreshPRStatusAsync(&a.workspaces[i])
	}
}

func agentStateMeta(st, kind string, progress *int) (sym, label string, col style.Color) {
	return agentStateMetaFor(darkPalette, st, kind, progress)
}

func (a *app) repoGroupHeaderRow(t *ui.Theme, group repoGroup, count int) {
	pal := a.palette()
	collapsed := a.collapsedRepos[group.key]
	chev := iconChevronDown
	if collapsed {
		chev = iconChevronRight
	}
	bg := style.Hex(pal.SidebarBg)

	hdr := ui.ButtonBase().Key("sb-repo-hdr-"+group.key).
		Style(style.Width(style.Fill), style.Height(24), style.Padding(0, 6, 0, 6), style.Gap(5), style.Radius(radiusSm), style.Background(bg), style.Hover(style.Background(style.Hex(pal.SurfaceHov))), style.Align(style.Center)).Label(group.label).Tooltip(group.key)

	hdr.Children(func() {
		renderUIIcon(chev, 10, t.TextMuted)
		renderUIIcon(iconFolder, 12, style.Hex(pal.Branch))

		ui.Text(group.label).Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(t.TextMuted), style.SingleLine(true), style.Grow(1))

		ui.Textf("%d", count).Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(style.Hex(pal.TextFaint)), style.NoShrink(true))
	})
	hdr.OnClick(onUI(a, func() { a.toggleRepoCollapsed(group.key) }))
}

type workspaceCardSnapshot struct {
	workspace *client.Workspace
	pr        *client.PRStatus
	tab       workspaceTabState
	selected  bool
	palette   themePalette
	locale    string
}

func (a *app) workspaceRow(row ui.ListRow, t *ui.Theme, sid string) {
	card := ui.NewMemoFunc(func() workspaceCardSnapshot {
		a.observe()
		state := workspaceCardSnapshot{selected: row.Selected(), palette: a.palette(), locale: a.uiLocale.Get(), tab: a.workspaceTabs[sid]}
		if ws := a.findWorkspace(sid); ws != nil {
			copy := *ws
			copy.Ports = a.sidebarPorts(ws)
			a.applySSHGitInfo(&copy)
			state.workspace = &copy
			state.pr = a.workspacePrimaryPR(sid)
		}
		return state
	}, func(x, y workspaceCardSnapshot) bool {
		if x.selected != y.selected || x.palette != y.palette || x.locale != y.locale || x.tab != y.tab || !reflect.DeepEqual(x.pr, y.pr) {
			return false
		}
		return reflect.DeepEqual(x.workspace, y.workspace)
	})
	ui.Dynamic(func() {
		state := card.Get()
		if state.workspace != nil {
			a.renderWorkspaceCard(t, state.workspace, state.tab, state.selected, false)
		}
	})
}

func (a *app) renderWorkspaceCard(t *ui.Theme, s *client.Workspace, tab workspaceTabState, sel, hovered bool) {
	pal := a.palette()
	tip := trDaemon(s.StateReason.Detail)
	if s.StateReason.Source != "" {
		tip = fmt.Sprintf("[%s] %s", s.StateReason.Source, tip)
	}
	if s.StateReason.Rule != "" {
		tip += " (" + s.StateReason.Rule + ")"
	}

	hover := ui.NewSignal(hovered)
	bg := style.Hex(pal.SidebarBg)
	attrs := []style.Attr{style.Width(style.Fill), style.Radius(t.Radius), style.Padding(10, 12), style.Hover(style.Background(style.Hex(pal.SurfaceHov)))}
	switch {
	case sel:
		bg = style.Hex(pal.SurfaceSel)
		attrs = append(attrs, style.Background(bg), style.BorderWidth(1), style.BorderColor(style.Hex(pal.SelTrack)))
	case s.AgentState == "blocked":
		bg = style.Hex(pal.HoneyBg)
		attrs = append(attrs, style.Background(bg), style.BorderWidth(0, 0, 0, 2), style.BorderColor(style.Hex(pal.Honey)))
	}
	card := ui.Row().Key("sb-card-" + s.ID).Style(attrs...).Tooltip(tip).OnHover(hover.Set)
	card.ContextMenu(func(m *ui.Menu) {
		a.workspaceTabMenu(m, s.ID)
		m.Separator()
		m.Item(tr("新开终端标签页")).OnClick(onUI(a, func() {
			a.addShellTab(s.ID)
		}))
		m.Item(tr("重命名工作区…")).OnClick(onUI(a, func() {
			a.openRename(s.ID)
		}))
		m.Item(tr("新建 Worktree 隔离工作区…")).OnClick(onUI(a, func() {
			a.openCreate()
		}))
		m.Item(tr("查看 Diff 评审")).OnClick(onUI(a, func() {
			a.selectWorkspace(s.ID)
			a.openDiffTab(s.ID)
		}))
		if isSSHWorkspace(s) {
			m.Item(tr("打开远端端口…")).OnClick(onUI(a, func() { a.openSSHPorts(s) }))
			for _, t := range a.sshPorts.tunnels[s.ID] {
				m.Item(trf("断开端口 %d", t.remotePort)).OnClick(onUI(a, func() { a.stopSSHTunnel(s.ID, t) }))
			}
			m.Item(tr("接入远端 Agent 状态…")).OnClick(onUI(a, func() { a.askSSHHooks(s.SSHHost, true) }))
			m.Item(tr("移除远端 Agent 状态…")).OnClick(onUI(a, func() { a.askSSHHooks(s.SSHHost, false) }))
		}
		if s.AgentSessionID != "" {
			m.Item(tr("续接 Agent 对话 (Resume)")).OnClick(onUI(a, func() {
				a.resumeWorkspaceMain(s.ID)
			}))
		}
		m.Item(tr("重启主终端")).OnClick(onUI(a, func() {
			a.restartWorkspaceMain(s.ID)
		}))
		m.Separator()
		archLabel := tr("关闭工作区")
		if s.Kind == "worktree" {
			archLabel = tr("归档并清理 Worktree")
		}
		m.Item(archLabel).Danger().OnClick(onUI(a, func() {
			a.requestArchive(s.ID)
		}))
	})

	titleCol := style.Hex(pal.Text)
	subCol := style.Hex(pal.Muted)
	branchCol := style.Hex(pal.Branch)
	if sel {
		titleCol = style.Hex(pal.SelTitle)
		subCol = style.Hex(pal.SelSub)
		branchCol = style.Hex(pal.SelBranch)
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
	if isSSHWorkspace(s) {
		dirs = nil
		if s.Branch != "" {
			dirs = []client.DirEntry{{Branch: s.Branch}}
		}
	} else if len(dirs) == 0 {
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
		ui.Column().Style(style.Gap(4), style.Grow(1)).Children(func() {
			// 第 1 行：粗体工作区标题（支持行内重命名）+ 右侧未读/多标签/评审角标 + 悬浮关闭按钮
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				workspaceTabIndicators(tab, pal, bg, hover.Get)
				title := s.Name
				if title == "" {
					title = s.Branch
				}
				draft := ui.NewSignal(title)
				// EditableText 自带 5 点左边距（改名时输入框的边框和内边距），往回收，标题才和下面几行对齐。
				ui.EditableText(draft).Key("sb-title-"+s.ID).
					Style(style.MarginLeft(-5), style.FontSize(13), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(titleCol), style.Grow(1)).
					OnChange(onUI(a, func() { a.renameWorkspaceInline(s.ID, draft.Peek()) }))

				if s.UnreadCount > 0 {

					ui.Badge(fmt.Sprintf("● %d", s.UnreadCount)).
						Style(style.Background(style.Hex(pal.NotifyBg)), style.TextColor(style.Hex(pal.Notify)), style.FontWeight(style.Weight(
							uiWeightSemibold)), style.FontFeatures("tnum"))
				} else if len(s.Terminals) > 1 {

					ui.Textf("×%d", len(s.Terminals)).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(subCol))
				}

				if symRV, colRV := reviewMiniFor(pal, s.ReviewState); symRV != "" {

					ui.Text(symRV).Style(style.FontSize(11), style.TextColor(colRV))
				}
				ui.Show(hover.Get, func() {
					archTip := tr("关闭工作区")
					if s.Kind == "worktree" {
						archTip = tr("归档并清理 Worktree")
					}
					iconButton("sb-close-"+s.ID, iconClose, 10, 18, 18, tr("关闭工作区 ")+s.Name, archTip,
						subCol, style.Transparent, false, onUI(a, func() { a.requestArchive(s.ID) }))
				})
			})

			// 第 2 行（按需）：最新通知摘要（如 Claude 等待确认 / Task completed，选中态同样保留展示）
			if notifySummary != "" {

				ui.Text(notifySummary).Style(style.FontSize(11), style.TextColor(notifyCol), style.SingleLine(true))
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
			ui.Row().Style(style.Width(style.Fill), style.Gap(5), style.Align(style.Center)).Children(func() {

				ui.Text(sym+" "+stLabel).Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(stCol), style.SingleLine(true), style.NoShrink(true))

				if badgeAgent != "" && badgeAgent != "shell" {

					ui.Text("["+badgeAgent+"]").Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily), style.TextColor(subCol), style.SingleLine(true), style.NoShrink(true))
				}

				if extra != "" {

					ui.Text("· "+shortenTabTitle(extra, 28)).Style(style.FontSize(11), style.TextColor(subCol), style.SingleLine(true), style.Grow(1))
				}
			})

			if badge := reviewBadge(s.ReviewLoop); badge != "" {
				col := subCol
				if reviewWaitsForUser(s.ReviewLoop) {
					col = style.Hex(pal.Warn)
				}
				ui.Text(badge).Style(style.FontSize(11), style.TextColor(col), style.SingleLine(true))
			}

			// 进度条（OSC 7501 working / blocked 上报 progress 时展示）

			if s.StatusProgress != nil && (s.AgentState == "working" || s.AgentState == "blocked") {
				pct := max(0, min(100, *s.StatusProgress))
				fillCol := stCol
				trackCol := style.Hex(pal.Border)
				if sel {
					trackCol = style.Hex(pal.SelTrack)
				}

				ui.Row().Style(style.Width(style.Fill), style.Height(2), style.Radius(1), style.Background(trackCol)).Children(func() {
					if pct > 0 {

						ui.Box().Style(style.Height(style.Fill), style.Grow(float32(pct)), style.Radius(1), style.Background(fillCol))
					}
					if pct < 100 {

						ui.Box().Style(style.Height(style.Fill), style.Grow(float32(100-pct)))
					}
				})
			}

			// 子任务指示条（OSC 7501 带 id 上报多个 sub-agent/子任务时展示）

			if len(s.SubTasks) > 0 {
				limit := min(3, len(s.SubTasks))
				ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					for i := 0; i < limit; i++ {
						sub := s.SubTasks[i]
						_, _, subCol := agentStateMetaFor(pal, sub.State, sub.Kind, sub.Progress)
						lbl := sub.Title
						if lbl == "" {
							lbl = sub.ID
						}
						lbl = shortenTabTitle(lbl, 12)
						ui.Row().Style(style.Gap(3), style.Align(style.Center)).Children(func() {

							ui.Text("●").Style(style.FontSize(7), style.TextColor(subCol), style.NoShrink(true))

							ui.Text(lbl).Style(style.FontSize(10), style.TextColor(subCol), style.SingleLine(true))
						})
					}
					if len(s.SubTasks) > limit {

						ui.Textf("+%d", len(s.SubTasks)-limit).Style(style.FontSize(10), style.TextColor(subCol), style.NoShrink(true))
					}
				})
			}

			// 第 4..N 行：每个活跃窗格的分支（含 dirty * + PR 徽标 + Diff 计数）与完整路径

			if isSSHWorkspace(s) {
				ui.Text(sshWorkspaceLabel(s)).Style(style.FontSize(11), style.TextColor(subCol), style.SingleLine(true))
			}
			for idx, ent := range dirs {
				if ent.Branch != "" {
					br := ent.Branch
					if ent.Dirty {
						br += "*"
					}
					hasDiff := idx == 0 && (s.DiffAdd > 0 || s.DiffDel > 0 || s.DiffFiles > 0)
					hasPR := idx == 0 && pr != nil && pr.Number > 0
					drift := ""
					if idx == 0 && ent.Branch == s.Branch {
						drift = aheadBehindShort(s.Ahead, s.Behind)
					}
					if hasDiff || hasPR || drift != "" {
						ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {

							ui.Text(br).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.TextColor(branchCol), style.SingleLine(true), style.Grow(1), style.Shrink(1))
							if drift != "" {
								ui.Text(drift).Key("sb-drift-"+s.ID).Tooltip(trf("和 %s 相比：%s（提交数）", s.BaseBranch, aheadBehindLabel(s.Ahead, s.Behind))).
									Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(subCol), style.NoShrink(true))
							}
							if hasPR {
								a.sidebarPRBadge(s.ID, pr, sel)
							}
							if hasDiff {
								a.sidebarDiffBadge(s, sel)
							}
						})
					} else {

						ui.Text(br).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.TextColor(branchCol), style.SingleLine(true))
					}
				}
				if ent.Cwd != "" {

					ui.Text(a.shortHomePath(ent.Cwd)).Style(style.FontSize(11), style.TextColor(subCol), style.SingleLine(true))
				}
			}

			// 末行：监听端口，独占一行，可点击直接在右侧内嵌 WebView 预览
			if portsStr != "" {
				a.sidebarPortsRow(s, portsStr, portCol)
			}
		})
	})

}

func (a *app) sidebarPRBadge(wid string, pr *client.PRStatus, sel bool) {
	if pr == nil || pr.Number <= 0 {
		return
	}
	pal := a.palette()
	prCol := style.Hex(pal.Muted)
	switch strings.ToUpper(strings.TrimSpace(pr.State)) {
	case "OPEN":
		if pr.IsDraft {
			prCol = style.Hex(pal.Warn)
		} else {
			prCol = style.Hex(pal.Success)
		}
	case "MERGED":
		prCol = style.Hex(pal.Accent)
	}
	if sel {
		prCol = style.Hex(pal.SelTitle)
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

	btn := ui.ButtonBase().Key("sb-pr-"+wid).Style(style.Height(16), style.NoShrink(true), style.Padding(0, 5, 0, 5), style.Radius(radiusXs), style.Background(prCol.Alpha(0.14)), style.Align(style.Center)).Label(lbl).Tooltip(tip)
	btn.Children(func() {

		ui.Text(lbl).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(prCol))
	})
	if pr.URL != "" {
		btn.ContextMenu(func(m *ui.Menu) {

			m.Item(tr("在浏览器打开 ") + lbl).OnClick(onUI(a, func() {
				if !a.skipDial {
					_ = mygo.Shell.OpenExternal(pr.URL)
				}
			}))
			m.Item(tr("复制链接")).OnClick(onUI(a, func() {
				a.copyReviewURL(pr.URL)
			}))
			m.Item(tr("在 Web Tab 打开")).OnClick(onUI(a, func() {
				a.openWebPreview(pr.URL)
			}))
		})
	}

	btn.OnClick(onUI(a, func() {
		if !a.skipDial && pr.URL != "" {
			_ = mygo.Shell.OpenExternal(pr.URL)
		}
	}))
}

func (a *app) sidebarPortsRow(s *client.Workspace, portsStr string, portCol style.Color) {
	wid := s.ID
	limit := min(3, len(s.Ports))
	// 往左收掉第一个按钮的内边距，端口号才和上面几行对齐。
	ui.Row().Style(style.Width(style.Fill), style.MarginLeft(-4), style.Gap(4), style.Align(style.Center)).Label(portsStr).Children(func() {

		for i := 0; i < limit; i++ {
			port := s.Ports[i]
			lbl := fmt.Sprintf(":%d", port)
			targetURL := fmt.Sprintf("http://127.0.0.1:%d", port)
			btn := ui.ButtonBase().Key(fmt.Sprintf("sb-port-%s-%d", wid, port)).
				Style(style.Height(16), style.Padding(0, 4, 0, 4), style.Radius(radiusXs), style.Align(style.Center)).
				Label(lbl).Tooltip(tr("内嵌 WebView 预览 ") + targetURL)

			btn.Children(func() {
				ui.Text(lbl).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(portCol), style.SingleLine(true))
			})
			btn.OnClick(onUI(a, func() {
				a.selectWorkspace(wid)
				a.openWebPreview(targetURL)
			}))
		}

		if len(s.Ports) > limit {
			ui.Textf("+%d", len(s.Ports)-limit).Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(portCol), style.SingleLine(true))
		}
	})
}

func (a *app) sidebarDiffBadge(s *client.Workspace, sel bool) {
	pal := a.palette()
	wid := s.ID
	txtCol := style.Hex(pal.Muted)
	if sel {
		txtCol = style.Hex(pal.SelSub)
	}
	label := trf("%d 文件", s.DiffFiles)
	if s.DiffAdd > 0 || s.DiffDel > 0 {
		label = fmt.Sprintf("+%d −%d", s.DiffAdd, s.DiffDel)
	}
	tip := trf("%d 个文件改动 (+%d −%d) · 点击打开 Diff 评审", s.DiffFiles, s.DiffAdd, s.DiffDel)
	btn := ui.ButtonBase().Key("sb-diff-"+wid).Style(style.Height(16), style.NoShrink(true), style.Padding(0, 4, 0, 4), style.Gap(3), style.Radius(radiusXs), style.Background(style.Transparent), style.Align(style.Center)).Label(label).Tooltip(tip)
	btn.Children(func() {

		ui.Text(label).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(txtCol))
	})
	btn.OnClick(onUI(a, func() {
		a.selectWorkspace(wid)
		a.invalidateDiff(wid)
		a.openDiffTab(wid)
	}))
}

func (a *app) mainArea(t *ui.Theme) {
	workspace := ui.NewMemo(func() string {
		a.observe()
		if ws := a.selWorkspace(); ws != nil {
			return ws.ID
		}
		return ""
	})
	connected := func() bool { a.observe(); return a.connOK }
	// Keep pane, terminal and WebView mounts through a transient disconnect.
	ui.Box().Hidden(func() bool { return !connected() || workspace.Get() == "" }).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.DynamicOn(workspace.Get, func(id string) {
			if ws := a.findWorkspace(id); ws != nil {
				a.terminalWorkspace(t, ws)
			}
		})
	})
	ui.Show(func() bool { return !connected() || workspace.Get() == "" }, func() { a.emptyMainArea(t) })
}

func (a *app) emptyMainArea(t *ui.Theme) {
	ui.Dynamic(func() {
		a.observe()

		if a.connecting && len(a.workspaces) == 0 {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(10)).Children(func() {
				ui.Spinner()

				ui.Text(tr("正在启动本地终端工作台…")).Style(style.FontSize(13), style.TextColor(t.TextMuted))
			})
			return
		}
		if !a.connOK {
			a.errorState(t)
			return
		}
		s := a.selWorkspace()

		if s == nil {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(12)).Children(func() {
				logoMark(56)
				ui.Text(tr("还没有活跃工作区")).Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)))

				ui.Text(tr("按 ⌘N 秒开终端工作区，或按 ⇧⌘N 新建 Worktree / Agent 工作区")).Style(style.FontSize(12), style.TextColor(t.TextMuted))
				ui.Row().Style(style.Gap(8)).Children(func() {
					if len(a.savedSessions) > 0 {
						restoreLbl := trf("↺ 恢复上次会话 (%d 个工作区)", len(a.savedSessions))
						if a.restoringSession {
							restoreLbl = tr("正在恢复会话…")
						}
						ui.PrimaryButton(restoreLbl).Key("empty-restore-session").
							Disabled(a.restoringSession).
							OnClick(onUI(a, a.restoreSavedSessionAction))
						ui.Button(tr("＋ 新建工作区")).Key("empty-new-ws").OnClick(onUI(a, a.quickNewWorkspace))
					} else {
						ui.PrimaryButton(tr("＋ 新建工作区")).Key("empty-new-ws").OnClick(onUI(a, a.quickNewWorkspace))
					}
					ui.Button(tr("新建 Worktree / Agent…")).Key("empty-new-wt").OnClick(onUI(a, a.openCreate))
					ui.Button(tr("连接 SSH 主机…")).Key("empty-new-ssh").OnClick(onUI(a, a.openCreateSSH))
				})
			})
			return
		}

	})
}

func (a *app) errorState(t *ui.Theme) {
	pal := a.palette()
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(12)).Children(func() {

		ui.Text(tr("✘ 无法连接 daemon")).Style(style.FontSize(16), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(style.Hex(pal.Danger)))

		if a.errMsg != "" {

			ui.Text(a.errMsg).Style(style.FontSize(12), style.TextColor(t.TextMuted))
		}

		ui.Text("hivetty -daemon -addr "+a.listenAddr).
			Style(style.FontSize(12), style.Font(a.codeFontFamily()), style.Background(style.Hex(pal.Surface)), style.Radius(radiusSm), style.Padding(6, 10, 6, 10))
		ui.PrimaryButton(tr("重连")).Key("err-reconnect").OnClick(onUI(a, a.connect))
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
		// 成功时本进程已从副本重新开始，不会走到下一行。要赶在准备环境之前，那一步可能要一两秒，不值得做两遍。
		if err := runFromOwnCopy(addr); err != nil {
			log.Printf("hivettyd: 不能从副本运行，改为直接运行应用里的程序: %v", err)
		}
	}
	bootstrapProcessEnv()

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
		a.ensureSignals()
		a.syncUILocale(mygo.App.Locale())
		buildMenu()
		offLocale := mygo.App.OnLocaleChanged(func(locale string) {
			a.update(func() {
				a.syncUILocale(locale)
				a.langChoice = languageChoiceForTag(mygo.App.ChosenLocale())
				buildMenu()
			})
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
		a.updateMu.Lock()
		a.postedWin = win
		a.updateMu.Unlock()
		a.attachUpdater(nativeUpdateBackend{})
		onUI(a, a.connect)()

		win.OnClosed(func() {
			a.winClosed = true
			offLocale()
			a.clearConfirm()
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
