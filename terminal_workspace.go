package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"agentor/client"
)

// termEntry 持有单个后台 PTY 的前端 Terminal 渲染实例与 WebSocket 连接，
// 按 sid/tid 缓存，切会话或切 Tab 时不中断渲染与 scrollback。
type termEntry struct {
	key        string
	sid        string
	tid        string
	gen        int
	term       *terminal.Terminal
	conn       *wsConn
	connecting bool
	err        string
	exited     bool
	exitCode   int
	liveTitle  string
}

// sessionUI 保存每个会话在前端的终端视图状态（选中 Tab、分屏模式与比例）。
type sessionUI struct {
	activeTID   string
	splitMode   int     // 0=单屏, 1=左右分屏, 2=上下分屏
	splitTID    string  // 第二窗格展示的终端 ID
	splitPct    float32 // 主窗格占比（0..100）
	focusedPane int     // 0=主窗格, 1=副窗格
}

func (a *app) sessionViewState(s *client.Session) *sessionUI {
	if a.sessionUIs == nil {
		a.sessionUIs = map[string]*sessionUI{}
	}
	su, ok := a.sessionUIs[s.ID]
	if !ok {
		su = &sessionUI{splitPct: 50}
		a.sessionUIs[s.ID] = su
	}
	if su.splitPct <= 0 || su.splitPct >= 100 {
		su.splitPct = 50
	}
	if len(s.Terminals) > 0 {
		if !hasTerminalID(s.Terminals, su.activeTID) {
			su.activeTID = s.Terminals[0].ID
		}
		if su.splitMode != 0 {
			if len(s.Terminals) < 2 {
				su.splitMode = 0
				su.focusedPane = 0
				su.splitTID = ""
			} else if !hasTerminalID(s.Terminals, su.splitTID) || su.splitTID == su.activeTID {
				su.splitTID = pickSecondTerminalID(s.Terminals, su.activeTID)
			}
		}
	}
	return su
}

func hasTerminalID(terms []client.SessionTerminal, tid string) bool {
	if tid == "" {
		return false
	}
	for _, t := range terms {
		if t.ID == tid {
			return true
		}
	}
	return false
}

func pickSecondTerminalID(terms []client.SessionTerminal, first string) string {
	for _, t := range terms {
		if t.ID != first {
			return t.ID
		}
	}
	return first
}

func termKey(sid, tid string) string { return sid + "/" + tid }

func (a *app) findTerminal(s *client.Session, tid string) *client.SessionTerminal {
	for i := range s.Terminals {
		if s.Terminals[i].ID == tid {
			return &s.Terminals[i]
		}
	}
	if len(s.Terminals) > 0 {
		return &s.Terminals[0]
	}
	return nil
}

// ensureTermEntry 返回并按需异步建立指定终端的 WS 连接。
// 当服务端主终端重启导致 Gen 递增时，自动丢弃旧连接并重连新 PTY。
func (a *app) ensureTermEntry(s *client.Session, tm *client.SessionTerminal) *termEntry {
	if tm == nil {
		return nil
	}
	if a.termViews == nil {
		a.termViews = map[string]*termEntry{}
	}
	key := termKey(s.ID, tm.ID)
	e, ok := a.termViews[key]
	if ok && e.gen != tm.Gen {
		a.closeTermEntry(key)
		ok = false
	}
	if !ok {
		e = &termEntry{key: key, sid: s.ID, tid: tm.ID, gen: tm.Gen}
		a.termViews[key] = e
	}
	if e.term == nil && !e.connecting && e.err == "" && !a.skipDial && a.connOK {
		a.dialTermEntry(e, s.Dir)
	}
	return e
}

func (a *app) dialTermEntry(e *termEntry, sessionDir string) {
	e.connecting = true
	e.err = ""
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	base := a.cli.Base
	sid, tid, key, gen := e.sid, e.tid, e.key, e.gen

	go func() {
		conn, err := newWSConnContext(parent, base, sid, tid)
		if err != nil {
			a.update(func() {
				cur, ok := a.termViews[key]
				if !ok || cur.gen != gen {
					return
				}
				cur.connecting = false
				cur.err = err.Error()
			})
			return
		}
		term, err := terminal.New(terminal.Options{
			Conn:             conn,
			NoExitMessage:    true,
			ShellIntegration: true,
			Font:             a.terminalFont(),
			Padding:          terminal.Padding{X: 10, Y: 8},
			PaddingColor:     terminal.PaddingExtend,
			Theme:            parallelTerminalTheme(),
			OnTitle: func(title string) {
				title = strings.TrimSpace(title)
				a.update(func() {
					if cur, ok := a.termViews[key]; ok && cur.gen == gen {
						cur.liveTitle = title
					}
				})
			},
			OnNotify: func(title, body string) {
				msg := strings.TrimSpace(title)
				if b := strings.TrimSpace(body); b != "" {
					if msg != "" {
						msg += "：" + b
					} else {
						msg = b
					}
				}
				if msg != "" {
					a.update(func() { a.notify(msg) })
				}
			},
			OnZoom: func(z terminal.Zoom) bool {
				a.applyTermZoom(z)
				return true
			},
			OnExit: func(code int) {
				a.update(func() {
					cur, ok := a.termViews[key]
					if !ok || cur.gen != gen {
						return
					}
					cur.exited = true
					if cur.conn != nil {
						if ec, has := cur.conn.ExitCode(); has {
							code = ec
						}
					}
					cur.exitCode = code
				})
				go func() {
					if s, gErr := a.cli.GetSession(sid); gErr == nil {
						a.update(func() { a.upsertSession(s) })
					}
				}()
			},
			OnSearch: func(st terminal.SearchStatus) {
				if cur := a.activeTerminal(); cur != nil && a.termViews[key] != nil && a.termViews[key].term == cur {
					a.onTerminalSearch(st)
				}
			},
			OpenLink: func(link string) bool {
				dir := sessionDir
				if cur := a.termViews[key]; cur != nil && cur.term != nil {
					if d := cur.term.Dir(); d != "" {
						dir = d
					}
				}
				return openTerminalLink(link, dir)
			},
		})
		if err != nil {
			_ = conn.Close()
			a.update(func() {
				cur, ok := a.termViews[key]
				if !ok || cur.gen != gen {
					return
				}
				cur.connecting = false
				cur.err = err.Error()
			})
			return
		}
		a.update(func() {
			cur, ok := a.termViews[key]
			if !ok || cur.gen != gen {
				term.Close()
				_ = conn.Close()
				return
			}
			cur.connecting = false
			cur.conn = conn
			cur.term = term
		})
	}()
}

// openTerminalLink 让 ⌘+点击 终端里的文件路径直接用系统默认应用打开；URL 交给默认处理器。
func openTerminalLink(link, sessionDir string) bool {
	if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "mailto:") {
		return false
	}
	p := cleanLinkPath(link)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	} else if !filepath.IsAbs(p) && sessionDir != "" {
		p = filepath.Join(sessionDir, p)
	}
	if _, err := os.Stat(p); err != nil {
		return false
	}
	return mygo.Shell.OpenPath(p) == nil
}

// cleanLinkPath 剥除 path:line:col、path#L12C3 或 path(12,3) 中的行列后缀。
func cleanLinkPath(link string) string {
	s := strings.TrimSpace(link)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "#L"); i > 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "("); i > 0 && strings.HasSuffix(s, ")") {
		inner := s[i+1 : len(s)-1]
		if isDigitsAndCommas(inner) {
			s = s[:i]
		}
	}
	for range 2 {
		i := strings.LastIndexByte(s, ':')
		if i <= 0 {
			break
		}
		if isAllDigits(s[i+1:]) {
			s = s[:i]
		} else {
			break
		}
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func isDigitsAndCommas(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) && r != ',' && r != ' ' {
			return false
		}
	}
	return true
}

func (a *app) closeTermEntry(key string) {
	e, ok := a.termViews[key]
	if !ok {
		return
	}
	delete(a.termViews, key)
	if e.term != nil {
		e.term.Close()
	}
	if e.conn != nil {
		_ = e.conn.Close()
	}
}

func (a *app) closeSessionTermEntries(sid string) {
	prefix := sid + "/"
	for k := range a.termViews {
		if strings.HasPrefix(k, prefix) {
			a.closeTermEntry(k)
		}
	}
}

func (a *app) focusMainTerminal(sid string) {
	s := a.findSession(sid)
	if s == nil || len(s.Terminals) == 0 {
		return
	}
	su := a.sessionViewState(s)
	su.focusedPane = 0
	su.activeTID = s.Terminals[0].ID
}

// activeTerminal 返回当前聚焦窗格对应的 Terminal 实例。
func (a *app) activeTerminal() *terminal.Terminal {
	s := a.selSession()
	if s == nil {
		return nil
	}
	su := a.sessionViewState(s)
	tid := su.activeTID
	if su.splitMode != 0 && su.focusedPane == 1 && su.splitTID != "" {
		tid = su.splitTID
	}
	if e := a.termViews[termKey(s.ID, tid)]; e != nil {
		return e.term
	}
	return nil
}

// ── 终端动作（开新 shell、关 Tab、分屏、重启）──

func (a *app) addShellTab(sid string) {
	if sid == "" {
		return
	}
	go func() {
		tm, err := a.cli.AddTerminal(sid, "shell", "shell")
		if err != nil {
			a.update(func() { a.notifyErr("新建终端失败", err) })
			return
		}
		s, gErr := a.cli.GetSession(sid)
		a.update(func() {
			if gErr == nil {
				a.upsertSession(s)
			}
			if cur := a.findSession(sid); cur != nil {
				su := a.sessionViewState(cur)
				if su.splitMode != 0 && su.focusedPane == 1 {
					su.splitTID = tm.ID
				} else {
					su.activeTID = tm.ID
				}
			}
		})
	}()
}

func (a *app) closeTerminalTab(sid, tid string) {
	if sid == "" || tid == "" || tid == "agent" {
		return
	}
	go func() {
		if err := a.cli.CloseTerminal(sid, tid); err != nil {
			a.update(func() { a.notifyErr("关闭终端失败", err) })
			return
		}
		s, gErr := a.cli.GetSession(sid)
		a.update(func() {
			a.closeTermEntry(termKey(sid, tid))
			if gErr == nil {
				a.upsertSession(s)
			}
		})
	}()
}

func (a *app) toggleSplit(mode int) {
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
	if su.splitMode == mode {
		su.splitMode = 0
		su.focusedPane = 0
		return
	}
	su.splitMode = mode
	if len(s.Terminals) >= 2 {
		if su.splitTID == "" || su.splitTID == su.activeTID || !hasTerminalID(s.Terminals, su.splitTID) {
			su.splitTID = pickSecondTerminalID(s.Terminals, su.activeTID)
		}
		return
	}
	// 当前只有 1 个终端时，自动开一个伴随 shell 作为第二窗格。
	sid := s.ID
	go func() {
		tm, err := a.cli.AddTerminal(sid, "shell", "shell")
		if err != nil {
			a.update(func() { a.notifyErr("分屏创建终端失败", err) })
			return
		}
		updated, gErr := a.cli.GetSession(sid)
		a.update(func() {
			if gErr == nil {
				a.upsertSession(updated)
			}
			if cur := a.findSession(sid); cur != nil {
				csu := a.sessionViewState(cur)
				csu.splitTID = tm.ID
			}
		})
	}()
}

func (a *app) restartSessionMain(sid string) {
	a.act("已重启主终端", "重启 ", func() error {
		updated, err := a.cli.RestartSession(sid)
		if err != nil {
			return err
		}
		a.update(func() {
			a.upsertSession(updated)
			a.invalidateDiff(sid)
		})
		return nil
	})
}

func (a *app) reopenShellTab(sid, oldTID string) {
	if sid == "" {
		return
	}
	go func() {
		tm, err := a.cli.AddTerminal(sid, "shell", "shell")
		if err != nil {
			a.update(func() { a.notifyErr("重新打开终端失败", err) })
			return
		}
		if oldTID != "" && oldTID != "agent" {
			_ = a.cli.CloseTerminal(sid, oldTID)
		}
		s, gErr := a.cli.GetSession(sid)
		a.update(func() {
			a.closeTermEntry(termKey(sid, oldTID))
			if gErr == nil {
				a.upsertSession(s)
			}
			if cur := a.findSession(sid); cur != nil {
				su := a.sessionViewState(cur)
				if su.splitMode != 0 && su.splitTID == oldTID {
					su.splitTID = tm.ID
				} else {
					su.activeTID = tm.ID
				}
			}
		})
	}()
}

// closeActivePaneOrTab 关闭当前分屏或辅助终端标签页（主终端标签页不会被误删）。
func (a *app) closeActivePaneOrTab() {
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
	if su.splitMode != 0 {
		targetTID := su.activeTID
		otherTID := su.splitTID
		if su.focusedPane == 1 {
			targetTID = su.splitTID
			otherTID = su.activeTID
		}
		su.splitMode = 0
		su.focusedPane = 0
		su.splitTID = ""
		if otherTID != "" && otherTID != targetTID {
			su.activeTID = otherTID
		}
		if targetTID != "" && targetTID != "agent" {
			a.closeTerminalTab(s.ID, targetTID)
		}
		return
	}
	if su.activeTID != "" && su.activeTID != "agent" {
		a.closeTerminalTab(s.ID, su.activeTID)
	}
}

func (a *app) switchTabDelta(delta int) {
	s := a.selSession()
	if s == nil || len(s.Terminals) <= 1 {
		return
	}
	su := a.sessionViewState(s)
	target := &su.activeTID
	if su.splitMode != 0 && su.focusedPane == 1 {
		target = &su.splitTID
	}
	idx := 0
	for i, tm := range s.Terminals {
		if tm.ID == *target {
			idx = i
			break
		}
	}
	n := len(s.Terminals)
	next := (idx + delta%n + n) % n
	*target = s.Terminals[next].ID
}

func (a *app) toggleSplitFocus() {
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
	if su.splitMode == 0 {
		return
	}
	if su.focusedPane == 0 {
		su.focusedPane = 1
	} else {
		su.focusedPane = 0
	}
}

const (
	defaultTermFontSize = float32(13)
	minTermFontSize     = float32(9)
	maxTermFontSize     = float32(28)
)

func (a *app) currentTermFontSize() float32 {
	if a.termFontSize >= minTermFontSize && a.termFontSize <= maxTermFontSize {
		return a.termFontSize
	}
	return defaultTermFontSize
}

func (a *app) terminalFont() terminal.Font {
	return terminal.Font{
		Size:       a.currentTermFontSize(),
		LineHeight: 1.18,
		Thicken:    true,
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
	f := a.terminalFont()
	for _, entry := range a.termViews {
		if entry != nil && entry.term != nil {
			entry.term.SetFont(f)
		}
	}
}

var claudeResumeRe = regexp.MustCompile(`claude\s+--resume\s+[A-Za-z0-9_-]+`)

func extractClaudeResumeCmd(text string) string {
	matches := claudeResumeRe.FindAllString(text, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.Join(strings.Fields(matches[len(matches)-1]), " ")
}

func shortenTabTitle(title string, maxRunes int) string {
	title = strings.TrimSpace(title)
	if title == "" || maxRunes <= 1 {
		return title
	}
	rs := []rune(title)
	if len(rs) <= maxRunes {
		return title
	}
	return string(rs[:maxRunes-1]) + "…"
}

// ── 终端工作区视图 ──

func (a *app) terminalWorkspace(c *ui.Context, t *ui.Theme, s *client.Session) {
	su := a.sessionViewState(s)

	ui.Column(c).Fill().Background(ui.Hex(tkTerminalBg)).Children(func() {
		a.terminalHeaderBar(c, t, s, su)
		a.terminalFindBar(c, a.activeTerminal())

		if len(s.Terminals) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, "会话暂无终端").TextColor(t.TextMuted)
			})
			return
		}

		if su.splitMode == 0 {
			tm := a.findTerminal(s, su.activeTID)
			a.renderTermPane(c, t, s, tm, 0, false)
			return
		}

		tm0 := a.findTerminal(s, su.activeTID)
		tm1 := a.findTerminal(s, su.splitTID)
		pane0 := func() { a.renderTermPane(c, t, s, tm0, 0, true) }
		pane1 := func() { a.renderTermPane(c, t, s, tm1, 1, true) }

		if su.splitMode == 2 {
			ui.SplitVerticalPercent(c.Key("term-split-v-"+s.ID), &su.splitPct, pane0, pane1).
				SplitReset(50).Grow(1).FillWidth()
		} else {
			ui.SplitPercent(c.Key("term-split-h-"+s.ID), &su.splitPct, pane0, pane1).
				SplitReset(50).Grow(1).FillWidth()
		}
	})
}

func (a *app) terminalHeaderBar(c *ui.Context, t *ui.Theme, s *client.Session, su *sessionUI) {
	ui.Row(c).FillWidth().Height(36).Padding(0, 10, 0, 10).Gap(6).AlignItems(ui.Center).
		Background(ui.Hex(tkSurface)).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
		// 多终端 Tab（ui.TabsBase）
		if len(s.Terminals) > 0 {
			activeIdx := 0
			targetID := su.activeTID
			if su.splitMode != 0 && su.focusedPane == 1 && su.splitTID != "" {
				targetID = su.splitTID
			}
			for i, tm := range s.Terminals {
				if tm.ID == targetID {
					activeIdx = i
					break
				}
			}
			prevIdx := activeIdx
			tabs := ui.TabsBase(c.Key("term-tabs-"+s.ID), &activeIdx, len(s.Terminals))
			tabs.List.Gap(4).AlignItems(ui.Center).Children(func() {
				for i, tm := range s.Terminals {
					tm := tm
					glyph := "❯"
					if tm.Role == "agent" {
						glyph = "✳"
					}
					title := tm.Title
					if title == "" {
						title = tm.Role
					}
					alive := tm.Alive
					tipTitle := ""
					if entry := a.termViews[termKey(s.ID, tm.ID)]; entry != nil {
						if entry.exited {
							alive = false
						}
						if entry.liveTitle != "" {
							tipTitle = entry.liveTitle
							if tm.Title == "" || tm.Title == "shell" {
								title = shortenTabTitle(entry.liveTitle, 22)
							}
						}
					}
					tab := tabs.Tab(i).Padding(3, 8, 3, 8).Radius(6).Gap(5).AlignItems(ui.Center)
					if tipTitle != "" && tipTitle != title {
						tab.Tooltip(tipTitle)
					}
					if i == prevIdx {
						tab.Background(ui.Hex(tkSurfaceHov)).Border(1, ui.Hex(tkBorderStrong))
					}
					tab.Children(func() {
						dotCol := ui.Hex(tkSuccess)
						if !alive {
							dotCol = ui.Hex(tkMuted)
						}
						ui.Text(c, glyph).FontSize(11).TextColor(dotCol)
						ui.Text(c, title).FontSize(12).SingleLine()
						if tm.ID != "agent" {
							ui.Button(c.Key("close-tab-"+tm.ID), "×").Size(16, 16).Radius(4).FontSize(11).
								Label("关闭终端 "+title).
								OnClick(func() { a.closeTerminalTab(s.ID, tm.ID) })
						}
					})
				}
			})
			if tabs.List.Changed() && activeIdx >= 0 && activeIdx < len(s.Terminals) {
				chosen := s.Terminals[activeIdx].ID
				if su.splitMode != 0 && su.focusedPane == 1 {
					su.splitTID = chosen
				} else {
					su.activeTID = chosen
				}
			}
		}

		ui.Button(c.Key("add-term-tab"), "＋").Size(24, 24).Radius(5).FontSize(13).
			Label("新建终端标签页").Tooltip("在当前目录新开 Shell 终端 ⌘T").
			OnClick(func() { a.addShellTab(s.ID) })

		ui.Spacer(c)

		// 当前目录 / 分支轻提示
		dirHint := s.Branch
		if dirHint == "" {
			dirHint = filepath.Base(s.Dir)
		}
		ui.Text(c, dirHint).FontSize(11).Font("monospace").TextColor(t.TextMuted).Tooltip(s.Dir)

		// 分屏按钮（左右 ◫ / 上下 ⬓）
		hBg := ui.Transparent
		if su.splitMode == 1 {
			hBg = ui.Hex(tkAccent).Alpha(0.18)
		}
		ui.Button(c.Key("split-h-btn"), "◫").Size(24, 24).Radius(5).FontSize(12).
			Background(hBg).Label("左右分屏").Tooltip("左右分屏 ⌘\\").
			OnClick(func() { a.toggleSplit(1) })

		vBg := ui.Transparent
		if su.splitMode == 2 {
			vBg = ui.Hex(tkAccent).Alpha(0.18)
		}
		ui.Button(c.Key("split-v-btn"), "⬓").Size(24, 24).Radius(5).FontSize(12).
			Background(vBg).Label("上下分屏").Tooltip("上下分屏 ⇧⌘\\").
			OnClick(func() { a.toggleSplit(2) })

		if !s.Alive {
			ui.Button(c.Key("restart-main-btn"), "↻ 重启").Height(24).Radius(5).FontSize(11).
				Tooltip("主终端已退出，重新拉起（epoch +1）").
				OnClick(func() { a.restartSessionMain(s.ID) })
		}

		ui.Button(c.Key("term-find-btn"), "查找").Height(24).Radius(5).FontSize(11).
			Disabled(a.activeTerminal() == nil).Tooltip("在当前终端查找 ⌘F").
			OnClick(func() { a.termFinding = true })
	})
}

func (a *app) renderTermPane(c *ui.Context, t *ui.Theme, s *client.Session, tm *client.SessionTerminal, paneIdx int, showPaneBar bool) {
	if tm == nil {
		return
	}
	su := a.sessionViewState(s)
	entry := a.ensureTermEntry(s, tm)

	col := ui.Column(c.Key(fmt.Sprintf("pane-%s-%d", s.ID, paneIdx))).Fill().Background(ui.Hex(tkTerminalBg))
	if showPaneBar && su.focusedPane == paneIdx {
		col.BorderWidth(2, 0, 0, 0).BorderColor(ui.Hex(tkAccent))
	}
	if col.PressedInside() {
		su.focusedPane = paneIdx
	}

	col.Children(func() {
		if showPaneBar {
			ui.Row(c).FillWidth().Height(24).Padding(0, 8, 0, 8).Gap(6).AlignItems(ui.Center).
				Background(ui.Hex(tkSurface)).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
				label := tm.Title
				if label == "" {
					label = tm.Role
				}
				ui.PopoverMenuButton(c.Key(fmt.Sprintf("pane-pick-%s-%d", s.ID, paneIdx)), label, func(m *ui.Menu) {
					for _, cand := range s.Terminals {
						cand := cand
						cLabel := cand.Title
						if cLabel == "" {
							cLabel = cand.Role
						}
						if m.Item(cLabel).Radio(cand.ID == tm.ID).Chosen() {
							if paneIdx == 0 {
								su.activeTID = cand.ID
							} else {
								su.splitTID = cand.ID
							}
						}
					}
				}).Height(20).FontSize(11)
				ui.Spacer(c)
				if paneIdx == 1 {
					ui.Button(c.Key("pane-unsplit"), "✕").Size(18, 18).Radius(4).FontSize(10).
						Label("关闭分屏").Tooltip("关闭副窗格").
						OnClick(func() {
							su.splitMode = 0
							su.focusedPane = 0
						})
				}
			})
		}

		if entry == nil {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, "终端未初始化").TextColor(t.TextMuted)
			})
			return
		}
		if entry.connecting {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "正在连接终端…").FontSize(12).TextColor(t.TextMuted)
			})
			return
		}
		if entry.err != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				ui.Text(c, "终端连接失败: "+entry.err).FontSize(12).TextColor(ui.Hex(tkDanger))
				ui.PrimaryButton(c.Key("pane-retry-"+entry.key), "重试连接").Height(28).
					OnClick(func() {
						entry.err = ""
						a.dialTermEntry(entry, s.Dir)
					})
			})
			return
		}
		if entry.term == nil {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, "终端未就绪").FontSize(12).TextColor(t.TextMuted)
			})
			return
		}

		view := terminal.View(c.Key("tv-"+entry.key), entry.term).Grow(1).FillWidth()
		if !showPaneBar || su.focusedPane == paneIdx {
			view.AutoFocus()
		}

		isExited := !tm.Alive || entry.exited
		if isExited {
			exitCode := tm.ExitCode
			if entry.exited {
				exitCode = entry.exitCode
			}
			a.termExitedBar(c, t, s, tm, entry, exitCode)
		}
	})
}

func (a *app) termExitedBar(c *ui.Context, t *ui.Theme, s *client.Session, tm *client.SessionTerminal, entry *termEntry, exitCode int) {
	statusCol := t.TextMuted
	if exitCode != 0 {
		statusCol = ui.Hex(tkDanger)
	}
	ui.Row(c.Key("term-exited-"+entry.key)).FillWidth().Height(36).Padding(0, 10, 0, 10).Gap(8).
		AlignItems(ui.Center).Background(ui.Hex(tkSurface)).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		ui.Text(c, "○").FontSize(11).TextColor(statusCol)
		ui.Textf(c, "进程已退出 (code=%d)", exitCode).FontSize(12).TextColor(statusCol)
		ui.Spacer(c)

		if tm.ID == "agent" {
			if entry.term != nil {
				if resumeCmd := extractClaudeResumeCmd(entry.term.Text()); resumeCmd != "" {
					if ui.Button(c.Key("term-copy-resume-"+entry.key), "复制 resume 命令").Height(24).Radius(5).FontSize(11).
						Tooltip(resumeCmd).Clicked() {
						c.WriteClipboardThen(resumeCmd, func(err error) {
							if err != nil {
								a.notifyErr("复制失败", err)
							} else {
								a.notify("已复制: " + resumeCmd)
							}
						})
					}
				}
			}
			ui.PrimaryButton(c.Key("term-exit-restart-"+entry.key), "↻ 重启").Height(24).Radius(5).FontSize(11).
				OnClick(func() { a.restartSessionMain(s.ID) })
			if s.Agent != "shell" {
				ui.Button(c.Key("term-exit-shell-"+entry.key), "❯ 新开 Shell").Height(24).Radius(5).FontSize(11).
					OnClick(func() { a.addShellTab(s.ID) })
			}
			archLabel := "关闭会话"
			if s.Kind == "worktree" {
				archLabel = "归档 Worktree"
			}
			ui.Button(c.Key("term-exit-arch-"+entry.key), archLabel).Height(24).Radius(5).FontSize(11).
				TextColor(ui.Hex(tkDanger)).
				OnClick(func() { a.archiveSession(s.ID) })
			return
		}

		ui.PrimaryButton(c.Key("term-exit-reopen-"+entry.key), "↻ 重新打开").Height(24).Radius(5).FontSize(11).
			OnClick(func() { a.reopenShellTab(s.ID, tm.ID) })
		ui.Button(c.Key("term-exit-close-"+entry.key), "✕ 关闭标签页").Height(24).Radius(5).FontSize(11).
			OnClick(func() { a.closeTerminalTab(s.ID, tm.ID) })
	})
}

func (a *app) terminalFindBar(c *ui.Context, term *terminal.Terminal) {
	if term == nil {
		return
	}
	prevIdx := a.termMatchIdx
	bar := ui.FindBar(c.Key("term-find-bar"), &a.termFinding, &a.termQuery, a.termSearch.Total, &a.termMatchIdx)
	if !a.termFinding {
		if a.termLastQuery != "" {
			term.EndSearch()
			a.resetTermSearch()
		}
		return
	}
	if a.termQuery != a.termLastQuery {
		a.termLastQuery = a.termQuery
		term.Search(a.termQuery)
		return
	}
	if bar.Changed() && a.termSearch.Total > 0 {
		if a.termMatchIdx == (prevIdx+1)%a.termSearch.Total {
			term.SearchNext()
		} else {
			term.SearchPrevious()
		}
	}
}

func (a *app) onTerminalSearch(st terminal.SearchStatus) {
	a.termSearch = st
	if st.Selected > 0 {
		a.termMatchIdx = st.Selected - 1
	} else {
		a.termMatchIdx = 0
	}
}

func (a *app) resetTermSearch() {
	a.termFinding = false
	a.termQuery = ""
	a.termLastQuery = ""
	a.termSearch = terminal.SearchStatus{}
	a.termMatchIdx = 0
}
