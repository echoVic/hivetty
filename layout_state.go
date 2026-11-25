package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agentor/client"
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

type persistedSessionUI struct {
	Root          *persistedPane `json:"root,omitempty"`
	FocusedPaneID string         `json:"focused_pane_id,omitempty"`
	ZoomedPaneID  string         `json:"zoomed_pane_id,omitempty"`
	PaneSeq       int            `json:"pane_seq,omitempty"`
}

type persistedLayout struct {
	Version      int                           `json:"version"`
	SelectedSID  string                        `json:"selected_sid,omitempty"`
	SidebarOpen  *bool                         `json:"sidebar_open,omitempty"`
	LeftSize     float32                       `json:"left_size,omitempty"`
	CenterPct    float32                       `json:"center_pct,omitempty"`
	TermFontSize float32                       `json:"term_font_size,omitempty"`
	Sessions     map[string]persistedSessionUI `json:"sessions,omitempty"`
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
	return filepath.Join(dir, "agentor", "layout-"+name+".json")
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
	pct := p.Pct
	if pct <= 5 || pct >= 95 {
		pct = 50
	}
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
	out := persistedLayout{
		Version:      1,
		SelectedSID:  a.selID,
		SidebarOpen:  &sb,
		LeftSize:     a.leftSize,
		CenterPct:    a.centerPct,
		TermFontSize: a.currentTermFontSize(),
	}
	if len(a.sessionUIs) > 0 {
		out.Sessions = make(map[string]persistedSessionUI, len(a.sessionUIs))
		for sid, su := range a.sessionUIs {
			if su == nil || su.root == nil {
				continue
			}
			out.Sessions[sid] = persistedSessionUI{
				Root:          toPersistedPane(su.root),
				FocusedPaneID: su.focusedPaneID,
				ZoomedPaneID:  su.zoomedPaneID,
				PaneSeq:       su.paneSeq,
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
	if st.LeftSize >= 160 && st.LeftSize <= 480 {
		a.leftSize = st.LeftSize
	}
	if st.CenterPct >= 25 && st.CenterPct <= 85 {
		a.centerPct = st.CenterPct
	}
	if st.TermFontSize >= minTermFontSize && st.TermFontSize <= maxTermFontSize {
		a.termFontSize = st.TermFontSize
	}
	if st.SelectedSID != "" {
		a.selID = st.SelectedSID
	}
	if len(st.Sessions) > 0 {
		if a.sessionUIs == nil {
			a.sessionUIs = map[string]*sessionUI{}
		}
		for sid, ps := range st.Sessions {
			root, maxSeq := fromPersistedPane(ps.Root)
			if root == nil {
				continue
			}
			seq := max(ps.PaneSeq, maxSeq)
			if seq <= 0 {
				seq = 1
			}
			a.sessionUIs[sid] = &sessionUI{
				root:          root,
				focusedPaneID: ps.FocusedPaneID,
				zoomedPaneID:  ps.ZoomedPaneID,
				paneSeq:       seq,
			}
		}
	}
	a.lastLayoutJSON = string(raw)
}

func (a *app) reconcileLoadedLayout(ss []client.Session) {
	alive := make(map[string]bool, len(ss))
	for _, s := range ss {
		alive[s.ID] = true
	}
	for sid := range a.sessionUIs {
		if !alive[sid] {
			delete(a.sessionUIs, sid)
		}
	}
	if a.selID != "" && !alive[a.selID] {
		a.selID = ""
	}
	if a.selID == "" && len(ss) > 0 {
		a.selID = ss[0].ID
	}
	for i := range ss {
		a.sessionViewState(&ss[i])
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
