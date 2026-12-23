package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/engine"
)

// baseBranchCheck 是新建 Worktree 弹窗里「基准分支新不新」这一行的状态。
type baseBranchCheck struct {
	root      string // 查的是哪个仓库
	fetching  bool
	fetchedAt time.Time
	remote    string // 获取的是哪个远端，仓库没有远端则为空
	err       string
	branch    string // status 说的是哪条分支
	status    engine.UpstreamStatus
}

// 刚获取过就不再获取，免得反复打开弹窗时一直连远端。
const baseFetchInterval = 30 * time.Second

// checkBaseBranch 在后台获取远端的最新提交，再比较选中的基准分支和它的远端分支。
func (a *app) checkBaseBranch() {
	fetch := a.fetchForBase
	if fetch == nil {
		if a.skipDial {
			return
		}
		fetch = engine.FetchForBase
	}
	if !a.createOpen || a.fKind != 0 || !a.fDirIsGit || a.fDirRepoRoot == "" {
		return
	}
	root, dir, branch := a.fDirRepoRoot, a.fDirChecked, a.selectedBaseBranch()
	if a.baseCheck.root != root {
		a.baseCheck = baseBranchCheck{root: root}
	}
	if a.baseCheck.branch != branch {
		a.baseCheck.branch, a.baseCheck.status = branch, engine.UpstreamStatus{}
	}
	go a.compareBaseBranch(root, branch)
	if a.baseCheck.fetching || time.Since(a.baseCheck.fetchedAt) < baseFetchInterval {
		return
	}
	a.baseCheck.fetching = true
	go func() {
		remote, err := fetch(context.Background(), root, branch)
		branches, _, _ := engine.ListBaseBranches(dir)
		a.update(func() {
			if a.baseCheck.root != root {
				return
			}
			a.baseCheck.fetching, a.baseCheck.fetchedAt, a.baseCheck.remote, a.baseCheck.err = false, time.Now(), remote, ""
			if err != nil {
				a.baseCheck.err = err.Error()
			}
			if a.fDirRepoRoot == root && len(branches) > 0 {
				a.fDirBranches = branches
			}
			go a.compareBaseBranch(root, a.baseCheck.branch)
		})
	}()
}

func (a *app) compareBaseBranch(root, branch string) {
	st := engine.CompareUpstream(root, branch)
	a.update(func() {
		if a.baseCheck.root == root && a.baseCheck.branch == branch {
			a.baseCheck.status = st
		}
	})
}

func (a *app) selectedBaseBranch() string {
	if b := strings.TrimSpace(a.fBaseBranch); b != "" {
		return b
	}
	return a.fDirBaseBranch
}

// baseBranchNote 说明选中的基准分支和远端差多少。没什么可说时返回空。
func (a *app) baseBranchNote() string {
	c := a.baseCheck
	if c.root == "" || c.root != a.fDirRepoRoot || c.branch != a.selectedBaseBranch() {
		return ""
	}
	var parts []string
	st := c.status
	switch {
	case st.Upstream != "" && st.Ahead > 0 && st.Behind > 0:
		parts = append(parts, trf("%s 比 %s 领先 %d 个、落后 %d 个提交", c.branch, st.Upstream, st.Ahead, st.Behind))
	case st.Upstream != "" && st.Behind > 0:
		parts = append(parts, trf("%s 比 %s 落后 %d 个提交", c.branch, st.Upstream, st.Behind))
	case st.Upstream != "" && st.Ahead > 0:
		parts = append(parts, trf("%s 比 %s 领先 %d 个提交", c.branch, st.Upstream, st.Ahead))
	case st.Upstream != "" && !c.fetching:
		parts = append(parts, trf("%s 和 %s 一致", c.branch, st.Upstream))
	case c.remote != "" && c.err == "" && !c.fetching && strings.HasPrefix(c.branch, c.remote+"/"):
		parts = append(parts, trf("%s 是刚获取的最新提交", c.branch))
	}
	if c.fetching {
		parts = append(parts, tr("正在获取远端的最新提交…"))
	} else if c.err != "" {
		parts = append(parts, trf("没连上 %s，用的是上次获取的结果", c.remote))
	}
	return strings.Join(parts, " · ")
}

// baseBranchRow 显示基准分支落后多少，落后时给一个「从远端分支开始」。
func (a *app) baseBranchRow() {
	note := func() string { a.observe(); return a.baseBranchNote() }
	behind := func() bool {
		a.observe()
		return a.baseBranchNote() != "" && a.baseCheck.status.Behind > 0
	}
	ui.Show(func() bool { return note() != "" }, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.MinHeight(24)).Children(func() {
			ui.Text(note).Key("ns-base-note").Tooltip(func() string { a.observe(); return a.baseCheck.err }).
				Style(s.FontSize(11), s.SingleLine(true), s.Shrink(1), s.TextColor(func() s.Color {
					if behind() || a.baseCheck.err != "" {
						return s.Hex(a.dialogPalette().Warn)
					}
					return s.Palette.TextMuted
				}))
			ui.Show(behind, func() {
				ui.Button(func() string { a.observe(); return trf("从 %s 开始", a.baseCheck.status.Upstream) }).Key("ns-base-upstream").
					Style(s.Height(24), s.Padding(0, 8), s.Radius(radiusSm), s.FontSize(11), s.NoShrink(true)).
					OnClick(onUI(a, func() {
						if up := a.baseCheck.status.Upstream; up != "" {
							a.fBaseBranch = up
						}
					}))
			})
		})
	})
}

// watchBaseBranch 在弹窗打开、换目录、换模式或换基准分支时重新比较。
func (a *app) watchBaseBranch() {
	type key struct {
		open, git  bool
		kind       int
		root, base string
	}
	ui.Watch(func() key {
		a.observe()
		return key{a.createOpen, a.fDirIsGit, a.fKind, a.fDirRepoRoot, a.selectedBaseBranch()}
	}, func(_, _ key) { onUI(a, a.checkBaseBranch)() })
}

// aheadBehindLabel 是「领先 3 · 落后 12」，一样时为空。
func aheadBehindLabel(ahead, behind int) string {
	var parts []string
	if ahead > 0 {
		parts = append(parts, trf("领先 %d", ahead))
	}
	if behind > 0 {
		parts = append(parts, trf("落后 %d", behind))
	}
	return strings.Join(parts, " · ")
}

// aheadBehindShort 是侧栏里用的短写法「↑3 ↓12」。
func aheadBehindShort(ahead, behind int) string {
	var parts []string
	if ahead > 0 {
		parts = append(parts, fmt.Sprintf("↑%d", ahead))
	}
	if behind > 0 {
		parts = append(parts, fmt.Sprintf("↓%d", behind))
	}
	return strings.Join(parts, " ")
}
