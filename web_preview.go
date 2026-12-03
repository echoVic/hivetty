package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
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
	if s := a.findWorkspace(wid); s != nil {
		a.selID = s.ID
	}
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
			ID:     a.nextPanelTabID(panelTabWeb),
			Kind:   panelTabWeb,
			Title:  "Web",
			WebErr: tr("仅支持 http:// 或 https:// 本地/网页地址"),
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
	if pt == nil || pt.Kind != panelTabWeb || pt.WebURL == "" || pt.WebErr != "" || a.skipDial || a.win == nil {
		return
	}
	if pt.WebView != nil && !pt.WebView.IsDestroyed() {
		return
	}
	tabID := pt.ID
	u := pt.WebURL
	wv, err := a.win.NewWebView(mygo.WebViewOptions{
		URL:             u,
		BackgroundColor: a.palette().TerminalBg,
		Page:            mygo.PageOptions{Untrusted: true},
	})
	if err != nil {
		pt.WebErr = tr("创建内嵌 WebView 失败：") + err.Error()
		return
	}
	wv.Page().OnDidNavigate(func(navURL string) {
		a.update(func() {
			cur := a.panelTab(wid, tabID)
			if cur == nil {
				return
			}
			if navURL != "" && !strings.HasPrefix(navURL, "about:") {
				cur.WebURL = navURL
				cur.WebURLInput = navURL
				cur.Title = webTabTitle(navURL)
				a.saveLayoutIfChanged()
			}
		})
	})
	pt.WebView = wv
}

func (a *app) navigateWebTab(wid string, pt *panelTab, rawURL string) {
	if pt == nil || pt.Kind != panelTabWeb {
		return
	}
	u := normalizePreviewURL(rawURL)
	if u == "" {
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
	if err := pt.WebView.Page().LoadURL(u); err != nil {
		pt.WebErr = tr("加载页面失败：") + err.Error()
	}
}

func (a *app) webPanelBody(c *ui.Context, t *ui.Theme, s *client.Workspace, pt *panelTab) {
	if pt == nil {
		return
	}
	a.ensureWebTabView(s.ID, pt)

	pal := a.palette()
	hasPage := pt.WebView != nil && !pt.WebView.IsDestroyed()
	canBack, canFwd := false, false
	if hasPage {
		canBack = pt.WebView.Page().CanGoBack()
		canFwd = pt.WebView.Page().CanGoForward()
	}

	ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(pal.Surface)).Children(func() {
		// 导航与端口快捷栏
		ui.Row(c).FillWidth().Padding(5, 8, 5, 8).Gap(4).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			iconButton(c, "wv-back-"+pt.ID, iconChevronLeft, 12, 24, 24, tr("后退"), tr("后退"),
				t.TextMuted, ui.Transparent, !canBack, func() {
					if hasPage {
						pt.WebView.Page().GoBack()
					}
				})
			iconButton(c, "wv-fwd-"+pt.ID, iconChevronRight, 12, 24, 24, tr("前进"), tr("前进"),
				t.TextMuted, ui.Transparent, !canFwd, func() {
					if hasPage {
						pt.WebView.Page().GoForward()
					}
				})
			iconButton(c, "wv-reload-"+pt.ID, iconRefresh, 12, 24, 24, tr("刷新页面"), tr("重新加载页面"),
				t.TextMuted, ui.Transparent, !hasPage && pt.WebURL == "", func() {
					if hasPage {
						pt.WebView.Page().Reload()
					} else {
						a.navigateWebTab(s.ID, pt, pt.WebURL)
					}
				})

			if len(s.Ports) > 0 {
				limit := min(3, len(s.Ports))
				for i := 0; i < limit; i++ {
					port := s.Ports[i]
					lbl := fmt.Sprintf(":%d", port)
					portURL := fmt.Sprintf("http://127.0.0.1:%d", port)
					active := strings.Contains(pt.WebURL, lbl)
					pBg := ui.Transparent
					pFg := t.TextMuted
					if active {
						pBg = ui.Hex(pal.Accent).Alpha(0.18)
						pFg = ui.Hex(pal.Accent)
					}
					ui.Button(c.Key(fmt.Sprintf("wv-port-%s-%d", pt.ID, port)), lbl).Height(22).Radius(radiusXs).
						FontSize(11).Font(uiMonoFontFamily).FontFeatures("tnum").
						Background(pBg).TextColor(pFg).Tooltip(tr("在当前 Tab 打开 ") + portURL).
						OnClick(func() { a.navigateWebTab(s.ID, pt, portURL) })
				}
			}

			in := ui.TextInput(c.Key("wv-url-"+pt.ID), &pt.WebURLInput).
				Placeholder(tr("输入端口（如 5173）或 http://127.0.0.1:3000…")).Grow(1)
			if in.Submitted() {
				a.navigateWebTab(s.ID, pt, pt.WebURLInput)
			}

			ui.Button(c.Key("wv-devtools-"+pt.ID), tr("检查")).Height(24).Radius(radiusSm).FontSize(11).
				Disabled(!hasPage).Tooltip(tr("打开 / 关闭 WebView 开发者工具")).
				OnClick(func() {
					if hasPage {
						pt.WebView.Page().ToggleDevTools()
					}
				})
			iconButton(c, "wv-external-"+pt.ID, iconExternal, 12, 24, 24, tr("在浏览器打开"), tr("在系统默认浏览器中打开当前页面"),
				t.TextMuted, ui.Transparent, pt.WebURL == "", func() {
					if !a.skipDial && pt.WebURL != "" {
						_ = mygo.Shell.OpenExternal(pt.WebURL)
					}
				})
		})

		// 主页面区域
		if pt.WebErr != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Padding(24).Children(func() {
				ui.Text(c, pt.WebErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
				ui.PrimaryButton(c.Key("wv-retry-"+pt.ID), tr("重新加载")).OnClick(func() {
					a.navigateWebTab(s.ID, pt, pt.WebURLInput)
				})
			})
			return
		}
		if hasPage {
			ui.WebView(c.Key("wv-surface-"+pt.ID), pt.WebView).Grow(1).FillWidth()
			return
		}
		ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(24).Background(ui.Hex(pal.TerminalBg)).Children(func() {
			renderUIIcon(c, iconGlobe, 24, t.TextMuted)
			ui.Text(c, pt.WebURL).FontSize(12).Font(uiMonoFontFamily).TextColor(t.TextMuted)
			ui.Button(c.Key("wv-open-ext-empty-"+pt.ID), tr("在浏览器打开")).Disabled(a.skipDial).OnClick(func() {
				if !a.skipDial && pt.WebURL != "" {
					_ = mygo.Shell.OpenExternal(pt.WebURL)
				}
			})
		})
	})
}
