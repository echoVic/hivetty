package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// termEntry 持有单个后台 PTY 的前端 Terminal 渲染实例与 WebSocket 连接，
// 按 sid/tid 缓存，切工作区或切 Tab 时不中断渲染与 scrollback。
type termEntry struct {
	key             string
	sid             string
	tid             string
	gen             int
	term            *terminal.Terminal
	conn            *wsConn
	connecting      bool
	err             string
	exited          bool
	exitCode        int
	autoClosed      bool
	liveTitle       string
	notifyRingUntil time.Time
	hover           *ui.Signal[terminalHover]
}

type terminalHover struct {
	link string
	path bool
	at   ui.Rect
}

type splitDir int

type draggedTermTab struct {
	wid    string
	paneID string
	tid    string
}

const (
	splitNone       splitDir = iota
	splitHorizontal          // 左右分屏 [ | ] → ui.SplitPercent
	splitVertical            // 上下分屏 [ - ] → ui.SplitVerticalPercent
)

// paneNode 表示工作区内部的递归分屏树：分支节点持有 Split 方向与比例，叶子节点持有独立标签页列表。
type paneNode struct {
	id        string
	dir       splitDir
	pct       float32
	splitPct  *ui.Signal[float32]
	first     *paneNode
	second    *paneNode
	tabs      []string
	activeTID string
}

// workspaceUI 保存每个工作区在前端的递归分屏树与聚焦窗格。
type workspaceUI struct {
	root          *paneNode
	focusedPaneID string
	zoomedPaneID  string
	paneSeq       int
}

func (su *workspaceUI) nextPaneID() string {
	su.paneSeq++
	return fmt.Sprintf("p%d", su.paneSeq)
}

func (su *workspaceUI) leaves() []*paneNode {
	var out []*paneNode
	var walk func(*paneNode)
	walk = func(n *paneNode) {
		if n == nil {
			return
		}
		if n.dir == splitNone {
			out = append(out, n)
			return
		}
		walk(n.first)
		walk(n.second)
	}
	walk(su.root)
	return out
}

func (su *workspaceUI) findLeaf(id string) *paneNode {
	for _, l := range su.leaves() {
		if l.id == id {
			return l
		}
	}
	return nil
}

func (su *workspaceUI) focusedLeaf() *paneNode {
	if l := su.findLeaf(su.focusedPaneID); l != nil {
		return l
	}
	ls := su.leaves()
	if len(ls) > 0 {
		su.focusedPaneID = ls[0].id
		return ls[0]
	}
	return nil
}

func (su *workspaceUI) findLeafByTID(tid string) *paneNode {
	if tid == "" {
		return nil
	}
	for _, l := range su.leaves() {
		if slices.Contains(l.tabs, tid) {
			return l
		}
	}
	return nil
}

func (su *workspaceUI) isSplit() bool {
	return su.root != nil && su.root.dir != splitNone
}

func (su *workspaceUI) activeTID() string {
	if l := su.focusedLeaf(); l != nil {
		return l.activeTID
	}
	return ""
}

func (su *workspaceUI) splitLeaf(leafID string, dir splitDir, newTID string) string {
	if dir == splitNone || newTID == "" {
		return ""
	}
	leaf := su.findLeaf(leafID)
	if leaf == nil {
		leaf = su.focusedLeaf()
	}
	if leaf == nil {
		return ""
	}
	// 移除可能已在其他窗格里的同名 TID（例如单测中把 t-2 从当前窗格拆出去分屏）
	for _, l := range su.leaves() {
		if l == leaf {
			continue
		}
		if idx := slices.Index(l.tabs, newTID); idx >= 0 {
			l.tabs = slices.Delete(l.tabs, idx, idx+1)
			if l.activeTID == newTID && len(l.tabs) > 0 {
				l.activeTID = l.tabs[0]
			}
		}
	}
	leftTabs := append([]string(nil), leaf.tabs...)
	leftActive := leaf.activeTID
	if idx := slices.Index(leftTabs, newTID); idx >= 0 && len(leftTabs) > 1 {
		leftTabs = slices.Delete(leftTabs, idx, idx+1)
		if leftActive == newTID {
			leftActive = leftTabs[0]
		}
	}

	left := &paneNode{
		id:        su.nextPaneID(),
		pct:       50,
		tabs:      leftTabs,
		activeTID: leftActive,
	}
	right := &paneNode{
		id:        su.nextPaneID(),
		pct:       50,
		tabs:      []string{newTID},
		activeTID: newTID,
	}
	leaf.dir = dir
	leaf.pct = 50
	leaf.first = left
	leaf.second = right
	leaf.tabs = nil
	leaf.activeTID = ""
	su.focusedPaneID = right.id
	su.zoomedPaneID = ""
	return right.id
}

func (su *workspaceUI) moveTabInPane(paneID, tid string, toIdx int) bool {
	leaf := su.findLeaf(paneID)
	if leaf == nil || len(leaf.tabs) <= 1 {
		return false
	}
	from := slices.Index(leaf.tabs, tid)
	if from < 0 {
		return false
	}
	if toIdx < 0 {
		toIdx = 0
	} else if toIdx >= len(leaf.tabs) {
		toIdx = len(leaf.tabs) - 1
	}
	if from == toIdx {
		return false
	}
	leaf.tabs = slices.Delete(leaf.tabs, from, from+1)
	leaf.tabs = slices.Insert(leaf.tabs, toIdx, tid)
	leaf.activeTID = tid
	su.focusedPaneID = leaf.id
	return true
}

func (su *workspaceUI) moveTabToPane(fromPaneID, tid, toPaneID string, insertAt int) bool {
	if fromPaneID == "" || toPaneID == "" || tid == "" || fromPaneID == toPaneID {
		return false
	}
	src := su.findLeaf(fromPaneID)
	dst := su.findLeaf(toPaneID)
	if src == nil || dst == nil {
		return false
	}
	idx := slices.Index(src.tabs, tid)
	if idx < 0 {
		return false
	}
	src.tabs = slices.Delete(src.tabs, idx, idx+1)
	if src.activeTID == tid && len(src.tabs) > 0 {
		nextIdx := min(idx, len(src.tabs)-1)
		src.activeTID = src.tabs[nextIdx]
	}
	if !slices.Contains(dst.tabs, tid) {
		if insertAt < 0 || insertAt > len(dst.tabs) {
			dst.tabs = append(dst.tabs, tid)
		} else {
			dst.tabs = slices.Insert(dst.tabs, insertAt, tid)
		}
	}
	dst.activeTID = tid
	su.focusedPaneID = dst.id
	if su.zoomedPaneID == src.id && len(src.tabs) == 0 {
		su.zoomedPaneID = ""
	}
	su.prune()
	return true
}

func (su *workspaceUI) prune() {
	var walk func(*paneNode) *paneNode
	walk = func(n *paneNode) *paneNode {
		if n == nil {
			return nil
		}
		if n.dir == splitNone {
			if len(n.tabs) == 0 {
				return nil
			}
			if !slices.Contains(n.tabs, n.activeTID) {
				n.activeTID = n.tabs[0]
			}
			return n
		}
		n.first = walk(n.first)
		n.second = walk(n.second)
		if n.first == nil && n.second == nil {
			return nil
		}
		if n.first == nil {
			return n.second
		}
		if n.second == nil {
			return n.first
		}
		n.pct = clampPanePct(n.pct)
		return n
	}
	su.root = walk(su.root)
	if su.root == nil {
		su.root = &paneNode{id: su.nextPaneID(), pct: 50}
		su.focusedPaneID = su.root.id
	} else if su.findLeaf(su.focusedPaneID) == nil {
		ls := su.leaves()
		if len(ls) > 0 {
			su.focusedPaneID = ls[0].id
		}
	}
	if su.zoomedPaneID != "" && (!su.isSplit() || su.findLeaf(su.zoomedPaneID) == nil) {
		su.zoomedPaneID = ""
	}
}

func (su *workspaceUI) closeLeafKeepMain(leafID string) []string {
	ls := su.leaves()
	if len(ls) <= 1 {
		return nil
	}
	target := su.findLeaf(leafID)
	if target == nil {
		return nil
	}
	var sibling *paneNode
	for _, l := range ls {
		if l.id != target.id {
			sibling = l
			break
		}
	}
	if sibling == nil {
		return nil
	}
	var toClose []string
	for _, tid := range target.tabs {
		if tid == "agent" {
			if !slices.Contains(sibling.tabs, "agent") {
				sibling.tabs = append(sibling.tabs, "agent")
			}
			if sibling.activeTID == "" {
				sibling.activeTID = "agent"
			}
		} else {
			toClose = append(toClose, tid)
		}
	}
	target.tabs = nil
	target.activeTID = ""
	su.focusedPaneID = sibling.id
	su.zoomedPaneID = ""
	su.prune()
	return toClose
}

func (su *workspaceUI) reconcile(terms []client.WorkspaceTerminal, panels map[string]*panelTab) {
	if su.root == nil {
		su.root = &paneNode{id: su.nextPaneID(), pct: 50}
		su.focusedPaneID = su.root.id
	}
	valid := make(map[string]bool, len(terms)+len(panels))
	for _, tm := range terms {
		valid[tm.ID] = true
	}
	for id := range panels {
		valid[id] = true
	}

	var filter func(*paneNode) *paneNode
	filter = func(n *paneNode) *paneNode {
		if n == nil {
			return nil
		}
		if n.dir == splitNone {
			seen := make(map[string]bool, len(n.tabs))
			kept := n.tabs[:0]
			for _, tid := range n.tabs {
				if valid[tid] && !seen[tid] {
					seen[tid] = true
					kept = append(kept, tid)
				}
			}
			n.tabs = kept
			if len(n.tabs) == 0 {
				return nil
			}
			if !slices.Contains(n.tabs, n.activeTID) {
				n.activeTID = n.tabs[0]
			}
			return n
		}
		n.first = filter(n.first)
		n.second = filter(n.second)
		if n.first == nil && n.second == nil {
			return nil
		}
		if n.first == nil {
			return n.second
		}
		if n.second == nil {
			return n.first
		}
		n.pct = clampPanePct(n.pct)
		return n
	}

	su.root = filter(su.root)
	if su.root == nil {
		su.root = &paneNode{id: su.nextPaneID(), pct: 50}
		su.focusedPaneID = su.root.id
	}

	placed := make(map[string]bool, len(terms))
	for _, l := range su.leaves() {
		for _, tid := range l.tabs {
			placed[tid] = true
		}
	}

	target := su.focusedLeaf()
	if target == nil {
		target = su.leaves()[0]
	}
	for _, tm := range terms {
		if !placed[tm.ID] {
			target.tabs = append(target.tabs, tm.ID)
			if target.activeTID == "" {
				target.activeTID = tm.ID
			}
		}
	}
	if target.activeTID == "" && len(target.tabs) > 0 {
		target.activeTID = target.tabs[0]
	}
	if su.findLeaf(su.focusedPaneID) == nil {
		if ls := su.leaves(); len(ls) > 0 {
			su.focusedPaneID = ls[0].id
		}
	}
	if su.zoomedPaneID != "" && (!su.isSplit() || su.findLeaf(su.zoomedPaneID) == nil) {
		su.zoomedPaneID = ""
	}
}

type paneRect struct {
	x0, y0, x1, y1 float32
}

func (su *workspaceUI) paneRects() map[string]paneRect {
	out := map[string]paneRect{}
	var walk func(*paneNode, paneRect)
	walk = func(n *paneNode, r paneRect) {
		if n == nil {
			return
		}
		if n.dir == splitNone {
			out[n.id] = r
			return
		}
		pct := n.pct
		if pct <= 5 || pct >= 95 {
			pct = 50
		}
		ratio := pct / 100
		if n.dir == splitHorizontal {
			mid := r.x0 + (r.x1-r.x0)*ratio
			walk(n.first, paneRect{x0: r.x0, y0: r.y0, x1: mid, y1: r.y1})
			walk(n.second, paneRect{x0: mid, y0: r.y0, x1: r.x1, y1: r.y1})
			return
		}
		mid := r.y0 + (r.y1-r.y0)*ratio
		walk(n.first, paneRect{x0: r.x0, y0: r.y0, x1: r.x1, y1: mid})
		walk(n.second, paneRect{x0: r.x0, y0: mid, x1: r.x1, y1: r.y1})
	}
	walk(su.root, paneRect{x0: 0, y0: 0, x1: 1, y1: 1})
	return out
}

func (a *app) workspaceViewState(s *client.Workspace) *workspaceUI {
	if a.workspaceUIs == nil {
		a.workspaceUIs = map[string]*workspaceUI{}
	}
	su, ok := a.workspaceUIs[s.ID]
	if !ok {
		su = &workspaceUI{}
		a.workspaceUIs[s.ID] = su
	}
	if len(a.pendingSplits) > 0 {
		type splitPending struct {
			tid string
			dir splitDir
		}
		var splitAfter []splitPending
		skipIDs := map[string]bool{}
		for _, tm := range s.Terminals {
			key := termKey(s.ID, tm.ID)
			if dir, has := a.pendingSplits[key]; has {
				delete(a.pendingSplits, key)
				if su.findLeafByTID(tm.ID) == nil {
					splitAfter = append(splitAfter, splitPending{tid: tm.ID, dir: dir})
					skipIDs[tm.ID] = true
				}
			}
		}
		if len(splitAfter) > 0 {
			base := make([]client.WorkspaceTerminal, 0, len(s.Terminals))
			for _, tm := range s.Terminals {
				if !skipIDs[tm.ID] {
					base = append(base, tm)
				}
			}
			if len(base) > 0 {
				su.reconcile(base, a.panelTabs[s.ID])
				for _, sp := range splitAfter {
					if targetLeaf := su.focusedLeaf(); targetLeaf != nil && len(targetLeaf.tabs) > 0 {
						su.splitLeaf(targetLeaf.id, sp.dir, sp.tid)
					}
				}
			}
		}
	}
	su.reconcile(s.Terminals, a.panelTabs[s.ID])
	return su
}

func termKey(sid, tid string) string { return sid + "/" + tid }

func terminalByID(s *client.Workspace, tid string) *client.WorkspaceTerminal {
	if s == nil {
		return nil
	}
	for i := range s.Terminals {
		if s.Terminals[i].ID == tid {
			return &s.Terminals[i]
		}
	}
	return nil
}

// ensureTermEntry 返回并按需异步建立指定终端的 WS 连接。
// 当服务端主终端重启导致 Gen 递增时，自动丢弃旧连接并重连新 PTY。
func (a *app) ensureTermEntry(s *client.Workspace, tm *client.WorkspaceTerminal) *termEntry {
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
	if e.term == nil && !e.connecting && e.err == "" && !a.skipDial && a.connOK && a.cli != nil {
		a.dialTermEntry(e, s.Dir)
	}
	return e
}

func (a *app) dialTermEntry(e *termEntry, wsDir string) {
	e.connecting = true
	e.err = ""
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	base := a.cli.Base
	sid, tid, key, gen := e.sid, e.tid, e.key, e.gen
	font, theme := a.terminalFont(), a.terminalTheme()
	hover := ui.NewSignal(terminalHover{})
	e.hover = hover

	go func() {
		conn, err := newWSConnContextWithLinks(parent, base, sid, tid, func(ref reviewLink) {
			a.update(func() {
				a.recordDetectedReviewLink(sid, ref)
			})
		})
		if err != nil {
			a.update(func() {
				if a.termViews[key] != e {
					return
				}
				e.connecting = false
				e.err = trErr(err)
			})
			return
		}
		term, err := terminal.New(terminal.Options{
			Conn:             conn,
			ResizeByConn:     true,
			NoExitMessage:    true,
			ShellIntegration: false,
			Font:             font,
			Padding:          terminal.Padding{X: 10, Y: 8},
			PaddingColor:     terminal.PaddingExtend,
			Theme:            theme,
			DarkTheme:        theme,
			OnClear: func(c terminal.Clear) bool {
				if c == terminal.ClearScreen {
					go func() { _ = conn.ClearScreen() }()
					return conn.Format() == "mirror"
				}
				return false
			},
			OnPaste: func(d transfer.Data) bool {
				paste := func(s string) {
					if a.termViews[key] == e && e.term != nil {
						e.term.Paste(s)
					}
				}
				if isSSHWorkspace(a.findWorkspace(sid)) && pasteNeedsLocalFile(d) {
					a.uploadToSSH(sid, pasteFiles(d), paste)
					return true
				}
				return handleTerminalPaste(d, paste)
			},
			OnDrop: func(paths []string) bool {
				if !isSSHWorkspace(a.findWorkspace(sid)) {
					return false
				}
				a.uploadToSSH(sid, paths, func(s string) {
					if a.termViews[key] == e && e.term != nil {
						e.term.Paste(s)
					}
				})
				return true
			},
			OnTitle: func(title string) {
				title = strings.TrimSpace(title)
				a.update(func() {
					if a.termViews[key] == e {
						e.liveTitle = title
					}
				})
			},
			OnNotify: func(title, body string) {
				a.handleTerminalAlert(sid, tid, title, body, true)
			},
			OnBell: func() {
				a.handleTerminalAlert(sid, tid, "", tr("终端提醒"), false)
			},
			Keybinds: workbenchTerminalKeybinds(),
			OnZoom:   a.onTerminalZoom,
			OnExit: func(code int) {
				a.update(func() {
					if a.termViews[key] == e {
						a.terminalConnEnded(key, gen, sid, tid, code)
					}
				})
			},
			OnSearch: func(st terminal.SearchStatus) {
				if a.termViews[key] == e && e.term != nil && a.termFinding && a.activeTerminal() == e.term {
					a.onTerminalSearch(st)
				}
			},
			OnHoverLink: func(link string, path bool, at ui.Rect) {
				hover.Set(terminalHover{link, path, at})
			},
			OpenLink: func(link string) bool {
				dir := wsDir
				if cur := a.termViews[key]; cur != nil && cur.term != nil {
					if d := cur.term.Dir(); d != "" {
						dir = d
					}
				}
				return a.openTerminalLink(sid, link, dir)
			},
		})
		if err != nil {
			_ = conn.Close()
			a.update(func() {
				if a.termViews[key] != e {
					return
				}
				e.connecting = false
				e.err = trErr(err)
			})
			return
		}
		conn.Attach(term)
		a.update(func() {
			if a.termViews[key] != e {
				term.Close()
				_ = conn.Close()
				return
			}
			term.SetFont(a.terminalFont())
			theme := a.terminalTheme()
			term.SetTheme(theme, theme)
			e.connecting = false
			e.conn = conn
			e.term = term
		})
	}()
}

func (a *app) openExternalURL(u string) error {
	if a.openExternal != nil {
		return a.openExternal(u)
	}
	return mygo.Shell.OpenExternal(u)
}

// handleTerminalLink 让 ⌘+点击 终端里的本地源码/Markdown 路径直接弹出内嵌预览并跳转到对应行号；
// 外部 URL 在清洗掉误吞的非 ASCII 标点/反引号后交由系统浏览器打开；其余文件用系统默认应用打开。
func (a *app) handleTerminalLink(link, wsDir string) bool {
	if isExternalLink(link) {
		clean := sanitizeTerminalURL(link)
		if clean == "" {
			return false
		}
		if !a.skipDial || a.openExternal != nil {
			if err := a.openExternalURL(clean); err != nil {
				a.update(func() { a.notifyErr(tr("打开链接失败"), err) })
			}
		}
		return true
	}
	p, line := parseLinkPathAndLine(link)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	} else if !filepath.IsAbs(p) && wsDir != "" {
		p = filepath.Join(wsDir, p)
	}
	st, err := os.Stat(p)
	if err != nil {
		return false
	}
	if !st.IsDir() && isPreviewableFile(p) {
		targetPath, targetLine := p, line
		a.update(func() {
			a.openFilePreview(targetPath, targetLine)
		})
		return true
	}
	return mygo.Shell.OpenPath(p) == nil
}

// cleanLinkPath 剥除 path:line:col、path#L12C3 或 path(12,3) 中的行列后缀。
func cleanLinkPath(link string) string {
	p, _ := parseLinkPathAndLine(link)
	return p
}

// parseLinkPathAndLine 解析终端点击路径，返回剥除行列后缀后的路径与 1-based 目标行号（无则 0）。
func parseLinkPathAndLine(link string) (string, int) {
	s := strings.TrimSpace(link)
	if s == "" {
		return "", 0
	}
	line := 0
	if i := strings.Index(s, "#L"); i > 0 {
		rest := s[i+2:]
		if cIdx := strings.IndexByte(rest, 'C'); cIdx >= 0 {
			rest = rest[:cIdx]
		}
		if n, err := strconv.Atoi(rest); err == nil && n > 0 {
			line = n
		}
		s = s[:i]
	}
	if i := strings.LastIndex(s, "("); i > 0 && strings.HasSuffix(s, ")") {
		inner := s[i+1 : len(s)-1]
		if isDigitsAndCommas(inner) {
			if line == 0 {
				first := inner
				if comma := strings.IndexByte(first, ','); comma >= 0 {
					first = first[:comma]
				}
				if n, err := strconv.Atoi(strings.TrimSpace(first)); err == nil && n > 0 {
					line = n
				}
			}
			s = s[:i]
		}
	}
	var tailNums []int
	for range 2 {
		i := strings.LastIndexByte(s, ':')
		if i <= 0 {
			break
		}
		if isAllDigits(s[i+1:]) {
			if n, err := strconv.Atoi(s[i+1:]); err == nil && n > 0 {
				tailNums = append(tailNums, n)
			}
			s = s[:i]
		} else {
			break
		}
	}
	if line == 0 && len(tailNums) > 0 {
		// 第一次弹出的是列号（如有），最后一次是行号
		line = tailNums[len(tailNums)-1]
	}
	return s, line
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

// terminalConnEnded 处理一个终端视图的连接结束。
//
// 连接结束有两种：终端里的进程退出了（daemon 会先发一条 exit 消息），
// 或者只是连接断了（daemon 重启、升级）。后一种进程还在，不能当成退出处理——
// 退出码为 0 的「干净退出」会顺手关掉标签页甚至归档工作区。断线时丢掉这个视图，
// 下次渲染会重新连上。
func (a *app) terminalConnEnded(key string, gen int, sid, tid string, code int) {
	cur, ok := a.termViews[key]
	if !ok || cur.gen != gen {
		return
	}
	if cur.conn != nil {
		ec, exited := cur.conn.ExitCode()
		if !exited {
			a.closeTermEntry(key)
			return
		}
		code = ec
	}
	cur.exited = true
	cur.exitCode = code
	a.handleTerminalCleanExit(sid, tid, code)
	go func() {
		if s, gErr := a.cli.GetWorkspace(sid); gErr == nil {
			a.update(func() { a.upsertWorkspace(s) })
		}
	}()
}

// reconnectTerminals 丢掉所有终端视图，让它们重新连到 daemon（daemon 升级或重启之后）。
func (a *app) reconnectTerminals() {
	for key := range a.termViews {
		a.closeTermEntry(key)
	}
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

func (a *app) closeWorkspaceTermEntries(sid string) {
	prefix := sid + "/"
	for k := range a.termViews {
		if strings.HasPrefix(k, prefix) {
			a.closeTermEntry(k)
		}
	}
}

func (a *app) focusMainTerminal(sid string) {
	s := a.findWorkspace(sid)
	if s == nil || len(s.Terminals) == 0 {
		return
	}
	su := a.workspaceViewState(s)
	mainID := s.Terminals[0].ID
	if leaf := su.findLeafByTID(mainID); leaf != nil {
		leaf.activeTID = mainID
		su.focusedPaneID = leaf.id
	}
}

// activeTerminal 返回当前聚焦窗格对应的 Terminal 实例。
func (a *app) activeTerminal() *terminal.Terminal {
	s := a.selWorkspace()
	if s == nil {
		return nil
	}
	su := a.workspaceViewState(s)
	tid := su.activeTID()
	if e := a.termViews[termKey(s.ID, tid)]; e != nil {
		return e.term
	}
	return nil
}

// ── 终端动作（开新 shell、关 Tab、递归分屏、缩放、方向导航、重启）──

func (a *app) terminalLiveDir(s *client.Workspace, tid string) string {
	if s == nil || tid == "" || isSSHWorkspace(s) {
		return ""
	}
	if e := a.termViews[termKey(s.ID, tid)]; e != nil && e.term != nil {
		if d := strings.TrimSpace(e.term.Dir()); d != "" {
			return d
		}
	}
	for i := range s.Terminals {
		if s.Terminals[i].ID == tid {
			if d := strings.TrimSpace(s.Terminals[i].Cwd); d != "" {
				return d
			}
			break
		}
	}
	return ""
}

func (a *app) paneLiveDir(s *client.Workspace, paneID string) string {
	if s == nil {
		return ""
	}
	su := a.workspaceViewState(s)
	leaf := su.findLeaf(paneID)
	if leaf == nil {
		leaf = su.focusedLeaf()
	}
	if leaf != nil && leaf.activeTID != "" {
		if d := a.terminalLiveDir(s, leaf.activeTID); d != "" {
			return d
		}
	}
	return liveWorkspaceDir(s)
}

func (a *app) addShellTab(sid string) {
	s := a.findWorkspace(sid)
	paneID := ""
	if s != nil {
		if leaf := a.workspaceViewState(s).focusedLeaf(); leaf != nil {
			paneID = leaf.id
		}
	}
	a.addShellTabInPane(sid, paneID)
}

func (a *app) addShellTabInPane(sid, paneID string) {
	if sid == "" {
		return
	}
	cwd := ""
	if s := a.findWorkspace(sid); s != nil {
		cwd = a.paneLiveDir(s, paneID)
	}
	go func() {
		tm, err := a.cli.AddTerminalInDir(sid, "shell", "shell", cwd)
		if err != nil {
			a.update(func() { a.notifyErr(tr("新建终端失败"), err) })
			return
		}
		s, gErr := a.cli.GetWorkspace(sid)
		a.update(func() {
			if cur := a.findWorkspace(sid); cur != nil {
				su := a.workspaceViewState(cur)
				target := su.findLeaf(paneID)
				if target == nil {
					target = su.focusedLeaf()
				}
				if target != nil {
					if !slices.Contains(target.tabs, tm.ID) {
						target.tabs = append(target.tabs, tm.ID)
					}
					target.activeTID = tm.ID
					su.focusedPaneID = target.id
				}
			}
			if gErr == nil {
				a.upsertWorkspace(s)
			}
			a.saveLayoutIfChanged()
		})
	}()
}

func (a *app) closeTerminalTab(sid, tid string) {
	if sid == "" || tid == "" || tid == "agent" {
		return
	}
	delete(a.devStarting, termKey(sid, tid))
	if a.skipDial || a.cli == nil {
		if cur := a.findWorkspace(sid); cur != nil {
			out := cur.Terminals[:0]
			for _, tm := range cur.Terminals {
				if tm.ID != tid {
					out = append(out, tm)
				}
			}
			cur.Terminals = out
			a.closeTermEntry(termKey(sid, tid))
			a.workspaceViewState(cur)
			a.saveLayoutIfChanged()
		}
		return
	}
	go func() {
		if err := a.cli.CloseTerminal(sid, tid); err != nil {
			a.update(func() { a.notifyErr(tr("关闭终端失败"), err) })
			return
		}
		s, gErr := a.cli.GetWorkspace(sid)
		a.update(func() {
			a.closeTermEntry(termKey(sid, tid))
			if gErr == nil {
				a.upsertWorkspace(s)
				if cur := a.findWorkspace(sid); cur != nil {
					a.workspaceViewState(cur)
				}
			}
			a.saveLayoutIfChanged()
		})
	}()
}

func (a *app) handleTerminalCleanExit(sid, tid string, exitCode int) {
	if exitCode != 0 || sid == "" || tid == "" {
		return
	}
	if entry := a.termViews[termKey(sid, tid)]; entry != nil {
		if entry.autoClosed {
			return
		}
		entry.autoClosed = true
	}
	s := a.findWorkspace(sid)
	if tm := terminalByID(s, tid); tm != nil && tm.Role == client.TerminalRoleDev {
		return // 启动命令自己结束了，留着输出给人看
	}
	if tid != "agent" {
		a.closeTerminalTab(sid, tid)
		return
	}
	if s != nil && s.Agent == "shell" && s.Kind == "local" && len(s.Terminals) == 1 && len(a.workspaces) > 1 {
		a.archiveWorkspaceQuiet(sid)
	}
}

func (a *app) splitFocusedPane(dir splitDir) {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	paneID := ""
	if leaf := su.focusedLeaf(); leaf != nil {
		paneID = leaf.id
	}
	a.splitPane(s.ID, paneID, dir)
}

func (a *app) splitPane(sid, paneID string, dir splitDir) {
	if sid == "" || dir == splitNone {
		return
	}
	s := a.findWorkspace(sid)
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	leaf := su.findLeaf(paneID)
	if leaf == nil {
		leaf = su.focusedLeaf()
	}
	if leaf == nil {
		return
	}
	targetPaneID := leaf.id
	cwd := a.paneLiveDir(s, targetPaneID)

	// 离线/单测模式：优先拆出同窗格里未激活的终端，其次创建虚拟测试终端支持任意嵌套。
	if a.skipDial || a.cli == nil {
		var splitTID string
		for _, tid := range leaf.tabs {
			if tid != leaf.activeTID {
				splitTID = tid
				break
			}
		}
		if splitTID == "" {
			splitTID = fmt.Sprintf("t-sim-%d", su.paneSeq+1)
			s.Terminals = append(s.Terminals, client.WorkspaceTerminal{
				ID: splitTID, Role: "shell", Title: "shell", Cwd: cwd, Alive: true,
			})
		}
		su.splitLeaf(targetPaneID, dir, splitTID)
		su.reconcile(s.Terminals, a.panelTabs[sid])
		a.saveLayoutIfChanged()
		return
	}

	go func() {
		tm, err := a.cli.AddTerminalInDir(sid, "shell", "shell", cwd)
		if err != nil {
			a.update(func() { a.notifyErr(tr("分屏创建终端失败"), err) })
			return
		}
		updated, gErr := a.cli.GetWorkspace(sid)
		a.update(func() {
			if cur := a.findWorkspace(sid); cur != nil {
				csu := a.workspaceViewState(cur)
				csu.splitLeaf(targetPaneID, dir, tm.ID)
			}
			if gErr == nil {
				a.upsertWorkspace(updated)
				if cur := a.findWorkspace(sid); cur != nil {
					a.workspaceViewState(cur)
				}
			}
			a.saveLayoutIfChanged()
		})
	}()
}

func (a *app) closeSpecificPane(sid, paneID string) {
	s := a.findWorkspace(sid)
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	closed := su.closeLeafKeepMain(paneID)
	for _, tid := range closed {
		a.closeTab(sid, tid)
	}
	a.saveLayoutIfChanged()
}

func (a *app) handleTerminalAlert(sid, tid, title, body string, showToast bool) {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" && body == "" {
		return
	}
	msg := body
	if title != "" && body != "" {
		msg = title + "：" + body
	} else if msg == "" {
		msg = title
	}

	var shouldPushServer bool
	a.update(func() {
		s := a.findWorkspace(sid)
		// 审查进行中，两边每轮结束都会响铃，只在停下、暂停、等确认时由 daemon 通知。
		if s != nil && s.ReviewLoop.Running() && (tid == "agent" || tid == s.ReviewLoop.ReviewerTID) {
			return
		}
		if sid != a.selID {
			a.markLocalUnread(sid, title, body)
			a.recordNotification(sid, tid, title, body, time.Now())
			a.sendDesktopNotification(sid, title, body)
			shouldPushServer = !a.skipDial && a.cli != nil
		} else if s != nil {
			su := a.workspaceViewState(s)
			activePaneTID := su.activeTID()
			if su.isSplit() && tid != activePaneTID {
				if entry := a.termViews[termKey(sid, tid)]; entry != nil {
					now := time.Now()
					if a.uiCtx != nil {
						now = a.uiCtx.Now()
					}
					entry.notifyRingUntil = now.Add(4 * time.Second)
				}
				a.recordNotification(sid, tid, title, body, time.Now())
				a.sendDesktopNotification(sid, title, body)
			} else {
				a.sendDesktopNotification(sid, title, body)
			}
		}
		if showToast {
			prefix := ""
			if s != nil && s.Name != "" {
				prefix = "[" + s.Name + "] "
			}
			a.notify(prefix + msg)
		}
	})

	if shouldPushServer {
		go func() {
			if updated, err := a.cli.NotifyWorkspace(sid, title, body); err == nil {
				a.update(func() { a.upsertWorkspace(updated) })
			}
		}()
	}
}

func (a *app) restartWorkspaceMain(sid string) {
	a.restartOrResumeWorkspaceMain(sid, false)
}

func (a *app) resumeWorkspaceMain(sid string) {
	a.restartOrResumeWorkspaceMain(sid, true)
}

func (a *app) restartOrResumeWorkspaceMain(sid string, resume bool) {
	okMsg, failLabel := tr("已重启主终端"), tr("重启 ")
	if resume {
		okMsg, failLabel = tr("已续接主终端对话"), tr("续接 ")
	}
	a.act(okMsg, failLabel, func() error {
		updated, err := a.cli.RestartWorkspaceOptions(sid, resume, "")
		if err != nil {
			return err
		}
		a.update(func() {
			a.upsertWorkspace(updated)
			a.invalidateDiff(sid)
		})
		return nil
	})
}

func (a *app) reopenShellTab(sid, oldTID string) {
	if sid == "" {
		return
	}
	cwd := ""
	if cur := a.findWorkspace(sid); cur != nil {
		if cwd = a.terminalLiveDir(cur, oldTID); cwd == "" {
			cwd = liveWorkspaceDir(cur)
		}
	}
	go func() {
		tm, err := a.cli.AddTerminalInDir(sid, "shell", "shell", cwd)
		if err != nil {
			a.update(func() { a.notifyErr(tr("重新打开终端失败"), err) })
			return
		}
		if oldTID != "" && oldTID != "agent" {
			_ = a.cli.CloseTerminal(sid, oldTID)
		}
		s, gErr := a.cli.GetWorkspace(sid)
		a.update(func() {
			a.closeTermEntry(termKey(sid, oldTID))
			if cur := a.findWorkspace(sid); cur != nil {
				su := a.workspaceViewState(cur)
				if leaf := su.findLeafByTID(oldTID); leaf != nil {
					if idx := slices.Index(leaf.tabs, oldTID); idx >= 0 {
						leaf.tabs[idx] = tm.ID
					} else {
						leaf.tabs = append(leaf.tabs, tm.ID)
					}
					leaf.activeTID = tm.ID
					su.focusedPaneID = leaf.id
				}
			}
			if gErr == nil {
				a.upsertWorkspace(s)
				if cur := a.findWorkspace(sid); cur != nil {
					a.workspaceViewState(cur)
				}
			}
			a.saveLayoutIfChanged()
		})
	}()
}

// closeActivePaneOrTab 关闭当前聚焦标签（多标签时）或当前分屏窗格（⌘W，主终端不会被删）。
func (a *app) closeActivePaneOrTab() {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	leaf := su.focusedLeaf()
	if leaf == nil {
		return
	}
	if leaf.activeTID != "" && isPanelTabID(leaf.activeTID) {
		a.closePanelTab(s.ID, leaf.activeTID)
		return
	}
	if len(leaf.tabs) > 1 && leaf.activeTID != "" && leaf.activeTID != "agent" {
		a.closeTerminalTab(s.ID, leaf.activeTID)
		return
	}
	if su.isSplit() {
		a.closeSpecificPane(s.ID, leaf.id)
		return
	}
	if leaf.activeTID != "" && leaf.activeTID != "agent" {
		a.closeTerminalTab(s.ID, leaf.activeTID)
	}
}

func (a *app) switchTabDelta(delta int) {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	leaf := su.focusedLeaf()
	if leaf == nil || len(leaf.tabs) <= 1 {
		return
	}
	idx := slices.Index(leaf.tabs, leaf.activeTID)
	if idx < 0 {
		idx = 0
	}
	n := len(leaf.tabs)
	leaf.activeTID = leaf.tabs[(idx+delta%n+n)%n]
	a.saveLayoutIfChanged()
}

func (a *app) focusPaneDelta(delta int) {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	su.zoomedPaneID = ""
	ls := su.leaves()
	if len(ls) <= 1 {
		return
	}
	idx := 0
	for i, l := range ls {
		if l.id == su.focusedPaneID {
			idx = i
			break
		}
	}
	n := len(ls)
	su.focusedPaneID = ls[(idx+delta%n+n)%n].id
	a.saveLayoutIfChanged()
}

func (a *app) togglePaneZoom() {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	if !su.isSplit() {
		su.zoomedPaneID = ""
		return
	}
	if su.zoomedPaneID != "" {
		su.zoomedPaneID = ""
	} else if leaf := su.focusedLeaf(); leaf != nil {
		su.zoomedPaneID = leaf.id
	}
	a.saveLayoutIfChanged()
}

func (a *app) focusPaneDirection(dx, dy int) {
	if dx == 0 && dy == 0 {
		return
	}
	s := a.selWorkspace()
	if s == nil {
		return
	}
	su := a.workspaceViewState(s)
	su.zoomedPaneID = ""
	if len(su.leaves()) <= 1 {
		return
	}
	curLeaf := su.focusedLeaf()
	if curLeaf == nil {
		return
	}
	rects := su.paneRects()
	cur, ok := rects[curLeaf.id]
	if !ok {
		return
	}

	const eps = float32(1e-4)
	curCx := (cur.x0 + cur.x1) / 2
	curCy := (cur.y0 + cur.y1) / 2

	bestID := ""
	bestOverlap := false
	bestGap := float32(1e9)
	bestOrtho := float32(1e9)
	bestDistSq := float32(1e9)

	for _, l := range su.leaves() {
		if l.id == curLeaf.id {
			continue
		}
		cand, exists := rects[l.id]
		if !exists {
			continue
		}
		var inDir bool
		var gap, overlapLen, orthoDist float32
		switch {
		case dx > 0:
			inDir = cand.x0 >= cur.x1-eps
			gap = max(0, cand.x0-cur.x1)
			overlapLen = min(cur.y1, cand.y1) - max(cur.y0, cand.y0)
			orthoDist = abs32(curCy - (cand.y0+cand.y1)/2)
		case dx < 0:
			inDir = cand.x1 <= cur.x0+eps
			gap = max(0, cur.x0-cand.x1)
			overlapLen = min(cur.y1, cand.y1) - max(cur.y0, cand.y0)
			orthoDist = abs32(curCy - (cand.y0+cand.y1)/2)
		case dy > 0:
			inDir = cand.y0 >= cur.y1-eps
			gap = max(0, cand.y0-cur.y1)
			overlapLen = min(cur.x1, cand.x1) - max(cur.x0, cand.x0)
			orthoDist = abs32(curCx - (cand.x0+cand.x1)/2)
		case dy < 0:
			inDir = cand.y1 <= cur.y0+eps
			gap = max(0, cur.y0-cand.y1)
			overlapLen = min(cur.x1, cand.x1) - max(cur.x0, cand.x0)
			orthoDist = abs32(curCx - (cand.x0+cand.x1)/2)
		}
		if !inDir {
			continue
		}
		candCx := (cand.x0 + cand.x1) / 2
		candCy := (cand.y0 + cand.y1) / 2
		distSq := (candCx-curCx)*(candCx-curCx) + (candCy-curCy)*(candCy-curCy)
		hasOverlap := overlapLen > eps

		if bestID == "" ||
			(hasOverlap && !bestOverlap) ||
			(hasOverlap && bestOverlap && (gap < bestGap-eps || (abs32(gap-bestGap) <= eps && orthoDist < bestOrtho))) ||
			(!hasOverlap && !bestOverlap && distSq < bestDistSq) {
			bestID = l.id
			bestOverlap = hasOverlap
			bestGap = gap
			bestOrtho = orthoDist
			bestDistSq = distSq
		}
	}

	if bestID != "" {
		su.focusedPaneID = bestID
		a.saveLayoutIfChanged()
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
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

// ── 终端工作区视图（分窗格标签条，无全局冗余顶栏）──

func (a *app) termTabLabel(s *client.Workspace, tm *client.WorkspaceTerminal) string {
	if tm == nil {
		return "shell"
	}
	if entry := a.termViews[termKey(s.ID, tm.ID)]; entry != nil && entry.liveTitle != "" {
		if mt := meaningfulTabTitle(entry.liveTitle); mt != "" {
			return shortenTabTitle(mt, 22)
		}
	}
	if mt := meaningfulTabTitle(tm.LiveTitle); mt != "" {
		return shortenTabTitle(mt, 22)
	}
	if tm.Title != "" && tm.Title != "shell" {
		return tm.Title
	}
	if isSSHWorkspace(s) {
		return s.SSHHost
	}
	dir := tm.Cwd
	if dir == "" {
		dir = liveWorkspaceDir(s)
	}
	if dir != "" {
		return compactTailPath(dir)
	}
	if tm.Role != "" {
		return tm.Role
	}
	return "shell"
}

func meaningfulTabTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	low := strings.ToLower(t)
	switch low {
	case "zsh", "-zsh", "bash", "-bash", "fish", "-fish", "sh", "-sh", "shell":
		return ""
	}
	if strings.Contains(t, "@") && strings.Contains(t, ":") {
		return ""
	}
	if strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~/") || t == "~" || strings.HasPrefix(t, "..") {
		return ""
	}
	return t
}

func compactTailPath(p string) string {
	cleaned := filepath.Clean(p)
	base := filepath.Base(cleaned)
	parent := filepath.Base(filepath.Dir(cleaned))
	if parent != "" && parent != "." && parent != string(filepath.Separator) && base != "" {
		return "../" + parent + "/" + base
	}
	if base == "" || base == "." {
		return "shell"
	}
	return base
}

func (a *app) terminalWorkspace(t *ui.Theme, s *client.Workspace) {
	wid := s.ID
	layoutRevision := ui.NewSignal(uint64(0))
	var su *workspaceUI
	ui.Watch(a.uiRevision.Get, func(_, _ uint64) {
		if ws := a.findWorkspace(wid); ws != nil {
			su = a.workspaceViewState(ws)
			for _, leaf := range su.leaves() {
				if isPanelTabID(leaf.activeTID) || (su.zoomedPaneID != "" && leaf.id != su.zoomedPaneID) {
					continue
				}
				a.ensureTermEntry(ws, terminalByID(ws, leaf.activeTID))
			}
		} else {
			su = nil
		}
		layoutRevision.Set(layoutRevision.Peek() + 1)
	})
	readLayout := func() *workspaceUI { layoutRevision.Get(); return su }
	a.trackTerminalSearch(func() *terminal.Terminal {
		if su := readLayout(); su != nil {
			if leaf := su.findLeaf(su.focusedPaneID); leaf != nil {
				if entry := a.termViews[termKey(wid, leaf.activeTID)]; entry != nil {
					return entry.term
				}
			}
		}
		return nil
	})

	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(a.terminalPaneColor(func(p themePalette) string { return p.TerminalBg }))).Children(func() {
		empty := func() bool {
			current := readLayout()
			return current == nil || (current.root.dir == splitNone && len(current.root.tabs) == 0)
		}
		ui.Show(empty, func() {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(a.localeText("工作区暂无终端")).Style(style.TextColor(t.TextMuted))
			})
		}, func() {
			a.renderPaneTree(t, wid, readLayout, func() paneMount {
				current := readLayout()
				if current == nil {
					return paneMount{}
				}
				if current.zoomedPaneID != "" {
					if leaf := current.findLeaf(current.zoomedPaneID); leaf != nil {
						return paneMount{node: leaf}
					}
				}
				return paneMount{node: current.root, dir: current.root.dir}
			}, false, true, true, true)
		})
	})
}

// A slot changes only when a split is inserted or removed there, or zoom
// switches the root. Other slots keep their widgets and native views.
type paneMount struct {
	node *paneNode
	dir  splitDir
}

func (a *app) renderPaneTree(t *ui.Theme, wid string, layout func() *workspaceUI, slot func() paneMount, multiPane, atTop, atLeft, atRight bool) {
	ui.DynamicOn(slot, func(mount paneMount) {
		node := mount.node
		if node == nil {
			return
		}
		if mount.dir == splitNone {
			a.renderTermPane(t, wid, layout, node, multiPane, atTop, atLeft, atRight)
			return
		}
		child := func(first bool) func() paneMount {
			return func() paneMount {
				layout()
				if slot() != mount {
					return paneMount{}
				}
				n := node.second
				if first {
					n = node.first
				}
				if n == nil {
					return paneMount{}
				}
				return paneMount{node: n, dir: n.dir}
			}
		}
		if node.splitPct == nil {
			node.splitPct = ui.NewSignal(clampPanePct(node.pct))
		}
		pct := node.splitPct
		ui.Watch(func() float32 { layout(); return clampPanePct(node.pct) }, func(value, _ float32) { pct.Set(value) })
		var split *ui.SplitElement
		axis := "h"
		if mount.dir == splitVertical {
			axis = "v"
			split = ui.SplitVerticalPercent(pct,
				func() { a.renderPaneTree(t, wid, layout, child(true), true, atTop, atLeft, atRight) },
				func() { a.renderPaneTree(t, wid, layout, child(false), true, false, atLeft, atRight) })
		} else {
			split = ui.SplitPercent(pct,
				func() { a.renderPaneTree(t, wid, layout, child(true), true, atTop, atLeft, false) },
				func() { a.renderPaneTree(t, wid, layout, child(false), true, atTop, false, atRight) })
		}
		split.Reset(50).Key("sp-"+axis+"-"+wid+"-"+node.id).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
			OnChange(onUI(a, func() {
				node.pct = clampPanePct(pct.Peek())
				pct.Set(node.pct)
				a.saveLayoutIfChanged()
			}))
	})
}

func (a *app) terminalPaneColor(pick func(themePalette) string) func() style.Color {
	return func() style.Color { a.observe(); return style.Hex(pick(a.palette())) }
}

const (
	paneAddWidth    = 22 // 「＋」按钮
	paneTabMinWidth = 84 // 标签页缩到最窄时的宽度：图标、两三个字和关闭按钮
)

func (a *app) renderPaneTabBar(t *ui.Theme, wid string, layout func() *workspaceUI, leaf *paneNode, multiPane, atTop, atLeft, atRight bool, hasTopAccent func() bool) func() bool {
	c := ui.Current()
	barH := float32(30)
	if atTop {
		barH = titleBarHeight
	}
	open := binding(a, &a.sidebarOpen)
	collapsedTopLeft := func() bool { return atTop && atLeft && !open.Get() }
	dragOver := ui.NewSignal(false)
	accent := a.terminalPaneColor(func(p themePalette) string { return p.Accent })
	row := ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Height(func() float32 {
		if hasTopAccent() {
			return barH - 2
		}
		return barH
	}), style.Padding(0, 8, 0, 8), style.PaddingLeft(func() float32 {
		if collapsedTopLeft() {
			return 8 + max(c.TitleBar().Get().Left, 0)
		}
		return 8
	}), style.Gap(4), style.Align(style.Center), style.Background(a.terminalPaneColor(func(p themePalette) string { return p.SidebarBg })),
		style.Dynamic(func() style.Attr {
			if dragOver.Get() {
				return style.Of(style.BorderWidth(0, 0, 2, 0), style.BorderColor(accent()))
			}
			return style.Of(style.BorderWidth(0, 0, 1, 0), style.BorderColor(t.Border))
		}))
	if atTop {
		row.DragWindow()
	}
	a.paneTabDrop(row, wid, leaf, "", dragOver)
	// 窗格窄了先缩标签页，再收起别处也有入口的按钮，保证最右边的 Diff 一直点得到。
	reviewControls := atTop && atRight
	width := row.Size()
	atLeast := func(w float32) func() bool {
		return func() bool { got := width.Get().Width; return got == 0 || got >= w }
	}
	splitButtonsFit := atLeast(200)
	if reviewControls {
		splitButtonsFit = atLeast(480)
	}
	var tabElements map[string]ui.Element
	row.Children(func() {
		if atTop && atLeft {
			ui.Show(collapsedTopLeft, func() {
				a.titleBarQuickControls(t)
				ui.Box().Style(style.Width(1), style.Height(16), style.Background(t.Border))
			})
		}

		focusPane := func() {
			if su := a.workspaceUIs[wid]; su != nil && su.focusedPaneID != leaf.id {
				su.focusedPaneID = leaf.id
				a.saveLayoutIfChanged()
			}
		}
		addShell := onUI(a, func() { focusPane(); a.addShellTabInPane(wid, leaf.id) })
		tabArea := ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Gap(4), style.Align(style.Center))
		areaSize := tabArea.Size()
		tabRoom := func() float32 { return areaSize.Get().Width - paneAddWidth - 4 }
		tabArea.Children(func() {
			ui.Row().Style(style.MinWidth(0), style.Overflow(style.ScrollX)).Scrollbars(false).Children(func() {
				// TabsBase assigns indexes once. Recreate just its list on reorder so
				// keyboard navigation follows the new order and the pane body stays put.
				ui.DynamicOn(func() string { layout(); return strings.Join(leaf.tabs, "\x00") }, func(_ string) {
					ids := slices.Clone(leaf.tabs)
					tabElements = make(map[string]ui.Element, len(ids))
					index := ui.NewSignal(max(0, slices.Index(ids, leaf.activeTID)))
					ui.Watch(func() int { layout(); return max(0, slices.Index(ids, leaf.activeTID)) }, func(i, _ int) { index.Set(i) })
					tabs := ui.TabsBase(index)
					tabs.List.Key("pane-tabs-"+wid+"-"+leaf.id).Style(style.Gap(4), style.Align(style.Center), style.MaxWidth(func() float32 {
						if room := tabRoom(); room > 0 {
							return max(room, float32(len(ids)*(paneTabMinWidth+4)))
						}
						return 1 << 16
					})).
						OnChange(onUI(a, func() {
							if i := index.Peek(); i >= 0 && i < len(ids) && slices.Contains(leaf.tabs, ids[i]) {
								leaf.activeTID = ids[i]
								if su := a.workspaceUIs[wid]; su != nil {
									su.focusedPaneID = leaf.id
								}
								a.saveLayoutIfChanged()
							}
						})).Children(func() {
						for _, tid := range ids {
							tab := tabs.Tab()
							tabElements[tid] = tab
							a.renderPaneTab(t, wid, leaf, tid, tab, func() bool { layout(); return leaf.activeTID == tid })
							tab.Style(style.MaxWidth(func() float32 {
								if room := tabRoom(); room > 0 {
									return room
								}
								return 1 << 16
							}))
						}
					})
					// 标签页多到放不下时，正在看的那个总在眼前；宽度变了要重新对一次。
					listSize := tabs.List.Size()
					ui.Effect(func() {
						tabRoom()
						listSize.Get()
						if i := index.Get(); i < len(ids) {
							tabElements[ids[i]].ScrollIntoView(ui.ScrollIntoViewOptions{})
						}
					})
				})
			})
			a.terminalPaneIcon(t, "pane-add-"+leaf.id, iconPlus, 13, paneAddWidth, "新建终端标签页", "在此窗格新建终端 ⌘T（右键可新建 Web / Diff / 文件 Tab）", addShell).
				ContextMenu(func(m *ui.Menu) {
					m.Item(tr("新建终端标签页 (⌘T)")).OnClick(addShell)
					m.Item(tr("打开 Diff 评审 (⇧⌘G)")).OnClick(onUI(a, func() { a.openDiffTabInPane(wid, leaf.id) }))
					m.Item(tr("新建 Web 预览 Tab")).OnClick(onUI(a, func() { a.openNewWebTabInPane(wid, leaf.id, a.defaultWebPreviewURL()) }))
					m.Item(tr("打开文件 / Markdown…")).OnClick(onUI(a, func() { focusPane(); a.openFileDialogForPreview() }))
					m.Separator()
					m.Item(tr("左右分屏 ⌘D")).OnClick(onUI(a, func() { a.splitPane(wid, leaf.id, splitHorizontal) }))
					m.Item(tr("上下分屏 ⇧⌘D")).OnClick(onUI(a, func() { a.splitPane(wid, leaf.id, splitVertical) }))
				})
		})

		ui.Show(func() bool {
			su := layout()
			return su != nil && su.zoomedPaneID == leaf.id && su.isSplit()
		}, func() {
			ui.Button(a.localeText("缩放中 ⇧⌘↩")).Key("pane-unzoom-"+leaf.id).
				Style(style.Height(22), style.Radius(radiusSm), style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium)),
					style.Background(func() style.Color { return accent().Alpha(0.18) }), style.TextColor(accent)).
				Tooltip(a.localeText("还原分屏布局 ⇧⌘Enter")).OnClick(onUI(a, a.togglePaneZoom))
		})
		ui.Show(func() bool {
			layout()
			ws := a.findWorkspace(wid)
			return ws != nil && !ws.Alive && slices.Contains(leaf.tabs, "agent")
		}, func() {
			ui.Button(a.localeText("↻ 重启")).Key("pane-restart-main-"+leaf.id).
				Style(style.Height(22), style.Radius(radiusSm), style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium))).
				Tooltip(a.localeText("主终端已退出，重新拉起（epoch +1）")).OnClick(onUI(a, func() { a.restartWorkspaceMain(wid) }))
		})

		disconnected := func() bool { a.observe(); return !a.connOK }
		ui.Show(splitButtonsFit, func() {
			a.terminalPaneIcon(t, "pane-split-h-"+leaf.id, iconSplitRight, 14, 24, "左右分屏", "左右分屏 ⌘D",
				onUI(a, func() { a.splitPane(wid, leaf.id, splitHorizontal) })).Disabled(disconnected)
			a.terminalPaneIcon(t, "pane-split-v-"+leaf.id, iconSplitDown, 14, 24, "上下分屏", "上下分屏 ⇧⌘D",
				onUI(a, func() { a.splitPane(wid, leaf.id, splitVertical) })).Disabled(disconnected)
		})
		if multiPane {
			a.terminalPaneIcon(t, "pane-close-"+leaf.id, iconClose, 12, 22, "关闭窗格", "关闭当前窗格 ⌘W",
				onUI(a, func() { a.closeSpecificPane(wid, leaf.id) }))
		}
		if reviewControls {
			a.renderPaneReviewControls(t, wid, layout, disconnected, atLeast)
		}
	})
	return func() bool { return tabElements[leaf.activeTID].Focused() }
}

func (a *app) terminalPaneIcon(t *ui.Theme, key string, icon uiIcon, size, width float32, label, tip string, click func()) ui.Element {
	return iconButton(key, icon, size, width, 22, "", "", t.TextMuted, style.Transparent, false, click).
		Label(a.localeText(label)).Tooltip(a.localeText(tip))
}

func (a *app) renderPaneReviewControls(t *ui.Theme, wid string, layout func() *workspaceUI, disconnected func() bool, atLeast func(float32) func() bool) {
	// PR 在侧栏卡片和 Diff 底栏里都有，Web 预览在「＋」的右键菜单里有，开发服务器在命令面板里有。
	ui.Show(atLeast(420), func() { a.paneReviewPill(t, wid, nil) })
	ui.Show(atLeast(240), func() { a.devServerButton(t, wid, disconnected) })
	activePanel := func() *panelTab {
		if su := layout(); su != nil {
			if leaf := su.findLeaf(su.focusedPaneID); leaf != nil {
				return a.panelTab(wid, leaf.activeTID)
			}
		}
		return nil
	}
	toggleStyle := func(kind panelTabKind) style.Attr {
		return style.Dynamic(func() style.Attr {
			if panel := activePanel(); panel != nil && panel.Kind == kind {
				accent := style.Hex(a.palette().Accent)
				return style.Of(style.Background(accent.Alpha(0.18)), style.TextColor(accent))
			}
			return style.Of(style.Background(style.Transparent), style.TextColor(t.TextMuted))
		})
	}
	buttonStyle := style.Of(style.Height(24), style.Radius(radiusSm), style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium)))
	ui.Show(atLeast(280), func() {
		ui.Button(func() string {
			a.observe()
			if ws := a.findWorkspace(wid); ws != nil && len(ws.Ports) > 0 {
				return fmt.Sprintf(":%d", ws.Ports[0])
			}
			return "Web"
		}).Key("pane-web").Style(buttonStyle, toggleStyle(panelTabWeb)).Disabled(disconnected).
			Label(a.localeText("Web 预览")).Tooltip(a.localeText("分屏打开 WebView 预览 Tab（右键再开一个）")).
			ContextMenu(func(m *ui.Menu) {
				m.Item(tr("新建独立 Web 预览 Tab")).OnClick(onUI(a, func() { a.openNewWebTab(a.defaultWebPreviewURL()) }))
			}).OnClick(onUI(a, func() { a.openWebPreview(a.defaultWebPreviewURL()) }))
	})
	ui.Button("Diff").Key("pane-diff").Style(buttonStyle, toggleStyle(panelTabDiff)).Disabled(disconnected).
		Tooltip(a.localeText("分屏打开/切换 Diff 评审 Tab ⇧⌘G")).OnClick(onUI(a, a.toggleDiffTab))
}

func (a *app) paneTabDrop(el ui.Element, wid string, leaf *paneNode, before string, hovered *ui.Signal[bool]) {
	accept := func(p draggedTermTab) bool {
		return p.wid == wid && (before != "" && p.tid != before || before == "" && p.paneID != leaf.id)
	}
	el.OnDragOver(func(p draggedTermTab, over bool) { hovered.Set(over && accept(p)) }).
		OnDrop(func(p draggedTermTab, _ ui.Point) {
			if !accept(p) {
				return
			}
			onUI(a, func() {
				su := a.workspaceUIs[wid]
				if su == nil || su.findLeaf(leaf.id) != leaf {
					return
				}
				idx := slices.Index(leaf.tabs, before)
				var moved bool
				if p.paneID == leaf.id {
					moved = idx >= 0 && su.moveTabInPane(leaf.id, p.tid, idx)
				} else {
					moved = su.moveTabToPane(p.paneID, p.tid, leaf.id, idx)
				}
				if moved {
					a.saveLayoutIfChanged()
				}
			})()
		})
}

func (a *app) renderPaneTab(t *ui.Theme, wid string, leaf *paneNode, tid string, tab ui.Element, selected func() bool) {
	type presentation struct {
		label, display, tip string
		dot                 style.Color
	}
	p := ui.NewMemo(func() presentation {
		a.observe()
		a.uiLocale.Get()
		ws := a.findWorkspace(wid)
		if ws == nil {
			return presentation{}
		}
		if pt := a.panelTab(wid, tid); pt != nil {
			label := a.panelTabLabel(ws, pt)
			return presentation{label: label, display: label, tip: a.panelTabTooltip(ws, pt)}
		}
		tm := terminalByID(ws, tid)
		if tm == nil {
			return presentation{}
		}
		label := a.termTabLabel(ws, tm)
		tip, alive := tm.LiveTitle, tm.Alive
		if entry := a.termViews[termKey(wid, tid)]; entry != nil {
			alive = alive && !entry.exited
			if entry.liveTitle != "" {
				tip = entry.liveTitle
			}
		}
		if tip == "" {
			tip = tabLocationTip(ws, tm)
		}
		if detail := tm.StateReason.Detail; detail != "" {
			if tip == "" {
				tip = trDaemon(detail)
			} else {
				tip = trDaemon(detail) + " · " + tip
			}
		}
		display := label
		if tm.StatusProgress != nil {
			tip = fmt.Sprintf("%d%% · %s", *tm.StatusProgress, tip)
			if tm.AgentState == "working" {
				display = fmt.Sprintf("%s %d%%", label, *tm.StatusProgress)
			}
		}
		pal := a.palette()
		dot := pal.TextFaint
		switch {
		case !alive || tm.AgentState == "exited":
			dot = pal.Muted
		case tm.AgentState == "blocked":
			dot = pal.Warn
		case tm.AgentState == "error":
			dot = pal.Danger
		case tm.AgentState == "working":
			dot = pal.Accent
		case tm.AgentState == "done":
			dot = pal.Success
		}
		return presentation{label: label, display: display, tip: tip, dot: style.Hex(dot)}
	})
	dragging, hovered := ui.NewSignal(false), ui.NewSignal(false)
	tab.Key("pane-tab-"+leaf.id+"-"+tid).Label(func() string { return p.Get().display }).Tooltip(func() string {
		current := p.Get()
		if current.tip == current.label {
			return ""
		}
		return current.tip
	}).Style(style.Padding(2, 8), style.Radius(radiusSm), style.Gap(5), style.Align(style.Center), style.NoShrink(false),
		style.Background(func() style.Color {
			a.observe()
			if selected() {
				return style.Hex(a.palette().SurfaceSel)
			}
			return style.Transparent
		}), style.Opacity(func() float32 {
			if dragging.Get() {
				return 0.55
			}
			return 1
		}), style.Dynamic(func() style.Attr {
			if hovered.Get() {
				a.observe()
				return style.Of(style.BorderWidth(0, 0, 0, 2), style.BorderColor(style.Hex(a.palette().Accent)))
			}
			return style.BorderWidth(0)
		})).Drag(draggedTermTab{wid: wid, paneID: leaf.id, tid: tid}).OnDragging(dragging.Set)
	a.paneTabDrop(tab, wid, leaf, tid, hovered)
	tab.Children(func() {
		panel := isPanelTabID(tid)
		if panel {
			icon := a.panelTabIcon(a.panelTab(wid, tid))
			ui.Show(selected, func() { renderUIIcon(icon, 12, t.Accent) }, func() { renderUIIcon(icon, 12, t.TextMuted) })
		} else {
			ui.Text("●").Style(style.FontSize(8), style.NoShrink(true), style.TextColor(func() style.Color { return p.Get().dot }))
		}
		ui.Text(func() string { return p.Get().display }).Style(style.FontSize(12), style.SingleLine(true),
			style.Dynamic(func() style.Attr {
				// 短名字不缩，长名字至少留几个字。
				if utf8.RuneCountInString(p.Get().display) <= 4 {
					return style.NoShrink(true)
				}
				return style.MinWidth(28)
			}),
			style.Dynamic(func() style.Attr {
				if selected() {
					return style.Of(style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(t.Text))
				}
				return style.Of(style.FontWeight(style.Weight(uiWeightRegular)), style.TextColor(t.TextMuted))
			}))
		if tid != "agent" {
			closeLabel := a.localeText("关闭终端 ")
			if panel {
				closeLabel = a.localeText("关闭标签页 ")
			}
			ui.Button("×").Key("close-tab-"+leaf.id+"-"+tid).
				Style(style.Width(16), style.Height(16), style.Padding(0), style.NoShrink(true), style.Radius(radiusXs), style.FontSize(11), style.Background(style.Transparent), style.TextColor(t.TextMuted)).
				Label(func() string { return closeLabel() + p.Get().label }).OnClick(onUI(a, func() { a.closeTab(wid, tid) }))
		}
	})
}

func (a *app) renderTermPane(t *ui.Theme, wid string, layout func() *workspaceUI, leaf *paneNode, multiPane, atTop, atLeft, atRight bool) {
	c := ui.Current()
	focused := func() bool { su := layout(); return su != nil && su.focusedPaneID == leaf.id }
	entry := func() *termEntry { layout(); return a.termViews[termKey(wid, leaf.activeTID)] }
	type notificationRing struct {
		entry *termEntry
		until time.Time
	}
	ring := ui.NewSignal(false)
	ui.Watch(func() notificationRing {
		if e := entry(); e != nil {
			return notificationRing{e, e.notifyRingUntil}
		}
		return notificationRing{}
	}, func(notify, _ notificationRing) {
		remaining := notify.until.Sub(c.Now())
		ring.Set(remaining > 0)
		if remaining > 0 {
			ui.OnCleanup(c.After(remaining, func() {
				if notify.entry.notifyRingUntil == notify.until {
					notify.entry.notifyRingUntil = time.Time{}
					ring.Set(false)
				}
			}))
		}
	})
	accented := func() bool { return ring.Get() || multiPane && focused() }
	dragOver := ui.NewSignal(false)
	col := ui.Column().Key("pane-"+wid+"-"+leaf.id).Style(style.Width(style.Fill), style.Height(style.Fill),
		style.Background(func() style.Color {
			layout()
			if a.panelTab(wid, leaf.activeTID) != nil {
				return style.Hex(a.palette().Surface)
			}
			return style.Hex(a.palette().TerminalBg)
		}), style.Dynamic(func() style.Attr {
			a.observe()
			pal := a.palette()
			switch {
			case dragOver.Get():
				return style.Of(style.BorderWidth(2), style.BorderColor(style.Hex(pal.Accent)))
			case ring.Get():
				return style.Of(style.BorderWidth(2, 0, 0, 0), style.BorderColor(style.Hex(pal.Notify)))
			case multiPane && focused():
				return style.Of(style.BorderWidth(2, 0, 0, 0), style.BorderColor(style.Hex(pal.Accent)))
			default:
				return style.BorderWidth(0)
			}
		})).OnPressInside(func() {
		su := a.workspaceUIs[wid]
		if su == nil || su.findLeaf(leaf.id) != leaf {
			return
		}
		entry := a.termViews[termKey(wid, leaf.activeTID)]
		clearRing := entry != nil && !entry.notifyRingUntil.IsZero()
		if clearRing {
			entry.notifyRingUntil = time.Time{}
		}
		changeFocus := su.focusedPaneID != leaf.id
		if changeFocus {
			su.focusedPaneID = leaf.id
			a.saveLayoutIfChanged()
		}
		if clearRing || changeFocus {
			a.publish()
		}
	})
	a.paneTabDrop(col, wid, leaf, "", dragOver)
	col.Children(func() {
		tabFocused := a.renderPaneTabBar(t, wid, layout, leaf, multiPane, atTop, atLeft, atRight, accented)
		type activeTab struct {
			id    string
			panel *panelTab
		}
		ui.DynamicOn(func() activeTab {
			layout()
			return activeTab{leaf.activeTID, a.panelTab(wid, leaf.activeTID)}
		}, func(active activeTab) {
			ws := a.findWorkspace(wid)
			if ws == nil || active.id == "" {
				return
			}
			if pt := active.panel; pt != nil {
				switch pt.Kind {
				case panelTabDiff:
					a.diffPanelBody(t, ws)
				case panelTabWeb:
					a.webPanelBody(t, ws, pt)
				case panelTabFile:
					a.filePanelBody(t, ws, pt)
				}
				return
			}
			a.renderActiveTerminal(t, wid, active.id, layout, focused, tabFocused)
		})
	})
}

func (a *app) renderActiveTerminal(t *ui.Theme, wid, tid string, layout func() *workspaceUI, focused, tabFocused func() bool) {
	c := ui.Current()
	key := termKey(wid, tid)
	type terminalMount struct {
		entry *termEntry
		term  *terminal.Terminal
	}
	mount := ui.NewMemo(func() terminalMount {
		layout()
		if e := a.termViews[key]; e != nil {
			return terminalMount{e, e.term}
		}
		return terminalMount{}
	})
	ui.DynamicOn(mount.Get, func(active terminalMount) {
		if active.term == nil {
			return
		}
		ui.Show(focused, a.terminalFindBar)
		ui.Box().Key("tv-wrap-"+key).Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
			view := terminal.View(active.term).Key("tv-"+key).Style(style.Width(style.Fill), style.Height(style.Fill))
			finding := binding(a, &a.termFinding)
			wantsFocus := func() bool {
				a.observe()
				return a.connOK && focused() && !finding.Get()
			}
			ui.Watch(wantsFocus, func(focus, _ bool) {
				if focus {
					ui.OnCleanup(c.After(0, func() {
						// A click or arrow key can select this terminal while leaving
						// keyboard focus on its tab for further navigation.
						if wantsFocus() && mount.Peek() == active && !tabFocused() {
							view.Focus(ui.FocusOptions{PreventScroll: true})
						}
					}))
				}
			})
			if hovered := active.entry.hover; hovered != nil {
				ui.OnCleanup(func() { hovered.Set(terminalHover{}) })
				ui.DynamicOn(hovered.Get, func(hover terminalHover) {
					if hover.link == "" || (hover.path && isSSHWorkspace(a.findWorkspace(wid))) {
						return
					}
					dir := active.term.Dir()
					if dir == "" {
						dir = liveWorkspaceDir(a.findWorkspace(wid))
					}
					a.renderHoveredLinkPreview(t, dir, hover.link, hover.path, hover.at, view.Bounds())
				})
			}
		})
		type exitState struct {
			exited bool
			code   int
		}
		exit := ui.NewMemo(func() exitState {
			layout()
			if active.entry.exited {
				return exitState{true, active.entry.exitCode}
			}
			if tm := terminalByID(a.findWorkspace(wid), tid); tm != nil && !tm.Alive {
				return exitState{true, tm.ExitCode}
			}
			return exitState{}
		})
		ui.Show(func() bool { return exit.Get().exited }, func() {
			a.termExitedBar(t, wid, active.entry, func() int { return exit.Get().code })
		})
	})
	ui.Show(func() bool { return mount.Get().term == nil }, func() {
		type connectionStatus struct {
			entry      *termEntry
			connecting bool
			failed     bool
		}
		ui.DynamicOn(func() connectionStatus {
			layout()
			if e := mount.Get().entry; e != nil {
				return connectionStatus{e, e.connecting, e.err != ""}
			}
			return connectionStatus{}
		}, func(status connectionStatus) {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
				switch {
				case status.connecting:
					ui.Spinner()
					ui.Text(a.localeText("正在连接终端…")).Style(style.FontSize(12), style.TextColor(t.TextMuted))
				case status.failed:
					prefix := a.localeText("终端连接失败: ")
					ui.Text(func() string { a.observe(); return prefix() + status.entry.err }).Style(style.FontSize(12), style.TextColor(t.Danger))
					ui.PrimaryButton(a.localeText("重试连接")).Key("pane-retry-" + key).Style(style.Height(28)).
						OnClick(onUI(a, func() {
							if ws := a.findWorkspace(wid); ws != nil && a.termViews[key] == status.entry && a.cli != nil && a.connOK {
								a.dialTermEntry(status.entry, ws.Dir)
							}
						}))
				case status.entry == nil:
					ui.Text(a.localeText("终端未初始化")).Style(style.TextColor(t.TextMuted))
				default:
					ui.Text(a.localeText("终端未就绪")).Style(style.FontSize(12), style.TextColor(t.TextMuted))
				}
			})
		})
	})
}

func (a *app) termExitedBar(t *ui.Theme, wid string, entry *termEntry, exitCode func() int) {
	c := ui.Current()
	statusColor := func() style.Color {
		if exitCode() != 0 {
			return t.Danger
		}
		return t.TextMuted
	}
	ui.Row().Key("term-exited-"+entry.key).Style(style.Width(style.Fill), style.Height(36), style.Padding(0, 10), style.Gap(8), style.Align(style.Center),
		style.Background(t.Surface), style.BorderColor(t.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Text("○").Style(style.FontSize(11), style.TextColor(statusColor))
		format := a.localeText("进程已退出 (code=%d)")
		ui.Text(func() string { return fmt.Sprintf(format(), exitCode()) }).Style(style.FontSize(12), style.TextColor(statusColor))
		ui.Spacer()
		buttonStyle := style.Of(style.Height(24), style.Radius(radiusSm), style.FontSize(11))
		if tm := terminalByID(a.findWorkspace(wid), entry.tid); tm != nil && tm.Role == client.TerminalRoleDev {
			id := tm.DevID
			ui.PrimaryButton(a.localeText("↻ 重新启动")).Key("term-exit-dev-" + entry.key).Style(buttonStyle).
				OnClick(onUI(a, func() { a.startDevServer(wid, id, true) }))
			ui.Button(a.localeText("✕ 关闭标签页")).Key("term-exit-close-" + entry.key).Style(buttonStyle).
				OnClick(onUI(a, func() { a.closeTerminalTab(wid, entry.tid) }))
			return
		}
		if entry.tid != "agent" {
			ui.PrimaryButton(a.localeText("↻ 重新打开")).Key("term-exit-reopen-" + entry.key).Style(buttonStyle).
				OnClick(onUI(a, func() { a.reopenShellTab(wid, entry.tid) }))
			ui.Button(a.localeText("✕ 关闭标签页")).Key("term-exit-close-" + entry.key).Style(buttonStyle).
				OnClick(onUI(a, func() { a.closeTerminalTab(wid, entry.tid) }))
			return
		}
		resumeCmd := extractClaudeResumeCmd(entry.term.Text())
		if isSSHWorkspace(a.findWorkspace(wid)) {
			resumeCmd = "" // 会话在远端，本机续接不了
		}
		if resumeCmd != "" {
			ui.Button(a.localeText("复制 resume 命令")).Key("term-copy-resume-" + entry.key).Style(buttonStyle).Tooltip(resumeCmd).
				OnClick(func() {
					c.WriteClipboardThen(resumeCmd, func(err error) {
						if err != nil {
							a.notifyErr(tr("复制失败"), err)
						} else {
							a.notify(tr("已复制: ") + resumeCmd)
						}
					})
				})
		}
		session := func() string {
			a.observe()
			if ws := a.findWorkspace(wid); ws != nil {
				return ws.AgentSessionID
			}
			return ""
		}
		restart := onUI(a, func() { a.restartWorkspaceMain(wid) })
		ui.Show(func() bool { return session() != "" || resumeCmd != "" }, func() {
			ui.PrimaryButton(a.localeText("↻ 续接对话")).Key("term-exit-resume-" + entry.key).Style(buttonStyle).
				Tooltip(func() string {
					if id := session(); id != "" {
						return a.localeText("续接会话 ")() + id
					}
					return a.localeText("使用原生 session ID 续接上次对话")()
				}).OnClick(onUI(a, func() { a.resumeWorkspaceMain(wid) }))
			ui.Button(a.localeText("↻ 重启")).Key("term-exit-restart-" + entry.key).Style(buttonStyle).OnClick(restart)
		}, func() {
			ui.PrimaryButton(a.localeText("↻ 重启")).Key("term-exit-restart-" + entry.key).Style(buttonStyle).OnClick(restart)
		})
		ui.Show(func() bool { a.observe(); ws := a.findWorkspace(wid); return ws != nil && ws.Agent != "shell" }, func() {
			ui.Button(a.localeText("❯ 新开 Shell")).Key("term-exit-shell-" + entry.key).Style(buttonStyle).
				OnClick(onUI(a, func() { a.addShellTab(wid) }))
		})
		ui.Button(func() string {
			a.observe()
			if ws := a.findWorkspace(wid); ws != nil && ws.Kind == "worktree" {
				return a.localeText("归档 Worktree")()
			}
			return a.localeText("关闭工作区")()
		}).Key("term-exit-arch-"+entry.key).Style(buttonStyle, style.TextColor(t.Danger)).
			OnClick(onUI(a, func() { a.requestArchive(wid) }))
	})
}

func (a *app) trackTerminalSearch(focusedTerminal func() *terminal.Terminal) {
	open := binding(a, &a.termFinding)
	query := binding(a, &a.termQuery)
	index := binding(a, &a.termMatchIdx)
	type searchRequest struct {
		term  *terminal.Terminal
		open  bool
		query string
	}
	var searching *terminal.Terminal
	ui.OnCleanup(func() {
		if searching != nil {
			searching.EndSearch()
		}
	})
	ui.Watch(func() searchRequest {
		return searchRequest{focusedTerminal(), open.Get(), query.Get()}
	}, func(request, prev searchRequest) {
		if searching != nil && (!request.open || request.term != searching) {
			searching.EndSearch()
			searching = nil
		}
		if request.open {
			if request.term != prev.term || request.query != prev.query {
				a.termSearch = terminal.SearchStatus{}
				a.termMatchIdx = 0
				index.Set(0)
			}
			a.termQuery = request.query
			a.termLastQuery = request.query
			searching = request.term
			if searching != nil {
				searching.Search(request.query)
			}
		} else if prev.open {
			a.resetTermSearch()
			a.publish()
		}
	})
	ui.Watch(index.Get, func(value, _ int) {
		if !open.Peek() || searching == nil || searching != ui.Untrack(focusedTerminal) {
			return
		}
		status := searching.SearchStatus()
		if current := status.Selected - 1; status.Text == query.Peek() && status.Total > 1 && current >= 0 && value != current {
			if value == (current+1)%status.Total {
				searching.SearchNext()
			} else {
				searching.SearchPrevious()
			}
		}
	})
}

func (a *app) terminalFindBar() {
	open := binding(a, &a.termFinding)
	query := binding(a, &a.termQuery)
	index := binding(a, &a.termMatchIdx)

	ui.Show(open, func() {
		ui.Box().Key("term-find-bar").Style(style.Width(style.Fill), style.NoShrink(true)).MaterialFunc(func() ui.Material {
			a.observe()
			return glass.Glass{Style: glass.Regular, Tint: style.Hex(a.palette().Surface).Alpha(0.82)}
		}).Children(func() {
			// FindBar itself has an opaque Surface background. Scope a
			// transparent Surface to its controls so the glass shows through.
			ui.Themed(func() *ui.Theme {
				a.observe()
				theme := *a.mainTheme(ui.Current().Theme())
				theme.Surface = style.Transparent
				return &theme
			}).Style(style.Background(style.Transparent)).Children(func() {
				ui.FindBar(open, query, func() int {
					a.observe()
					if a.termSearch.Text == query.Get() {
						return a.termSearch.Total
					}
					return 0
				}, index)
			})
		})
	})
}

func (a *app) onTerminalSearch(st terminal.SearchStatus) {
	if st.Text != a.termLastQuery || a.termSearch == st {
		return
	}
	a.termSearch = st
	a.termMatchIdx = max(0, st.Selected-1)
	if c := a.uiCtx; c != nil {
		c.Post(a.publish)
	}
}

func (a *app) resetTermSearch() {
	a.termFinding = false
	a.termQuery = ""
	a.termLastQuery = ""
	a.termSearch = terminal.SearchStatus{}
	a.termMatchIdx = 0
	binding(a, &a.termFinding).Set(false)
	binding(a, &a.termQuery).Set("")
	binding(a, &a.termMatchIdx).Set(0)
}
