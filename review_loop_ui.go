package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
)

// ── 让另一个 Agent 审：开始审查的弹窗、Diff 顶部的状态条、对应行上的意见 ──

// reviewAgentNames 是能写、也能审的 Agent，daemon 只认这两个。
var reviewAgentNames = []string{"claude", "codex"}

// maxReviewRounds 是弹窗里最多能选几轮，和 daemon 的上限一致。
const maxReviewRounds = 5

// reviewDialog 是「让 Agent 审」弹窗。
type reviewDialog struct {
	open    bool
	wid     string
	author  string
	agents  []string // 可选的审查方
	agent   int      // 选中 agents 里的第几个
	rounds  int      // 选中第几项，0 是 1 轮
	focus   string
	confirm bool
	busy    bool
	err     string
}

// reviewPrefs 是上次开始审查时的选择，跟布局一起存。
type reviewPrefs struct {
	Reviewer map[string]string `json:"reviewer,omitempty"` // 作者 → 审查方
	Rounds   int               `json:"rounds,omitempty"`
	Confirm  bool              `json:"confirm,omitempty"`
	Hidden   map[string]string `json:"hidden,omitempty"` // 工作区 → 收起了结果的那次审查
}

// reviewNote 是界面上的一条意见。等确认时可以改，改完一起发给作者。
type reviewNote struct {
	client.ReviewFinding
	key     string
	editing bool
	draft   string
}

// reviewNotes 是一轮意见和在它上面做的改动。
type reviewNotes struct {
	loop    string
	round   int
	source  []client.ReviewFinding
	notes   []*reviewNote
	touched bool
}

func reviewAgentLabel(name string) string { return agentChipLabel(client.Agent{Name: name}) }

func (a *app) reviewLoop(sid string) *client.ReviewLoop {
	if ws := a.findWorkspace(sid); ws != nil {
		return ws.ReviewLoop
	}
	return nil
}

// shownReview 是状态条上该显示的审查：进行中的一直显示，结束的显示到用户收起为止。
func (a *app) shownReview(sid string) *client.ReviewLoop {
	l := a.reviewLoop(sid)
	if l == nil || !l.Active() && a.reviewPrefs.Hidden[sid] == l.ID {
		return nil
	}
	return l
}

// reviewBlocker 说明为什么现在不能开始审查，可以开始则为空。说法和 daemon 一致，daemon 会再查一遍。
func (a *app) reviewBlocker(sid string) string {
	ws := a.findWorkspace(sid)
	if ws == nil {
		return tr("没有选中工作区")
	}
	if isSSHWorkspace(ws) {
		return tr("SSH 工作区还不能让 Agent 审")
	}
	if ws.ReviewLoop.Active() {
		return trDaemon("已经有一个审查在进行")
	}
	if ws.ReviewState == "merged" {
		return trDaemon("工作区已合并，没有改动可审")
	}
	main := terminalByID(ws, "agent")
	if main == nil || !main.Alive || !slices.Contains(reviewAgentNames, main.DetectedAgent) {
		return trDaemon("主终端里跑的不是 Claude Code 或 Codex")
	}
	switch main.AgentState {
	case "blocked":
		return trDaemon("作者在等你确认，处理完再开始")
	case "working":
		// Agent 里总有别的进程，手动启动的 Agent 自己就是正在执行的命令，这两种依据说明不了它在干活。
		if src := main.StateReason.Source; src != "process" && src != "osc133" {
			return trDaemon("作者正在干活，停下来再开始")
		}
	}
	// Diff 可能是改代码之前取的，还要工作区上现在的改动数也是 0。
	if d := a.diffMap[sid]; d != nil && d.Err == "" && len(d.Files) == 0 && ws.DiffFiles == 0 {
		return trDaemon("没有改动可审")
	}
	return ""
}

// checkReviewSupport 问一次 daemon 认不认识审查接口，旧 daemon 不认识，就不显示按钮。
func (a *app) checkReviewSupport(sid string) {
	if a.skipDial || a.cli == nil || isSSHWorkspace(a.findWorkspace(sid)) {
		return
	}
	cli := a.cli
	go func() {
		_, err := cli.ReviewLoop(sid)
		a.update(func() { a.reviewUnsupported = oldDaemonError(err) })
	}()
}

// ── 弹窗 ──

// openReviewDialog 打开「让 Agent 审」弹窗，不能开始时说明原因。
func (a *app) openReviewDialog(sid string) {
	if why := a.reviewBlocker(sid); why != "" {
		a.notify(why)
		return
	}
	author := terminalByID(a.findWorkspace(sid), "agent").DetectedAgent
	var agents []string
	for _, ag := range a.visibleSelectableAgents() {
		if name := strings.ToLower(ag.Name); ag.Available && slices.Contains(reviewAgentNames, name) {
			agents = append(agents, name)
		}
	}
	if !slices.Contains(agents, author) { // 它正在主终端里跑，肯定能用
		agents = append(agents, author)
	}
	slices.Sort(agents)
	// 用上次选的；没选过就选和作者不同的那个。
	pick := slices.Index(agents, a.reviewPrefs.Reviewer[author])
	if pick < 0 {
		pick = max(0, slices.IndexFunc(agents, func(name string) bool { return name != author }))
	}
	rounds := a.reviewPrefs.Rounds
	if rounds < 1 || rounds > maxReviewRounds {
		rounds = 3
	}
	a.reviewDialog = reviewDialog{open: true, wid: sid, author: author, agents: agents, agent: pick, rounds: rounds - 1, confirm: a.reviewPrefs.Confirm}
}

func (a *app) submitReviewDialog() {
	d := &a.reviewDialog
	if !d.open || d.busy || d.agent < 0 || d.agent >= len(d.agents) || a.cli == nil {
		return
	}
	d.busy, d.err = true, ""
	cli, wid, author := a.cli, d.wid, d.author
	req := client.ReviewLoopRequest{Reviewer: d.agents[d.agent], MaxRounds: d.rounds + 1, Focus: strings.TrimSpace(d.focus), Confirm: d.confirm}
	go func() {
		_, err := cli.StartReviewLoop(wid, req)
		ws, gErr := cli.GetWorkspace(wid)
		a.update(func() {
			current := a.reviewDialog.open && a.reviewDialog.wid == wid
			if err != nil {
				if oldDaemonError(err) {
					err = errors.New(tr("后台服务还是旧版本，重启 Hivetty 后再试"))
				}
				if current {
					a.reviewDialog.busy, a.reviewDialog.err = false, trErr(err)
				} else {
					a.notifyErr(tr("开始审查失败"), err)
				}
				return
			}
			if current {
				a.reviewDialog.open, a.reviewDialog.busy = false, false
			}
			if a.reviewPrefs.Reviewer == nil {
				a.reviewPrefs.Reviewer = map[string]string{}
			}
			a.reviewPrefs.Reviewer[author] = req.Reviewer
			a.reviewPrefs.Rounds, a.reviewPrefs.Confirm = req.MaxRounds, req.Confirm
			a.saveLayoutIfChanged()
			if gErr == nil {
				a.upsertWorkspace(ws)
			}
		})
	}()
}

func (a *app) reviewModal() {
	d := &a.reviewDialog
	open := binding(a, &d.open)
	closeModal := func() {
		if !a.reviewDialog.busy {
			a.reviewDialog.open = false
		}
	}
	// 开始途中关掉弹窗，审查照样会开始，所以 Esc 和点外面也不让关。
	a.trackOverlay(&d.open, func() {
		if a.reviewDialog.busy {
			a.reviewDialog.open = true
			open.Set(true)
		}
	})
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 480 })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("让 Agent 审")).Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.Grow(1))
			a.formCloseButton("review-close", "关闭", "关闭弹窗 (Esc)", closeModal)
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(12)).Children(func() {
			reactiveField(a.localeText("谁来审"), func(ui.Element) {
				var labels []func() string
				for _, name := range a.reviewDialog.agents {
					labels = append(labels, func() string { return reviewAgentLabel(name) })
				}
				reactiveSegmented(binding(a, &d.agent), true, labels...).Key("review-agent").Label(a.localeText("谁来审")).OnChange(onUI(a, func() {}))
			})
			reactiveField(a.localeText("最多几轮"), func(ui.Element) {
				var labels []func() string
				for n := range maxReviewRounds {
					labels = append(labels, func() string { return fmt.Sprint(n + 1) })
				}
				reactiveSegmented(binding(a, &d.rounds), true, labels...).Key("review-rounds").Label(a.localeText("最多几轮")).OnChange(onUI(a, func() {}))
			})
			reactiveField(a.localeText("重点看什么（可不填）"), func(caption ui.Element) {
				ui.TextInput(binding(a, &d.focus)).Placeholder(a.localeText("比如：并发时会不会丢数据")).OnChange(onUI(a, func() {})).OnSubmit(onUI(a, a.submitReviewDialog)).
					Key("review-focus").AutoFocus().LabelledBy(caption).Style(style.Width(style.Fill))
			})
			ui.Checkbox(binding(a, &d.confirm), tr("每轮意见先给我看，我点了再发给作者")).Key("review-confirm").Style(style.FontSize(12)).OnChange(onUI(a, func() {}))
			ui.Text(func() string {
				a.observe()
				return trf("审查方在右边分屏里打开，只能读代码，不能改，也跑不了测试。必须改的意见发给 %s，改完再审，直到没有必须改的。", reviewAgentLabel(a.reviewDialog.author))
			}).Style(style.FontSize(11), style.LineHeight(1.5), style.TextColor(style.Palette.TextMuted), style.Width(style.Fill))
			ui.Show(func() bool { a.observe(); return a.reviewDialog.err != "" }, func() {
				ui.Text(func() string { a.observe(); return a.reviewDialog.err }).Key("review-error").Style(style.FontSize(12), style.TextColor(style.Palette.Danger), style.Width(style.Fill))
			})
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Align(style.Center),
			style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) }), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Spacer()
			ui.Button(a.localeText("取消")).Key("review-cancel").Disabled(func() bool { a.observe(); return a.reviewDialog.busy }).OnClick(onUI(a, closeModal))
			ui.PrimaryButton(func() string {
				a.observe()
				if a.reviewDialog.busy {
					return tr("正在准备…")
				}
				return tr("开始审查")
			}).Key("review-submit").Disabled(func() bool { a.observe(); return a.reviewDialog.busy }).OnClick(onUI(a, a.submitReviewDialog))
		})
	})
}

// reviewStartButton 是 Diff 面板底部的「让 Agent 审」。
func (a *app) reviewStartButton(sid string) {
	ui.Show(func() bool {
		a.observe()
		ws := a.findWorkspace(sid)
		return ws != nil && !a.reviewUnsupported && !isSSHWorkspace(ws)
	}, func() {
		why := func() string { a.observe(); return a.reviewBlocker(sid) }
		ui.Button(a.localeText("让 Agent 审")).Key("review-start").Style(style.Height(26), style.Radius(radiusSm), style.FontSize(11), style.NoShrink(true)).
			Disabled(func() bool { return why() != "" }).
			Tooltip(func() string {
				if w := why(); w != "" {
					return w
				}
				return tr("让另一个 Agent 审这些改动，意见自动发回给作者")
			}).OnClick(onUI(a, func() { a.openReviewDialog(sid) }))
	})
}

// ── 状态条 ──

// reviewHeadline 是状态条上的一句话。
func reviewHeadline(l *client.ReviewLoop) string {
	if l == nil {
		return ""
	}
	switch l.Phase {
	case client.LoopReviewing:
		return trf("第 %d/%d 轮 · %s 正在审", l.Round, l.MaxRounds, reviewAgentLabel(l.Reviewer))
	case client.LoopFixing:
		return trf("第 %d/%d 轮 · %s 正在改", l.Round, l.MaxRounds, reviewAgentLabel(l.Author))
	case client.LoopPaused:
		return trf("审查已暂停：%s", trDaemon(l.Detail))
	}
	if l.Result == client.LoopStopped {
		if l.Detail == "已停止" {
			return tr("审查已停止")
		}
		return trf("审查已停止：%s", trDaemon(l.Detail))
	}
	return trDaemon(l.Detail)
}

// reviewBadge 是侧栏卡片上的一行，没有进行中的审查则为空。
func reviewBadge(l *client.ReviewLoop) string {
	if !l.Active() {
		return ""
	}
	badge := trf("审查 %d/%d", l.Round, l.MaxRounds)
	switch l.Phase {
	case client.LoopConfirm:
		badge += " · " + tr("意见等你看")
	case client.LoopPaused:
		badge += " · " + tr("已暂停")
	}
	return badge
}

// reviewWaitsForUser 报告审查停在这里等人。
func reviewWaitsForUser(l *client.ReviewLoop) bool {
	return l != nil && (l.Phase == client.LoopConfirm || l.Phase == client.LoopPaused || l.Result == client.LoopDisagreed || l.Result == client.LoopUnresolved)
}

func (a *app) reviewStrip(sid string) {
	loop := func() *client.ReviewLoop { a.observe(); return a.shownReview(sid) }
	phase := func() string {
		if l := loop(); l != nil {
			return l.Phase
		}
		return ""
	}
	busy := func() bool { a.observe(); return a.reviewBusy[sid] }
	color := func() style.Color {
		l, pal := loop(), a.palette()
		switch {
		case reviewWaitsForUser(l):
			return style.Hex(pal.Warn)
		case l != nil && l.Result == client.LoopPassed:
			return style.Hex(pal.Success)
		case l.Active():
			return style.Hex(pal.Accent)
		}
		return style.Hex(pal.Muted)
	}
	small := style.Of(style.Height(24), style.Radius(radiusSm), style.FontSize(11), style.NoShrink(true))
	ui.Show(func() bool { return loop() != nil }, func() {
		ui.Column().Key("review-strip").Style(style.Width(style.Fill), style.Padding(6, 10, 6, 12), style.Gap(4), style.NoShrink(true),
			style.Background(a.diffColor(func(p themePalette) string { return p.SidebarBg })), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.MinHeight(24)).Children(func() {
				ui.Text(func() string { return reviewHeadline(loop()) }).Style(style.FontSize(12), style.FontWeight(style.Weight(uiWeightSemibold)), style.TextColor(color), style.Grow(1), style.Shrink(1))
				ui.Show(func() bool { return phase() == client.LoopConfirm }, func() {
					ui.PrimaryButton(a.localeText("发给作者")).Key("review-send").Style(small).
						Disabled(func() bool { return busy() || a.reviewSendBlocker(sid) != "" }).
						Tooltip(func() string {
							a.observe()
							if why := a.reviewSendBlocker(sid); why != "" {
								return why
							}
							return tr("只发必须改的。你在 Diff 里写的批注会一起发")
						}).OnClick(onUI(a, func() { a.sendReviewNotes(sid) }))
				})
				ui.Show(func() bool { return phase() == client.LoopPaused }, func() {
					ui.PrimaryButton(a.localeText("继续")).Key("review-continue").Style(small).Disabled(busy).OnClick(onUI(a, func() {
						a.reviewAct(sid, tr("继续审查失败"), func(cli *client.Client) (*client.ReviewLoop, error) { return cli.ContinueReviewLoop(sid, nil) }, nil)
					}))
				})
				ui.Show(func() bool { return phase() != client.LoopDone }, func() {
					ui.Button(a.localeText("停止")).Key("review-stop").Style(small).Disabled(busy).
						Tooltip(a.localeText("不再往下走。正在干活的 Agent 不会被打断")).OnClick(onUI(a, func() {
						a.reviewAct(sid, tr("停止审查失败"), func(cli *client.Client) (*client.ReviewLoop, error) { return cli.StopReviewLoop(sid) }, nil)
					}))
				}, func() {
					a.diffIconButton("review-hide", iconClose, 10, 24, 24, "收起审查结果", "收起审查结果", onUI(a, func() { a.hideReview(sid) }))
				})
			})
			a.reviewNoteList(sid)
		})
	})
}

func (a *app) hideReview(sid string) {
	if l := a.reviewLoop(sid); l != nil {
		if a.reviewPrefs.Hidden == nil {
			a.reviewPrefs.Hidden = map[string]string{}
		}
		a.reviewPrefs.Hidden[sid] = l.ID
		a.saveLayoutIfChanged()
	}
}

// reviewAct 执行继续、发送、停止，做完后取一次工作区；done 在成功后运行。
func (a *app) reviewAct(sid, failed string, call func(*client.Client) (*client.ReviewLoop, error), done func()) {
	if a.cli == nil || a.reviewBusy[sid] {
		return
	}
	if a.reviewBusy == nil {
		a.reviewBusy = map[string]bool{}
	}
	a.reviewBusy[sid] = true
	cli := a.cli
	go func() {
		_, err := call(cli)
		ws, gErr := cli.GetWorkspace(sid)
		a.update(func() {
			delete(a.reviewBusy, sid)
			if gErr == nil {
				a.upsertWorkspace(ws)
			}
			if err != nil {
				a.notifyErr(failed, err)
			} else if done != nil {
				done()
			}
		})
	}()
}

// ── 意见 ──

// reviewRoundShown 是正在看的那一轮：默认最近一轮，可以往回翻。还没有结果时为 nil。
func (a *app) reviewRoundShown(sid string) *client.ReviewRound {
	l := a.shownReview(sid)
	if l == nil || len(l.Rounds) == 0 {
		return nil
	}
	if i := slices.IndexFunc(l.Rounds, func(r client.ReviewRound) bool { return r.N == a.reviewRound[l.ID] }); i >= 0 {
		return &l.Rounds[i]
	}
	return &l.Rounds[len(l.Rounds)-1]
}

// notesOf 返回一轮意见。正在等确认的那一轮可以改，改动留在这里，发出去或者换了一轮才丢掉。
func (a *app) notesOf(sid string, l *client.ReviewLoop, r *client.ReviewRound) *reviewNotes {
	if l == nil || r == nil {
		return &reviewNotes{}
	}
	key := fmt.Sprintf("%s\x00%d", sid, r.N)
	n := a.reviewNotes[key]
	if n != nil && n.loop == l.ID && slices.Equal(n.source, r.Findings) && (!n.touched || l.Phase == client.LoopConfirm && r.N == l.Round) {
		return n
	}
	n = &reviewNotes{loop: l.ID, round: r.N, source: r.Findings}
	for i, f := range r.Findings {
		n.notes = append(n.notes, &reviewNote{ReviewFinding: f, key: fmt.Sprintf("review-%s-%d-%d", l.ID, r.N, i)})
	}
	if a.reviewNotes == nil {
		a.reviewNotes = map[string]*reviewNotes{}
	}
	a.reviewNotes[key] = n
	return n
}

// latestNotes 是最近一轮的意见。
func (a *app) latestNotes(sid string) *reviewNotes {
	l := a.shownReview(sid)
	if l == nil || len(l.Rounds) == 0 {
		return &reviewNotes{}
	}
	return a.notesOf(sid, l, &l.Rounds[len(l.Rounds)-1])
}

func (a *app) shownNotes(sid string) *reviewNotes {
	return a.notesOf(sid, a.shownReview(sid), a.reviewRoundShown(sid))
}

// inlineNotes 是该显示在某个文件里的意见。作者改过、正在复审时，上一轮的行号已经对不上了，不显示。
func (a *app) inlineNotes(sid, file string) []*reviewNote {
	l, n := a.shownReview(sid), a.latestNotes(sid)
	if l == nil || n.round != l.Round {
		return nil
	}
	var out []*reviewNote
	for _, note := range n.notes {
		if note.File == file && note.Line > 0 {
			out = append(out, note)
		}
	}
	return out
}

func (a *app) findNote(sid, key string) *reviewNote {
	for _, note := range a.latestNotes(sid).notes {
		if note.key == key {
			return note
		}
	}
	return nil
}

func (a *app) deleteNote(sid, key string) {
	n := a.latestNotes(sid)
	n.touched = true
	n.notes = slices.DeleteFunc(slices.Clone(n.notes), func(note *reviewNote) bool { return note.key == key })
}

// notesEditable 报告正在看的这一轮能不能改。发送途中不能改，改了也发不出去。
func (a *app) notesEditable(sid string) bool {
	l := a.shownReview(sid)
	return l != nil && l.Phase == client.LoopConfirm && !a.reviewBusy[sid] && a.shownNotes(sid) == a.latestNotes(sid)
}

// reviewSendBlocker 说明为什么还不能发给作者。
func (a *app) reviewSendBlocker(sid string) string {
	must := len(a.savedComments(sid))
	for _, note := range a.latestNotes(sid).notes {
		if note.editing {
			return tr("有一条意见还没改完")
		}
		if note.Severity == client.SeverityMust {
			must++
		}
	}
	if must == 0 {
		return trDaemon("没有要发给作者的意见")
	}
	return ""
}

// sendReviewNotes 把看过的意见发给作者，用户自己写的批注算必须改的，一起发。
func (a *app) sendReviewNotes(sid string) {
	if a.reviewSendBlocker(sid) != "" {
		return
	}
	var findings []client.ReviewFinding
	for _, note := range a.latestNotes(sid).notes {
		findings = append(findings, note.ReviewFinding)
	}
	comments := a.savedComments(sid)
	for _, cm := range comments {
		findings = append(findings, commentFinding(cm))
	}
	a.reviewAct(sid, tr("发给作者失败"), func(cli *client.Client) (*client.ReviewLoop, error) {
		return cli.ContinueReviewLoop(sid, findings)
	}, func() {
		for _, cm := range comments {
			a.deleteComment(sid, cm.ID)
		}
	})
}

// commentFinding 把用户的批注变成一条必须改的意见。意见的行号说的是改动后的文件，删掉的行只能写在正文里。
func commentFinding(cm *diffComment) client.ReviewFinding {
	f := client.ReviewFinding{Severity: client.SeverityMust, File: cm.File, Line: cm.FileLine, Body: strings.TrimSpace(cm.Body)}
	if cm.Side == editor.DiffOld {
		f.Line = 0
		f.Body += "\n" + trf("（说的是改动前的第 %d 行：%s）", cm.FileLine, cm.Snippet)
	}
	return f
}

// forgetReview 清掉一个工作区的审查界面状态。
func (a *app) forgetReview(sid string) {
	delete(a.reviewPrefs.Hidden, sid)
	delete(a.reviewDiffSeen, sid)
	maps.DeleteFunc(a.reviewNotes, func(key string, _ *reviewNotes) bool { return strings.HasPrefix(key, sid+"\x00") })
}

// bufLine 找改动后文件的某一行在 Diff 里是第几行，不在这次改动里则为 -1。
func (pd *parsedFileDiff) bufLine(fileLine int) int { return slices.Index(pd.newLines, fileLine) }

// jumpToNote 切到意见说的文件，滚到那一行。
func (a *app) jumpToNote(sid string, note *reviewNote) {
	f, ok := a.noteFile(sid, note)
	if !ok {
		return
	}
	a.diffFileFilter = ""
	a.diffFile[sid] = f.Path
	if pd := a.diffFor(sid, f); pd != nil {
		if line := pd.bufLine(note.Line); line >= 0 {
			a.diffJumps++
			a.diffJump = diffJump{sid: sid, path: f.Path, line: line, seq: a.diffJumps}
		}
	}
}

// diffJump 是 Diff 编辑器接下来要滚到的地方，编辑器滚过去后清掉。
// 清掉时不刷新界面，监听的一方还记着上一次的值，所以每次跳转带一个新序号。
type diffJump struct {
	sid, path string
	line, seq int
}

func (a *app) noteFile(sid string, note *reviewNote) (client.DiffFile, bool) {
	if d := a.diffMap[sid]; d != nil && note.File != "" {
		if i := slices.IndexFunc(d.Files, func(f client.DiffFile) bool { return f.Path == note.File }); i >= 0 {
			return d.Files[i], true
		}
	}
	return client.DiffFile{}, false
}

// severityChip 标明一条意见是必须改还是建议。给了 toggle 就是按钮，点一下换成另一种；where 说的是哪一条，念给读屏听。
func (a *app) severityChip(severity func() string, where func() string, toggle func()) {
	must := func() bool { return severity() == client.SeverityMust }
	color := func() style.Color {
		a.observe()
		if must() {
			return style.Hex(a.palette().Warn)
		}
		return style.Hex(a.palette().Muted)
	}
	label := func() string {
		a.observe()
		if must() {
			return tr("必须改")
		}
		return tr("建议")
	}
	look := style.Of(style.Padding(1, 5, 1, 5), style.Radius(radiusXs), style.NoShrink(true), style.Background(func() style.Color { return color().Alpha(0.15) }))
	text := func() {
		ui.Text(label).Style(style.FontSize(10), style.FontWeight(style.Weight(uiWeightMedium)), style.TextColor(color))
	}
	if toggle == nil {
		ui.Row().Style(look).Children(text)
		return
	}
	ui.ButtonBase().Label(func() string { return label() + " " + where() }).Style(look, style.Cursor(style.CursorPointer)).OnClick(toggle).Tooltip(func() string {
		if must() {
			return a.localeText("改成建议，不发给作者")()
		}
		return a.localeText("改成必须改，发给作者")()
	}).Children(text)
}

// reviewNoteList 列出一轮的全部意见。不在这次改动里的只有这里看得到，前几轮也在这里翻。
func (a *app) reviewNoteList(sid string) {
	rounds := func() []int {
		a.observe()
		var out []int
		if l := a.shownReview(sid); l != nil {
			for _, r := range l.Rounds {
				out = append(out, r.N)
			}
		}
		return out
	}
	shown := func() int {
		a.observe()
		if r := a.reviewRoundShown(sid); r != nil {
			return r.N
		}
		return 0
	}
	notes := func() []*reviewNote { a.observe(); return a.shownNotes(sid).notes }
	ui.Show(func() bool { return len(rounds()) > 1 }, func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Wrap(true)).Children(func() {
			ui.For(rounds, func(n int) int { return n }, func(n int) {
				on := func() bool { return shown() == n }
				ui.ButtonBase().Key(fmt.Sprintf("review-round-%d", n)).Label(func() string { a.observe(); return trf("第 %d 轮", n) }).
					Style(style.Height(20), style.Padding(0, 7, 0, 7), style.Radius(radiusXs), style.Align(style.Center),
						style.Background(func() style.Color {
							if on() {
								return style.Hex(a.palette().SurfaceSel)
							}
							return style.Transparent
						}), style.Hover(style.Background(style.Palette.SurfaceHover))).
					OnClick(onUI(a, func() {
						if l := a.shownReview(sid); l != nil {
							if a.reviewRound == nil {
								a.reviewRound = map[string]int{}
							}
							a.reviewRound[l.ID] = n
							if n == l.Rounds[len(l.Rounds)-1].N {
								delete(a.reviewRound, l.ID) // 看着最近一轮时，有新的就跟过去
							}
						}
					})).Children(func() {
					ui.Text(func() string { a.observe(); return trf("第 %d 轮", n) }).Style(style.FontSize(11), style.TextColor(func() style.Color {
						if on() {
							return style.Hex(a.palette().Text)
						}
						return style.Hex(a.palette().Muted)
					}))
				})
			})
		})
	})
	ui.Show(func() bool { return shown() > 0 && len(notes()) == 0 }, func() {
		ui.Text(a.localeText("这一轮没有意见")).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted))
	})
	ui.Show(func() bool { return len(notes()) > 0 }, func() {
		ui.ScrollView().Key("review-notes").Style(style.Width(style.Fill), style.MaxHeight(200)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 10, 0, 0), style.Gap(2)).Children(func() { // 右边留给滚动条
				ui.For(notes, func(n *reviewNote) string { return n.key }, func(n *reviewNote) { a.reviewNoteRow(sid, n) })
			})
		})
	})
}

func (a *app) reviewNoteRow(sid string, n *reviewNote) {
	editable := func() bool { a.observe(); return a.notesEditable(sid) }
	where := func() string {
		if n.File == "" {
			return a.localeText("整体")()
		}
		if n.Line > 0 {
			return fmt.Sprintf("%s:%d", n.File, n.Line)
		}
		return n.File
	}
	inDiff := func() bool { a.observe(); _, ok := a.noteFile(sid, n); return ok }
	severity := func() string { a.observe(); return n.Severity }
	small := style.Of(style.Height(20), style.Radius(radiusXs), style.FontSize(10), style.NoShrink(true))
	ui.Column().Style(style.Width(style.Fill), style.Padding(4, 0, 4, 0), style.Gap(3)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.MinHeight(20)).Children(func() {
			ui.DynamicOn(editable, func(on bool) {
				var toggle func()
				if on {
					toggle = onUI(a, func() {
						if n.Severity == client.SeverityMust {
							n.Severity = client.SeveritySuggest
						} else {
							n.Severity = client.SeverityMust
						}
						a.latestNotes(sid).touched = true
					})
				}
				a.severityChip(severity, where, toggle)
			})
			ui.ButtonBase().Label(where).Style(style.Direction(style.Horizontal), style.Justify(style.Start), style.Radius(radiusXs), style.Shrink(1), style.Grow(1)).
				Disabled(func() bool { return !inDiff() }).
				Tooltip(func() string {
					if inDiff() {
						return a.localeText("在 Diff 里看")()
					}
					return a.localeText("不在这次改动里")()
				}).OnClick(onUI(a, func() { a.jumpToNote(sid, n) })).Children(func() {
				ui.Text(where).Style(style.FontSize(11), style.Font(uiMonoFontFamily), style.SingleLine(true), style.TextColor(func() style.Color {
					if inDiff() {
						return style.Hex(a.palette().Accent)
					}
					return style.Hex(a.palette().Muted)
				}))
			})
			ui.Show(func() bool { return editable() && !n.editing }, func() {
				ui.Button(a.localeText("编辑")).Label(func() string { return a.localeText("编辑")() + " " + where() }).Style(small).OnClick(onUI(a, func() { n.draft, n.editing = n.Body, true }))
				ui.Button(a.localeText("删除")).Label(func() string { return a.localeText("删除")() + " " + where() }).Style(small, style.TextColor(style.Palette.Danger)).OnClick(onUI(a, func() { a.deleteNote(sid, n.key) }))
			})
		})
		ui.Show(func() bool { return editable() && n.editing }, func() {
			draft := binding(a, &n.draft)
			ui.OnCleanup(func() { delete(a.widgetBindings, &n.draft) })
			ui.TextArea(draft).Key("review-draft-"+n.key).AutoFocus().Label(a.localeText("改这条意见")).OnChange(onUI(a, func() {})).
				Style(style.Width(style.Fill), style.Height(64), style.FontSize(12), style.LineHeight(1.45))
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Justify(style.End)).Children(func() {
				ui.Button(a.localeText("取消")).Style(small).OnClick(onUI(a, func() { n.editing = false }))
				ui.PrimaryButton(a.localeText("保存")).Style(small).
					Disabled(func() bool { return strings.TrimSpace(draft.Get()) == "" }).OnClick(onUI(a, func() {
					n.Body, n.editing = strings.TrimSpace(n.draft), false
					a.latestNotes(sid).touched = true
				}))
			})
		}, func() {
			ui.Text(func() string { a.observe(); return n.Body }).Style(style.FontSize(12), style.LineHeight(1.45), style.Width(style.Fill))
		})
	})
}

// noteLines 估计一条意见在 Diff 里占几行，最多 5 行，放不下的到顶部列表里看。
func noteLines(body string) int {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		n += max(1, (cellWidth(line)+59)/60)
	}
	return min(n, 5)
}

func noteHeight(body string) float32 { return 38 + 18*float32(noteLines(body)) }

// reviewAnnotation 是 Diff 对应行下面的一条意见。
func (a *app) reviewAnnotation(sid, key string) {
	note := func() reviewNote {
		a.observe()
		if n := a.findNote(sid, key); n != nil {
			return *n
		}
		return reviewNote{}
	}
	ui.Column().Key("ann-"+key).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(6, 10, 6, 10), style.Gap(4),
		style.Background(style.Palette.SurfaceHover), style.BorderWidth(1), style.BorderColor(a.diffColor(func(p themePalette) string { return p.BorderStrong })), style.Radius(radiusSm)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			a.severityChip(func() string { return note().Severity }, nil, nil)
			ui.Text(func() string {
				a.observe()
				l := a.reviewLoop(sid)
				if l == nil {
					return ""
				}
				return trf("%s · 第 %d 轮", reviewAgentLabel(l.Reviewer), a.latestNotes(sid).round)
			}).Style(style.FontSize(10), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
		body := func() string { return note().Body }
		ui.Text(body).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(style.Palette.Text), style.Width(style.Fill),
			style.MaxLines(func() int { return noteLines(body()) })).Tooltip(body)
	})
}
