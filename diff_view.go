package main

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"agentor/client"
)

// diffTheme 构建与 Parallel Deck 深色工作台一致的 Diff 编辑器主题。
func diffTheme(t *ui.Theme) *editor.Theme {
	et := editor.DefaultTheme(t)
	et.Background = ui.Hex(tkTerminalBg)
	et.Text = ui.Hex(tkText)
	et.Added = ui.Hex(tkSuccess)
	et.Deleted = ui.Hex(tkDanger)
	et.Modified = ui.Hex(tkAccent)
	et.ActiveLine = ui.Hex(tkSurface)
	et.LineNumber = ui.Hex(tkMuted)
	et.ActiveLineNumber = ui.Hex(tkText)
	et.Selection = ui.Hex(tkAccent).Alpha(0.22)
	return et
}

// loadDiff 首次切 Diff 或主动刷新时异步采集。
func (a *app) loadDiff(id string) {
	if a.diffMap == nil {
		a.diffMap = map[string]*client.Diff{}
	}
	if a.diffFile == nil {
		a.diffFile = map[string]string{}
	}
	if a.diffLoad == nil {
		a.diffLoad = map[string]bool{}
	}
	if _, ok := a.diffMap[id]; ok || a.diffLoad[id] {
		return
	}
	a.diffLoad[id] = true
	go func() {
		d, err := a.cli.Diff(id)
		a.update(func() {
			delete(a.diffLoad, id)
			if err != nil {
				a.notifyErr("采集 diff 失败", err)
				return
			}
			a.diffMap[id] = &d
			a.clearDiffStates(id)
			if _, has := a.diffFile[id]; !has && len(d.Files) > 0 {
				a.diffFile[id] = d.Files[0].Path
			}
		})
	}()
}

// invalidateDiff 清空指定任务的 diff 数据与 DiffState 缓存。
func (a *app) invalidateDiff(id string) {
	delete(a.diffMap, id)
	a.clearDiffStates(id)
}

func (a *app) clearDiffStates(taskID string) {
	prefix := taskID + "\x00"
	for k := range a.diffStates {
		if strings.HasPrefix(k, prefix) {
			delete(a.diffStates, k)
		}
	}
}

// diffStateFor 返回并缓存指定任务某文件的 editor.DiffState。
// 若内容不是可解析的文本 unified diff（如二进制文件或无 hunk），返回 nil 走降级渲染。
func (a *app) diffStateFor(taskID string, f client.DiffFile) *editor.DiffState {
	if a.diffStates == nil {
		a.diffStates = map[string]*editor.DiffState{}
	}
	key := taskID + "\x00" + f.Path
	if st, ok := a.diffStates[key]; ok {
		return st
	}
	st := parseFileDiffState(f.Path, f.Content)
	a.diffStates[key] = st
	return st
}

// parseFileDiffState 将单个文件的 unified diff 解析为只读 editor.DiffState（带语言高亮与词级 diff）。
func parseFileDiffState(path, content string) *editor.DiffState {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	patches, err := editor.ParsePatch(content)
	if err != nil || len(patches) == 0 {
		return nil
	}
	merged := patches[0]
	for _, p := range patches[1:] {
		if p.Binary {
			merged.Binary = true
		}
		merged.Hunks = append(merged.Hunks, p.Hunks...)
	}
	if merged.Binary || len(merged.Hunks) == 0 {
		return nil
	}
	if merged.NewName == "" && merged.OldName == "" {
		merged.NewName = path
	}
	st := &editor.DiffState{
		Indicators:     editor.DiffClassic,
		Inline:         editor.DiffInlineWordAlt,
		KeepScrollbars: true,
	}
	st.SetPatch(merged)
	return st
}

// diffView 基于 MyGo v0.10.0 ui/editor.DiffView + ui.Split 构建专业 Diff 评审视图。
func (a *app) diffView(c *ui.Context, t *ui.Theme, tk *client.Task) {
	if a.diffLoad[tk.ID] {
		ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
			ui.Progress(c, -1).Width(180)
			ui.Text(c, "正在采集 diff…").TextColor(t.TextMuted)
		})
		return
	}
	d := a.diffMap[tk.ID]
	if d == nil || len(d.Files) == 0 {
		ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(tkTerminalBg)).Radius(8).Padding(16).Children(func() {
			ui.Text(c, "该任务暂无改动 — agent 尚未写入文件").TextColor(t.TextMuted)
		})
		return
	}

	// 确保当前选中文件存在于文件列表内。
	selPath := a.diffFile[tk.ID]
	selIdx := -1
	for i, f := range d.Files {
		if f.Path == selPath {
			selIdx = i
			break
		}
	}
	if selIdx < 0 {
		selIdx = 0
		selPath = d.Files[0].Path
		if a.diffFile == nil {
			a.diffFile = map[string]string{}
		}
		a.diffFile[tk.ID] = selPath
	}
	curFile := d.Files[selIdx]
	st := a.diffStateFor(tk.ID, curFile)
	if st != nil {
		if a.diffLayout == 1 {
			st.Layout = editor.DiffSplit
		} else {
			st.Layout = editor.DiffUnified
		}
		st.Wrap = a.diffWrap
		st.Theme = diffTheme(t)
	}

	if a.diffLeftSize <= 0 {
		a.diffLeftSize = 220
	}

	ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(tkTerminalBg)).Radius(8).Padding(10).Gap(8).Children(func() {
		// 统计与工具条：文件数/行数 + 统一/并排切换 + 换行 + 查找 + 刷新 + 复制
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Textf(c, "%d 个文件 · +%d −%d", len(d.Files), d.Add, d.Del).
				FontSize(12).TextColor(t.TextMuted)
			ui.Spacer(c)

			ui.Segmented(c.Key("diff-layout"), &a.diffLayout, "统一", "并排").Label("Diff 布局")
			ui.Toggle(c.Key("diff-wrap"), &a.diffWrap, "换行").FontSize(11)

			ui.Button(c.Key("diff-find"), "查找").FontSize(11).Disabled(st == nil).
				Tooltip("在当前 diff 中查找 ⌘F").
				OnClick(func() {
					if st != nil {
						st.Run(editor.Find)
					}
				})

			ui.Button(c.Key("diff-refresh"), "↻").Size(26, 26).Label("刷新 diff").
				Tooltip("重新采集 diff").
				OnClick(func() {
					a.invalidateDiff(tk.ID)
					a.loadDiff(tk.ID)
				})

			if ui.Button(c.Key("diff-copy"), "复制 diff").FontSize(11).Clicked() {
				c.WriteClipboardThen(d.Text, func(err error) {
					if err != nil {
						a.notifyErr("复制 diff 失败", err)
					} else {
						a.notify("已复制 diff")
					}
				})
			}
		})

		// 可拖拽左右分栏：左侧变更文件列表（虚拟列表）｜右侧 editor.DiffView
		ui.Split(c.Key("diff-split"), &a.diffLeftSize,
			func() {
				a.diffFileListView(c, t, tk.ID, d.Files, selIdx)
			},
			func() {
				a.diffContentView(c, t, tk.ID, curFile, st)
			},
		).SplitReset(220).Grow(1).FillWidth()
	})
}

func (a *app) diffFileListView(c *ui.Context, t *ui.Theme, taskID string, files []client.DiffFile, selIdx int) {
	a.diffFileRow = selIdx
	a.diffFileList.Selected = &a.diffFileRow
	a.diffFileList.Key = func(i int) any { return files[i].Path }
	a.diffFileList.Label = func(i int) string { return files[i].Path }

	list := ui.List(c.Key("diff-files"), &a.diffFileList, len(files)).
		Fill().Gap(2).Padding(2, 6, 2, 0).
		Rows(func(row ui.ListRow) {
			f := files[row.Index]
			bg := ui.Hex(tkSurface)
			fg := t.Text
			if row.Selected() {
				bg = t.Accent.Alpha(0.16)
				fg = t.Accent
			} else if row.Hovered() {
				bg = ui.Hex(tkSurfaceHov)
			}
			item := ui.Row(row.Context).FillWidth().Radius(6).Padding(6, 8, 6, 8).Gap(6).
				AlignItems(ui.Center).Background(bg).Tooltip(f.Path)
			if row.Selected() {
				item = item.Border(1, ui.Hex(tkAccent))
			}
			item.Children(func() {
				ui.Textf(row.Context, "+%d", f.Add).FontSize(11).Font("monospace").TextColor(ui.Hex(tkSuccess))
				ui.Textf(row.Context, "−%d", f.Del).FontSize(11).Font("monospace").TextColor(ui.Hex(tkDanger))
				ui.Text(row.Context, shortPath(f.Path)).FontSize(11).Font("monospace").TextColor(fg).SingleLine().Grow(1)
			})
		})

	if list.Changed() && a.diffFileRow >= 0 && a.diffFileRow < len(files) {
		a.diffFile[taskID] = files[a.diffFileRow].Path
	}
}

func (a *app) diffContentView(c *ui.Context, t *ui.Theme, taskID string, f client.DiffFile, st *editor.DiffState) {
	if st != nil {
		editor.DiffView(c.Key("diff-editor-"+taskID+"-"+f.Path), st).Fill()
		return
	}
	// 降级路径：二进制文件、空文件或无法解析为标准 hunk 的内容。
	ui.Scroll(c.Key("diff-fallback-"+f.Path)).Fill().Background(ui.Hex(tkTerminalBg)).Radius(6).Padding(10, 8, 10, 8).Children(func() {
		if strings.TrimSpace(f.Content) == "" {
			ui.Text(c, "该文件无文本 diff（可能是空文件或二进制文件）").FontSize(12).TextColor(t.TextMuted)
			return
		}
		for _, ln := range strings.Split(f.Content, "\n") {
			ui.Row(c).Gap(6).Children(func() {
				ui.Text(c, diffSign(ln)).FontSize(12).Font("monospace").TextColor(diffLineColor(t, ln))
				ui.Text(c, ln).FontSize(12).Font("monospace").TextColor(diffLineColor(t, ln))
			})
		}
	})
}

func shortPath(p string) string {
	const max = 28
	if len(p) <= max {
		return p
	}
	return "…" + p[len(p)-max+1:]
}

func diffSign(ln string) string {
	switch {
	case strings.HasPrefix(ln, "+"):
		return "+"
	case strings.HasPrefix(ln, "-"):
		return "−"
	default:
		return " "
	}
}

func diffLineColor(t *ui.Theme, ln string) ui.Color {
	switch {
	case strings.HasPrefix(ln, "@@"):
		return ui.Hex(tkAccent)
	case strings.HasPrefix(ln, "diff --git "),
		strings.HasPrefix(ln, "index "),
		strings.HasPrefix(ln, "+++ "),
		strings.HasPrefix(ln, "--- "):
		return t.TextMuted
	case strings.HasPrefix(ln, "+"):
		return ui.Hex(tkSuccess)
	case strings.HasPrefix(ln, "-"):
		return ui.Hex(tkDanger)
	default:
		return t.Text
	}
}
