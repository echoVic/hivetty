package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/echoVic/hivetty/client"
)

type panelTabKind string

const (
	panelTabDiff panelTabKind = "diff"
	panelTabWeb  panelTabKind = "web"
	panelTabFile panelTabKind = "file"
)

const diffPanelTabID = "panel:diff"

// panelTab 统一承接工作区窗格内的非终端功能标签（Diff 评审、WebView 预览、文件/Markdown 查看），
// 与终端共享同一个递归分屏树与标签栏交互模型（拖拽、分屏、⌘W 关闭、快捷键切换与布局持久化）。
type panelTab struct {
	ID    string
	Kind  panelTabKind
	Title string

	// WebView 预览状态
	WebURL      string
	WebURLInput string
	WebView     *mygo.WebView
	WebErr      string

	// 文件 / Markdown 预览状态
	FilePath    string
	FileContent string
	FileIsMD    bool
	FileMDMode  int // 0=渲染, 1=源码
	FileWrap    bool
	FileErr     string
	FileEditor  *editor.State
	FileMDOpts  markdown.Options
}

func isPanelTabID(id string) bool {
	return strings.HasPrefix(id, "panel:")
}

func (a *app) nextPanelTabID(kind panelTabKind) string {
	if kind == panelTabDiff {
		return diffPanelTabID
	}
	a.panelTabSeq++
	return fmt.Sprintf("panel:%s:%d", kind, a.panelTabSeq)
}

func (a *app) workspacePanelMap(wid string) map[string]*panelTab {
	if wid == "" {
		return nil
	}
	if a.panelTabs == nil {
		a.panelTabs = map[string]map[string]*panelTab{}
	}
	m, ok := a.panelTabs[wid]
	if !ok {
		m = map[string]*panelTab{}
		a.panelTabs[wid] = m
	}
	return m
}

func (a *app) panelTab(wid, tabID string) *panelTab {
	if wid == "" || !isPanelTabID(tabID) || a.panelTabs == nil {
		return nil
	}
	if m := a.panelTabs[wid]; m != nil {
		return m[tabID]
	}
	return nil
}

func (a *app) activePanelTab() *panelTab {
	s := a.selWorkspace()
	if s == nil {
		return nil
	}
	su := a.workspaceViewState(s)
	return a.panelTab(s.ID, su.activeTID())
}

func (a *app) hasDiffTab(wid string) bool {
	return a.panelTab(wid, diffPanelTabID) != nil
}

func (a *app) isDiffTabActive(wid string) bool {
	s := a.findWorkspace(wid)
	if s == nil {
		return false
	}
	su := a.workspaceViewState(s)
	return su.activeTID() == diffPanelTabID && a.hasDiffTab(wid)
}

func (a *app) isWebTabActive(wid string) bool {
	s := a.findWorkspace(wid)
	if s == nil {
		return false
	}
	su := a.workspaceViewState(s)
	pt := a.panelTab(wid, su.activeTID())
	return pt != nil && pt.Kind == panelTabWeb
}

// attachPanelTab 智能分屏打开 Panel Tab：
// 1. 若该 Tab 已存在于某个窗格，直接聚焦切换过去；
// 2. 若当前工作区只有一个窗格，自动向右水平拆出分屏打开（关闭全部右侧 Tab 时会自动合并回单屏）；
// 3. 若已有多个分屏，当聚焦窗格包含主 Agent 时优先放到右侧非 Agent 分屏中，避免遮挡 Agent 对话。
func (a *app) attachPanelTab(wid string, pt *panelTab) {
	if wid == "" || pt == nil || pt.ID == "" {
		return
	}
	m := a.workspacePanelMap(wid)
	m[pt.ID] = pt
	if s := a.findWorkspace(wid); s != nil {
		su := a.workspaceViewState(s)
		if existing := su.findLeafByTID(pt.ID); existing != nil {
			existing.activeTID = pt.ID
			su.focusedPaneID = existing.id
		} else {
			leaves := su.leaves()
			if len(leaves) == 1 && len(leaves[0].tabs) > 0 {
				su.splitLeaf(leaves[0].id, splitHorizontal, pt.ID)
			} else if len(leaves) > 0 {
				target := su.focusedLeaf()
				if target == nil || slices.Contains(target.tabs, "agent") {
					var panelLeaf, fallbackLeaf *paneNode
					for _, l := range leaves {
						if slices.Contains(l.tabs, "agent") {
							continue
						}
						fallbackLeaf = l
						for _, id := range l.tabs {
							if isPanelTabID(id) {
								panelLeaf = l
							}
						}
					}
					if panelLeaf != nil {
						target = panelLeaf
					} else if fallbackLeaf != nil {
						target = fallbackLeaf
					}
				}
				if target != nil {
					if !slices.Contains(target.tabs, pt.ID) {
						target.tabs = append(target.tabs, pt.ID)
					}
					target.activeTID = pt.ID
					su.focusedPaneID = target.id
				}
			}
		}
		su.zoomedPaneID = ""
		su.reconcile(s.Terminals, m)
	}
	a.saveLayoutIfChanged()
}

// attachPanelTabInPane 在指定窗格内打开或聚焦 Panel Tab（用于窗格 + 右键菜单等显式定向操作）。
func (a *app) attachPanelTabInPane(wid, paneID string, pt *panelTab) {
	if wid == "" || pt == nil || pt.ID == "" {
		return
	}
	m := a.workspacePanelMap(wid)
	m[pt.ID] = pt
	if s := a.findWorkspace(wid); s != nil {
		su := a.workspaceViewState(s)
		if existing := su.findLeafByTID(pt.ID); existing != nil {
			existing.activeTID = pt.ID
			su.focusedPaneID = existing.id
		} else {
			leaf := su.findLeaf(paneID)
			if leaf == nil {
				leaf = su.focusedLeaf()
			}
			if leaf != nil {
				if !slices.Contains(leaf.tabs, pt.ID) {
					leaf.tabs = append(leaf.tabs, pt.ID)
				}
				leaf.activeTID = pt.ID
				su.focusedPaneID = leaf.id
			}
		}
		su.zoomedPaneID = ""
		su.reconcile(s.Terminals, m)
	}
	a.saveLayoutIfChanged()
}

func (a *app) openDiffTab(wid string) {
	if wid == "" {
		return
	}
	pt := a.panelTab(wid, diffPanelTabID)
	if pt == nil {
		pt = &panelTab{
			ID:    diffPanelTabID,
			Kind:  panelTabDiff,
			Title: "Diff",
		}
	}
	a.attachPanelTab(wid, pt)
	a.loadDiff(wid)
}

func (a *app) openDiffTabInPane(wid, paneID string) {
	if wid == "" {
		return
	}
	pt := a.panelTab(wid, diffPanelTabID)
	if pt == nil {
		pt = &panelTab{
			ID:    diffPanelTabID,
			Kind:  panelTabDiff,
			Title: "Diff",
		}
	}
	a.attachPanelTabInPane(wid, paneID, pt)
	a.loadDiff(wid)
}

func (a *app) toggleDiffTab() {
	s := a.selWorkspace()
	if s == nil {
		return
	}
	if a.isDiffTabActive(s.ID) {
		a.closePanelTab(s.ID, diffPanelTabID)
		return
	}
	a.openDiffTab(s.ID)
}

func (a *app) closePanelTab(wid, tabID string) {
	if wid == "" || !isPanelTabID(tabID) {
		return
	}
	if m := a.panelTabs[wid]; m != nil {
		if pt := m[tabID]; pt != nil && pt.WebView != nil && !pt.WebView.IsDestroyed() {
			pt.WebView.Destroy()
		}
		delete(m, tabID)
	}
	if s := a.findWorkspace(wid); s != nil {
		su := a.workspaceViewState(s)
		if leaf := su.findLeafByTID(tabID); leaf != nil {
			if idx := slices.Index(leaf.tabs, tabID); idx >= 0 {
				leaf.tabs = slices.Delete(leaf.tabs, idx, idx+1)
				if leaf.activeTID == tabID && len(leaf.tabs) > 0 {
					leaf.activeTID = leaf.tabs[min(idx, len(leaf.tabs)-1)]
				}
			}
		}
		su.prune()
		su.reconcile(s.Terminals, a.panelTabs[wid])
	}
	a.saveLayoutIfChanged()
}

func (a *app) closeWorkspacePanelTabs(wid string) {
	if wid == "" || a.panelTabs == nil {
		return
	}
	if m := a.panelTabs[wid]; m != nil {
		for _, pt := range m {
			if pt != nil && pt.WebView != nil && !pt.WebView.IsDestroyed() {
				pt.WebView.Destroy()
			}
		}
		delete(a.panelTabs, wid)
	}
}

func (a *app) closeTab(wid, tabID string) {
	if isPanelTabID(tabID) {
		a.closePanelTab(wid, tabID)
		return
	}
	a.closeTerminalTab(wid, tabID)
}

func (a *app) panelTabLabel(s *client.Workspace, pt *panelTab) string {
	if pt == nil {
		return "Panel"
	}
	switch pt.Kind {
	case panelTabDiff:
		if s != nil && (s.DiffAdd > 0 || s.DiffDel > 0 || s.DiffFiles > 0) {
			return shortenTabTitle(fmt.Sprintf("Diff +%d −%d", s.DiffAdd, s.DiffDel), 20)
		}
		return "Diff"
	case panelTabWeb:
		if t := webTabTitle(pt.WebURL); t != "" {
			return shortenTabTitle(t, 22)
		}
		if pt.Title != "" {
			return shortenTabTitle(pt.Title, 22)
		}
		return "Web"
	case panelTabFile:
		if pt.Title != "" {
			return shortenTabTitle(pt.Title, 22)
		}
		return tr("文件")
	default:
		if pt.Title != "" {
			return shortenTabTitle(pt.Title, 22)
		}
		return "Panel"
	}
}

func (a *app) panelTabTooltip(s *client.Workspace, pt *panelTab) string {
	if pt == nil {
		return ""
	}
	switch pt.Kind {
	case panelTabDiff:
		if s != nil {
			d := a.diffMap[s.ID]
			if d != nil && len(d.Files) > 0 {
				return trf("Diff 评审 · %s · %d 文件 (+%d −%d)", s.Branch, len(d.Files), d.Add, d.Del)
			}
			if s.Branch != "" {
				return tr("Diff 评审 · ") + s.Branch
			}
		}
		return tr("Diff 评审")
	case panelTabWeb:
		if pt.WebURL != "" {
			return pt.WebURL
		}
		return tr("Web 预览")
	case panelTabFile:
		if pt.FilePath != "" {
			return pt.FilePath
		}
		return tr("文件预览")
	default:
		return pt.Title
	}
}

func (a *app) panelTabIcon(pt *panelTab) uiIcon {
	if pt == nil {
		return iconDocText
	}
	switch pt.Kind {
	case panelTabDiff:
		return iconGitDiff
	case panelTabWeb:
		return iconGlobe
	default:
		return iconDocText
	}
}

func webTabTitle(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return "Web"
	}
	if ref, ok := parseReviewLink(u); ok {
		return ref.ShortLabel()
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return shortenTabTitle(u, 20)
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if (host == "127.0.0.1" || host == "localhost" || host == "0.0.0.0") && port != "" {
		return ":" + port
	}
	if parsed.Host != "" {
		return parsed.Host
	}
	return "Web"
}

func (a *app) renderPanelTabBarIcon(c *ui.Context, pt *panelTab, col ui.Color) {
	renderUIIcon(c, a.panelTabIcon(pt), 11, col)
}
