package main

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

func (a *app) resolveDarkMode() bool {
	c := ui.Current()
	mode := normalizeThemeMode(a.themeMode)
	var isDark bool
	switch mode {
	case themeModeLight:
		isDark = false
	case themeModeDark:
		isDark = true
	default:
		isDark = true
		if c != nil && c.Theme() != nil {
			isDark = c.Theme().Dark
		}
	}
	if isDark != a.activeDark {
		a.activeDark = isDark
		a.applyTerminalThemeAll()
	}
	return isDark
}

// dialogPalette 是弹窗（设置、新建工作区、命令面板等）的配色，只看外观主题。
func (a *app) dialogPalette() themePalette {
	if normalizeThemeMode(a.themeMode) == themeModeLight {
		return lightPalette
	}
	if normalizeThemeMode(a.themeMode) == themeModeDark {
		return darkPalette
	}
	return paletteFor(a.activeDark)
}

func (a *app) setThemeMode(mode string) {
	norm := normalizeThemeMode(mode)
	a.themeMode = norm
	switch norm {
	case themeModeLight:
		if a.activeDark {
			a.activeDark = false
			a.applyTerminalThemeAll()
		}
	case themeModeDark:
		if !a.activeDark {
			a.activeDark = true
			a.applyTerminalThemeAll()
		}
	}
	if !a.skipDial {
		mygo.Theme.SetSource(themeSourceFor(norm))
	}
	a.saveLayoutIfChanged()
}

func (a *app) cycleThemeMode() {
	var next string
	switch normalizeThemeMode(a.themeMode) {
	case themeModeDark:
		next = themeModeLight
	case themeModeLight:
		next = themeModeSystem
	default:
		next = themeModeDark
	}
	a.setThemeMode(next)
	a.notify(tr("外观主题已切换为：") + themeModeLabel(next))
}

func themeModeLabel(mode string) string {
	switch normalizeThemeMode(mode) {
	case themeModeLight:
		return tr("浅色")
	case themeModeSystem:
		return tr("跟随系统")
	default:
		return tr("深色")
	}
}

func themeModeToIndex(mode string) int {
	switch normalizeThemeMode(mode) {
	case themeModeLight:
		return 1
	case themeModeSystem:
		return 2
	default:
		return 0
	}
}

func indexToThemeMode(idx int) string {
	switch idx {
	case 1:
		return themeModeLight
	case 2:
		return themeModeSystem
	default:
		return themeModeDark
	}
}

type repoGroup struct {
	key     string
	label   string
	indices []int
}

func (a *app) toggleSidebarGrouped() {
	a.sidebarGrouped = !a.sidebarGrouped
	a.saveLayoutIfChanged()
}

func (a *app) sortedCollapsedRepos() []string {
	if len(a.collapsedRepos) == 0 {
		return nil
	}
	out := make([]string, 0, len(a.collapsedRepos))
	for k, collapsed := range a.collapsedRepos {
		if collapsed && strings.TrimSpace(k) != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (a *app) toggleRepoCollapsed(repoKey string) {
	if repoKey == "" {
		return
	}
	if a.collapsedRepos == nil {
		a.collapsedRepos = map[string]bool{}
	}
	if a.collapsedRepos[repoKey] {
		delete(a.collapsedRepos, repoKey)
	} else {
		a.collapsedRepos[repoKey] = true
	}
	a.saveLayoutIfChanged()
}

func workspaceRepoGroup(ws *client.Workspace) (key, label string) {
	if ws == nil {
		return "_misc", tr("未分组")
	}
	if isSSHWorkspace(ws) {
		return "ssh:" + ws.SSHHost, "SSH · " + ws.SSHHost
	}
	raw := strings.TrimSpace(ws.RepoRoot)
	if raw == "" {
		raw = liveWorkspaceDir(ws)
	}
	if raw == "" {
		raw = strings.TrimSpace(ws.Dir)
	}
	if raw == "" {
		return "_misc", tr("未分组")
	}
	clean := filepath.Clean(raw)
	base := filepath.Base(clean)
	if base == "" || base == "/" || base == "." {
		base = clean
	}
	return clean, base
}

func groupWorkspacesByRepo(workspaces []client.Workspace) []repoGroup {
	if len(workspaces) == 0 {
		return nil
	}
	idxByKey := make(map[string]int, len(workspaces))
	groups := make([]repoGroup, 0, len(workspaces))
	for i := range workspaces {
		key, label := workspaceRepoGroup(&workspaces[i])
		if gi, ok := idxByKey[key]; ok {
			groups[gi].indices = append(groups[gi].indices, i)
			continue
		}
		idxByKey[key] = len(groups)
		groups = append(groups, repoGroup{
			key:     key,
			label:   label,
			indices: []int{i},
		})
	}
	return groups
}

type groupedSidebarRow struct {
	isHeader bool
	group    repoGroup
	wsIdx    int
}

func buildGroupedSidebarRows(workspaces []client.Workspace, collapsed map[string]bool) []groupedSidebarRow {
	groups := groupWorkspacesByRepo(workspaces)
	if len(groups) == 0 {
		return nil
	}
	rows := make([]groupedSidebarRow, 0, len(groups)+len(workspaces))
	for _, g := range groups {
		rows = append(rows, groupedSidebarRow{
			isHeader: true,
			group:    g,
			wsIdx:    -1,
		})
		if collapsed[g.key] {
			continue
		}
		for _, idx := range g.indices {
			rows = append(rows, groupedSidebarRow{
				group: g,
				wsIdx: idx,
			})
		}
	}
	return rows
}
