// agentor — 终端优先的轻量并行 agent 工作台（MyGo v0.10.0 native UI）。
//
// 定位：首先是一把开箱即用的原生终端（Ghostty VT + GPU 渲染 + 多 Tab/分屏），
// 其次是轻量化的 herdr（daemon 持久托管 PTY、关窗不死、语义状态检测），
// 再叠加轻量化的 Orca（Git Worktree 隔离、Diff 行内批注回流终端、安全合并与归档）。
//
// 用法：
//
//	agentor                      # 单命令直接启动：自动连接/拉起 daemon 并打开本地终端
//	agentor -repo /path/to/repo  # 指定仓库或目录
//	agentor -daemon              # 仅以无头 daemon 模式运行
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"agentor/client"
)

// ── Design Tokens（深色 Parallel Deck）──
const (
	tkBg           = "#0D1117"
	tkSurface      = "#151B23"
	tkSurfaceHov   = "#1B232E"
	tkSurfaceSel   = "#13292D"
	tkBorder       = "#272F3A"
	tkBorderStrong = "#3A4552"
	tkText         = "#E6EDF3"
	tkMuted        = "#9AA7B4"
	tkAccent       = "#2DD4BF"
	tkAccentHover  = "#1FB8A5"
	tkAccentPress  = "#17A092"
	tkAccentText   = "#052E2B"
	tkSuccess      = "#3FB950"
	tkWarn         = "#E3B341"
	tkDanger       = "#F85149"
	tkTerminalBg   = "#0A0E13"
)

const (
	confirmTTL          = 3 * time.Second
	blockedCooldown     = 30 * time.Second
	defaultWindowWidth  = 1240
	defaultWindowHeight = 780
)

func parallelTheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = ui.Hex(tkBg)
	t.Surface = ui.Hex(tkSurface)
	t.SurfaceHover = ui.Hex(tkSurfaceHov)
	t.SurfacePressed = ui.Hex(tkBorder)
	t.Border = ui.Hex(tkBorder)
	t.Text = ui.Hex(tkText)
	t.TextMuted = ui.Hex(tkMuted)
	t.Accent = ui.Hex(tkAccent)
	t.AccentHover = ui.Hex(tkAccentHover)
	t.AccentPressed = ui.Hex(tkAccentPress)
	t.AccentText = ui.Hex(tkAccentText)
	t.Danger = ui.Hex(tkDanger)
	t.Warning = ui.Hex(tkWarn)
	t.Success = ui.Hex(tkSuccess)
	t.Selection = ui.Hex(tkAccent).Alpha(0.15)
	t.Focus = ui.Hex(tkAccent)
	t.Radius = 6
	t.FontSize = 13
	return t
}

func parallelTerminalTheme() *terminal.Theme {
	tt := terminal.DarkTheme()
	tt.Background = ui.Hex(tkTerminalBg)
	tt.Foreground = ui.Hex(tkText)
	tt.Cursor = ui.Hex(tkAccent)
	tt.CursorText = ui.Hex(tkAccentText)
	tt.Selection = ui.Hex(tkAccent).Alpha(0.25)
	return tt
}

func agentBadgeColor(name string) ui.Color {
	switch name {
	case "claude":
		return ui.Hex("#E58C4B")
	case "codex":
		return ui.Hex("#2DD4BF")
	case "opencode":
		return ui.Hex("#B085F5")
	case "shell":
		return ui.Hex("#7BA7D9")
	case "demo":
		return ui.Hex("#8B98A5")
	default:
		return ui.Hex("#7BA7D9")
	}
}

// app 是窗口状态的唯一权威来源。view 是它的纯函数：
// MyGo 在主线程上每帧调用 view；从其他 goroutine 改状态必须经 a.update / mygo.RunOnMain。
type app struct {
	cli         *client.Client
	listenAddr  string
	repoDir     string
	repoIsGit   bool
	autostart   bool
	stopDaemon  func()
	skipDial    bool // 单测中跳过 WS 实际网络拨号

	sessions []client.Session
	agents   []client.Agent
	selID    string
	selRow   int
	listSt   ui.ListState

	// 布局状态
	sidebarOpen bool
	leftSize    float32
	diffOpen    bool
	centerPct   float32

	// 终端多 Tab / 分屏缓存与字体缩放
	termViews    map[string]*termEntry
	sessionUIs   map[string]*sessionUI
	termFontSize float32

	// 终端搜索栏
	termFinding   bool
	termQuery     string
	termLastQuery string
	termSearch    terminal.SearchStatus
	termMatchIdx  int

	// Diff 抽屉缓存与批注
	diffMap      map[string]*client.Diff
	diffFile     map[string]string
	diffLoad     map[string]bool
	diffStates   map[string]*parsedFileDiff
	diffLayout   int
	diffWrap     bool
	diffFileList ui.ListState
	diffFileRow  int
	comments     map[string][]*diffComment
	commentSeq   int

	// 新建会话弹窗
	createOpen bool
	fKind      int
	fName      string
	fAgent     string
	fBranch    string
	fPrompt    string
	fErr       string

	// 内联二次确认（c.Now/c.After 驱动）
	confirmMerge bool
	confirmUntil time.Time

	// 连接与反馈
	connOK        bool
	connecting    bool
	errMsg        string
	pendingToasts []ui.Toast
	prevStates    map[string]string
	blockedNotify map[string]time.Time

	win    *mygo.Window
	ctx    context.Context
	cancel context.CancelFunc
}

func (a *app) update(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	fn()
}

func (a *app) notify(message string) {
	a.pendingToasts = append(a.pendingToasts, ui.Toast{ID: message, Title: message})
}

func (a *app) notifyErr(title string, err error) {
	a.pendingToasts = append(a.pendingToasts, ui.Toast{
		Title:       title,
		Description: err.Error(),
		Type:        "error",
	})
}

func (a *app) clearConfirm() {
	a.confirmMerge = false
	a.confirmUntil = time.Time{}
}

// ── 状态表达 ──

func stateColor(st string) ui.Color {
	switch st {
	case "working":
		return ui.Hex(tkSuccess)
	case "blocked":
		return ui.Hex(tkWarn)
	case "exited":
		return ui.Hex(tkMuted)
	default:
		return ui.Hex(tkMuted)
	}
}

func stateSymbol(st string) string {
	switch st {
	case "working", "idle":
		return "●"
	case "blocked":
		return "⚠"
	case "exited":
		return "○"
	default:
		return "·"
	}
}

func statusLabel(st string) string {
	switch st {
	case "working":
		return "工作中"
	case "blocked":
		return "待确认"
	case "idle":
		return "空闲"
	case "exited":
		return "已退出"
	case "pending":
		return "待启动"
	case "running":
		return "运行中"
	case "done":
		return "已完成"
	case "failed":
		return "失败"
	default:
		return st
	}
}

func reviewMini(v string) (string, ui.Color) {
	switch v {
	case "approved":
		return "✔", ui.Hex(tkSuccess)
	case "rejected":
		return "✘", ui.Hex(tkDanger)
	case "merged":
		return "⇥", ui.Hex(tkText)
	default:
		return "", ui.Hex(tkMuted)
	}
}

func (a *app) findSession(sid string) *client.Session {
	for i := range a.sessions {
		if a.sessions[i].ID == sid {
			return &a.sessions[i]
		}
	}
	return nil
}

func (a *app) selSession() *client.Session {
	if s := a.findSession(a.selID); s != nil {
		return s
	}
	if len(a.sessions) > 0 {
		return &a.sessions[0]
	}
	return nil
}

func (a *app) selectSession(sid string) {
	if a.selID == sid {
		return
	}
	a.selID = sid
	a.clearConfirm()
	a.resetTermSearch()
}

func (a *app) upsertSession(s client.Session) {
	for i := range a.sessions {
		if a.sessions[i].ID == s.ID {
			a.sessions[i] = s
			return
		}
	}
	a.sessions = append(a.sessions, s)
}

func (a *app) removeSessionLocal(sid string) {
	a.closeSessionTermEntries(sid)
	delete(a.sessionUIs, sid)
	delete(a.comments, sid)
	a.invalidateDiff(sid)
	out := a.sessions[:0]
	for _, s := range a.sessions {
		if s.ID != sid {
			out = append(out, s)
		}
	}
	a.sessions = out
	if a.selID == sid {
		a.selID = ""
		if len(a.sessions) > 0 {
			a.selID = a.sessions[0].ID
		}
	}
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
				a.errMsg = err.Error()
			})
			return
		}
		h, herr := a.cli.HealthInfo()
		ags, _ := a.cli.AgentsV1()
		ss, lerr := a.cli.ListSessions()
		if lerr != nil {
			a.update(func() {
				a.connecting = false
				a.connOK = false
				a.errMsg = lerr.Error()
			})
			return
		}

		// 终端优先：若 daemon 里还没有任何会话，自动在当前目录开一个默认 shell 终端！
		if len(ss) == 0 && herr == nil {
			name := filepath.Base(h.Repo)
			if name == "" || name == "." || name == string(filepath.Separator) {
				name = "shell"
			}
			if created, cerr := a.cli.CreateSession(client.CreateSessionRequest{
				Name: name, Agent: "shell", Kind: "local",
			}); cerr == nil {
				ss = []client.Session{created}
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
			if h.Repo != "" {
				a.repoDir = h.Repo
				a.repoIsGit = h.Git
			}
			a.agents = ags
			a.sessions = ss
			a.recordStates(ss, false)
			if a.selID == "" && len(ss) > 0 {
				a.selID = ss[0].ID
			}
		})
		a.startPolling(ctx)
	}()
}

func (a *app) startPolling(ctx context.Context) {
	go func() {
		tick := time.NewTicker(1500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				ss, err := a.cli.ListSessions()
				if a.win == nil {
					continue
				}
				mygo.RunOnMain(func() {
					if ctx.Err() != nil {
						return
					}
					if err != nil {
						if a.connOK {
							a.connOK = false
							a.errMsg = err.Error()
							a.win.Invalidate()
						}
						return
					}
					changed := !a.connOK || a.errMsg != "" || !sessionsEqual(a.sessions, ss)
					a.connOK = true
					a.errMsg = ""
					a.sessions = ss
					if a.selID == "" && len(ss) > 0 {
						a.selID = ss[0].ID
						changed = true
					}
					a.recordStates(ss, true)
					if changed {
						a.win.Invalidate()
					}
				})
			}
		}
	}()
}

func sessionsEqual(a, b []client.Session) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ID != y.ID || x.Name != y.Name || x.Alive != y.Alive || x.ExitCode != y.ExitCode ||
			x.Epoch != y.Epoch || x.AgentState != y.AgentState || x.ReviewState != y.ReviewState ||
			!slices.Equal(x.Terminals, y.Terminals) {
			return false
		}
	}
	return true
}

func (a *app) recordStates(ss []client.Session, notifyBlocked bool) {
	if a.prevStates == nil {
		a.prevStates = map[string]string{}
	}
	if a.blockedNotify == nil {
		a.blockedNotify = map[string]time.Time{}
	}
	now := time.Now()
	for _, s := range ss {
		prev := a.prevStates[s.ID]
		if notifyBlocked && s.AgentState == "blocked" && prev != "blocked" {
			if now.Sub(a.blockedNotify[s.ID]) >= blockedCooldown {
				a.blockedNotify[s.ID] = now
				msg := s.Name + " 需要确认"
				if s.StateReason.Detail != "" {
					msg += "：" + s.StateReason.Detail
				}
				a.notify(msg)
			}
		}
		a.prevStates[s.ID] = s.AgentState
	}
}

func (a *app) act(okMsg, failLabel string, fn func() error) {
	go func() {
		err := fn()
		a.update(func() {
			if err != nil {
				a.notifyErr(failLabel+"失败", err)
			} else if okMsg != "" {
				a.notify(okMsg)
			}
		})
	}()
}

func (a *app) archiveSession(sid string) {
	go func() {
		err := a.cli.ArchiveSession(sid)
		a.update(func() {
			if err != nil {
				var de *client.DirtyWorktreeError
				if errors.As(err, &de) {
					a.notifyErr("无法归档：worktree 有未提交改动", err)
					return
				}
				a.notifyErr("归档失败", err)
				return
			}
			a.removeSessionLocal(sid)
			a.notify("已归档会话")
		})
	}()
}

func (a *app) refreshAll() {
	if !a.connOK {
		a.connect()
		return
	}
	a.act("已刷新", "刷新 ", func() error {
		ss, err := a.cli.ListSessions()
		if err != nil {
			return err
		}
		ags, _ := a.cli.AgentsV1()
		a.update(func() {
			a.sessions = ss
			if len(ags) > 0 {
				a.agents = ags
			}
			if s := a.selSession(); s != nil && a.diffOpen {
				a.invalidateDiff(s.ID)
			}
		})
		return nil
	})
}

// ── 品牌点缀：logo mark ──
func logoMark(c *ui.Context, size float32) {
	ui.Box(c).Size(size, size).Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(r, ui.Hex(tkAccent), 6)
		cx := r.X + r.W/2
		y := r.Y + r.H*0.28
		lw := r.W * 0.42
		p.Fill(ui.Rect{X: cx - lw/2, Y: y, W: lw, H: 2.5}, ui.Hex(tkAccentText), 0)
		p.Fill(ui.Rect{X: cx - lw*0.62, Y: y + r.H*0.22, W: lw * 1.24, H: 2.5}, ui.Hex(tkAccentText), 0)
		p.Fill(ui.Rect{X: cx - lw/2, Y: y + r.H*0.44, W: lw, H: 2.5}, ui.Hex(tkAccentText), 0)
	})
}

// ── 主视图 ──

func (a *app) view(c *ui.Context) {
	t := parallelTheme()
	c.SetTheme(t)

	if a.leftSize <= 0 {
		a.leftSize = 240
	}
	if a.centerPct <= 0 || a.centerPct >= 95 {
		a.centerPct = 60
	}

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

	ui.Column(c).Fill().Children(func() {
		a.topBar(c, t)
		if a.sidebarOpen {
			ui.Split(c.Key("main-split"), &a.leftSize,
				func() { a.sidebar(c, t) },
				func() { a.mainArea(c, t) },
			).SplitReset(240).Grow(1).FillWidth()
		} else {
			ui.Box(c).Grow(1).FillWidth().Children(func() {
				a.mainArea(c, t)
			})
		}
	})

	ui.Modal(c, &a.createOpen, func() { a.newSessionModal(c, t) })
}

func (a *app) registerShortcuts(c *ui.Context) {
	c.OnWindowShortcut(ui.Cmd, ui.KeyB, func() {
		a.sidebarOpen = !a.sidebarOpen
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyD, func() {
		a.diffOpen = !a.diffOpen
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyN, func() {
		a.openCreate()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyT, func() {
		if s := a.selSession(); s != nil {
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
		a.toggleSplitFocus()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyBracketRight, func() {
		a.toggleSplitFocus()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyBackslash, func() {
		a.toggleSplit(1)
	})
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyBackslash, func() {
		a.toggleSplit(2)
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyR, func() {
		a.refreshAll()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyF, func() {
		if a.activeTerminal() != nil {
			a.termFinding = true
		} else if a.diffOpen {
			if s := a.selSession(); s != nil {
				if d := a.diffMap[s.ID]; d != nil {
					if path := a.diffFile[s.ID]; path != "" {
						if pd := a.diffStates[s.ID+"\x00"+path]; pd != nil && pd.state != nil {
							pd.state.Run(editor.Find)
						}
					}
				}
			}
		}
	})
	for i := range 9 {
		idx := i
		c.OnWindowShortcut(ui.Cmd, ui.Key1+ui.Key(idx), func() {
			if idx < len(a.sessions) {
				a.selectSession(a.sessions[idx].ID)
			}
		})
	}
}

func (a *app) topBar(c *ui.Context, t *ui.Theme) {
	repoName := filepath.Base(a.repoDir)
	if repoName == "" || repoName == "." {
		repoName = "workspace"
	}

	ui.Row(c).FillWidth().Height(44).Padding(0, 14, 0, 14).Gap(8).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
		sbBg := ui.Transparent
		if a.sidebarOpen {
			sbBg = ui.Hex(tkSurfaceHov)
		}
		ui.Button(c.Key("top-sidebar"), "◧").Size(28, 28).Radius(6).FontSize(13).
			Background(sbBg).Label("切换会话栏").Tooltip("展开/收起会话栏 ⌘B").
			KeyShortcuts(ui.Cmd, ui.KeyB).
			OnClick(func() { a.sidebarOpen = !a.sidebarOpen })

		logoMark(c, 22)
		ui.Text(c, "agentor").FontSize(17).Bold()
		ui.Text(c, "· "+repoName).FontSize(12).Font("monospace").TextColor(t.TextMuted).
			Tooltip(a.repoDir)

		ui.Spacer(c)

		dotCol := ui.Hex(tkDanger)
		tip := a.errMsg
		if a.connecting {
			dotCol = ui.Hex(tkWarn)
			tip = "正在连接 daemon…"
		} else if a.connOK {
			dotCol = ui.Hex(tkSuccess)
			tip = a.cli.Base + " · " + a.repoDir
		}
		ui.Row(c).Gap(5).AlignItems(ui.Center).Tooltip(tip).Children(func() {
			ui.Text(c, "●").FontSize(11).TextColor(dotCol)
			ui.Text(c, "daemon").FontSize(11).TextColor(t.TextMuted)
		})

		ui.Button(c.Key("top-new-term"), "＋ 终端").Height(28).Radius(6).FontSize(12).
			Disabled(!a.connOK || a.selSession() == nil).
			Tooltip("在当前会话新开 Shell 终端 ⌘T").KeyShortcuts(ui.Cmd, ui.KeyT).
			OnClick(func() {
				if s := a.selSession(); s != nil {
					a.addShellTab(s.ID)
				}
			})

		ui.PrimaryButton(c.Key("top-new-wt"), "＋ Worktree").Height(28).Radius(6).FontSize(12).
			Disabled(!a.connOK).
			Tooltip("新建隔离 Worktree / Agent 会话 ⌘N").KeyShortcuts(ui.Cmd, ui.KeyN).
			OnClick(a.openCreate)

		diffBg := ui.Hex(tkSurface)
		diffFg := t.Text
		if a.diffOpen {
			diffBg = ui.Hex(tkAccent).Alpha(0.18)
			diffFg = ui.Hex(tkAccent)
		}
		ui.Button(c.Key("top-diff"), "Diff").Height(28).Radius(6).FontSize(12).
			Background(diffBg).TextColor(diffFg).
			Disabled(!a.connOK || a.selSession() == nil).
			Tooltip("展开/收起右侧 Diff 评审抽屉 ⌘D").KeyShortcuts(ui.Cmd, ui.KeyD).
			OnClick(func() { a.diffOpen = !a.diffOpen })
	})
}

func (a *app) sidebar(c *ui.Context, t *ui.Theme) {
	ui.Column(c).FillHeight().Background(ui.Hex(tkBg)).Padding(8, 8, 6, 8).Gap(6).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).Children(func() {
		if len(a.sessions) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				if a.connecting {
					ui.Spinner(c)
					ui.Text(c, "启动会话中…").FontSize(12).TextColor(t.TextMuted)
				} else {
					ui.Text(c, "暂无会话").FontSize(13).TextColor(t.TextMuted)
					ui.Button(c.Key("sb-empty-new"), "＋ 新建会话").Height(28).
						Disabled(!a.connOK).OnClick(a.openCreate)
				}
			})
		} else {
			a.selRow = -1
			for i, s := range a.sessions {
				if s.ID == a.selID {
					a.selRow = i
					break
				}
			}
			a.listSt.Selected = &a.selRow
			a.listSt.Key = func(i int) any { return a.sessions[i].ID }
			a.listSt.Label = func(i int) string { return a.sessions[i].Name }

			list := ui.List(c.Key("session-list"), &a.listSt, len(a.sessions)).
				Grow(1).FillWidth().Gap(4).
				Rows(func(row ui.ListRow) {
					a.sessionRow(row, t, &a.sessions[row.Index])
				})

			if list.Changed() && a.selRow >= 0 && a.selRow < len(a.sessions) {
				a.selectSession(a.sessions[a.selRow].ID)
			}
		}

		avail := 0
		for _, ag := range a.agents {
			if ag.Available {
				avail++
			}
		}
		ui.Row(c).FillWidth().Height(26).Padding(0, 4, 0, 4).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "%d 会话 · %d agents", len(a.sessions), avail).
				FontSize(11).TextColor(t.TextMuted)
			ui.Spacer(c)
			ui.Button(c.Key("sb-refresh"), "↻").Size(22, 22).Radius(4).FontSize(11).
				Label("刷新").Tooltip("刷新会话 ⌘R").OnClick(a.refreshAll)
		})
	})
}

func (a *app) sessionRow(row ui.ListRow, t *ui.Theme, s *client.Session) {
	c := row.Context
	sel := row.Selected()
	bg := ui.Hex(tkSurface)
	if sel {
		bg = ui.Hex(tkSurfaceSel)
	} else if row.Hovered() {
		bg = ui.Hex(tkSurfaceHov)
	}
	tip := s.StateReason.Detail
	if s.StateReason.Source != "" {
		tip = fmt.Sprintf("[%s] %s", s.StateReason.Source, tip)
	}
	if s.StateReason.Rule != "" {
		tip += " (" + s.StateReason.Rule + ")"
	}

	card := ui.Row(c).FillWidth().Radius(t.Radius).Background(bg).Padding(8, 10, 8, 10).Tooltip(tip)
	if sel {
		card = card.Border(1, ui.Hex(tkAccent))
	}
	card.PopoverMenu(func(m *ui.Menu) {
		if m.Item("新开 Shell 终端").Chosen() {
			a.addShellTab(s.ID)
		}
		if m.Item("重启主终端").Chosen() {
			a.restartSessionMain(s.ID)
		}
		if m.Item("查看 Diff 评审").Chosen() {
			a.selectSession(s.ID)
			a.diffOpen = true
		}
		m.Separator()
		archLabel := "关闭会话"
		if s.Kind == "worktree" {
			archLabel = "归档并清理 Worktree"
		}
		if m.Item(archLabel).Danger().Chosen() {
			a.archiveSession(s.ID)
		}
	})

	card.Children(func() {
		ui.Column(c).Gap(4).Grow(1).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, stateSymbol(s.AgentState)).FontSize(11).TextColor(stateColor(s.AgentState)).Bold()
				title := s.Name
				if s.Kind == "worktree" && s.Branch != "" {
					title = s.Branch
				}
				ui.Text(c, title).FontSize(13).Bold().TextColor(ui.Hex(tkText)).SingleLine().Grow(1)
				if len(s.Terminals) > 1 {
					ui.Textf(c, "×%d", len(s.Terminals)).FontSize(10).Font("monospace").TextColor(ui.Hex(tkMuted))
				}
				if sym, col := reviewMini(s.ReviewState); sym != "" {
					ui.Text(c, sym).FontSize(11).TextColor(col)
				}
			})
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "["+s.Agent+"]").FontSize(11).Font("monospace").TextColor(agentBadgeColor(s.Agent))
				ui.Text(c, statusLabel(s.AgentState)).FontSize(11).TextColor(stateColor(s.AgentState))
				if s.Kind == "local" {
					ui.Spacer(c)
					ui.Text(c, "local").FontSize(10).Font("monospace").TextColor(ui.Hex(tkMuted))
				}
			})
		})
	})

	if card.RowClicked() {
		a.selectSession(s.ID)
	}
}

func (a *app) mainArea(c *ui.Context, t *ui.Theme) {
	if a.connecting && len(a.sessions) == 0 {
		ui.Column(c).Fill().Center().Gap(10).Children(func() {
			ui.Spinner(c)
			ui.Text(c, "正在启动本地终端工作台…").FontSize(13).TextColor(t.TextMuted)
		})
		return
	}
	if !a.connOK {
		a.errorState(c, t)
		return
	}
	s := a.selSession()
	if s == nil {
		ui.Column(c).Fill().Center().Gap(12).Children(func() {
			ui.Text(c, "还没有活跃会话").FontSize(15).Bold()
			ui.Text(c, "按 ⌘N 新建 Worktree / Agent 会话，或先打开一个本地终端").FontSize(12).TextColor(t.TextMuted)
			ui.PrimaryButton(c.Key("empty-new-session"), "＋ 新建会话").OnClick(a.openCreate)
		})
		return
	}

	if a.diffOpen {
		ui.SplitPercent(c.Key("center-diff-split"), &a.centerPct,
			func() { a.terminalWorkspace(c, t, s) },
			func() { a.diffDrawer(c, t, s) },
		).SplitReset(60).Fill()
		return
	}
	a.terminalWorkspace(c, t, s)
}

func (a *app) errorState(c *ui.Context, t *ui.Theme) {
	ui.Column(c).Fill().Center().Gap(12).Children(func() {
		ui.Text(c, "✘ 无法连接 daemon").FontSize(16).Bold().TextColor(ui.Hex(tkDanger))
		if a.errMsg != "" {
			ui.Text(c, a.errMsg).FontSize(12).TextColor(t.TextMuted)
		}
		ui.Text(c, "agentor -daemon -addr "+a.listenAddr).
			FontSize(12).Font("monospace").Background(ui.Hex(tkSurface)).Radius(6).Padding(6, 10, 6, 10)
		ui.PrimaryButton(c.Key("err-reconnect"), "重连").OnClick(a.connect)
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

func main() {
	var (
		addrFlag    = flag.String("addr", "127.0.0.1:18080", "daemon 地址")
		repoFlag    = flag.String("repo", "", "工作目录或 git 仓库路径（默认当前目录）")
		daemonMode  = flag.Bool("daemon", false, "以无头后台 daemon 模式运行")
		noAutostart = flag.Bool("no-autostart", false, "禁止 GUI 自动拉起本地 daemon")
	)
	flag.Parse()

	addr := *addrFlag
	if flag.NArg() > 0 && strings.TrimSpace(flag.Arg(0)) != "" {
		addr = flag.Arg(0)
	}
	addr = normalizeListenAddr(addr)

	if *daemonMode {
		if err := runDaemonMode(addr, *repoFlag); err != nil {
			log.Fatal(err)
		}
		return
	}

	repoDir := resolveRepoDir(*repoFlag)
	a := &app{
		cli:          client.New(addr),
		listenAddr:   addr,
		repoDir:      repoDir,
		autostart:    !*noAutostart,
		sidebarOpen:  true,
		leftSize:     240,
		centerPct:    60,
		termViews:     map[string]*termEntry{},
		sessionUIs:    map[string]*sessionUI{},
		termFontSize:  defaultTermFontSize,
		diffMap:       map[string]*client.Diff{},
		diffFile:      map[string]string{},
		diffLoad:      map[string]bool{},
		diffStates:    map[string]*parsedFileDiff{},
		comments:      map[string][]*diffComment{},
		prevStates:    map[string]string{},
		blockedNotify: map[string]time.Time{},
	}

	mygo.App.WhenReady(func() {
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Role: mygo.RoleAppMenu},
			{Label: "终端与会话", Submenu: []*mygo.MenuItem{
				{Label: "新建 Shell 终端", Accelerator: "CmdOrCtrl+T", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() {
						if s := a.selSession(); s != nil {
							a.addShellTab(s.ID)
						}
					})
				}},
				{Label: "新建 Worktree / Agent 会话…", Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.openCreate)
				}},
				mygo.Separator(),
				{Label: "上一个终端标签", Accelerator: "CmdOrCtrl+Shift+[", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.switchTabDelta(-1) })
				}},
				{Label: "下一个终端标签", Accelerator: "CmdOrCtrl+Shift+]", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.switchTabDelta(1) })
				}},
				mygo.Separator(),
				{Label: "左右分屏", Accelerator: "CmdOrCtrl+\\", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.toggleSplit(1) })
				}},
				{Label: "上下分屏", Accelerator: "CmdOrCtrl+Shift+\\", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.toggleSplit(2) })
				}},
				{Label: "切换分屏焦点", Accelerator: "CmdOrCtrl+]", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.toggleSplitFocus)
				}},
				mygo.Separator(),
				{Label: "关闭当前终端 / 分屏", Accelerator: "CmdOrCtrl+W", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.closeActivePaneOrTab)
				}},
				{Label: "刷新", Accelerator: "CmdOrCtrl+R", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.refreshAll)
				}},
				mygo.Separator(),
				{Label: "关闭窗口", Accelerator: "CmdOrCtrl+Shift+W", Click: func(_ *mygo.MenuItem, w *mygo.Window) {
					if w != nil {
						w.Close()
					}
				}},
			}},
			{Role: mygo.RoleEditMenu},
			{Label: "视图", Submenu: []*mygo.MenuItem{
				{Label: "切换会话栏", Accelerator: "CmdOrCtrl+B", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.sidebarOpen = !a.sidebarOpen })
				}},
				{Label: "切换 Diff 评审抽屉", Accelerator: "CmdOrCtrl+D", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.diffOpen = !a.diffOpen })
				}},
			}},
			{Role: mygo.RoleWindowMenu},
		}))

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "agentor — 终端 · Orca · herdr",
			Width:           defaultWindowWidth,
			Height:          defaultWindowHeight,
			MinWidth:        880,
			MinHeight:       560,
			BackgroundColor: tkBg,
			Vibrancy:        mygo.VibrancySidebar,
			StateKey:        "main",
			Content:         ui.View(a.view),
		})
		win.Center()
		a.win = win
		a.connect()

		win.OnClosed(func() {
			if a.cancel != nil {
				a.cancel()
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
