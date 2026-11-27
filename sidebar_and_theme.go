package main

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// sheetModal 以无双层套壳的轻量 macOS Sheet 风格弹出弹窗。
// ui.DialogBase 已在内部包裹 panel.Children(...)，这里不要再重复调用 panel.Children。
func (a *app) sheetModal(c *ui.Context, open *bool, width float32, fn func(panel ui.Element)) {
	if !*open {
		return
	}
	pal := a.palette()
	winW, winH := c.Size()
	maxW := max(float32(320), winW-40)
	maxH := max(float32(280), winH-40)
	backAlpha := float32(0.52)
	shadowAlpha := float32(0.45)
	if !pal.Dark {
		backAlpha = 0.24
		shadowAlpha = 0.20
	}
	ui.DialogBase(c, open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, backAlpha))
		panel.Width(min(width, maxW)).MaxWidth(maxW).MaxHeight(maxH).
			Background(ui.Hex(pal.Surface)).
			Border(1, ui.Hex(pal.BorderStrong)).
			Radius(radiusLg).Clip().
			Shadow(0, 18, 42, 0, ui.RGBA(0, 0, 0, shadowAlpha))
		fn(panel)
	})
}

func (a *app) resolveDarkMode(c *ui.Context) bool {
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

func (a *app) palette() themePalette {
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
	a.notify("外观主题已切换为：" + themeModeLabel(next))
}

func themeModeLabel(mode string) string {
	switch normalizeThemeMode(mode) {
	case themeModeLight:
		return "浅色"
	case themeModeSystem:
		return "跟随系统"
	default:
		return "深色"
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
		return "_misc", "未分组"
	}
	raw := strings.TrimSpace(ws.RepoRoot)
	if raw == "" {
		raw = liveWorkspaceDir(ws)
	}
	if raw == "" {
		raw = strings.TrimSpace(ws.Dir)
	}
	if raw == "" {
		return "_misc", "未分组"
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
