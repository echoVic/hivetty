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

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/terminal"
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

func (a *app) findTerminal(s *client.Workspace, tid string) *client.WorkspaceTerminal {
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
	if e.term == nil && !e.connecting && e.err == "" && !a.skipDial && a.connOK {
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

	go func() {
		conn, err := newWSConnContextWithLinks(parent, base, sid, tid, func(ref reviewLink) {
			a.update(func() {
				a.recordDetectedReviewLink(sid, ref)
			})
		})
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
			ResizeByConn:     true,
			NoExitMessage:    true,
			ShellIntegration: false,
			Font:             a.terminalFont(),
			Padding:          terminal.Padding{X: 10, Y: 8},
			PaddingColor:     terminal.PaddingExtend,
			Theme:            a.terminalTheme(),
			DarkTheme:        a.terminalTheme(),
			OnClear: func(c terminal.Clear) bool {
				if c == terminal.ClearScreen {
					go func() { _ = conn.ClearScreen() }()
					return conn.Format() == "mirror"
				}
				return false
			},
			OnPaste: func(d transfer.Data) bool {
				return handleTerminalPaste(d, func(s string) {
					if cur := a.termViews[key]; cur != nil && cur.term != nil {
						cur.term.Paste(s)
					}
				})
			},
			OnTitle: func(title string) {
				title = strings.TrimSpace(title)
				a.update(func() {
					if cur, ok := a.termViews[key]; ok && cur.gen == gen {
						cur.liveTitle = title
					}
				})
			},
			OnNotify: func(title, body string) {
				a.handleTerminalAlert(sid, tid, title, body, true)
			},
			OnBell: func() {
				a.handleTerminalAlert(sid, tid, "", tr("终端提醒"), false)
			},
			OnZoom: a.onTerminalZoom,
			OnExit: func(code int) {
				a.update(func() { a.terminalConnEnded(key, gen, sid, tid, code) })
			},
			OnSearch: func(st terminal.SearchStatus) {
				if cur := a.activeTerminal(); cur != nil && a.termViews[key] != nil && a.termViews[key].term == cur {
					a.onTerminalSearch(st)
				}
			},
			OpenLink: func(link string) bool {
				dir := wsDir
				if cur := a.termViews[key]; cur != nil && cur.term != nil {
					if d := cur.term.Dir(); d != "" {
						dir = d
					}
				}
				return a.handleTerminalLink(link, dir)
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
		conn.Attach(term)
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
	if s == nil || tid == "" {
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
	if tid != "agent" {
		a.closeTerminalTab(sid, tid)
		return
	}
	s := a.findWorkspace(sid)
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
					entry.notifyRingUntil = time.Now().Add(4 * time.Second)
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

func (a *app) terminalWorkspace(c *ui.Context, t *ui.Theme, s *client.Workspace) {
	pal := a.palette()
	su := a.workspaceViewState(s)

	ui.Column(c).Fill().Background(ui.Hex(pal.TerminalBg)).Children(func() {
		if len(s.Terminals) == 0 && len(a.panelTabs[s.ID]) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, tr("工作区暂无终端")).TextColor(t.TextMuted)
			})
			return
		}
		if su.zoomedPaneID != "" && su.isSplit() {
			if leaf := su.findLeaf(su.zoomedPaneID); leaf != nil {
				a.renderTermPane(c, t, s, su, leaf, leaf.activeTID, false, true, true, true)
				return
			}
			su.zoomedPaneID = ""
		}
		a.renderPaneTree(c, t, s, su, su.root, su.isSplit(), true, true, true)
	})
}

func (a *app) renderPaneTree(c *ui.Context, t *ui.Theme, s *client.Workspace, su *workspaceUI, node *paneNode, multiPane, atTop, atLeft, atRight bool) {
	if node == nil {
		return
	}
	if node.dir == splitNone {
		a.renderTermPane(c, t, s, su, node, node.activeTID, multiPane, atTop, atLeft, atRight)
		return
	}
	var first, second func()
	if node.dir == splitVertical {
		node.pct = clampPanePct(node.pct)
		first = func() { a.renderPaneTree(c, t, s, su, node.first, true, atTop, atLeft, atRight) }
		second = func() { a.renderPaneTree(c, t, s, su, node.second, true, false, atLeft, atRight) }
		sp := ui.SplitVerticalPercent(c.Key("sp-v-"+s.ID+"-"+node.id), &node.pct, first, second).
			SplitReset(50).Grow(1).Fill()
		if sp.Changed() {
			node.pct = clampPanePct(node.pct)
			a.saveLayoutIfChanged()
		}
		return
	}
	node.pct = clampPanePct(node.pct)
	first = func() { a.renderPaneTree(c, t, s, su, node.first, true, atTop, atLeft, false) }
	second = func() { a.renderPaneTree(c, t, s, su, node.second, true, atTop, false, atRight) }
	sp := ui.SplitPercent(c.Key("sp-h-"+s.ID+"-"+node.id), &node.pct, first, second).
		SplitReset(50).Grow(1).Fill()
	if sp.Changed() {
		node.pct = clampPanePct(node.pct)
		a.saveLayoutIfChanged()
	}
}

func (a *app) renderPaneTabBar(c *ui.Context, t *ui.Theme, s *client.Workspace, su *workspaceUI, leaf *paneNode, multiPane, atTop, atLeft, atRight, hasTopAccent bool) {
	pal := a.palette()
	barH := float32(30)
	if atTop {
		barH = titleBarHeight
	}
	if hasTopAccent {
		barH -= 2
	}
	leftPad := float32(8)
	collapsedTopLeft := atTop && atLeft && !a.sidebarOpen
	if collapsedTopLeft {
		if bar := c.TitleBar(); bar.Left > 0 {
			leftPad = bar.Left + 8
		}
	}

	row := ui.Row(c).FillWidth().Height(barH).Padding(0, 8, 0, leftPad).Gap(4).AlignItems(ui.Center).
		Background(ui.Hex(pal.SidebarBg)).BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
	if atTop {
		row = row.DragWindow()
	}
	if p, over := ui.DragOver[draggedTermTab](row); over && p.wid == s.ID && p.paneID != leaf.id {
		row.BorderWidth(0, 0, 2, 0).BorderColor(ui.Hex(pal.Accent))
	}
	row.Children(func() {
		if collapsedTopLeft {
			a.titleBarQuickControls(c, t)
			ui.Box(c).Size(1, 16).Background(t.Border)
		}

		activeIdx := slices.Index(leaf.tabs, leaf.activeTID)
		if activeIdx < 0 {
			activeIdx = 0
		}
		prevIdx := activeIdx
		tabs := ui.TabsBase(c.Key("pane-tabs-"+s.ID+"-"+leaf.id), &activeIdx, len(leaf.tabs))
		tabs.List.Gap(4).AlignItems(ui.Center).Children(func() {
			for i, tid := range leaf.tabs {
				if pt := a.panelTab(s.ID, tid); pt != nil {
					label := a.panelTabLabel(s, pt)
					tip := a.panelTabTooltip(s, pt)
					tab := tabs.Tab(i).Padding(2, 8, 2, 8).Radius(radiusSm).Gap(5).AlignItems(ui.Center)
					if tip != "" && tip != label {
						tab.Tooltip(tip)
					}
					if i == prevIdx {
						tab.Background(ui.Hex(pal.SurfaceSel))
					}
					tab.Drag(draggedTermTab{wid: s.ID, paneID: leaf.id, tid: pt.ID})
					if tab.Dragging() {
						tab.Opacity(0.55)
					}
					if p, over := ui.DragOver[draggedTermTab](tab); over && p.wid == s.ID && p.tid != pt.ID {
						tab.BorderWidth(0, 0, 0, 2).BorderColor(ui.Hex(pal.Accent))
					}
					tab.Children(func() {
						icCol := t.TextMuted
						fg := t.TextMuted
						tabW := uiWeightRegular
						if i == prevIdx {
							icCol = ui.Hex(pal.Accent)
							fg = ui.Hex(pal.Text)
							tabW = uiWeightMedium
						}
						a.renderPanelTabBarIcon(c, pt, icCol)
						ui.Text(c, label).FontSize(12).FontWeight(tabW).TextColor(fg).SingleLine()
						ui.Button(c.Key("close-tab-"+leaf.id+"-"+pt.ID), "×").Size(16, 16).Radius(radiusXs).FontSize(11).
							Background(ui.Transparent).TextColor(t.TextMuted).
							Label(tr("关闭标签页 ") + label).
							OnClick(func() { a.closePanelTab(s.ID, pt.ID) })
					})
					if p, ok := ui.Drop[draggedTermTab](tab); ok && p.wid == s.ID {
						if p.paneID == leaf.id {
							if su.moveTabInPane(leaf.id, p.tid, i) {
								a.saveLayoutIfChanged()
							}
						} else if su.moveTabToPane(p.paneID, p.tid, leaf.id, i) {
							a.saveLayoutIfChanged()
						}
					}
					continue
				}
				item := a.findTerminal(s, tid)
				if item == nil {
					continue
				}
				label := a.termTabLabel(s, item)
				alive := item.Alive
				tip := item.LiveTitle
				if entry := a.termViews[termKey(s.ID, item.ID)]; entry != nil {
					if entry.exited {
						alive = false
					}
					if entry.liveTitle != "" {
						tip = entry.liveTitle
					}
				}
				if tip == "" {
					tip = item.Cwd
				}
				if item.StateReason.Detail != "" {
					if tip != "" {
						tip = trDaemon(item.StateReason.Detail) + " · " + tip
					} else {
						tip = trDaemon(item.StateReason.Detail)
					}
				}
				if item.StatusProgress != nil {
					tip = fmt.Sprintf("%d%% · %s", *item.StatusProgress, tip)
				}
				tab := tabs.Tab(i).Padding(2, 8, 2, 8).Radius(radiusSm).Gap(5).AlignItems(ui.Center)
				if tip != "" && tip != label {
					tab.Tooltip(tip)
				}
				if i == prevIdx {
					tab.Background(ui.Hex(pal.SurfaceSel))
				}
				tab.Drag(draggedTermTab{wid: s.ID, paneID: leaf.id, tid: item.ID})
				if tab.Dragging() {
					tab.Opacity(0.55)
				}
				if p, over := ui.DragOver[draggedTermTab](tab); over && p.wid == s.ID && p.tid != item.ID {
					tab.BorderWidth(0, 0, 0, 2).BorderColor(ui.Hex(pal.Accent))
				}
				tab.Children(func() {
					dotCol := ui.Hex(pal.TextFaint)
					switch {
					case !alive || item.AgentState == "exited":
						dotCol = ui.Hex(pal.Muted)
					case item.AgentState == "blocked":
						dotCol = ui.Hex(pal.Warn)
					case item.AgentState == "error":
						dotCol = ui.Hex(pal.Danger)
					case item.AgentState == "working":
						dotCol = ui.Hex(pal.Accent) // 进行中 = 薄荷
					case item.AgentState == "done":
						dotCol = ui.Hex(pal.Success) // 完成 = 绿
					}
					ui.Text(c, "●").FontSize(8).TextColor(dotCol)
					fg := t.TextMuted
					tabW := uiWeightRegular
					if i == prevIdx {
						fg = ui.Hex(pal.Text)
						tabW = uiWeightMedium
					}
					dispLabel := label
					if item.AgentState == "working" && item.StatusProgress != nil {
						dispLabel = fmt.Sprintf("%s %d%%", label, *item.StatusProgress)
					}
					ui.Text(c, dispLabel).FontSize(12).FontWeight(tabW).TextColor(fg).SingleLine()
					if item.ID != "agent" {
						ui.Button(c.Key("close-tab-"+leaf.id+"-"+item.ID), "×").Size(16, 16).Radius(radiusXs).FontSize(11).
							Background(ui.Transparent).TextColor(t.TextMuted).
							Label(tr("关闭终端 ") + label).
							OnClick(func() { a.closeTerminalTab(s.ID, item.ID) })
					}
				})
				if p, ok := ui.Drop[draggedTermTab](tab); ok && p.wid == s.ID {
					if p.paneID == leaf.id {
						if su.moveTabInPane(leaf.id, p.tid, i) {
							a.saveLayoutIfChanged()
						}
					} else if su.moveTabToPane(p.paneID, p.tid, leaf.id, i) {
						a.saveLayoutIfChanged()
					}
				}
			}
		})
		if tabs.List.Changed() && activeIdx >= 0 && activeIdx < len(leaf.tabs) {
			leaf.activeTID = leaf.tabs[activeIdx]
			su.focusedPaneID = leaf.id
			a.saveLayoutIfChanged()
		}

		addBtn := iconButton(c, "pane-add-"+leaf.id, iconPlus, 13, 22, 22, tr("新建终端标签页"), tr("在此窗格新建终端 ⌘T（右键可新建 Web / Diff / 文件 Tab）"),
			t.TextMuted, ui.Transparent, false, func() {
				su.focusedPaneID = leaf.id
				a.addShellTabInPane(s.ID, leaf.id)
			})
		addBtn.ContextMenu(func(m *ui.Menu) {
			if m.Item(tr("新建终端标签页 (⌘T)")).Chosen() {
				su.focusedPaneID = leaf.id
				a.addShellTabInPane(s.ID, leaf.id)
			}
			if m.Item(tr("打开 Diff 评审 (⇧⌘G)")).Chosen() {
				a.openDiffTabInPane(s.ID, leaf.id)
			}
			if m.Item(tr("新建 Web 预览 Tab")).Chosen() {
				a.openNewWebTabInPane(s.ID, leaf.id, a.defaultWebPreviewURL())
			}
			if m.Item(tr("打开文件 / Markdown…")).Chosen() {
				su.focusedPaneID = leaf.id
				a.openFileDialogForPreview()
			}
		})

		ui.Spacer(c)

		if su.zoomedPaneID == leaf.id && su.isSplit() {
			ui.Button(c.Key("pane-unzoom-"+leaf.id), tr("缩放中 ⇧⌘↩")).Height(22).Radius(radiusSm).FontSize(11).FontWeight(uiWeightMedium).
				Background(ui.Hex(pal.Accent).Alpha(0.18)).TextColor(ui.Hex(pal.Accent)).
				Tooltip(tr("还原分屏布局 ⇧⌘Enter")).
				OnClick(func() { a.togglePaneZoom() })
		}

		if !s.Alive && slices.Contains(leaf.tabs, "agent") {
			ui.Button(c.Key("pane-restart-main-"+leaf.id), tr("↻ 重启")).Height(22).Radius(radiusSm).FontSize(11).FontWeight(uiWeightMedium).
				Tooltip(tr("主终端已退出，重新拉起（epoch +1）")).
				OnClick(func() { a.restartWorkspaceMain(s.ID) })
		}

		iconButton(c, "pane-split-h-"+leaf.id, iconSplitRight, 14, 24, 22, tr("左右分屏"), tr("左右分屏 ⌘D"),
			t.TextMuted, ui.Transparent, !a.connOK, func() {
				a.splitPane(s.ID, leaf.id, splitHorizontal)
			})
		iconButton(c, "pane-split-v-"+leaf.id, iconSplitDown, 14, 24, 22, tr("上下分屏"), tr("上下分屏 ⇧⌘D"),
			t.TextMuted, ui.Transparent, !a.connOK, func() {
				a.splitPane(s.ID, leaf.id, splitVertical)
			})

		if multiPane {
			iconButton(c, "pane-close-"+leaf.id, iconClose, 12, 22, 22, tr("关闭窗格"), tr("关闭当前窗格 ⌘W"),
				t.TextMuted, ui.Transparent, false, func() {
					a.closeSpecificPane(s.ID, leaf.id)
				})
		}

		if atTop && atRight {
			if links := a.workspaceReviewLinks(s.ID); len(links) > 0 {
				a.paneReviewPill(c, t, s.ID, links)
			}
			webActive := a.isWebTabActive(s.ID)
			webBg := ui.Transparent
			webFg := t.TextMuted
			if webActive {
				webBg = ui.Hex(pal.Accent).Alpha(0.18)
				webFg = ui.Hex(pal.Accent)
			}
			webLbl := "Web"
			if len(s.Ports) > 0 {
				webLbl = fmt.Sprintf(":%d", s.Ports[0])
			}
			ui.Button(c.Key("pane-web"), webLbl).Height(24).Radius(radiusSm).FontSize(11).FontWeight(uiWeightMedium).
				Background(webBg).TextColor(webFg).
				Disabled(!a.connOK).
				Label(tr("Web 预览")).Tooltip(tr("分屏打开 WebView 预览 Tab（右键再开一个）")).
				ContextMenu(func(m *ui.Menu) {
					if m.Item(tr("新建独立 Web 预览 Tab")).Chosen() {
						a.openNewWebTab(a.defaultWebPreviewURL())
					}
				}).
				OnClick(func() {
					a.openWebPreview(a.defaultWebPreviewURL())
				})

			diffBg := ui.Transparent
			diffFg := t.TextMuted
			if a.isDiffTabActive(s.ID) {
				diffBg = ui.Hex(pal.Accent).Alpha(0.18)
				diffFg = ui.Hex(pal.Accent)
			}
			ui.Button(c.Key("pane-diff"), "Diff").Height(24).Radius(radiusSm).FontSize(11).FontWeight(uiWeightMedium).
				Background(diffBg).TextColor(diffFg).
				Disabled(!a.connOK).
				Tooltip(tr("分屏打开/切换 Diff 评审 Tab ⇧⌘G")).
				OnClick(func() {
					a.toggleDiffTab()
				})
		}
	})
	if p, ok := ui.Drop[draggedTermTab](row); ok && p.wid == s.ID && p.paneID != leaf.id {
		if su.moveTabToPane(p.paneID, p.tid, leaf.id, -1) {
			a.saveLayoutIfChanged()
		}
	}
}

func (a *app) renderTermPane(c *ui.Context, t *ui.Theme, s *client.Workspace, su *workspaceUI, leaf *paneNode, activeTabID string, multiPane, atTop, atLeft, atRight bool) {
	pal := a.palette()
	pt := a.panelTab(s.ID, activeTabID)
	var tm *client.WorkspaceTerminal
	var entry *termEntry
	if pt == nil {
		tm = a.findTerminal(s, activeTabID)
		if tm == nil {
			return
		}
		entry = a.ensureTermEntry(s, tm)
	}
	focused := su.focusedPaneID == leaf.id

	hasNotifyRing := entry != nil && !entry.notifyRingUntil.IsZero() && c.Now().Before(entry.notifyRingUntil)
	if hasNotifyRing {
		c.After(entry.notifyRingUntil.Sub(c.Now()))
	} else if entry != nil && !entry.notifyRingUntil.IsZero() {
		entry.notifyRingUntil = time.Time{}
	}

	hasTopAccent := hasNotifyRing || (multiPane && focused)
	paneBg := ui.Hex(pal.TerminalBg)
	if pt != nil {
		paneBg = ui.Hex(pal.Surface)
	}
	col := ui.Column(c.Key(fmt.Sprintf("pane-%s-%s", s.ID, leaf.id))).Fill().Background(paneBg)
	if hasNotifyRing {
		col.BorderWidth(2, 0, 0, 0).BorderColor(ui.Hex(pal.Notify))
	} else if multiPane && focused {
		col.BorderWidth(2, 0, 0, 0).BorderColor(ui.Hex(pal.Accent))
	}
	if p, over := ui.DragOver[draggedTermTab](col); over && p.wid == s.ID && p.paneID != leaf.id {
		col.Border(2, ui.Hex(pal.Accent))
	}
	if col.PressedInside() {
		prevFocused := su.focusedPaneID
		su.focusedPaneID = leaf.id
		if entry != nil {
			entry.notifyRingUntil = time.Time{}
		}
		if prevFocused != leaf.id {
			a.saveLayoutIfChanged()
		}
	}

	col.Children(func() {
		a.renderPaneTabBar(c, t, s, su, leaf, multiPane, atTop, atLeft, atRight, hasTopAccent)

		if pt != nil {
			switch pt.Kind {
			case panelTabDiff:
				a.diffPanelBody(c, t, s)
			case panelTabWeb:
				a.webPanelBody(c, t, s, pt)
			case panelTabFile:
				a.filePanelBody(c, t, s, pt)
			}
			return
		}

		if entry != nil && entry.term != nil && a.termFinding && (!multiPane || focused) {
			a.terminalFindBar(c, entry.term)
		}

		if entry == nil {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, tr("终端未初始化")).TextColor(t.TextMuted)
			})
			return
		}
		if entry.connecting {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				ui.Spinner(c)
				ui.Text(c, tr("正在连接终端…")).FontSize(12).TextColor(t.TextMuted)
			})
			return
		}
		if entry.err != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				ui.Text(c, tr("终端连接失败: ")+entry.err).FontSize(12).TextColor(ui.Hex(pal.Danger))
				ui.PrimaryButton(c.Key("pane-retry-"+entry.key), tr("重试连接")).Height(28).
					OnClick(func() {
						entry.err = ""
						a.dialTermEntry(entry, s.Dir)
					})
			})
			return
		}
		if entry.term == nil {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, tr("终端未就绪")).FontSize(12).TextColor(t.TextMuted)
			})
			return
		}

		ui.Box(c.Key("tv-wrap-" + entry.key)).Grow(1).FillWidth().Children(func() {
			view := terminal.View(c.Key("tv-"+entry.key), entry.term).Fill()
			if !multiPane || focused {
				view.AutoFocus()
			}
			if link, isPath, at := entry.term.HoveredLink(); link != "" {
				dir := liveWorkspaceDir(s)
				if d := entry.term.Dir(); d != "" {
					dir = d
				}
				a.renderHoveredLinkPreview(c, t, dir, link, isPath, at, view.Bounds())
			}
		})

		isExited := !tm.Alive || entry.exited
		if isExited {
			exitCode := tm.ExitCode
			if entry.exited {
				exitCode = entry.exitCode
			}
			a.termExitedBar(c, t, s, tm, entry, exitCode)
		}
	})
	if p, ok := ui.Drop[draggedTermTab](col); ok && p.wid == s.ID && p.paneID != leaf.id {
		if su.moveTabToPane(p.paneID, p.tid, leaf.id, -1) {
			a.saveLayoutIfChanged()
		}
	}
}

func (a *app) termExitedBar(c *ui.Context, t *ui.Theme, s *client.Workspace, tm *client.WorkspaceTerminal, entry *termEntry, exitCode int) {
	pal := a.palette()
	statusCol := t.TextMuted
	if exitCode != 0 {
		statusCol = ui.Hex(pal.Danger)
	}
	ui.Row(c.Key("term-exited-"+entry.key)).FillWidth().Height(36).Padding(0, 10, 0, 10).Gap(8).
		AlignItems(ui.Center).Background(ui.Hex(pal.Surface)).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		ui.Text(c, "○").FontSize(11).TextColor(statusCol)
		ui.Textf(c, tr("进程已退出 (code=%d)"), exitCode).FontSize(12).TextColor(statusCol)
		ui.Spacer(c)

		if tm.ID == "agent" {
			var resumeCmd string
			if entry.term != nil {
				resumeCmd = extractClaudeResumeCmd(entry.term.Text())
				if resumeCmd != "" {
					if ui.Button(c.Key("term-copy-resume-"+entry.key), tr("复制 resume 命令")).Height(24).Radius(radiusSm).FontSize(11).
						Tooltip(resumeCmd).Clicked() {
						c.WriteClipboardThen(resumeCmd, func(err error) {
							if err != nil {
								a.notifyErr(tr("复制失败"), err)
							} else {
								a.notify(tr("已复制: ") + resumeCmd)
							}
						})
					}
				}
			}
			if s.AgentSessionID != "" || resumeCmd != "" {
				tip := tr("使用原生 session ID 续接上次对话")
				if s.AgentSessionID != "" {
					tip = tr("续接会话 ") + s.AgentSessionID
				}
				ui.PrimaryButton(c.Key("term-exit-resume-"+entry.key), tr("↻ 续接对话")).Height(24).Radius(radiusSm).FontSize(11).
					Tooltip(tip).OnClick(func() { a.resumeWorkspaceMain(s.ID) })
				ui.Button(c.Key("term-exit-restart-"+entry.key), tr("↻ 重启")).Height(24).Radius(radiusSm).FontSize(11).
					OnClick(func() { a.restartWorkspaceMain(s.ID) })
			} else {
				ui.PrimaryButton(c.Key("term-exit-restart-"+entry.key), tr("↻ 重启")).Height(24).Radius(radiusSm).FontSize(11).
					OnClick(func() { a.restartWorkspaceMain(s.ID) })
			}
			if s.Agent != "shell" {
				ui.Button(c.Key("term-exit-shell-"+entry.key), tr("❯ 新开 Shell")).Height(24).Radius(radiusSm).FontSize(11).
					OnClick(func() { a.addShellTab(s.ID) })
			}
			archLabel := tr("关闭工作区")
			if s.Kind == "worktree" {
				archLabel = tr("归档 Worktree")
			}
			ui.Button(c.Key("term-exit-arch-"+entry.key), archLabel).Height(24).Radius(radiusSm).FontSize(11).
				TextColor(ui.Hex(a.palette().Danger)).
				OnClick(func() { a.archiveWorkspace(s.ID) })
			return
		}

		ui.PrimaryButton(c.Key("term-exit-reopen-"+entry.key), tr("↻ 重新打开")).Height(24).Radius(radiusSm).FontSize(11).
			OnClick(func() { a.reopenShellTab(s.ID, tm.ID) })
		ui.Button(c.Key("term-exit-close-"+entry.key), tr("✕ 关闭标签页")).Height(24).Radius(radiusSm).FontSize(11).
			OnClick(func() { a.closeTerminalTab(s.ID, tm.ID) })
	})
}

func (a *app) terminalFindBar(c *ui.Context, term *terminal.Terminal) {
	if term == nil {
		return
	}
	prevIdx := a.termMatchIdx
	bar := ui.FindBar(c.Key("term-find-bar"), &a.termFinding, &a.termQuery, a.termSearch.Total, &a.termMatchIdx)
	if a.termFinding {
		bar.Material(glass.Glass{Style: glass.Regular, Tint: ui.Hex(a.palette().Surface).Alpha(0.82)})
	}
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
