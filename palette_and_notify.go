package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/daemontext"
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
	a.ensureSignals()
	a.paletteScroll.ScrollTo(0, 0)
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
		if isSSHWorkspace(s) {
			subParts = append(subParts, sshWorkspaceLabel(s))
		}
		if s.Branch != "" {
			subParts = append(subParts, s.Branch)
		}
		if s.StatusText != "" {
			subParts = append(subParts, s.StatusText)
		}
		sub := strings.Join(subParts, " · ")

		cwd, home := s.Cwd, s.Dir
		if isSSHWorkspace(s) {
			cwd, home = "", "" // 本机家目录不是这个工作区的位置
		}
		haystack := strings.ToLower(strings.Join([]string{
			s.Name, s.Branch, cwd, home, s.Agent, s.StatusText, s.SSHHost, s.RemoteDir,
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
			id: "cmd-new-ssh", kind: "command",
			title: tr("连接 SSH 主机…"), subtitle: tr("登录开发机或虚拟机，新建 SSH 工作区"), shortcut: "",
			run: a.openCreateSSH,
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
			id: "cmd-dev-server", kind: "command",
			title: tr("启动/停止开发服务器"), subtitle: tr("运行这个仓库的启动命令，好了以后打开网页预览"), shortcut: "",
			run: func() {
				if !isSSHWorkspace(a.selWorkspace()) {
					a.toggleDevServer(a.selID)
				}
			},
		},
		{
			id: "cmd-review-loop", kind: "command",
			title: tr("让 Agent 审"), subtitle: tr("让另一个 Agent 审这些改动，意见自动发回给作者"), shortcut: "",
			run: func() { a.openReviewDialog(a.selID) },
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

func (a *app) commandPaletteModal(t *ui.Theme) {
	c := ui.Current()
	open, query := binding(a, &a.paletteOpen), binding(a, &a.paletteQuery)
	index := binding(a, &a.paletteIdx)
	a.trackOverlay(&a.paletteOpen, nil)
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(style.Background(style.RGBA(0, 0, 0, 0.44)))
		panel.Style(style.Width(520), style.BorderWidth(1), style.BorderColor(style.Palette.BorderStrong), style.Radius(12), style.Padding(14), style.Gap(10),
			style.Shadow(style.BoxShadow{Y: 18, Blur: 44, Color: style.RGBA(0, 0, 0, 0.38)}))
		panel.Material(glass.Glass{Style: glass.Regular, Tint: t.Surface.Alpha(0.84)})

		items := ui.NewMemoFunc(func() []paletteItem {
			a.observe()
			return a.paletteItems(query.Get())
		}, func(a, b []paletteItem) bool {
			return slices.EqualFunc(a, b, func(x, y paletteItem) bool {
				return x.id == y.id && x.title == y.title && x.subtitle == y.subtitle && x.shortcut == y.shortcut
			})
		})
		move := func(delta int) func() {
			return onUI(a, func() {
				if n := len(items.Peek()); n > 0 {
					a.paletteIdx = (min(a.paletteIdx, n-1) + delta + n) % n
				}
			})
		}
		ui.Shortcut(0, ui.KeyDown, move(1))
		ui.Shortcut(0, ui.KeyUp, move(-1))
		run := func(item paletteItem) {
			a.paletteOpen = false
			if item.run != nil {
				item.run()
			}
		}
		ui.SearchField(query).Placeholder(a.localeText("搜索工作区、目录、分支或命令…")).
			OnChange(onUI(a, func() { a.paletteIdx = 0; a.paletteScroll.ScrollTo(0, 0) })).
			OnSubmit(onUI(a, func() {
				matches := a.paletteItems(query.Peek())
				if len(matches) > 0 {
					run(matches[min(a.paletteIdx, len(matches)-1)])
				}
			})).Key("pal-query").Label(a.localeText("搜索工作区或命令")).AutoFocus().Style(style.Width(style.Fill))
		ui.Show(func() bool { return len(items.Get()) == 0 }, func() {
			ui.Text(a.localeText("无匹配的工作区或命令")).Style(style.Width(style.Fill), style.TextAlign(style.Center), style.Padding(14, 8), style.FontSize(12), style.TextColor(t.TextMuted))
		})
		ui.ScrollView().Key("pal-list").Hidden(func() bool { return len(items.Get()) == 0 }).
			Style(style.MaxHeight(320), style.Width(style.Fill)).TrackScroll(a.paletteScroll).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
				ui.For(items, func(item paletteItem) string { return item.id }, func(item paletteItem) {
					selected := func() bool {
						rows := items.Get()
						idx := min(index.Get(), len(rows)-1)
						return idx >= 0 && rows[idx].id == item.id
					}
					row := ui.Row().Key("pal-row-"+item.id).Style(style.Width(style.Fill), style.Radius(radiusMd), style.Padding(8, 10), style.Gap(8), style.Align(style.Center),
						style.Background(func() style.Color {
							if selected() {
								a.observe()
								return style.Hex(a.dialogPalette().SurfaceSel)
							}
							return t.Background.Alpha(0.35)
						}), style.BorderColor(t.Accent), style.Dynamic(func() style.Attr {
							if selected() {
								return style.BorderWidth(0, 0, 0, 2)
							}
							return style.BorderWidth(0)
						}))
					ui.Watch(selected, func(on, _ bool) {
						if on {
							c.Post(func() { row.ScrollIntoView(ui.ScrollIntoViewOptions{}) })
						}
					})
					row.Children(func() {
						badge, color := "WS", t.Accent
						if item.kind == "command" {
							badge, color = "CMD", t.TextMuted
						}
						ui.Text(badge).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily), style.TextColor(color))
						ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
							ui.Text(item.title).Style(style.FontSize(13), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(t.Text), style.SingleLine(true))
							if item.subtitle != "" {
								ui.Text(item.subtitle).Style(style.FontSize(11), style.TextColor(t.TextMuted), style.SingleLine(true))
							}
						})
						if item.shortcut != "" {
							ui.Text(item.shortcut).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(t.TextMuted))
						}
					})
					row.OnClick(onUI(a, func() {
						for _, live := range a.paletteItems(query.Peek()) {
							if live.id == item.id {
								run(live)
								break
							}
						}
					}))
				})
			})
		})
	})
}

const maxNotifyHistory = 30

func (a *app) recordNotification(wid, tid, title, body string, at time.Time) {
	a.recordNotificationWithRead(wid, tid, title, body, at, false)
}

func (a *app) recordNotificationWithRead(wid, tid, title, body string, at time.Time, read bool) {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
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

func (a *app) notifyPopoverContent(t *ui.Theme, close func()) {
	pal := ui.NewMemo(func() themePalette { a.observe(); return a.palette() })
	ui.Column().Style(style.Width(320), style.Radius(radiusLg), style.Padding(10), style.Gap(8)).MaterialFunc(func() ui.Material {
		return glass.Glass{Style: glass.Regular, Tint: style.Hex(pal.Get().Surface).Alpha(0.84)}
	}).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
				ui.Text(a.localeText("通知")).Style(style.FontSize(13), style.FontWeight(style.Weight(uiWeightSemibold)))
				ui.Spacer()

				ui.Button(a.localeText("全部已读")).Key("np-read-all").Style(style.Height(22), style.Radius(radiusSm), style.FontSize(11), style.Background(style.Transparent), style.TextColor(t.TextMuted)).
					Disabled(func() bool { a.observe(); return len(a.notifyHistory) == 0 }).
					OnClick(onUI(a, a.markAllNotificationsRead))
			})

			ui.Show(func() bool { a.observe(); return len(a.notifyHistory) == 0 }, func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(18, 8, 18, 8), style.Align(style.Center), style.Justify(style.Center)).Children(func() {

					ui.Text(a.localeText("暂无通知")).Style(style.FontSize(12), style.TextColor(t.TextMuted))
				})
			})

			ui.ScrollView().Key("np-scroll").Hidden(func() bool { a.observe(); return len(a.notifyHistory) == 0 }).Style(style.MaxHeight(300), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {

					items := ui.NewMemoFunc(func() []notifyRecord { a.observe(); return slices.Clone(a.notifyHistory) }, slices.Equal[[]notifyRecord])
					ui.For(items, func(rec notifyRecord) string { return rec.ID }, func(rec notifyRecord) {
						rowBg := func() style.Color {
							p := pal.Get()
							if !rec.Read {
								return style.Hex(p.NotifyBg)
							}
							return style.Hex(p.Bg).Alpha(0.35)
						}

						row := ui.Row().Key("np-item-"+rec.ID).Style(style.Width(style.Fill), style.Radius(radiusMd), style.Padding(8, 10, 8, 10), style.Gap(8), style.Align(style.Start), style.Background(rowBg))
						row.Children(func() {
							dotCol := func() style.Color {
								if !rec.Read {
									return style.Hex(pal.Get().Notify)
								}
								return t.TextMuted
							}

							ui.Text("●").Style(style.FontSize(8), style.TextColor(dotCol), style.Padding(3, 0, 0, 0))
							ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {

									ui.Text(rec.Workspace).Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)),
										style.TextColor(func() style.Color { return style.Hex(pal.Get().Text) }), style.SingleLine(true), style.Grow(1))

									ui.Text(rec.At.Format("15:04")).Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(t.TextMuted))
								})
								ui.Text(func() string {
									title, msg := rec.Title, rec.Body
									if a.uiLocale.Get() == langEN {
										title, msg = daemontext.ToEnglish(title), daemontext.ToEnglish(msg)
									}
									if msg == "" {
										return title
									}
									if title != "" && rec.Title != rec.Workspace {
										return title + ": " + msg
									}
									return msg
								}).Style(style.FontSize(11), style.TextColor(t.TextMuted), style.SingleLine(true))
							})
						})

						row.OnClick(onUI(a, func() {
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
							close()
						}))
					})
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
