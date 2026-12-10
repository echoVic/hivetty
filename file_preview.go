package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

const maxPreviewBytes = 2 << 20 // 2 MB

func isMarkdownPath(p string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(p))) {
	case ".md", ".markdown", ".mdx":
		return true
	default:
		return false
	}
}

func isPreviewableFile(p string) bool {
	if isMarkdownPath(p) {
		return true
	}
	if editor.LanguageFor(p) != nil {
		return true
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(p)))
	switch base {
	case "makefile", "dockerfile", "cmakelists.txt", "go.mod", "go.sum",
		".gitignore", ".gitattributes", ".editorconfig", ".env", ".env.local",
		".env.example", ".hivetty.json", ".hivetty.local.json":
		return true
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".txt", ".log", ".cfg", ".conf", ".ini", ".csv", ".tsv",
		".xml", ".svg", ".jsonc", ".hcl", ".proto", ".graphql", ".gql", ".sql":
		return true
	}
	return false
}

func markdownTheme(t *ui.Theme, pal themePalette, codeFont string) *markdown.Theme {
	mt := markdown.DefaultTheme(t)
	mt.Font = t.Font
	mt.FontSize = 14
	mt.CodeFont = codeFont
	mt.LineHeight = 1.55
	mt.CodeLineHeight = 1.45
	mt.Text = style.Hex(pal.Text)
	mt.Muted = style.Hex(pal.Muted)
	mt.Link = style.Hex(pal.Accent)
	mt.Strong = style.Hex(pal.TextStrong)
	mt.Code = style.Hex(pal.Text)
	mt.CodeBackground = style.Hex(pal.SurfaceHov)
	mt.CodeBlockBackground = style.Hex(pal.Surface)
	mt.CodeBlockBorder = style.Hex(pal.Border)
	et := diffTheme(t, pal)
	mt.CodeColors = &markdown.CodeColors{Text: et.Text}
	for i, token := range et.Tokens {
		mt.CodeColors.Tokens[i] = markdown.TokenStyle(token)
	}
	mt.QuoteBar = style.Hex(pal.Accent)
	mt.QuoteText = style.Hex(pal.Muted)
	mt.Rule = style.Hex(pal.Border)
	mt.TableBorder = style.Hex(pal.Border)
	mt.TableHeader = style.Hex(pal.Surface)
	mt.Checkbox = style.Hex(pal.Accent)
	return mt
}

// openFilePreview 在当前工作区聚焦窗格内新建或复用对应文件/Markdown 预览 Tab。
func (a *app) openFilePreview(rawPath string, targetLine int) {
	p := engine.ExpandHomePath(strings.TrimSpace(rawPath))
	if p == "" {
		return
	}
	p = filepath.Clean(p)
	st, err := os.Stat(p)
	if err == nil && st.IsDir() {
		if !a.skipDial {
			_ = mygo.Shell.OpenPath(p)
		}
		return
	}

	s := a.selWorkspace()
	if s == nil {
		return
	}
	wid := s.ID
	m := a.workspacePanelMap(wid)

	var pt *panelTab
	for _, item := range m {
		if item != nil && item.Kind == panelTabFile && item.FilePath == p {
			pt = item
			break
		}
	}
	if pt == nil {
		pt = &panelTab{
			ID:       a.nextPanelTabID(panelTabFile),
			Kind:     panelTabFile,
			Title:    filepath.Base(p),
			FilePath: p,
		}
	}
	a.loadFileTabContent(pt, targetLine, false)
	a.attachPanelTab(wid, pt)
}

func (a *app) loadFileTabContent(pt *panelTab, targetLine int, keepMDMode bool) {
	if pt == nil || pt.FilePath == "" {
		return
	}
	p := pt.FilePath
	pt.Title = filepath.Base(p)
	pt.FileIsMD = isMarkdownPath(p)
	if !keepMDMode {
		pt.FileMDMode = 0
	}
	pt.FileMDAnchor = ""
	content, message := readFilePreview(p)
	oldContent := pt.FileContent
	pt.FileContent = content
	pt.FileErr = message
	if message != "" {
		pt.FileEditor = nil
		return
	}

	ed := pt.FileEditor
	if ed == nil {
		buf := editor.NewBuffer(content)
		if lang := editor.LanguageFor(p); lang != nil {
			buf.SetLanguage(lang)
		}
		ed = &editor.State{
			Buffer:         buf,
			Font:           a.diffFont(),
			LineHeight:     filePreviewLineHeight,
			ReadOnly:       true,
			KeepScrollbars: true,
			SoftWrap:       pt.FileWrap,
			Label:          filepath.Base(p),
		}
		pt.FileEditor = ed
	} else if content != oldContent {
		ed.Buffer.Reset(content)
	}
	if targetLine > 0 {
		if pt.FileIsMD && !keepMDMode {
			pt.FileMDMode = 1
		}
		ln := max(0, min(targetLine-1, ed.Buffer.LineCount()-1))
		ed.GoTo(editor.Pos{Line: ln, Col: 0})
		ed.ScrollTo(ln)
	}
}

const filePreviewLineHeight = 1.5

func readFilePreview(p string) (content, message string) {
	st, err := os.Stat(p)
	if err != nil {
		return "", tr("无法读取文件：") + err.Error()
	}
	if st.IsDir() {
		return "", tr("目标为目录，请点击「外部打开」在访达中查看")
	}
	if st.Size() > maxPreviewBytes {
		return "", tr("文件超过 2 MB，请点击「外部打开」在默认编辑器中查看")
	}

	data, err := os.ReadFile(p)
	if err != nil {
		return "", tr("读取文件失败：") + err.Error()
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return "", tr("二进制文件不支持内嵌文本预览，请点击「外部打开」查看")
	}
	return string(data), ""
}

func (a *app) openFilePreviewLink(wid, baseDir, dest string) {
	if isExternalLink(dest) {
		if !a.skipDial {
			_ = mygo.Shell.OpenExternal(sanitizeTerminalURL(dest))
		}
		return
	}
	path, line := parseLinkPathAndLine(dest)
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(baseDir, path)
	}
	if _, err := os.Stat(path); err == nil {
		if a.selID == wid {
			a.openFilePreview(path, line)
		}
	} else if !a.skipDial {
		_ = mygo.Shell.OpenExternal(dest)
	}
}

func (a *app) openFileDialogForPreview() {
	if a.skipDial {
		return
	}
	win := a.win
	startDir := a.repoDir
	if s := a.selWorkspace(); s != nil {
		if d := a.paneLiveDir(s, ""); d != "" {
			startDir = d
		}
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      win,
			Title:       tr("选择要预览的文件"),
			DefaultPath: startDir,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		a.update(func() {
			a.openFilePreview(chosen, 0)
		})
	}()
}

func (a *app) filePanelBody(_ *ui.Theme, s *client.Workspace, pt *panelTab) {
	if pt == nil {
		return
	}
	c := ui.Current()
	wid := s.ID
	alive := func() bool { return a.panelTab(wid, pt.ID) == pt }
	action := func(fn func()) func() {
		return onUI(a, func() {
			if alive() {
				fn()
			}
		})
	}
	if pt.FilePath != "" && pt.FileErr == "" && pt.FileEditor == nil {
		// Restored tabs load lazily. The tab may close before this runs.
		c.Post(action(func() {
			if pt.FileErr == "" && pt.FileEditor == nil {
				a.loadFileTabContent(pt, 0, true)
			}
		}))
	}

	mode := ui.NewSignal(pt.FileMDMode)
	wrap := ui.NewSignal(pt.FileWrap)
	ui.Watch(func() int { a.observe(); return pt.FileMDMode }, func(value, _ int) { mode.Set(value) })
	ui.Watch(func() bool { a.observe(); return pt.FileWrap }, func(value, _ bool) { wrap.Set(value) })
	isMarkdown := func() bool { a.observe(); return pt.FileIsMD }
	hasError := func() bool { a.observe(); return pt.FileErr != "" }
	showMarkdown := func() bool { return isMarkdown() && mode.Get() == 0 && !hasError() }
	showEditor := func() bool { return !showMarkdown() && !hasError() }
	editorState := func() *editor.State { a.observe(); return pt.FileEditor }
	openExternal := action(func() {
		if !a.skipDial {
			if err := mygo.Shell.OpenPath(pt.FilePath); err != nil {
				a.notifyErr(tr("打开文件失败"), err)
			}
		}
	})
	buttonStyle := style.Of(style.Height(24), style.Radius(radiusSm), style.FontSize(11))

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Background(func() style.Color {
		a.observe()
		return style.Hex(a.palette().Surface)
	})).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(5, 10, 5, 12), style.Gap(8), style.Align(style.Center),
			style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			renderUIIcon(iconDocText, 13, style.Palette.Accent)
			if pt.FilePath != "" {
				ui.Text(a.shortHomePath(pt.FilePath)).Style(style.FontSize(11), style.Font(uiMonoFontFamily),
					style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Grow(1)).Tooltip(pt.FilePath)
			} else {
				ui.Spacer()
			}
			ui.Show(func() bool { return isMarkdown() && !hasError() }, func() {
				rendered, source := a.localeText("渲染"), a.localeText("源码")
				ui.DynamicOn(func() [2]string { return [2]string{rendered(), source()} }, func(labels [2]string) {
					ui.Segmented(mode, labels[0], labels[1]).Key("pv-md-mode-" + pt.ID).
						Label(a.localeText("Markdown 预览模式")).OnChange(action(func() {
						pt.FileMDMode = mode.Peek()
						a.saveLayoutIfChanged()
					}))
				})
			})
			ui.Show(func() bool { return showEditor() && editorState() != nil }, func() {
				ui.Toggle(wrap, "").Key("pv-wrap-" + pt.ID).Style(style.FontSize(11)).Label(a.localeText("换行")).
					OnChange(action(func() { pt.FileWrap = wrap.Peek() })).Children(func() { ui.Text(a.localeText("换行")) })
				ui.Button(a.localeText("查找")).Key("pv-find-" + pt.ID).Style(buttonStyle).OnClick(action(func() {
					if pt.FileEditor != nil {
						pt.FileEditor.Run(editor.Find)
					}
				}))
			})
			iconButton("pv-reload-"+pt.ID, iconRefresh, 12, 24, 24, "", "", style.Palette.TextMuted, style.Transparent,
				pt.FilePath == "", action(func() { a.loadFileTabContent(pt, 0, true) })).
				Label(a.localeText("重新加载文件")).Tooltip(a.localeText("从磁盘重新读取当前文件"))
			if pt.FilePath != "" {
				ui.Button(a.localeText("复制路径")).Key("pv-copy-path-" + pt.ID).Style(buttonStyle).
					Tooltip(a.localeText("复制完整文件路径")).OnClick(action(func() {
					c.WriteClipboardThen(pt.FilePath, func(err error) {
						if err != nil {
							a.notifyErr(tr("复制路径失败"), err)
						} else {
							a.notify(tr("已复制文件路径"))
						}
					})
				}))
				ui.Button(a.localeText("外部打开")).Key("pv-open-ext-" + pt.ID).Style(buttonStyle).Disabled(a.skipDial).
					Tooltip(a.localeText("使用系统默认应用打开")).OnClick(openExternal)
			}
		})

		ui.Show(hasError, func() {
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center),
				style.Gap(10), style.Padding(24)).Children(func() {
				ui.Text(func() string { a.observe(); return pt.FileErr }).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
				if pt.FilePath != "" {
					ui.PrimaryButton(a.localeText("用系统默认应用打开")).Key("pv-err-ext-" + pt.ID).Disabled(a.skipDial).OnClick(openExternal)
				}
			})
		})

		ui.Show(showMarkdown, func() { a.fileMarkdownView(wid, pt) })

		type editorMount struct {
			state  *editor.State
			locale string
		}
		ui.DynamicOn(func() editorMount {
			return editorMount{editorState(), c.Locale()}
		}, func(mount editorMount) {
			ed := mount.state
			if ed == nil {
				return
			}
			type editorAppearance struct {
				theme   *ui.Theme
				palette themePalette
				font    editor.Font
				wrap    bool
			}
			ui.Watch(func() editorAppearance {
				a.observe()
				return editorAppearance{a.mainTheme(c.Theme()), a.palette(), a.diffFont(), wrap.Get()}
			}, func(value, _ editorAppearance) {
				ed.Font = value.font
				ed.LineHeight = filePreviewLineHeight
				ed.Theme = diffTheme(value.theme, value.palette)
				ed.SoftWrap = value.wrap
				ed.Refresh()
			})
			// In beta.9 the editor caches its strings at mount. Track locale in
			// the key, since a body read would rebuild the whole workbench.
			view := ui.Untrack(func() ui.Element { return editor.View(ed) })
			view.Key("pv-code-"+pt.ID).Style(style.Grow(1), style.Width(style.Fill)).
				Hidden(func() bool { return !showEditor() })
		})
	})
}

func (a *app) fileMarkdownView(wid string, pt *panelTab) {
	c := ui.Current()
	baseDir := filepath.Dir(pt.FilePath)
	loadImage := markdown.FileImages(baseDir)
	ui.ScrollView().Key("pv-md-scroll-"+pt.ID).Style(style.Grow(1), style.Width(style.Fill), style.Padding(18, 24, 24, 24),
		style.Background(func() style.Color { a.observe(); return style.Hex(a.palette().TerminalBg) })).Children(func() {
		// Markdown reads its options at mount. Keep the scroll container and
		// replace the document view only when its appearance changes.
		type markdownAppearance struct {
			theme    *ui.Theme
			palette  themePalette
			codeFont string
		}
		ui.DynamicOn(func() markdownAppearance {
			a.observe()
			return markdownAppearance{a.mainTheme(c.Theme()), a.palette(), a.codeFontFamily()}
		}, func(value markdownAppearance) {
			var view *markdown.ViewElement
			theme := markdownTheme(value.theme, value.palette, value.codeFont)
			// The beta.9 code and standalone image builders read Locale in
			// their own component bodies, which can rebuild the workbench.
			opts := &markdown.Options{
				Theme: theme,
				CodeBlock: func(block *markdown.CodeBlockView) {
					a.fileMarkdownCodeBlock(theme, block)
				},
				Block: func(doc *parser.Document, i int) bool {
					return a.fileMarkdownImageBlock(theme, doc, i, loadImage)
				},
				Anchor: func() string { a.observe(); return pt.FileMDAnchor },
				OnLink: func(dest string) {
					if a.panelTab(wid, pt.ID) != pt {
						return
					}
					if strings.HasPrefix(dest, "#") {
						pt.FileMDAnchor = dest
						view.ScrollToAnchor(dest)
						return
					}
					onUI(a, func() { a.openFilePreviewLink(wid, baseDir, dest) })()
				},
			}
			view = markdown.View(func() string { a.observe(); return pt.FileContent }, opts)
			view.Style(style.Width(style.Fill))
		})
	})
}

func (a *app) fileMarkdownCodeBlock(theme *markdown.Theme, block *markdown.CodeBlockView) {
	c := ui.Current()
	copyText := a.localeText("复制")
	label := "Code"
	if block.Language != "" {
		label += ", " + block.Language
	}
	copied := ui.NewSignal(false)
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	ui.Column().Style(style.Background(theme.CodeBlockBackground), style.BorderWidth(1), style.BorderColor(theme.CodeBlockBorder),
		style.Radius(theme.CodeBlockRadius), style.Overflow(style.Clip)).Role(ui.RoleGroup).Label(label).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Padding(theme.FontSize*0.35, theme.FontSize*0.4, 0, theme.CodeBlockPadding*theme.FontSize)).Children(func() {
			ui.Text(block.Language).Style(style.FontSize(theme.FontSize*0.8), style.TextColor(theme.Muted)).Unselectable()
			ui.Spacer()
			ui.Button(func() string {
				if copied.Get() {
					if a.uiLocale.Get() == langEN {
						return "Copied"
					}
					return "已复制"
				}
				return copyText()
			}).Label(copyText).Disabled(block.Open).Style(style.FontSize(theme.FontSize*0.8), style.TextColor(theme.Muted)).OnClick(func() {
				c.WriteClipboard(block.Code())
				copied.Set(true)
				if cancel != nil {
					cancel()
				}
				cancel = c.After(2*time.Second, func() { copied.Set(false) })
			})
		})
		block.Body()
	})
}

func (a *app) fileMarkdownImageBlock(theme *markdown.Theme, doc *parser.Document, i int, loadImage func(string) (ui.ImageSource, error)) bool {
	if doc.Block(i).Kind != parser.Paragraph {
		return false
	}
	inlines := doc.Inlines(i)
	count := 0
	for k := 0; k < len(inlines); k = inlines[k].Next {
		in := inlines[k]
		switch in.Kind {
		case parser.Image:
			count++
		case parser.SoftBreak, parser.LineBreak:
		case parser.Text:
			if strings.TrimSpace(in.Text) != "" {
				return false
			}
		default:
			return false
		}
	}
	if count == 0 {
		return false
	}
	ui.Column().Style(style.Gap(theme.FontSize*0.5), style.Align(style.Start)).Children(func() {
		for k := 0; k < len(inlines); k = inlines[k].Next {
			in := inlines[k]
			if in.Kind == parser.Image {
				a.fileMarkdownImage(theme, in, parser.PlainText(inlines[k+1:in.Next]), loadImage)
			}
		}
	})
	return true
}

func (a *app) fileMarkdownImage(theme *markdown.Theme, in parser.Inline, alt string, loadImage func(string) (ui.ImageSource, error)) {
	image := ui.NewAsync(func() string { return in.Dest }, func(_ context.Context, dest string) (ui.ImageSource, error) {
		if in.Pending || dest == "" {
			return nil, nil
		}
		src, _ := loadImage(dest)
		return src, nil
	})
	fallback := func() {
		ui.Text(func() string {
			if alt != "" {
				return alt
			}
			if a.uiLocale.Get() == langEN {
				return "Image"
			}
			return "图片"
		}).Role(ui.RoleImage).Style(style.Padding(theme.FontSize*0.5, theme.FontSize*0.75),
			style.Radius(theme.FontSize*0.3), style.Background(theme.CodeBackground),
			style.FontSize(theme.FontSize*0.875), style.TextColor(theme.Muted))
	}
	ui.Loading(fallback, func() {
		ui.DynamicOn(image.Get, func(src ui.ImageSource) {
			if src == nil {
				fallback()
				return
			}
			img := ui.Image(func() ui.ImageSource { return src }).Fit(ui.Contain)
			img.Style(style.MaxWidth(style.Percent(100)), style.Radius(theme.FontSize*0.3)).Label(alt)
			switch src := src.(type) {
			case *ui.Bitmap:
				w, h := src.Size()
				if w > 0 && h > 0 {
					img.Style(style.Height(style.Auto), style.AspectRatio(float32(w)/float32(h)))
				}
			case *ui.SVG:
				w, h := src.Size()
				if w > 0 && h > 0 {
					img.Style(style.Height(style.Auto), style.AspectRatio(w/h))
				}
			}
			if in.Title != "" {
				img.Tooltip(in.Title)
			}
		})
	})
}
