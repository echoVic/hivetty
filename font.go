package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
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
	return !a.termFontThickenOff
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

func (a *app) diffFont() ui.Font {
	size := min(max(a.currentTermFontSize()-1, 11), 18)
	f := ui.Font{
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

func (a *app) resetFontSettings() {
	a.termFontFamily = ""
	a.termFontSize = defaultTermFontSize
	a.termLineHeight = defaultTermLineHeight
	a.termLigaturesOff = false
	a.termFontThickenOff = false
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

func (a *app) fontSettingsModal(c *ui.Context, t *ui.Theme) {
	a.ensureFontCatalogLoaded()
	a.ensureTermSchemeOptions()

	selected := fontOptionLabel(a.termFontFamily)
	opts := append([]string(nil), a.fontCatalog...)
	if len(opts) == 0 {
		opts = []string{fontOptionAuto, fontOptionSystemMono}
	}
	if !slices.Contains(opts, selected) {
		opts = append(opts, selected)
	}
	// 「系统默认」这两项是界面文字，按当前语言显示；选中后用 untr 还原再解析。字体名原样。
	selected = tr(selected)
	for i := range opts {
		opts[i] = tr(opts[i])
	}

	curLH := a.currentTermLineHeight()
	lhIdx := closestLineHeightIdx(curLH)
	ligOn := a.currentTermLigatures()
	thicken := a.currentTermThicken()

	modalW := float32(490)
	switch a.settingsTab {
	case 1:
		modalW = 580
	case 2:
		modalW = 540
	}

	pal := a.dialogPalette()
	winW, winH := c.Size()
	maxW := max(float32(320), winW-40)
	maxH := max(float32(280), winH-40)
	shadowAlpha := float32(0.45)
	if !pal.Dark {
		shadowAlpha = 0.20
	}

	ui.Modal(c, &a.fontOpen, func() {
		ui.Column(c).FillWidth().Padding(18, 22, 18, 22).Gap(14).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				seg := ui.Segmented(c.Key("settings-tab"), &a.settingsTab, tr("字体与排版"), tr("Agent 接入"), tr("远程访问")).Label(tr("设置分类"))
				if seg.Changed() && a.settingsTab == 1 && !a.agentScanned {
					a.scanAgentsAsync()
				}
				if seg.Changed() && a.settingsTab == 2 {
					a.loadRemoteStatus()
				}
				ui.Spacer(c)
				iconButton(c, "settings-close", iconClose, 12, 24, 24, tr("关闭设置"), tr("关闭设置 Esc"),
					t.TextMuted, ui.Transparent, false, func() { a.fontOpen = false })
			})

			if a.settingsTab == 1 {
				a.agentSettingsTab(c, t)
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spacer(c)
					ui.PrimaryButton(c.Key("agent-settings-done"), tr("完成")).OnClick(func() {
						a.fontOpen = false
					})
				})
				return
			}

			if a.settingsTab == 2 {
				// 这一页内容多（地址、中继、二维码、设备列表），窗口不够高时在弹窗内滚动，
				// 保证底部的「完成」始终看得到。
				ui.Scroll(c.Key("remote-settings-scroll")).MaxHeight(max(float32(160), maxH-130)).FillWidth().Children(func() {
					// 右侧留出滚动条的位置，免得它压在按钮上。
					ui.Column(c).FillWidth().Padding(0, 12, 0, 0).Gap(14).Children(func() { a.remoteSettingsTab(c, t) })
				})
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spacer(c)
					ui.PrimaryButton(c.Key("remote-settings-done"), tr("完成")).OnClick(func() {
						a.fontOpen = false
					})
				})
				return
			}

			// 内容超出窗口高度时在这块区域内滚动，底部的「完成」始终看得到。
			ui.Scroll(c.Key("font-settings-scroll")).MaxHeight(max(float32(160), maxH-130)).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(0, 12, 0, 0).Gap(14).Children(func() {
					ui.Column(c).FillWidth().Gap(3).Children(func() {
						ui.Text(c, tr("字体与排版设置")).FontSize(16).FontWeight(uiWeightSemibold)
						ui.Text(c, tr("实时应用到全部终端与 Diff 评审视图（⌘+ / ⌘- / ⌘0 快捷缩放）")).
							FontSize(12).TextColor(t.TextMuted)
					})

					langIdx := a.languageIndex()
					ui.Field(c, "语言 / Language", func() {
						lSeg := ui.Segmented(c.Key("settings-language"), &langIdx, tr("自动"), "中文", "English").
							FillEqually().Label("语言 / Language")
						if lSeg.Changed() {
							a.setLanguageIndex(langIdx)
						}
					})

					themeIdx := themeModeToIndex(a.themeMode)
					ui.Field(c, tr("外观主题"), func() {
						tSeg := ui.Segmented(c.Key("settings-theme-mode"), &themeIdx, tr("深色"), tr("浅色"), tr("跟随系统")).
							FillEqually().Label(tr("外观主题"))
						if tSeg.Changed() {
							a.setThemeMode(indexToThemeMode(themeIdx))
						}
					})

					scheme := tr(termSchemeLabel(a.termScheme))
					schemeOpts := append([]string(nil), a.termSchemeOptions...)
					if len(schemeOpts) > 0 {
						schemeOpts[0] = tr(schemeOpts[0]) // 第一项是「跟随外观」，其余是方案名
					}
					ui.Field(c, tr("终端配色方案"), func() {
						cb := ui.Combobox(c.Key("term-scheme"), &scheme, schemeOpts).Label(tr("终端配色方案"))
						if cb.Changed() {
							if err := a.setTermScheme(parseTermSchemeLabel(untr(scheme))); err != nil {
								a.notify(tr("配色方案读取失败：") + err.Error())
							}
						}
						ui.Text(c, tr("侧栏、标签栏和各面板跟随终端配色方案；外观主题只影响设置这类弹窗。")).
							FontSize(11).TextColor(t.TextMuted)
					})

					ui.Field(c, tr("等宽字体族"), func() {
						cb := ui.Combobox(c.Key("font-family"), &selected, opts).Label(tr("等宽字体"))
						if cb.Changed() {
							next := parseFontOption(untr(selected))
							if next != a.termFontFamily {
								a.termFontFamily = next
								a.applyTerminalFontAll()
							}
						}
					})

					ui.Field(c, tr("终端字号"), func() {
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							curSize := a.currentTermFontSize()
							ui.Button(c.Key("font-dec"), "−").Size(28, 26).Radius(radiusSm).
								Disabled(curSize <= minTermFontSize).
								OnClick(func() { a.applyTermZoom(terminal.Zoom{Steps: -1}) })
							ui.Text(c, formatFontSizePt(curSize)).FontSize(13).Font(uiMonoFontFamily).
								FontFeatures("tnum").FontWeight(uiWeightMedium).Width(62).Center()
							ui.Button(c.Key("font-inc"), "+").Size(28, 26).Radius(radiusSm).
								Disabled(curSize >= maxTermFontSize).
								OnClick(func() { a.applyTermZoom(terminal.Zoom{Steps: 1}) })
							ui.Spacer(c)
							ui.Button(c.Key("font-size-reset"), tr("重置 ")+formatFontSizePt(defaultTermFontSize)).Height(26).Radius(radiusSm).FontSize(11).
								Disabled(curSize == defaultTermFontSize).
								OnClick(func() { a.applyTermZoom(terminal.Zoom{Reset: true}) })
						})
					})

					ui.Field(c, tr("行高"), func() {
						seg := ui.Segmented(c.Key("font-lh"), &lhIdx, tr("紧凑 1.00"), tr("舒适 1.06"), tr("宽松 1.16")).
							FillEqually().Label(tr("终端行高"))
						if seg.Changed() && lhIdx >= 0 && lhIdx < len(termLineHeightPresets) {
							a.termLineHeight = termLineHeightPresets[lhIdx]
							a.applyTerminalFontAll()
						}
					})

					ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
						ui.Toggle(c.Key("font-lig"), &ligOn, tr("启用编码连字 (=> != ->)")).FontSize(12)
						if ligOn != a.currentTermLigatures() {
							a.termLigaturesOff = !ligOn
							a.applyTerminalFontAll()
						}
						ui.Toggle(c.Key("font-thicken"), &thicken, tr("字体加粗平滑 (macOS)")).FontSize(12)
						if thicken != a.currentTermThicken() {
							a.termFontThickenOff = !thicken
							a.applyTerminalFontAll()
						}
					})

					// 预览用终端实际的配色，换方案时这里跟着变。
					termPal := a.palette()
					ui.Column(c).FillWidth().Background(ui.Hex(termPal.TerminalBg)).Border(1, t.Border).Radius(radiusMd).
						Padding(10, 12, 10, 12).Gap(2).Children(func() {
						line1 := ui.Text(c, "func hivetty() => state != nil && 0O1lI").
							Font(a.codeFontFamily()).FontSize(a.currentTermFontSize()).
							LineHeight(curLH).TextColor(ui.Hex(termPal.Text))
						line2 := ui.Text(c, tr("终端与 Diff 实时预览 · 清晰区分 0/O 与 1/l/I")).
							Font(a.codeFontFamily()).FontSize(a.currentTermFontSize()).
							LineHeight(curLH).TextColor(ui.Hex(termPal.Muted))
						if !a.currentTermLigatures() {
							line1.FontFeatures("calt=0", "liga=0", "dlig=0")
							line2.FontFeatures("calt=0", "liga=0", "dlig=0")
						}
					})

					ui.Column(c).FillWidth().BorderWidth(1, 0, 0, 0).BorderColor(t.Border).
						Padding(12, 0, 0, 0).Gap(8).Children(func() {
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Column(c).Grow(1).Gap(2).Children(func() {
								ui.Text(c, tr("软件更新")).FontSize(13).FontWeight(uiWeightSemibold)
								ui.Textf(c, tr("当前版本 Hivetty v%s"), applicationVersion()).FontSize(11).
									Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(t.TextMuted)
							})
							ui.Button(c.Key("update-check"), tr("检查更新…")).Height(26).Radius(radiusSm).FontSize(11).
								OnClick(a.checkForUpdates)
						})
						if a.updatePrefs.enabled {
							autoChecks := a.updatePrefs.automaticChecks
							autoDownloads := a.updatePrefs.automaticDownloads
							ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
								ui.Toggle(c.Key("update-auto-check"), &autoChecks, tr("自动检查更新")).FontSize(12)
								if autoChecks != a.updatePrefs.automaticChecks {
									a.setAutomaticChecks(autoChecks)
								}
								ui.Toggle(c.Key("update-auto-download"), &autoDownloads, tr("自动下载并安装")).FontSize(12).
									Disabled(!a.updatePrefs.automaticChecks)
								if autoDownloads != a.updatePrefs.automaticDownloads {
									a.setAutomaticDownloads(autoDownloads)
								}
							})
						} else {
							ui.Text(c, tr("开发构建或只读目录无法自动更新，请从 GitHub Release 安装正式版")).
								FontSize(11).TextColor(t.TextMuted)
						}
					})

				})
			})

			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Button(c.Key("font-reset"), tr("恢复默认")).OnClick(a.resetFontSettings)
				ui.Spacer(c)
				ui.PrimaryButton(c.Key("font-done"), tr("完成")).OnClick(func() {
					a.fontOpen = false
				})
			})
		})
	}).Padding(0).Gap(0).Width(min(modalW, maxW)).MaxWidth(maxW).MaxHeight(maxH).
		Background(ui.Hex(pal.Surface)).Border(1, ui.Hex(pal.BorderStrong)).
		Radius(radiusLg).Clip().NoShadow().Shadow(0, 18, 42, 0, ui.RGBA(0, 0, 0, shadowAlpha))
}
