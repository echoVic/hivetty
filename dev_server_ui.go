package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// devDialog 是「启动开发服务器」弹窗：第一次确认命令，或者改命令。
type devDialog struct {
	open       bool
	wid        string
	cmd        client.DevCommand // 打开时选中的那条，没有任何命令时为零值
	text       string
	preview    bool
	hadPreview bool
	busy       bool
	err        string
}

// devTerminals 返回工作区里正在跑开发服务器的终端。
func (a *app) devTerminals(wid string) []client.WorkspaceTerminal {
	var out []client.WorkspaceTerminal
	if ws := a.findWorkspace(wid); ws != nil {
		for _, tm := range ws.Terminals {
			if tm.Role == client.TerminalRoleDev && tm.Alive {
				out = append(out, tm)
			}
		}
	}
	return out
}

// loadDevInfo 取工作区的启动命令，给右键菜单用。取不到就当没有，点 ▶ 时会再取一次并报错。
func (a *app) loadDevInfo(wid string) {
	if a.skipDial || a.cli == nil || isSSHWorkspace(a.findWorkspace(wid)) {
		return
	}
	cli := a.cli
	go func() {
		info, err := cli.DevServer(wid)
		a.update(func() {
			if err == nil {
				a.setDevInfo(wid, info)
			}
		})
	}()
}

func (a *app) setDevInfo(wid string, info client.DevServer) {
	if a.devInfo == nil {
		a.devInfo = map[string]client.DevServer{}
	}
	a.devInfo[wid] = info
}

// toggleDevServer 是 ▶ / ■ 按钮：在跑就停，没跑就启动。
func (a *app) toggleDevServer(wid string) {
	running := a.devTerminals(wid)
	if len(running) == 0 {
		a.startDevServer(wid, "", false)
		return
	}
	for _, tm := range running {
		a.closeTerminalTab(wid, tm.ID)
	}
}

// startDevServer 启动 id 那条命令，空则用第一条。还没有命令、或者命令没确认过时打开弹窗。
// show 为真时切到它的标签页。
func (a *app) startDevServer(wid, id string, show bool) {
	if a.skipDial || a.cli == nil {
		return
	}
	cli := a.cli
	go func() {
		info, err := cli.DevServer(wid)
		a.update(func() {
			if oldDaemonError(err) {
				a.notifyErr(tr("启动开发服务器失败"), fmt.Errorf("%s", tr("后台服务还是旧版本，重启 Hivetty 后再试")))
				return
			}
			if err != nil {
				a.notifyErr(tr("启动开发服务器失败"), err)
				return
			}
			a.setDevInfo(wid, info)
			cmd := pickDevCommand(info, id)
			if !cmd.Approved {
				a.openDevDialog(wid, cmd, info.Preview)
				return
			}
			a.launchDevServer(wid, cmd.ID, "", info.Preview, show)
		})
	}()
}

func pickDevCommand(info client.DevServer, id string) client.DevCommand {
	for _, c := range info.Commands {
		if id == "" || c.ID == id {
			return c
		}
	}
	return client.DevCommand{}
}

func (a *app) launchDevServer(wid, id, approve string, preview, show bool) {
	cli := a.cli
	go func() {
		tid, err := cli.StartDevServer(wid, id, approve)
		ws, gErr := cli.GetWorkspace(wid)
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("启动开发服务器失败"), err)
				return
			}
			a.devServerStarted(wid, tid, preview, show)
			if gErr == nil {
				a.upsertWorkspace(ws)
			}
			if show {
				a.showTerminalTab(wid, tid)
			}
			a.followDevServers()
		})
	}()
}

func (a *app) devServerStarted(wid, tid string, preview, show bool) {
	if a.devStarting == nil {
		a.devStarting = map[string]bool{}
	}
	a.devStarting[termKey(wid, tid)] = preview
	if !show {
		a.notify(tr("正在启动开发服务器，日志在新的标签页里"))
	}
}

// showTerminalTab 切到工作区里的某个终端标签页，不改变选中的工作区。
func (a *app) showTerminalTab(wid, tid string) {
	ws := a.findWorkspace(wid)
	if ws == nil {
		return
	}
	su := a.workspaceViewState(ws)
	if leaf := su.findLeafByTID(tid); leaf != nil {
		leaf.activeTID, su.focusedPaneID = tid, leaf.id
	}
}

// followDevServers 跟着刚启动的开发服务器：有网址了就打开预览，没起来就切到它的日志。
// 预览只在它的工作区正显示着时打开，切走了就等切回来。
func (a *app) followDevServers() {
	for key, preview := range a.devStarting {
		wid, tid, _ := strings.Cut(key, "/")
		ws := a.findWorkspace(wid)
		tm := terminalByID(ws, tid)
		switch {
		case tm == nil:
			if ws == nil {
				delete(a.devStarting, key)
			}
		case !tm.Alive:
			delete(a.devStarting, key)
			if tm.ExitCode != 0 {
				a.showTerminalTab(wid, tid)
				a.notifyErr(tr("开发服务器没有启动起来"), fmt.Errorf("%s", trf("进程已退出 (code=%d)", tm.ExitCode)))
			}
		case tm.URL != "" && !preview:
			delete(a.devStarting, key)
		case tm.URL != "" && a.selID == wid:
			delete(a.devStarting, key)
			a.openWebPreview(tm.URL)
		}
	}
}

func (a *app) openDevDialog(wid string, cmd client.DevCommand, preview bool) {
	a.devDialog = devDialog{open: true, wid: wid, cmd: cmd, text: cmd.Shown, preview: preview, hadPreview: preview}
}

// editDevCommand 从菜单打开弹窗改命令。
func (a *app) editDevCommand(wid string) {
	info, ok := a.devInfo[wid]
	a.openDevDialog(wid, pickDevCommand(info, ""), info.Preview || !ok)
}

// devDialogUnchanged 报告弹窗里的命令是不是原来那条，没改过。
func (d *devDialog) unchanged() bool {
	return d.cmd.ID != "" && d.cmd.Source != "detected" && strings.TrimSpace(d.text) == d.cmd.Shown
}

// wholeCommand 是单行输入框里显示不全的仓库命令，改成完整列出来：用户点头的必须是看得到的全部内容。
func (d *devDialog) wholeCommand() string {
	if d.cmd.Source != "repo" || !d.unchanged() || !strings.Contains(d.cmd.Shown, "\n") && cellWidth(d.cmd.Shown) <= 50 {
		return ""
	}
	return d.cmd.Shown
}

// cellWidth 是文字在等宽字体里占几格，中日韩文字算两格。
func cellWidth(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x1100 {
			n++
		}
	}
	return n
}

func (d *devDialog) canSubmit() bool {
	return !d.busy && (strings.TrimSpace(d.text) != "" || d.cmd.Source == "user")
}

func (a *app) submitDevDialog() {
	d := &a.devDialog
	if !d.open || !d.canSubmit() {
		return
	}
	d.busy, d.err = true, ""
	cli, wid, id, approve := a.cli, d.wid, d.cmd.ID, ""
	text, preview := strings.TrimSpace(d.text), d.preview
	var newCommand *string
	var newPreview *bool
	if d.unchanged() {
		approve = d.cmd.Command
	} else {
		newCommand, id = &text, "user"
	}
	if d.preview != d.hadPreview {
		newPreview = &preview
	}
	start := text != "" && len(a.devTerminals(wid)) == 0
	go func() {
		var info client.DevServer
		var err error
		if newCommand != nil || newPreview != nil {
			info, err = cli.SetDevServer(wid, newCommand, newPreview)
		}
		tid := ""
		if err == nil && start {
			tid, err = cli.StartDevServer(wid, id, approve)
		}
		if err == nil {
			info, err = cli.DevServer(wid)
		}
		ws, gErr := cli.GetWorkspace(wid)
		a.update(func() {
			current := a.devDialog.open && a.devDialog.wid == wid
			if err != nil {
				if current {
					a.devDialog.busy, a.devDialog.err = false, trErr(err)
				} else {
					a.notifyErr(tr("启动开发服务器失败"), err)
				}
				return
			}
			if current {
				a.devDialog.open = false
			}
			a.setDevInfo(wid, info)
			if tid != "" {
				a.devServerStarted(wid, tid, preview, false)
			}
			if gErr == nil {
				a.upsertWorkspace(ws)
			}
			a.followDevServers()
		})
	}()
}

// devCommandNote 说明弹窗里的命令从哪来、存在哪。
func (a *app) devCommandNote() string {
	d := &a.devDialog
	switch {
	case d.cmd.Source == "repo" && d.unchanged():
		return tr("来自这个仓库的 .hivetty.json。同意后不再问，命令有改动会重新问")
	case d.cmd.Source == "repo":
		return tr("改过的命令只存在这台电脑上，不动仓库里的 .hivetty.json")
	case d.cmd.Source == "detected":
		return tr("从 package.json 认出来的，可以改。这个仓库的工作区都会用它")
	}
	return tr("在仓库目录里运行，比如 pnpm dev。这个仓库的工作区都会用它")
}

func (a *app) devServerButton(t *ui.Theme, wid string, disconnected func() bool) {
	a.loadDevInfo(wid)
	running := func() bool { a.observe(); return len(a.devTerminals(wid)) > 0 }
	ui.Show(func() bool { a.observe(); ws := a.findWorkspace(wid); return ws != nil && !isSSHWorkspace(ws) }, func() {
		ui.DynamicOn(running, func(on bool) {
			icon, color, label, tip := iconPlay, t.TextMuted, a.localeText("启动开发服务器"), a.localeText("启动开发服务器（右键更多）")
			if on {
				icon, color, label, tip = iconStop, t.Danger, a.localeText("停止开发服务器"), a.localeText("停止开发服务器（右键更多）")
			}
			iconButton("pane-dev", icon, 12, 26, 24, "", "", color, style.Transparent, false, onUI(a, func() { a.toggleDevServer(wid) })).
				Label(label).Tooltip(tip).Disabled(disconnected).
				ContextMenu(func(m *ui.Menu) { a.devServerMenu(m, wid) })
		})
	})
}

func (a *app) devServerMenu(m *ui.Menu, wid string) {
	byID := map[string]client.WorkspaceTerminal{}
	for _, tm := range a.devTerminals(wid) {
		byID[tm.DevID] = tm
		if tm.URL != "" {
			m.Item(trf("打开 %s", tm.URL)).OnClick(onUI(a, func() { a.openWebPreview(tm.URL) }))
		}
	}
	for _, cmd := range a.devInfo[wid].Commands {
		if cmd.Source == "detected" {
			continue
		}
		name := cmd.Name
		if name == "" {
			name = shortenTabTitle(cmd.Shown, 40)
		}
		if tm, ok := byID[cmd.ID]; ok {
			m.Item(trf("重新启动 %s", name)).OnClick(onUI(a, func() { a.restartDevServer(wid, tm) }))
			m.Item(trf("停止 %s", name)).OnClick(onUI(a, func() { a.closeTerminalTab(wid, tm.ID) }))
			continue
		}
		m.Item(trf("启动 %s", name)).OnClick(onUI(a, func() { a.startDevServer(wid, cmd.ID, false) }))
	}
	m.Separator()
	m.Item(tr("修改启动命令…")).OnClick(onUI(a, func() { a.editDevCommand(wid) }))
}

func (a *app) restartDevServer(wid string, tm client.WorkspaceTerminal) {
	cli := a.cli
	if a.skipDial || cli == nil {
		return
	}
	go func() {
		err := cli.CloseTerminal(wid, tm.ID)
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("启动开发服务器失败"), err)
				return
			}
			a.closeTermEntry(termKey(wid, tm.ID))
			a.startDevServer(wid, tm.DevID, false)
		})
	}()
}

func (a *app) devServerModal() {
	open, text, preview := binding(a, &a.devDialog.open), binding(a, &a.devDialog.text), binding(a, &a.devDialog.preview)
	closeModal := func() { a.devDialog.open = false }
	a.trackOverlay(&a.devDialog.open, func() {})
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 500 })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("启动开发服务器")).Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.Grow(1))
			a.formCloseButton("dev-close", "关闭", "关闭弹窗 (Esc)", closeModal)
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(10)).Children(func() {
			reactiveField(a.localeText("启动命令"), func(caption ui.Element) {
				ui.Show(func() bool { a.observe(); return a.devDialog.wholeCommand() != "" }, func() {
					ui.ScrollView().Key("dev-whole-command").Style(style.MaxHeight(220), style.Width(style.Fill), style.Padding(8, 10, 8, 10), style.Radius(6),
						style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) })).
						Role(ui.RoleGroup).LabelledBy(caption).Children(func() {
						ui.Text(func() string { a.observe(); return a.devDialog.wholeCommand() }).
							Style(style.Width(style.Fill), style.Font(func() string { a.observe(); return a.codeFontFamily() }), style.FontSize(12), style.LineHeight(1.45))
					})
					ui.Row().Style(style.Width(style.Fill)).Children(func() {
						ui.Button(a.localeText("换成自己的命令")).Key("dev-own-command").OnClick(onUI(a, func() { a.devDialog.text = "" }))
					})
				}, func() {
					ui.TextInput(text).Placeholder("pnpm dev").OnChange(onUI(a, func() {})).OnSubmit(onUI(a, a.submitDevDialog)).
						Key("dev-command").AutoFocus().LabelledBy(caption).
						Style(style.Width(style.Fill), style.Font(func() string { a.observe(); return a.codeFontFamily() }), style.FontSize(12))
				})
				ui.Text(func() string { a.observe(); return a.devCommandNote() }).
					Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted), style.Width(style.Fill))
			})
			ui.Checkbox(preview, tr("启动后打开网页预览")).Key("dev-preview").Style(style.FontSize(12))
			ui.Show(func() bool { a.observe(); return a.devDialog.err != "" }, func() {
				ui.Text(func() string { a.observe(); return a.devDialog.err }).Style(style.FontSize(12), style.TextColor(style.Palette.Danger), style.Width(style.Fill))
			})
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Align(style.Center),
			style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) }), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Spacer()
			ui.Button(a.localeText("取消")).Key("dev-cancel").OnClick(onUI(a, closeModal))
			ui.PrimaryButton(func() string {
				a.observe()
				if strings.TrimSpace(a.devDialog.text) == "" && a.devDialog.cmd.Source == "user" || len(a.devTerminals(a.devDialog.wid)) > 0 {
					return tr("保存")
				}
				return tr("启动")
			}).Key("dev-submit").Disabled(func() bool { a.observe(); return !a.devDialog.canSubmit() }).OnClick(onUI(a, a.submitDevDialog))
		})
	})
}
