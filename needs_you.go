package main

import (
	"slices"
	"strings"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/style"
)

// ── 等你处理 ──
//
// 侧栏最上面列出停下来等人的终端：等确认的在前，出错的在后，写明在等什么，点一下就到。
// 不管工作区排在哪、分组有没有折叠都看得到；没有要处理的就不占地方。

type needsYouItem struct {
	wid, tid string
	name     string
	why      string // 在等什么
	what     string // 要点头的具体内容，如命令；可能为空
	failed   bool
}

// needsYou 按侧栏里的顺序列出要处理的终端，等确认的排在出错的前面。
func (a *app) needsYou() []needsYouItem {
	var blocked, failed []needsYouItem
	for i := range a.workspaces {
		s := &a.workspaces[i]
		terms := s.Terminals
		if len(terms) == 0 {
			terms = []client.WorkspaceTerminal{{ID: "agent", AgentState: s.AgentState, StateReason: s.StateReason}}
		}
		for ti := range terms {
			tm := &terms[ti]
			if tm.AgentState != "blocked" && tm.AgentState != "error" {
				continue
			}
			it := needsYouItem{
				wid: s.ID, tid: tm.ID, name: s.Name, failed: tm.AgentState == "error",
				why: trDaemon(strings.TrimSpace(tm.StateReason.Detail)), what: strings.TrimSpace(tm.StateReason.Subject),
			}
			if it.name == "" {
				it.name = s.Branch
			}
			if it.failed {
				failed = append(failed, it)
			} else {
				blocked = append(blocked, it)
			}
		}
	}
	return append(blocked, failed...)
}

type needsYouSnapshot struct {
	items   []needsYouItem
	palette themePalette
	locale  string
}

func (a *app) needsYouSection(t *ui.Theme) {
	snap := ui.NewMemoFunc(func() needsYouSnapshot {
		a.observe()
		return needsYouSnapshot{items: a.needsYou(), palette: a.palette(), locale: a.uiLocale.Get()}
	}, func(x, y needsYouSnapshot) bool {
		return x.palette == y.palette && x.locale == y.locale && slices.Equal(x.items, y.items)
	})
	ui.Dynamic(func() {
		st := snap.Get()
		if len(st.items) == 0 {
			return
		}
		pal := st.palette
		ui.Column().Key("needs-you").Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(4, 8, 6, 8), style.Gap(3),
			style.BorderColor(t.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(20), style.Padding(0, 6), style.Gap(5), style.Align(style.Center)).Children(func() {
				ui.Text(tr("等你处理")).Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(style.Hex(pal.Warn)))
				ui.Textf("%d", len(st.items)).Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(style.Hex(pal.TextFaint)))
			})
			ui.ScrollView().Key("needs-you-list").Style(style.Width(style.Fill), style.MaxHeight(224), style.Gap(3)).Children(func() {
				for _, it := range st.items {
					a.needsYouRow(t, pal, it)
				}
			})
		})
	})
}

func (a *app) needsYouRow(t *ui.Theme, pal themePalette, it needsYouItem) {
	mark, bg := pal.Honey, pal.HoneyBg
	if it.failed {
		mark, bg = pal.Danger, pal.SidebarBg
	}
	tip := it.name + "\n" + it.why
	if it.what != "" {
		tip += "\n" + it.what
	}
	row := ui.ButtonBase().Key("needs-you-"+it.wid+"-"+it.tid).Label(it.name+"："+it.why).Tooltip(tip).
		Style(style.Width(style.Fill), style.Padding(6, 10), style.Radius(radiusSm), style.Background(style.Hex(bg)),
			style.BorderWidth(0, 0, 0, 2), style.BorderColor(style.Hex(mark)), style.Hover(style.Background(style.Hex(pal.SurfaceHov))))
	row.OnClick(onUI(a, func() { a.jumpToTerminal(it.wid, it.tid) }))
	row.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			ui.Text(it.name).Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(style.Hex(pal.Text)), style.SingleLine(true))
			ui.Text(it.why).Style(style.FontSize(11), style.TextColor(style.Hex(pal.Muted)), style.SingleLine(true))
			if it.what != "" {
				ui.Text(it.what).Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.TextColor(style.Hex(pal.Muted)), style.SingleLine(true))
			}
		})
	})
}
