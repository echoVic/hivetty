package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

type paletteItem struct {
	id       string
	kind     string // "workspace" | "command"
	title    string
	subtitle string
	shortcut string
	run      func()
}

type notifyRecord struct {
	ID        string
	WID       string
	TID       string
	Workspace string
	Title     string
	Body      string
	At        time.Time
	Read      bool
}

func (a *app) openCommandPalette() {
	a.notifyOpen = false
	a.paletteQuery = ""
	a.paletteIdx = 0
	a.paletteScroll.Y = 0
	a.paletteNeedScroll = true
	a.paletteOpen = true
}

func (a *app) paletteItems(query string) []paletteItem {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []paletteItem

	for i := range a.workspaces {
		s := &a.workspaces[i]
		title := strings.TrimSpace(s.Name)
		if title == "" {
			title = s.Branch
		}
		if title == "" {
			title = s.ID
		}
		dir := liveWorkspaceDir(s)
		subParts := make([]string, 0, 3)
		if dir != "" {
			subParts = append(subParts, a.shortHomePath(dir))
		}
		if s.Branch != "" {
			subParts = append(subParts, s.Branch)
		}
		if s.StatusText != "" {
			subParts = append(subParts, s.StatusText)
		}
		sub := strings.Join(subParts, " · ")

		haystack := strings.ToLower(strings.Join([]string{
			s.Name, s.Branch, s.Cwd, s.Dir, s.Agent, s.StatusText,
		}, " "))
		if q != "" && !strings.Contains(haystack, q) {
			continue
		}

		shortcut := ""
		if i < 9 {
			shortcut = fmt.Sprintf("⌘%d", i+1)
		}
		wid := s.ID
		out = append(out, paletteItem{
			id:       "ws-" + wid,
			kind:     "workspace",
			title:    title,
			subtitle: sub,
			shortcut: shortcut,
			run:      func() { a.selectWorkspace(wid) },
		})
	}

	cmds := []paletteItem{
		{
			id: "cmd-new-ws", kind: "command",
			title: tr("新建本地终端工作区"), subtitle: tr("在当前目录秒开 Shell 工作区"), shortcut: "⌘N",
			run: a.quickNewWorkspace,
		},
		{
			id: "cmd-new-wt", kind: "command",
			title: tr("新建 Worktree / Agent 工作区…"), subtitle: tr("创建独立分支与 Worktree 工作区"), shortcut: "⇧⌘N",
			run: a.openCreate,
		},
		{
			id: "cmd-split-h", kind: "command",
			title: tr("左右分屏"), subtitle: tr("在当前窗格右侧拆分新终端"), shortcut: "⌘D",
			run: func() { a.splitFocusedPane(splitHorizontal) },
		},
		{
			id: "cmd-split-v", kind: "command",
			title: tr("上下分屏"), subtitle: tr("在当前窗格下方拆分新终端"), shortcut: "⇧⌘D",
			run: func() { a.splitFocusedPane(splitVertical) },
		},
		{
			id: "cmd-zoom", kind: "command",
			title: tr("放大/还原当前窗格"), subtitle: tr("切换单窗格全屏缩放"), shortcut: "⇧⌘↩",
			run: a.togglePaneZoom,
		},
		{
			id: "cmd-diff", kind: "command",
			title: tr("打开/关闭 Diff 评审标签页"), subtitle: tr("自动分屏打开或切换工作区 Diff 评审 Tab"), shortcut: "⇧⌘G",
			run: a.toggleDiffTab,
		},
		{
			id: "cmd-web-preview", kind: "command",
			title: tr("新建 Web 预览标签页"), subtitle: tr("自动分屏新建内嵌 WebView 预览本地端口或网页"), shortcut: "",
			run: func() { a.openNewWebTab(a.defaultWebPreviewURL()) },
		},
		{
			id: "cmd-diff-tree", kind: "command",
			title: tr("切换 Diff 树形目录 / 平铺列表"), subtitle: tr("在 Diff 抽屉中切换 Outline 文件夹树或平铺文件列表"), shortcut: "",
			run: func() {
				a.diffTreeView = !a.diffTreeView
				a.saveLayoutIfChanged()
			},
		},
		{
			id: "cmd-preview-file", kind: "command",
			title: tr("打开并预览文件…"), subtitle: tr("使用内嵌 Markdown 渲染或代码语法高亮快览本地文件"), shortcut: "",
			run: a.openFileDialogForPreview,
		},
		{
			id: "cmd-font-settings", kind: "command",
			title: tr("字体与排版设置…"), subtitle: tr("调整终端与 Diff 字体 (Font)、字号、行高、连字与平滑"), shortcut: "⌘,",
			run: a.openFontModal,
		},
		{
			id: "cmd-agent-settings", kind: "command",
			title: tr("Agent 接入设置…"), subtitle: tr("自动扫描本机已安装的 Claude Code / Codex / Gemini 等主流 Agent，支持一键安装"), shortcut: "",
			run: a.openAgentSettingsModal,
		},
		{
			id: "cmd-rename", kind: "command",
			title: tr("重命名当前工作区…"), subtitle: tr("固定工作区显示名称"), shortcut: "⇧⌘R",
			run: a.openRenameCurrent,
		},
		{
			id: "cmd-unread", kind: "command",
			title: tr("Attention Cycle：跳到待处理 / 未读工作区"), subtitle: tr("按 blocked > error > 未读 > done 循环切换需要关注的工作区"), shortcut: "⇧⌘U",
			run: a.jumpToLatestUnread,
		},
		{
			id: "cmd-sidebar", kind: "command",
			title: tr("切换工作区栏"), subtitle: tr("展开或收起左侧工作区列表"), shortcut: "⌘B",
			run: func() {
				a.sidebarOpen = !a.sidebarOpen
				a.saveLayoutIfChanged()
			},
		},
		{
			id: "cmd-sidebar-group", kind: "command",
			title: tr("切换侧栏多仓库分组 / 平铺列表"), subtitle: tr("按所属 Git 仓库折叠分组显示或平铺排序"), shortcut: "",
			run: a.toggleSidebarGrouped,
		},
		{
			id: "cmd-theme-cycle", kind: "command",
			title: tr("切换外观主题（深色 / 浅色 / 跟随系统）"), subtitle: trf("当前外观：%s", themeModeLabel(a.themeMode)), shortcut: "",
			run: a.cycleThemeMode,
		},
		{
			id: "cmd-session-restore", kind: "command",
			title: tr("恢复上次工作区会话（含分屏与 --resume）"), subtitle: tr("从会话快照重建目录、分支、分屏结构并续接 Agent 对话"), shortcut: "",
			run: a.restoreSavedSessionAction,
		},
		{
			id: "cmd-session-save", kind: "command",
			title: tr("保存当前工作区会话快照"), subtitle: tr("立即落盘工作区目录、分屏树与捕获到的 SessionID"), shortcut: "",
			run: a.saveSessionSnapshotAction,
		},
		{
			id: "cmd-hook-install", kind: "command",
			title: tr("安装 / 更新 Claude Code Hook"), subtitle: tr("无损写入 ~/.claude/settings.json 启用精准状态感知"), shortcut: "",
			run: a.installClaudeHooksAction,
		},
		{
			id: "cmd-hook-status", kind: "command",
			title: tr("检查 Agent Hook 状态"), subtitle: tr("查看 Claude Code 与 Codex Hook 安装状态"), shortcut: "",
			run: a.checkAgentHooksAction,
		},
		{
			id: "cmd-install-cli", kind: "command",
			title: tr("安装 CLI 命令到 PATH (hivetty)"), subtitle: tr("创建符号链接，在终端里直接使用 hivetty / hivetty hook"), shortcut: "",
			run: a.installCLICommandAction,
		},
		{
			id: "cmd-check-updates", kind: "command",
			title: tr("检查更新…"), subtitle: trf("当前版本 v%s · 检查并安装 Hivetty 新版本", applicationVersion()), shortcut: "",
			run: a.checkForUpdates,
		},
	}

	for _, cmd := range cmds {
		haystack := strings.ToLower(cmd.title + " " + cmd.subtitle + " " + cmd.shortcut)
		if q == "" || strings.Contains(haystack, q) {
			out = append(out, cmd)
		}
	}

	return out
}

func (a *app) commandPaletteModal(c *ui.Context, t *ui.Theme) {
	if !a.paletteOpen {
		return
	}
	pal := a.dialogPalette()
	items := a.paletteItems(a.paletteQuery)
	if a.paletteIdx < 0 {
		a.paletteIdx = 0
	}
	if len(items) == 0 {
		a.paletteIdx = 0
	} else if a.paletteIdx >= len(items) {
		a.paletteIdx = len(items) - 1
	}

	ui.DialogBase(c, &a.paletteOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.44))
		panel.Width(520).
			Material(glass.Glass{Style: glass.Regular, Tint: ui.Hex(pal.Surface).Alpha(0.84)}).
			Border(1, ui.Hex(pal.BorderStrong)).Radius(12).Padding(14).Gap(10).
			Shadow(0, 18, 44, 0, ui.RGBA(0, 0, 0, 0.38))

		c.OnWindowShortcut(0, ui.KeyDown, func() {
			if len(items) > 0 {
				a.paletteIdx = (a.paletteIdx + 1) % len(items)
				a.paletteNeedScroll = true
			}
		})
		c.OnWindowShortcut(0, ui.KeyUp, func() {
			if len(items) > 0 {
				a.paletteIdx = (a.paletteIdx - 1 + len(items)) % len(items)
				a.paletteNeedScroll = true
			}
		})

		in := ui.SearchField(c.Key("pal-query"), &a.paletteQuery).
			Label(tr("搜索工作区或命令")).
			Placeholder(tr("搜索工作区、目录、分支或命令…")).AutoFocus().FillWidth()
		if in.Changed() {
			a.paletteIdx = 0
			a.paletteScroll.Y = 0
			a.paletteNeedScroll = true
		}
		if in.Submitted() && len(items) > 0 {
			item := items[a.paletteIdx]
			a.paletteOpen = false
			if item.run != nil {
				item.run()
			}
			return
		}

		if len(items) == 0 {
			ui.Row(c).FillWidth().Padding(14, 8, 14, 8).Center().Children(func() {
				ui.Text(c, tr("无匹配的工作区或命令")).FontSize(12).TextColor(t.TextMuted)
			})
			return
		}

		ui.Scroll(c.Key("pal-list")).MaxHeight(320).FillWidth().TrackScroll(&a.paletteScroll).Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				for i, it := range items {
					idx := i
					item := it
					selected := idx == a.paletteIdx
					rowBg := ui.Transparent
					if selected {
						rowBg = ui.Hex(pal.SurfaceSel)
					} else {
						rowBg = ui.Hex(pal.Bg).Alpha(0.35)
					}
					row := ui.Row(c.Key("pal-row-"+item.id)).FillWidth().Radius(radiusMd).Padding(8, 10, 8, 10).
						Gap(8).AlignItems(ui.Center).Background(rowBg)
					if selected {
						row = row.BorderWidth(0, 0, 0, 2).BorderColor(ui.Hex(pal.Accent))
					}
					if selected && a.paletteNeedScroll {
						row.ScrollIntoView()
						a.paletteNeedScroll = false
					}
					row.Children(func() {
						badge := "WS"
						badgeCol := ui.Hex(pal.Accent)
						if item.kind == "command" {
							badge = "CMD"
							badgeCol = t.TextMuted
						}
						if selected {
							badgeCol = ui.Hex(pal.SelSub)
						}
						ui.Text(c, badge).FontSize(10).FontWeight(uiWeightMedium).Font(uiMonoFontFamily).TextColor(badgeCol)

						ui.Column(c).Grow(1).Gap(2).Children(func() {
							titleCol := ui.Hex(pal.Text)
							subCol := t.TextMuted
							if selected {
								titleCol = ui.Hex(pal.SelTitle)
								subCol = ui.Hex(pal.SelSub)
							}
							ui.Text(c, item.title).FontSize(13).FontWeight(uiWeightSemibold).TextColor(titleCol).SingleLine()
							if item.subtitle != "" {
								ui.Text(c, item.subtitle).FontSize(11).TextColor(subCol).SingleLine()
							}
						})

						if item.shortcut != "" {
							scCol := t.TextMuted
							if selected {
								scCol = ui.Hex(pal.SelSub)
							}
							ui.Text(c, item.shortcut).FontSize(11).Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(scCol)
						}
					})
					if row.Clicked() {
						a.paletteOpen = false
						if item.run != nil {
							item.run()
						}
					}
				}
			})
		})
	})
}

const maxNotifyHistory = 30

func (a *app) recordNotification(wid, tid, title, body string, at time.Time) {
	a.recordNotificationWithRead(wid, tid, title, body, at, false)
}

func (a *app) recordNotificationWithRead(wid, tid, title, body string, at time.Time, read bool) {
	title = trDaemon(strings.TrimSpace(title))
	body = trDaemon(strings.TrimSpace(body))
	if title == "" && body == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	wsName := wid
	if s := a.findWorkspace(wid); s != nil && strings.TrimSpace(s.Name) != "" {
		wsName = s.Name
	}
	dedupKey := fmt.Sprintf("%s|%s|%s|%d", wid, title, body, at.Unix())
	for i := range a.notifyHistory {
		if a.notifyHistory[i].ID == dedupKey {
			if !read {
				a.notifyHistory[i].Read = false
			}
			if tid != "" && a.notifyHistory[i].TID == "" {
				a.notifyHistory[i].TID = tid
			}
			return
		}
	}
	rec := notifyRecord{
		ID:        dedupKey,
		WID:       wid,
		TID:       tid,
		Workspace: wsName,
		Title:     title,
		Body:      body,
		At:        at,
		Read:      read,
	}
	a.notifyHistory = append([]notifyRecord{rec}, a.notifyHistory...)
	if len(a.notifyHistory) > maxNotifyHistory {
		a.notifyHistory = a.notifyHistory[:maxNotifyHistory]
	}
}

func (a *app) syncWorkspaceNotifications(wsList []client.Workspace) {
	for i := range wsList {
		s := &wsList[i]
		if s.LastNotify == nil {
			continue
		}
		a.recordNotificationWithRead(
			s.ID,
			"",
			s.LastNotify.Title,
			s.LastNotify.Body,
			s.LastNotify.At,
			s.UnreadCount == 0,
		)
	}
}

func (a *app) markAllNotificationsRead() {
	for i := range a.notifyHistory {
		a.notifyHistory[i].Read = true
	}
	var wids []string
	for i := range a.workspaces {
		if a.workspaces[i].UnreadCount > 0 {
			a.workspaces[i].UnreadCount = 0
			wids = append(wids, a.workspaces[i].ID)
		}
	}
	if !a.skipDial && a.cli != nil {
		for _, wid := range wids {
			id := wid
			go func() {
				if updated, err := a.cli.MarkWorkspaceRead(id); err == nil {
					a.update(func() { a.upsertWorkspace(updated) })
				}
			}()
		}
	}
}

func (a *app) notifyPopoverContent(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	ui.Column(c).Width(320).Radius(radiusLg).
		Material(glass.Glass{Style: glass.Regular, Tint: ui.Hex(pal.Surface).Alpha(0.84)}).
		Padding(10).Gap(8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, tr("通知")).FontSize(13).FontWeight(uiWeightSemibold)
			ui.Spacer(c)
			ui.Button(c.Key("np-read-all"), tr("全部已读")).Height(22).Radius(radiusSm).FontSize(11).
				Background(ui.Transparent).TextColor(t.TextMuted).
				Disabled(len(a.notifyHistory) == 0).
				OnClick(a.markAllNotificationsRead)
		})

		if len(a.notifyHistory) == 0 {
			ui.Column(c).FillWidth().Padding(18, 8, 18, 8).Center().Children(func() {
				ui.Text(c, tr("暂无通知")).FontSize(12).TextColor(t.TextMuted)
			})
			return
		}

		ui.Scroll(c.Key("np-scroll")).MaxHeight(300).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				for i := range a.notifyHistory {
					rec := a.notifyHistory[i]
					rowBg := ui.Hex(pal.Bg).Alpha(0.35)
					if !rec.Read {
						rowBg = ui.Hex(pal.NotifyBg)
					}
					row := ui.Row(c.Key("np-item-"+rec.ID)).FillWidth().Radius(radiusMd).Padding(8, 10, 8, 10).
						Gap(8).AlignItems(ui.Start).Background(rowBg)
					row.Children(func() {
						dotCol := t.TextMuted
						if !rec.Read {
							dotCol = ui.Hex(pal.Notify)
						}
						ui.Text(c, "●").FontSize(8).TextColor(dotCol).Padding(3, 0, 0, 0)
						ui.Column(c).Grow(1).Gap(2).Children(func() {
							ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, rec.Workspace).FontSize(12).FontWeight(uiWeightSemibold).TextColor(ui.Hex(pal.Text)).SingleLine().Grow(1)
								ui.Text(c, rec.At.Format("15:04")).FontSize(10).Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(t.TextMuted)
							})
							title, msg := trDaemon(rec.Title), trDaemon(rec.Body)
							if title != "" && msg != "" && rec.Title != rec.Workspace {
								msg = title + ": " + msg
							} else if msg == "" {
								msg = title
							}
							ui.Text(c, msg).FontSize(11).TextColor(t.TextMuted).SingleLine()
						})
					})
					if row.Clicked() {
						recID := rec.ID
						wid := rec.WID
						tid := rec.TID
						for j := range a.notifyHistory {
							if a.notifyHistory[j].ID == recID {
								a.notifyHistory[j].Read = true
							}
						}
						a.selectWorkspace(wid)
						if tid != "" {
							if s := a.findWorkspace(wid); s != nil {
								su := a.workspaceViewState(s)
								if leaf := su.findLeafByTID(tid); leaf != nil {
									leaf.activeTID = tid
									su.focusedPaneID = leaf.id
									su.zoomedPaneID = ""
									a.saveLayoutIfChanged()
								}
							}
						}
						a.notifyOpen = false
					}
				}
			})
		})
	})
}

func (a *app) sendDesktopNotification(wid, title, body string) {
	if a.skipDial || a.win == nil || !mygo.NotificationsSupported() || a.win.IsFocused() {
		return
	}
	title = trDaemon(strings.TrimSpace(title))
	body = trDaemon(strings.TrimSpace(body))
	if title == "" {
		title = "Hivetty"
		if s := a.findWorkspace(wid); s != nil && strings.TrimSpace(s.Name) != "" {
			title = s.Name
		}
	}
	go func() {
		_ = mygo.NewNotification(mygo.NotificationOptions{
			ID:    "hivetty:" + wid,
			Group: "hivetty:" + wid,
			Title: title,
			Body:  body,
		}).Show()
	}()
}

func (a *app) installClaudeHooksAction() {
	go func() {
		changed, err := engine.InstallClaudeHooks("", "")
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("安装 Claude Code Hook 失败"), err)
				return
			}
			if changed {
				a.notify(tr("已安装 / 更新 Claude Code Hook (~/.claude/settings.json)"))
			} else {
				a.notify(tr("Claude Code Hook 已是最新"))
			}
		})
	}()
}

func (a *app) checkAgentHooksAction() {
	go func() {
		cInst, cEvents, cErr := engine.ClaudeHooksStatus("")
		xInst, xOther, xErr := engine.CodexHooksStatus("")
		parts := []string{tr("运行时 Shim: 已内置开箱启用 (claude/codex)")}
		switch {
		case cErr != nil:
			parts = append(parts, tr("全局 Claude: 读取失败"))
		case cInst:
			parts = append(parts, trf("全局 Claude: 已安装(%d 事件)", len(cEvents)))
		default:
			parts = append(parts, tr("全局 Claude: 未写配置"))
		}
		switch {
		case xErr != nil:
			parts = append(parts, tr("全局 Codex: 读取失败"))
		case xInst:
			parts = append(parts, tr("全局 Codex: 已安装"))
		case xOther:
			parts = append(parts, tr("全局 Codex: 已有自定义 notify"))
		default:
			parts = append(parts, tr("全局 Codex: 未写配置"))
		}
		summary := strings.Join(parts, " · ")
		a.update(func() { a.notify(summary) })
	}()
}

func (a *app) installCLICommandAction() {
	go func() {
		msg, err := runInstallCLICommand()
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("安装 CLI 命令失败"), err)
				return
			}
			a.notify(msg)
		})
	}()
}
