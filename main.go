// agentor — 并行 agent 编排工作台「Parallel Deck」（MyGo v0.10.0 native UI）。
//
// GUI 与引擎完全解耦：本程序是 headless daemon（agentord）的纯客户端：
//   - 通过 REST 拉取任务列表、控制生命周期、提交评审、合并分支
//   - 通过 SSE 把任务实时输出喂进终端渲染器（terminal.Options.Conn + Feed）
//   - 通过 WebSocket 接入 v3 M0 可交互 PTY 会话（wsConn）
//
// 用法：先启动 agentord（默认 127.0.0.1:18080），再运行本程序。
//
//	agentord -demo -port 18080 &
//	agentor 127.0.0.1:18080
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"agentor/client"
)

// ── Design Tokens（规格 §3.1，深色 Parallel Deck）──
const (
	tkBg           = "#0D1117"
	tkSurface      = "#151B23"
	tkSurfaceHov   = "#1B232E"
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

// confirmTTL 是内联二次确认（重跑/合并）的有效时间窗口。
const confirmTTL = 3 * time.Second

// parallelTheme 返回 Parallel Deck 深色 UI 主题副本。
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

// parallelTerminalTheme 返回与深色工作台一致的 Ghostty 终端主题。
func parallelTerminalTheme() *terminal.Theme {
	tt := terminal.DarkTheme()
	tt.Background = ui.Hex(tkTerminalBg)
	tt.Foreground = ui.Hex(tkText)
	tt.Cursor = ui.Hex(tkAccent)
	tt.CursorText = ui.Hex(tkAccentText)
	tt.Selection = ui.Hex(tkAccent).Alpha(0.25)
	return tt
}

// agentBadgeColor 按 agent 名给徽标上色（规格 §3.5）。
func agentBadgeColor(name string) ui.Color {
	switch name {
	case "claude":
		return ui.Hex("#E58C4B")
	case "codex":
		return ui.Hex("#2DD4BF")
	case "opencode":
		return ui.Hex("#B085F5")
	case "demo":
		return ui.Hex("#8B98A5")
	default:
		return ui.Hex("#7BA7D9")
	}
}

// app 是窗口状态的唯一权威来源。view 是它的纯函数：
// MyGo 在主线程上每帧调用 view；从其他 goroutine 改状态必须经 a.update / mygo.RunOnMain。
type app struct {
	cli *client.Client

	tasks  []client.Task
	agents []client.Agent // /api/agents 注册表
	terms  map[string]*terminal.Terminal

	// 布局与列表状态
	leftSize float32      // 主分栏左宽（拖拽持久，双击重置 300）
	filter   int          // 侧栏 Tabs：0 全部 / 1 运行中 / 2 待评审
	taskList ui.ListState // 侧栏任务虚拟列表
	selRow   int          // taskList 当前选中行索引

	// 选中与视图
	selID string
	tab   int // 0 终端 / 1 Diff

	// Diff 缓存与 editor.DiffView 状态
	diffMap      map[string]*client.Diff
	diffFile     map[string]string
	diffLoad     map[string]bool
	diffStates   map[string]*editor.DiffState
	diffLeftSize float32
	diffLayout   int  // 0 统一 / 1 并排
	diffWrap     bool // Diff 自动换行
	diffFileList ui.ListState
	diffFileRow  int

	// 终端搜索栏（ui.FindBar + terminal.Search）
	termFinding   bool
	termQuery     string
	termLastQuery string
	termSearch    terminal.SearchStatus
	termMatchIdx  int

	// 创建任务弹窗表单
	createOpen bool
	fName      string
	fAgent     string
	fBranch    string
	fPrompt    string
	fNameErr   string
	fPromptErr string

	// 内联二次确认（使用 c.Now / c.After 驱动自动过期，便于单测与零轮询）
	confirmRerun bool
	confirmMerge bool
	confirmUntil time.Time

	// 连接与反馈
	connOK        bool
	errMsg        string
	msg           string
	sseAct        int // 活跃 SSE 流数
	pendingToasts []ui.Toast

	// v3 M0：PTY 会话
	ptySessions   []ptySession
	ptyActiveID   string
	ptyTerm       *terminal.Terminal
	ptyConn       *wsConn
	ptyConnecting bool
	ptyErr        string
	ptySeq        uint64

	win    *mygo.Window
	ctx    context.Context
	cancel context.CancelFunc
}

// update 把后台 goroutine 的模型修改安全发布到主线程并触发重绘。
// 在无窗口单元测试中（win == nil）直接执行回调。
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
	a.confirmRerun = false
	a.confirmMerge = false
	a.confirmUntil = time.Time{}
}

// ── 状态四通道表达（规格 §6.1）──

func statusColor(st string) ui.Color {
	switch st {
	case "running":
		return ui.Hex(tkWarn)
	case "done":
		return ui.Hex(tkSuccess)
	case "failed":
		return ui.Hex(tkDanger)
	default:
		return ui.Hex(tkMuted)
	}
}

func statusSymbol(st string) string {
	switch st {
	case "pending":
		return "○"
	case "running":
		return "▶"
	case "done":
		return "✔"
	case "failed":
		return "✘"
	default:
		return "·"
	}
}

func statusLabel(st string) string {
	switch st {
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
		return "—", ui.Hex(tkMuted)
	}
}

// filtered 返回当前 Tabs 下应显示的任务索引。
func (a *app) filtered() []int {
	out := make([]int, 0, len(a.tasks))
	for i := range a.tasks {
		switch a.filter {
		case 1:
			if a.tasks[i].Status != "running" {
				continue
			}
		case 2:
			if a.tasks[i].Status != "done" || a.tasks[i].Review.Verdict != "none" {
				continue
			}
		}
		out = append(out, i)
	}
	return out
}

func (a *app) counts() (all, running, reviewPending int) {
	for i := range a.tasks {
		all++
		if a.tasks[i].Status == "running" {
			running++
		}
		if a.tasks[i].Status == "done" && a.tasks[i].Review.Verdict == "none" {
			reviewPending++
		}
	}
	return
}

func (a *app) sel() *client.Task {
	for i := range a.tasks {
		if a.tasks[i].ID == a.selID {
			return &a.tasks[i]
		}
	}
	return nil
}

// ── 连接 / SSE / 轮询 ──

func (a *app) connect() {
	if a.cancel != nil {
		a.cancel()
	}
	a.ctx, a.cancel = context.WithCancel(context.Background())

	if _, err := a.cli.Health(); err != nil {
		a.connOK = false
		a.errMsg = fmt.Sprintf("无法连接 daemon: %v", err)
		return
	}
	a.connOK = true
	a.errMsg = ""

	if ags, err := a.cli.Agents(); err == nil {
		a.agents = ags
		if a.fAgent == "" {
			for _, ag := range ags {
				if ag.Available {
					a.fAgent = formatAgentOption(ag.Name, true)
					break
				}
			}
		}
	}

	tasks, err := a.cli.List()
	if err != nil {
		a.connOK = false
		a.errMsg = fmt.Sprintf("拉取任务列表失败: %v", err)
		return
	}

	a.tasks = tasks
	if a.selID == "" && len(tasks) > 0 {
		a.selID = tasks[0].ID
	}
	if ss, err := a.fetchSessions(); err == nil {
		a.ptySessions = ss
	}
	for _, tk := range tasks {
		a.ensureTaskTerminal(tk.ID)
		a.tail(tk.ID)
	}

	a.startPolling(a.ctx)
	a.msg = fmt.Sprintf("已连接 %s，%d 个任务", a.cli.Base, len(a.tasks))
}

// startPolling 后台轮询任务与 PTY 会话列表。
// 使用 mygo.RunOnMain 在主线程比对数据，仅当状态变化时调用 win.Invalidate()，避免空转重绘。
func (a *app) startPolling(ctx context.Context) {
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				tasks, err := a.cli.List()
				sessions, sErr := a.fetchSessions()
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
							a.errMsg = fmt.Sprintf("daemon 连接中断: %v", err)
							a.win.Invalidate()
						}
						return
					}
					changed := !a.connOK || a.errMsg != "" || !slices.Equal(a.tasks, tasks)
					a.connOK = true
					a.errMsg = ""
					a.tasks = tasks
					if sErr == nil && !slices.Equal(a.ptySessions, sessions) {
						a.ptySessions = sessions
						changed = true
					}
					if changed {
						a.win.Invalidate()
					}
				})
			}
		}
	}()
}

func (a *app) tail(id string) {
	a.sseAct++
	a.cli.Tail(a.ctx, id,
		func(t client.Task) {
			a.update(func() { a.upsert(t) })
		},
		func(b []byte) {
			if term, ok := a.terms[id]; ok {
				term.Feed(b)
			}
		},
		func(t client.Task) {
			a.update(func() {
				a.upsert(t)
				a.sseAct--
				a.invalidateDiff(id) // 任务终态：diff 与 DiffState 缓存失效
			})
		},
		func(err error) {
			a.update(func() {
				a.sseAct--
				a.msg = fmt.Sprintf("任务 %s 输出流中断", id)
			})
		},
	)
}

func (a *app) upsert(t client.Task) {
	for i := range a.tasks {
		if a.tasks[i].ID == t.ID {
			a.tasks[i] = t
			return
		}
	}
	a.tasks = append(a.tasks, t)
}

// act 后台执行 daemon 操作并通过待展示 Toast 队列反馈（失败不乐观更新，不捕获 *ui.Context）。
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

// ── 品牌点缀绘制：logo mark（圆角 teal 方块 + 三条平行线）──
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
		a.leftSize = 300
	}

	// 排空后台线程入队的 Toast（严格在主线程 view 构建内调用 Context.AddToast）。
	for _, toast := range a.pendingToasts {
		c.AddToast(toast)
	}
	a.pendingToasts = a.pendingToasts[:0]

	// 二次确认到期自动复位：使用 c.Now/c.After 兼容 Tester 时钟推进。
	if (a.confirmRerun || a.confirmMerge) && !a.confirmUntil.IsZero() {
		if rem := a.confirmUntil.Sub(c.Now()); rem <= 0 {
			a.clearConfirm()
		} else {
			c.After(rem)
		}
	}

	// 窗口级快捷键：Modal 打开时 MyGo 自动把底层置为 inert 暂停响应；
	// 输入控件内通过 FocusTakesText 避免冲突。
	c.OnWindowShortcut(ui.Cmd, ui.KeyN, func() {
		a.openCreate()
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyR, func() {
		a.refreshAll()
	})
	c.OnWindowShortcut(ui.Cmd, ui.Key1, func() {
		a.tab = 0
	})
	c.OnWindowShortcut(ui.Cmd, ui.Key2, func() {
		a.tab = 1
	})
	c.OnWindowShortcut(ui.Cmd, ui.KeyF, func() {
		if a.activeTerminal() != nil {
			a.termFinding = true
		} else if a.ptyActiveID == "" && a.tab == 1 {
			if tk := a.sel(); tk != nil {
				if d := a.diffMap[tk.ID]; d != nil {
					if path := a.diffFile[tk.ID]; path != "" {
						if st := a.diffStates[tk.ID+"\x00"+path]; st != nil {
							st.Run(editor.Find)
						}
					}
				}
			}
		}
	})

	ui.Column(c).Fill().Children(func() {
		a.topBar(c, t)
		ui.Split(c.Key("main-split"), &a.leftSize,
			func() { a.sidebar(c, t) },
			func() { a.workspace(c, t) },
		).SplitReset(300).Grow(1).FillWidth()
	})

	// 创建任务面板：ui.Modal 自带遮罩、焦点陷阱、Escape 和点击外部关闭。
	ui.Modal(c, &a.createOpen, func() { a.createForm(c, t) })
}

func (a *app) refreshAll() {
	if !a.connOK {
		a.connect()
		return
	}
	a.act("已刷新", "刷新 ", func() error {
		tasks, err := a.cli.List()
		if err != nil {
			return err
		}
		sessions, sErr := a.fetchSessions()
		a.update(func() {
			a.tasks = tasks
			if sErr == nil {
				a.ptySessions = sessions
			}
		})
		return nil
	})
}

// topBar v2.1 §1：logo + wordmark + Spacer + 连接点 + 刷新 + 新建。
func (a *app) topBar(c *ui.Context, t *ui.Theme) {
	ui.Row(c).FillWidth().Height(48).Padding(0, 20, 0, 20).Gap(8).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
		logoMark(c, 24)
		ui.Text(c, "agentor").FontSize(20).Bold()

		ui.Spacer(c)

		dotColor := ui.Hex(tkDanger)
		tip := a.errMsg
		if a.connOK {
			dotColor = ui.Hex(tkSuccess)
			tip = a.cli.Base
		}
		ui.Row(c).Gap(6).AlignItems(ui.Center).Tooltip(tip).Children(func() {
			ui.Text(c, "●").FontSize(12).TextColor(dotColor)
			ui.Text(c, "daemon").FontSize(12).TextColor(t.TextMuted)
		})

		if a.connOK {
			ui.Button(c.Key("top-refresh"), "↻").Size(28, 28).Label("刷新").
				Tooltip("刷新 ⌘R").KeyShortcuts(ui.Cmd, ui.KeyR).
				OnClick(a.refreshAll)
		} else {
			ui.Button(c.Key("top-reconnect"), "重连").Height(28).Radius(6).FontSize(12).
				OnClick(a.connect)
		}

		ui.PrimaryButton(c.Key("top-create"), "＋ 新建任务").Height(32).Radius(6).FontSize(13).
			KeyShortcuts(ui.Cmd, ui.KeyN).
			OnClick(a.openCreate)

		ui.Button(c.Key("top-pty-demo"), "＋ PTY demo").Height(32).Radius(6).FontSize(13).
			Tooltip("起一个 demo 交互终端").
			OnClick(func() { a.newPTYSession("demo") })

		ui.Button(c.Key("top-pty-claude"), "＋ PTY claude").Height(32).Radius(6).FontSize(13).
			Tooltip("起一个 claude 交互终端").
			OnClick(func() { a.newPTYSession("claude") })
	})
}

// sidebar v2.1 §4：筛选 Tabs（首行 36px）+ 虚拟任务卡列表（ui.List）+ PTY 会话 + agent 摘要脚。
func (a *app) sidebar(c *ui.Context, t *ui.Theme) {
	ui.Column(c).FillHeight().Gap(8).Padding(0, 12, 0, 12).Children(func() {
		all, running, reviewPending := a.counts()
		ui.Tabs(c.Key("filter-tabs"), &a.filter,
			fmt.Sprintf("全部 %d", all),
			fmt.Sprintf("运行中 %d", running),
			fmt.Sprintf("待评审 %d", reviewPending),
		).FillWidth().Height(36)

		idx := a.filtered()
		if len(idx) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Children(func() {
				ui.Text(c, "还没有任务").FontSize(14).TextColor(t.TextMuted)
				ui.Button(c.Key("empty-create"), "＋ 新建任务").OnClick(a.openCreate)
			})
		} else {
			a.selRow = -1
			if a.ptyActiveID == "" {
				for pos, taskIdx := range idx {
					if a.tasks[taskIdx].ID == a.selID {
						a.selRow = pos
						break
					}
				}
			}
			a.taskList.Selected = &a.selRow
			a.taskList.Key = func(i int) any { return a.tasks[idx[i]].ID }
			a.taskList.Label = func(i int) string { return a.tasks[idx[i]].Name }

			list := ui.List(c.Key("task-list"), &a.taskList, len(idx)).
				Grow(1).FillWidth().Gap(8).Padding(12, 0, 12, 0).
				Rows(func(row ui.ListRow) {
					a.taskCard(row, t, &a.tasks[idx[row.Index]])
				})

			if list.Changed() && a.selRow >= 0 && a.selRow < len(idx) {
				nextID := a.tasks[idx[a.selRow]].ID
				if a.ptyActiveID != "" {
					a.detachPTY()
				}
				if a.selID != nextID {
					a.selID = nextID
					a.clearConfirm()
					a.resetTermSearch()
				}
			}
		}

		// v3 M0：PTY 交互会话分组
		if len(a.ptySessions) > 0 {
			ui.Text(c, "终端会话").FontSize(11).Bold().TextColor(t.TextMuted)
			for _, s := range a.ptySessions {
				s := s
				alive := "●"
				col := ui.Hex(tkSuccess)
				if !s.Alive {
					alive = "○"
					col = ui.Hex(tkMuted)
				}
				row := ui.Row(c.Key("pty-row-"+s.ID)).FillWidth().Radius(6).Padding(6, 10, 6, 10).
					Gap(6).AlignItems(ui.Center).Background(ui.Hex(tkSurface))
				if s.ID == a.ptyActiveID {
					row = row.Border(2, ui.Hex(tkAccent))
				} else if row.Hovered() {
					row = row.Background(ui.Hex(tkSurfaceHov))
				}
				row.Children(func() {
					ui.Text(c, alive).FontSize(11).TextColor(col)
					ui.Text(c, s.Name).FontSize(12).Bold().SingleLine()
					ui.Spacer(c)
					ui.Text(c, "["+s.Agent+"]").FontSize(11).Font("monospace").TextColor(agentBadgeColor(s.Agent))
				})
				row.OnClick(func() {
					a.attachPTY(s.ID)
				})
			}
		}

		avail := 0
		for _, ag := range a.agents {
			if ag.Available {
				avail++
			}
		}
		ui.Row(c).FillWidth().Height(28).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "%d agents · %d 可用", len(a.agents), avail).
				FontSize(11).TextColor(t.TextMuted)
		})
	})
}

// taskCard v2.1 §5：两行制，在 ui.List.Rows 内渲染，支持 RowClicked 与悬停反馈。
func (a *app) taskCard(row ui.ListRow, t *ui.Theme, tk *client.Task) {
	c := row.Context
	sel := row.Selected() && a.ptyActiveID == ""
	bg := ui.Hex(tkSurface)
	if sel {
		bg = t.Accent.Alpha(0.14)
	} else if row.Hovered() {
		bg = ui.Hex(tkSurfaceHov)
	}
	card := ui.Row(c).FillWidth().Radius(8).Background(bg).Padding(8, 12, 8, 12)
	if sel {
		card = card.Border(2, ui.Hex(tkAccent))
	}
	card.Children(func() {
		ui.Column(c).Gap(4).Grow(1).Children(func() {
			// 行1：状态符号 + 任务名 + Spacer + 评审微型符号
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if tk.Status == "running" {
					ui.Spinner(c)
				} else {
					ui.Text(c, statusSymbol(tk.Status)).TextColor(statusColor(tk.Status)).Bold()
				}
				ui.Text(c, tk.Name).FontSize(14).Bold().SingleLine()
				ui.Spacer(c)
				sym, col := reviewMini(tk.Review.Verdict)
				ui.Text(c, sym).FontSize(11).TextColor(col)
			})
			// 行2：agent 徽标 + 分支（11px 等宽，降权）
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if tk.Agent != "" {
					ui.Text(c, "["+tk.Agent+"]").FontSize(11).Font("monospace").
						TextColor(agentBadgeColor(tk.Agent))
				}
				ui.Text(c, tk.Branch).FontSize(11).Font("monospace").TextColor(t.TextMuted).SingleLine()
			})
		})
	})
	if card.RowClicked() {
		if a.ptyActiveID != "" {
			a.detachPTY()
		}
		if a.selID != tk.ID {
			a.selID = tk.ID
			a.clearConfirm()
			a.resetTermSearch()
		}
	}
}

func (a *app) workspace(c *ui.Context, t *ui.Theme) {
	if a.ptyActiveID != "" {
		a.ptyView(c, t)
		return
	}
	if !a.connOK {
		a.errorState(c, t)
		return
	}
	tk := a.sel()
	if tk == nil {
		ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
			ui.Text(c, "从左侧选择一个任务").FontSize(14).TextColor(t.TextMuted)
		})
		return
	}

	ui.Column(c).Grow(1).FillWidth().Gap(12).Padding(0, 16, 12, 16).Children(func() {
		// B2.1 任务头单行 44px
		ui.Row(c).FillWidth().Height(44).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, tk.Name).FontSize(16).Bold()
			if tk.Agent != "" {
				ui.Text(c, "["+tk.Agent+"]").FontSize(11).Font("monospace").
					TextColor(agentBadgeColor(tk.Agent))
			}
			ui.Text(c, tk.Branch).FontSize(12).Font("monospace").
				TextColor(t.TextMuted).Tooltip(tk.Dir)
			ui.Spacer(c)
			a.lifecycleButton(c, tk)
		})

		// B2.2 上下文操作条 44px（按钮统一 28 高）
		ui.Row(c).FillWidth().Height(44).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Tabs(c.Key("view-tabs"), &a.tab, "终端", "Diff")
			ui.Spacer(c)

			if tk.Status == "done" || tk.Status == "failed" {
				ui.Button(c.Key("review-approve"), "✔ 通过").Height(28).Radius(6).FontSize(12).
					OnClick(func() {
						id := tk.ID
						a.act("已通过", "评审 ", func() error {
							_, err := a.cli.SetReview(id, "approve", "GUI 评审通过")
							return err
						})
					})

				ui.Button(c.Key("review-reject"), "✘ 打回").Height(28).Radius(6).FontSize(12).
					OnClick(func() {
						id := tk.ID
						a.act("已打回", "评审 ", func() error {
							_, err := a.cli.SetReview(id, "reject", "GUI 评审打回")
							return err
						})
					})

				canMerge := tk.Review.Verdict == "approved"
				label := "⇥ 合并"
				confirming := a.confirmMerge && c.Now().Before(a.confirmUntil)
				if confirming {
					label = "确认合并到 main？"
				}
				tip := "把分支合并回 main"
				if !canMerge {
					tip = "先评审通过后再合并"
				}
				ui.PrimaryButton(c.Key("review-merge"), label).
					Height(28).Radius(6).FontSize(12).
					Disabled(!canMerge).Tooltip(tip).
					OnClick(func() {
						if a.confirmMerge && c.Now().Before(a.confirmUntil) {
							a.clearConfirm()
							id, branch := tk.ID, tk.Branch
							a.act(branch+" → main 已合并", "合并 ", func() error {
								_, err := a.cli.Merge(id)
								return err
							})
						} else {
							a.confirmRerun = false
							a.confirmMerge = true
							a.confirmUntil = c.Now().Add(confirmTTL)
							c.After(confirmTTL)
						}
					})
			}
		})

		// B2.3 内容区
		if a.tab == 1 {
			a.loadDiff(tk.ID)
			a.diffView(c, t, tk)
		} else if term, ok := a.terms[tk.ID]; ok {
			ui.Column(c).Grow(1).FillWidth().Children(func() {
				a.terminalFindBar(c, term)
				terminal.View(c.Key("task-term-"+tk.ID), term).Grow(1).FillWidth()
			})
		} else {
			ui.Text(c, "终端未就绪").TextColor(t.TextMuted)
		}
	})
}

// lifecycleButton v2.1 §7：单按钮位 28 高；重跑内联二次确认（c.Now + c.After 驱动）。
func (a *app) lifecycleButton(c *ui.Context, tk *client.Task) {
	id := tk.ID
	switch tk.Status {
	case "pending":
		ui.PrimaryButton(c.Key("lc-start"), "▶ 启动").Height(28).Radius(6).FontSize(12).
			OnClick(func() {
				a.act("已启动", "启动 ", func() error { return a.cli.Start(id) })
			})
	case "running":
		ui.Button(c.Key("lc-stop"), "■ 停止").Height(28).Radius(6).FontSize(12).
			TextColor(ui.Hex(tkDanger)).
			OnClick(func() {
				a.act("已停止", "停止 ", func() error { return a.cli.Stop(id) })
			})
	default: // done / failed → 重跑
		label := "↻ 重跑"
		if a.confirmRerun && c.Now().Before(a.confirmUntil) {
			label = "确认重跑？输出将清空"
		}
		ui.Button(c.Key("lc-rerun"), label).Height(28).Radius(6).FontSize(12).
			TextColor(ui.Hex(tkDanger)).
			OnClick(func() {
				if a.confirmRerun && c.Now().Before(a.confirmUntil) {
					a.clearConfirm()
					a.act("已重跑", "重跑 ", func() error { return a.cli.Start(id) })
				} else {
					a.confirmMerge = false
					a.confirmRerun = true
					a.confirmUntil = c.Now().Add(confirmTTL)
					c.After(confirmTTL)
				}
			})
	}
}

// errorState 规格 §6.3 断连错误卡。
func (a *app) errorState(c *ui.Context, t *ui.Theme) {
	ui.Column(c).Grow(1).FillWidth().Center().Gap(12).Children(func() {
		ui.Text(c, "✘ 无法连接 daemon").FontSize(16).Bold().TextColor(ui.Hex(tkDanger))
		ui.Text(c, a.errMsg).FontSize(12).TextColor(t.TextMuted)
		ui.Text(c, "agentord -demo -port 18080 &").
			FontSize(12).Font("monospace").Background(ui.Hex(tkSurface)).Radius(6).Padding(6, 10, 6, 10)
		ui.PrimaryButton(c.Key("err-reconnect"), "重连").OnClick(a.connect)
	})
}

// daemonConn 是终端与 daemon 之间的虚拟连接：
// Read 阻塞（永不"断开"），Write 丢弃（GUI 只读），Close 释放 goroutine。
// 真实输出由 Tail 的 onOutput 经 term.Feed 直接注入渲染器。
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
	addr := "127.0.0.1:18080"
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}

	a := &app{
		cli:          client.New(addr),
		leftSize:     300,
		diffLeftSize: 220,
		tab:          0,
		diffMap:      map[string]*client.Diff{},
		diffFile:     map[string]string{},
		diffLoad:     map[string]bool{},
		diffStates:   map[string]*editor.DiffState{},
	}

	mygo.App.WhenReady(func() {
		// 注册原生应用菜单（Edit 菜单确保输入框、Diff 编辑器与终端的复制/粘贴/撤销快捷键完整工作）。
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Role: mygo.RoleAppMenu},
			{Label: "任务", Submenu: []*mygo.MenuItem{
				{Label: "新建任务…", Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.openCreate)
				}},
				{Label: "刷新", Accelerator: "CmdOrCtrl+R", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(a.refreshAll)
				}},
				mygo.Separator(),
				{Role: mygo.RoleClose},
			}},
			{Role: mygo.RoleEditMenu},
			{Role: mygo.RoleWindowMenu},
		}))

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "agentor — 并行 agent 编排工作台",
			Width:           1180,
			Height:          760,
			MinWidth:        960,
			MinHeight:       600,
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
			a.detachPTY()
			for _, term := range a.terms {
				term.Close()
			}
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
