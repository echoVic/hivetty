package main

import (
	"errors"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

// archiveDialog 是归档 Worktree 前的确认弹窗：列出会删什么，可以顺手删掉分支。
type archiveDialog struct {
	open         bool
	seq          int // 每次打开加一，晚到的结果对不上就丢掉
	wid, name    string
	preview      client.ArchivePreview
	checking     bool // 正在从远端看分支合并了没有
	deleteBranch bool
	touched      bool // 用户自己动过「同时删除分支」
	busy         bool
	err          string
}

// requestArchive 归档工作区。Worktree 会删目录，先列出会删什么再动手；其余的直接关。
func (a *app) requestArchive(sid string) {
	s := a.findWorkspace(sid)
	if s == nil || s.Kind != "worktree" || a.skipDial || a.cli == nil {
		a.archiveWorkspace(sid)
		return
	}
	a.archive.seq++
	seq, cli, name := a.archive.seq, a.cli, s.Name
	if name == "" {
		name = s.Branch
	}
	go func() {
		p, err := cli.PreviewArchive(sid, false)
		a.update(func() {
			if a.archive.seq != seq {
				return
			}
			switch {
			case err != nil && oldDaemonError(err):
				a.archiveWorkspace(sid)
			case err != nil:
				a.notifyErr(tr("归档失败"), err)
			case len(p.Dirty) > 0:
				a.openDirtyArchiveAlert(sid, trErr(&engine.DirtyWorktreeError{Dir: p.Dir, Files: p.Dirty}))
			default:
				a.archive = archiveDialog{open: true, seq: seq, wid: sid, name: name}
				a.showArchivePreview(p)
				a.checkArchiveMerged()
			}
		})
	}()
}

// oldDaemonError 认出「daemon 还是旧版本，没有这个接口」。
func oldDaemonError(err error) bool {
	return err != nil && (strings.HasPrefix(err.Error(), "HTTP 404") || strings.HasPrefix(err.Error(), "HTTP 405"))
}

func (a *app) showArchivePreview(p client.ArchivePreview) {
	a.archive.preview = p
	if !a.archive.touched {
		a.archive.deleteBranch = p.Branch != "" && p.MergedInto != ""
	}
}

// checkArchiveMerged 在本地看着没合并时，再去远端看一眼：PR 多半是在网页上合并的。
func (a *app) checkArchiveMerged() {
	d := &a.archive
	if d.preview.Branch == "" || d.preview.MergedInto != "" {
		return
	}
	d.checking = true
	seq, sid, cli := d.seq, d.wid, a.cli
	go func() {
		p, err := cli.PreviewArchive(sid, true)
		a.update(func() {
			if a.archive.seq != seq || !a.archive.open {
				return
			}
			a.archive.checking = false
			if err == nil {
				a.showArchivePreview(p)
			}
		})
	}()
}

func (a *app) submitArchive() {
	d := &a.archive
	if !d.open || d.busy {
		return
	}
	d.busy, d.err = true, ""
	seq, sid, cli, branch, head := d.seq, d.wid, a.cli, d.preview.Branch, ""
	if d.deleteBranch && branch != "" {
		head = d.preview.Head
	}
	go func() {
		var res client.ArchiveResult
		var err error
		if head != "" {
			res, err = cli.ArchiveWorkspaceAndBranch(sid, head)
		} else {
			err = cli.ArchiveWorkspace(sid)
		}
		a.update(func() {
			current := a.archive.seq == seq && a.archive.open
			if err != nil {
				var dirty *client.DirtyWorktreeError
				if errors.As(err, &dirty) {
					if current {
						a.archive.open = false
					}
					a.openDirtyArchiveAlert(sid, trErr(dirty))
					return
				}
				if !current {
					a.notifyErr(tr("归档失败"), err)
					return
				}
				a.archive.busy, a.archive.err = false, trErr(err)
				if errors.Is(err, client.ErrBranchMoved) {
					a.refreshArchivePreview()
				}
				return
			}
			if current {
				a.archive.open = false
			}
			a.removeWorkspaceLocal(sid)
			switch {
			case res.BranchError != "":
				a.notifyErr(trf("已归档，但分支 %s 没有删掉", branch), errors.New(res.BranchError))
			case head != "":
				a.notify(trf("已归档，分支 %s 也删掉了", branch))
			default:
				a.notify(tr("已归档"))
			}
		})
	}()
}

// refreshArchivePreview 在分支有了新提交之后重新列一遍，让用户照新的情况再确认。
func (a *app) refreshArchivePreview() {
	seq, sid, cli := a.archive.seq, a.archive.wid, a.cli
	go func() {
		p, err := cli.PreviewArchive(sid, false)
		a.update(func() {
			if err == nil && a.archive.seq == seq && a.archive.open {
				a.archive.touched = false
				a.showArchivePreview(p)
			}
		})
	}()
}

type archiveLine struct {
	text string
	warn bool
}

// archiveLines 说明归档会带走什么、留下什么。
func (a *app) archiveLines() []archiveLine {
	p := a.archive.preview
	var out []archiveLine
	if p.Terminals > 0 {
		line := archiveLine{text: trf("结束 %d 个终端", p.Terminals)}
		if p.Working > 0 {
			line = archiveLine{text: trf("结束 %d 个终端，其中 %d 个 Agent 还在干活", p.Terminals, p.Working), warn: true}
		}
		out = append(out, line)
	}
	out = append(out, archiveLine{text: trf("删除目录 %s", a.shortHomePath(p.Dir))})
	if p.IgnoredCount > 0 {
		names := strings.Join(p.Ignored, tr("、"))
		text := trf("目录里被 Git 忽略的文件也会删掉：%s", names)
		if p.IgnoredCount > len(p.Ignored) {
			text = trf("目录里被 Git 忽略的文件也会删掉：%s 等 %d 项", names, p.IgnoredCount)
		}
		out = append(out, archiveLine{text: text})
	}
	if p.Orphans > 0 {
		out = append(out, archiveLine{text: trf("有 %d 个提交不在任何分支上，归档后找不回来", p.Orphans), warn: true})
	}
	if p.KeptBranch != "" {
		out = append(out, archiveLine{text: trf("分支 %s 会保留", p.KeptBranch)})
	}
	if p.BaseOf != "" {
		out = append(out, archiveLine{text: trf("分支会保留：工作区「%s」以它为基准", p.BaseOf)})
	}
	return out
}

// archiveBranchNote 说明要不要删分支时该知道的事，warn 表示删了会丢东西。
func (a *app) archiveBranchNote() (text string, warn bool) {
	d := a.archive
	p := d.preview
	switch {
	case p.Branch == "":
		return "", false
	case p.MergedInto != "":
		return trf("里面的提交都已经在 %s 里", p.MergedInto), false
	case p.Unpushed > 0 && d.deleteBranch:
		return trf("%d 个提交还没合并到 %s，其中 %d 个只在这台电脑上，删掉就找不回来", p.Unmerged, p.BaseBranch, p.Unpushed), true
	case p.Unpushed > 0:
		text = trf("%d 个提交还没合并到 %s，其中 %d 个只在这台电脑上", p.Unmerged, p.BaseBranch, p.Unpushed)
	default:
		text = trf("%d 个提交还没合并到 %s，都推送过", p.Unmerged, p.BaseBranch)
	}
	if d.checking {
		text += tr(" · 正在看远端合并了没有…")
	} else if p.FetchError != "" {
		text += tr(" · 没连上远端，可能不是最新情况")
	}
	return text, false
}

func (a *app) archiveModal() {
	open, deleteBranch := binding(a, &a.archive.open), binding(a, &a.archive.deleteBranch)
	closeModal := func() { a.archive.open = false }
	a.trackOverlay(&a.archive.open, func() {})
	warnColor := func() style.Color { a.observe(); return style.Hex(a.dialogPalette().Warn) }
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 480 })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(func() string { a.observe(); return trf("归档「%s」", a.archive.name) }).
				Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.SingleLine(true), style.Grow(1), style.Shrink(1))
			a.formCloseButton("archive-close", "关闭", "关闭弹窗 (Esc)", closeModal)
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(8)).Children(func() {
			ui.For(func() []archiveLine { a.observe(); return a.archiveLines() }, func(l archiveLine) archiveLine { return l }, func(l archiveLine) {
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Start)).Children(func() {
					ui.Text("•").Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					line := ui.Text(l.text).Style(style.FontSize(12), style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.Width(0))
					if l.warn {
						line.Style(style.TextColor(warnColor))
					}
				})
			})
			ui.Show(func() bool { a.observe(); return a.archive.preview.Branch != "" }, func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(3), style.Padding(4, 0, 0, 0)).Children(func() {
					ui.DynamicOn(func() string { a.observe(); return a.archive.preview.Branch }, func(branch string) {
						ui.Checkbox(deleteBranch, trf("同时删除分支 %s", branch)).Key("archive-branch").Style(style.FontSize(12)).
							OnChange(onUI(a, func() { a.archive.touched = true }))
					})
					ui.Text(func() string { a.observe(); text, _ := a.archiveBranchNote(); return text }).Key("archive-branch-note").
						Style(style.FontSize(11), style.LineHeight(1.45), style.Width(style.Fill), style.Padding(0, 0, 0, 24), style.TextColor(func() style.Color {
							a.observe()
							if _, warn := a.archiveBranchNote(); warn {
								return style.Palette.Danger
							}
							return style.Palette.TextMuted
						}))
				})
			})
			ui.Show(func() bool { a.observe(); return a.archive.err != "" }, func() {
				ui.Text(func() string { a.observe(); return a.archive.err }).Style(style.FontSize(12), style.TextColor(style.Palette.Danger), style.Width(style.Fill))
			})
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Align(style.Center),
			style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) }), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Spacer()
			ui.Button(a.localeText("取消")).Key("archive-cancel").OnClick(onUI(a, closeModal))
			ui.PrimaryButton(func() string {
				a.observe()
				switch {
				case a.archive.busy:
					return tr("正在归档…")
				case a.archive.deleteBranch && a.archive.preview.Branch != "":
					return tr("归档并删除分支")
				}
				return tr("归档")
			}).Key("archive-submit").AutoFocus().Disabled(func() bool { a.observe(); return a.archive.busy }).OnClick(onUI(a, a.submitArchive))
		})
	})
}
