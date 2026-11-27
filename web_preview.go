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
	if a.webURL != "" {
		return a.webURL
	}
	return "http://127.0.0.1:3000"
}

func (a *app) openWebPreview(rawURL string) {
	u := normalizePreviewURL(rawURL)
	if u == "" && strings.TrimSpace(rawURL) != "" {
		a.webErr = "仅支持 http:// 或 https:// 本地/网页地址"
		a.webOpen = true
		a.diffOpen = false
		return
	}
	if u == "" {
		u = a.defaultWebPreviewURL()
	}
	a.webURL = u
	a.webURLInput = u
	a.webErr = ""
	a.webOpen = true
	a.diffOpen = false

	if a.skipDial || a.win == nil {
		return
	}
	if a.webView == nil || a.webView.IsDestroyed() {
		wv, err := a.win.NewWebView(mygo.WebViewOptions{
			URL:             u,
			BackgroundColor: a.palette().TerminalBg,
			Page:            mygo.PageOptions{Untrusted: true},
		})
		if err != nil {
			a.webErr = "创建内嵌 WebView 失败：" + err.Error()
			return
		}
		wv.Page().OnDidNavigate(func(navURL string) {
			a.update(func() {
				if navURL != "" && !strings.HasPrefix(navURL, "about:") {
					a.webURL = navURL
					a.webURLInput = navURL
				}
			})
		})
		a.webView = wv
		return
	}
	if err := a.webView.Page().LoadURL(u); err != nil {
		a.webErr = "加载页面失败：" + err.Error()
	}
}

func (a *app) webPreviewDrawer(c *ui.Context, t *ui.Theme, s *client.Workspace) {
	pal := a.palette()
	ui.Column(c).FillHeight().Background(ui.Hex(pal.Surface)).
		BorderWidth(0, 0, 0, 1).BorderColor(t.Border).Children(func() {
		// 抽屉头（38px 与终端标签栏齐平）
		ui.Row(c).FillWidth().Height(titleBarHeight).Padding(0, 10, 0, 12).Gap(6).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().Children(func() {
			renderUIIcon(c, iconGlobe, 13, ui.Hex(pal.Accent))
			ui.Text(c, "Web 预览").FontSize(13).FontWeight(uiWeightSemibold).Shrink(0)
			if s != nil && len(s.Ports) > 0 {
				limit := min(3, len(s.Ports))
				for i := 0; i < limit; i++ {
					port := s.Ports[i]
					lbl := fmt.Sprintf(":%d", port)
					portURL := fmt.Sprintf("http://127.0.0.1:%d", port)
					active := strings.Contains(a.webURL, lbl)
					pBg := ui.Transparent
					pFg := t.TextMuted
					if active {
						pBg = ui.Hex(pal.Accent).Alpha(0.18)
						pFg = ui.Hex(pal.Accent)
					}
					ui.Button(c.Key(fmt.Sprintf("wv-port-%d", port)), lbl).Height(22).Radius(radiusXs).
						FontSize(11).Font(uiMonoFontFamily).FontFeatures("tnum").
						Background(pBg).TextColor(pFg).Tooltip("切换到 " + portURL).
						OnClick(func() { a.openWebPreview(portURL) })
				}
			}
			ui.Spacer(c)
			iconButton(c, "wv-external", iconExternal, 12, 24, 24, "在浏览器打开", "在系统默认浏览器中打开当前页面",
				t.TextMuted, ui.Transparent, a.webURL == "", func() {
					if !a.skipDial && a.webURL != "" {
						_ = mygo.Shell.OpenExternal(a.webURL)
					}
				})
			iconButton(c, "wv-close", iconClose, 12, 24, 24, "关闭 Web 预览", "收起右侧 WebView 预览",
				t.TextMuted, ui.Transparent, false, func() { a.webOpen = false })
		})

		// 导航与地址栏
		hasPage := a.webView != nil && !a.webView.IsDestroyed()
		canBack, canFwd := false, false
		if hasPage {
			canBack = a.webView.Page().CanGoBack()
			canFwd = a.webView.Page().CanGoForward()
		}
		ui.Row(c).FillWidth().Padding(6, 8, 6, 8).Gap(4).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			iconButton(c, "wv-back", iconChevronLeft, 12, 24, 24, "后退", "后退",
				t.TextMuted, ui.Transparent, !canBack, func() {
					if hasPage {
						a.webView.Page().GoBack()
					}
				})
			iconButton(c, "wv-fwd", iconChevronRight, 12, 24, 24, "前进", "前进",
				t.TextMuted, ui.Transparent, !canFwd, func() {
					if hasPage {
						a.webView.Page().GoForward()
					}
				})
			iconButton(c, "wv-reload", iconRefresh, 12, 24, 24, "刷新页面", "重新加载页面",
				t.TextMuted, ui.Transparent, !hasPage && a.webURL == "", func() {
					if hasPage {
						a.webView.Page().Reload()
					} else {
						a.openWebPreview(a.webURL)
					}
				})
			in := ui.TextInput(c.Key("wv-url"), &a.webURLInput).
				Placeholder("输入端口（如 5173）或 http://127.0.0.1:3000…").Grow(1)
			if in.Submitted() {
				a.openWebPreview(a.webURLInput)
			}
			ui.Button(c.Key("wv-devtools"), "检查").Height(24).Radius(radiusSm).FontSize(11).
				Disabled(!hasPage).Tooltip("打开 / 关闭 WebView 开发者工具").
				OnClick(func() {
					if hasPage {
						a.webView.Page().ToggleDevTools()
					}
				})
		})

		// 主页面区域
		if a.webErr != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Padding(24).Children(func() {
				ui.Text(c, a.webErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
				ui.PrimaryButton(c.Key("wv-retry"), "重新加载").OnClick(func() {
					a.openWebPreview(a.webURL)
				})
			})
			return
		}
		if hasPage {
			ui.WebView(c.Key("wv-surface"), a.webView).Grow(1).FillWidth()
			return
		}
		ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(24).Background(ui.Hex(pal.TerminalBg)).Children(func() {
			renderUIIcon(c, iconGlobe, 24, t.TextMuted)
			ui.Text(c, a.webURL).FontSize(12).Font(uiMonoFontFamily).TextColor(t.TextMuted)
			ui.Button(c.Key("wv-open-ext-empty"), "在浏览器打开").Disabled(a.skipDial).OnClick(func() {
				if !a.skipDial && a.webURL != "" {
					_ = mygo.Shell.OpenExternal(a.webURL)
				}
			})
		})
	})
}
