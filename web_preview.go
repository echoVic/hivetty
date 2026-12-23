package main

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

func normalizePreviewURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	portCandidate := strings.TrimPrefix(s, ":")
	if p, err := strconv.Atoi(portCandidate); err == nil && portCandidate == strconv.Itoa(p) && p >= 1 && p <= 65535 {
		return fmt.Sprintf("http://127.0.0.1:%d", p)
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return s
	}
	if strings.Contains(s, "://") || strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "data:") {
		return ""
	}
	return "http://" + s
}

func (a *app) defaultWebPreviewURL() string {
	for _, tm := range a.devTerminals(a.selID) {
		if tm.URL != "" {
			return tm.URL
		}
	}
	if s := a.selWorkspace(); s != nil && len(s.Ports) > 0 {
		return fmt.Sprintf("http://127.0.0.1:%d", s.Ports[0])
	}
	if pt := a.activePanelTab(); pt != nil && pt.Kind == panelTabWeb && pt.WebURL != "" {
		return pt.WebURL
	}
	return "http://127.0.0.1:3000"
}

// openWebPreview 分屏打开（或聚焦已打开相同 URL 的）WebView 预览 Tab。
func (a *app) openWebPreview(rawURL string) {
	a.openWebTabInternal("", rawURL, false)
}

// openNewWebTab 分屏新建一个独立的 WebView 预览 Tab（支持同工作区多开多个网页/端口）。
func (a *app) openNewWebTab(rawURL string) {
	a.openWebTabInternal("", rawURL, true)
}

// openNewWebTabInPane 在指定窗格内新建独立 WebView 预览 Tab。
func (a *app) openNewWebTabInPane(wid, paneID, rawURL string) {
	if a.findWorkspace(wid) == nil {
		return
	}
	a.selID = wid
	a.openWebTabInternal(paneID, rawURL, true)
}

func (a *app) openWebTabInternal(targetPaneID, rawURL string, forceNew bool) {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	wid := s.ID
	attach := func(pt *panelTab) {
		if targetPaneID != "" {
			a.attachPanelTabInPane(wid, targetPaneID, pt)
		} else {
			a.attachPanelTab(wid, pt)
		}
	}
	u := normalizePreviewURL(rawURL)
	if u == "" && strings.TrimSpace(rawURL) != "" {
		pt := &panelTab{
			ID:          a.nextPanelTabID(panelTabWeb),
			Kind:        panelTabWeb,
			Title:       "Web",
			WebURLInput: rawURL,
			WebErr:      tr("仅支持 http:// 或 https:// 本地/网页地址"),
		}
		attach(pt)
		return
	}
	if u == "" {
		u = a.defaultWebPreviewURL()
	}

	if !forceNew {
		for _, pt := range a.workspacePanelMap(wid) {
			if pt != nil && pt.Kind == panelTabWeb && pt.WebURL == u {
				attach(pt)
				a.ensureWebTabView(wid, pt)
				return
			}
		}
	}

	pt := &panelTab{
		ID:          a.nextPanelTabID(panelTabWeb),
		Kind:        panelTabWeb,
		Title:       webTabTitle(u),
		WebURL:      u,
		WebURLInput: u,
	}
	attach(pt)
	a.ensureWebTabView(wid, pt)
}

func (a *app) ensureWebTabView(wid string, pt *panelTab) {
	if pt == nil || a.panelTab(wid, pt.ID) != pt || pt.Kind != panelTabWeb || pt.WebURL == "" || pt.WebErr != "" || a.skipDial || a.win == nil {
		return
	}
	if pt.WebView != nil && !pt.WebView.IsDestroyed() {
		return
	}
	wv, err := a.win.NewWebView(mygo.WebViewOptions{
		BackgroundColor: a.palette().TerminalBg,
		Page:            mygo.PageOptions{Untrusted: true},
	})
	if err != nil {
		pt.WebErr = tr("创建内嵌 WebView 失败：") + err.Error()
		return
	}
	pt.WebView = wv
	post := func(fn func()) {
		a.update(func() {
			if a.panelTab(wid, pt.ID) == pt && pt.WebView == wv && !wv.IsDestroyed() {
				fn()
			}
		})
	}
	page := wv.Page()
	page.OnDidNavigate(func(navURL string) {
		post(func() {
			pt.WebLoading = page.IsLoading()
			if navURL == "" || strings.HasPrefix(navURL, "about:") || navURL != page.URL() {
				return
			}
			if pt.WebURLInput == pt.WebURL {
				pt.WebURLInput = navURL
			}
			pt.WebURL = navURL
			pt.Title = webTabTitle(navURL)
			pt.WebErr = ""
			a.saveLayoutIfChanged()
		})
	})
	page.OnDidFinishLoad(func() {
		post(func() { pt.WebLoading = page.IsLoading() })
	})
	page.OnDidFailLoad(func(err *mygo.LoadError) {
		post(func() {
			pt.WebLoading = page.IsLoading()
			if !pt.WebLoading {
				pt.WebErr = tr("加载页面失败：") + err.Error()
			}
		})
	})
	pt.loadWebURL(page, pt.WebURL)
}

func (a *app) navigateWebTab(wid string, pt *panelTab, rawURL string) {
	if pt == nil || pt.Kind != panelTabWeb {
		return
	}
	u := normalizePreviewURL(rawURL)
	if u == "" {
		pt.WebURLInput = rawURL
		pt.WebErr = tr("仅支持 http:// 或 https:// 本地/网页地址")
		return
	}
	pt.WebURL = u
	pt.WebURLInput = u
	pt.Title = webTabTitle(u)
	pt.WebErr = ""
	a.saveLayoutIfChanged()

	if a.skipDial || a.win == nil {
		return
	}
	if pt.WebView == nil || pt.WebView.IsDestroyed() {
		a.ensureWebTabView(wid, pt)
		return
	}
	pt.loadWebURL(pt.WebView.Page(), u)
}

func (pt *panelTab) loadWebURL(page *mygo.Page, u string) {
	pt.WebLoading = true
	if err := page.LoadURL(u); err != nil {
		pt.WebErr = tr("加载页面失败：") + err.Error()
		pt.WebLoading = false
	}
}

func (a *app) webPanelBody(_ *ui.Theme, s *client.Workspace, pt *panelTab) {
	if pt == nil {
		return
	}
	wid := s.ID
	c := ui.Current()
	draft := ui.NewSignal(pt.WebURLInput)
	ui.Watch(func() string {
		a.observe()
		return pt.WebURLInput
	}, func(value, _ string) { draft.Set(value) })
	currentView := func() *mygo.WebView {
		if pt.WebView != nil && !pt.WebView.IsDestroyed() {
			return pt.WebView
		}
		return nil
	}
	page := func() *mygo.Page {
		if wv := currentView(); wv != nil {
			return wv.Page()
		}
		return nil
	}
	alive := func() bool { return a.panelTab(wid, pt.ID) == pt && a.findWorkspace(wid) != nil }
	action := func(fn func()) func() {
		return onUI(a, func() {
			if alive() {
				fn()
			}
		})
	}
	ui.Watch(func() bool {
		a.observe()
		return alive() && !a.skipDial && a.win != nil && pt.WebURL != "" && pt.WebErr == "" && currentView() == nil
	}, func(ready, _ bool) {
		if ready {
			// A restored tab has a URL but no native view until it is shown.
			c.Post(action(func() { a.ensureWebTabView(wid, pt) }))
		}
	})
	color := func(pick func(themePalette) string) func() style.Color {
		return func() style.Color { a.observe(); return style.Hex(pick(a.palette())) }
	}
	surface := color(func(p themePalette) string { return p.Surface })
	terminalBg := color(func(p themePalette) string { return p.TerminalBg })
	danger := color(func(p themePalette) string { return p.Danger })
	hasError := func() bool { a.observe(); return pt.WebErr != "" }
	view := func() *mygo.WebView {
		a.observe()
		return currentView()
	}
	openExternal := action(func() {
		if !a.skipDial && pt.WebURL != "" {
			_ = mygo.Shell.OpenExternal(pt.WebURL)
		}
	})
	navigate := action(func() { a.navigateWebTab(wid, pt, draft.Peek()) })

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Background(surface)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(5, 8, 5, 8), style.Gap(4), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			nav := func(key string, icon uiIcon, label, tip string, disabled func() bool, fn func()) {
				iconButton(key+pt.ID, icon, 12, 24, 24, label, tip, style.Palette.TextMuted, style.Transparent, false, action(fn)).
					Label(a.localeText(label)).Tooltip(a.localeText(tip)).Disabled(func() bool { a.observe(); return disabled() })
			}
			nav("wv-back-", iconChevronLeft, "后退", "后退", func() bool {
				p := page()
				return p == nil || !p.CanGoBack()
			}, func() {
				if p := page(); p != nil && p.CanGoBack() {
					pt.WebLoading = true
					p.GoBack()
				}
			})
			nav("wv-fwd-", iconChevronRight, "前进", "前进", func() bool {
				p := page()
				return p == nil || !p.CanGoForward()
			}, func() {
				if p := page(); p != nil && p.CanGoForward() {
					pt.WebLoading = true
					p.GoForward()
				}
			})
			nav("wv-reload-", iconRefresh, "刷新页面", "重新加载页面", func() bool {
				return page() == nil && pt.WebURL == ""
			}, func() {
				if p := page(); p != nil && pt.WebErr == "" {
					pt.WebLoading = true
					p.Reload()
				} else {
					a.navigateWebTab(wid, pt, pt.WebURL)
				}
			})
			ui.Show(func() bool { a.observe(); return pt.WebLoading && pt.WebErr == "" }, func() { ui.Spinner() })
			activePort := ui.NewMemo(func() string {
				a.observe()
				if address, err := url.Parse(pt.WebURL); err == nil {
					return address.Port()
				}
				return ""
			})
			ui.For(func() []int {
				a.observe()
				if ws := a.findWorkspace(wid); ws != nil {
					return slices.Clone(ws.Ports[:min(3, len(ws.Ports))])
				}
				return nil
			}, func(port int) int { return port }, func(port int) {
				label := fmt.Sprintf(":%d", port)
				portURL := fmt.Sprintf("http://127.0.0.1:%d", port)
				ui.Button(label).Key(fmt.Sprintf("wv-port-%s-%d", pt.ID, port)).
					Style(style.Height(22), style.Radius(radiusXs), style.FontSize(11), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.Dynamic(func() style.Attr {
						if activePort.Get() != label[1:] {
							return style.Of(style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted))
						}
						return style.Of(style.Background(style.Palette.Accent.Alpha(0.18)), style.TextColor(style.Palette.Accent))
					})).
					Tooltip(func() string { return a.localeText("在当前 Tab 打开 ")() + portURL }).
					OnClick(action(func() { a.navigateWebTab(wid, pt, portURL) }))
			})
			ui.TextInput(draft).Placeholder(a.localeText("输入端口（如 5173）或 http://127.0.0.1:3000…")).
				OnChange(action(func() { pt.WebURLInput = draft.Peek() })).OnSubmit(navigate).
				Key("wv-url-" + pt.ID).Style(style.Grow(1))
			ui.Button(a.localeText("检查")).Key("wv-devtools-"+pt.ID).
				Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
				Disabled(func() bool { return view() == nil }).Tooltip(a.localeText("打开 / 关闭 WebView 开发者工具")).
				OnClick(action(func() {
					if p := page(); p != nil {
						p.ToggleDevTools()
					}
				}))
			iconButton("wv-external-"+pt.ID, iconExternal, 12, 24, 24, "", "", style.Palette.TextMuted, style.Transparent, false, openExternal).
				Label(a.localeText("在浏览器打开")).Tooltip(a.localeText("在系统默认浏览器中打开当前页面")).
				Disabled(func() bool { a.observe(); return pt.WebURL == "" })
		})
		ui.DynamicOn(view, func(wv *mygo.WebView) {
			if wv != nil {
				ui.Watch(func() string { a.observe(); return a.palette().TerminalBg }, func(bg, _ string) {
					if currentView() == wv {
						_ = wv.SetBackgroundColor(bg)
					}
				})
				ui.WebView(wv).Key("wv-surface-"+pt.ID).Style(style.Grow(1), style.Width(style.Fill)).Hidden(hasError)
			}
		})
		ui.Show(hasError, func() {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(10), style.Padding(24)).Children(func() {
				ui.Text(func() string { a.observe(); return pt.WebErr }).Style(style.FontSize(12), style.TextColor(danger))
				ui.PrimaryButton(a.localeText("重新加载")).Key("wv-retry-" + pt.ID).OnClick(navigate)
			})
		})
		ui.Show(func() bool { return view() == nil && !hasError() }, func() {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(24), style.Background(terminalBg)).Children(func() {
				renderUIIcon(iconGlobe, 24, style.Palette.TextMuted)
				ui.Text(func() string { a.observe(); return pt.WebURL }).Style(style.FontSize(12), style.Font(uiMonoFontFamily), style.TextColor(style.Palette.TextMuted))
				ui.Button(a.localeText("在浏览器打开")).Key("wv-open-ext-empty-" + pt.ID).
					Disabled(func() bool { a.observe(); return a.skipDial || pt.WebURL == "" }).OnClick(openExternal)
			})
		})
	})
}
