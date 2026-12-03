package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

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
	mt.Text = ui.Hex(pal.Text)
	mt.Muted = ui.Hex(pal.Muted)
	mt.Link = ui.Hex(pal.Accent)
	mt.Strong = ui.Hex(pal.TextStrong)
	mt.Code = ui.Hex(pal.Text)
	mt.CodeBackground = ui.Hex(pal.SurfaceHov)
	mt.CodeBlockBackground = ui.Hex(pal.Surface)
	mt.CodeBlockBorder = ui.Hex(pal.Border)
	mt.CodeColors = diffTheme(t, pal)
	mt.QuoteBar = ui.Hex(pal.Accent)
	mt.QuoteText = ui.Hex(pal.Muted)
	mt.Rule = ui.Hex(pal.Border)
	mt.TableBorder = ui.Hex(pal.Border)
	mt.TableHeader = ui.Hex(pal.Surface)
	mt.Checkbox = ui.Hex(pal.Accent)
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
	pt.FileErr = ""
	pt.FileContent = ""
	pt.FileEditor = nil

	st, err := os.Stat(p)
	if err != nil {
		pt.FileErr = tr("无法读取文件：") + err.Error()
		return
	}
	if st.IsDir() {
		pt.FileErr = tr("目标为目录，请点击「外部打开」在访达中查看")
		return
	}
	if st.Size() > maxPreviewBytes {
		pt.FileErr = tr("文件超过 2 MB，请点击「外部打开」在默认编辑器中查看")
		return
	}

	data, err := os.ReadFile(p)
	if err != nil {
		pt.FileErr = tr("读取文件失败：") + err.Error()
		return
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		pt.FileErr = tr("二进制文件不支持内嵌文本预览，请点击「外部打开」查看")
		return
	}

	pt.FileContent = string(data)
	buf := editor.NewBuffer(pt.FileContent)
	if lang := editor.LanguageFor(p); lang != nil {
		buf.SetLanguage(lang)
	}
	ed := &editor.State{
		Buffer:         buf,
		ReadOnly:       true,
		KeepScrollbars: true,
		SoftWrap:       pt.FileWrap,
		Label:          filepath.Base(p),
	}
	if targetLine > 0 && buf.LineCount() > 0 {
		if pt.FileIsMD && !keepMDMode {
			pt.FileMDMode = 1
		}
		ln := max(0, min(targetLine-1, buf.LineCount()-1))
		ed.GoTo(editor.Pos{Line: ln, Col: 0})
		ed.ScrollTo(ln)
	}
	pt.FileEditor = ed

	baseDir := filepath.Dir(p)
	pt.FileMDOpts = markdown.Options{
		LoadImage: markdown.FileImages(baseDir),
		OnLink: func(dest string) {
			if strings.HasPrefix(dest, "#") {
				pt.FileMDOpts.Anchor = dest
				pt.FileMDOpts.AnchorVersion++
				return
			}
			if isExternalLink(dest) {
				if !a.skipDial {
					_ = mygo.Shell.OpenExternal(sanitizeTerminalURL(dest))
				}
				return
			}
			cleanDest, line := parseLinkPathAndLine(dest)
			if cleanDest == "" {
				return
			}
			target := cleanDest
			if !filepath.IsAbs(target) {
				target = filepath.Join(baseDir, target)
			}
			if _, sErr := os.Stat(target); sErr == nil {
				a.openFilePreview(target, line)
			} else if !a.skipDial {
				_ = mygo.Shell.OpenExternal(dest)
			}
		},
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

func (a *app) filePanelBody(c *ui.Context, t *ui.Theme, _ *client.Workspace, pt *panelTab) {
	if pt == nil {
		return
	}
	if pt.FilePath != "" && pt.FileContent == "" && pt.FileErr == "" && pt.FileEditor == nil {
		a.loadFileTabContent(pt, 0, true)
	}

	pal := a.palette()
	ui.Column(c).Grow(1).FillWidth().Background(ui.Hex(pal.Surface)).Children(func() {
		// 顶部路径与视图切换栏
		ui.Row(c).FillWidth().Padding(5, 10, 5, 12).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			renderUIIcon(c, iconDocText, 13, ui.Hex(pal.Accent))
			if pt.FilePath != "" {
				ui.Text(c, a.shortHomePath(pt.FilePath)).FontSize(11).Font(uiMonoFontFamily).
					TextColor(t.TextMuted).SingleLine().Tooltip(pt.FilePath).Grow(1)
			} else {
				ui.Spacer(c)
			}

			if pt.FileIsMD && pt.FileErr == "" {
				prevMode := pt.FileMDMode
				ui.Segmented(c.Key("pv-md-mode-"+pt.ID), &pt.FileMDMode, tr("渲染"), tr("源码")).Label(tr("Markdown 预览模式"))
				if pt.FileMDMode != prevMode {
					a.saveLayoutIfChanged()
				}
			}
			if (!pt.FileIsMD || pt.FileMDMode == 1) && pt.FileEditor != nil && pt.FileErr == "" {
				ui.Toggle(c.Key("pv-wrap-"+pt.ID), &pt.FileWrap, tr("换行")).FontSize(11)
				ui.Button(c.Key("pv-find-"+pt.ID), tr("查找")).Height(24).Radius(radiusSm).FontSize(11).
					OnClick(func() {
						pt.FileEditor.Run(editor.Find)
					})
			}
			iconButton(c, "pv-reload-"+pt.ID, iconRefresh, 12, 24, 24, tr("重新加载文件"), tr("从磁盘重新读取当前文件"),
				t.TextMuted, ui.Transparent, pt.FilePath == "", func() {
					a.loadFileTabContent(pt, 0, true)
				})
			if pt.FilePath != "" {
				if ui.Button(c.Key("pv-copy-path-"+pt.ID), tr("复制路径")).Height(24).Radius(radiusSm).FontSize(11).
					Tooltip(tr("复制完整文件路径")).Clicked() {
					c.WriteClipboardThen(pt.FilePath, func(err error) {
						if err != nil {
							a.notifyErr(tr("复制路径失败"), err)
						} else {
							a.notify(tr("已复制文件路径"))
						}
					})
				}
				ui.Button(c.Key("pv-open-ext-"+pt.ID), tr("外部打开")).Height(24).Radius(radiusSm).FontSize(11).
					Disabled(a.skipDial).
					Tooltip(tr("使用系统默认应用打开")).
					OnClick(func() {
						if !a.skipDial {
							if err := mygo.Shell.OpenPath(pt.FilePath); err != nil {
								a.notifyErr(tr("打开文件失败"), err)
							}
						}
					})
			}
		})

		// 主内容区
		if pt.FileErr != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Padding(24).Children(func() {
				ui.Text(c, pt.FileErr).FontSize(13).TextColor(t.TextMuted)
				if pt.FilePath != "" {
					ui.PrimaryButton(c.Key("pv-err-ext-"+pt.ID), tr("用系统默认应用打开")).Disabled(a.skipDial).
						OnClick(func() {
							if !a.skipDial {
								_ = mygo.Shell.OpenPath(pt.FilePath)
							}
						})
				}
			})
			return
		}

		if pt.FileIsMD && pt.FileMDMode == 0 {
			pt.FileMDOpts.Theme = markdownTheme(t, pal, a.codeFontFamily())
			ui.Scroll(c.Key("pv-md-scroll-"+pt.ID)).Grow(1).FillWidth().
				Background(ui.Hex(pal.TerminalBg)).Padding(18, 24, 24, 24).Children(func() {
				markdown.View(c, pt.FileContent, &pt.FileMDOpts).FillWidth()
			})
			return
		}

		if pt.FileEditor != nil {
			pt.FileEditor.Font = a.diffFont()
			pt.FileEditor.LineHeight = 1.5
			pt.FileEditor.Theme = diffTheme(t, pal)
			pt.FileEditor.SoftWrap = pt.FileWrap
			editor.View(c.Key("pv-code-"+pt.ID), pt.FileEditor).Grow(1).FillWidth()
		}
	})
}
