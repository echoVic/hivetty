package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/sfsymbols"
	"github.com/egoist/mygo/style"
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
	state    *editor.DiffState
	patch    editor.FilePatch
	oldLines []int
	newLines []int
	minimap  ui.Element
}

// diffTheme 构建与当前深浅色工作台一致的 Diff 编辑器主题。
func diffTheme(t *ui.Theme, pal themePalette) *editor.Theme {
	et := editor.DefaultTheme(t)
	et.Background = style.Hex(pal.TerminalBg)
	et.Text = style.Hex(pal.Text)
	et.Added = style.Hex(pal.Success)
	et.Deleted = style.Hex(pal.Danger)
	et.Modified = style.Hex(pal.Accent)
	et.ActiveLine = style.Hex(pal.Surface)
	et.LineNumber = style.Hex(pal.Muted)
	et.ActiveLineNumber = style.Hex(pal.Text)
	et.Selection = style.Hex(pal.Accent).Alpha(0.22)
	return et
}

// A request stays current after completion so a failed fetch can wait for a retry.
type diffRequest struct{ dir string }

// loadDiff 首次打开 Diff 抽屉或主动刷新时异步采集。
func (a *app) loadDiff(sid string) {
	ws := a.findWorkspace(sid)
	if ws == nil {
		return
	}
	dir := liveWorkspaceDir(ws)
	if a.diffCwd == nil {
		a.diffCwd = map[string]string{}
	}
	if previous, ok := a.diffCwd[sid]; ok && previous != dir {
		a.invalidateDiff(sid)
	}
	a.diffCwd[sid] = dir
	if a.diffFile == nil {
		a.diffFile = map[string]string{}
	}
	if a.diffMap[sid] != nil || a.diffRequests[sid] != nil || a.cli == nil {
		return
	}
	if a.diffMap == nil {
		a.diffMap = map[string]*client.Diff{}
	}
	if a.diffLoad == nil {
		a.diffLoad = map[string]bool{}
	}
	if a.diffRequests == nil {
		a.diffRequests = map[string]*diffRequest{}
	}
	request := &diffRequest{dir: dir}
	a.diffRequests[sid] = request
	a.diffLoad[sid] = true
	sshHost, remoteDir := ws.SSHHost, ws.RemoteDir
	go func() {
		var d client.Diff
		var err error
		if sshHost != "" {
			d = a.fetchSSHDiff(sshHost, remoteDir)
		} else {
			d, err = a.cli.WorkspaceDiff(sid)
		}
		a.update(func() {
			if a.diffRequests[sid] != request {
				return
			}
			delete(a.diffLoad, sid)
			ws := a.findWorkspace(sid)
			if ws == nil || liveWorkspaceDir(ws) != request.dir {
				return
			}
			if err != nil {
				a.notifyErr(tr("采集 diff 失败"), err)
				return
			}
			a.diffMap[sid] = &d
			if sshHost != "" && d.Err == "" {
				a.setSSHGitInfo(sid, d)
			}
			if sshHost != "" && d.Err == "" && a.sshPRBranch[sid] != d.Branch {
				delete(a.prMap, sid) // 远端换了分支，之前的 PR 不再对应
			}
			a.clearDiffStates(sid)
			if a.diffFile[sid] == "" && len(d.Files) > 0 {
				a.diffFile[sid] = d.Files[0].Path
			}
		})
	}()
}

// invalidateDiff 清空指定会话的 diff 数据与 DiffState 缓存。
func (a *app) invalidateDiff(sid string) {
	delete(a.diffRequests, sid)
	delete(a.diffLoad, sid)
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

// diffPanelBody 渲染统一 Panel Tab 中的 Diff 评审内容（⇧⌘G 打开/切回）。
func (a *app) diffPanelBody(_ *ui.Theme, s *client.Workspace) {
	c := ui.Current()
	sid := s.ID
	a.loadDiff(sid)
	a.checkReviewSupport(sid)
	ws := func() *client.Workspace { a.observe(); return a.findWorkspace(sid) }
	ui.Watch(func() bool {
		cur := ws()
		return cur != nil && (a.diffCwd[sid] != liveWorkspaceDir(cur) ||
			(a.diffMap[sid] == nil && a.diffRequests[sid] == nil && a.cli != nil))
	}, func(reload, _ bool) {
		if reload {
			a.loadDiff(sid)
			a.publish()
		}
	})

	// 每出一轮意见就重新采集：行号说的是审查方看到的代码。
	ui.Watch(func() string {
		a.observe()
		if l := a.reviewLoop(sid); l != nil && len(l.Rounds) > 0 {
			return fmt.Sprintf("%s/%d", l.ID, len(l.Rounds))
		}
		return ""
	}, func(round, _ string) {
		if round == "" || a.reviewDiffSeen[sid] == round {
			return
		}
		if a.reviewDiffSeen == nil {
			a.reviewDiffSeen = map[string]string{}
		}
		a.reviewDiffSeen[sid] = round
		if a.diffMap[sid] != nil && a.cli != nil {
			a.invalidateDiff(sid)
			a.loadDiff(sid)
			a.publish()
		}
	})

	diff := ui.NewMemo(func() *client.Diff { a.observe(); return a.diffMap[sid] })
	ready := func() bool { d := diff.Get(); return d != nil && len(d.Files) > 0 }
	query := binding(a, &a.diffFileFilter)
	files := ui.NewMemoFunc(func() []client.DiffFile {
		d := diff.Get()
		if d == nil {
			return nil
		}
		return filterDiffFiles(d.Files, query.Get())
	}, slices.Equal)
	file := ui.NewMemo(func() client.DiffFile {
		a.observe()
		choices := files.Get()
		if len(choices) == 0 && ready() {
			choices = diff.Get().Files
		}
		for _, f := range choices {
			if f.Path == a.diffFile[sid] {
				return f
			}
		}
		if len(choices) > 0 {
			return choices[0]
		}
		return client.DiffFile{}
	})
	ui.Watch(func() string { return file.Get().Path }, func(path, _ string) {
		if path != "" {
			a.diffFile[sid] = path
		}
	})
	parsed := ui.NewMemo(func() *parsedFileDiff {
		// Read the source as well, since refresh can replace a patch with equal text.
		if diff.Get() == nil {
			return nil
		}
		if f := file.Get(); f.Path != "" {
			return a.diffFor(sid, f)
		}
		return nil
	})
	state := func() *editor.DiffState {
		if pd := parsed.Get(); pd != nil {
			return pd.state
		}
		return nil
	}
	refresh := onUI(a, func() {
		a.invalidateDiff(sid)
		a.loadDiff(sid)
	})
	loading := func() bool { a.observe(); return a.diffLoad[sid] }
	positions := ui.NewSignal(uint64(0))
	syncPosition := func() { positions.Set(positions.Peek() + 1) }
	expanded := ui.NewSet[string]()

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Background(style.Palette.Surface)).Children(func() {
		a.diffHeader(ws, diff, file)
		a.reviewStrip(sid)
		ui.Show(loading, func() {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
				ui.ProgressBar(-1).Style(style.Width(160))
				ui.Text(a.localeText("正在采集 diff…")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			})
		})
		ui.Show(func() bool { return !loading() && !ready() }, func() {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(16)).Children(func() {
				empty := a.localeText("暂无改动")
				ui.Text(func() string {
					if d := diff.Get(); d != nil && d.Err != "" {
						return trDaemon(d.Err)
					}
					return empty()
				}).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
				ui.Button(a.localeText("↻ 刷新")).Key("diff-empty-refresh").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).OnClick(refresh)
			})
		})
		ui.Show(ready, func() {
			a.diffToolbar(c, diff, state, positions, syncPosition, refresh)
			ui.Show(func() bool { return len(diff.Get().Files) > 3 || query.Get() != "" }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(6, 8, 2, 8)).Children(func() {
					ui.SearchField(query).Placeholder(a.localeText("筛选改动文件…")).OnChange(onUI(a, func() {})).
						Key("diff-file-filter").Label(a.localeText("筛选改动文件")).Style(style.Width(style.Fill))
				})
			})
			a.diffFileStrip(sid, files, file, expanded)
			type editorKey struct {
				path     string
				parsed   *parsedFileDiff
				fallback string
			}
			ui.DynamicOn(func() editorKey {
				f, pd := file.Get(), parsed.Get()
				key := editorKey{path: f.Path, parsed: pd}
				if pd == nil {
					key.fallback = f.Content
				}
				return key
			}, func(key editorKey) {
				if key.parsed != nil {
					a.mountDiffEditor(sid, key.path, key.parsed, syncPosition)
				} else {
					a.diffFallbackView(key.path, key.fallback)
				}
			})
			ui.Show(func() bool {
				a.observe()
				l := a.reviewLoop(sid)
				return len(a.savedComments(sid)) > 0 && (l == nil || l.Phase != client.LoopConfirm) // 等确认时批注和意见一起发
			}, func() { a.sendBackBar(sid) })
			a.diffGitActionBar(sid)
		})
		ui.Show(func() bool { cur := ws(); return cur != nil && cur.Kind == "worktree" }, func() { a.reviewFooter(sid) })
	})
}

func (a *app) diffColor(pick func(themePalette) string) func() style.Color {
	return func() style.Color { a.observe(); return style.Hex(pick(a.palette())) }
}

func (a *app) diffIcon(ic uiIcon, size float32, color func() style.Color) {
	symbol := sfsymbols.Symbol(ic.sf).Size(size).Weight(sfsymbols.Medium).Fallback(ic.svg)
	ui.Watch(color, func(col, _ style.Color) { symbol.Color(col) })
}

func (a *app) diffIconButton(key string, ic uiIcon, size, w, h float32, label, tip string, onClick func()) ui.Element {
	fg := a.diffColor(func(p themePalette) string { return p.Muted })
	btn := ui.ButtonBase().Key(key).Label(a.localeText(label)).Tooltip(a.localeText(tip)).
		Style(style.Width(w), style.Height(h), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center),
			style.Background(style.Transparent), style.Hover(style.Background(style.Palette.SurfaceHover))).OnClick(onClick)
	btn.Children(func() { a.diffIcon(ic, size, fg) })
	return btn
}

func (a *app) diffHeader(ws func() *client.Workspace, diff *ui.Memo[*client.Diff], file *ui.Memo[client.DiffFile]) {
	dir := func() string { return liveWorkspaceDir(ws()) }
	statsLabel := a.localeText("%d 文件 · +%d −%d")
	ui.Row().Style(style.Width(style.Fill), style.Padding(5, 10, 5, 12), style.Gap(6), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Text(a.localeText("Diff 评审")).Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)), style.NoShrink(true))
		sshLabel := func() string {
			cur, d := ws(), diff.Get()
			if !isSSHWorkspace(cur) {
				return ""
			}
			label := sshWorkspaceLabel(cur)
			if d != nil && d.Branch != "" {
				label += " · " + d.Branch
			}
			return label
		}
		ui.Show(func() bool { return sshLabel() != "" }, func() {
			ui.Text(sshLabel).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1)).Tooltip(sshLabel)
		})
		ui.Show(func() bool { return dir() != "" }, func() {
			ui.Text(func() string {
				label := a.shortHomePath(dir())
				if cur := ws(); cur != nil && cur.Branch != "" {
					label += " · " + cur.Branch
				}
				return label
			}).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1)).Tooltip(dir)
		})
		drift := func() string {
			if cur := ws(); cur != nil {
				return aheadBehindLabel(cur.Ahead, cur.Behind)
			}
			return ""
		}
		ui.Show(func() bool { return drift() != "" }, func() {
			ui.Text(drift).Key("diff-drift").Tooltip(func() string {
				if cur := ws(); cur != nil {
					return trf("和 %s 相比的提交数", cur.BaseBranch)
				}
				return ""
			}).Style(style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		ui.Show(func() bool { d := diff.Get(); return d != nil && len(d.Files) > 0 }, func() {
			ui.Text(func() string {
				if d := diff.Get(); d != nil {
					return formatText(statsLabel(), len(d.Files), d.Add, d.Del)
				}
				return ""
			}).Style(style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		ui.Spacer()
		ui.Show(func() bool { return dir() != "" && file.Get().Path != "" }, func() {
			a.diffIconButton("diff-preview", iconPreview, 13, 24, 24, "预览完整文件", "以 Markdown / 代码高亮 Tab 打开当前完整文件", onUI(a, func() {
				if base, path := dir(), file.Peek().Path; base != "" && path != "" {
					a.openFilePreview(filepath.Join(base, path), 0)
				}
			}))
		})
	})
}

func (a *app) diffToolbar(c *ui.Context, diff *ui.Memo[*client.Diff], state func() *editor.DiffState, positions *ui.Signal[uint64], syncPosition, refresh func()) {
	changed := onUI(a, func() {})
	ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Padding(5, 8, 5, 8), style.Gap(4), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.DynamicOn(a.uiLocale.Get, func(string) {
			ui.Segmented(binding(a, &a.diffLayout), tr("统一"), tr("并排")).Key("diff-layout").Label(a.localeText("Diff 布局")).OnChange(changed)
			ui.Toggle(binding(a, &a.diffWrap), tr("换行")).Key("diff-wrap").Style(style.FontSize(11)).OnChange(changed)
		})
		treeColor := func() style.Color {
			a.observe()
			pal := a.palette()
			if a.diffTreeView {
				return style.Hex(pal.Accent)
			}
			return style.Hex(pal.Muted)
		}
		tree := ui.ButtonBase().Key("diff-tree-toggle").Label(a.localeText("切换树形目录")).Tooltip(a.localeText("切换文件树 / 平铺列表")).
			Style(style.Width(22), style.Height(22), style.Radius(radiusSm), style.Align(style.Center), style.Justify(style.Center), style.Background(func() style.Color {
				a.observe()
				if a.diffTreeView {
					return treeColor().Alpha(0.16)
				}
				return style.Transparent
			}), style.Hover(style.Background(style.Palette.SurfaceHover))).OnClick(onUI(a, func() {
			a.diffTreeView = !a.diffTreeView
			a.saveLayoutIfChanged()
		}))
		tree.Children(func() { a.diffIcon(iconTree, 13, treeColor) })
		ui.Spacer()
		ui.Show(func() bool { st := state(); return st != nil && len(st.Hunks()) > 0 }, func() {
			ui.Text(func() string {
				positions.Get()
				if st := state(); st != nil {
					count := len(st.Hunks())
					cur, _ := st.CurrentHunk()
					return fmt.Sprintf("%d/%d", cur+1, count)
				}
				return ""
			}).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted)).
				Tooltip(a.localeText("当前改动块 / 总改动块数（⌘F8 下一处 / ⇧⌘F8 上一处）"))
			navigate := func(step int) func() {
				return onUI(a, func() {
					if st := state(); st != nil {
						count := len(st.Hunks())
						if count == 0 {
							return
						}
						cur, _ := st.CurrentHunk()
						next := cur + step
						if next < 0 {
							next = count - 1
						}
						st.GoToHunk(next % count)
						st.Focus()
						syncPosition()
					}
				})
			}
			a.diffIconButton("diff-prev-hunk", iconChevronUp, 12, 20, 22, "上一处改动", "上一处改动 ⇧⌘F8", navigate(-1))
			a.diffIconButton("diff-next-hunk", iconChevronDown, 12, 20, 22, "下一处改动", "下一处改动 ⌘F8", navigate(1))
		})
		ui.Button(a.localeText("查找")).Key("diff-find").Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
			Disabled(func() bool { return state() == nil }).OnClick(onUI(a, func() {
			if st := state(); st != nil {
				st.Run(editor.Find)
			}
		}))
		a.diffIconButton("diff-refresh", iconRefresh, 12, 22, 22, "刷新 diff", "重新采集 diff", refresh)
		ui.Button(a.localeText("复制")).Key("diff-copy").Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
			Tooltip(a.localeText("复制完整 diff")).OnClick(func() {
			if d := diff.Peek(); d != nil {
				c.WriteClipboardThen(d.Text, onDiffClipboard(a))
			}
		})
	})
}

func onDiffClipboard(a *app) func(error) {
	return func(err error) {
		onUI(a, func() {
			if err != nil {
				a.notifyErr(tr("复制 diff 失败"), err)
			} else {
				a.notify(tr("已复制 diff"))
			}
		})()
	}
}

func (a *app) mountDiffEditor(sid, path string, pd *parsedFileDiff, syncPosition func()) {
	c := ui.Current()
	st := pd.state
	a.wireDiffAnnotations(sid, path, pd)
	palette := ui.NewMemo(func() themePalette { a.observe(); return a.palette() })
	theme := ui.NewMemo(func() *editor.Theme { return diffTheme(a.mainTheme(c.Theme()), palette.Get()) })
	type options struct {
		font  editor.Font
		theme *editor.Theme
		wrap  bool
	}
	ui.Watch(func() options {
		a.observe()
		return options{font: a.diffFont(), theme: theme.Get(), wrap: a.diffWrap}
	}, func(opt, _ options) {
		st.Font, st.Theme, st.Wrap, st.LineHeight = opt.font, opt.theme, opt.wrap, 1.5
		st.Refresh()
	})
	ui.Watch(func() diffJump { a.observe(); return a.diffJump }, func(to, _ diffJump) {
		if to.sid != sid || to.path != path {
			return
		}
		a.diffJump = diffJump{}
		c.After(0, func() { // 刚切过来的文件要等排好版才知道行在哪
			st.SetScrollY(max(0, st.LineTop(editor.DiffNew, to.line)-60))
			syncPosition()
		})
	})
	ui.Row().Style(style.Grow(1), style.Width(style.Fill)).Children(func() {
		// beta.9 builds different pane nodes for unified and split layouts.
		ui.DynamicOn(func() bool { a.observe(); return a.diffLayout == 1 }, func(split bool) {
			st.Layout = editor.DiffUnified
			if split {
				st.Layout = editor.DiffSplit
			}
			// DiffView reads the locale again while constructing its nested
			// editors. Track those reads here so a language change only rebuilds
			// the diff's translated controls, inside the stable pane.
			ui.Dynamic(func() {
				view := editor.DiffView(st)
				view.Key("diff-editor-"+sid+"-"+path).Style(style.Grow(1), style.Height(style.Fill)).
					OnPressInside(syncPosition).OnKeyUp(func(ui.KeyEvent) bool { syncPosition(); return false })
			})
			syncPosition()
		})
		a.diffMinimap(sid+"-"+path, pd, syncPosition)
	})
}

func (a *app) diffGitActionBar(sid string) {
	ws := func() *client.Workspace { return a.findWorkspace(sid) }
	msg := binding(a, &a.diffCommitMsg)
	commit := onUI(a, func() {
		if strings.TrimSpace(a.diffCommitMsg) != "" {
			a.commitWorkspaceAction(ws())
		}
	})
	pr := ui.NewMemo(func() client.PRStatus {
		a.observe()
		if pr := a.workspacePrimaryPR(sid); pr != nil {
			return *pr
		}
		return client.PRStatus{}
	})
	prLabel := func() string {
		p := pr.Get()
		label := formatReviewLabel(p.URL, p.Number)
		if p.State != "" && p.State != "OPEN" {
			label += " · " + p.State
		}
		return label
	}
	prTip := a.localeText(" — 在浏览器打开（右键更多）")
	bg := a.diffColor(func(p themePalette) string { return p.SidebarBg })
	accent := a.diffColor(func(p themePalette) string { return p.Accent })
	ui.Row().Style(style.Width(style.Fill), style.Padding(6, 10, 6, 10), style.Gap(6), style.Align(style.Center), style.Background(bg), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.TextInput(msg).Placeholder(a.localeText("提交说明 (Commit)…")).OnSubmit(commit).OnChange(onUI(a, func() {})).
			Key("diff-commit-msg").Style(style.Grow(1))
		ui.Button(a.localeText("提交")).Key("diff-commit-btn").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
			Disabled(func() bool { a.observe(); return strings.TrimSpace(msg.Get()) == "" || a.sshGitBusy[sid] }).Tooltip("git add -A && git commit").OnClick(commit)
		a.reviewStartButton(sid)
		ui.Show(func() bool { return pr.Get().URL != "" }, func() {
			open := func(url string) {
				if !a.skipDial && url != "" {
					_ = mygo.Shell.OpenExternal(url)
				}
			}
			ui.Button(prLabel).Key("diff-open-pr").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11),
				style.Background(func() style.Color { return accent().Alpha(0.14) }), style.TextColor(accent)).
				Tooltip(func() string {
					p := pr.Get()
					tip := p.URL + prTip()
					if strings.TrimSpace(p.Title) != "" {
						tip = p.Title + " — " + tip
					}
					return tip
				}).ContextMenu(func(m *ui.Menu) {
				p := pr.Peek()
				m.Item(tr("在浏览器打开 ") + prLabel()).OnClick(func() { open(p.URL) })
				m.Item(tr("复制链接")).OnClick(onUI(a, func() { a.copyReviewURL(p.URL) }))
				m.Item(tr("在 Web Tab 打开")).OnClick(onUI(a, func() { a.openWebPreview(p.URL) }))
			}).OnClick(func() { open(pr.Peek().URL) })
		})
		ui.Show(func() bool {
			a.observe()
			cur := ws()
			branch := a.diffBranch(cur)
			return cur != nil && pr.Get().URL == "" && branch != "" && branch != "main" && branch != "master" && branch != "HEAD"
		}, func() {
			ui.Button(a.localeText("提 PR…")).Key("diff-create-pr").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11)).
				Tooltip(a.localeText("推送分支并调用 gh pr create 创建 Pull Request")).OnClick(onUI(a, func() { a.openPRModal(ws()) }))
		})
	})
}

func (a *app) wireDiffAnnotations(sid, file string, pd *parsedFileDiff) {
	st := pd.state
	comment := func(r editor.DiffLineRange) {
		onUI(a, func() { a.addCommentAt(sid, file, pd, r) })()
	}
	st.HunkActions = true
	st.RenderHunkActions = func(bar ui.Element, act *editor.DiffHunkActions) {
		bar.Style(style.Direction(style.Horizontal), style.Cursor(style.CursorDefault), style.Gap(4), style.Padding(2, 4, 2, 4), style.Radius(radiusSm), style.Background(style.Palette.Surface),
			style.BorderWidth(1), style.BorderColor(style.Palette.Border)).Children(func() {
			button := func(key, label, text, tip string, fg, bg style.Color, click func()) {
				ui.ButtonBase().Key(key).Style(style.Height(20), style.Padding(0, 6, 0, 6), style.Radius(radiusXs),
					style.Background(bg), style.TextColor(fg)).Label(a.localeText(label)).Tooltip(a.localeText(tip)).OnClick(click).Children(func() {
					ui.Text(a.localeText(text)).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)))
				})
			}
			button("hunk-comment", "批注此块", "批注", "在此改动块添加行内评审意见", style.Palette.Text, style.Palette.SurfaceHover, func() {
				side := editor.DiffNew
				line := act.Hunk.NewStart
				if act.Hunk.NewEnd <= line && act.Hunk.OldEnd > act.Hunk.OldStart {
					side, line = editor.DiffOld, act.Hunk.OldStart
				}
				comment(editor.DiffLineRange{Side: side, Start: line, End: line})
			})
			button("hunk-revert", "还原此块", "↩ 还原", "执行 git apply -R 将此改动块真实还原到工作区", style.Palette.Danger, style.Palette.Danger.Alpha(0.14),
				onUI(a, func() { a.revertDiffHunkAction(sid, file, pd, act.Index) }))
			button("hunk-keep", "标记已审", "✓ 已审", "将此改动块标记为已审（保留新代码并折叠）", style.Palette.Accent, style.Palette.Accent.Alpha(0.18), onUI(a, act.Keep))
		})
	}
	st.OnGutterButton = comment
	// These parts are built lazily, outside the untracked DiffView mount.
	// Keep their localized labels from opting the whole window into rebuilding.
	st.RenderSeparator = func(el ui.Element, sep *editor.DiffSeparator) {
		ui.Untrack(func() struct{} {
			editor.DefaultSeparator(el, sep)
			return struct{}{}
		})
	}
	st.RenderGutterButton = func(el ui.Element, lines editor.DiffLineRange) {
		ui.Untrack(func() struct{} {
			editor.DefaultGutterButton(el, lines)
			return struct{}{}
		})
	}
	st.RenderAnnotation = func(ann editor.DiffAnnotation) {
		if id, ok := ann.Key.(string); ok {
			if cm := a.findComment(sid, id); cm != nil {
				a.diffAnnotation(sid, cm)
			} else if a.findNote(sid, id) != nil {
				a.reviewAnnotation(sid, id)
			}
		}
	}
	ui.WatchFunc(func() []editor.DiffAnnotation {
		a.observe()
		var annotations []editor.DiffAnnotation
		for _, cm := range a.comments[sid] {
			if cm.File != file {
				continue
			}
			height := float32(68)
			if cm.Editing {
				height = 94
			}
			annotations = append(annotations, editor.DiffAnnotation{Side: cm.Side, Line: cm.BufLine, Height: height, Key: cm.ID})
		}
		for _, note := range a.inlineNotes(sid, file) {
			if line := pd.bufLine(note.Line); line >= 0 {
				annotations = append(annotations, editor.DiffAnnotation{Side: editor.DiffNew, Line: line, Height: noteHeight(note.Body), Key: note.key})
			}
		}
		return annotations
	}, func(annotations, _ []editor.DiffAnnotation) {
		st.Annotations = annotations
		st.Refresh()
	}, slices.Equal)
}

func (a *app) diffAnnotation(sid string, cm *diffComment) {
	ui.Column().Key("ann-"+cm.ID).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(6, 10, 6, 10), style.Gap(4),
		style.Background(style.Palette.SurfaceHover), style.BorderWidth(1), style.BorderColor(style.Palette.Accent.Alpha(0.5)), style.Radius(radiusSm)).Children(func() {
		ui.Show(func() bool { a.observe(); return cm.Editing }, func() {
			draft := binding(a, &cm.Draft)
			ui.OnCleanup(func() { delete(a.widgetBindings, &cm.Draft) })
			cancel := onUI(a, func() {
				if strings.TrimSpace(cm.Body) == "" {
					a.deleteComment(sid, cm.ID)
				} else {
					cm.Editing = false
				}
			})
			save := onUI(a, func() {
				if body := strings.TrimSpace(cm.Draft); body != "" {
					cm.Body, cm.Editing = body, false
				}
			})
			placeholder := a.localeText("批注 L%d（Enter 保存，Esc 取消）…")
			ui.TextInput(draft).Placeholder(func() string { return fmt.Sprintf(placeholder(), cm.FileLine) }).OnSubmit(save).OnChange(onUI(a, func() {})).
				Key("ann-in-" + cm.ID).AutoFocus().Style(style.Width(style.Fill)).OnKey(func(ev ui.KeyEvent) bool {
				if ev.Key == ui.KeyEscape && ev.Mods == 0 {
					cancel()
					return true
				}
				return false
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Justify(style.End)).Children(func() {
				ui.Button(a.localeText("取消")).Key("ann-cancel-"+cm.ID).Style(style.Height(22), style.Radius(radiusXs), style.FontSize(11)).OnClick(cancel)
				ui.PrimaryButton(a.localeText("保存")).Key("ann-save-"+cm.ID).Style(style.Height(22), style.Radius(radiusXs), style.FontSize(11)).
					Disabled(func() bool { return strings.TrimSpace(draft.Get()) == "" }).OnClick(save)
			})
		}, func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Textf("L%d", cm.FileLine).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily),
					style.FontFeatures("tnum"), style.TextColor(style.Palette.Accent), style.Padding(1, 5, 1, 5), style.Radius(radiusXs), style.Background(style.Palette.Accent.Alpha(0.15)))
				ui.Spacer()
				ui.Button(a.localeText("编辑")).Key("ann-edit-"+cm.ID).Style(style.Height(20), style.Radius(radiusXs), style.FontSize(10)).OnClick(onUI(a, func() {
					cm.Draft, cm.Editing = cm.Body, true
				}))
				ui.Button(a.localeText("删除")).Key("ann-del-"+cm.ID).Style(style.Height(20), style.Radius(radiusXs), style.FontSize(10), style.TextColor(style.Palette.Danger)).
					OnClick(onUI(a, func() { a.deleteComment(sid, cm.ID) }))
			})
			ui.Text(func() string { a.observe(); return cm.Body }).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(style.Palette.Text))
		})
	})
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

func (a *app) diffMinimap(key string, pd *parsedFileDiff, syncPosition func()) {
	palette := ui.NewMemo(func() themePalette { a.observe(); return a.palette() })
	bg := a.diffColor(func(p themePalette) string { return p.SidebarBg })
	st := pd.state
	mini := ui.Box().Key("diff-minimap-"+key).Style(style.Width(18), style.Height(style.Fill), style.NoShrink(true), style.Background(bg), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 0, 1))
	var minimapScale float64
	mini.Draw(func(p *ui.Painter, r ui.Rect) {
		pal := palette.Peek()
		var total float64 = 1
		if st.New != nil {
			total = max(total, st.LineTop(editor.DiffNew, st.New.LineCount()))
		}
		if st.Old != nil {
			total = max(total, st.LineTop(editor.DiffOld, st.Old.LineCount()))
		}
		scale := float64(r.H) / total
		minimapScale = scale
		at := func(y float64) float32 { return r.Y + float32(y*scale) }
		for _, h := range st.Hunks() {
			col := style.Hex(pal.Accent).Alpha(0.85)
			var topY, botY float64
			if h.OldEnd == h.OldStart {
				col = style.Hex(pal.Success).Alpha(0.85)
				topY = st.LineTop(editor.DiffNew, h.NewStart)
				botY = st.LineTop(editor.DiffNew, max(h.NewEnd, h.NewStart+1))
			} else if h.NewEnd == h.NewStart {
				col = style.Hex(pal.Danger).Alpha(0.85)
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
			p.Fill(viewRect, style.Hex(pal.Text).Alpha(0.08), 0)
			p.Border(viewRect, style.Hex(pal.Muted).Alpha(0.55), 1, 0)
		}
	})
	pd.minimap = mini
	st.OnView = func() {
		mini.Repaint()
		syncPosition()
	}
	ui.OnCleanup(func() {
		// A zoom replacement mounts before this pane is disposed.
		if pd.minimap == mini {
			pd.minimap = ui.Element{}
			st.OnView = nil
		}
	})
	ui.WatchFunc(st.Hunks, func(_, _ []editor.DiffHunk) { mini.Repaint() }, slices.Equal)
	ui.Watch(palette.Get, func(_, _ themePalette) { mini.Repaint() })
	mini.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button == 0 && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
			scale := max(minimapScale, 1e-9)
			st.SetScrollY(float64(ev.Y)/scale - st.ViewportHeight()/2)
		}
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

func (a *app) diffFileStrip(sid string, files *ui.Memo[[]client.DiffFile], file *ui.Memo[client.DiffFile], expanded *ui.Set[string]) {
	// Keep expansion while the tree is hidden or files receive new stats.
	tree := ui.NewMemoFunc(func() diffFileTree { return buildDiffFileTree(files.Get()) }, nil)
	openDirs := func() {
		for _, key := range tree.Peek().Dirs {
			expanded.Add(key)
		}
	}
	ui.Watch(func() string {
		a.observe()
		var signature strings.Builder
		signature.WriteString(a.diffFileFilter)
		for _, f := range files.Get() {
			signature.WriteByte(0)
			signature.WriteString(f.Path)
		}
		return signature.String()
	}, func(_, _ string) { openDirs() })
	ui.Show(func() bool { return len(files.Get()) == 0 }, func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(30), style.Padding(4, 12, 4, 12), style.Align(style.Center),
			style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("无匹配文件")).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted))
		})
	}, func() {
		ui.Show(func() bool { a.observe(); return a.diffTreeView }, func() {
			a.diffFileOutline(sid, files, file, tree, expanded)
		}, func() {
			a.diffFlatFileList(sid, files, file)
		})
	})
}

func (a *app) diffFlatFileList(sid string, files *ui.Memo[[]client.DiffFile], file *ui.Memo[client.DiffFile]) {
	c := ui.Current()
	selection := ui.NewSignal(file.Peek().Path)
	ui.Watch(func() string { return file.Get().Path }, func(path, _ string) { selection.Set(path) })
	font := func() string { a.observe(); return a.codeFontFamily() }
	accent := a.diffColor(func(p themePalette) string { return p.Accent })
	ui.List(files, func(f client.DiffFile) string { return f.Path }, func(f client.DiffFile, row ui.ListRow) {
		hover := ui.NewSignal(false)
		row.Element().OnHover(func(in bool) { hover.Set(in) })
		bg := func() style.Color {
			a.observe()
			pal := a.palette()
			if row.Selected() {
				return style.Hex(pal.SurfaceSel)
			}
			if hover.Get() {
				return style.Hex(pal.SurfaceHov)
			}
			return style.Hex(pal.Bg)
		}
		border := func() style.Color {
			if row.Selected() {
				return accent().Alpha(0.6)
			}
			return style.Transparent
		}
		ui.Row().Style(style.Width(style.Fill), style.Radius(func() float32 { return c.Theme().Radius }), style.Padding(4, 8, 4, 8),
			style.Gap(6), style.Align(style.Center), style.Background(bg), style.BorderWidth(1), style.BorderColor(border)).Tooltip(f.Path).Children(func() {
			diffFileCounts(f, 11)
			ui.Text(shortPath(f.Path)).Style(style.FontSize(11), style.Font(font), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Grow(1))
		})
	}).Select(selection).RowLabel(func(f client.DiffFile) string { return f.Path }).Key("diff-files").
		Style(style.Width(style.Fill), style.Height(func() float32 { return float32(min(len(files.Get())*28+8, 132)) }),
			style.Gap(2), style.Padding(4, 8, 4, 8), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).
		OnChange(onUI(a, func() { a.diffFile[sid] = selection.Peek() }))
}

func diffFileCounts(f client.DiffFile, size float32) {
	attrs := []style.Attr{style.FontSize(size), style.FontWeight(style.Weight(uiWeightMedium)), style.Font(uiMonoFontFamily), style.FontFeatures("tnum")}
	ui.Textf("+%d", f.Add).Style(style.Of(attrs...), style.TextColor(style.Palette.Success))
	ui.Textf("−%d", f.Del).Style(style.Of(attrs...), style.TextColor(style.Palette.Danger))
}

func (a *app) diffFileOutline(sid string, files *ui.Memo[[]client.DiffFile], file *ui.Memo[client.DiffFile], tree *ui.Memo[diffFileTree], expanded *ui.Set[string]) {
	c := ui.Current()
	selection := ui.NewSignal("file:" + file.Peek().Path)
	ui.Watch(func() string { return file.Get().Path }, func(path, _ string) { selection.Set("file:" + path) })
	font := func() string { a.observe(); return a.codeFontFamily() }
	theme := ui.NewMemo(func() ui.Theme {
		a.observe()
		t := *a.mainTheme(c.Theme())
		pal := a.palette()
		t.Accent, t.AccentText, t.SurfacePressed = style.Hex(pal.SurfaceSel), style.Hex(pal.SelTitle), style.Hex(pal.SurfaceHov)
		return t
	})
	type node struct {
		key, label string
		file       client.DiffFile
		count      int
	}
	nodes := func(tree diffFileTree, keys []string) []node {
		out := make([]node, 0, len(keys))
		for _, key := range keys {
			out = append(out, node{key, tree.Labels[key], tree.Files[key], tree.DirStats[key].Files})
		}
		return out
	}
	ui.Themed(func() *ui.Theme { t := theme.Get(); return &t }).Key("diff-tree-theme").Style(style.Width(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Tree(func() []node { t := tree.Get(); return nodes(t, t.Roots) }, func(n node) string { return n.key }, func(n node) []node {
			t := tree.Get()
			return nodes(t, t.Children[n.key])
		}, func(n node, row ui.TreeRow) {
			title := func() style.Color {
				a.observe()
				pal := a.palette()
				if row.Selected() {
					return style.Hex(pal.SelTitle)
				}
				if n.count != 0 {
					return style.Hex(pal.Muted)
				}
				return style.Hex(pal.Text)
			}
			icon := func() style.Color {
				a.observe()
				pal := a.palette()
				if row.Selected() {
					if n.count != 0 {
						return style.Hex(pal.SelSub)
					}
					return style.Hex(pal.Accent)
				}
				return style.Hex(pal.Muted)
			}
			line := ui.Row().Style(style.Width(style.Fill), style.Gap(5), style.Align(style.Center))
			if n.count != 0 {
				line.Children(func() {
					a.diffIcon(iconFolder, 12, icon)
					ui.Text(n.label).Style(style.FontSize(11), style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(title), style.SingleLine(true), style.Grow(1))
					ui.Textf("%d", n.count).Style(style.FontSize(10), style.Font(uiMonoFontFamily), style.FontFeatures("tnum"), style.TextColor(icon))
				})
				return
			}
			line.Tooltip(n.file.Path).Children(func() {
				a.diffIcon(iconDocText, 12, icon)
				ui.Text(n.label).Style(style.FontSize(11), style.Font(font), style.FontWeight(func() style.Weight {
					if row.Selected() {
						return style.Weight(uiWeightSemibold)
					}
					return style.Weight(uiWeightRegular)
				}), style.TextColor(title), style.SingleLine(true), style.Grow(1))
				diffFileCounts(n.file, 10)
			})
		}).Expanded(expanded).Select(selection).RowLabel(func(n node) string {
			if n.count != 0 {
				return n.label
			}
			return n.file.Path
		}).Key("diff-file-tree").Style(style.Width(style.Fill), style.Height(func() float32 {
			return float32(min((len(files.Get())+len(tree.Get().Dirs))*26+8, 168))
		}), style.Padding(4, 6, 4, 6), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).
			OnChange(onUI(a, func() {
				if path, ok := strings.CutPrefix(selection.Peek(), "file:"); ok {
					a.diffFile[sid] = path
				} else {
					selection.Set("file:" + file.Peek().Path)
				}
			}))
	})
}

func (a *app) diffFallbackView(path, content string) {
	c := ui.Current()
	bg := a.diffColor(func(p themePalette) string { return p.TerminalBg })
	font := func() string { a.observe(); return a.codeFontFamily() }
	ui.ScrollView().Key("diff-fallback-"+path).Style(style.Grow(1), style.Width(style.Fill), style.Background(bg), style.Padding(10, 8, 10, 8)).Children(func() {
		if strings.TrimSpace(content) == "" {
			ui.Text(a.localeText("该文件无文本 diff（可能是空文件或二进制文件）")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			return
		}
		for _, ln := range strings.Split(content, "\n") {
			color := func() style.Color { a.observe(); return diffLineColor(a.mainTheme(c.Theme()), a.palette(), ln) }
			attrs := style.Of(style.FontSize(12), style.LineHeight(1.45), style.Font(font), style.TextColor(color))
			ui.Row().Style(style.Gap(6)).Children(func() {
				ui.Text(diffSign(ln)).Style(attrs)
				ui.Text(ln).Style(attrs)
			})
		}
	})
}

func (a *app) sendBackBar(sid string) {
	label := a.localeText("%d 条批注待回传")
	send := func(submit bool) func() {
		return onUI(a, func() {
			if saved := a.savedComments(sid); len(saved) > 0 {
				a.triggerSendBack(sid, saved, submit)
			}
		})
	}
	ui.Column().Style(style.Width(style.Fill), style.Padding(8, 10, 8, 10), style.Gap(6), style.Background(style.Palette.SurfaceHover),
		style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(func() string { a.observe(); return formatText(label(), len(a.savedComments(sid))) }).
				Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(style.Palette.Accent))
			ui.Spacer()
			// 远端 agent 不一定检测得到，留一条自己粘贴的路。
			ui.Show(func() bool { a.observe(); return isSSHWorkspace(a.findWorkspace(sid)) }, func() {
				ui.Button(a.localeText("复制")).Key("sb-copy").Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
					Tooltip(a.localeText("复制批注，自己粘贴给远端 Agent")).OnClick(onUI(a, func() { a.copyComments(sid) }))
			})
			ui.Button(a.localeText("清空")).Key("sb-clear").Style(style.Height(24), style.Radius(radiusSm), style.FontSize(11)).
				OnClick(onUI(a, func() { a.comments[sid] = nil }))
		})
		ui.Row().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
			ui.Button(a.localeText("⏎ 预填回终端")).Key("sb-paste").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11), style.Grow(1)).
				Tooltip(a.localeText("以 bracketed paste 填入主终端输入框，由你按回车发出")).OnClick(send(false))
			ui.PrimaryButton(a.localeText("⏎ 回传并发送")).Key("sb-send").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11), style.Grow(1)).
				Tooltip(a.localeText("回传批注并自动回车发送给 agent")).OnClick(send(true))
		})
	})
}

func sendBackComments(saved []*diffComment) []client.SendBackComment {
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
	return comments
}

func (a *app) triggerSendBack(sid string, saved []*diffComment, submit bool) {
	comments := sendBackComments(saved)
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

func (a *app) reviewFooter(sid string) {
	c := ui.Current()
	type review struct{ state, base string }
	status := ui.NewMemo(func() review {
		a.observe()
		if cur := a.findWorkspace(sid); cur != nil {
			return review{cur.ReviewState, workspaceBaseBranch(cur)}
		}
		return review{}
	})
	merged := a.localeText("✔ 已合并回 %s")
	merge := a.localeText("⇥ 合并回 ")
	confirm := a.localeText("确认合并？")
	mergeTip := a.localeText("把分支合并回 ")
	approveTip := a.localeText("先点「✔ 通过」再合并")
	reviewAction := func(action, reason, toast string) func() {
		return onUI(a, func() {
			a.act(tr(toast), tr("评审 "), func() error {
				updated, err := a.cli.ReviewWorkspace(sid, action, reason)
				if err == nil {
					a.update(func() { a.upsertWorkspace(updated) })
				}
				return err
			})
		})
	}
	ui.Row().Style(style.Width(style.Fill), style.Height(44), style.Padding(0, 10, 0, 10), style.Gap(6), style.Align(style.Center),
		style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Show(func() bool { return status.Get().state == "merged" }, func() {
			ui.Text(func() string { return fmt.Sprintf(merged(), status.Get().base) }).Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(style.Palette.Success))
			ui.Spacer()
			ui.Button(a.localeText("归档并清理 Worktree")).Key("rv-archive").Style(style.Height(28), style.Radius(radiusSm), style.FontSize(12), style.TextColor(style.Palette.Danger)).
				Tooltip(a.localeText("关闭工作区终端并删除此 Worktree")).OnClick(onUI(a, func() { a.requestArchive(sid) }))
		}, func() {
			ui.Button(a.localeText("✔ 通过")).Key("rv-approve").Style(style.Height(28), style.Radius(radiusSm), style.FontSize(12)).
				OnClick(reviewAction("approve", "GUI 评审通过", "已通过评审"))
			ui.Button(a.localeText("✘ 打回")).Key("rv-reject").Style(style.Height(28), style.Radius(radiusSm), style.FontSize(12)).
				OnClick(reviewAction("reject", "GUI 评审打回", "已打回"))
			ui.Spacer()
			ui.PrimaryButton(func() string {
				a.observe()
				if a.confirmMerge {
					return confirm()
				}
				return merge() + status.Get().base
			}).Key("rv-merge").Style(style.Height(28), style.Radius(radiusSm), style.FontSize(12)).
				Disabled(func() bool { return status.Get().state != "approved" }).Tooltip(func() string {
				if status.Get().state != "approved" {
					return approveTip()
				}
				return mergeTip() + status.Get().base
			}).OnClick(onUI(a, func() {
				cur := a.findWorkspace(sid)
				if cur == nil || cur.ReviewState != "approved" {
					return
				}
				if a.confirmMerge && c.Now().Before(a.confirmUntil) {
					a.clearConfirm()
					a.act(cur.Branch+" → "+workspaceBaseBranch(cur)+tr(" 已合并"), tr("合并 "), func() error {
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
					return
				}
				a.clearConfirm()
				a.confirmMerge = true
				a.confirmUntil = c.Now().Add(confirmTTL)
				a.cancelConfirm = c.After(confirmTTL, onUI(a, a.clearConfirm))
			}))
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

func diffLineColor(t *ui.Theme, pal themePalette, ln string) style.Color {
	switch {
	case strings.HasPrefix(ln, "@@"):
		return style.Hex(pal.Accent)
	case strings.HasPrefix(ln, "diff --git "),
		strings.HasPrefix(ln, "index "),
		strings.HasPrefix(ln, "+++ "),
		strings.HasPrefix(ln, "--- "):
		return t.TextMuted
	case strings.HasPrefix(ln, "+"):
		return style.Hex(pal.Success)
	case strings.HasPrefix(ln, "-"):
		return style.Hex(pal.Danger)
	default:
		return t.Text
	}
}
