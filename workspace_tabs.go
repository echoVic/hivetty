package main

import (
	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type workspaceTabState struct {
	Color  string `json:"color,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
}

type workspaceTabColor struct {
	id    string
	ansi  int
	label func() string
}

var workspaceTabColors = []workspaceTabColor{
	{"red", 1, func() string { return tr("红色") }},
	{"gold", 3, func() string { return tr("金色") }},
	{"green", 2, func() string { return tr("绿色") }},
	{"blue", 4, func() string { return tr("蓝色") }},
	{"purple", 5, func() string { return tr("紫色") }},
}

var workspacePinIcon = uiIcon{sf: "pin.fill", svg: svgIcon(`<path d="M5.4 2.5h5.2L10 7l2.5 2.6v1H3.5v-1L6 7z"/><path d="M8 10.6v3.2"/>`)}

func findWorkspaceTabColor(id string) *workspaceTabColor {
	for i := range workspaceTabColors {
		if workspaceTabColors[i].id == id {
			return &workspaceTabColors[i]
		}
	}
	return nil
}

func (a *app) storeWorkspaceTab(wid string, tab workspaceTabState) {
	if findWorkspaceTabColor(tab.Color) == nil {
		tab.Color = ""
	}
	if tab == (workspaceTabState{}) {
		delete(a.workspaceTabs, wid)
		return
	}
	if a.workspaceTabs == nil {
		a.workspaceTabs = make(map[string]workspaceTabState)
	}
	a.workspaceTabs[wid] = tab
}

func (a *app) setWorkspaceTabColor(wid, color string) {
	if a.findWorkspace(wid) == nil {
		return
	}
	tab := a.workspaceTabs[wid]
	tab.Color = color
	a.storeWorkspaceTab(wid, tab)
	a.saveLayoutIfChanged()
}

func (a *app) toggleWorkspacePinned(wid string) {
	if a.findWorkspace(wid) == nil {
		return
	}
	tab := a.workspaceTabs[wid]
	tab.Pinned = !tab.Pinned
	a.storeWorkspaceTab(wid, tab)
	// Stable partitioning puts a newly pinned row last among the pinned
	// rows and a newly unpinned row first among the unpinned rows.
	a.workspaces = a.pinnedWorkspacesFirst(a.workspaces)
	a.workspaceOrder = workspaceIDs(a.workspaces)
	a.saveLayoutIfChanged()
}

func (a *app) pinnedWorkspacesFirst(list []client.Workspace) []client.Workspace {
	if len(a.workspaceTabs) == 0 || len(list) < 2 {
		return list
	}
	ordered := make([]client.Workspace, 0, len(list))
	for _, ws := range list {
		if a.workspaceTabs[ws.ID].Pinned {
			ordered = append(ordered, ws)
		}
	}
	if len(ordered) == 0 || len(ordered) == len(list) {
		return list
	}
	for _, ws := range list {
		if !a.workspaceTabs[ws.ID].Pinned {
			ordered = append(ordered, ws)
		}
	}
	return ordered
}

func (a *app) setWorkspaceList(list []client.Workspace) {
	a.workspaces = a.pinnedWorkspacesFirst(applyWorkspaceOrder(list, a.workspaceOrder))
	if a.restoringSession || (len(list) == 0 && len(a.savedSessions) > 0) {
		return // Keep the source IDs available until desktop recovery remaps them.
	}
	a.workspaceOrder = workspaceIDs(a.workspaces)
	if a.findWorkspace(a.selID) == nil {
		a.selID = ""
		if len(a.workspaces) > 0 {
			a.selID = a.workspaces[0].ID
		}
	}
}

func (a *app) pinnedWorkspaceCount() int {
	for i, ws := range a.workspaces {
		if !a.workspaceTabs[ws.ID].Pinned {
			return i
		}
	}
	return len(a.workspaces)
}

func (a *app) reorderWorkspaceTabs(rows []int, to int) {
	boundary := a.pinnedWorkspaceCount()
	first, last := 0, boundary
	pinned, unpinned := false, false
	for _, row := range rows {
		if row >= 0 && row < len(a.workspaces) {
			pinned = pinned || row < boundary
			unpinned = unpinned || row >= boundary
		}
	}
	if pinned == unpinned {
		return // There is no single group to move.
	}
	if unpinned {
		first, last = boundary, len(a.workspaces)
	}
	a.workspaces = moveWorkspaces(a.workspaces, rows, max(first, min(last, to)))
	a.workspaceOrder = workspaceIDs(a.workspaces)
	a.saveLayoutIfChanged()
}

func (a *app) workspaceTabMenu(m *ui.Menu, wid string) {
	tab := a.workspaceTabs[wid]
	pin := tr("固定工作区")
	if tab.Pinned {
		pin = tr("取消固定工作区")
	}
	m.Item(pin).OnClick(onUI(a, func() { a.toggleWorkspacePinned(wid) }))
	m.Submenu(tr("标签颜色"), func(m *ui.Menu) {
		for _, color := range workspaceTabColors {
			m.Item(color.label()).Radio(color.id == tab.Color).
				OnClick(onUI(a, func() { a.setWorkspaceTabColor(wid, color.id) }))
		}
		m.Separator()
		m.Item(tr("清除颜色")).Disabled(tab.Color == "").OnClick(onUI(a, func() { a.setWorkspaceTabColor(wid, "") }))
	})
}

func workspaceTabIndicators(tab workspaceTabState, pal themePalette, bg style.Color, hovered func() bool) {
	indicator := func(base style.Color) func() style.Color {
		normal := workspaceTabIndicatorColor(base, bg)
		hover := workspaceTabIndicatorColor(base, style.Hex(pal.SurfaceHov))
		return func() style.Color {
			if hovered() {
				return hover
			}
			return normal
		}
	}
	if color := findWorkspaceTabColor(tab.Color); color != nil {
		label := trf("标签颜色：%s", color.label())
		base := style.Hex(paletteFor(pal.Dark).ANSI[color.ansi])
		ui.Box().Role(ui.RoleImage).Label(label).Tooltip(label).
			Style(style.Width(8), style.Height(8), style.NoShrink(true), style.Radius(4), style.Background(indicator(base)))
	}
	if tab.Pinned {
		label := tr("已固定工作区")
		ui.Box().Role(ui.RoleImage).Label(label).Tooltip(label).Style(style.NoShrink(true)).Children(func() {
			ui.DynamicOn(indicator(style.Hex(pal.Muted)), func(color style.Color) {
				renderUIIcon(workspacePinIcon, 11, color)
			})
		})
	}
}

func workspaceTabIndicatorColor(color, bg style.Color) style.Color {
	// Preserve the palette hue where possible, including over custom schemes.
	ink := readableOn(bg)
	for step := 0; step <= 10; step++ {
		if adjusted := color.Mix(ink, float32(step)/10); contrastRatio(adjusted, bg) >= 3 {
			return adjusted
		}
	}
	return ink
}
