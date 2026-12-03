package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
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
	a.prModalWID = s.ID
	a.prTitle = strings.TrimSpace(s.Name)
	if a.prTitle == "" || strings.HasSuffix(a.prTitle, "workspace") {
		a.prTitle = strings.TrimSpace(s.Branch)
	}
	a.prBase = workspaceBaseBranch(s)
	if d := a.diffMap[s.ID]; d != nil && len(d.Files) > 0 && strings.TrimSpace(a.prBody) == "" {
		a.prBody = trf("变更概览：%d 个文件 (+%d −%d)", len(d.Files), d.Add, d.Del)
	}
	a.prErr = ""
	a.prModalOpen = true
}

func (a *app) createPullRequestAction() {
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

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		pr, err := a.cli.CreatePullRequest(sid, title, body, base)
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
			a.prSubmitting = false
			if err != nil {
				a.prErr = err.Error()
				return
			}
			a.prModalOpen = false
			if a.prMap == nil {
				a.prMap = map[string]*client.PRStatus{}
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

func (a *app) prCreateModal(c *ui.Context, t *ui.Theme) {
	pal := a.dialogPalette()
	winW, winH := c.Size()
	maxW := max(float32(320), winW-40)
	maxH := max(float32(280), winH-40)
	shadowAlpha := float32(0.45)
	if !pal.Dark {
		shadowAlpha = 0.20
	}
	ui.Modal(c, &a.prModalOpen, func() {
		ui.Row(c).FillWidth().Padding(14, 18, 12, 18).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, tr("创建 Pull Request (gh)")).FontSize(15).FontWeight(uiWeightSemibold).Grow(1)
			iconButton(c, "pr-close", iconClose, 12, 24, 24, tr("关闭"), tr("关闭弹窗 (Esc)"),
				t.TextMuted, ui.Transparent, false, func() { a.prModalOpen = false })
		})

		ui.Column(c).FillWidth().Padding(14, 18, 14, 18).Gap(10).Children(func() {
			ui.Field(c, tr("PR 标题"), func() {
				ui.TextInput(c.Key("pr-title"), &a.prTitle).Placeholder(tr("简明描述本次改动…")).AutoFocus().FillWidth()
			})
			ui.Field(c, tr("目标基线分支"), func() {
				ui.TextInput(c.Key("pr-base"), &a.prBase).Placeholder("main").FillWidth()
			})
			ui.Field(c, tr("描述（可选）"), func() {
				ui.TextArea(c.Key("pr-body"), &a.prBody).Placeholder(tr("说明改动动机与验证方式…")).
					FontSize(12).LineHeight(1.45).Height(84).FillWidth()
			})
			if a.prErr != "" {
				ui.Text(c, a.prErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
			}
		})

		ui.Row(c).FillWidth().Padding(10, 18, 12, 18).Gap(8).AlignItems(ui.Center).
			Background(ui.Hex(pal.SidebarBg)).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, tr("将自动 git push -u origin HEAD 后提 PR")).FontSize(11).TextColor(t.TextMuted).Grow(1)
			ui.Button(c.Key("pr-cancel"), tr("取消")).OnClick(func() { a.prModalOpen = false })
			lbl := tr("创建 Pull Request")
			if a.prSubmitting {
				lbl = tr("正在推送与创建…")
			}
			ui.PrimaryButton(c.Key("pr-submit"), lbl).
				Disabled(a.prSubmitting || strings.TrimSpace(a.prTitle) == "").
				OnClick(a.createPullRequestAction)
		})
	}).Padding(0).Gap(0).Width(min(500, maxW)).MaxWidth(maxW).MaxHeight(maxH).
		Background(ui.Hex(pal.Surface)).Border(1, ui.Hex(pal.BorderStrong)).
		Radius(radiusLg).Clip().NoShadow().Shadow(0, 18, 42, 0, ui.RGBA(0, 0, 0, shadowAlpha))
}

var _ = mygo.Shell
