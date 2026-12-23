package main

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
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
	if a.agentScanning || a.agentCheckingUpdates {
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
			a.agentUpdates = nil
			a.agentScanned = true
			a.agentScanning = false
			if len(daemonAgents) > 0 {
				a.agents = filterVisibleAgents(daemonAgents)
			}
		})
	}()
}

func (a *app) checkAgentUpdatesAsync() {
	if a.agentScanning || a.agentCheckingUpdates || !a.agentScanned {
		return
	}
	a.agentCheckingUpdates = true
	a.agentUpdates = nil
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	scans := a.agentScan
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		updates := engine.CheckAgentUpdates(ctx, scans)
		a.update(func() {
			a.agentCheckingUpdates = false
			a.agentUpdates = updates
			var checked, unavailable int
			for _, result := range updates {
				if result.Err != nil {
					unavailable++
				} else if result.Latest != "" {
					checked++
				}
			}
			switch {
			case checked == 0 && unavailable == 0:
				a.notify(tr("没有可检查更新的 CLI 版本"))
			case unavailable > 0:
				a.notify(trf("已检查 %d 个 CLI，%d 个暂时无法检查", checked, unavailable))
			default:
				a.notify(trf("已检查 %d 个 CLI 的更新", checked))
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

func agentSettingsAccentFor(pal themePalette, name string) style.Color {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "claude":
		return style.Hex(pal.AgentClaude)
	case "codex":
		return style.Hex(pal.AgentCodex)
	case "opencode", "kimi", "qwen":
		return style.Hex(pal.AgentOpenCode)
	case "gemini", "copilot", "agy":
		return style.Hex(pal.Port)
	case "grok", "amp", "hermes":
		return style.Hex(pal.Warn)
	case "aider", "goose", "cline":
		return style.Hex(pal.Success)
	default:
		return style.Hex(pal.AgentDefault)
	}
}

func (a *app) installAgentAction(entry engine.AgentCatalogEntry) {
	a.runAgentPackageAction(entry, entry.InstallCmd, false)
}

func (a *app) runAgentPackageAction(entry engine.AgentCatalogEntry, command string, upgrade bool) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return
	}
	label := entry.DisplayName
	if label == "" {
		label = entry.Name
	}
	a.fontOpen = false
	commandHint := tr("安装命令（请在终端执行）：")
	fullCmd := trf("%s && printf '\\n\\033[32m✓ %s 安装完成，打开「设置 → Agent 接入」点击重新扫描即可接入\\033[0m\\n'", cmd, label)
	tabTitle := tr("安装 ") + label
	opened := tr("已在新终端标签中开始安装 ")
	created := tr("已在新工作区中开始安装 ")
	openFailed := tr("打开安装终端失败")
	createFailed := tr("创建安装终端失败")
	sendFailed := tr("下发安装命令失败")
	if upgrade {
		commandHint = tr("升级命令（请在终端执行）：")
		fullCmd = trf("%s && printf '\\n\\033[32m✓ %s 升级完成，请重新扫描以查看版本\\033[0m\\n'", cmd, label)
		tabTitle = tr("升级 ") + label
		opened = tr("已在新终端标签中开始升级 ")
		created = tr("已在新工作区中开始升级 ")
		openFailed = tr("打开升级终端失败")
		createFailed = tr("创建升级终端失败")
		sendFailed = tr("下发升级命令失败")
	}

	if a.skipDial || !a.connOK || a.cli == nil {
		a.notify(commandHint + cmd)
		return
	}

	if s := a.agentInstallWorkspace(); s != nil {
		sid := s.ID
		cwd := a.paneLiveDir(s, "")
		go func() {
			tm, err := a.cli.AddTerminalInDir(sid, "shell", tabTitle, cwd)
			if err != nil {
				a.update(func() { a.notifyErr(openFailed, err) })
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
				a.notify(opened + label)
			})
			time.Sleep(400 * time.Millisecond)
			if err := a.cli.SendInput(sid, tm.ID, client.InputRequest{Data: fullCmd, Submit: true}); err != nil {
				a.update(func() { a.notifyErr(sendFailed, err) })
			}
		}()
		return
	}

	// 没有可用的本地工作区（还没有工作区，或选中的是 SSH）时，自动新建一个本地 Shell 工作区承载安装流程。
	go func() {
		ws, err := a.cli.CreateWorkspace(client.CreateWorkspaceRequest{
			Name:  tabTitle,
			Agent: "shell",
			Kind:  "local",
			Dir:   a.repoDir,
		})
		if err != nil {
			a.update(func() { a.notifyErr(createFailed, err) })
			return
		}
		a.update(func() {
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(created + label)
		})
		time.Sleep(400 * time.Millisecond)
		if err := a.cli.SendInput(ws.ID, "agent", client.InputRequest{Data: fullCmd, Submit: true}); err != nil {
			a.update(func() { a.notifyErr(sendFailed, err) })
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

func (a *app) agentSettingsTab(_ *ui.Theme) {
	muted := style.TextColor(style.Palette.TextMuted)
	scanning := func() bool { a.observe(); return a.agentScanning }
	checking := func() bool { a.observe(); return a.agentCheckingUpdates }
	emptyScan := func() bool { return scanning() && len(a.agentScan) == 0 }
	rows := func(installed bool) func() []engine.AgentScanResult {
		return func() []engine.AgentScanResult {
			a.observe()
			var items []engine.AgentScanResult
			for _, item := range a.agentScan {
				if item.Installed == installed {
					items = append(items, item)
				}
			}
			return items
		}
	}
	installed, uninstalled := rows(true), rows(false)
	key := func(item engine.AgentScanResult) string { return item.Name }

	a.keepAwakeSetting()
	ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(a.localeText("自动扫描本机已安装的 CLI Coding Agent；未安装的 CLI 支持在终端中一键安装。")).
			Style(style.FontSize(12), muted, style.Grow(1))
		ui.Button(func() string {
			if scanning() {
				return tr("扫描中…")
			}
			return tr("重新扫描")
		}).Key("agent-rescan").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
			Disabled(func() bool { return scanning() || checking() }).OnClick(onUI(a, a.scanAgentsAsync))
		ui.Button(func() string {
			if checking() {
				return tr("正在检查更新…")
			}
			return tr("检查更新")
		}).Key("agent-check-updates").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
			Disabled(func() bool { return scanning() || checking() || !a.agentScanned || len(installed()) == 0 }).
			OnClick(onUI(a, a.checkAgentUpdatesAsync))
	})
	ui.ScrollView().Key("agent-settings-scroll").Style(style.MaxHeight(340), style.Width(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Show(emptyScan, func() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(24), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
					ui.Spinner()
					ui.Text(a.localeText("正在扫描本机 CLI Agent…")).Style(style.FontSize(12), muted)
				})
			}, func() {
				headingStyle := style.Of(style.FontSize(11), style.FontWeight(style.Weight(uiWeightSemibold)), muted)
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(func() string { return trf("已安装 · %d", len(installed())) }).Style(headingStyle)
				})
				ui.Show(func() bool { return len(installed()) == 0 }, func() {
					ui.Row().Style(style.Width(style.Fill), style.Padding(12), style.Radius(radiusMd),
						style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().TerminalBg) }),
						style.BorderWidth(1), style.BorderColor(style.Palette.Border)).Children(func() {
						ui.Text(a.localeText("暂未检测到主流 CLI Agent，可从下方列表一键安装 Claude Code / Codex / Gemini CLI 等工具")).Style(style.FontSize(12), muted)
					})
				})
				ui.For(installed, key, a.renderInstalledAgentRow)

				showUninstalled := binding(a, &a.agentsShowUninstalled)
				ui.Row().Style(style.Width(style.Fill), style.Padding(4, 2, 0, 2), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(func() string { return trf("未安装 · %d", len(uninstalled())) }).Style(headingStyle)
					ui.Spacer()
					ui.Button(func() string {
						a.observe()
						if showUninstalled.Get() {
							return tr("收起 ▴")
						}
						return tr("展开 ▾")
					}).Key("agent-toggle-uninstalled").Style(style.Height(22), style.Radius(radiusXs), style.FontSize(11)).
						OnClick(onUI(a, func() { a.agentsShowUninstalled = !a.agentsShowUninstalled }))
				})
				ui.Show(showUninstalled, func() { ui.For(uninstalled, key, a.renderUninstalledAgentRow) })
			})
		})
	})
}

func (a *app) renderInstalledAgentRow(item engine.AgentScanResult) {
	enabled := settingsSignal(func() bool { a.observe(); return a.isAgentEnabled(item.Name) })
	update := func() engine.AgentUpdate { a.observe(); return a.agentUpdates[item.Name] }
	rowBg := func() style.Color {
		a.observe()
		pal := a.dialogPalette()
		if !enabled.Get() {
			return style.Hex(pal.Bg)
		}
		return style.Hex(pal.TerminalBg)
	}
	accent := func() style.Color { a.observe(); return agentSettingsAccentFor(a.dialogPalette(), item.Name) }
	ui.Row().Key("as-inst-"+item.Name).Style(style.Width(style.Fill), style.Padding(10, 12, 10, 12), style.Gap(10),
		style.Align(style.Center), style.Background(rowBg), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Radius(radiusMd)).Children(func() {
		ui.Box().Style(style.Width(28), style.Height(28), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center),
			style.Background(func() style.Color { return accent().Alpha(0.16) }), style.BorderWidth(1),
			style.BorderColor(func() style.Color { return accent().Alpha(0.35) })).Children(func() {
			ui.Text(agentMonogram(item.Name, item.DisplayName)).Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightSemibold)),
				style.Font(uiMonoFontFamily), style.TextColor(accent))
		})
		ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Text(item.DisplayName).Style(style.FontSize(13), style.FontWeight(style.Weight(uiWeightSemibold)), style.SingleLine(true))
				ui.Text(func() string {
					a.observe()
					for _, current := range a.agentScan {
						if current.Name == item.Name && current.Version != "" {
							return current.Version
						}
					}
					return item.Bin
				}).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				if item.SupportsHooks {
					ui.Text("Hooks").Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(style.Palette.Accent),
						style.Padding(1, 5, 1, 5), style.Radius(radiusXs), style.Background(style.Palette.Accent.Alpha(0.12)))
				}
			})
			sub := ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center))
			if item.BinPath != "" {
				sub.Tooltip(item.BinPath)
			}
			sub.Children(func() {
				ui.Text(func() string {
					a.observe()
					if result := update(); result.Available {
						return trf("可更新至 %s", result.Latest)
					} else if result.Err != nil {
						return tr("暂时无法检查更新")
					}
					if !enabled.Get() {
						return tr("○ 已安装 · 已从新建列表隐藏")
					}
					return tr("● 已接入 · 新开工作区可用")
				}).Style(style.FontSize(11), style.SingleLine(true), style.TextColor(func() style.Color {
					a.observe()
					if !enabled.Get() {
						return style.Palette.TextMuted
					}
					return style.Hex(a.dialogPalette().Success)
				}))
			})
		})
		ui.Show(func() bool { return update().Available && (update().Command != "" || item.DocsURL != "") }, func() {
			ui.Button(func() string {
				if update().Command == "" {
					return tr("升级说明")
				}
				return tr("升级")
			}).Key("as-upgrade-"+item.Name).Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
				Tooltip(func() string {
					if cmd := update().Command; cmd != "" {
						return cmd
					}
					return item.DocsURL
				}).OnClick(onUI(a, func() {
				if cmd := update().Command; cmd != "" {
					a.runAgentPackageAction(item.AgentCatalogEntry, cmd, true)
				} else if err := a.openExternalURL(item.DocsURL); err != nil {
					a.notifyErr(tr("打开升级说明失败"), err)
				}
			}))
		})
		ui.Show(enabled, func() {
			ui.Button(a.localeText("新建")).Key("as-new-"+item.Name).Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
				Tooltip(func() string { a.observe(); return tr("使用 ") + item.DisplayName + tr(" 新建工作区") }).
				OnClick(onUI(a, func() {
					a.fontOpen = false
					a.openCreateWithAgent(item.Name)
				}))
		})
		ui.Toggle(enabled, "").Key("as-tog-" + item.Name).
			Label(func() string { a.observe(); return tr("接入 ") + item.DisplayName }).
			OnChange(onUI(a, func() {
				a.setAgentEnabled(item.Name, enabled.Peek())
				enabled.Set(a.isAgentEnabled(item.Name))
			}))
	})
}

func (a *app) renderUninstalledAgentRow(item engine.AgentScanResult) {
	c := ui.Current()
	muted := style.TextColor(style.Palette.TextMuted)
	ui.Row().Key("as-miss-"+item.Name).Style(style.Width(style.Fill), style.Padding(9, 12, 9, 12), style.Gap(10), style.Align(style.Center),
		style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().Bg).Alpha(0.7) }),
		style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Radius(radiusMd)).Children(func() {
		ui.Box().Style(style.Width(28), style.Height(28), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center),
			style.Background(style.Palette.SurfaceHover), style.BorderWidth(1), style.BorderColor(style.Palette.Border)).Children(func() {
			ui.Text(agentMonogram(item.Name, item.DisplayName)).Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium)),
				style.Font(uiMonoFontFamily), muted)
		})
		ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Text(item.DisplayName).Style(style.FontSize(13), style.FontWeight(style.Weight(uiWeightMedium)), style.SingleLine(true))
				ui.Text(a.localeText("未找到 CLI")).Style(style.FontSize(11), muted, style.SingleLine(true))
			})
			ui.Text(item.InstallCmd).Style(style.FontSize(10), style.Font(uiMonoFontFamily), muted, style.SingleLine(true)).Tooltip(item.InstallCmd)
		})
		ui.Button(a.localeText("复制")).Key("as-copy-"+item.Name).Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
			Tooltip(a.localeText("复制安装命令")).OnClick(func() {
			c.WriteClipboardThen(item.InstallCmd, func(err error) {
				defer a.publish()
				if err != nil {
					a.notifyErr(tr("复制命令失败"), err)
				} else {
					a.notify(tr("已复制安装命令: ") + item.InstallCmd)
				}
			})
		})
		ui.Button(a.localeText("一键安装")).Key("as-install-"+item.Name).Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
			Label(func() string { a.observe(); return tr("一键安装 ") + item.DisplayName }).Tooltip(item.InstallCmd).
			OnClick(onUI(a, func() { a.installAgentAction(item.AgentCatalogEntry) }))
	})
}
