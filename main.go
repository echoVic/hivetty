// agentor — 并行 agent 编排工作台（MyGo native UI）。
//
// 阶段3：UI 与引擎完全解耦 —— 本程序是 headless daemon（agentord）的纯客户端：
//   - 通过 REST 拉取任务列表、控制生命周期、提交评审、合并分支
//   - 通过 SSE 把任务实时输出喂进终端渲染器（terminal.Options.Conn + Feed）
//
// 用法：先启动 agentord（默认 127.0.0.1:18080），再运行本程序。
//   agentord -demo &
//   agentor
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"agentor/client"
)

// app 是窗口状态的唯一权威来源。view 是它的纯函数：
// MyGo 在主线程上每帧调用 view，从其他 goroutine 改状态必须经 win.Update。
type app struct {
	cli    *client.Client
	tasks  []client.Task
	terms  map[string]*terminal.Terminal
	selID  string
	mode   string // "term" | "diff"
	diff   client.Diff
	diffFile string // diff 视图当前预览的文件路径
	msg    string // 状态栏提示
	errMsg string // 连接错误（非空时展示错误横幅）

	connOK bool
	win    *mygo.Window
	ctx    context.Context
	cancel context.CancelFunc
}

// statusColor 返回状态对应的强调色。
func statusColor(t *ui.Theme, st string) ui.Color {
	switch st {
	case "running":
		return t.Warning
	case "done":
		return t.Success
	case "failed":
		return t.Danger
	default:
		return t.TextMuted
	}
}

// statusLabel 返回状态的中文标签（符号 + 文字，不依赖颜色传达）。
func statusLabel(st string) string {
	switch st {
	case "pending":
		return "○ 待启动"
	case "running":
		return "▶ 运行中"
	case "done":
		return "✔ 已完成"
	case "failed":
		return "✘ 失败"
	default:
		return "· " + st
	}
}

// reviewMark 返回评审徽标。
func reviewMark(v string) string {
	switch v {
	case "approved":
		return "✔ 已通过"
	case "rejected":
		return "✘ 已打回"
	default:
		return "— 未评审"
	}
}

// connect 检查 daemon 健康并拉取任务列表，为每个任务建立终端 + SSE 订阅。
func (a *app) connect() {
	if a.cancel != nil {
		a.cancel()
	}
	a.ctx, a.cancel = context.WithCancel(context.Background())

	_, err := a.cli.Health()
	if err != nil {
		a.connOK = false
		a.errMsg = fmt.Sprintf("无法连接 daemon（%s）: %v", a.cli.Base, err)
		return
	}
	tasks, err := a.cli.List()
	if err != nil {
		a.connOK = false
		a.errMsg = fmt.Sprintf("拉取任务列表失败: %v", err)
		return
	}

	a.connOK = true
	a.errMsg = ""
	a.tasks = tasks
	if a.selID == "" && len(tasks) > 0 {
		a.selID = tasks[0].ID
	}
	a.terms = make(map[string]*terminal.Terminal, len(tasks))
	for _, tk := range tasks {
		// Conn 模式：终端不跑本地进程，输出完全来自 daemon（Feed 注入）
		term, err := terminal.New(terminal.Options{
			Conn: &daemonConn{closed: make(chan struct{})},
			Font: terminal.Font{Size: 13},
		})
		if err != nil {
			log.Printf("终端创建失败（%s）: %v", tk.ID, err)
			continue
		}
		a.terms[tk.ID] = term
		a.tail(tk.ID)
	}

	// 定期刷新任务状态（轻量轮询，状态变化即时性足够）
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
	a.msg = fmt.Sprintf("已连接 daemon（%s），%d 个任务", a.cli.Base, len(tasks))
}

// tail 订阅一个任务的 SSE 输出流。
func (a *app) tail(id string) {
	a.cli.Tail(a.ctx, id,
		func(t client.Task) { // snapshot
			a.win.Update(func() { a.upsert(t) })
		},
		func(b []byte) { // output
			log.Printf("FEED %s %d bytes", id, len(b))
			if term, ok := a.terms[id]; ok {
				term.Feed(b)
			}
		},
		func(t client.Task) { // exit
			a.win.Update(func() { a.upsert(t) })
		},
		func(err error) { // error
			a.win.Update(func() { a.msg = fmt.Sprintf("任务 %s 流中断: %v", id, err) })
		},
	)
}

// upsert 用最新状态更新任务列表（保留顺序）。
func (a *app) upsert(t client.Task) {
	for i := range a.tasks {
		if a.tasks[i].ID == t.ID {
			a.tasks[i] = t
			return
		}
	}
	a.tasks = append(a.tasks, t)
}

// sel 返回当前选中任务。
func (a *app) sel() *client.Task {
	for i := range a.tasks {
		if a.tasks[i].ID == a.selID {
			return &a.tasks[i]
		}
	}
	return nil
}

// act 在后台执行 daemon 操作并更新提示。
func (a *app) act(label string, fn func() error) {
	go func() {
		err := fn()
		a.win.Update(func() {
			if err != nil {
				a.msg = fmt.Sprintf("%s失败: %v", label, err)
			} else {
				a.msg = label + "成功"
			}
		})
	}()
}

func (a *app) view(c *ui.Context) {
	t := c.Theme()

	ui.Column(c).Fill().Children(func() {
		// ── 顶栏：标题 + 连接状态 ──
		ui.Row(c).FillWidth().Padding(12, 14, 8, 14).Gap(16).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "agentor").FontSize(18).Bold()
			ui.Text(c, "并行 agent 编排工作台").TextColor(t.TextMuted)
			conn := "● daemon 正常"
			connColor := t.Success
			if !a.connOK {
				conn = "● daemon 未连接"
				connColor = t.Danger
			}
			ui.Text(c, conn).TextColor(connColor).FontSize(12)
			ui.Spacer(c)
			if a.connOK {
				if ui.Button(c, "刷新").FontSize(12).Clicked() {
					go func() {
						tasks, err := a.cli.List()
						a.win.Update(func() {
							if err == nil {
								a.tasks = tasks
							}
						})
					}()
				}
			} else {
				if ui.Button(c, "重连").FontSize(12).Clicked() {
					a.connect()
				}
			}
		})

		// ── 主体：左任务列表 + 右侧工作区 ──
		ui.Row(c).Grow(1).FillWidth().Padding(0, 14, 0, 14).Gap(14).Children(func() {
			// 左侧任务列表
			ui.Column(c).Width(280).FillHeight().Gap(8).Children(func() {
				ui.Text(c, "任务").FontSize(13).Bold().TextColor(t.TextMuted)
				if len(a.tasks) == 0 {
					ui.Text(c, "（无任务，请先启动 agentord -demo）").FontSize(12).TextColor(t.TextMuted)
				}
				for i := range a.tasks {
					tk := &a.tasks[i]
					sel := tk.ID == a.selID
					bg := t.Surface
					title := t.Text
					if sel {
						bg = t.Accent.Alpha(0.16)
						title = t.Accent
					}
					card := ui.Column(c).Padding(10).Gap(3).Radius(8).Background(bg)
					card.Children(func() {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, statusLabel(tk.Status)).FontSize(13).Bold().
								TextColor(statusColor(t, tk.Status))
							ui.Text(c, reviewMark(tk.Review.Verdict)).FontSize(11).TextColor(t.TextMuted)
						})
						ui.Text(c, tk.Name).FontSize(14).Bold().TextColor(title)
						ui.Text(c, "分支 "+tk.Branch).FontSize(12).TextColor(t.TextMuted)
						ui.Text(c, "worktree "+tk.Dir).FontSize(12).TextColor(t.TextMuted)
					})
					if card.Clicked() {
						a.win.Update(func() { a.selID = tk.ID })
					}
				}
			})

			// 右侧：操作栏 + 内容区
			ui.Column(c).Grow(1).FillHeight().Gap(10).Children(func() {
				tk := a.sel()
				if tk == nil {
					ui.Text(c, "选中一个任务查看输出").TextColor(t.TextMuted).FontSize(13)
					return
				}

				// 操作栏（按钮紧凑：间距 6、字号 11，保证 5 个按钮+任务名在 900px 最小宽度内）
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, tk.Name).FontSize(14).Bold()
					ui.Text(c, statusLabel(tk.Status)).FontSize(12).
						TextColor(statusColor(t, tk.Status))
					ui.Text(c, reviewMark(tk.Review.Verdict)).FontSize(12).TextColor(t.TextMuted)
					ui.Spacer(c)

					if a.mode == "diff" {
						if ui.Button(c, "终端").FontSize(11).Clicked() {
							a.win.Update(func() { a.mode = "term" })
						}
					} else {
						if ui.Button(c, "查看 diff").FontSize(11).Clicked() {
							a.win.Update(func() { a.mode = "diff" })
							a.act("拉取 diff ", func() error {
								d, err := a.cli.Diff(tk.ID)
								if err == nil {
									a.win.Update(func() {
										a.diff = d
										// 默认预览第一个文件
										if len(d.Files) > 0 {
											a.diffFile = d.Files[0].Path
										} else {
											a.diffFile = ""
										}
									})
								}
								return err
							})
						}
					}
					if tk.Status == "running" {
						if ui.Button(c, "停止").FontSize(11).Clicked() {
							a.act("停止 ", func() error { return a.cli.Stop(tk.ID) })
						}
					} else {
						if ui.Button(c, "启动").FontSize(11).Clicked() {
							a.act("启动 ", func() error { return a.cli.Start(tk.ID) })
						}
					}
				})

				// 评审条：通过 / 打回 / 合并（独立一行，避免操作栏按钮溢出窗口）
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "评审").FontSize(12).Bold().TextColor(t.TextMuted)
					if ui.Button(c, "通过").FontSize(11).Clicked() {
						a.act("评审 ", func() error {
							_, err := a.cli.SetReview(tk.ID, "approve", "GUI 评审通过")
							return err
						})
					}
					if ui.Button(c, "打回").FontSize(11).Clicked() {
						a.act("评审 ", func() error {
							_, err := a.cli.SetReview(tk.ID, "reject", "GUI 评审打回")
							return err
						})
					}
					if ui.Button(c, "合并").FontSize(11).Clicked() {
						a.act("合并 ", func() error {
							_, err := a.cli.Merge(tk.ID)
							return err
						})
					}
					ui.Spacer(c)
					if a.diff.Text != "" {
						ui.Text(c, "有待合并改动，评审通过后合并").FontSize(11).TextColor(t.TextMuted)
					}
				})

				// 内容区：终端或 diff
				if a.mode == "diff" {
					ui.Column(c).Grow(1).FillWidth().Background(t.Surface).Radius(8).Padding(12).Children(func() {
						if len(a.diff.Files) == 0 {
							ui.Text(c, "（该任务暂无改动）").TextColor(t.TextMuted).FontSize(12)
						} else {
							stat := fmt.Sprintf("%d 个文件  +%d -%d", len(a.diff.Files), a.diff.Add, a.diff.Del)
							ui.Text(c, stat).FontSize(12).TextColor(t.TextMuted)
							ui.Text(c, "点击左侧文件查看内容").FontSize(11).TextColor(t.TextMuted)
							ui.Spacer(c)
							// 左：文件列表（可点选）｜右：选中文件的着色内容预览
							ui.Row(c).Grow(1).FillWidth().Gap(10).Children(func() {
								ui.Column(c).Width(236).FillHeight().Gap(3).Children(func() {
									for _, f := range a.diff.Files {
										sel := f.Path == a.diffFile
										label := fmt.Sprintf("+%d -%d  %s", f.Add, f.Del, shortPath(f.Path))
										bg, fg := t.Surface, t.Text
										if sel {
											bg, fg = t.Accent.Alpha(0.16), t.Accent
										}
										if ui.Button(c, label).FontSize(11).Font("monospace").Background(bg).TextColor(fg).Clicked() {
											a.win.Update(func() { a.diffFile = f.Path })
										}
									}
								})
								ui.Scroll(c).Grow(1).FillHeight().Background(t.Background).Radius(6).Padding(10, 8, 10, 8).Children(func() {
									for _, ln := range diffLines(a.diff, a.diffFile) {
										col := diffLineColor(t, ln)
										ui.Text(c, ln).FontSize(12).Font("monospace").TextColor(col)
									}
								})
							})
						}
					})
				} else if term, ok := a.terms[tk.ID]; ok {
					terminal.View(c, term).Grow(1).FillWidth()
				} else {
					ui.Text(c, "终端未就绪").TextColor(t.TextMuted)
				}
			})
		})

		// ── 底部状态栏 ──
		ui.Row(c).FillWidth().Padding(14, 10, 14, 10).Gap(12).AlignItems(ui.Center).Children(func() {
			if a.errMsg != "" {
				ui.Text(c, a.errMsg).FontSize(12).TextColor(t.Danger)
			} else {
				ui.Text(c, "●").TextColor(t.Success)
				ui.Text(c, a.msg).FontSize(12).TextColor(t.TextMuted)
			}
		})
	})
}

// shortPath 截断超长路径，保留尾部（diff 文件路径通常尾部最有辨识度）。
func shortPath(p string) string {
	const max = 30
	if len(p) <= max {
		return p
	}
	return "…" + p[len(p)-max+1:]
}

// diffLines 返回当前预览文件的逐行内容；未选中或内容为空时返回空。
func diffLines(d client.Diff, path string) []string {
	for _, f := range d.Files {
		if f.Path == path && f.Content != "" {
			return strings.Split(f.Content, "\n")
		}
	}
	return nil
}

// diffLineColor 按 diff 行类型着色：
//   hunk（@@）→ 强调青；文件头（diff --git / index / mode / +++ / ---）→ 弱化灰
//   新增行（+）→ 绿；删除行（-）→ 玫红；其余 → 正文色
func diffLineColor(t *ui.Theme, ln string) ui.Color {
	switch {
	case strings.HasPrefix(ln, "@@"):
		return t.Accent
	case strings.HasPrefix(ln, "diff --git "),
		strings.HasPrefix(ln, "index "),
		strings.HasPrefix(ln, "new file mode"),
		strings.HasPrefix(ln, "old mode"),
		strings.HasPrefix(ln, "new mode"),
		strings.HasPrefix(ln, "similarity index"),
		strings.HasPrefix(ln, "+++ "),
		strings.HasPrefix(ln, "--- "):
		return t.TextMuted
	case strings.HasPrefix(ln, "+"):
		return t.Success
	case strings.HasPrefix(ln, "-"):
		return t.Danger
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

func (c *daemonConn) Read(p []byte) (int, error) { <-c.closed; return 0, io.EOF }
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
		cli:   client.New(addr),
		selID: "",
		mode:  "term",
	}

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "agentor — 并行 agent 编排工作台",
			Width:     1180,
			Height:    760,
			MinWidth:  900,
			MinHeight: 560,
			Content:   ui.View(a.view),
		})
		// 窗口居中：不持久化位置（StateKey 会把窗口留在屏幕外，例如 1280 宽屏上
		// 1180 宽的窗口靠右时右侧操作按钮整列被裁剪）。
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
