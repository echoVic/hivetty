// agentor — 并行 agent 编排工作台「Parallel Deck」（MyGo native UI）。
//
// GUI 与引擎完全解耦：本程序是 headless daemon（agentord）的纯客户端：
//   - 通过 REST 拉取任务列表、控制生命周期、提交评审、合并分支
//   - 通过 SSE 把任务实时输出喂进终端渲染器（terminal.Options.Conn + Feed）
//
// 用法：先启动 agentord（默认 127.0.0.1:18080），再运行本程序。
//
//	agentord -demo -port 18080 &
//	agentor 127.0.0.1:18080
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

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
// MyGo 在主线程上每帧调用 view，从其他 goroutine 改状态必须经 win.Update。
type app struct {
	cli *client.Client

	tasks  []client.Task
	agents []client.Agent // /api/agents 注册表
	terms  map[string]*terminal.Terminal

	// 布局
	leftSize float32 // 主分栏左宽（拖拽持久，会话内）
	filter   int     // 侧栏 Tabs：0 全部 / 1 运行中 / 2 待评审

	// 选中与视图
	selID string
	tab   int // 0 终端 / 1 Diff

	// Diff 缓存
	diffMap  map[string]*client.Diff
	diffFile map[string]string
	diffLoad map[string]bool // 正在采集

	// 创建任务面板
	createOpen bool
	fName      string
	fAgent     string
	fBranch    string
	fPrompt    string
	fErr       string // 表单校验错误（红字）
	formFocus  bool   // 焦点是否在表单输入里（快捷键拦截）

	// 内联二次确认（3s 文案切换）
	confirmRerun bool
	confirmMerge bool
	confirmUntil time.Time

	// 连接与反馈
	connOK bool
	errMsg string
	msg    string
	sseAct int // 活跃 SSE 流数

	// v3 M0：PTY 会话
	ptySessions []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Branch   string `json:"branch"`
		Dir      string `json:"dir"`
		Agent    string `json:"agent"`
		Alive    bool   `json:"alive"`
		ExitCode int    `json:"exit_code"`
	}
	ptyActiveID string
	ptyTerm     *terminal.Terminal
	ptyConn     *wsConn
	ptyNewAgent string // 新建 PTY 时选的 agent

	win    *mygo.Window
	ctx    context.Context
	cancel context.CancelFunc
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

func reviewBadge(v string) (string, ui.Color) {
	switch v {
	case "approved":
		return "✔ 已通过", ui.Hex(tkSuccess)
	case "rejected":
		return "✘ 已打回", ui.Hex(tkDanger)
	case "merged":
		return "⇥ 已合并", ui.Hex(tkText)
	default:
		return "— 未评审", ui.Hex(tkMuted)
	}
}

// filtered 返回当前 Tabs 下应显示的任务索引。
func (a *app) filtered() []int {
	out := []int{}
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

// ── 连接 / SSE ──

func (a *app) connect() {
	if a.cancel != nil {
		a.cancel()
	}
	a.ctx, a.cancel = context.WithCancel(context.Background())

	_, err := a.cli.Health()
	if err != nil {
		a.connOK = false
		a.errMsg = fmt.Sprintf("无法连接 daemon: %v", err)
		return
	}
	a.connOK = true
	a.errMsg = ""

	// agent 注册表（创建面板 Combobox 数据源）
	if ags, err := a.cli.Agents(); err == nil {
		a.agents = ags
		if a.fAgent == "" {
			for _, ag := range ags {
				if ag.Available {
					a.fAgent = "● " + ag.Name // Combobox 选项文案，与表单里拼接格式一致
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
	a.fetchSessions()
	if a.terms == nil {
		a.terms = map[string]*terminal.Terminal{}
	}
	for _, tk := range tasks {
		if _, ok := a.terms[tk.ID]; !ok {
			term, err := terminal.New(terminal.Options{
				Conn: &daemonConn{closed: make(chan struct{})},
				Font: terminal.Font{Size: 13},
			})
			if err != nil {
				log.Printf("终端创建失败（%s）: %v", tk.ID, err)
				continue
			}
			a.terms[tk.ID] = term
		}
		a.tail(tk.ID)
	}

	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-a.ctx.Done():
				return
			case <-tick.C:
				tasks, err := a.cli.List()
				if err != nil {
					if a.connOK {
						a.win.Update(func() {
							a.connOK = false
							a.errMsg = fmt.Sprintf("daemon 连接中断: %v", err)
						})
					}
					continue
				}
				a.win.Update(func() {
					a.connOK = true
					a.errMsg = ""
					a.tasks = tasks
				})
			}
		}
	}()
	a.msg = fmt.Sprintf("已连接 %s，%d 个任务", a.cli.Base, len(a.tasks))
}

func (a *app) tail(id string) {
	a.win.Update(func() { a.sseAct++ })
	a.cli.Tail(a.ctx, id,
		func(t client.Task) {
			a.win.Update(func() { a.upsert(t) })
		},
		func(b []byte) {
			if term, ok := a.terms[id]; ok {
				term.Feed(b)
			}
		},
		func(t client.Task) {
			a.win.Update(func() {
				a.upsert(t)
				a.sseAct--
				delete(a.diffMap, id) // 任务终态：diff 缓存失效
			})
		},
		func(err error) {
			a.win.Update(func() {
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

// act 后台执行 daemon 操作并 Toast 反馈（规格 §5.8：失败不乐观更新）。
func (a *app) act(c *ui.Context, okMsg, failLabel string, fn func() error) {
	go func() {
		err := fn()
		a.win.Update(func() {
			if err != nil {
				c.AddToast(ui.Toast{Title: failLabel + "失败", Description: err.Error(), Type: "error"})
			} else {
				c.Toast(okMsg)
			}
		})
	}()
}

// loadDiff 首次切 Diff 时采集，带 Progress。
func (a *app) loadDiff(c *ui.Context, id string) {
	if _, ok := a.diffMap[id]; ok || a.diffLoad[id] {
		return
	}
	a.diffLoad[id] = true
	go func() {
		d, err := a.cli.Diff(id)
		a.win.Update(func() {
			delete(a.diffLoad, id)
			if err == nil {
				a.diffMap[id] = &d
				if _, has := a.diffFile[id]; !has && len(d.Files) > 0 {
					a.diffFile[id] = d.Files[0].Path
				}
			} else {
				c.AddToast(ui.Toast{Title: "采集 diff 失败", Description: err.Error(), Type: "error"})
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
	// 强制深色 Parallel Deck 色板（规格 §3.1）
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
	c.SetTheme(t)

	// 快捷键（规格 §5.6；输入态拦截）
	if !a.formFocus {
		if c.Shortcut(ui.Cmd, ui.KeyN) {
			a.win.Update(func() { a.openCreate() })
		}
		if c.Shortcut(ui.Cmd, ui.KeyR) {
			a.win.Update(func() { a.connect() })
		}
		if c.Shortcut(ui.Cmd, ui.Key1) {
			a.win.Update(func() { a.tab = 0 })
		}
		if c.Shortcut(ui.Cmd, ui.Key2) {
			a.win.Update(func() { a.tab = 1 })
		}
		if c.Shortcut(ui.Cmd, ui.KeyEscape) {
			a.win.Update(func() { a.createOpen = false })
		}
	}

	ui.Column(c).Fill().Children(func() {
		a.topBar(c, t)
		// 主分栏 Split：左 300 [240,420]
		ui.Split(c, &a.leftSize,
			func() { a.sidebar(c, t) },
			func() { a.workspace(c, t) },
		).Grow(1).FillWidth()
	})

	// 创建任务面板（scrim + 居中）
	ui.Modal(c, &a.createOpen, func() { a.createForm(c, t) })
}

// topBar v2.1 §1：logo + wordmark + Spacer + 连接点 + 刷新 + 新建。
func (a *app) topBar(c *ui.Context, t *ui.Theme) {
	ui.Row(c).FillWidth().Height(48).Padding(0, 20, 0, 20).Gap(8).AlignItems(ui.Center).Children(func() {
		logoMark(c, 24)
		ui.Text(c, "agentor").FontSize(20).Bold()

		ui.Spacer(c)

		// 连接区：色点 + "daemon"，悬停 Tooltip 显示地址/错误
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

		// 刷新 / 重连：28×28 图标按钮
		if a.connOK {
			if ui.Button(c, "↻").Size(28, 28).Tooltip("刷新 ⌘R").Clicked() {
				a.act(c, "已刷新", "刷新 ", func() error {
					tasks, err := a.cli.List()
					if err == nil {
						a.win.Update(func() { a.tasks = tasks })
					}
					return err
				})
			}
		} else {
			if ui.Button(c, "重连").Size(28, 28).Clicked() {
				a.win.Update(func() { a.connect() })
			}
		}

		if ui.PrimaryButton(c, "＋ 新建任务").Height(32).Radius(6).FontSize(13).Clicked() {
			a.win.Update(func() { a.openCreate() })
		}
		// v3 M0：PTY 会话入口（按 agent 起）
		if ui.Button(c, "＋ PTY demo").Height(32).Radius(6).FontSize(13).Tooltip("起一个 demo 交互终端").Clicked() {
			a.ptyNewAgent = "demo"
			a.newPTYSession(c)
		}
		if ui.Button(c, "＋ PTY claude").Height(32).Radius(6).FontSize(13).Tooltip("起一个 claude 交互终端").Clicked() {
			a.ptyNewAgent = "claude"
			a.newPTYSession(c)
		}
	})
}

// sidebar v2.1 §4：筛选 Tabs（首行 36px）+ 任务卡列表 + agent 摘要脚 28px。
func (a *app) sidebar(c *ui.Context, t *ui.Theme) {
	ui.Column(c).FillHeight().Gap(8).Padding(0, 12, 0, 12).Children(func() {
		all, running, reviewPending := a.counts()
		// B1.2 筛选 Tabs（带计数，唯一并行度统计位置）
		ui.Tabs(c, &a.filter,
			fmt.Sprintf("全部 %d", all),
			fmt.Sprintf("运行中 %d", running),
			fmt.Sprintf("待评审 %d", reviewPending),
		).FillWidth().Height(36)

		// B1.3 任务卡列表（上下 padding 12）
		idx := a.filtered()
		if len(idx) == 0 {
			ui.Column(c).Grow(1).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "还没有任务").FontSize(14).TextColor(t.TextMuted)
				if ui.Button(c, "＋ 新建任务").Clicked() {
					a.win.Update(func() { a.openCreate() })
				}
			})
		} else {
			ui.Scroll(c).Grow(1).FillWidth().Children(func() {
				ui.Column(c).Gap(8).Padding(12, 0, 12, 0).Children(func() {
					for _, i := range idx {
						a.taskCard(c, t, &a.tasks[i])
					}
				})
			})
		}

		// B1.4 agent 注册表摘要（全界面唯一位置）
		avail := 0
		for _, ag := range a.agents {
			if ag.Available {
				avail++
			}
		}

		// B1.5 v3 PTY 会话列表（M0 最小入口）
		if len(a.ptySessions) > 0 {
			ui.Text(c, "终端会话").FontSize(11).Bold().TextColor(t.TextMuted)
			for _, s := range a.ptySessions {
				alive := "●"
				col := ui.Hex(tkSuccess)
				if !s.Alive {
					alive = "○"
					col = ui.Hex(tkMuted)
				}
				row := ui.Row(c).FillWidth().Radius(6).Padding(6, 10, 6, 10).Background(ui.Hex(tkSurface))
				if s.ID == a.ptyActiveID {
					row = row.Border(2, ui.Hex(tkAccent))
				}
				row.Children(func() {
					ui.Text(c, alive).FontSize(11).TextColor(col)
					ui.Text(c, s.Name).FontSize(12).Bold()
					ui.Spacer(c)
					ui.Text(c, "["+s.Agent+"]").FontSize(11).Font("monospace").TextColor(t.TextMuted)
				})
				if row.Clicked() {
					a.win.Update(func() {
						if a.ptyTerm != nil {
							a.ptyTerm.Close()
						}
						if a.ptyConn != nil {
							a.ptyConn.Close()
						}
						a.ptyConn = nil
						a.ptyTerm = nil
						a.ptyActiveID = s.ID
					})
				}
			}
		}

		ui.Row(c).FillWidth().Height(28).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "%d agents · %d 可用", len(a.agents), avail).
				FontSize(11).TextColor(t.TextMuted)
		})
	})
}

// taskCard v2.1 §5：两行制，高 52。
func (a *app) taskCard(c *ui.Context, t *ui.Theme, tk *client.Task) {
	sel := tk.ID == a.selID
	bg := ui.Hex(tkSurface)
	if sel {
		bg = t.Accent.Alpha(0.14)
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
				ui.Text(c, tk.Name).FontSize(14).Bold()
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
				ui.Text(c, tk.Branch).FontSize(11).Font("monospace").TextColor(t.TextMuted)
			})
		})
	})
	if card.Clicked() {
		a.win.Update(func() { a.selID = tk.ID })
	}
}

// reviewMini 行1右端评审微型符号（无文字，v2.1 §5）。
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

// workspace 规格 §1 B2：任务头 + 操作条 + 内容。
// ptyView 渲染 v3 PTY 会话：顶部栏（返回 + 会话 id）+ MyGo terminal 占满。
func (a *app) ptyView(c *ui.Context, t *ui.Theme) {
	if a.ptyTerm == nil {
		conn, err := newWSConn(a.cli.Base, a.ptyActiveID)
		if err != nil {
			ui.Column(c).Grow(1).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "PTY 连接失败: "+err.Error()).TextColor(ui.Hex(tkDanger))
			})
			return
		}
		term, err := terminal.New(terminal.Options{
			Conn: conn,
			Font: terminal.Font{Size: 13},
		})
		if err != nil {
			ui.Column(c).Grow(1).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "terminal.New: "+err.Error()).TextColor(ui.Hex(tkDanger))
			})
			return
		}
		a.ptyConn = conn
		a.ptyTerm = term
	}
	ui.Column(c).Grow(1).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Height(36).Padding(0, 12, 0, 12).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Button(c, "← 返回").Clicked() {
				if a.ptyTerm != nil {
					a.ptyTerm.Close()
				}
				if a.ptyConn != nil {
					a.ptyConn.Close()
				}
				a.win.Update(func() {
					a.ptyActiveID = ""
					a.ptyConn = nil
					a.ptyTerm = nil
				})
			}
			ui.Text(c, "PTY 会话: "+a.ptyActiveID).FontSize(13).TextColor(t.TextMuted)
		})
		terminal.View(c, a.ptyTerm).Grow(1).FillWidth()
	})
}

// newPTYSession 创建一个 v3 PTY 会话（agent 由 a.ptyNewAgent 指定，默认 demo）。
func (a *app) newPTYSession(c *ui.Context) {
	agent := a.ptyNewAgent
	if agent == "" {
		agent = "demo"
	}
	a.act(c, "已创建 PTY 会话", "启动 PTY ", func() error {
		body, _ := json.Marshal(map[string]string{
			"agent": agent, "name": agent + " session",
		})
		req, _ := http.NewRequest("POST", a.cli.Base+"/api/v1/sessions", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var s struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
			return err
		}
		a.win.Update(func() {
			a.ptyActiveID = s.ID
			a.ptyConn = nil
			a.ptyTerm = nil
		})
		return nil
	})
}

func (a *app) workspace(c *ui.Context, t *ui.Theme) {
	// v3 M0：PTY 会话视图优先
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
		ui.Column(c).Grow(1).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, "从左侧选择一个任务").FontSize(14).TextColor(t.TextMuted)
		})
		return
	}

	ui.Column(c).Grow(1).FillWidth().Gap(12).Padding(0, 16, 0, 16).Children(func() {
		// B2.1 任务头单行 44px（v2.1 §6：删状态章）
		ui.Row(c).FillWidth().Height(44).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, tk.Name).FontSize(16).Bold()
			if tk.Agent != "" {
				ui.Text(c, "["+tk.Agent+"]").FontSize(11).Font("monospace").
					TextColor(agentBadgeColor(tk.Agent))
			}
			ui.Text(c, tk.Branch).FontSize(12).Font("monospace").
				TextColor(t.TextMuted).Tooltip(tk.Dir)
			ui.Spacer(c)
			a.lifecycleButton(c, t, tk)
		})

		// B2.2 上下文操作条 44px（按钮统一 28 高）
		ui.Row(c).FillWidth().Height(44).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Tabs(c, &a.tab, "终端", "Diff")
			ui.Spacer(c)
			// 评审组仅 done/failed 显示
			if tk.Status == "done" || tk.Status == "failed" {
				if ui.Button(c, "✔ 通过").Height(28).Radius(6).FontSize(12).Clicked() {
					a.act(c, "已通过", "评审 ", func() error {
						_, err := a.cli.SetReview(tk.ID, "approve", "GUI 评审通过")
						return err
					})
				}
				if ui.Button(c, "✘ 打回").Height(28).Radius(6).FontSize(12).Clicked() {
					a.act(c, "已打回", "评审 ", func() error {
						_, err := a.cli.SetReview(tk.ID, "reject", "GUI 评审打回")
						return err
					})
				}
				// 合并：仅 approved 可用；内联二次确认
				canMerge := tk.Review.Verdict == "approved"
				label := "⇥ 合并"
				if a.confirmMerge && time.Since(a.confirmUntil) < 3*time.Second {
					label = "确认合并到 main？"
				}
				b := ui.PrimaryButton(c, label).Height(28).Radius(6).FontSize(12)
				if !canMerge {
					b = b.Background(ui.Hex("#222A33")).TextColor(t.TextMuted)
				}
				if b.Clicked() && canMerge {
					if a.confirmMerge && time.Since(a.confirmUntil) < 3*time.Second {
						a.confirmMerge = false
						a.act(c, tk.Branch+" → main 已合并", "合并 ", func() error {
							_, err := a.cli.Merge(tk.ID)
							return err
						})
					} else {
						a.confirmMerge = true
						a.confirmUntil = time.Now()
					}
				}
			}
		})

		// B2.3 内容区
		if a.tab == 1 {
			a.loadDiff(c, tk.ID)
			a.diffView(c, t, tk)
		} else if term, ok := a.terms[tk.ID]; ok {
			terminal.View(c, term).Grow(1).FillWidth()
		} else {
			ui.Text(c, "终端未就绪").TextColor(t.TextMuted)
		}
	})
}

// lifecycleButton v2.1 §7：单按钮位 28 高；重跑内联二次确认。
func (a *app) lifecycleButton(c *ui.Context, t *ui.Theme, tk *client.Task) {
	switch tk.Status {
	case "pending":
		if ui.PrimaryButton(c, "▶ 启动").Height(28).Radius(6).FontSize(12).Clicked() {
			a.act(c, "已启动", "启动 ", func() error { return a.cli.Start(tk.ID) })
		}
	case "running":
		if ui.Button(c, "■ 停止").Height(28).Radius(6).FontSize(12).TextColor(ui.Hex(tkDanger)).Clicked() {
			a.act(c, "已停止", "停止 ", func() error { return a.cli.Stop(tk.ID) })
		}
	default: // done / failed → 重跑（引擎 stop 终态也是 failed）
		label := "↻ 重跑"
		if a.confirmRerun && time.Since(a.confirmUntil) < 3*time.Second {
			label = "确认重跑？输出将清空"
		}
		b := ui.Button(c, label).Height(28).Radius(6).FontSize(12).TextColor(ui.Hex(tkDanger))
		if b.Clicked() {
			if a.confirmRerun && time.Since(a.confirmUntil) < 3*time.Second {
				a.confirmRerun = false
				a.confirmUntil = time.Time{}
				a.act(c, "已重跑", "重跑 ", func() error { return a.cli.Start(tk.ID) })
			} else {
				a.confirmRerun = true
				a.confirmUntil = time.Now()
			}
		}
	}
}

// diffView 规格 §5.4：统计条 + 文件列表 + 着色预览（行首符号列）。
func (a *app) diffView(c *ui.Context, t *ui.Theme, tk *client.Task) {
	if a.diffLoad[tk.ID] {
		ui.Column(c).Grow(1).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Progress(c, -1)
			ui.Text(c, "正在采集 diff…").TextColor(t.TextMuted)
		})
		return
	}
	d := a.diffMap[tk.ID]
	if d == nil || len(d.Files) == 0 {
		ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(tkTerminalBg)).Radius(8).Padding(12).Children(func() {
			ui.Text(c, "该任务暂无改动 — agent 尚未写入文件").TextColor(t.TextMuted)
		})
		return
	}

	ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(tkTerminalBg)).Radius(8).Padding(12).Gap(8).Children(func() {
		// 统计条
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "%d 个文件 · +%d −%d", len(d.Files), d.Add, d.Del).
				FontSize(12).TextColor(t.TextMuted)
			ui.Spacer(c)
			if ui.Button(c, "复制 diff").FontSize(11).Clicked() {
				mygo.Clipboard.WriteText(d.Text)
				c.Toast("已复制 diff")
			}
		})

		// 文件树 + 内容
		ui.Row(c).Grow(1).FillWidth().Gap(10).Children(func() {
			ui.Column(c).Width(220).FillHeight().Gap(2).Children(func() {
				for _, f := range d.Files {
					sel := a.diffFile[tk.ID] == f.Path
					bg, fg := ui.Hex(tkSurface), t.Text
					if sel {
						bg = t.Accent.Alpha(0.14)
						fg = t.Accent
					}
					label := fmt.Sprintf("[+%d −%d] %s", f.Add, f.Del, shortPath(f.Path))
					if ui.Button(c, label).FontSize(11).Font("monospace").Background(bg).TextColor(fg).Clicked() {
						a.win.Update(func() { a.diffFile[tk.ID] = f.Path })
					}
				}
			})
			ui.Scroll(c).Grow(1).FillHeight().Background(ui.Hex(tkTerminalBg)).Radius(6).Padding(10, 8, 10, 8).Children(func() {
				for _, ln := range diffLines(*d, a.diffFile[tk.ID]) {
					ui.Row(c).Gap(6).Children(func() {
						ui.Text(c, diffSign(ln)).FontSize(12).Font("monospace").TextColor(diffLineColor(t, ln))
						ui.Text(c, ln).FontSize(12).Font("monospace").TextColor(diffLineColor(t, ln))
					})
				}
			})
		})
	})
}

// diffSign 返回行首符号列（+/−/空），强化色弱可读。
func diffSign(ln string) string {
	switch {
	case strings.HasPrefix(ln, "+"):
		return "+"
	case strings.HasPrefix(ln, "-"):
		return "−"
	default:
		return " "
	}
}

// errorState 规格 §6.3 断连错误卡。
func (a *app) errorState(c *ui.Context, t *ui.Theme) {
	ui.Column(c).Grow(1).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
		ui.Text(c, "✘ 无法连接 daemon").FontSize(16).Bold().TextColor(ui.Hex(tkDanger))
		ui.Text(c, a.errMsg).FontSize(12).TextColor(t.TextMuted)
		ui.Text(c, "agentord -demo -port 18080 &").
			FontSize(12).Font("monospace").Background(ui.Hex(tkSurface)).Padding(6, 10, 6, 10)
		if ui.PrimaryButton(c, "重连").Clicked() {
			a.win.Update(func() { a.connect() })
		}
	})
}

// fetchSessions 拉取 v3 PTY 会话列表。
func (a *app) fetchSessions() {
	resp, err := http.Get(a.cli.Base + "/api/v1/sessions")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var ss []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Branch   string `json:"branch"`
		Dir      string `json:"dir"`
		Agent    string `json:"agent"`
		Alive    bool   `json:"alive"`
		ExitCode int    `json:"exit_code"`
	}
	if json.NewDecoder(resp.Body).Decode(&ss) != nil {
		return
	}
	a.win.Update(func() { a.ptySessions = ss })
}

// openCreate 打开创建面板。
func (a *app) openCreate() {
	a.createOpen = true
	a.fErr = ""
}

// createForm 规格 §5.1：scrim + 居中面板表单。
func (a *app) createForm(c *ui.Context, t *ui.Theme) {
	ui.Column(c).Width(560).Background(ui.Hex(tkSurface)).Radius(10).Padding(24).Gap(14).Children(func() {
		ui.Text(c, "新建任务").FontSize(18).Bold()
		ui.Text(c, "在独立 worktree 里并行跑一个 agent").FontSize(12).TextColor(t.TextMuted)

		// 任务名（必填）
		nameBox := ui.TextInput(c, &a.fName).Placeholder("任务名（必填）")
		a.formFocus = a.formFocus || nameBox.FocusWithin()

		// agent（Combobox，●可用/○未安装）
		opts := []string{}
		for _, ag := range a.agents {
			tag := "●"
			if !ag.Available {
				tag = "○"
			}
			opts = append(opts, fmt.Sprintf("%s %s", tag, ag.Name))
		}
		ui.Combobox(c, &a.fAgent, opts).Label("Agent")

		// 分支（可选）
		branchBox := ui.TextInput(c, &a.fBranch).Placeholder("留空自动 feat/<id>")
		a.formFocus = a.formFocus || branchBox.FocusWithin()

		// prompt（必填，等宽）
		promptBox := ui.TextArea(c, &a.fPrompt).Placeholder("给 agent 的提示词（必填）…").
			Font("monospace").FontSize(13).Height(120)
		a.formFocus = a.formFocus || promptBox.FocusWithin()

		if a.fErr != "" {
			ui.Text(c, a.fErr).FontSize(12).TextColor(ui.Hex(tkDanger))
		}

		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Spacer(c)
			if ui.Button(c, "取消").Clicked() {
				a.win.Update(func() { a.createOpen = false })
			}
			if ui.Button(c, "创建").Clicked() {
				a.submitCreate(c, false)
			}
			if ui.PrimaryButton(c, "创建并启动").Clicked() {
				a.submitCreate(c, true)
			}
		})
	})
}

// submitCreate 前端校验 + POST 创建/创建并启动。
func (a *app) submitCreate(c *ui.Context, start bool) {
	if strings.TrimSpace(a.fName) == "" || strings.TrimSpace(a.fPrompt) == "" {
		a.fErr = "任务名与提示词为必填"
		return
	}
	// Combobox 值是 "● demo" 形式，剥掉前缀拿 agent 名
	agName := a.fAgent
	if i := strings.Index(agName, " "); i >= 0 {
		agName = agName[i+1:]
	}
	name, prompt, branch := a.fName, a.fPrompt, a.fBranch
	go func() {
		tk, err := a.cli.CreateTask(name, prompt, agName, branch)
		a.win.Update(func() {
			if err != nil {
				c.AddToast(ui.Toast{Title: "创建失败", Description: err.Error(), Type: "error"})
				return
			}
			a.createOpen = false
			a.upsert(tk)
			a.selID = tk.ID
			a.tab = 0
			c.Toast("任务已创建：" + tk.Name)
			if start {
				if err := a.cli.Start(tk.ID); err != nil {
					c.AddToast(ui.Toast{Title: "启动失败", Description: err.Error(), Type: "error"})
					return
				}
				c.Toast("已启动：" + tk.Name)
			}
			// 新任务终端 + SSE
			if _, ok := a.terms[tk.ID]; !ok {
				if term, err := terminal.New(terminal.Options{
					Conn: &daemonConn{closed: make(chan struct{})},
					Font: terminal.Font{Size: 13},
				}); err == nil {
					a.terms[tk.ID] = term
				}
			}
			a.tail(tk.ID)
		})
	}()
}

// ── diff 行着色（保留原 helper）──

func shortPath(p string) string {
	const max = 30
	if len(p) <= max {
		return p
	}
	return "…" + p[len(p)-max+1:]
}

func diffLines(d client.Diff, path string) []string {
	for _, f := range d.Files {
		if f.Path == path && f.Content != "" {
			return strings.Split(f.Content, "\n")
		}
	}
	return nil
}

func diffLineColor(t *ui.Theme, ln string) ui.Color {
	switch {
	case strings.HasPrefix(ln, "@@"):
		return ui.Hex(tkAccent)
	case strings.HasPrefix(ln, "diff --git "),
		strings.HasPrefix(ln, "index "),
		strings.HasPrefix(ln, "+++ "),
		strings.HasPrefix(ln, "--- "):
		return t.TextMuted
	case strings.HasPrefix(ln, "+"):
		return ui.Hex(tkSuccess)
	case strings.HasPrefix(ln, "-"):
		return ui.Hex(tkDanger)
	default:
		return t.Text
	}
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
		cli:      client.New(addr),
		leftSize: 300,
		tab:      0,
		diffMap:  map[string]*client.Diff{},
		diffFile: map[string]string{},
		diffLoad: map[string]bool{},
	}

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "agentor — 并行 agent 编排工作台",
			Width:     1180,
			Height:    760,
			MinWidth:  960,
			MinHeight: 600,
			Vibrancy:  mygo.VibrancySidebar,
			Content:   ui.View(a.view),
		})
		win.Center()
		a.win = win
		a.connect()

		win.OnClosed(func() {
			if a.cancel != nil {
				a.cancel()
			}
			for _, term := range a.terms {
				term.Close()
			}
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
