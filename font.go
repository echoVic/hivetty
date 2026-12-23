package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	uiWeightRegular  = 400
	uiWeightMedium   = 500
	uiWeightSemibold = 600

	defaultTermFontSize = float32(13)
	minTermFontSize     = float32(9)
	maxTermFontSize     = float32(28)

	defaultTermLineHeight = float32(1.06)
	minTermLineHeight     = float32(1.0)
	maxTermLineHeight     = float32(1.6)

	// defaultCodeFontStack 默认使用 macOS 原生 SF Mono（"monospace"）、Menlo 与 PingFang SC，
	// 保持中英文灰度与 UI 界面协调一致；Fira Code / JetBrains Mono 等由用户在设置中手动选用。
	defaultCodeFontStack = "monospace, Menlo, PingFang SC"

	// uiMonoFontFamily 用于侧栏角标、快捷键、Diff 计数与端口号等 UI 等宽元信息，
	// 直接采用系统 SF Mono（monospace）+ PingFang SC 保证与 SF Pro 界面视觉统一。
	uiMonoFontFamily = "monospace, PingFang SC"

	fontOptionAuto       = "系统默认 (SF Mono / Menlo)"
	fontOptionSystemMono = "SF Mono (系统等宽)"
)

var (
	termLineHeightPresets = []float32{1.00, 1.06, 1.16}
	preferredMonoFamilies = []string{
		"Sarasa Mono SC",
		"Maple Mono NF CN",
		"Maple Mono",
		"JetBrains Mono",
		"Fira Code",
		"Cascadia Code",
		"Geist Mono",
		"IBM Plex Mono",
		"Hack",
		"Iosevka",
		"MesloLGS NF",
		"Meslo LG S",
		"Menlo",
	}
)

// resolveCodeFontFamily 将用户字体偏好解析为带中文字体与兜底等宽族的完整字体栈。
func resolveCodeFontFamily(pref string) string {
	pref = strings.TrimSpace(pref)
	switch pref {
	case "", "auto":
		return defaultCodeFontStack
	case "monospace":
		return uiMonoFontFamily
	}
	if strings.Contains(pref, ",") {
		return pref
	}
	return pref + ", Menlo, PingFang SC"
}

func (a *app) currentTermFontSize() float32 {
	if a.termFontSize >= minTermFontSize && a.termFontSize <= maxTermFontSize {
		return a.termFontSize
	}
	return defaultTermFontSize
}

func (a *app) currentTermLineHeight() float32 {
	if a.termLineHeight >= minTermLineHeight && a.termLineHeight <= maxTermLineHeight {
		return a.termLineHeight
	}
	return defaultTermLineHeight
}

func (a *app) currentTermLigatures() bool {
	return !a.termLigaturesOff
}

func (a *app) currentTermThicken() bool {
	return a.termFontThicken
}

func (a *app) codeFontFamily() string {
	return resolveCodeFontFamily(a.termFontFamily)
}

func (a *app) terminalFont() terminal.Font {
	f := terminal.Font{
		Family:     a.codeFontFamily(),
		Size:       a.currentTermFontSize(),
		Weight:     uiWeightRegular,
		LineHeight: a.currentTermLineHeight(),
		Thicken:    a.currentTermThicken(),
	}
	if !a.currentTermLigatures() {
		f.Features = []string{"-calt", "-liga", "-dlig"}
	}
	return f
}

func (a *app) diffFont() editor.Font {
	size := min(max(a.currentTermFontSize()-1, 11), 18)
	f := editor.Font{
		Family: a.codeFontFamily(),
		Size:   size,
		Weight: uiWeightRegular,
	}
	if !a.currentTermLigatures() {
		f.Features = "calt=0,liga=0,dlig=0"
	}
	return f
}

func (a *app) applyTerminalFontAll() {
	f := a.terminalFont()
	for _, entry := range a.termViews {
		if entry != nil && entry.term != nil {
			entry.term.SetFont(f)
		}
	}
	codeFont := a.diffFont()
	for _, diff := range a.diffStates {
		if diff != nil && diff.state != nil && diff.state.Font != codeFont {
			diff.state.Font = codeFont
			diff.state.Refresh()
		}
	}
	for _, tabs := range a.panelTabs {
		for _, tab := range tabs {
			if tab != nil && tab.FileEditor != nil && tab.FileEditor.Font != codeFont {
				tab.FileEditor.Font = codeFont
				tab.FileEditor.Refresh()
			}
		}
	}
	a.saveLayoutIfChanged()
}

func (a *app) applyTerminalThemeAll() {
	th := a.terminalTheme()
	for _, entry := range a.termViews {
		if entry != nil && entry.term != nil {
			entry.term.SetTheme(th, th)
		}
	}
}

func (a *app) applyTermZoom(z terminal.Zoom) {
	cur := a.currentTermFontSize()
	switch {
	case z.Reset:
		cur = defaultTermFontSize
	case z.Steps != 0:
		cur = min(max(cur+float32(z.Steps), minTermFontSize), maxTermFontSize)
	default:
		return
	}
	a.termFontSize = cur
	a.applyTerminalFontAll()
}

// onTerminalZoom 接住终端组件报上来的缩放，但不改字号。
//
// 组件把「按住 ⌘ 滚动」也算缩放，触控板每滚 40 像素一级：放大字体后只要按着 ⌘ 时
// 手指滑一下，字号就在一瞬间被连续缩到最小，看起来像自己变了回去。
// 组件报上来的缩放分不出是滚动还是按键，所以这里一律不接，返回 true 让它也别自己改；
// 字号只由 ⌘= / ⌘- / ⌘0（菜单项的快捷键）、⌘+（registerShortcuts）与设置里的按钮来调。
func (a *app) onTerminalZoom(terminal.Zoom) bool {
	return true
}

// Let the window's ⌘+ shortcut handle the key even with terminal focus.
func workbenchTerminalKeybinds() []terminal.Keybind {
	return []terminal.Keybind{{Mods: ui.Cmd | ui.Shift, Key: ui.KeyEqual, Action: terminal.ActionNone}}
}

func (a *app) resetFontSettings() {
	a.termFontFamily = ""
	a.termFontSize = defaultTermFontSize
	a.termLineHeight = defaultTermLineHeight
	a.termLigaturesOff = false
	a.termFontThicken = false
	a.applyTerminalFontAll()
}

func (a *app) openFontModal() {
	a.notifyOpen = false
	a.paletteOpen = false
	a.settingsTab = 0
	a.fontOpen = true
	a.termSchemeOptions = nil
	a.ensureFontCatalogLoaded()
}

func (a *app) ensureFontCatalogLoaded() {
	if a.fontCatalogLoaded || a.fontCatalogLoading {
		return
	}
	if a.skipDial {
		a.fontCatalog = []string{
			fontOptionAuto,
			fontOptionSystemMono,
			"JetBrains Mono",
			"Fira Code",
			"Menlo",
		}
		a.fontCatalogLoaded = true
		return
	}
	a.fontCatalogLoading = true
	go func() {
		families := ui.FontFamilies()
		var monos []string
		seen := map[string]bool{}
		for _, ff := range families {
			if !ff.Monospaced {
				continue
			}
			name := strings.TrimSpace(ff.Name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			monos = append(monos, name)
		}
		prefRank := make(map[string]int, len(preferredMonoFamilies))
		for i, p := range preferredMonoFamilies {
			prefRank[strings.ToLower(p)] = i
		}
		sort.SliceStable(monos, func(i, j int) bool {
			li, lj := strings.ToLower(monos[i]), strings.ToLower(monos[j])
			ri, oki := prefRank[li]
			rj, okj := prefRank[lj]
			if oki && okj {
				return ri < rj
			}
			if oki != okj {
				return oki
			}
			return li < lj
		})
		opts := make([]string, 0, len(monos)+2)
		opts = append(opts, fontOptionAuto, fontOptionSystemMono)
		opts = append(opts, monos...)
		a.update(func() {
			a.fontCatalog = opts
			a.fontCatalogLoaded = true
			a.fontCatalogLoading = false
		})
	}()
}

func fontOptionLabel(pref string) string {
	switch strings.TrimSpace(pref) {
	case "", "auto":
		return fontOptionAuto
	case "monospace":
		return fontOptionSystemMono
	default:
		return strings.TrimSpace(pref)
	}
}

func parseFontOption(opt string) string {
	opt = strings.TrimSpace(opt)
	switch opt {
	case "", fontOptionAuto:
		return ""
	case fontOptionSystemMono:
		return "monospace"
	default:
		return opt
	}
}

func formatFontSizePt(sz float32) string {
	s := fmt.Sprintf("%.1f", sz)
	s = strings.TrimSuffix(s, ".0")
	return s + " pt"
}

func closestLineHeightIdx(lh float32) int {
	best := 1
	bestDiff := float32(999)
	for i, p := range termLineHeightPresets {
		if d := abs32(lh - p); d < bestDiff {
			bestDiff = d
			best = i
		}
	}
	return best
}

// settingsSignal mirrors a derived preference into a widget that requires a writable signal.
func settingsSignal[T comparable](read func() T) *ui.Signal[T] {
	sig := ui.NewSignal(ui.Untrack(read))
	ui.Watch(read, func(value, _ T) { sig.Set(value) })
	return sig
}

func (a *app) styleFormDialog(panel ui.Element, width func() float32) {
	size := ui.Current().Size()
	panel.Style(style.Padding(0), style.Gap(0), style.BorderWidth(1), style.Radius(radiusLg), style.Overflow(style.Clip),
		style.Dynamic(func() style.Attr {
			a.observe()
			pal := a.dialogPalette()
			maxW := max(float32(320), size.Get().Width-40)
			maxH := max(float32(280), size.Get().Height-40)
			shadowAlpha := float32(0.45)
			if !pal.Dark {
				shadowAlpha = 0.20
			}
			return style.Of(style.Width(min(width(), maxW)), style.MaxWidth(maxW), style.MaxHeight(maxH),
				style.Background(style.Hex(pal.Surface)), style.BorderColor(style.Hex(pal.BorderStrong)),
				style.Shadow(style.BoxShadow{Y: 18, Blur: 42, Color: style.RGBA(0, 0, 0, shadowAlpha)}))
		}))
}

func (a *app) formCloseButton(key, label, tip string, close func()) {
	fg := style.Palette.TextMuted
	ui.ButtonBase().Key(key).Label(a.localeText(label)).Tooltip(a.localeText(tip)).OnClick(onUI(a, close)).
		Style(style.Width(24), style.Height(24), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center),
			style.Hover(style.Background(style.Palette.SurfaceHover))).
		Children(func() { renderUIIcon(iconClose, 12, fg) })
}

// Beta.9 Field accepts a static label. Bind the caption and associate it with the retained control.
func reactiveField(label func() string, body func(ui.Element)) {
	ui.Column().Style(style.Gap(6)).Children(func() {
		caption := ui.Text(label).Style(style.FontWeight(style.Medium))
		ui.Column().Style(style.Gap(6)).Children(func() { body(caption) })
	})
}

func reactiveToggle(value *ui.Signal[bool], label func() string) ui.Element {
	return ui.Toggle(value, "").Label(label).Children(func() { ui.Text(label) })
}

// SegmentedBase retains focus and keyboard navigation while the translated captions change.
func reactiveSegmented(value *ui.Signal[int], equalWidth bool, labels ...func() string) ui.Element {
	parts := ui.SegmentedBase(value)
	group := parts.Group.Style(style.Align(style.Stretch), style.Padding(2), style.Gap(2), style.Radius(6),
		style.Background(style.Palette.Surface), style.BorderWidth(1), style.BorderColor(style.Palette.Border))
	if equalWidth {
		group.Style(style.Width(style.Fill))
	}
	group.Children(func() {
		for _, label := range labels {
			item := parts.Segment().Label(label).Style(style.Align(style.Center), style.Justify(style.Center),
				style.Padding(4, 12), style.Radius(4), style.NoShrink(true),
				style.Hover(style.Background(style.Palette.SurfaceHover)),
				style.Pressed(style.Background(style.Palette.SurfacePressed)),
				style.Checked(style.Background(style.LightDark(style.Palette.Background, style.Palette.SurfacePressed)),
					style.Shadow(style.BoxShadow{Y: 1, Blur: 2, Color: style.RGBA(0, 0, 0, 0.12)})))
			if equalWidth {
				item.Style(style.Width(0), style.Grow(1), style.MaxLines(1))
			}
			item.Children(func() { ui.Text(label).Style(style.SingleLine(true)) })
		}
	})
	return group
}

func (a *app) fontSettingsModal(t *ui.Theme) {
	open := binding(a, &a.fontOpen)
	a.trackOverlay(&a.fontOpen, nil)
	tab := binding(a, &a.settingsTab)
	size := ui.Current().Size()
	ui.Watch(func() int {
		if !open.Get() {
			return -1
		}
		return tab.Get()
	}, func(page, _ int) {
		switch page {
		case 0:
			a.ensureFontCatalogLoaded()
			a.ensureTermSchemeOptions()
		case 1:
			if !a.agentScanned {
				a.scanAgentsAsync()
			}
			a.loadKeepAwake()
		case 2:
			a.loadRemoteStatus()
		default:
			return
		}
		a.publish()
	})
	close := func() { a.fontOpen = false }
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 {
			switch tab.Get() {
			case 1:
				return 580
			case 2:
				return 540
			default:
				return 490
			}
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(18, 22, 18, 22), style.Gap(14)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				reactiveSegmented(tab, false, a.localeText("字体与排版"), a.localeText("Agent 接入"), a.localeText("远程访问")).
					Key("settings-tab").Label(a.localeText("设置分类")).OnChange(onUI(a, func() {}))
				ui.Spacer()
				a.formCloseButton("settings-close", "关闭设置", "关闭设置 Esc", close)
			})

			ui.DynamicOn(tab.Get, func(page int) {
				scrollKey, doneKey := "font-settings-scroll", "font-done"
				var body func()
				switch page {
				case 1:
					doneKey = "agent-settings-done"
					a.agentSettingsTab(t)
				case 2:
					scrollKey, doneKey = "remote-settings-scroll", "remote-settings-done"
					body = func() { a.remoteSettingsTab(t) }
				default:
					body = a.fontPreferences
				}
				if body != nil {
					ui.ScrollView().Key(scrollKey).Style(style.MaxHeight(func() float32 {
						return max(float32(160), max(float32(280), size.Get().Height-40)-130)
					}), style.Width(style.Fill)).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Padding(0, 12, 0, 0), style.Gap(14)).Children(body)
					})
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					if page == 0 {
						ui.Button(a.localeText("恢复默认")).Key("font-reset").OnClick(onUI(a, a.resetFontSettings))
					}
					ui.Spacer()
					ui.PrimaryButton(a.localeText("完成")).Key(doneKey).OnClick(onUI(a, close))
				})
			})
		})
	})
}

func (a *app) fontPreferences() {
	text := a.localeText
	muted := style.TextColor(style.Palette.TextMuted)
	ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
		ui.Text(text("字体与排版设置")).Style(style.FontSize(16), style.FontWeight(style.Weight(uiWeightSemibold)))
		ui.Text(text("实时应用到全部终端与 Diff 评审视图（⌘+ / ⌘- / ⌘0 快捷缩放）")).Style(style.FontSize(12), muted)
	})

	reactiveField(func() string { return "语言 / Language" }, func(caption ui.Element) {
		value := settingsSignal(func() int { a.observe(); return a.languageIndex() })
		reactiveSegmented(value, true, text("自动"), func() string { return "中文" }, func() string { return "English" }).Key("settings-language").
			LabelledBy(caption).OnChange(onUI(a, func() { a.setLanguageIndex(value.Peek()) }))
	})
	reactiveField(text("外观主题"), func(caption ui.Element) {
		value := settingsSignal(func() int { a.observe(); return themeModeToIndex(a.themeMode) })
		reactiveSegmented(value, true, text("深色"), text("浅色"), text("跟随系统")).Key("settings-theme-mode").
			LabelledBy(caption).OnChange(onUI(a, func() { a.setThemeMode(indexToThemeMode(value.Peek())) }))
	})
	reactiveField(text("终端配色方案"), func(caption ui.Element) {
		read := func() string { a.observe(); return tr(termSchemeLabel(a.termScheme)) }
		value := settingsSignal(read)
		ui.Combobox(value, func() []string {
			a.observe()
			opts := slices.Clone(a.termSchemeOptions)
			if len(opts) > 0 {
				opts[0] = tr(opts[0])
			}
			return opts
		}).Key("term-scheme").LabelledBy(caption).OnChange(onUI(a, func() {
			if err := a.setTermScheme(parseTermSchemeLabel(untr(value.Peek()))); err != nil {
				a.notify(tr("配色方案读取失败：") + err.Error())
				value.Set(read())
			}
		}))
		ui.Text(text("侧栏、标签栏和各面板跟随终端配色方案；外观主题只影响设置这类弹窗。")).Style(style.FontSize(11), muted)
	})
	reactiveField(text("等宽字体族"), func(caption ui.Element) {
		value := settingsSignal(func() string { a.observe(); return tr(fontOptionLabel(a.termFontFamily)) })
		ui.Combobox(value, func() []string {
			a.observe()
			selected := fontOptionLabel(a.termFontFamily)
			opts := slices.Clone(a.fontCatalog)
			if len(opts) == 0 {
				opts = []string{fontOptionAuto, fontOptionSystemMono}
			}
			if !slices.Contains(opts, selected) {
				opts = append(opts, selected)
			}
			for i := range opts {
				opts[i] = tr(opts[i])
			}
			return opts
		}).Key("font-family").LabelledBy(caption).Label(text("等宽字体")).OnChange(onUI(a, func() {
			if next := parseFontOption(untr(value.Peek())); next != a.termFontFamily {
				a.termFontFamily = next
				a.applyTerminalFontAll()
			}
		}))
	})
	reactiveField(text("终端字号"), func(_ ui.Element) {
		size := func() float32 { a.observe(); return a.currentTermFontSize() }
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Button("−").Key("font-dec").Style(style.Width(28), style.Height(26), style.Radius(radiusSm)).
				Disabled(func() bool { return size() <= minTermFontSize }).
				OnClick(onUI(a, func() { a.applyTermZoom(terminal.Zoom{Steps: -1}) }))
			ui.Text(func() string { return formatFontSizePt(size()) }).Style(style.FontSize(13), style.Font(uiMonoFontFamily),
				style.FontFeatures("tnum"), style.FontWeight(style.Weight(uiWeightMedium)), style.Width(62), style.Align(style.Center), style.Justify(style.Center))
			ui.Button("+").Key("font-inc").Style(style.Width(28), style.Height(26), style.Radius(radiusSm)).
				Disabled(func() bool { return size() >= maxTermFontSize }).
				OnClick(onUI(a, func() { a.applyTermZoom(terminal.Zoom{Steps: 1}) }))
			ui.Spacer()
			ui.Button(func() string { a.observe(); return tr("重置 ") + formatFontSizePt(defaultTermFontSize) }).
				Key("font-size-reset").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
				Disabled(func() bool { return size() == defaultTermFontSize }).
				OnClick(onUI(a, func() { a.applyTermZoom(terminal.Zoom{Reset: true}) }))
		})
	})
	reactiveField(text("行高"), func(caption ui.Element) {
		value := settingsSignal(func() int { a.observe(); return closestLineHeightIdx(a.currentTermLineHeight()) })
		reactiveSegmented(value, true, text("紧凑 1.00"), text("舒适 1.06"), text("宽松 1.16")).Key("font-lh").
			LabelledBy(caption).Label(text("终端行高")).OnChange(onUI(a, func() {
			if idx := value.Peek(); idx >= 0 && idx < len(termLineHeightPresets) {
				a.termLineHeight = termLineHeightPresets[idx]
				a.applyTerminalFontAll()
			}
		}))
	})

	ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center)).Children(func() {
		ligatures := settingsSignal(func() bool { a.observe(); return a.currentTermLigatures() })
		reactiveToggle(ligatures, text("启用编码连字 (=> != ->)")).Key("font-lig").Style(style.FontSize(12)).OnChange(onUI(a, func() {
			a.termLigaturesOff = !ligatures.Peek()
			a.applyTerminalFontAll()
		}))
		thicken := binding(a, &a.termFontThicken)
		reactiveToggle(thicken, text("终端文字加粗 (macOS)")).Key("font-thicken").Style(style.FontSize(12)).
			OnChange(onUI(a, a.applyTerminalFontAll))
	})

	previewStyle := func(muted bool) style.Attr {
		return style.Dynamic(func() style.Attr {
			a.observe()
			pal := a.palette()
			color := pal.Text
			if muted {
				color = pal.Muted
			}
			font := a.diffFont()
			return style.Of(style.Font(font.Family), style.FontSize(a.currentTermFontSize()),
				style.LineHeight(a.currentTermLineHeight()), style.FontFeatures(font.Features), style.TextColor(style.Hex(color)))
		})
	}
	ui.Column().Style(style.Width(style.Fill), style.Background(func() style.Color {
		a.observe()
		return style.Hex(a.palette().TerminalBg)
	}), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Radius(radiusMd),
		style.Padding(10, 12, 10, 12), style.Gap(2)).Children(func() {
		ui.Text("func hivetty() => state != nil && 0O1lI").Style(previewStyle(false))
		ui.Text(text("终端与 Diff 实时预览 · 清晰区分 0/O 与 1/l/I")).Style(previewStyle(true))
	})
	a.updatePreferencesFields()
}

func (a *app) updatePreferencesFields() {
	text := a.localeText
	muted := style.TextColor(style.Palette.TextMuted)
	ui.Column().Style(style.Width(style.Fill), style.BorderColor(style.Palette.Border), style.Padding(12, 0, 0, 0), style.Gap(8), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(text("软件更新")).Style(style.FontSize(13), style.FontWeight(style.Weight(uiWeightSemibold)))
				ui.Text(func() string { a.observe(); return trf("当前版本 Hivetty v%s", applicationVersion()) }).
					Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), muted)
			})
			ui.Button(text("检查更新…")).Key("update-check").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
				OnClick(onUI(a, a.checkForUpdates))
		})
		ui.Show(func() bool { a.observe(); return a.updatePrefs.enabled }, func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
				checks := func() bool { a.observe(); return a.updatePrefs.automaticChecks }
				downloads := func() bool { a.observe(); return a.updatePrefs.automaticDownloads }
				autoChecks, autoDownloads := settingsSignal(checks), settingsSignal(downloads)
				reactiveToggle(autoChecks, text("自动检查更新")).Key("update-auto-check").Style(style.FontSize(12)).
					OnChange(onUI(a, func() { a.setAutomaticChecks(autoChecks.Peek()); autoChecks.Set(checks()) }))
				reactiveToggle(autoDownloads, text("自动下载并安装")).Key("update-auto-download").Style(style.FontSize(12)).
					Disabled(func() bool { return !checks() }).
					OnChange(onUI(a, func() { a.setAutomaticDownloads(autoDownloads.Peek()); autoDownloads.Set(downloads()) }))
			})
		}, func() {
			ui.Text(text("开发构建或只读目录无法自动更新，请从 GitHub Release 安装正式版")).Style(style.FontSize(11), muted)
		})
	})
}
