package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/echoVic/hivetty/client"
)

type persistedPane struct {
	ID        string         `json:"id,omitempty"`
	Dir       splitDir       `json:"dir,omitempty"`
	Pct       float32        `json:"pct,omitempty"`
	First     *persistedPane `json:"first,omitempty"`
	Second    *persistedPane `json:"second,omitempty"`
	Tabs      []string       `json:"tabs,omitempty"`
	ActiveTID string         `json:"active_tid,omitempty"`
}

type persistedWorkspaceUI struct {
	Root          *persistedPane `json:"root,omitempty"`
	FocusedPaneID string         `json:"focused_pane_id,omitempty"`
	ZoomedPaneID  string         `json:"zoomed_pane_id,omitempty"`
	PaneSeq       int            `json:"pane_seq,omitempty"`
}

type persistedLayout struct {
	Version         int                             `json:"version"`
	SelectedWID     string                          `json:"selected_wid,omitempty"`
	LastDir         string                          `json:"last_dir,omitempty"`
	SidebarOpen     *bool                           `json:"sidebar_open,omitempty"`
	LeftSize        float32                         `json:"left_size,omitempty"`
	CenterPct       float32                         `json:"center_pct,omitempty"`
	TermFontFamily  string                          `json:"term_font_family,omitempty"`
	TermFontSize    float32                         `json:"term_font_size,omitempty"`
	TermLineHeight  float32                         `json:"term_line_height,omitempty"`
	TermLigatures   *bool                           `json:"term_ligatures,omitempty"`
	TermFontThicken *bool                           `json:"term_font_thicken,omitempty"`
	Workspaces      map[string]persistedWorkspaceUI `json:"workspaces,omitempty"`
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
	out := persistedLayout{
		Version:         3,
		SelectedWID:     a.selID,
		LastDir:         lastDir,
		SidebarOpen:     &sb,
		LeftSize:        a.leftSize,
		CenterPct:       a.centerPct,
		TermFontFamily:  strings.TrimSpace(a.termFontFamily),
		TermFontSize:    a.currentTermFontSize(),
		TermLineHeight:  a.currentTermLineHeight(),
		TermLigatures:   &lig,
		TermFontThicken: &thicken,
	}
	if len(a.workspaceUIs) > 0 {
		out.Workspaces = make(map[string]persistedWorkspaceUI, len(a.workspaceUIs))
		for wid, wu := range a.workspaceUIs {
			if wu == nil || wu.root == nil {
				continue
			}
			out.Workspaces[wid] = persistedWorkspaceUI{
				Root:          toPersistedPane(wu.root),
				FocusedPaneID: wu.focusedPaneID,
				ZoomedPaneID:  wu.zoomedPaneID,
				PaneSeq:       wu.paneSeq,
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
	if st.LeftSize > 0 {
		a.leftSize = clampSidebarWidth(st.LeftSize)
	}
	if st.CenterPct > 0 && st.CenterPct < 100 {
		a.centerPct = clampDiffPct(st.CenterPct)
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
		if st.TermFontThicken != nil {
			a.termFontThickenOff = !*st.TermFontThicken
		}
	}
	if st.TermLigatures != nil {
		a.termLigaturesOff = !*st.TermLigatures
	}
	if st.SelectedWID != "" {
		a.selID = st.SelectedWID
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
		}
	}
	a.lastLayoutJSON = string(raw)
}

func (a *app) reconcileLoadedLayout(wsList []client.Workspace) {
	alive := make(map[string]bool, len(wsList))
	for _, ws := range wsList {
		alive[ws.ID] = true
	}
	for wid := range a.workspaceUIs {
		if !alive[wid] {
			delete(a.workspaceUIs, wid)
		}
	}
	if a.selID != "" && !alive[a.selID] {
		a.selID = ""
	}
	if a.selID == "" && len(wsList) > 0 {
		a.selID = wsList[0].ID
	}
	for i := range wsList {
		a.workspaceViewState(&wsList[i])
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
