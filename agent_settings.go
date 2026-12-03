package main

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

func (a *app) openAgentSettingsModal() {
	a.notifyOpen = false
	a.paletteOpen = false
	a.settingsTab = 1
	a.agentsShowUninstalled = true
	a.fontOpen = true
	a.scanAgentsAsync()
}

func (a *app) isAgentEnabled(name string) bool {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" || key == "demo" {
		return false
	}
	if key == "shell" {
		return true
	}
	return !a.disabledAgents[key]
}

func (a *app) setAgentEnabled(name string, on bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" || key == "demo" || key == "shell" {
		return
	}
	if a.disabledAgents == nil {
		a.disabledAgents = map[string]bool{}
	}
	if on {
		delete(a.disabledAgents, key)
	} else {
		a.disabledAgents[key] = true
	}
	if !on && strings.EqualFold(parseAgentOption(a.fAgent), key) {
		a.fAgent = a.defaultModalAgent()
	}
	a.saveLayoutIfChanged()
}

func (a *app) sortedDisabledAgents() []string {
	if len(a.disabledAgents) == 0 {
		return nil
	}
	out := make([]string, 0, len(a.disabledAgents))
	for k, off := range a.disabledAgents {
		if off && strings.TrimSpace(k) != "" {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func (a *app) syncTestAgentScan() {
	installedByName := map[string]client.Agent{}
	for _, ag := range a.agents {
		if ag.Available {
			installedByName[strings.ToLower(strings.TrimSpace(ag.Name))] = ag
		}
	}
	cat := engine.MainstreamAgentCatalog()
	res := make([]engine.AgentScanResult, len(cat))
	for i, entry := range cat {
		r := engine.AgentScanResult{AgentCatalogEntry: entry}
		if ag, ok := installedByName[strings.ToLower(entry.Name)]; ok {
			r.Installed = true
			r.BinPath = ag.Bin
			if r.BinPath == "" {
				r.BinPath = entry.Bin
			}
		}
		res[i] = r
	}
	a.agentScan = res
	a.agentScanned = true
	a.agentScanning = false
}

func (a *app) scanAgentsAsync() {
	if a.skipDial {
		a.syncTestAgentScan()
		return
	}
	if a.agentScanning {
		return
	}
	a.agentScanning = true
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cli := a.cli
	connOK := a.connOK
	go func() {
		scanCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		results := engine.ScanAgentCatalog(scanCtx)
		var daemonAgents []client.Agent
		if connOK && cli != nil {
			if ags, err := cli.RescanAgents(); err == nil {
				daemonAgents = ags
			} else if ags, err := cli.Agents(); err == nil {
				daemonAgents = ags
			}
		}
		a.update(func() {
			a.agentScan = results
			a.agentScanned = true
			a.agentScanning = false
			if len(daemonAgents) > 0 {
				a.agents = filterVisibleAgents(daemonAgents)
			}
		})
	}()
}

// visibleSelectableAgents 合并 daemon 已注册与本机扫描发现的已安装 CLI agent，过滤 demo 与被关闭项。
func (a *app) visibleSelectableAgents() []client.Agent {
	scanByName := make(map[string]engine.AgentScanResult, len(a.agentScan))
	for _, item := range a.agentScan {
		scanByName[strings.ToLower(item.Name)] = item
	}

	var out []client.Agent
	seen := map[string]bool{}
	for _, ag := range a.agents {
		key := strings.ToLower(strings.TrimSpace(ag.Name))
		if key == "" || key == "demo" || seen[key] {
			continue
		}
		if !a.isAgentEnabled(key) {
			continue
		}
		if item, ok := scanByName[key]; ok {
			if ag.DisplayName == "" {
				ag.DisplayName = item.DisplayName
			}
			if ag.InstallCmd == "" {
				ag.InstallCmd = item.InstallCmd
			}
			if item.Installed {
				ag.Available = true
			}
		} else if ent, ok := engine.LookupCatalogEntry(key); ok && ag.DisplayName == "" {
			ag.DisplayName = ent.DisplayName
		}
		seen[key] = true
		out = append(out, ag)
	}

	for _, item := range a.agentScan {
		key := strings.ToLower(strings.TrimSpace(item.Name))
		if !item.Installed || key == "" || key == "demo" || seen[key] {
			continue
		}
		if !a.isAgentEnabled(key) {
			continue
		}
		bin := item.BinPath
		if bin == "" {
			bin = item.Bin
		}
		seen[key] = true
		out = append(out, client.Agent{
			Name:        item.Name,
			DisplayName: item.DisplayName,
			Bin:         bin,
			Args:        append([]string(nil), item.Args...),
			Desc:        item.Desc,
			InstallCmd:  item.InstallCmd,
			DocsURL:     item.DocsURL,
			Available:   true,
		})
	}
	return out
}

func agentMonogram(name, display string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "claude":
		return "CC"
	case "codex":
		return "CX"
	case "gemini":
		return "GM"
	case "opencode":
		return "OC"
	case "copilot":
		return "GH"
	case "pi":
		return "PI"
	case "kimi":
		return "KM"
	case "qwen":
		return "QW"
	case "aider":
		return "AI"
	case "amp":
		return "AM"
	case "grok":
		return "GK"
	case "agy":
		return "AG"
	case "goose":
		return "GS"
	case "hermes":
		return "HM"
	case "openclaw":
		return "OL"
	case "cursor-agent":
		return "CR"
	case "cline":
		return "CL"
	}
	s := strings.TrimSpace(display)
	if s == "" {
		s = name
	}
	rs := []rune(strings.ToUpper(s))
	if len(rs) >= 2 {
		return string(rs[:2])
	}
	return string(rs)
}

func agentSettingsAccentFor(pal themePalette, name string) ui.Color {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "claude":
		return ui.Hex(pal.AgentClaude)
	case "codex":
		return ui.Hex(pal.AgentCodex)
	case "opencode", "kimi", "qwen":
		return ui.Hex(pal.AgentOpenCode)
	case "gemini", "copilot", "agy":
		return ui.Hex(pal.Port)
	case "grok", "amp", "hermes":
		return ui.Hex(pal.Warn)
	case "aider", "goose", "cline":
		return ui.Hex(pal.Success)
	default:
		return ui.Hex(pal.AgentDefault)
	}
}

func (a *app) installAgentAction(entry engine.AgentCatalogEntry) {
	cmd := strings.TrimSpace(entry.InstallCmd)
	if cmd == "" {
		return
	}
	label := entry.DisplayName
	if label == "" {
		label = entry.Name
	}
	a.fontOpen = false

	if a.skipDial || !a.connOK || a.cli == nil {
		a.notify(tr("安装命令（请在终端执行）：") + cmd)
		return
	}

	fullCmd := trf("%s && printf '\\n\\033[32m✓ %s 安装完成，打开「设置 → Agent 接入」点击重新扫描即可接入\\033[0m\\n'", cmd, label)
	tabTitle := tr("安装 ") + label

	if s := a.selWorkspace(); s != nil {
		sid := s.ID
		cwd := a.paneLiveDir(s, "")
		go func() {
			tm, err := a.cli.AddTerminalInDir(sid, "shell", tabTitle, cwd)
			if err != nil {
				a.update(func() { a.notifyErr(tr("打开安装终端失败"), err) })
				return
			}
			updated, gErr := a.cli.GetWorkspace(sid)
			a.update(func() {
				if cur := a.findWorkspace(sid); cur != nil {
					su := a.workspaceViewState(cur)
					if leaf := su.focusedLeaf(); leaf != nil {
						if !slicesContains(leaf.tabs, tm.ID) {
							leaf.tabs = append(leaf.tabs, tm.ID)
						}
						leaf.activeTID = tm.ID
						su.focusedPaneID = leaf.id
					}
				}
				if gErr == nil {
					a.upsertWorkspace(updated)
				}
				a.saveLayoutIfChanged()
				a.notify(tr("已在新终端标签中开始安装 ") + label)
			})
			time.Sleep(400 * time.Millisecond)
			if err := a.cli.SendInput(sid, tm.ID, client.InputRequest{Data: fullCmd, Submit: true}); err != nil {
				a.update(func() { a.notifyErr(tr("下发安装命令失败"), err) })
			}
		}()
		return
	}

	// 当前还没有任何工作区时，自动新建一个本地 Shell 工作区承载安装流程。
	go func() {
		ws, err := a.cli.CreateWorkspace(client.CreateWorkspaceRequest{
			Name:  tabTitle,
			Agent: "shell",
			Kind:  "local",
			Dir:   a.repoDir,
		})
		if err != nil {
			a.update(func() { a.notifyErr(tr("创建安装终端失败"), err) })
			return
		}
		a.update(func() {
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(tr("已在新工作区中开始安装 ") + label)
		})
		time.Sleep(400 * time.Millisecond)
		if err := a.cli.SendInput(ws.ID, "agent", client.InputRequest{Data: fullCmd, Submit: true}); err != nil {
			a.update(func() { a.notifyErr(tr("下发安装命令失败"), err) })
		}
	}()
}

func slicesContains(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func (a *app) agentSettingsTab(c *ui.Context, t *ui.Theme) {
	pal := a.dialogPalette()
	if !a.agentScanned && !a.agentScanning {
		a.scanAgentsAsync()
	}

	var installed, uninstalled []engine.AgentScanResult
	for _, item := range a.agentScan {
		if item.Installed {
			installed = append(installed, item)
		} else {
			uninstalled = append(uninstalled, item)
		}
	}

	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, tr("自动扫描本机已安装的 CLI Coding Agent；未安装的 CLI 支持在终端中一键安装。")).
			FontSize(12).TextColor(t.TextMuted).Grow(1)
		scanLbl := tr("重新扫描")
		if a.agentScanning {
			scanLbl = tr("扫描中…")
		}
		ui.Button(c.Key("agent-rescan"), scanLbl).Height(26).Radius(radiusSm).FontSize(11).
			Disabled(a.agentScanning).OnClick(a.scanAgentsAsync)
	})

	ui.Scroll(c.Key("agent-settings-scroll")).MaxHeight(390).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(8).Children(func() {
			if a.agentScanning && len(a.agentScan) == 0 {
				ui.Row(c).FillWidth().Padding(24).Center().Gap(8).Children(func() {
					ui.Spinner(c)
					ui.Text(c, tr("正在扫描本机 CLI Agent…")).FontSize(12).TextColor(t.TextMuted)
				})
				return
			}

			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Textf(c, tr("已安装 · %d"), len(installed)).FontSize(11).FontWeight(uiWeightSemibold).
					TextColor(t.TextMuted)
			})

			if len(installed) == 0 {
				ui.Row(c).FillWidth().Padding(12).Radius(radiusMd).
					Background(ui.Hex(pal.TerminalBg)).Border(1, t.Border).Children(func() {
					ui.Text(c, tr("暂未检测到主流 CLI Agent，可从下方列表一键安装 Claude Code / Codex / Gemini CLI 等工具")).
						FontSize(12).TextColor(t.TextMuted)
				})
			} else {
				for _, item := range installed {
					a.renderInstalledAgentRow(c, t, item)
				}
			}

			ui.Row(c).FillWidth().Padding(4, 2, 0, 2).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Textf(c, tr("未安装 · %d"), len(uninstalled)).FontSize(11).FontWeight(uiWeightSemibold).
					TextColor(t.TextMuted)
				ui.Spacer(c)
				toggleTxt := tr("展开 ▾")
				if a.agentsShowUninstalled {
					toggleTxt = tr("收起 ▴")
				}
				ui.Button(c.Key("agent-toggle-uninstalled"), toggleTxt).Height(22).Radius(radiusXs).FontSize(11).
					OnClick(func() { a.agentsShowUninstalled = !a.agentsShowUninstalled })
			})

			if a.agentsShowUninstalled {
				for _, item := range uninstalled {
					a.renderUninstalledAgentRow(c, t, item)
				}
			}
		})
	})
}

func (a *app) renderInstalledAgentRow(c *ui.Context, t *ui.Theme, item engine.AgentScanResult) {
	pal := a.dialogPalette()
	enabled := a.isAgentEnabled(item.Name)
	accent := agentSettingsAccentFor(pal, item.Name)
	rowBg := ui.Hex(pal.TerminalBg)
	if !enabled {
		rowBg = ui.Hex(pal.Bg)
	}

	ui.Row(c.Key("as-inst-"+item.Name)).FillWidth().Padding(10, 12, 10, 12).Gap(10).AlignItems(ui.Center).
		Background(rowBg).Border(1, t.Border).Radius(radiusMd).Children(func() {
		ui.Box(c).Size(28, 28).Radius(radiusSm).Center().
			Background(accent.Alpha(0.16)).Border(1, accent.Alpha(0.35)).Children(func() {
			ui.Text(c, agentMonogram(item.Name, item.DisplayName)).FontSize(11).
				FontWeight(uiWeightSemibold).Font(uiMonoFontFamily).TextColor(accent)
		})

		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, item.DisplayName).FontSize(13).FontWeight(uiWeightSemibold).SingleLine()
				ver := strings.TrimSpace(item.Version)
				if ver == "" {
					ver = item.Bin
				}
				ui.Text(c, ver).FontSize(11).Font(uiMonoFontFamily).TextColor(t.TextMuted).SingleLine()
				if item.SupportsHooks {
					ui.Text(c, "Hooks").FontSize(10).FontWeight(uiWeightMedium).TextColor(ui.Hex(pal.Accent)).
						Padding(1, 5, 1, 5).Radius(radiusXs).Background(ui.Hex(pal.Accent).Alpha(0.12))
				}
			})
			statusCol := ui.Hex(pal.Success)
			statusTxt := tr("● 已接入 · 新开工作区可用")
			if !enabled {
				statusCol = t.TextMuted
				statusTxt = tr("○ 已安装 · 已从新建列表隐藏")
			}
			sub := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center)
			if item.BinPath != "" {
				sub = sub.Tooltip(item.BinPath)
			}
			sub.Children(func() {
				ui.Text(c, statusTxt).FontSize(11).TextColor(statusCol).SingleLine()
			})
		})

		if enabled {
			agName := item.Name
			ui.Button(c.Key("as-new-"+item.Name), tr("新建")).Height(24).Radius(radiusSm).FontSize(11).
				Tooltip(tr("使用 ") + item.DisplayName + tr(" 新建工作区")).
				OnClick(func() {
					a.fontOpen = false
					a.openCreateWithAgent(agName)
				})
		}
		tog := enabled
		ui.Toggle(c.Key("as-tog-"+item.Name), &tog, "").Label(tr("接入 ") + item.DisplayName)
		if tog != enabled {
			a.setAgentEnabled(item.Name, tog)
		}
	})
}

func (a *app) renderUninstalledAgentRow(c *ui.Context, t *ui.Theme, item engine.AgentScanResult) {
	pal := a.dialogPalette()
	ui.Row(c.Key("as-miss-"+item.Name)).FillWidth().Padding(9, 12, 9, 12).Gap(10).AlignItems(ui.Center).
		Background(ui.Hex(pal.Bg).Alpha(0.7)).Border(1, t.Border).Radius(radiusMd).Children(func() {
		ui.Box(c).Size(28, 28).Radius(radiusSm).Center().
			Background(ui.Hex(pal.SurfaceHov)).Border(1, t.Border).Children(func() {
			ui.Text(c, agentMonogram(item.Name, item.DisplayName)).FontSize(11).
				FontWeight(uiWeightMedium).Font(uiMonoFontFamily).TextColor(t.TextMuted)
		})

		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, item.DisplayName).FontSize(13).FontWeight(uiWeightMedium).TextColor(t.Text).SingleLine()
				ui.Text(c, tr("未找到 CLI")).FontSize(11).TextColor(t.TextMuted).SingleLine()
			})
			ui.Text(c, item.InstallCmd).FontSize(10).Font(uiMonoFontFamily).
				TextColor(t.TextMuted).SingleLine().Tooltip(item.InstallCmd)
		})

		cmdStr := item.InstallCmd
		if ui.Button(c.Key("as-copy-"+item.Name), tr("复制")).Height(24).Radius(radiusSm).FontSize(11).
			Tooltip(tr("复制安装命令")).Clicked() {
			c.WriteClipboardThen(cmdStr, func(err error) {
				if err != nil {
					a.notifyErr(tr("复制命令失败"), err)
				} else {
					a.notify(tr("已复制安装命令: ") + cmdStr)
				}
			})
		}

		ent := item.AgentCatalogEntry
		ui.Button(c.Key("as-install-"+item.Name), tr("一键安装")).Height(24).Radius(radiusSm).FontSize(11).
			Label(tr("一键安装 ") + item.DisplayName).
			Tooltip(item.InstallCmd).
			OnClick(func() { a.installAgentAction(ent) })
	})
}
