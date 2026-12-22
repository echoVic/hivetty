package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

func formatSingleHunkPatch(fp editor.FilePatch, hunkIdx int) string {
	if hunkIdx < 0 || hunkIdx >= len(fp.Hunks) {
		return ""
	}
	h := fp.Hunks[hunkIdx]
	oldName := "/dev/null"
	if strings.TrimSpace(fp.OldName) != "" {
		oldName = "a/" + strings.TrimPrefix(fp.OldName, "a/")
	}
	newName := "/dev/null"
	if strings.TrimSpace(fp.NewName) != "" {
		newName = "b/" + strings.TrimPrefix(fp.NewName, "b/")
	}
	var sb strings.Builder
	sb.WriteString("--- ")
	sb.WriteString(oldName)
	sb.WriteByte('\n')
	sb.WriteString("+++ ")
	sb.WriteString(newName)
	sb.WriteByte('\n')
	fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
	if h.Section != "" {
		sb.WriteByte(' ')
		sb.WriteString(h.Section)
	}
	sb.WriteByte('\n')
	for _, ln := range h.Lines {
		sb.WriteString(ln)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func isRouteUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 404") || strings.Contains(msg, "HTTP 405")
}

func (a *app) revertDiffHunkAction(sid, file string, pd *parsedFileDiff, hunkIdx int) {
	if pd == nil {
		return
	}
	patchText := formatSingleHunkPatch(pd.patch, hunkIdx)
	if strings.TrimSpace(patchText) == "" {
		return
	}
	s := a.findWorkspace(sid)
	if isSSHWorkspace(s) {
		a.revertSSHHunk(s, file, patchText, hunkIdx)
		return
	}
	dir := liveWorkspaceDir(s)

	if a.skipDial || a.cli == nil {
		if dir != "" {
			if err := engine.RevertDiffHunk(dir, patchText); err != nil {
				a.notifyErr(tr("还原改动块失败"), err)
				return
			}
			a.invalidateDiff(sid)
			a.notify(trf("已还原 %s 中的改动块 #%d", shortPath(file), hunkIdx+1))
		}
		return
	}

	go func() {
		updated, err := a.cli.RevertDiffHunk(sid, patchText)
		if isRouteUnavailableErr(err) && dir != "" {
			// 兼容未重启的旧版常驻 daemon：本地直接对工作区执行 git apply -R。
			if lErr := engine.RevertDiffHunk(dir, patchText); lErr == nil {
				a.update(func() {
					a.invalidateDiff(sid)
					a.loadDiff(sid)
					a.notify(trf("已还原 %s 改动块 #%d", shortPath(file), hunkIdx+1))
				})
				return
			} else {
				err = lErr
			}
		}
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("还原改动块失败"), err)
				return
			}
			if updated.ID != "" {
				a.upsertWorkspace(updated)
			}
			a.invalidateDiff(sid)
			a.loadDiff(sid)
			a.notify(trf("已还原 %s 改动块 #%d", shortPath(file), hunkIdx+1))
		})
	}()
}

func (a *app) commitWorkspaceAction(s *client.Workspace) {
	if s == nil {
		return
	}
	msg := strings.TrimSpace(a.diffCommitMsg)
	if msg == "" {
		a.notify(tr("请先输入提交说明 (Commit Message)"))
		return
	}
	if isSSHWorkspace(s) {
		a.commitSSH(s, msg)
		return
	}
	sid := s.ID
	dir := liveWorkspaceDir(s)

	if a.skipDial || a.cli == nil {
		if dir != "" {
			hash, err := engine.CommitWorkspaceChanges(dir, msg)
			if err != nil {
				a.notifyErr(tr("提交失败"), err)
				return
			}
			a.diffCommitMsg = ""
			a.invalidateDiff(sid)
			a.notify(trf("已提交 %s (%s)", hash, msg))
		}
		return
	}

	go func() {
		hash, updated, err := a.cli.CommitWorkspace(sid, msg)
		if isRouteUnavailableErr(err) && dir != "" {
			var lHash string
			lHash, err = engine.CommitWorkspaceChanges(dir, msg)
			if err == nil {
				hash = lHash
			}
		}
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("提交改动失败"), err)
				return
			}
			if updated.ID != "" {
				a.upsertWorkspace(updated)
			}
			a.diffCommitMsg = ""
			a.invalidateDiff(sid)
			a.loadDiff(sid)
			a.notify(trf("已提交 %s · %s", hash, msg))
		})
	}()
}

func (a *app) openPRModal(s *client.Workspace) {
	if s == nil {
		return
	}
	a.prDialogGeneration++
	a.prSubmitting = false
	a.prModalWID = s.ID
	a.prTitle = strings.TrimSpace(s.Name)
	if a.prTitle == "" || strings.HasSuffix(a.prTitle, "workspace") {
		a.prTitle = strings.TrimSpace(s.Branch)
	}
	a.prBase = workspaceBaseBranch(s)
	if d := a.diffMap[s.ID]; isSSHWorkspace(s) && d != nil {
		a.prTitle, a.prBase = d.Branch, strings.TrimPrefix(d.BaseBranch, "origin/")
	}
	if d := a.diffMap[s.ID]; d != nil && len(d.Files) > 0 && strings.TrimSpace(a.prBody) == "" {
		a.prBody = trf("变更概览：%d 个文件 (+%d −%d)", len(d.Files), d.Add, d.Del)
	}
	a.prErr = ""
	a.prModalOpen = true
}

func (a *app) createPullRequestAction() {
	if a.prSubmitting {
		return
	}
	s := a.findWorkspace(a.prModalWID)
	if s == nil {
		a.prErr = tr("找不到目标工作区")
		return
	}
	title := strings.TrimSpace(a.prTitle)
	if title == "" {
		a.prErr = tr("请输入 Pull Request 标题")
		return
	}
	body := strings.TrimSpace(a.prBody)
	base := strings.TrimSpace(a.prBase)
	sid := s.ID
	dir := liveWorkspaceDir(s)
	a.prErr = ""
	a.prSubmitting = true
	cli, dialog := a.cli, a.prDialogGeneration
	ssh, sshHost, remoteDir, branch := isSSHWorkspace(s), s.SSHHost, s.RemoteDir, a.diffBranch(s)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		var pr *client.PRStatus
		var err error
		if ssh {
			pr, err = a.createSSHPullRequest(sshHost, remoteDir, branch, title, body, base)
		} else {
			pr, err = cli.CreatePullRequest(sid, title, body, base)
		}
		if isRouteUnavailableErr(err) && dir != "" {
			var lpr *engine.PRStatus
			lpr, err = engine.CreatePullRequest(ctx, dir, title, body, base)
			if err == nil && lpr != nil {
				pr = &client.PRStatus{
					Number: lpr.Number, URL: lpr.URL, State: lpr.State,
					IsDraft: lpr.IsDraft, Title: lpr.Title, ReviewDecision: lpr.ReviewDecision,
				}
			}
		}
		a.update(func() {
			if a.cli != cli {
				return
			}
			if a.prModalOpen && a.prDialogGeneration == dialog {
				a.prSubmitting = false
				if err != nil {
					a.prErr = trErr(err)
				} else {
					a.prModalOpen = false
				}
			}
			if err != nil {
				return
			}
			if a.prMap == nil {
				a.prMap = map[string]*client.PRStatus{}
			}
			if ssh {
				if a.sshPRBranch == nil {
					a.sshPRBranch = map[string]string{}
				}
				a.sshPRBranch[sid] = branch
			}
			if pr != nil {
				a.prMap[sid] = pr
				a.notify(trf("已创建 PR #%d", pr.Number))
			} else {
				a.notify(tr("已创建 Pull Request"))
			}
		})
	}()
}

func (a *app) refreshPRStatusAsync(s *client.Workspace) {
	if s == nil || a.skipDial || a.cli == nil || !a.connOK {
		return
	}
	br := strings.TrimSpace(s.Branch)
	if br == "" || br == "main" || br == "master" || br == "HEAD" {
		return
	}
	if a.prCheckedAt == nil {
		a.prCheckedAt = map[string]time.Time{}
	}
	if a.prChecking == nil {
		a.prChecking = map[string]bool{}
	}
	key := s.ID + "|" + br
	if a.prChecking[key] {
		return
	}
	if last, ok := a.prCheckedAt[key]; ok && time.Since(last) < 45*time.Second {
		return
	}
	a.prChecking[key] = true
	a.prCheckedAt[key] = time.Now()
	sid := s.ID
	dir := liveWorkspaceDir(s)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		pr, err := a.cli.WorkspacePRStatus(sid)
		if isRouteUnavailableErr(err) && dir != "" {
			if lpr, lErr := engine.QueryPRStatus(ctx, dir, br); lErr == nil && lpr != nil {
				pr = &client.PRStatus{
					Number: lpr.Number, URL: lpr.URL, State: lpr.State,
					IsDraft: lpr.IsDraft, Title: lpr.Title, ReviewDecision: lpr.ReviewDecision,
				}
			}
		}
		a.update(func() {
			delete(a.prChecking, key)
			if a.prMap == nil {
				a.prMap = map[string]*client.PRStatus{}
			}
			if pr != nil {
				a.prMap[sid] = pr
			} else {
				delete(a.prMap, sid)
			}
		})
	}()
}

func (a *app) prCreateModal(_ *ui.Theme) {
	open := binding(a, &a.prModalOpen)
	title := binding(a, &a.prTitle)
	base := binding(a, &a.prBase)
	body := binding(a, &a.prBody)
	errText := binding(a, &a.prErr)
	busy := binding(a, &a.prSubmitting)
	close := func() { a.prModalOpen = false }
	a.trackOverlay(&a.prModalOpen, func() { a.prSubmitting = false })
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 500 })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("创建 Pull Request (gh)")).Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.Grow(1))
			a.formCloseButton("pr-close", "关闭", "关闭弹窗 (Esc)", close)
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(10)).Children(func() {
			reactiveField(a.localeText("PR 标题"), func(caption ui.Element) {
				ui.TextInput(title).Placeholder(a.localeText("简明描述本次改动…")).Key("pr-title").AutoFocus().LabelledBy(caption).Style(style.Width(style.Fill))
			})
			reactiveField(a.localeText("目标基线分支"), func(caption ui.Element) {
				ui.TextInput(base).Placeholder("main").Key("pr-base").LabelledBy(caption).Style(style.Width(style.Fill))
			})
			reactiveField(a.localeText("描述（可选）"), func(caption ui.Element) {
				ui.TextArea(body).Placeholder(a.localeText("说明改动动机与验证方式…")).Key("pr-body").LabelledBy(caption).
					Style(style.FontSize(12), style.LineHeight(1.45), style.Height(84), style.Width(style.Fill))
			})
			ui.Show(func() bool { return errText.Get() != "" }, func() {
				ui.Text(errText).Style(style.FontSize(12), style.TextColor(style.Palette.Danger))
			})
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Align(style.Center),
			style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) }), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Text(a.localeText("将自动 git push -u origin HEAD 后提 PR")).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted), style.Grow(1))
			ui.Button(a.localeText("取消")).Key("pr-cancel").OnClick(onUI(a, close))
			ui.PrimaryButton(func() string {
				a.observe()
				if busy.Get() {
					return tr("正在推送与创建…")
				}
				return tr("创建 Pull Request")
			}).Key("pr-submit").Disabled(func() bool { return busy.Get() || strings.TrimSpace(title.Get()) == "" }).OnClick(onUI(a, a.createPullRequestAction))
		})
	})
}

var _ = mygo.Shell
