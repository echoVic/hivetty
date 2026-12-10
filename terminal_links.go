package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// isExternalLink 判断链接是否为外部 URL（http / https / ftp / mailto）。
func isExternalLink(link string) bool {
	low := strings.ToLower(strings.TrimSpace(link))
	return strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "http://") ||
		strings.HasPrefix(low, "ftp://") ||
		strings.HasPrefix(low, "mailto:")
}

func isHTTPOrHTTPS(link string) bool {
	low := strings.ToLower(strings.TrimSpace(link))
	return strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://")
}

// sanitizeTerminalURL 清理终端里识别或 OSC 8 传入的 URL：
// 在第一个非 ASCII 字符（如中文全角标点 `（`，`、`、`→`）、控制字符、反引号 “ ` “、引号或尖括号处截断，
// 并剥除尾部句末标点与未在 URL 内成对出现的右括号 `)` / `]` / `}`。
func sanitizeTerminalURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !isExternalLink(s) {
		return s
	}

	for i, r := range s {
		if r <= 0x20 || r >= 0x7f || r == '"' || r == '\'' || r == '`' || r == '<' || r == '>' || r == '\\' {
			s = s[:i]
			break
		}
	}

	s = trimTrailingURLPunct(s)
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, "mailto:"):
		if strings.TrimSpace(s[len("mailto:"):]) == "" {
			return ""
		}
	default:
		idx := strings.Index(s, "://")
		if idx < 0 || strings.TrimSpace(s[idx+3:]) == "" {
			return ""
		}
	}
	return s
}

func trimTrailingURLPunct(u string) string {
	for len(u) > 0 {
		switch last := u[len(u)-1]; last {
		case '.', ',', ';', ':', '!', '?':
			u = u[:len(u)-1]
			continue
		case ')', ']', '}':
			var open string
			switch last {
			case ')':
				open = "("
			case ']':
				open = "["
			case '}':
				open = "{"
			}
			if strings.Count(u, open) < strings.Count(u, string(last)) {
				u = u[:len(u)-1]
				continue
			}
		}
		return u
	}
	return u
}

// ── MR / PR 链接识别与流式扫描 ─────────────────────────────────────────────

type reviewLink struct {
	Kind   string // "MR" 或 "PR"
	Number int
	Repo   string
	URL    string
	Title  string
	State  string
}

func (r reviewLink) ShortLabel() string {
	if r.Kind == "MR" {
		return fmt.Sprintf("MR !%d", r.Number)
	}
	return fmt.Sprintf("PR #%d", r.Number)
}

var (
	mrLinkRe       = regexp.MustCompile(`^(https?://[^/]+/(.+?)(?:/-)?/merge_requests/(\d+))(?:[/?#].*)?$`)
	prLinkRe       = regexp.MustCompile(`^(https?://[^/]+/(.+?)/(?:pull|pulls|pull-requests)/(\d+))(?:[/?#].*)?$`)
	rawHTTPURLScan = regexp.MustCompile(`https?://[^\s"'<>` + "`" + `\x00-\x1f\x7f-\x{10ffff}]+`)
)

func isMergeRequestURL(u string) bool {
	return mrLinkRe.MatchString(sanitizeTerminalURL(u))
}

func formatReviewLabel(u string, num int) string {
	if isMergeRequestURL(u) {
		return fmt.Sprintf("MR !%d", num)
	}
	return fmt.Sprintf("PR #%d", num)
}

// parseReviewLink 解析 GitLab（含自建实例）MR 与 GitHub / Gitee / Bitbucket PR 链接。
func parseReviewLink(rawURL string) (reviewLink, bool) {
	clean := sanitizeTerminalURL(rawURL)
	if clean == "" {
		return reviewLink{}, false
	}
	if m := mrLinkRe.FindStringSubmatch(clean); len(m) == 4 {
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			return reviewLink{}, false
		}
		repo := strings.TrimSuffix(strings.Trim(m[2], "/"), "/-")
		return reviewLink{
			Kind:   "MR",
			Number: num,
			Repo:   repo,
			URL:    m[1],
		}, true
	}
	if m := prLinkRe.FindStringSubmatch(clean); len(m) == 4 {
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			return reviewLink{}, false
		}
		return reviewLink{
			Kind:   "PR",
			Number: num,
			Repo:   strings.Trim(m[2], "/"),
			URL:    m[1],
		}, true
	}
	return reviewLink{}, false
}

// reviewLinkScanner 在终端二进制输出流中增量识别 MR / PR URL（跨分片、抗 ANSI 控制序列）。
type reviewLinkScanner struct {
	tail    string
	emitted map[string]bool
	lastURL string
	onFound func(reviewLink)
}

func newReviewLinkScanner(onFound func(reviewLink)) *reviewLinkScanner {
	return &reviewLinkScanner{
		emitted: map[string]bool{},
		onFound: onFound,
	}
}

func (s *reviewLinkScanner) Feed(chunk []byte) {
	if s == nil || s.onFound == nil || len(chunk) == 0 {
		return
	}
	text := s.tail + stripANSIForURLScan(chunk)
	s.tail = ""

	matches := rawHTTPURLScan.FindAllStringIndex(text, -1)
	for idx, m := range matches {
		// 若最后一个匹配紧贴 chunk 末尾，先暂存尾部等待后续字节确认边界（避免把 !1711 提前拆成 !17）
		if idx == len(matches)-1 && m[1] == len(text) && m[1]-m[0] < 512 {
			s.tail = text[m[0]:m[1]]
			break
		}
		if ref, ok := parseReviewLink(text[m[0]:m[1]]); ok {
			if !s.emitted[ref.URL] || s.lastURL != ref.URL {
				s.emitted[ref.URL] = true
				s.lastURL = ref.URL
				s.onFound(ref)
			}
		}
	}

	// 若未命中完整 http:// 前缀但结尾正好停在部分协议前（如 "https:/"），也保留极短尾巴以防跨包切割
	if s.tail == "" && len(text) > 0 {
		const maxProto = len("https://")
		tailStart := max(0, len(text)-maxProto)
		suffix := text[tailStart:]
		if idx := strings.LastIndexByte(suffix, 'h'); idx >= 0 {
			cand := suffix[idx:]
			if strings.HasPrefix("https://", cand) || strings.HasPrefix("http://", cand) {
				s.tail = cand
			}
		}
	}
}

func stripANSIForURLScan(chunk []byte) string {
	var b strings.Builder
	b.Grow(len(chunk))
	for i := 0; i < len(chunk); {
		if chunk[i] == 0x1b && i+1 < len(chunk) {
			switch chunk[i+1] {
			case '[':
				j := i + 2
				for j < len(chunk) && chunk[j] >= 0x20 && chunk[j] <= 0x3f {
					j++
				}
				if j < len(chunk) && chunk[j] >= 0x40 && chunk[j] <= 0x7e {
					// SGR 样式保留无缝连接；光标移动类控制符插入空格隔离邻接列文本
					if chunk[j] != 'm' {
						b.WriteByte(' ')
					}
					i = j + 1
					continue
				}
			case ']':
				j := i + 2
				terminated := false
				for j < len(chunk) {
					if chunk[j] == 0x07 {
						j++
						terminated = true
						break
					}
					if chunk[j] == 0x1b && j+1 < len(chunk) && chunk[j+1] == '\\' {
						j += 2
						terminated = true
						break
					}
					j++
				}
				if terminated {
					b.WriteByte(' ')
					i = j
					continue
				}
			}
		}
		if chunk[i] < 0x20 {
			b.WriteByte(' ')
			i++
			continue
		}
		r, sz := utf8.DecodeRune(chunk[i:])
		if r == utf8.RuneError && sz == 1 {
			b.WriteByte(' ')
			i++
			continue
		}
		b.WriteRune(r)
		i += sz
	}
	return b.String()
}

// ── 工作区 MR / PR 状态聚合与交互组件 ───────────────────────────────────────

func (a *app) recordDetectedReviewLink(sid string, ref reviewLink) {
	if sid == "" || ref.URL == "" {
		return
	}
	if a.detectedMRs == nil {
		a.detectedMRs = map[string][]reviewLink{}
	}
	list := a.detectedMRs[sid]
	if len(list) > 0 && list[0].URL == ref.URL {
		return
	}
	filtered := make([]reviewLink, 0, len(list)+1)
	filtered = append(filtered, ref)
	for _, item := range list {
		if item.URL == ref.URL {
			continue
		}
		filtered = append(filtered, item)
		if len(filtered) >= 12 {
			break
		}
	}
	a.detectedMRs[sid] = filtered
}

func (a *app) workspaceReviewLinks(wid string) []reviewLink {
	var out []reviewLink
	seen := map[string]bool{}

	if pr := a.prMap[wid]; pr != nil && pr.URL != "" {
		if ref, ok := parseReviewLink(pr.URL); ok {
			ref.Title = pr.Title
			ref.State = pr.State
			out = append(out, ref)
			seen[ref.URL] = true
		} else if pr.Number > 0 {
			u := sanitizeTerminalURL(pr.URL)
			if u != "" {
				kind := "PR"
				if isMergeRequestURL(u) {
					kind = "MR"
				}
				out = append(out, reviewLink{
					Kind:   kind,
					Number: pr.Number,
					URL:    u,
					Title:  pr.Title,
					State:  pr.State,
				})
				seen[u] = true
			}
		}
	}

	for _, ref := range a.detectedMRs[wid] {
		if seen[ref.URL] {
			continue
		}
		seen[ref.URL] = true
		out = append(out, ref)
	}
	return out
}

func (a *app) workspacePrimaryPR(wid string) *client.PRStatus {
	if pr := a.prMap[wid]; pr != nil && (pr.Number > 0 || pr.URL != "") {
		return pr
	}
	list := a.detectedMRs[wid]
	if len(list) == 0 {
		return nil
	}
	first := list[0]
	return &client.PRStatus{
		Number: first.Number,
		URL:    first.URL,
		State:  "OPEN",
		Title:  first.Title,
	}
}

func (a *app) openReviewMenu(m *ui.Menu, links []reviewLink) {
	if len(links) == 0 {
		return
	}
	primary := links[0]
	lbl := primary.ShortLabel()
	m.Item(tr("在浏览器打开 ") + lbl).OnClick(onUI(a, func() {
		if !a.skipDial {
			_ = mygo.Shell.OpenExternal(primary.URL)
		}
	}))
	m.Item(tr("复制 ") + lbl + tr(" 链接")).OnClick(onUI(a, func() {
		a.copyReviewURL(primary.URL)
	}))
	m.Item(tr("在 Web Tab 打开")).OnClick(onUI(a, func() {
		a.openWebPreview(primary.URL)
	}))
	if len(links) > 1 {
		m.Separator()
		for _, item := range links {
			itemLbl := item.ShortLabel()
			if item.Repo != "" {
				itemLbl += " · " + item.Repo
			}
			m.Item(tr("打开 ") + itemLbl).OnClick(onUI(a, func() {
				if !a.skipDial {
					_ = mygo.Shell.OpenExternal(item.URL)
				}
			}))
		}
	}
}

func (a *app) copyReviewURL(rawURL string) {
	u := sanitizeTerminalURL(rawURL)
	if u == "" {
		return
	}
	ui.Current().WriteClipboardThen(u, func(err error) {
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("复制链接失败"), err)
			} else {
				a.notify(tr("已复制链接: ") + u)
			}
		})
	})
}

func (a *app) paneReviewPill(_ *ui.Theme, wid string, _ []reviewLink) {
	a.ensureSignals()
	reviews := ui.NewMemoFunc(func() []reviewLink {
		a.observe()
		return a.workspaceReviewLinks(wid)
	}, slices.Equal[[]reviewLink])
	accent := ui.NewMemo(func() style.Color {
		a.observe()
		return style.Hex(a.palette().Accent)
	})
	ui.DynamicOn(func() string {
		links := reviews.Get()
		switch len(links) {
		case 0:
			return ""
		case 1:
			return links[0].ShortLabel()
		default:
			return fmt.Sprintf("%s ·%d", links[0].ShortLabel(), len(links))
		}
	}, func(label string) {
		if label == "" {
			return
		}
		sb := ui.SplitButton(label)
		sb.Group.Key("pane-mr-"+wid).Style(
			style.Height(24), style.Radius(radiusSm), style.Background(func() style.Color { return accent.Get().Alpha(0.14) }),
		)
		sb.Button.Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(accent), style.Padding(0, 7)).
			Tooltip(func() string {
				links := reviews.Get()
				if len(links) == 0 {
					return ""
				}
				a.uiLocale.Get()
				primary := links[0]
				tip := primary.URL + tr(" · 点击在浏览器打开")
				if primary.Title != "" {
					tip = primary.Title + " · " + tip
				}
				return tip
			}).OnClick(onUI(a, func() {
			if links := a.workspaceReviewLinks(wid); len(links) > 0 && !a.skipDial {
				_ = mygo.Shell.OpenExternal(links[0].URL)
			}
		}))
		sb.Arrow.Style(style.Padding(0, 4), style.TextColor(accent)).
			Label(func() string {
				a.uiLocale.Get()
				return tr("MR/PR 链接操作")
			}).Tooltip(func() string {
			a.uiLocale.Get()
			return tr("打开、复制或在 WebView 预览")
		}).
			PopoverMenuButton(func(m *ui.Menu) {
				a.uiLocale.Get()
				a.openReviewMenu(m, reviews.Get())
			}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Side: ui.SideBottom, Align: style.End}})
	})
}

func (a *app) renderHoveredLinkPreview(t *ui.Theme, wsDir, rawLink string, isPath bool, at, viewBounds ui.Rect) {
	var badge, displayText string
	var actionHint func() string

	if isPath {
		p, line := parseLinkPathAndLine(rawLink)
		if p == "" {
			p = strings.TrimSpace(rawLink)
		}
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		} else if !filepath.IsAbs(p) && wsDir != "" {
			p = filepath.Join(wsDir, p)
		}
		displayText = a.shortHomePath(p)
		if line > 0 {
			displayText = fmt.Sprintf("%s:%d", displayText, line)
		}
		if isPreviewableFile(p) {
			actionHint = func() string { return tr("⌘点击 预览") }
		} else {
			actionHint = func() string { return tr("⌘点击 打开") }
		}
	} else {
		clean := sanitizeTerminalURL(rawLink)
		if clean == "" {
			clean = strings.TrimSpace(rawLink)
		}
		displayText = clean
		if ref, ok := parseReviewLink(clean); ok {
			badge = ref.ShortLabel()
			actionHint = func() string { return tr("⌘点击 打开") }
		} else {
			actionHint = func() string { return tr("⌘点击 浏览器打开") }
		}
	}

	if displayText == "" {
		return
	}

	// 若当前悬停链接正位于终端左下角底部区域，自动翻到右下角避让
	edge := style.Left(10)
	if viewBounds.H > 0 && at.Y+at.H > viewBounds.H-56 && at.X < viewBounds.W*0.65 {
		edge = style.Right(10)
	}

	ui.DynamicOn(func() themePalette {
		a.observe()
		return a.palette()
	}, func(pal themePalette) {
		ui.Row().Key("term-link-preview").PassThrough(true).Style(
			style.Position(style.Absolute), style.Bottom(8), edge, style.ZIndex(20), style.MaxWidth(540),
			style.Padding(5, 10), style.Gap(7), style.Align(style.Center), style.Radius(radiusMd),
			style.Background(style.Hex(pal.Surface).Alpha(0.95)), style.BorderWidth(1), style.BorderColor(style.Hex(pal.BorderStrong)),
		).Children(func() {
			if badge != "" {
				ui.Row().Style(style.Padding(1, 6), style.Radius(radiusXs), style.Background(style.Hex(pal.Accent).Alpha(0.16)), style.Align(style.Center)).Children(func() {
					ui.Text(badge).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightSemibold)), style.Font(uiMonoFontFamily), style.TextColor(style.Hex(pal.Accent)), style.SingleLine(true))
				})
			} else if isPath {
				renderUIIcon(iconDocText, 12, style.Hex(pal.Accent))
			} else {
				renderUIIcon(iconGlobe, 12, style.Hex(pal.Port))
			}

			ui.Text(displayText).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.TextColor(style.Hex(pal.Text)), style.SingleLine(true), style.Shrink(1))
			ui.Text(func() string {
				a.uiLocale.Get()
				return actionHint()
			}).Style(style.FontSize(10), style.TextColor(t.TextMuted), style.SingleLine(true), style.NoShrink(true))
		})
	})
}
