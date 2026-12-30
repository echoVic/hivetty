package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/echoVic/hivetty/client"
)

func workspaceIDs(list []client.Workspace) []string {
	if len(list) == 0 {
		return nil
	}
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	return ids
}

func moveWorkspaces(list []client.Workspace, rows []int, to int) []client.Workspace {
	if len(list) <= 1 || len(rows) == 0 {
		return list
	}
	seen := make(map[int]bool, len(rows))
	var valid []int
	for _, r := range rows {
		if r >= 0 && r < len(list) && !seen[r] {
			seen[r] = true
			valid = append(valid, r)
		}
	}
	if len(valid) == 0 {
		return list
	}
	sort.Ints(valid)
	if to < 0 {
		to = 0
	} else if to > len(list) {
		to = len(list)
	}
	beforeTo := 0
	for _, r := range valid {
		if r < to {
			beforeTo++
		}
	}
	moving := make([]client.Workspace, 0, len(valid))
	rest := make([]client.Workspace, 0, len(list)-len(valid))
	for i, ws := range list {
		if seen[i] {
			moving = append(moving, ws)
		} else {
			rest = append(rest, ws)
		}
	}
	insertAt := to - beforeTo
	if insertAt < 0 {
		insertAt = 0
	} else if insertAt > len(rest) {
		insertAt = len(rest)
	}
	out := make([]client.Workspace, 0, len(list))
	out = append(out, rest[:insertAt]...)
	out = append(out, moving...)
	out = append(out, rest[insertAt:]...)
	return out
}

func applyWorkspaceOrder(list []client.Workspace, order []string) []client.Workspace {
	if len(list) <= 1 || len(order) == 0 {
		return list
	}
	byID := make(map[string]client.Workspace, len(list))
	for _, ws := range list {
		byID[ws.ID] = ws
	}
	placed := make(map[string]bool, len(list))
	out := make([]client.Workspace, 0, len(list))
	for _, id := range order {
		if placed[id] {
			continue
		}
		if ws, ok := byID[id]; ok {
			out = append(out, ws)
			placed[id] = true
		}
	}
	for _, ws := range list {
		if !placed[ws.ID] {
			out = append(out, ws)
		}
	}
	return out
}

type persistedPane struct {
	ID        string         `json:"id,omitempty"`
	Dir       splitDir       `json:"dir,omitempty"`
	Pct       float32        `json:"pct,omitempty"`
	First     *persistedPane `json:"first,omitempty"`
	Second    *persistedPane `json:"second,omitempty"`
	Tabs      []string       `json:"tabs,omitempty"`
	ActiveTID string         `json:"active_tid,omitempty"`
}

type persistedPanelTab struct {
	ID       string       `json:"id"`
	Kind     panelTabKind `json:"kind"`
	Title    string       `json:"title,omitempty"`
	URL      string       `json:"url,omitempty"`
	FilePath string       `json:"file_path,omitempty"`
	MDMode   int          `json:"md_mode,omitempty"`
}

type persistedWorkspaceUI struct {
	Root          *persistedPane      `json:"root,omitempty"`
	FocusedPaneID string              `json:"focused_pane_id,omitempty"`
	ZoomedPaneID  string              `json:"zoomed_pane_id,omitempty"`
	PaneSeq       int                 `json:"pane_seq,omitempty"`
	PanelTabs     []persistedPanelTab `json:"panel_tabs,omitempty"`
}

type persistedSessionTerminal struct {
	ID             string `json:"id"`
	Role           string `json:"role,omitempty"`
	Title          string `json:"title,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	AgentSessionID string `json:"agent_session_id,omitempty"`
	ResumeAgent    string `json:"resume_agent,omitempty"`
}

type persistedSessionWorkspace struct {
	ID             string                     `json:"id"`
	Name           string                     `json:"name"`
	Kind           string                     `json:"kind"`
	Dir            string                     `json:"dir"`
	Cwd            string                     `json:"cwd,omitempty"`
	RepoRoot       string                     `json:"repo_root,omitempty"`
	Branch         string                     `json:"branch,omitempty"`
	BaseBranch     string                     `json:"base_branch,omitempty"`
	SSHHost        string                     `json:"ssh_host,omitempty"`
	RemoteDir      string                     `json:"remote_dir,omitempty"`
	KeepRemote     bool                       `json:"keep_remote,omitempty"`
	Agent          string                     `json:"agent"`
	AgentSessionID string                     `json:"agent_session_id,omitempty"`
	ResumeAgent    string                     `json:"resume_agent,omitempty"`
	Terminals      []persistedSessionTerminal `json:"terminals,omitempty"`
	UI             *persistedWorkspaceUI      `json:"ui,omitempty"`
}

type persistedLayout struct {
	Version         int                             `json:"version"`
	SelectedWID     string                          `json:"selected_wid,omitempty"`
	WorkspaceOrder  []string                        `json:"workspace_order,omitempty"`
	WorkspaceTabs   map[string]workspaceTabState    `json:"workspace_tabs,omitempty"`
	LastDir         string                          `json:"last_dir,omitempty"`
	SidebarOpen     *bool                           `json:"sidebar_open,omitempty"`
	SidebarGrouped  *bool                           `json:"sidebar_grouped,omitempty"`
	CollapsedRepos  []string                        `json:"collapsed_repos,omitempty"`
	DiffTreeView    *bool                           `json:"diff_tree_view,omitempty"`
	ThemeMode       string                          `json:"theme_mode,omitempty"`
	TerminalScheme  string                          `json:"terminal_scheme,omitempty"`
	LeftSize        float32                         `json:"left_size,omitempty"`
	TermFontFamily  string                          `json:"term_font_family,omitempty"`
	TermFontSize    float32                         `json:"term_font_size,omitempty"`
	TermLineHeight  float32                         `json:"term_line_height,omitempty"`
	TermLigatures   *bool                           `json:"term_ligatures,omitempty"`
	TermFontThicken *bool                           `json:"term_font_thicken,omitempty"`
	DisabledAgents  []string                        `json:"disabled_agents,omitempty"`
	Workspaces      map[string]persistedWorkspaceUI `json:"workspaces,omitempty"`
	SavedSessions   []persistedSessionWorkspace     `json:"saved_sessions,omitempty"`
	SSHRecentHosts  []string                        `json:"ssh_recent_hosts,omitempty"`
	SSHNoKeep       bool                            `json:"ssh_no_keep,omitempty"`
	Review          reviewPrefs                     `json:"review,omitzero"`
}

func readLastWorkspaceDir(layoutPath string) string {
	if strings.TrimSpace(layoutPath) == "" {
		return ""
	}
	raw, err := os.ReadFile(layoutPath)
	if err != nil {
		return ""
	}
	var st persistedLayout
	if err := json.Unmarshal(raw, &st); err != nil {
		return ""
	}
	dir := strings.TrimSpace(st.LastDir)
	if dir == "" || dir == "/" {
		return ""
	}
	return dir
}

func defaultLayoutPath(listenAddr string) string {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	repl := strings.NewReplacer(":", "_", "/", "_", "\\", "_", " ", "_")
	name := repl.Replace(normalizeListenAddr(listenAddr))
	if name == "" {
		name = "default"
	}
	return filepath.Join(dir, "hivetty", "layout-"+name+".json")
}

func toPersistedPane(n *paneNode) *persistedPane {
	if n == nil {
		return nil
	}
	return &persistedPane{
		ID:        n.id,
		Dir:       n.dir,
		Pct:       n.pct,
		First:     toPersistedPane(n.first),
		Second:    toPersistedPane(n.second),
		Tabs:      append([]string(nil), n.tabs...),
		ActiveTID: n.activeTID,
	}
}

func fromPersistedPane(p *persistedPane) (*paneNode, int) {
	if p == nil {
		return nil, 0
	}
	pct := clampPanePct(p.Pct)
	n := &paneNode{
		id:        p.ID,
		dir:       p.Dir,
		pct:       pct,
		tabs:      append([]string(nil), p.Tabs...),
		activeTID: p.ActiveTID,
	}
	maxSeq := parsePaneSeq(p.ID)
	if n.dir != splitNone {
		var s1, s2 int
		n.first, s1 = fromPersistedPane(p.First)
		n.second, s2 = fromPersistedPane(p.Second)
		maxSeq = max(maxSeq, max(s1, s2))
		if n.first == nil && n.second == nil {
			n.dir = splitNone
		} else if n.first == nil {
			return n.second, maxSeq
		} else if n.second == nil {
			return n.first, maxSeq
		}
	}
	return n, maxSeq
}

func parsePaneSeq(id string) int {
	if !strings.HasPrefix(id, "p") {
		return 0
	}
	n, err := strconv.Atoi(id[1:])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (a *app) snapshotLayout() persistedLayout {
	sb := a.sidebarOpen
	lastDir := ""
	if s := a.selWorkspace(); s != nil {
		if d := liveWorkspaceDir(s); d != "" && d != "/" {
			lastDir = d
		}
	}
	if lastDir == "" && a.repoDir != "" && a.repoDir != "/" {
		lastDir = a.repoDir
	}
	lig := a.currentTermLigatures()
	thicken := a.currentTermThicken()
	dt := a.diffTreeView
	sg := a.sidebarGrouped
	out := persistedLayout{
		Version:         4,
		SelectedWID:     a.selID,
		WorkspaceOrder:  slices.Clone(a.workspaceOrder),
		LastDir:         lastDir,
		SidebarOpen:     &sb,
		SidebarGrouped:  &sg,
		CollapsedRepos:  a.sortedCollapsedRepos(),
		DiffTreeView:    &dt,
		ThemeMode:       normalizeThemeMode(a.themeMode),
		TerminalScheme:  a.termScheme,
		LeftSize:        a.leftSize,
		TermFontFamily:  strings.TrimSpace(a.termFontFamily),
		TermFontSize:    a.currentTermFontSize(),
		TermLineHeight:  a.currentTermLineHeight(),
		TermLigatures:   &lig,
		TermFontThicken: &thicken,
		DisabledAgents:  a.sortedDisabledAgents(),
		SSHRecentHosts:  slices.Clone(a.sshRecentHosts),
		SSHNoKeep:       a.sshNoKeep,
		Review:          a.reviewPrefs,
	}
	if len(out.WorkspaceOrder) == 0 && len(a.workspaces) > 0 {
		out.WorkspaceOrder = workspaceIDs(a.workspaces)
	}
	if len(a.workspaceUIs) > 0 {
		out.Workspaces = make(map[string]persistedWorkspaceUI, len(a.workspaceUIs))
		for wid, wu := range a.workspaceUIs {
			if wu == nil || wu.root == nil {
				continue
			}
			var ptabs []persistedPanelTab
			if m := a.panelTabs[wid]; len(m) > 0 {
				seen := map[string]bool{}
				for _, l := range wu.leaves() {
					for _, tid := range l.tabs {
						if !isPanelTabID(tid) || seen[tid] {
							continue
						}
						pt := m[tid]
						if pt == nil {
							continue
						}
						seen[tid] = true
						ptabs = append(ptabs, persistedPanelTab{
							ID:       pt.ID,
							Kind:     pt.Kind,
							Title:    pt.Title,
							URL:      pt.WebURL,
							FilePath: pt.FilePath,
							MDMode:   pt.FileMDMode,
						})
					}
				}
			}
			out.Workspaces[wid] = persistedWorkspaceUI{
				Root:          toPersistedPane(wu.root),
				FocusedPaneID: wu.focusedPaneID,
				ZoomedPaneID:  wu.zoomedPaneID,
				PaneSeq:       wu.paneSeq,
				PanelTabs:     ptabs,
			}
		}
	}
	if len(a.workspaces) > 0 && !a.restoringSession {
		a.savedSessions = a.captureSessionSnapshots()
	}
	if len(a.savedSessions) > 0 {
		out.SavedSessions = slices.Clone(a.savedSessions)
	}
	if len(a.workspaceTabs) > 0 {
		out.WorkspaceTabs = make(map[string]workspaceTabState, len(a.workspaceTabs))
		for _, ws := range a.workspaces {
			if tab, ok := a.workspaceTabs[ws.ID]; ok {
				out.WorkspaceTabs[ws.ID] = tab
			}
		}
		for _, saved := range a.savedSessions {
			if tab, ok := a.workspaceTabs[saved.ID]; ok {
				out.WorkspaceTabs[saved.ID] = tab
			}
		}
		for wid := range a.workspaceTabs {
			if _, kept := out.WorkspaceTabs[wid]; !kept {
				delete(a.workspaceTabs, wid)
			}
		}
	}
	return out
}

func (a *app) loadLayoutState() {
	if a.layoutPath == "" {
		return
	}
	raw, err := os.ReadFile(a.layoutPath)
	if err != nil {
		return
	}
	var st persistedLayout
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	if st.SidebarOpen != nil {
		a.sidebarOpen = *st.SidebarOpen
	}
	if st.SidebarGrouped != nil {
		a.sidebarGrouped = *st.SidebarGrouped
	}
	if len(st.CollapsedRepos) > 0 {
		if a.collapsedRepos == nil {
			a.collapsedRepos = map[string]bool{}
		}
		for _, k := range st.CollapsedRepos {
			if k = strings.TrimSpace(k); k != "" {
				a.collapsedRepos[k] = true
			}
		}
	}
	a.sshRecentHosts = slices.Clone(st.SSHRecentHosts)
	a.sshNoKeep = st.SSHNoKeep
	a.reviewPrefs = st.Review
	if st.DiffTreeView != nil {
		a.diffTreeView = *st.DiffTreeView
	}
	if strings.TrimSpace(st.ThemeMode) != "" {
		a.themeMode = normalizeThemeMode(st.ThemeMode)
		if a.themeMode == themeModeLight {
			a.activeDark = false
		} else if a.themeMode == themeModeDark {
			a.activeDark = true
		}
	}
	if name := strings.TrimSpace(st.TerminalScheme); name != "" {
		// 方案读不出来（比如自定义主题文件被删了）就退回跟随外观。
		if sch, err := loadTermScheme(name); err == nil {
			a.termScheme, a.scheme = name, sch
		}
	}
	if st.LeftSize > 0 {
		a.leftSize = clampSidebarWidth(st.LeftSize)
	}
	untouchedLegacyFont := strings.TrimSpace(st.TermFontFamily) == "" &&
		((st.Version < 2 && abs32(st.TermFontSize-13) < 0.01 && abs32(st.TermLineHeight-1.24) < 0.01) ||
			(st.Version == 2 && abs32(st.TermFontSize-13.5) < 0.01 && abs32(st.TermLineHeight-1.35) < 0.01))
	if strings.TrimSpace(st.TermFontFamily) != "" {
		a.termFontFamily = strings.TrimSpace(st.TermFontFamily)
	}
	if !untouchedLegacyFont {
		if st.TermFontSize >= minTermFontSize && st.TermFontSize <= maxTermFontSize {
			a.termFontSize = st.TermFontSize
		}
		if st.TermLineHeight >= minTermLineHeight && st.TermLineHeight <= maxTermLineHeight {
			a.termLineHeight = st.TermLineHeight
		}
		// v4 起应用默认不做系统的字体平滑，「加粗」才真正决定终端文字的粗细，默认关。
		// 更早的版本里这一项默认开着却几乎看不出区别，算不上用户的选择，升级时一律按关处理。
		if st.TermFontThicken != nil && st.Version >= 4 {
			a.termFontThicken = *st.TermFontThicken
		}
	}
	if st.TermLigatures != nil {
		a.termLigaturesOff = !*st.TermLigatures
	}
	if len(st.DisabledAgents) > 0 {
		if a.disabledAgents == nil {
			a.disabledAgents = map[string]bool{}
		}
		for _, name := range st.DisabledAgents {
			if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
				a.disabledAgents[key] = true
			}
		}
	}
	if len(st.SavedSessions) > 0 {
		a.savedSessions = slices.Clone(st.SavedSessions)
	}
	if st.SelectedWID != "" {
		a.selID = st.SelectedWID
	}
	if len(st.WorkspaceOrder) > 0 {
		a.workspaceOrder = slices.Clone(st.WorkspaceOrder)
	}
	for wid, tab := range st.WorkspaceTabs {
		a.storeWorkspaceTab(wid, tab)
	}
	if len(st.Workspaces) > 0 {
		if a.workspaceUIs == nil {
			a.workspaceUIs = map[string]*workspaceUI{}
		}
		for wid, ps := range st.Workspaces {
			root, maxSeq := fromPersistedPane(ps.Root)
			if root == nil {
				continue
			}
			seq := max(ps.PaneSeq, maxSeq)
			if seq <= 0 {
				seq = 1
			}
			a.workspaceUIs[wid] = &workspaceUI{
				root:          root,
				focusedPaneID: ps.FocusedPaneID,
				zoomedPaneID:  ps.ZoomedPaneID,
				paneSeq:       seq,
			}
			if len(ps.PanelTabs) > 0 {
				m := a.workspacePanelMap(wid)
				for _, item := range ps.PanelTabs {
					if !isPanelTabID(item.ID) {
						continue
					}
					if n := parsePanelTabSeq(item.ID); n > a.panelTabSeq {
						a.panelTabSeq = n
					}
					pt := &panelTab{
						ID:          item.ID,
						Kind:        item.Kind,
						Title:       item.Title,
						WebURL:      item.URL,
						WebURLInput: item.URL,
						FilePath:    item.FilePath,
						FileIsMD:    item.FilePath != "" && isMarkdownPath(item.FilePath),
						FileMDMode:  item.MDMode,
					}
					if pt.Kind == panelTabWeb && pt.Title == "" {
						pt.Title = webTabTitle(pt.WebURL)
					}
					m[pt.ID] = pt
				}
			}
		}
	}
	a.lastLayoutJSON = string(raw)
}

func parsePanelTabSeq(id string) int {
	i := strings.LastIndexByte(id, ':')
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(id[i+1:])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (a *app) reconcileLoadedLayout(wsList []client.Workspace) {
	a.setWorkspaceList(wsList)
	alive := make(map[string]bool, len(wsList))
	for _, ws := range wsList {
		alive[ws.ID] = true
	}
	for wid := range a.workspaceUIs {
		if !alive[wid] {
			delete(a.workspaceUIs, wid)
		}
	}
	for wid := range a.panelTabs {
		if !alive[wid] {
			a.closeWorkspacePanelTabs(wid)
		}
	}
	for i := range a.workspaces {
		a.workspaceViewState(&a.workspaces[i])
	}
}

func (a *app) saveLayoutIfChanged() {
	if a.layoutPath == "" {
		return
	}
	data, err := json.Marshal(a.snapshotLayout())
	if err != nil {
		return
	}
	s := string(data)
	if s == a.lastLayoutJSON {
		return
	}
	dir := filepath.Dir(a.layoutPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".layout-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, a.layoutPath); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	a.lastLayoutJSON = s
}
