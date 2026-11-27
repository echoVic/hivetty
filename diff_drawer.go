package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
)

// diffComment 表示挂在某文件某一行上的行内评审批注。
type diffComment struct {
	ID       string
	File     string
	Side     editor.DiffSide
	BufLine  int
	FileLine int
	Snippet  string
	Body     string
	Draft    string
	Editing  bool
}

// parsedFileDiff 保存 editor.DiffState 与 buffer 行号 -> 真实 1-based 文件行号的映射。
type parsedFileDiff struct {
	state    *editor.DiffState
	oldLines []int
	newLines []int
}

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

// loadDiff 首次打开 Diff 抽屉或主动刷新时异步采集。
func (a *app) loadDiff(sid string) {
	if a.diffMap == nil {
		a.diffMap = map[string]*client.Diff{}
	}
	if a.diffFile == nil {
		a.diffFile = map[string]string{}
	}
	if a.diffLoad == nil {
		a.diffLoad = map[string]bool{}
	}
	if _, ok := a.diffMap[sid]; ok || a.diffLoad[sid] {
		return
	}
	a.diffLoad[sid] = true
	go func() {
		d, err := a.cli.WorkspaceDiff(sid)
		a.update(func() {
			delete(a.diffLoad, sid)
			if err != nil {
				a.notifyErr("采集 diff 失败", err)
				return
			}
			a.diffMap[sid] = &d
			a.clearDiffStates(sid)
			if _, has := a.diffFile[sid]; !has && len(d.Files) > 0 {
				a.diffFile[sid] = d.Files[0].Path
			}
		})
	}()
}

// invalidateDiff 清空指定会话的 diff 数据与 DiffState 缓存。
func (a *app) invalidateDiff(sid string) {
	delete(a.diffMap, sid)
	a.clearDiffStates(sid)
}

func (a *app) clearDiffStates(sid string) {
	prefix := sid + "\x00"
	for k := range a.diffStates {
		if strings.HasPrefix(k, prefix) {
			delete(a.diffStates, k)
		}
	}
}

func (a *app) diffFor(sid string, f client.DiffFile) *parsedFileDiff {
	if a.diffStates == nil {
		a.diffStates = map[string]*parsedFileDiff{}
	}
	key := sid + "\x00" + f.Path
	if pd, ok := a.diffStates[key]; ok {
		return pd
	}
	pd := parseFileDiff(f.Path, f.Content)
	a.diffStates[key] = pd
	return pd
}

// parseFileDiff 将单个文件的 unified diff 解析为只读 editor.DiffState，并建立精准的行号映射。
func parseFileDiff(path, content string) *parsedFileDiff {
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

	var oldLines, newLines []int
	for _, h := range merged.Hunks {
		curOld := max(1, h.OldStart)
		curNew := max(1, h.NewStart)
		for _, l := range h.Lines {
			if l == "" || l[0] == '\\' {
				continue
			}
			if l[0] != '+' {
				oldLines = append(oldLines, curOld)
				curOld++
			}
			if l[0] != '-' {
				newLines = append(newLines, curNew)
				curNew++
			}
		}
	}

	st := &editor.DiffState{
		Indicators:     editor.DiffClassic,
		Inline:         editor.DiffInlineWordAlt,
		KeepScrollbars: true,
	}
	st.SetPatch(merged)
	return &parsedFileDiff{state: st, oldLines: oldLines, newLines: newLines}
}

func (pd *parsedFileDiff) fileLine(side editor.DiffSide, bufLine int) int {
	lines := pd.newLines
	if side == editor.DiffOld {
		lines = pd.oldLines
	}
	if bufLine >= 0 && bufLine < len(lines) {
		return lines[bufLine]
	}
	return bufLine + 1
}

func (pd *parsedFileDiff) snippet(side editor.DiffSide, bufLine int) string {
	buf := pd.state.New
	if side == editor.DiffOld {
		buf = pd.state.Old
	}
	if buf == nil || bufLine < 0 || bufLine >= buf.LineCount() {
		return ""
	}
	return strings.TrimSpace(buf.Line(bufLine))
}

// addCommentAt 点击 gutter `+` 后在指定行打开或新建批注编辑框。
func (a *app) addCommentAt(sid, file string, pd *parsedFileDiff, r editor.DiffLineRange) {
	if a.comments == nil {
		a.comments = map[string][]*diffComment{}
	}
	// 同一文件同一侧同一行已有批注时直接切到编辑态。
	for _, cm := range a.comments[sid] {
		if cm.File == file && cm.Side == r.Side && cm.BufLine == r.End {
			cm.Draft = cm.Body
			cm.Editing = true
			return
		}
	}
	a.commentSeq++
	cm := &diffComment{
		ID:       fmt.Sprintf("cm-%d", a.commentSeq),
		File:     file,
		Side:     r.Side,
		BufLine:  r.End,
		FileLine: pd.fileLine(r.Side, r.End),
		Snippet:  pd.snippet(r.Side, r.End),
		Editing:  true,
	}
	a.comments[sid] = append(a.comments[sid], cm)
}

func (a *app) deleteComment(sid, id string) {
	list := a.comments[sid]
	out := list[:0]
	for _, cm := range list {
		if cm.ID != id {
			out = append(out, cm)
		}
	}
	a.comments[sid] = out
}

func (a *app) findComment(sid, id string) *diffComment {
	for _, cm := range a.comments[sid] {
		if cm.ID == id {
			return cm
		}
	}
	return nil
}

func (a *app) savedComments(sid string) []*diffComment {
	var out []*diffComment
	for _, cm := range a.comments[sid] {
		if !cm.Editing && strings.TrimSpace(cm.Body) != "" {
			out = append(out, cm)
		}
	}
	return out
}

// diffDrawer 渲染右侧轻量 Orca Diff 评审抽屉（⇧⌘G 开合）：
// 统计工具栏 + 文件列表/DiffView + 行内批注 + 批注回流终端栏 + Worktree 裁决条。
func (a *app) diffDrawer(c *ui.Context, t *ui.Theme, s *client.Workspace) {
	curDir := liveWorkspaceDir(s)
	if a.diffCwd == nil {
		a.diffCwd = map[string]string{}
	}
	if prevDir := a.diffCwd[s.ID]; prevDir != "" && prevDir != curDir {
		a.invalidateDiff(s.ID)
	}
	a.diffCwd[s.ID] = curDir
	a.loadDiff(s.ID)
	d := a.diffMap[s.ID]

	ui.Column(c).FillHeight().Background(ui.Hex(tkSurface)).
		BorderWidth(0, 0, 0, 1).BorderColor(t.Border).Children(func() {
		// 抽屉头（与左侧栏及顶部终端标签栏 38px 齐平）
		ui.Row(c).FillWidth().Height(titleBarHeight).Padding(0, 12, 0, 12).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().Children(func() {
			ui.Text(c, "Diff 评审").FontSize(13).FontWeight(uiWeightSemibold)
			if curDir != "" {
				dirLabel := a.shortHomePath(curDir)
				if s.Branch != "" {
					dirLabel += " · " + s.Branch
				}
				ui.Text(c, dirLabel).FontSize(11).Font(uiMonoFontFamily).TextColor(t.TextMuted).SingleLine().Tooltip(curDir)
			}
			if d != nil && len(d.Files) > 0 {
				ui.Textf(c, "%d 文件 · +%d −%d", len(d.Files), d.Add, d.Del).
					FontSize(11).FontFeatures("tnum").TextColor(t.TextMuted)
			}
			ui.Spacer(c)
			iconButton(c, "diff-close", iconClose, 12, 24, 24, "关闭 Diff 抽屉", "收起 Diff 抽屉 ⇧⌘G",
				t.TextMuted, ui.Transparent, false, func() { a.diffOpen = false })
		})

		if a.diffLoad[s.ID] {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				ui.Progress(c, -1).Width(160)
				ui.Text(c, "正在采集 diff…").FontSize(12).TextColor(t.TextMuted)
			})
			if s.Kind == "worktree" {
				a.reviewFooter(c, t, s)
			}
			return
		}
		if d == nil || len(d.Files) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(16).Children(func() {
				ui.Text(c, "暂无改动").FontSize(13).TextColor(t.TextMuted)
				ui.Button(c.Key("diff-empty-refresh"), "↻ 刷新").Height(26).Radius(radiusSm).FontSize(11).
					OnClick(func() {
						a.invalidateDiff(s.ID)
						a.loadDiff(s.ID)
					})
			})
			if s.Kind == "worktree" {
				a.reviewFooter(c, t, s)
			}
			return
		}

		filtered := filterDiffFiles(d.Files, a.diffFileFilter)
		if a.diffFile == nil {
			a.diffFile = map[string]string{}
		}
		selPath := a.diffFile[s.ID]
		selFilteredIdx := -1
		for i, f := range filtered {
			if f.Path == selPath {
				selFilteredIdx = i
				break
			}
		}
		var curFile client.DiffFile
		if len(filtered) > 0 {
			if selFilteredIdx < 0 {
				selFilteredIdx = 0
				selPath = filtered[0].Path
				a.diffFile[s.ID] = selPath
			}
			curFile = filtered[selFilteredIdx]
		} else {
			selFullIdx := -1
			for i, f := range d.Files {
				if f.Path == selPath {
					selFullIdx = i
					break
				}
			}
			if selFullIdx < 0 {
				selFullIdx = 0
			}
			curFile = d.Files[selFullIdx]
		}
		pd := a.diffFor(s.ID, curFile)
		var st *editor.DiffState
		if pd != nil {
			st = pd.state
			if a.diffLayout == 1 {
				st.Layout = editor.DiffSplit
			} else {
				st.Layout = editor.DiffUnified
			}
			st.Wrap = a.diffWrap
			st.Font = a.diffFont()
			st.LineHeight = 1.5
			st.Theme = diffTheme(t)
			a.wireDiffAnnotations(s.ID, curFile.Path, pd)
		}

		// 工具栏
		ui.Row(c).FillWidth().Padding(6, 10, 6, 10).Gap(6).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Segmented(c.Key("diff-layout"), &a.diffLayout, "统一", "并排").Label("Diff 布局")
			ui.Toggle(c.Key("diff-wrap"), &a.diffWrap, "换行").FontSize(11)
			ui.Spacer(c)
			ui.Button(c.Key("diff-find"), "查找").Height(24).Radius(radiusSm).FontSize(11).Disabled(st == nil).
				OnClick(func() {
					if st != nil {
						st.Run(editor.Find)
					}
				})
			iconButton(c, "diff-refresh", iconRefresh, 12, 24, 24, "刷新 diff", "重新采集 diff",
				t.TextMuted, ui.Transparent, false, func() {
					a.invalidateDiff(s.ID)
					a.loadDiff(s.ID)
				})
			if ui.Button(c.Key("diff-copy"), "复制").Height(24).Radius(radiusSm).FontSize(11).
				Tooltip("复制完整 diff").Clicked() {
				c.WriteClipboardThen(d.Text, func(err error) {
					if err != nil {
						a.notifyErr("复制 diff 失败", err)
					} else {
						a.notify("已复制 diff")
					}
				})
			}
		})

		if len(d.Files) > 3 || a.diffFileFilter != "" {
			ui.Row(c).FillWidth().Padding(6, 8, 2, 8).Children(func() {
				ui.SearchField(c.Key("diff-file-filter"), &a.diffFileFilter).
					Label("筛选改动文件").Placeholder("筛选改动文件…").FillWidth()
			})
		}

		// 紧凑文件列表（横排/纵排：节省抽屉宽度给 DiffView）
		a.diffFileStrip(c, t, s.ID, filtered, selFilteredIdx)

		// Diff 主区
		if st != nil {
			editor.DiffView(c.Key("diff-editor-"+s.ID+"-"+curFile.Path), st).Grow(1).FillWidth()
		} else {
			a.diffFallbackView(c, t, curFile)
		}

		// 批注回流条（有已保存批注时显示）
		if saved := a.savedComments(s.ID); len(saved) > 0 {
			a.sendBackBar(c, t, s, saved)
		}

		// Worktree 裁决条（仅 worktree 工作区显示）
		if s.Kind == "worktree" {
			a.reviewFooter(c, t, s)
		}
	})
}

func (a *app) wireDiffAnnotations(sid, file string, pd *parsedFileDiff) {
	st := pd.state
	st.OnGutterButton = func(r editor.DiffLineRange) {
		a.addCommentAt(sid, file, pd, r)
	}
	st.Annotations = st.Annotations[:0]
	for _, cm := range a.comments[sid] {
		if cm.File != file {
			continue
		}
		h := float32(68)
		if cm.Editing {
			h = 94
		}
		st.Annotations = append(st.Annotations, editor.DiffAnnotation{
			Side:   cm.Side,
			Line:   cm.BufLine,
			Height: h,
			Key:    cm.ID,
		})
	}
	st.RenderAnnotation = func(ac *ui.Context, ann editor.DiffAnnotation) {
		id, _ := ann.Key.(string)
		cm := a.findComment(sid, id)
		if cm == nil {
			return
		}
		t := ac.Theme()
		ui.Column(ac.Key("ann-"+cm.ID)).Fill().Padding(6, 10, 6, 10).Gap(4).
			Background(ui.Hex(tkSurfaceHov)).Border(1, ui.Hex(tkAccent).Alpha(0.5)).Radius(radiusSm).
			Children(func() {
				if cm.Editing {
					in := ui.TextInput(ac.Key("ann-in-"+cm.ID), &cm.Draft).
						Placeholder(fmt.Sprintf("批注 L%d（Enter 保存，Esc 取消）…", cm.FileLine)).
						AutoFocus().FillWidth()
					if in.Submitted() && strings.TrimSpace(cm.Draft) != "" {
						cm.Body = strings.TrimSpace(cm.Draft)
						cm.Editing = false
					}
					if in.Shortcut(0, ui.KeyEscape) {
						if strings.TrimSpace(cm.Body) == "" {
							a.deleteComment(sid, cm.ID)
						} else {
							cm.Editing = false
						}
					}
					ui.Row(ac).FillWidth().Gap(6).Justify(ui.End).Children(func() {
						ui.Button(ac.Key("ann-cancel-"+cm.ID), "取消").Height(22).Radius(radiusXs).FontSize(11).
							OnClick(func() {
								if strings.TrimSpace(cm.Body) == "" {
									a.deleteComment(sid, cm.ID)
								} else {
									cm.Editing = false
								}
							})
						ui.PrimaryButton(ac.Key("ann-save-"+cm.ID), "保存").Height(22).Radius(radiusXs).FontSize(11).
							Disabled(strings.TrimSpace(cm.Draft) == "").
							OnClick(func() {
								cm.Body = strings.TrimSpace(cm.Draft)
								cm.Editing = false
							})
					})
					return
				}

				ui.Row(ac).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Textf(ac, "L%d", cm.FileLine).FontSize(10).FontWeight(uiWeightMedium).
						Font(uiMonoFontFamily).FontFeatures("tnum").
						TextColor(ui.Hex(tkAccent)).Padding(1, 5, 1, 5).Radius(radiusXs).
						Background(ui.Hex(tkAccent).Alpha(0.15))
					ui.Spacer(ac)
					ui.Button(ac.Key("ann-edit-"+cm.ID), "编辑").Height(20).Radius(radiusXs).FontSize(10).
						OnClick(func() {
							cm.Draft = cm.Body
							cm.Editing = true
						})
					ui.Button(ac.Key("ann-del-"+cm.ID), "删除").Height(20).Radius(radiusXs).FontSize(10).
						TextColor(ui.Hex(tkDanger)).
						OnClick(func() {
							a.deleteComment(sid, cm.ID)
						})
				})
				ui.Text(ac, cm.Body).FontSize(12).LineHeight(1.45).TextColor(t.Text)
			})
	}
}

func filterDiffFiles(files []client.DiffFile, query string) []client.DiffFile {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return files
	}
	out := make([]client.DiffFile, 0, len(files))
	for _, f := range files {
		if strings.Contains(strings.ToLower(f.Path), q) {
			out = append(out, f)
		}
	}
	return out
}

func (a *app) diffFileStrip(c *ui.Context, t *ui.Theme, sid string, files []client.DiffFile, selIdx int) {
	if len(files) == 0 {
		ui.Row(c).FillWidth().Height(30).Padding(4, 12, 4, 12).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, "无匹配文件").FontSize(11).TextColor(t.TextMuted)
		})
		return
	}
	a.diffFileRow = selIdx
	a.diffFileList.Selected = &a.diffFileRow
	a.diffFileList.Key = func(i int) any { return files[i].Path }
	a.diffFileList.Label = func(i int) string { return files[i].Path }

	maxH := float32(len(files)*28 + 8)
	if maxH > 132 {
		maxH = 132
	}
	list := ui.List(c.Key("diff-files"), &a.diffFileList, len(files)).
		FillWidth().Height(maxH).Gap(2).Padding(4, 8, 4, 8).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).
		Rows(func(row ui.ListRow) {
			f := files[row.Index]
			sel := row.Selected()
			bg := ui.Hex(tkBg)
			fg := ui.Hex(tkText)
			if sel {
				bg = ui.Hex(tkSurfaceSel)
			} else if row.Hovered() {
				bg = ui.Hex(tkSurfaceHov)
			}
			item := ui.Row(row.Context).FillWidth().Radius(t.Radius).Padding(4, 8, 4, 8).Gap(6).
				AlignItems(ui.Center).Background(bg).Tooltip(f.Path)
			if sel {
				item = item.Border(1, ui.Hex(tkAccent).Alpha(0.6))
			}
			item.Children(func() {
				ui.Textf(row.Context, "+%d", f.Add).FontSize(11).FontWeight(uiWeightMedium).
					Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(ui.Hex(tkSuccess))
				ui.Textf(row.Context, "−%d", f.Del).FontSize(11).FontWeight(uiWeightMedium).
					Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(ui.Hex(tkDanger))
				ui.Text(row.Context, shortPath(f.Path)).FontSize(11).Font(a.codeFontFamily()).TextColor(fg).SingleLine().Grow(1)
			})
		})

	if list.Changed() && a.diffFileRow >= 0 && a.diffFileRow < len(files) {
		a.diffFile[sid] = files[a.diffFileRow].Path
	}
}

func (a *app) diffFallbackView(c *ui.Context, t *ui.Theme, f client.DiffFile) {
	ui.Scroll(c.Key("diff-fallback-"+f.Path)).Grow(1).FillWidth().
		Background(ui.Hex(tkTerminalBg)).Padding(10, 8, 10, 8).Children(func() {
		if strings.TrimSpace(f.Content) == "" {
			ui.Text(c, "该文件无文本 diff（可能是空文件或二进制文件）").FontSize(12).TextColor(t.TextMuted)
			return
		}
		for _, ln := range strings.Split(f.Content, "\n") {
			ui.Row(c).Gap(6).Children(func() {
				ui.Text(c, diffSign(ln)).FontSize(12).LineHeight(1.45).Font(a.codeFontFamily()).TextColor(diffLineColor(t, ln))
				ui.Text(c, ln).FontSize(12).LineHeight(1.45).Font(a.codeFontFamily()).TextColor(diffLineColor(t, ln))
			})
		}
	})
}

func (a *app) sendBackBar(c *ui.Context, t *ui.Theme, s *client.Workspace, saved []*diffComment) {
	ui.Column(c).FillWidth().Padding(8, 10, 8, 10).Gap(6).
		Background(ui.Hex(tkSurfaceHov)).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "%d 条批注待回传", len(saved)).FontSize(12).FontWeight(uiWeightSemibold).TextColor(ui.Hex(tkAccent))
			ui.Spacer(c)
			ui.Button(c.Key("sb-clear"), "清空").Height(24).Radius(radiusSm).FontSize(11).
				OnClick(func() {
					a.comments[s.ID] = nil
				})
		})
		ui.Row(c).FillWidth().Gap(6).Children(func() {
			ui.Button(c.Key("sb-paste"), "⏎ 预填回终端").Height(26).Radius(radiusSm).FontSize(11).Grow(1).
				Tooltip("以 bracketed paste 填入主终端输入框，由你按回车发出").
				OnClick(func() { a.triggerSendBack(s.ID, saved, false) })
			ui.PrimaryButton(c.Key("sb-send"), "⏎ 回传并发送").Height(26).Radius(radiusSm).FontSize(11).Grow(1).
				Tooltip("回传批注并自动回车发送给 agent").
				OnClick(func() { a.triggerSendBack(s.ID, saved, true) })
		})
	})
}

func (a *app) triggerSendBack(sid string, saved []*diffComment, submit bool) {
	comments := make([]client.SendBackComment, 0, len(saved))
	for _, cm := range saved {
		side := "new"
		if cm.Side == editor.DiffOld {
			side = "old"
		}
		comments = append(comments, client.SendBackComment{
			File: cm.File, Line: cm.FileLine, Side: side, Snippet: cm.Snippet, Body: cm.Body,
		})
	}
	count := len(comments)
	go func() {
		updated, err := a.cli.SendBackWorkspace(sid, client.SendBackRequest{
			Comments: comments, Submit: submit,
		})
		a.update(func() {
			if err != nil {
				a.notifyErr("回传批注失败", err)
				return
			}
			a.upsertWorkspace(updated)
			a.comments[sid] = nil
			a.focusMainTerminal(sid)
			a.notify(fmt.Sprintf("已回传 %d 条批注到终端", count))
		})
	}()
}

func workspaceBaseBranch(s *client.Workspace) string {
	if s != nil && strings.TrimSpace(s.BaseBranch) != "" {
		return strings.TrimSpace(s.BaseBranch)
	}
	return "main"
}

func (a *app) reviewFooter(c *ui.Context, t *ui.Theme, s *client.Workspace) {
	base := workspaceBaseBranch(s)
	ui.Row(c).FillWidth().Height(44).Padding(0, 10, 0, 10).Gap(6).AlignItems(ui.Center).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		if s.ReviewState == "merged" {
			ui.Textf(c, "✔ 已合并回 %s", base).FontSize(12).FontWeight(uiWeightSemibold).TextColor(ui.Hex(tkSuccess))
			ui.Spacer(c)
			ui.Button(c.Key("rv-archive"), "归档并清理 Worktree").Height(28).Radius(radiusSm).FontSize(12).
				TextColor(ui.Hex(tkDanger)).
				Tooltip("关闭工作区终端并删除此 Worktree").
				OnClick(func() { a.archiveWorkspace(s.ID) })
			return
		}

		ui.Button(c.Key("rv-approve"), "✔ 通过").Height(28).Radius(radiusSm).FontSize(12).
			OnClick(func() {
				sid := s.ID
				a.act("已通过评审", "评审 ", func() error {
					updated, err := a.cli.ReviewWorkspace(sid, "approve", "GUI 评审通过")
					if err == nil {
						a.update(func() { a.upsertWorkspace(updated) })
					}
					return err
				})
			})
		ui.Button(c.Key("rv-reject"), "✘ 打回").Height(28).Radius(radiusSm).FontSize(12).
			OnClick(func() {
				sid := s.ID
				a.act("已打回", "评审 ", func() error {
					updated, err := a.cli.ReviewWorkspace(sid, "reject", "GUI 评审打回")
					if err == nil {
						a.update(func() { a.upsertWorkspace(updated) })
					}
					return err
				})
			})
		ui.Spacer(c)

		canMerge := s.ReviewState == "approved"
		label := "⇥ 合并回 " + base
		if a.confirmMerge && c.Now().Before(a.confirmUntil) {
			label = "确认合并？"
		}
		tip := "把分支合并回 " + base
		if !canMerge {
			tip = "先点「✔ 通过」再合并"
		}
		ui.PrimaryButton(c.Key("rv-merge"), label).Height(28).Radius(radiusSm).FontSize(12).
			Disabled(!canMerge).Tooltip(tip).
			OnClick(func() {
				if a.confirmMerge && c.Now().Before(a.confirmUntil) {
					a.clearConfirm()
					sid, branch, target := s.ID, s.Branch, base
					a.act(branch+" → "+target+" 已合并", "合并 ", func() error {
						if _, err := a.cli.MergeWorkspace(sid); err != nil {
							return err
						}
						if updated, err := a.cli.GetWorkspace(sid); err == nil {
							a.update(func() {
								a.upsertWorkspace(updated)
								a.invalidateDiff(sid)
							})
						}
						return nil
					})
				} else {
					a.confirmMerge = true
					a.confirmUntil = c.Now().Add(confirmTTL)
					c.After(confirmTTL)
				}
			})
	})
}

func shortPath(p string) string {
	const maxLen = 28
	if len(p) <= maxLen {
		return p
	}
	return "…" + p[len(p)-maxLen+1:]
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
