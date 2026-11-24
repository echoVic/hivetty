package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// openCreate 打开新建任务 Modal 并重置校验错误。
func (a *app) openCreate() {
	a.createOpen = true
	a.fNameErr = ""
	a.fPromptErr = ""
	if a.fAgent == "" {
		for _, ag := range a.agents {
			if ag.Available {
				a.fAgent = formatAgentOption(ag.Name, true)
				break
			}
		}
	}
}

func formatAgentOption(name string, available bool) string {
	if available {
		return "● " + name
	}
	return "○ " + name
}

func parseAgentOption(opt string) string {
	if i := strings.Index(opt, " "); i >= 0 {
		return strings.TrimSpace(opt[i+1:])
	}
	return strings.TrimSpace(opt)
}

// createForm 使用 MyGo v0.10.0 的 ui.Field（自带标签关联、错误描边与无障碍支持）
// 与 ui.Modal（自动接管焦点、拦截外部快捷键与 Escape 关闭）渲染新建任务表单。
func (a *app) createForm(c *ui.Context, t *ui.Theme) {
	ui.Column(c).Width(560).Background(ui.Hex(tkSurface)).Radius(10).Padding(24).Gap(14).Children(func() {
		ui.Text(c, "新建任务").FontSize(18).Bold()
		ui.Text(c, "在独立 worktree 里并行跑一个 agent").FontSize(12).TextColor(t.TextMuted)

		ui.Field(c, "任务名", func() {
			in := ui.TextInput(c.Key("create-name"), &a.fName).Placeholder("任务名（必填）").AutoFocus()
			if in.Changed() && strings.TrimSpace(a.fName) != "" {
				a.fNameErr = ""
			}
			if in.Submitted() {
				a.submitCreate(true)
			}
		}).Error(a.fNameErr)

		opts := make([]string, 0, len(a.agents))
		for _, ag := range a.agents {
			opts = append(opts, formatAgentOption(ag.Name, ag.Available))
		}
		ui.Field(c, "Agent", func() {
			ui.Combobox(c.Key("create-agent"), &a.fAgent, opts).Label("Agent")
		})

		ui.Field(c, "分支（可选）", func() {
			ui.TextInput(c.Key("create-branch"), &a.fBranch).Placeholder("留空自动 feat/<id>")
		})

		ui.Field(c, "提示词", func() {
			ta := ui.TextArea(c.Key("create-prompt"), &a.fPrompt).
				Placeholder("给 agent 的提示词（必填）…").
				Font("monospace").FontSize(13).Height(120)
			if ta.Changed() && strings.TrimSpace(a.fPrompt) != "" {
				a.fPromptErr = ""
			}
		}).Error(a.fPromptErr)

		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).AlignItems(ui.Center).Children(func() {
			ui.Button(c.Key("create-cancel"), "取消").OnClick(func() {
				a.createOpen = false
			})
			ui.Button(c.Key("create-only"), "创建").OnClick(func() {
				a.submitCreate(false)
			})
			ui.PrimaryButton(c.Key("create-start"), "创建并启动").OnClick(func() {
				a.submitCreate(true)
			})
		})
	})
}

// submitCreate 执行前端校验并异步 POST 创建（可选立即启动）。
// 所有后台回调均经 a.update 回到主线程，不捕获任何 *ui.Context。
func (a *app) submitCreate(start bool) {
	a.fNameErr = ""
	a.fPromptErr = ""
	if strings.TrimSpace(a.fName) == "" {
		a.fNameErr = "任务名为必填"
	}
	if strings.TrimSpace(a.fPrompt) == "" {
		a.fPromptErr = "提示词为必填"
	}
	if a.fNameErr != "" || a.fPromptErr != "" {
		return
	}

	agName := parseAgentOption(a.fAgent)
	name, prompt, branch := strings.TrimSpace(a.fName), a.fPrompt, strings.TrimSpace(a.fBranch)

	go func() {
		tk, err := a.cli.CreateTask(name, prompt, agName, branch)
		if err != nil {
			a.update(func() {
				a.notifyErr("创建失败", err)
			})
			return
		}
		var startErr error
		if start {
			startErr = a.cli.Start(tk.ID)
		}
		a.update(func() {
			a.createOpen = false
			a.fName = ""
			a.fBranch = ""
			a.fPrompt = ""
			a.detachPTY()
			a.upsert(tk)
			a.selID = tk.ID
			a.tab = 0
			a.notify("任务已创建：" + tk.Name)
			if start {
				if startErr != nil {
					a.notifyErr("启动失败", startErr)
				} else {
					a.notify(fmt.Sprintf("已启动：%s", tk.Name))
				}
			}
			a.ensureTaskTerminal(tk.ID)
			a.tail(tk.ID)
		})
	}()
}

// ensureTaskTerminal 为 v2 只读 SSE 任务懒创建终端实例。
func (a *app) ensureTaskTerminal(id string) {
	if a.terms == nil {
		a.terms = map[string]*terminal.Terminal{}
	}
	if _, ok := a.terms[id]; ok {
		return
	}
	term, err := terminal.New(terminal.Options{
		Conn:          &daemonConn{closed: make(chan struct{})},
		Font:          terminal.Font{Size: 13},
		Theme:         parallelTerminalTheme(),
		NoExitMessage: true,
		OnSearch: func(st terminal.SearchStatus) {
			if a.ptyActiveID == "" && a.selID == id {
				a.onTerminalSearch(st)
			}
		},
	})
	if err == nil {
		a.terms[id] = term
	}
}
