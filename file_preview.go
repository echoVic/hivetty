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

func (a *app) openFilePreview(rawPath string, targetLine int) {
	p := engine.ExpandHomePath(strings.TrimSpace(rawPath))
	if p == "" {
		return
	}
	p = filepath.Clean(p)
	st, err := os.Stat(p)
	if err != nil {
		a.previewPath = p
		a.previewTitle = filepath.Base(p)
		a.previewContent = ""
		a.previewEditor = nil
		a.previewErr = "无法读取文件：" + err.Error()
		a.previewOpen = true
		return
	}
	if st.IsDir() {
		if !a.skipDial {
			_ = mygo.Shell.OpenPath(p)
		}
		return
	}

	a.previewPath = p
	a.previewTitle = filepath.Base(p)
	a.previewIsMD = isMarkdownPath(p)
	a.previewMDMode = 0
	a.previewErr = ""
	a.previewContent = ""
	a.previewEditor = nil

	if st.Size() > maxPreviewBytes {
		a.previewErr = "文件超过 2 MB，请点击「外部打开」在默认编辑器中查看"
		a.previewOpen = true
		return
	}

	data, err := os.ReadFile(p)
	if err != nil {
		a.previewErr = "读取文件失败：" + err.Error()
		a.previewOpen = true
		return
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		a.previewErr = "二进制文件不支持内嵌文本预览，请点击「外部打开」查看"
		a.previewOpen = true
		return
	}

	a.previewContent = string(data)
	buf := editor.NewBuffer(a.previewContent)
	if lang := editor.LanguageFor(p); lang != nil {
		buf.SetLanguage(lang)
	}
	ed := &editor.State{
		Buffer:         buf,
		ReadOnly:       true,
		KeepScrollbars: true,
		SoftWrap:       a.previewWrap,
		Label:          filepath.Base(p),
	}
	if targetLine > 0 && buf.LineCount() > 0 {
		if a.previewIsMD {
			a.previewMDMode = 1
		}
		ln := max(0, min(targetLine-1, buf.LineCount()-1))
		ed.GoTo(editor.Pos{Line: ln, Col: 0})
		ed.ScrollTo(ln)
	}
	a.previewEditor = ed

	baseDir := filepath.Dir(p)
	a.previewMDOpts = markdown.Options{
		LoadImage: markdown.FileImages(baseDir),
		OnLink: func(dest string) {
			if strings.HasPrefix(dest, "#") {
				a.previewMDOpts.Anchor = dest
				a.previewMDOpts.AnchorVersion++
				return
			}
			if strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") || strings.HasPrefix(dest, "mailto:") {
				if !a.skipDial {
					_ = mygo.Shell.OpenExternal(dest)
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
	a.previewOpen = true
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
			Title:       "选择要预览的文件",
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

func (a *app) filePreviewModal(c *ui.Context, t *ui.Theme) {
	pal := a.palette()
	winW, winH := c.Size()
	modalW := clampFloat32(winW*0.78, 560, 960)
	modalH := clampFloat32(winH*0.80, 420, 740)

	a.sheetModal(c, &a.previewOpen, modalW, func(panel ui.Element) {
		panel.Height(modalH)
		// 顶部标题与操作栏
		ui.Row(c).FillWidth().Height(42).Padding(0, 12, 0, 14).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			renderUIIcon(c, iconDocText, 14, ui.Hex(pal.Accent))
			title := a.previewTitle
			if title == "" {
				title = "文件预览"
			}
			ui.Text(c, title).FontSize(13).FontWeight(uiWeightSemibold).SingleLine()
			if a.previewPath != "" {
				ui.Text(c, a.shortHomePath(a.previewPath)).FontSize(11).Font(uiMonoFontFamily).
					TextColor(t.TextMuted).SingleLine().Tooltip(a.previewPath).Grow(1)
			} else {
				ui.Spacer(c)
			}

			if a.previewIsMD && a.previewErr == "" {
				ui.Segmented(c.Key("pv-md-mode"), &a.previewMDMode, "渲染", "源码").Label("Markdown 预览模式")
			}
			if (!a.previewIsMD || a.previewMDMode == 1) && a.previewEditor != nil && a.previewErr == "" {
				ui.Toggle(c.Key("pv-wrap"), &a.previewWrap, "换行").FontSize(11)
				ui.Button(c.Key("pv-find"), "查找").Height(24).Radius(radiusSm).FontSize(11).
					OnClick(func() {
						a.previewEditor.Run(editor.Find)
					})
			}
			if a.previewPath != "" {
				if ui.Button(c.Key("pv-copy-path"), "复制路径").Height(24).Radius(radiusSm).FontSize(11).
					Tooltip("复制完整文件路径").Clicked() {
					c.WriteClipboardThen(a.previewPath, func(err error) {
						if err != nil {
							a.notifyErr("复制路径失败", err)
						} else {
							a.notify("已复制文件路径")
						}
					})
				}
				ui.Button(c.Key("pv-open-ext"), "外部打开").Height(24).Radius(radiusSm).FontSize(11).
					Disabled(a.skipDial).
					Tooltip("使用系统默认应用打开").
					OnClick(func() {
						if !a.skipDial {
							if err := mygo.Shell.OpenPath(a.previewPath); err != nil {
								a.notifyErr("打开文件失败", err)
							}
						}
					})
			}
			iconButton(c, "pv-close", iconClose, 12, 24, 24, "关闭预览", "关闭文件预览 (Esc)",
				t.TextMuted, ui.Transparent, false, func() { a.previewOpen = false })
		})

		// 主内容区
		if a.previewErr != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Padding(24).Children(func() {
				ui.Text(c, a.previewErr).FontSize(13).TextColor(t.TextMuted)
				if a.previewPath != "" {
					ui.PrimaryButton(c.Key("pv-err-ext"), "用系统默认应用打开").Disabled(a.skipDial).
						OnClick(func() {
							if !a.skipDial {
								_ = mygo.Shell.OpenPath(a.previewPath)
							}
						})
				}
			})
			return
		}

		if a.previewIsMD && a.previewMDMode == 0 {
			a.previewMDOpts.Theme = markdownTheme(t, pal, a.codeFontFamily())
			ui.Scroll(c.Key("pv-md-scroll")).Grow(1).FillWidth().
				Background(ui.Hex(pal.TerminalBg)).Padding(18, 24, 24, 24).Children(func() {
				markdown.View(c, a.previewContent, &a.previewMDOpts).FillWidth()
			})
			return
		}

		if a.previewEditor != nil {
			a.previewEditor.Font = a.diffFont()
			a.previewEditor.LineHeight = 1.5
			a.previewEditor.Theme = diffTheme(t, pal)
			a.previewEditor.SoftWrap = a.previewWrap
			editor.View(c.Key("pv-code-"+a.previewPath), a.previewEditor).Grow(1).FillWidth()
		}
	})
}
