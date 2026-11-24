package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"agentor/client"
)

// termEntry 持有单个后台 PTY 的前端 Terminal 渲染实例与 WebSocket 连接，
// 按 sid/tid 缓存，切会话或切 Tab 时不中断渲染与 scrollback。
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
	liveTitle       string
	notifyRingUntil time.Time
}

type splitDir int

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

// sessionUI 保存每个会话在前端的递归分屏树与聚焦窗格。
type sessionUI struct {
	root          *paneNode
	focusedPaneID string
	paneSeq       int
}

func (su *sessionUI) nextPaneID() string {
	su.paneSeq++
	return fmt.Sprintf("p%d", su.paneSeq)
}

func (su *sessionUI) leaves() []*paneNode {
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

func (su *sessionUI) findLeaf(id string) *paneNode {
	for _, l := range su.leaves() {
		if l.id == id {
			return l
		}
	}
	return nil
}

func (su *sessionUI) focusedLeaf() *paneNode {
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

func (su *sessionUI) findLeafByTID(tid string) *paneNode {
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

func (su *sessionUI) isSplit() bool {
	return su.root != nil && su.root.dir != splitNone
}

func (su *sessionUI) activeTID() string {
	if l := su.focusedLeaf(); l != nil {
		return l.activeTID
	}
	return ""
}

func (su *sessionUI) splitLeaf(leafID string, dir splitDir, newTID string) string {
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
	return right.id
}

func (su *sessionUI) prune() {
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
		if n.pct <= 5 || n.pct >= 95 {
			n.pct = 50
		}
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
}

func (su *sessionUI) closeLeafKeepMain(leafID string) []string {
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
	su.prune()
	return toClose
}

func (su *sessionUI) reconcile(terms []client.SessionTerminal) {
	if su.root == nil {
		su.root = &paneNode{id: su.nextPaneID(), pct: 50}
		su.focusedPaneID = su.root.id
	}
	valid := make(map[string]bool, len(terms))
	for _, tm := range terms {
		valid[tm.ID] = true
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
		if n.pct <= 5 || n.pct >= 95 {
			n.pct = 50
		}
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
}

func (a *app) sessionViewState(s *client.Session) *sessionUI {
	if a.sessionUIs == nil {
		a.sessionUIs = map[string]*sessionUI{}
	}
	su, ok := a.sessionUIs[s.ID]
	if !ok {
		su = &sessionUI{}
		a.sessionUIs[s.ID] = su
	}
	su.reconcile(s.Terminals)
	return su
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
			ShellIntegration: false,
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
				a.handleTerminalAlert(sid, tid, title, body, true)
			},
			OnBell: func() {
				a.handleTerminalAlert(sid, tid, "", "终端提醒", false)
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
	mainID := s.Terminals[0].ID
	if leaf := su.findLeafByTID(mainID); leaf != nil {
		leaf.activeTID = mainID
		su.focusedPaneID = leaf.id
	}
}

// activeTerminal 返回当前聚焦窗格对应的 Terminal 实例。
func (a *app) activeTerminal() *terminal.Terminal {
	s := a.selSession()
	if s == nil {
		return nil
	}
	su := a.sessionViewState(s)
	tid := su.activeTID()
	if e := a.termViews[termKey(s.ID, tid)]; e != nil {
		return e.term
	}
	return nil
}

// ── 终端动作（开新 shell、关 Tab、递归分屏、重启）──

func (a *app) addShellTab(sid string) {
	s := a.findSession(sid)
	paneID := ""
	if s != nil {
		if leaf := a.sessionViewState(s).focusedLeaf(); leaf != nil {
			paneID = leaf.id
		}
	}
	a.addShellTabInPane(sid, paneID)
}

func (a *app) addShellTabInPane(sid, paneID string) {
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
			if cur := a.findSession(sid); cur != nil {
				su := a.sessionViewState(cur)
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
				a.upsertSession(s)
			}
		})
	}()
}

func (a *app) closeTerminalTab(sid, tid string) {
	if sid == "" || tid == "" || tid == "agent" {
		return
	}
	if a.skipDial || a.cli == nil {
		if cur := a.findSession(sid); cur != nil {
			out := cur.Terminals[:0]
			for _, tm := range cur.Terminals {
				if tm.ID != tid {
					out = append(out, tm)
				}
			}
			cur.Terminals = out
			a.closeTermEntry(termKey(sid, tid))
			a.sessionViewState(cur)
		}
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

func (a *app) splitFocusedPane(dir splitDir) {
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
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
	s := a.findSession(sid)
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
	leaf := su.findLeaf(paneID)
	if leaf == nil {
		leaf = su.focusedLeaf()
	}
	if leaf == nil {
		return
	}
	targetPaneID := leaf.id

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
			s.Terminals = append(s.Terminals, client.SessionTerminal{
				ID: splitTID, Role: "shell", Title: "shell", Alive: true,
			})
		}
		su.splitLeaf(targetPaneID, dir, splitTID)
		su.reconcile(s.Terminals)
		return
	}

	go func() {
		tm, err := a.cli.AddTerminal(sid, "shell", "shell")
		if err != nil {
			a.update(func() { a.notifyErr("分屏创建终端失败", err) })
			return
		}
		updated, gErr := a.cli.GetSession(sid)
		a.update(func() {
			if cur := a.findSession(sid); cur != nil {
				csu := a.sessionViewState(cur)
				csu.splitLeaf(targetPaneID, dir, tm.ID)
			}
			if gErr == nil {
				a.upsertSession(updated)
				if cur := a.findSession(sid); cur != nil {
					a.sessionViewState(cur)
				}
			}
		})
	}()
}

func (a *app) closeSpecificPane(sid, paneID string) {
	s := a.findSession(sid)
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
	closed := su.closeLeafKeepMain(paneID)
	for _, tid := range closed {
		a.closeTerminalTab(sid, tid)
	}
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
		s := a.findSession(sid)
		if sid != a.selID {
			a.markLocalUnread(sid, title, body)
			shouldPushServer = !a.skipDial && a.cli != nil
		} else if s != nil {
			su := a.sessionViewState(s)
			activePaneTID := su.activeTID()
			if su.isSplit() && tid != activePaneTID {
				if entry := a.termViews[termKey(sid, tid)]; entry != nil {
					entry.notifyRingUntil = time.Now().Add(4 * time.Second)
				}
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
			if updated, err := a.cli.NotifySession(sid, title, body); err == nil {
				a.update(func() { a.upsertSession(updated) })
			}
		}()
	}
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
			if cur := a.findSession(sid); cur != nil {
				su := a.sessionViewState(cur)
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
				a.upsertSession(s)
				if cur := a.findSession(sid); cur != nil {
					a.sessionViewState(cur)
				}
			}
		})
	}()
}

// closeActivePaneOrTab 关闭当前聚焦标签（多标签时）或当前分屏窗格（⌘W，主终端不会被删）。
func (a *app) closeActivePaneOrTab() {
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
	leaf := su.focusedLeaf()
	if leaf == nil {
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
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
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
}

func (a *app) focusPaneDelta(delta int) {
	s := a.selSession()
	if s == nil {
		return
	}
	su := a.sessionViewState(s)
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

// ── 终端工作区视图（cmux 分窗格标签条，无全局冗余顶栏）──

func (a *app) termTabLabel(s *client.Session, tm *client.SessionTerminal) string {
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
		dir = liveSessionDir(s)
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

func (a *app) terminalWorkspace(c *ui.Context, t *ui.Theme, s *client.Session) {
	su := a.sessionViewState(s)

	ui.Column(c).Fill().Background(ui.Hex(tkTerminalBg)).Children(func() {
		if len(s.Terminals) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, "工作区暂无终端").TextColor(t.TextMuted)
			})
			return
		}
		a.renderPaneTree(c, t, s, su, su.root, su.isSplit(), true, true, true)
	})
}

func (a *app) renderPaneTree(c *ui.Context, t *ui.Theme, s *client.Session, su *sessionUI, node *paneNode, multiPane, atTop, atLeft, atRight bool) {
	if node == nil {
		return
	}
	if node.dir == splitNone {
		tm := a.findTerminal(s, node.activeTID)
		a.renderTermPane(c, t, s, su, node, tm, multiPane, atTop, atLeft, atRight)
		return
	}
	var first, second func()
	if node.dir == splitVertical {
		first = func() { a.renderPaneTree(c, t, s, su, node.first, true, atTop, atLeft, atRight) }
		second = func() { a.renderPaneTree(c, t, s, su, node.second, true, false, atLeft, atRight) }
		ui.SplitVerticalPercent(c.Key("sp-v-"+s.ID+"-"+node.id), &node.pct, first, second).
			SplitReset(50).Grow(1).Fill()
		return
	}
	first = func() { a.renderPaneTree(c, t, s, su, node.first, true, atTop, atLeft, false) }
	second = func() { a.renderPaneTree(c, t, s, su, node.second, true, atTop, false, atRight) }
	ui.SplitPercent(c.Key("sp-h-"+s.ID+"-"+node.id), &node.pct, first, second).
		SplitReset(50).Grow(1).Fill()
}

func (a *app) renderPaneTabBar(c *ui.Context, t *ui.Theme, s *client.Session, su *sessionUI, leaf *paneNode, multiPane, atTop, atLeft, atRight, hasTopAccent bool) {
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
		Background(ui.Hex(tkSidebarBg)).BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
	if atTop {
		row = row.DragWindow()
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
				tab := tabs.Tab(i).Padding(2, 8, 2, 8).Radius(6).Gap(5).AlignItems(ui.Center)
				if tip != "" && tip != label {
					tab.Tooltip(tip)
				}
				if i == prevIdx {
					tab.Background(ui.Hex(tkSurface)).Border(1, ui.Hex(tkBorderStrong))
				}
				tab.Children(func() {
					dotCol := ui.Hex(tkSuccess)
					if !alive {
						dotCol = ui.Hex(tkMuted)
					}
					ui.Text(c, "●").FontSize(8).TextColor(dotCol)
					fg := t.TextMuted
					if i == prevIdx {
						fg = ui.Hex(tkText)
					}
					ui.Text(c, label).FontSize(12).TextColor(fg).SingleLine()
					if item.ID != "agent" {
						ui.Button(c.Key("close-tab-"+leaf.id+"-"+item.ID), "×").Size(16, 16).Radius(4).FontSize(11).
							Background(ui.Transparent).TextColor(t.TextMuted).
							Label("关闭终端 "+label).
							OnClick(func() { a.closeTerminalTab(s.ID, item.ID) })
					}
				})
			}
		})
		if tabs.List.Changed() && activeIdx >= 0 && activeIdx < len(leaf.tabs) {
			leaf.activeTID = leaf.tabs[activeIdx]
			su.focusedPaneID = leaf.id
		}

		iconButton(c, "pane-add-"+leaf.id, iconPlus, 13, 22, 22, "新建终端标签页", "在此窗格新建标签页 ⌘T",
			t.TextMuted, ui.Transparent, false, func() {
				su.focusedPaneID = leaf.id
				a.addShellTabInPane(s.ID, leaf.id)
			})

		ui.Spacer(c)

		if !s.Alive && slices.Contains(leaf.tabs, "agent") {
			ui.Button(c.Key("pane-restart-main-"+leaf.id), "↻ 重启").Height(22).Radius(5).FontSize(11).
				Tooltip("主终端已退出，重新拉起（epoch +1）").
				OnClick(func() { a.restartSessionMain(s.ID) })
		}

		iconButton(c, "pane-split-h-"+leaf.id, iconSplitRight, 14, 24, 22, "左右分屏", "左右分屏 ⌘D",
			t.TextMuted, ui.Transparent, !a.connOK, func() {
				a.splitPane(s.ID, leaf.id, splitHorizontal)
			})
		iconButton(c, "pane-split-v-"+leaf.id, iconSplitDown, 14, 24, 22, "上下分屏", "上下分屏 ⇧⌘D",
			t.TextMuted, ui.Transparent, !a.connOK, func() {
				a.splitPane(s.ID, leaf.id, splitVertical)
			})

		if multiPane {
			iconButton(c, "pane-close-"+leaf.id, iconClose, 12, 22, 22, "关闭窗格", "关闭当前窗格 ⌘W",
				t.TextMuted, ui.Transparent, false, func() {
					a.closeSpecificPane(s.ID, leaf.id)
				})
		}

		if atTop && atRight {
			diffBg := ui.Transparent
			diffFg := t.TextMuted
			if a.diffOpen {
				diffBg = ui.Hex(tkAccent).Alpha(0.18)
				diffFg = ui.Hex(tkAccent)
			}
			ui.Button(c.Key("pane-diff"), "Diff").Height(24).Radius(6).FontSize(11).
				Background(diffBg).TextColor(diffFg).
				Disabled(!a.connOK).
				Tooltip("展开/收起右侧 Diff 评审抽屉 ⇧⌘G").
				OnClick(func() { a.diffOpen = !a.diffOpen })
		}
	})
}

func (a *app) renderTermPane(c *ui.Context, t *ui.Theme, s *client.Session, su *sessionUI, leaf *paneNode, tm *client.SessionTerminal, multiPane, atTop, atLeft, atRight bool) {
	if tm == nil {
		return
	}
	focused := su.focusedPaneID == leaf.id
	entry := a.ensureTermEntry(s, tm)

	hasNotifyRing := entry != nil && !entry.notifyRingUntil.IsZero() && c.Now().Before(entry.notifyRingUntil)
	if hasNotifyRing {
		c.After(entry.notifyRingUntil.Sub(c.Now()))
	} else if entry != nil && !entry.notifyRingUntil.IsZero() {
		entry.notifyRingUntil = time.Time{}
	}

	hasTopAccent := hasNotifyRing || (multiPane && focused)
	col := ui.Column(c.Key(fmt.Sprintf("pane-%s-%s", s.ID, leaf.id))).Fill().Background(ui.Hex(tkTerminalBg))
	if hasNotifyRing {
		col.BorderWidth(2, 0, 0, 0).BorderColor(ui.Hex(tkNotify))
	} else if multiPane && focused {
		col.BorderWidth(2, 0, 0, 0).BorderColor(ui.Hex(tkAccent))
	}
	if col.PressedInside() {
		su.focusedPaneID = leaf.id
		if entry != nil {
			entry.notifyRingUntil = time.Time{}
		}
	}

	col.Children(func() {
		a.renderPaneTabBar(c, t, s, su, leaf, multiPane, atTop, atLeft, atRight, hasTopAccent)

		if entry != nil && entry.term != nil && a.termFinding && (!multiPane || focused) {
			a.terminalFindBar(c, entry.term)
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
		if !multiPane || focused {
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
