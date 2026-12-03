package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo"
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

// parsedFileDiff 保存 editor.DiffState、原始 FilePatch 与 buffer 行号 -> 真实 1-based 文件行号的映射。
type parsedFileDiff struct {
	state        *editor.DiffState
	patch        editor.FilePatch
	oldLines     []int
	newLines     []int
	minimapScale float64
}

// diffTheme 构建与当前深浅色工作台一致的 Diff 编辑器主题。
func diffTheme(t *ui.Theme, pal themePalette) *editor.Theme {
	et := editor.DefaultTheme(t)
	et.Background = ui.Hex(pal.TerminalBg)
	et.Text = ui.Hex(pal.Text)
	et.Added = ui.Hex(pal.Success)
	et.Deleted = ui.Hex(pal.Danger)
	et.Modified = ui.Hex(pal.Accent)
	et.ActiveLine = ui.Hex(pal.Surface)
	et.LineNumber = ui.Hex(pal.Muted)
	et.ActiveLineNumber = ui.Hex(pal.Text)
	et.Selection = ui.Hex(pal.Accent).Alpha(0.22)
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
				a.notifyErr(tr("采集 diff 失败"), err)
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
	return &parsedFileDiff{state: st, patch: merged, oldLines: oldLines, newLines: newLines}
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

// diffPanelBody 渲染统一 Panel Tab 中的 Diff 评审内容（⇧⌘G 打开/切回）：
// 上下文信息栏 + 文件列表/DiffView + 行内批注 + 批注回流终端栏 + Worktree 裁决条。
func (a *app) diffPanelBody(c *ui.Context, t *ui.Theme, s *client.Workspace) {
	pal := a.palette()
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

	ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(pal.Surface)).Children(func() {
		// 评审上下文信息栏
		ui.Row(c).FillWidth().Padding(5, 10, 5, 12).Gap(6).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, tr("Diff 评审")).FontSize(12).FontWeight(uiWeightSemibold).Shrink(0)
			if curDir != "" {
				dirLabel := a.shortHomePath(curDir)
				if s.Branch != "" {
					dirLabel += " · " + s.Branch
				}
				ui.Text(c, dirLabel).FontSize(11).Font(uiMonoFontFamily).TextColor(t.TextMuted).SingleLine().Shrink(1).Tooltip(curDir)
			}
			if d != nil && len(d.Files) > 0 {
				ui.Textf(c, tr("%d 文件 · +%d −%d"), len(d.Files), d.Add, d.Del).
					FontSize(11).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
			}
			ui.Spacer(c)
			if curDir != "" && d != nil && len(d.Files) > 0 {
				previewRel := a.diffFile[s.ID]
				if previewRel == "" {
					previewRel = d.Files[0].Path
				}
				iconButton(c, "diff-preview", iconPreview, 13, 24, 24, tr("预览完整文件"), tr("以 Markdown / 代码高亮 Tab 打开当前完整文件"),
					t.TextMuted, ui.Transparent, false, func() {
						a.openFilePreview(filepath.Join(curDir, previewRel), 0)
					})
			}
		})

		if a.diffLoad[s.ID] {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
				ui.Progress(c, -1).Width(160)
				ui.Text(c, tr("正在采集 diff…")).FontSize(12).TextColor(t.TextMuted)
			})
			if s.Kind == "worktree" {
				a.reviewFooter(c, t, s)
			}
			return
		}
		if d == nil || len(d.Files) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(16).Children(func() {
				ui.Text(c, tr("暂无改动")).FontSize(13).TextColor(t.TextMuted)
				ui.Button(c.Key("diff-empty-refresh"), tr("↻ 刷新")).Height(26).Radius(radiusSm).FontSize(11).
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
			st.Theme = diffTheme(t, pal)
			a.wireDiffAnnotations(s.ID, curFile.Path, pd)
		}

		// 工具栏（窄抽屉自动换行，避免右侧按钮被裁切）
		ui.Row(c).FillWidth().Wrap().Padding(5, 8, 5, 8).Gap(4).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Segmented(c.Key("diff-layout"), &a.diffLayout, tr("统一"), tr("并排")).Label(tr("Diff 布局"))
			ui.Toggle(c.Key("diff-wrap"), &a.diffWrap, tr("换行")).FontSize(11)
			treeBg := ui.Transparent
			treeFg := t.TextMuted
			if a.diffTreeView {
				treeBg = ui.Hex(pal.Accent).Alpha(0.16)
				treeFg = ui.Hex(pal.Accent)
			}
			iconButton(c, "diff-tree-toggle", iconTree, 13, 22, 22, tr("切换树形目录"), tr("切换文件树 / 平铺列表"),
				treeFg, treeBg, false, func() {
					a.diffTreeView = !a.diffTreeView
					a.saveLayoutIfChanged()
				})
			ui.Spacer(c)
			if st != nil {
				if hunks := st.Hunks(); len(hunks) > 0 {
					curHunk, _ := st.CurrentHunk()
					hunkIdxText := fmt.Sprintf("0/%d", len(hunks))
					if curHunk >= 0 {
						hunkIdxText = fmt.Sprintf("%d/%d", curHunk+1, len(hunks))
					}
					ui.Text(c, hunkIdxText).FontSize(11).Font(uiMonoFontFamily).FontFeatures("tnum").
						TextColor(t.TextMuted).Tooltip(tr("当前改动块 / 总改动块数（⌘F8 下一处 / ⇧⌘F8 上一处）"))
					iconButton(c, "diff-prev-hunk", iconChevronUp, 12, 20, 22, tr("上一处改动"), tr("上一处改动 ⇧⌘F8"),
						t.TextMuted, ui.Transparent, false, func() {
							prev := curHunk - 1
							if prev < 0 {
								prev = len(hunks) - 1
							}
							st.GoToHunk(prev)
							st.Focus()
						})
					iconButton(c, "diff-next-hunk", iconChevronDown, 12, 20, 22, tr("下一处改动"), tr("下一处改动 ⌘F8"),
						t.TextMuted, ui.Transparent, false, func() {
							next := (curHunk + 1) % len(hunks)
							st.GoToHunk(next)
							st.Focus()
						})
				}
			}
			ui.Button(c.Key("diff-find"), tr("查找")).Height(24).Radius(radiusSm).FontSize(11).Disabled(st == nil).
				OnClick(func() {
					if st != nil {
						st.Run(editor.Find)
					}
				})
			iconButton(c, "diff-refresh", iconRefresh, 12, 22, 22, tr("刷新 diff"), tr("重新采集 diff"),
				t.TextMuted, ui.Transparent, false, func() {
					a.invalidateDiff(s.ID)
					a.loadDiff(s.ID)
				})
			if ui.Button(c.Key("diff-copy"), tr("复制")).Height(24).Radius(radiusSm).FontSize(11).
				Tooltip(tr("复制完整 diff")).Clicked() {
				c.WriteClipboardThen(d.Text, func(err error) {
					if err != nil {
						a.notifyErr(tr("复制 diff 失败"), err)
					} else {
						a.notify(tr("已复制 diff"))
					}
				})
			}
		})

		if len(d.Files) > 3 || a.diffFileFilter != "" {
			ui.Row(c).FillWidth().Padding(6, 8, 2, 8).Children(func() {
				ui.SearchField(c.Key("diff-file-filter"), &a.diffFileFilter).
					Label(tr("筛选改动文件")).Placeholder(tr("筛选改动文件…")).FillWidth()
			})
		}

		// 紧凑文件列表（树形 Outline 或平铺列表）
		a.diffFileStrip(c, t, s.ID, filtered, selFilteredIdx)

		// Diff 主区 + 18px Minimap
		if st != nil {
			ui.Row(c).Grow(1).FillWidth().Children(func() {
				editor.DiffView(c.Key("diff-editor-"+s.ID+"-"+curFile.Path), st).Grow(1).FillHeight()
				hasLines := (st.New != nil && st.New.LineCount() > 0) || (st.Old != nil && st.Old.LineCount() > 0)
				if hasLines && len(st.Hunks()) > 0 {
					a.diffMinimap(c, t, s.ID+"-"+curFile.Path, pd)
				}
			})
		} else {
			a.diffFallbackView(c, t, curFile)
		}

		// 批注回流条（有已保存批注时显示）
		if saved := a.savedComments(s.ID); len(saved) > 0 {
			a.sendBackBar(c, t, s, saved)
		}

		// Git 快捷提交 & PR 操作条（当前目录处于 git 仓库且有改动或非默认分支时展示）
		if s.RepoRoot != "" || (d != nil && len(d.Files) > 0) || s.Kind == "worktree" {
			a.diffGitActionBar(c, t, s, d != nil && len(d.Files) > 0)
		}

		// Worktree 裁决条（仅 worktree 工作区显示）
		if s.Kind == "worktree" {
			a.reviewFooter(c, t, s)
		}
	})
}

func (a *app) diffGitActionBar(c *ui.Context, t *ui.Theme, s *client.Workspace, hasDiff bool) {
	pal := a.palette()
	pr := a.workspacePrimaryPR(s.ID)
	ui.Row(c).FillWidth().Padding(6, 10, 6, 10).Gap(6).AlignItems(ui.Center).
		Background(ui.Hex(pal.SidebarBg)).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		if hasDiff {
			in := ui.TextInput(c.Key("diff-commit-msg"), &a.diffCommitMsg).
				Placeholder(tr("提交说明 (Commit)…")).Grow(1)
			if in.Submitted() && strings.TrimSpace(a.diffCommitMsg) != "" {
				a.commitWorkspaceAction(s)
			}
			ui.Button(c.Key("diff-commit-btn"), tr("提交")).Height(26).Radius(radiusSm).FontSize(11).
				Disabled(strings.TrimSpace(a.diffCommitMsg) == "").
				Tooltip("git add -A && git commit").
				OnClick(func() { a.commitWorkspaceAction(s) })
		} else {
			ui.Text(c, tr("工作区干净 · ")+s.Branch).FontSize(11).Font(uiMonoFontFamily).TextColor(t.TextMuted).SingleLine().Grow(1)
		}

		if pr != nil && pr.URL != "" {
			prLbl := formatReviewLabel(pr.URL, pr.Number)
			if pr.State != "" && pr.State != "OPEN" {
				prLbl += " · " + pr.State
			}
			prTip := pr.URL + tr(" — 在浏览器打开（右键更多）")
			if strings.TrimSpace(pr.Title) != "" {
				prTip = pr.Title + " — " + prTip
			}
			ui.Button(c.Key("diff-open-pr"), prLbl).Height(26).Radius(radiusSm).FontSize(11).
				Background(ui.Hex(pal.Accent).Alpha(0.14)).TextColor(ui.Hex(pal.Accent)).
				Tooltip(prTip).
				ContextMenu(func(m *ui.Menu) {
					if m.Item(tr("在浏览器打开 ")+prLbl).Chosen() && !a.skipDial {
						_ = mygo.Shell.OpenExternal(pr.URL)
					}
					if m.Item(tr("复制链接")).Chosen() {
						a.copyReviewURL(c, pr.URL)
					}
					if m.Item(tr("在 Web Tab 打开")).Chosen() {
						a.openWebPreview(pr.URL)
					}
				}).
				OnClick(func() {
					if !a.skipDial {
						_ = mygo.Shell.OpenExternal(pr.URL)
					}
				})
		} else if s.Branch != "" && s.Branch != "main" && s.Branch != "master" && s.Branch != "HEAD" {
			ui.Button(c.Key("diff-create-pr"), tr("提 PR…")).Height(26).Radius(radiusSm).FontSize(11).
				Tooltip(tr("推送分支并调用 gh pr create 创建 Pull Request")).
				OnClick(func() { a.openPRModal(s) })
		}
	})
}

func (a *app) wireDiffAnnotations(sid, file string, pd *parsedFileDiff) {
	pal := a.palette()
	st := pd.state
	st.HunkActions = true
	st.RenderHunkActions = func(hc *ui.Context, bar ui.Element, act *editor.DiffHunkActions) {
		th := hc.Theme()
		bar.Gap(4).Padding(2, 4, 2, 4).Radius(radiusSm).
			Background(ui.Hex(pal.Surface)).Border(1, th.Border).Children(func() {
			commentBtn := ui.ButtonBase(hc.Key("hunk-comment")).Height(20).Padding(0, 6, 0, 6).Radius(radiusXs).
				Background(ui.Hex(pal.SurfaceHov)).TextColor(ui.Hex(pal.Text)).
				Label(tr("批注此块")).Tooltip(tr("在此改动块添加行内评审意见"))
			commentBtn.Children(func() { ui.Text(hc, tr("批注")).FontSize(10).FontWeight(uiWeightMedium) })
			if commentBtn.Clicked() {
				side := editor.DiffNew
				line := act.Hunk.NewStart
				if act.Hunk.NewEnd <= act.Hunk.NewStart && act.Hunk.OldEnd > act.Hunk.OldStart {
					side = editor.DiffOld
					line = act.Hunk.OldStart
				}
				a.addCommentAt(sid, file, pd, editor.DiffLineRange{Side: side, Start: line, End: line})
			}

			revertBtn := ui.ButtonBase(hc.Key("hunk-revert")).Height(20).Padding(0, 6, 0, 6).Radius(radiusXs).
				Background(ui.Hex(pal.Danger).Alpha(0.14)).TextColor(ui.Hex(pal.Danger)).
				Label(tr("还原此块")).Tooltip(tr("执行 git apply -R 将此改动块真实还原到工作区"))
			revertBtn.Children(func() { ui.Text(hc, tr("↩ 还原")).FontSize(10).FontWeight(uiWeightMedium) })
			if revertBtn.Clicked() {
				a.revertDiffHunkAction(sid, file, pd, act.Index)
			}

			keepBtn := ui.ButtonBase(hc.Key("hunk-keep")).Height(20).Padding(0, 6, 0, 6).Radius(radiusXs).
				Background(ui.Hex(pal.Accent).Alpha(0.18)).TextColor(ui.Hex(pal.Accent)).
				Label(tr("标记已审")).Tooltip(tr("将此改动块标记为已审（保留新代码并折叠）"))
			keepBtn.Children(func() { ui.Text(hc, tr("✓ 已审")).FontSize(10).FontWeight(uiWeightMedium) })
			if keepBtn.Clicked() {
				act.Keep()
			}
		})
	}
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
			Background(ui.Hex(pal.SurfaceHov)).Border(1, ui.Hex(pal.Accent).Alpha(0.5)).Radius(radiusSm).
			Children(func() {
				if cm.Editing {
					in := ui.TextInput(ac.Key("ann-in-"+cm.ID), &cm.Draft).
						Placeholder(trf("批注 L%d（Enter 保存，Esc 取消）…", cm.FileLine)).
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
						ui.Button(ac.Key("ann-cancel-"+cm.ID), tr("取消")).Height(22).Radius(radiusXs).FontSize(11).
							OnClick(func() {
								if strings.TrimSpace(cm.Body) == "" {
									a.deleteComment(sid, cm.ID)
								} else {
									cm.Editing = false
								}
							})
						ui.PrimaryButton(ac.Key("ann-save-"+cm.ID), tr("保存")).Height(22).Radius(radiusXs).FontSize(11).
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
						TextColor(ui.Hex(pal.Accent)).Padding(1, 5, 1, 5).Radius(radiusXs).
						Background(ui.Hex(pal.Accent).Alpha(0.15))
					ui.Spacer(ac)
					ui.Button(ac.Key("ann-edit-"+cm.ID), tr("编辑")).Height(20).Radius(radiusXs).FontSize(10).
						OnClick(func() {
							cm.Draft = cm.Body
							cm.Editing = true
						})
					ui.Button(ac.Key("ann-del-"+cm.ID), tr("删除")).Height(20).Radius(radiusXs).FontSize(10).
						TextColor(ui.Hex(pal.Danger)).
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

func (a *app) diffMinimap(c *ui.Context, t *ui.Theme, key string, pd *parsedFileDiff) {
	pal := a.palette()
	st := pd.state
	mini := ui.Box(c.Key("diff-minimap-"+key)).Width(18).FillHeight().Shrink(0).
		Background(ui.Hex(pal.SidebarBg)).BorderWidth(0, 0, 0, 1).BorderColor(t.Border)
	mini.Draw(func(p *ui.Painter, r ui.Rect) {
		var total float64 = 1
		if st.New != nil {
			total = max(total, st.LineTop(editor.DiffNew, st.New.LineCount()))
		}
		if st.Old != nil {
			total = max(total, st.LineTop(editor.DiffOld, st.Old.LineCount()))
		}
		scale := float64(r.H) / total
		pd.minimapScale = scale
		at := func(y float64) float32 { return r.Y + float32(y*scale) }
		for _, h := range st.Hunks() {
			col := ui.Hex(pal.Accent).Alpha(0.85)
			var topY, botY float64
			if h.OldEnd == h.OldStart {
				col = ui.Hex(pal.Success).Alpha(0.85)
				topY = st.LineTop(editor.DiffNew, h.NewStart)
				botY = st.LineTop(editor.DiffNew, max(h.NewEnd, h.NewStart+1))
			} else if h.NewEnd == h.NewStart {
				col = ui.Hex(pal.Danger).Alpha(0.85)
				topY = st.LineTop(editor.DiffOld, h.OldStart)
				botY = st.LineTop(editor.DiffOld, h.OldEnd)
			} else {
				topY = st.LineTop(editor.DiffNew, h.NewStart)
				botY = st.LineTop(editor.DiffNew, max(h.NewEnd, h.NewStart+1))
			}
			top := at(topY)
			bottom := at(botY)
			p.Fill(ui.Rect{X: r.X + 2, Y: top, W: max(r.W-4, 2), H: max(bottom-top, 2)}, col, 1)
		}
		vh := st.ViewportHeight()
		if vh > 0 {
			viewRect := ui.Rect{
				X: r.X,
				Y: at(st.ScrollY()),
				W: r.W,
				H: max(float32(vh*scale), 8),
			}
			p.Fill(viewRect, ui.Hex(pal.Text).Alpha(0.08), 0)
			p.Stroke(viewRect, ui.Hex(pal.Muted).Alpha(0.55), 0, 1)
		}
	})
	mini.HandleInput(func(ev ui.InputEvent) bool {
		if ev.Kind == ui.InputPointerDown || (ev.Kind == ui.InputPointerMove && ev.Button == 0) {
			scale := max(pd.minimapScale, 1e-9)
			st.SetScrollY(float64(ev.Y)/scale - st.ViewportHeight()/2)
			return true
		}
		return ev.Kind == ui.InputPointerUp
	})
}

type diffDirStat struct {
	Files int
	Add   int
	Del   int
}

type diffFileTree struct {
	Roots    []string
	Children map[string][]string // dirKey -> child keys; nil for files
	Labels   map[string]string   // key -> display name
	Files    map[string]client.DiffFile
	DirStats map[string]diffDirStat
	Dirs     []string
}

type rawDiffTreeNode struct {
	name  string
	path  string
	isDir bool
	file  client.DiffFile
	dirs  map[string]*rawDiffTreeNode
	files []*rawDiffTreeNode
}

func buildDiffFileTree(files []client.DiffFile) diffFileTree {
	root := &rawDiffTreeNode{isDir: true, dirs: map[string]*rawDiffTreeNode{}}
	for _, f := range files {
		clean := strings.TrimPrefix(strings.TrimSpace(f.Path), "./")
		parts := strings.Split(clean, "/")
		cur := root
		for i := 0; i < len(parts)-1; i++ {
			seg := parts[i]
			if seg == "" {
				continue
			}
			sub, ok := cur.dirs[seg]
			if !ok {
				subPath := seg
				if cur.path != "" {
					subPath = cur.path + "/" + seg
				}
				sub = &rawDiffTreeNode{name: seg, path: subPath, isDir: true, dirs: map[string]*rawDiffTreeNode{}}
				cur.dirs[seg] = sub
			}
			cur = sub
		}
		cur.files = append(cur.files, &rawDiffTreeNode{
			name: parts[len(parts)-1],
			path: f.Path,
			file: f,
		})
	}

	out := diffFileTree{
		Children: map[string][]string{},
		Labels:   map[string]string{},
		Files:    map[string]client.DiffFile{},
		DirStats: map[string]diffDirStat{},
	}

	var emitNode func(n *rawDiffTreeNode) (string, diffDirStat)
	emitNode = func(n *rawDiffTreeNode) (string, diffDirStat) {
		if !n.isDir {
			key := "file:" + n.path
			out.Labels[key] = n.name
			out.Files[key] = n.file
			return key, diffDirStat{Files: 1, Add: n.file.Add, Del: n.file.Del}
		}
		// Compress single-child folder chains (0 files and 1 subdir).
		label := n.name
		cur := n
		for cur.path != "" && len(cur.files) == 0 && len(cur.dirs) == 1 {
			for _, only := range cur.dirs {
				label += "/" + only.name
				cur = only
			}
		}
		dirKey := "dir:" + cur.path
		out.Labels[dirKey] = label
		out.Dirs = append(out.Dirs, dirKey)

		dirNames := make([]string, 0, len(cur.dirs))
		for k := range cur.dirs {
			dirNames = append(dirNames, k)
		}
		sort.Strings(dirNames)
		sort.Slice(cur.files, func(i, j int) bool {
			return cur.files[i].name < cur.files[j].name
		})

		var total diffDirStat
		children := make([]string, 0, len(dirNames)+len(cur.files))
		for _, dn := range dirNames {
			ck, st := emitNode(cur.dirs[dn])
			children = append(children, ck)
			total.Files += st.Files
			total.Add += st.Add
			total.Del += st.Del
		}
		for _, fn := range cur.files {
			ck, st := emitNode(fn)
			children = append(children, ck)
			total.Files += st.Files
			total.Add += st.Add
			total.Del += st.Del
		}
		out.Children[dirKey] = children
		out.DirStats[dirKey] = total
		return dirKey, total
	}

	topDirNames := make([]string, 0, len(root.dirs))
	for k := range root.dirs {
		topDirNames = append(topDirNames, k)
	}
	sort.Strings(topDirNames)
	sort.Slice(root.files, func(i, j int) bool {
		return root.files[i].name < root.files[j].name
	})
	for _, dn := range topDirNames {
		rk, _ := emitNode(root.dirs[dn])
		out.Roots = append(out.Roots, rk)
	}
	for _, fn := range root.files {
		rk, _ := emitNode(fn)
		out.Roots = append(out.Roots, rk)
	}
	return out
}

func (a *app) diffFileStrip(c *ui.Context, t *ui.Theme, sid string, files []client.DiffFile, selIdx int) {
	if len(files) == 0 {
		ui.Row(c).FillWidth().Height(30).Padding(4, 12, 4, 12).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, tr("无匹配文件")).FontSize(11).TextColor(t.TextMuted)
		})
		return
	}
	if a.diffTreeView {
		a.diffFileOutline(c, t, sid, files)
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
			pal := a.palette()
			f := files[row.Index]
			sel := row.Selected()
			bg := ui.Hex(pal.Bg)
			fg := ui.Hex(pal.Text)
			if sel {
				bg = ui.Hex(pal.SurfaceSel)
			} else if row.Hovered() {
				bg = ui.Hex(pal.SurfaceHov)
			}
			item := ui.Row(row.Context).FillWidth().Radius(t.Radius).Padding(4, 8, 4, 8).Gap(6).
				AlignItems(ui.Center).Background(bg).Tooltip(f.Path)
			if sel {
				item = item.Border(1, ui.Hex(pal.Accent).Alpha(0.6))
			}
			item.Children(func() {
				ui.Textf(row.Context, "+%d", f.Add).FontSize(11).FontWeight(uiWeightMedium).
					Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(ui.Hex(pal.Success))
				ui.Textf(row.Context, "−%d", f.Del).FontSize(11).FontWeight(uiWeightMedium).
					Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(ui.Hex(pal.Danger))
				ui.Text(row.Context, shortPath(f.Path)).FontSize(11).Font(a.codeFontFamily()).TextColor(fg).SingleLine().Grow(1)
			})
		})

	if list.Changed() && a.diffFileRow >= 0 && a.diffFileRow < len(files) {
		a.diffFile[sid] = files[a.diffFileRow].Path
	}
}

func (a *app) diffFileOutline(c *ui.Context, t *ui.Theme, sid string, files []client.DiffFile) {
	tree := buildDiffFileTree(files)
	var sigBuf strings.Builder
	sigBuf.WriteString(sid)
	sigBuf.WriteByte('|')
	sigBuf.WriteString(a.diffFileFilter)
	for _, f := range files {
		sigBuf.WriteByte('|')
		sigBuf.WriteString(f.Path)
	}
	sig := sigBuf.String()
	if sig != a.diffTreeSig {
		a.diffTreeSig = sig
		for _, dk := range tree.Dirs {
			a.diffOutline.Open.Add(dk)
		}
		a.diffOutline.Generation++
	}
	if a.diffOutline.Generation == 0 {
		a.diffOutline.Generation = 1
	}

	selKey := "file:" + a.diffFile[sid]
	a.diffOutlineRow = -1
	for i := 0; i < a.diffOutline.Rows(); i++ {
		if a.diffOutline.Item(i) == selKey {
			a.diffOutlineRow = i
			break
		}
	}
	a.diffOutline.List.Selected = &a.diffOutlineRow
	a.diffOutline.List.Label = func(i int) string {
		if i < 0 || i >= a.diffOutline.Rows() {
			return ""
		}
		k := a.diffOutline.Item(i)
		if f, ok := tree.Files[k]; ok {
			return f.Path
		}
		return tree.Labels[k]
	}

	estRows := max(a.diffOutline.Rows(), len(files)+len(tree.Dirs))
	maxH := float32(estRows*26 + 8)
	if len(files) > 1 && maxH < 58 {
		maxH = 58
	}
	if maxH > 168 {
		maxH = 168
	}

	treeTheme := *t
	pal := a.palette()
	treeTheme.Accent = ui.Hex(pal.SurfaceSel)
	treeTheme.AccentText = ui.Hex(pal.SelTitle)
	treeTheme.InactiveAccent = ui.Hex(pal.SurfaceHov)

	ui.Themed(c.Key("diff-tree-theme"), &treeTheme).FillWidth().Background(ui.Transparent).Children(func() {
		out := ui.Outline(c.Key("diff-file-tree"), &a.diffOutline, tree.Roots,
			func(k string) []string { return tree.Children[k] },
			func(k string) {
				if f, ok := tree.Files[k]; ok {
					sel := f.Path == a.diffFile[sid]
					fg := ui.Hex(pal.Text)
					icCol := treeTheme.TextMuted
					fw := uiWeightRegular
					if sel {
						fg = ui.Hex(pal.SelTitle)
						icCol = ui.Hex(pal.Accent)
						fw = uiWeightSemibold
					}
					ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).Tooltip(f.Path).Children(func() {
						renderUIIcon(c, iconDocText, 12, icCol)
						ui.Text(c, tree.Labels[k]).FontSize(11).Font(a.codeFontFamily()).FontWeight(fw).
							TextColor(fg).SingleLine().Grow(1)
						ui.Textf(c, "+%d", f.Add).FontSize(10).FontWeight(uiWeightMedium).
							Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(ui.Hex(pal.Success))
						ui.Textf(c, "−%d", f.Del).FontSize(10).FontWeight(uiWeightMedium).
							Font(uiMonoFontFamily).FontFeatures("tnum").TextColor(ui.Hex(pal.Danger))
					})
					return
				}
				dirSel := a.diffOutlineRow >= 0 && a.diffOutlineRow < a.diffOutline.Rows() && a.diffOutline.Item(a.diffOutlineRow) == k
				dirFg := treeTheme.TextMuted
				dirIc := treeTheme.TextMuted
				dirCount := treeTheme.TextMuted
				if dirSel {
					dirFg = ui.Hex(pal.SelTitle)
					dirIc = ui.Hex(pal.SelSub)
					dirCount = ui.Hex(pal.SelSub)
				}
				ds := tree.DirStats[k]
				ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).Children(func() {
					renderUIIcon(c, iconFolder, 12, dirIc)
					ui.Text(c, tree.Labels[k]).FontSize(11).FontWeight(uiWeightMedium).
						TextColor(dirFg).SingleLine().Grow(1)
					ui.Textf(c, "%d", ds.Files).FontSize(10).Font(uiMonoFontFamily).
						FontFeatures("tnum").TextColor(dirCount)
				})
			},
		).FillWidth().Height(maxH).Padding(4, 6, 4, 6).BorderWidth(0, 0, 1, 0).BorderColor(t.Border)

		if out.Changed() && a.diffOutlineRow >= 0 && a.diffOutlineRow < a.diffOutline.Rows() {
			picked := a.diffOutline.Item(a.diffOutlineRow)
			if f, ok := tree.Files[picked]; ok {
				a.diffFile[sid] = f.Path
			}
		}
	})
}

func (a *app) diffFallbackView(c *ui.Context, t *ui.Theme, f client.DiffFile) {
	pal := a.palette()
	ui.Scroll(c.Key("diff-fallback-"+f.Path)).Grow(1).FillWidth().
		Background(ui.Hex(pal.TerminalBg)).Padding(10, 8, 10, 8).Children(func() {
		if strings.TrimSpace(f.Content) == "" {
			ui.Text(c, tr("该文件无文本 diff（可能是空文件或二进制文件）")).FontSize(12).TextColor(t.TextMuted)
			return
		}
		for _, ln := range strings.Split(f.Content, "\n") {
			ui.Row(c).Gap(6).Children(func() {
				ui.Text(c, diffSign(ln)).FontSize(12).LineHeight(1.45).Font(a.codeFontFamily()).TextColor(diffLineColor(t, pal, ln))
				ui.Text(c, ln).FontSize(12).LineHeight(1.45).Font(a.codeFontFamily()).TextColor(diffLineColor(t, pal, ln))
			})
		}
	})
}

func (a *app) sendBackBar(c *ui.Context, t *ui.Theme, s *client.Workspace, saved []*diffComment) {
	pal := a.palette()
	ui.Column(c).FillWidth().Padding(8, 10, 8, 10).Gap(6).
		Background(ui.Hex(pal.SurfaceHov)).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, tr("%d 条批注待回传"), len(saved)).FontSize(12).FontWeight(uiWeightSemibold).TextColor(ui.Hex(pal.Accent))
			ui.Spacer(c)
			ui.Button(c.Key("sb-clear"), tr("清空")).Height(24).Radius(radiusSm).FontSize(11).
				OnClick(func() {
					a.comments[s.ID] = nil
				})
		})
		ui.Row(c).FillWidth().Gap(6).Children(func() {
			ui.Button(c.Key("sb-paste"), tr("⏎ 预填回终端")).Height(26).Radius(radiusSm).FontSize(11).Grow(1).
				Tooltip(tr("以 bracketed paste 填入主终端输入框，由你按回车发出")).
				OnClick(func() { a.triggerSendBack(s.ID, saved, false) })
			ui.PrimaryButton(c.Key("sb-send"), tr("⏎ 回传并发送")).Height(26).Radius(radiusSm).FontSize(11).Grow(1).
				Tooltip(tr("回传批注并自动回车发送给 agent")).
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
				a.notifyErr(tr("回传批注失败"), err)
				return
			}
			a.upsertWorkspace(updated)
			a.comments[sid] = nil
			a.focusMainTerminal(sid)
			a.notify(trf("已回传 %d 条批注到终端", count))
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
	pal := a.palette()
	base := workspaceBaseBranch(s)
	ui.Row(c).FillWidth().Height(44).Padding(0, 10, 0, 10).Gap(6).AlignItems(ui.Center).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		if s.ReviewState == "merged" {
			ui.Textf(c, tr("✔ 已合并回 %s"), base).FontSize(12).FontWeight(uiWeightSemibold).TextColor(ui.Hex(pal.Success))
			ui.Spacer(c)
			ui.Button(c.Key("rv-archive"), tr("归档并清理 Worktree")).Height(28).Radius(radiusSm).FontSize(12).
				TextColor(ui.Hex(pal.Danger)).
				Tooltip(tr("关闭工作区终端并删除此 Worktree")).
				OnClick(func() { a.archiveWorkspace(s.ID) })
			return
		}

		ui.Button(c.Key("rv-approve"), tr("✔ 通过")).Height(28).Radius(radiusSm).FontSize(12).
			OnClick(func() {
				sid := s.ID
				a.act(tr("已通过评审"), tr("评审 "), func() error {
					updated, err := a.cli.ReviewWorkspace(sid, "approve", "GUI 评审通过")
					if err == nil {
						a.update(func() { a.upsertWorkspace(updated) })
					}
					return err
				})
			})
		ui.Button(c.Key("rv-reject"), tr("✘ 打回")).Height(28).Radius(radiusSm).FontSize(12).
			OnClick(func() {
				sid := s.ID
				a.act(tr("已打回"), tr("评审 "), func() error {
					updated, err := a.cli.ReviewWorkspace(sid, "reject", "GUI 评审打回")
					if err == nil {
						a.update(func() { a.upsertWorkspace(updated) })
					}
					return err
				})
			})
		ui.Spacer(c)

		canMerge := s.ReviewState == "approved"
		label := tr("⇥ 合并回 ") + base
		if a.confirmMerge && c.Now().Before(a.confirmUntil) {
			label = tr("确认合并？")
		}
		tip := tr("把分支合并回 ") + base
		if !canMerge {
			tip = tr("先点「✔ 通过」再合并")
		}
		ui.PrimaryButton(c.Key("rv-merge"), label).Height(28).Radius(radiusSm).FontSize(12).
			Disabled(!canMerge).Tooltip(tip).
			OnClick(func() {
				if a.confirmMerge && c.Now().Before(a.confirmUntil) {
					a.clearConfirm()
					sid, branch, target := s.ID, s.Branch, base
					a.act(branch+" → "+target+tr(" 已合并"), tr("合并 "), func() error {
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

func diffLineColor(t *ui.Theme, pal themePalette, ln string) ui.Color {
	switch {
	case strings.HasPrefix(ln, "@@"):
		return ui.Hex(pal.Accent)
	case strings.HasPrefix(ln, "diff --git "),
		strings.HasPrefix(ln, "index "),
		strings.HasPrefix(ln, "+++ "),
		strings.HasPrefix(ln, "--- "):
		return t.TextMuted
	case strings.HasPrefix(ln, "+"):
		return ui.Hex(pal.Success)
	case strings.HasPrefix(ln, "-"):
		return ui.Hex(pal.Danger)
	default:
		return t.Text
	}
}
