package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func isSSHWorkspace(s *client.Workspace) bool { return s != nil && s.Kind == "ssh" }

// sshWorkspaceLabel 是侧栏等处显示的位置：主机，加上远端目录（如果填了）。
func sshWorkspaceLabel(s *client.Workspace) string {
	label := "SSH · " + s.SSHHost
	if s.RemoteDir != "" {
		label += " · " + s.RemoteDir
	}
	return label
}

// fetchSSHDiff 直接连到远端采集 Diff，不经 daemon。失败原因放在 Err 里，显示在面板上。
func (a *app) fetchSSHDiff(host, remoteDir string) client.Diff {
	fetch := a.sshDiff
	if fetch == nil {
		fetch = engine.SSHDiff
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	res, err := fetch(ctx, host, remoteDir)
	d := client.Diff{Branch: res.Branch, BaseBranch: res.BaseBranch, Add: res.Add, Del: res.Del, Text: res.Text}
	if err != nil {
		d.Err = err.Error()
	}
	for _, f := range res.Files {
		d.Files = append(d.Files, client.DiffFile(f))
	}
	return d
}

// sshGitInfo 是最近一次采集 Diff 得到的远端仓库概况。
type sshGitInfo struct {
	branch          string
	add, del, files int
	refreshing      bool
}

func (a *app) setSSHGitInfo(sid string, d client.Diff) {
	if a.sshGitInfo == nil {
		a.sshGitInfo = map[string]sshGitInfo{}
	}
	a.sshGitInfo[sid] = sshGitInfo{branch: d.Branch, add: d.Add, del: d.Del, files: len(d.Files)}
}

func (a *app) applySSHGitInfo(ws *client.Workspace) {
	if info, ok := a.sshGitInfo[ws.ID]; ok && isSSHWorkspace(ws) {
		ws.Branch, ws.DiffAdd, ws.DiffDel, ws.DiffFiles = info.branch, info.add, info.del, info.files
	}
}

// refreshSSHGitInfo 在远端 agent 干完一轮后更新侧栏。只对已经成功看过 Diff 的工作区做：
// 没看过的不知道能不能免密登录，也不该替用户去连。失败就保留原来的数字。
func (a *app) refreshSSHGitInfo(sid string) {
	info, ok := a.sshGitInfo[sid]
	ws := a.findWorkspace(sid)
	if !ok || info.refreshing || ws == nil {
		return
	}
	info.refreshing = true
	a.sshGitInfo[sid] = info
	host, dir := ws.SSHHost, ws.RemoteDir
	go func() {
		d := a.fetchSSHDiff(host, dir)
		a.update(func() {
			info, ok := a.sshGitInfo[sid]
			if !ok {
				return
			}
			if d.Err != "" {
				info.refreshing = false
				a.sshGitInfo[sid] = info
				return
			}
			a.setSSHGitInfo(sid, d)
		})
	}()
}

// diffBranch 是 Diff 对应的分支；SSH 工作区的分支只有采集过 Diff 才知道。
func (a *app) diffBranch(s *client.Workspace) string {
	if s == nil {
		return ""
	}
	if !isSSHWorkspace(s) {
		return s.Branch
	}
	if d := a.diffMap[s.ID]; d != nil {
		return d.Branch
	}
	return ""
}

// runSSHGit 在后台改动远端仓库，同一个工作区一次只跑一个。成功或失败都重新采集 Diff：
// 失败时远端也可能已经改了一半（比如暂存了但 hook 拒绝提交，或者改完才断线）。
func (a *app) runSSHGit(sid, failed string, run func(ctx context.Context) (string, error)) {
	if a.sshGitBusy[sid] {
		a.notify(tr("上一个远端 Git 操作还没完成"))
		return
	}
	if a.sshGitBusy == nil {
		a.sshGitBusy = map[string]bool{}
	}
	a.sshGitBusy[sid] = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		done, err := run(ctx)
		a.update(func() {
			delete(a.sshGitBusy, sid)
			if err != nil {
				a.notifyErr(failed, err)
			} else {
				a.notify(done)
			}
			a.invalidateDiff(sid)
			a.loadDiff(sid)
		})
	}()
}

func (a *app) commitSSH(ws *client.Workspace, msg string) {
	commit := a.sshCommit
	if commit == nil {
		commit = engine.SSHCommit
	}
	sid, host, dir, branch := ws.ID, ws.SSHHost, ws.RemoteDir, a.diffBranch(ws)
	a.runSSHGit(sid, tr("提交改动失败"), func(ctx context.Context) (string, error) {
		hash, err := commit(ctx, host, dir, branch, msg)
		if err == nil {
			a.update(func() {
				if strings.TrimSpace(a.diffCommitMsg) == msg {
					a.diffCommitMsg = ""
				}
			})
		}
		return trf("已提交 %s · %s", hash, msg), err
	})
}

func (a *app) revertSSHHunk(ws *client.Workspace, file, patch string, hunkIdx int) {
	revert := a.sshRevert
	if revert == nil {
		revert = engine.SSHRevertHunk
	}
	host, dir := ws.SSHHost, ws.RemoteDir
	a.runSSHGit(ws.ID, tr("还原改动块失败"), func(ctx context.Context) (string, error) {
		return trf("已还原 %s 改动块 #%d", shortPath(file), hunkIdx+1), revert(ctx, host, dir, patch)
	})
}

func (a *app) createSSHPullRequest(host, dir, branch, title, body, base string) (*client.PRStatus, error) {
	create := a.sshPR
	if create == nil {
		create = engine.SSHCreatePullRequest
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pr, err := create(ctx, host, dir, branch, title, body, base)
	if err != nil {
		return nil, err
	}
	return &client.PRStatus{Number: pr.Number, URL: pr.URL, State: pr.State, Title: pr.Title}, nil
}

func (a *app) copyComments(sid string) {
	saved := sendBackComments(a.savedComments(sid))
	comments := make([]engine.SendBackComment, len(saved))
	for i, c := range saved {
		comments[i] = engine.SendBackComment(c)
	}
	engine.SetUILanguage(currentLang())
	ui.Current().WriteClipboardThen(engine.FormatSendBack(comments, ""), func(err error) {
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("复制失败"), err)
				return
			}
			a.notify(tr("已复制批注"))
		})
	})
}

// pasteNeedsLocalFile 判断这次粘贴会不会插入本机文件路径（规则与 handleTerminalPaste 一致）。
func pasteNeedsLocalFile(d transfer.Data) bool {
	if files, err := d.Files(); err == nil && len(files) > 0 {
		return true
	}
	if text, err := d.Read(transfer.Text); err == nil && len(bytes.TrimSpace(text)) > 0 {
		return false
	}
	png, err := d.Read(transfer.PNG)
	return err == nil && len(png) > 0
}

// pasteFiles 取出剪贴板里的文件；只有图片时先存成临时 PNG。
func pasteFiles(d transfer.Data) []string {
	if files, err := d.Files(); err == nil && len(files) > 0 {
		return files
	}
	png, err := d.Read(transfer.PNG)
	if err != nil || len(png) == 0 {
		return nil
	}
	path, err := saveClipboardPNG(pasteImageDir(), png)
	if err != nil {
		return nil
	}
	return []string{path}
}

// uploadToSSH 把本机文件传到远端，再把远端路径交给 paste。
func (a *app) uploadToSSH(wid string, paths []string, paste func(string)) {
	ws := a.findWorkspace(wid)
	if ws == nil || len(paths) == 0 {
		return
	}
	upload := a.sshUpload
	if upload == nil {
		upload = engine.UploadSSHFiles
	}
	host := ws.SSHHost
	a.notify(trf("正在上传到 %s…", host))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		remote, err := upload(ctx, host, paths)
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("上传失败"), err)
				return
			}
			quoted := make([]string, len(remote))
			for i, p := range remote {
				quoted[i] = shellQuotePath(p)
			}
			paste(strings.Join(quoted, " ") + " ")
		})
	}()
}

func (a *app) askSSHHooks(host string, enable bool) {
	if a.sshHooksBusy {
		return
	}
	a.sshHooksHost, a.sshHooksEnable, a.sshHooksOpen = host, enable, true
}

// sshHooksAlert 在改动远端配置之前说明会改什么。
func (a *app) sshHooksAlert() {
	open := binding(a, &a.sshHooksOpen)
	a.trackOverlay(&a.sshHooksOpen, func() {})
	ui.Show(open.Get, func() {
		title := func() string {
			a.observe()
			if a.sshHooksEnable {
				return trf("在 %s 上接入 Agent 状态？", a.sshHooksHost)
			}
			return trf("从 %s 上移除 Agent 状态？", a.sshHooksHost)
		}
		message := func() string {
			a.observe()
			if a.sshHooksEnable {
				return tr("新版 Claude Code 会自己上报状态，不用接入；Codex、旧版 Claude Code 或在远端 tmux 里使用时才需要。\n\n会在远端安装 ~/.hivetty/agent-status，并在 ~/.claude/settings.json 和 ~/.codex/config.toml 里加上调用它的 hook，原文件备份为 .hivetty-bak。只上报状态和工具名，不发送对话内容。要输密码的主机，请先在终端里登录。")
			}
			return tr("会从远端的 ~/.claude/settings.json 和 ~/.codex/config.toml 里去掉 Hivetty 加的 hook，其余设置不变。")
		}
		action := tr("接入")
		if !a.sshHooksEnable {
			action = tr("移除")
		}
		ui.AlertDialog(open, title, message,
			ui.AlertButton{Label: tr("取消")},
			ui.AlertButton{Label: action, OnClick: onUI(a, a.applySSHHooks)},
		)
	})
}

func (a *app) applySSHHooks() {
	set := a.sshSetHooks
	if set == nil {
		set = engine.SetSSHAgentHooks
	}
	host, enable := a.sshHooksHost, a.sshHooksEnable
	a.sshHooksBusy = true
	a.notify(trf("正在连接 %s…", host))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		res, err := set(ctx, host, enable)
		a.update(func() {
			a.sshHooksBusy = false
			switch {
			case err != nil:
				a.notifyErr(tr("修改远端 Agent 配置失败"), err)
			case !enable:
				a.notify(trf("已从 %s 上移除 Agent 状态", host))
			default:
				a.notify(sshHooksDone(host, res))
			}
		})
	}()
}

func sshHooksDone(host string, res engine.SSHAgentHooks) string {
	var names []string
	if res.Claude {
		names = append(names, "Claude Code")
	}
	if res.Codex {
		names = append(names, "Codex")
	}
	if len(names) == 0 {
		return trf("%s 的 Codex 已有自定义 notify，没有改动", host)
	}
	msg := trf("已在 %s 上接入 %s，新开的会话生效", host, strings.Join(names, " / "))
	if res.CodexCustom {
		msg += tr("；Codex 已有自定义 notify，没有改动")
	}
	return msg
}

// agentInstallWorkspace 是承载 Agent 安装、升级命令的工作区。命令针对这台 Mac，
// 所以选中 SSH 工作区时返回 nil，由调用方新建本地工作区。
func (a *app) agentInstallWorkspace() *client.Workspace {
	if s := a.selWorkspace(); !isSSHWorkspace(s) {
		return s
	}
	return nil
}

// tabLocationTip 是终端标签页没有实时标题时提示里显示的位置。
func tabLocationTip(s *client.Workspace, tm *client.WorkspaceTerminal) string {
	if isSSHWorkspace(s) {
		return sshWorkspaceLabel(s)
	}
	return tm.Cwd
}

// openTerminalLink 处理终端里 ⌘+点击 的链接。SSH 终端里的路径在远端，只放行网页链接；
// 返回 true 表示已处理，避免框架按本机路径打开。
func (a *app) openTerminalLink(wid, link, dir string) bool {
	if !isExternalLink(link) && isSSHWorkspace(a.findWorkspace(wid)) {
		return true
	}
	return a.handleTerminalLink(link, dir)
}

const (
	createKindSSH     = 2
	maxSSHSuggestions = 8
	maxSSHRecentHosts = 10
)

func (a *app) loadSSHConfigHosts() {
	if a.skipDial {
		return
	}
	go func() {
		hosts := engine.SSHConfigHosts()
		a.update(func() { a.sshConfigHosts = hosts })
	}()
}

// sshHostSuggestions 列出匹配输入的主机，最近用过的在前。
func (a *app) sshHostSuggestions(typed string) []string {
	typed = strings.ToLower(strings.TrimSpace(typed))
	var out []string
	for _, list := range [][]string{a.sshRecentHosts, a.sshConfigHosts} {
		for _, h := range list {
			if len(out) < maxSSHSuggestions && strings.Contains(strings.ToLower(h), typed) && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

func (a *app) rememberSSHHost(host string) {
	hosts := []string{host}
	for _, h := range a.sshRecentHosts {
		if h != host && len(hosts) < maxSSHRecentHosts {
			hosts = append(hosts, h)
		}
	}
	a.sshRecentHosts = hosts
	a.saveLayoutIfChanged()
}

func (a *app) submitSSHWorkspace() {
	host := strings.TrimSpace(a.fSSHHost)
	if host == "" {
		a.fErr = tr("请填写 SSH 主机")
		return
	}
	a.fErr = ""
	req := client.CreateWorkspaceRequest{
		Name: strings.TrimSpace(a.fName), Agent: parseAgentOption(a.fSSHAgent), Kind: "ssh",
		SSHHost: host, RemoteDir: strings.TrimSpace(a.fRemoteDir), KeepRemote: a.fSSHKeep,
	}
	if req.Agent == "" {
		req.Agent = "shell"
	}
	if req.Agent != "shell" {
		req.Prompt = a.fPrompt
	}
	if a.fSSHWorktree && req.RemoteDir != "" {
		req.RemoteWorktree, req.Branch = true, strings.TrimSpace(a.fBranch)
	}
	a.sshNoKeep = !a.fSSHKeep
	cli, dialog := a.cli, a.createDialogGeneration
	go func() {
		ws, err := cli.CreateWorkspace(req)
		a.update(func() {
			current := a.createOpen && a.createDialogGeneration == dialog
			if err != nil {
				if current {
					a.fErr = trErr(err)
				}
				a.notifyErr(tr("创建工作区失败"), err)
				return
			}
			if current {
				a.createOpen = false
				a.fName, a.fSSHHost, a.fRemoteDir, a.fBranch, a.fPrompt, a.fSSHWorktree = "", "", "", "", "", false
			}
			a.rememberSSHHost(host)
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(trf("已创建工作区：%s", ws.Name))
		})
	}()
}

// sshAgentChoices 是可以在远端启动的 Agent：Shell、Claude Code、Codex，加上这台 Mac 上在用的。
// 远端装没装要连上才知道，没装时终端里会说明。
func (a *app) sshAgentChoices() []client.Agent {
	out := []client.Agent{{Name: "shell", DisplayName: "Shell", Available: true}, {Name: "claude", Available: true}, {Name: "codex", Available: true}}
	for _, item := range a.localAgentChoices() {
		if !slices.ContainsFunc(out, func(o client.Agent) bool { return strings.EqualFold(o.Name, item.Name) }) {
			item.Available = true
			out = append(out, item)
		}
	}
	return out
}

func (a *app) sshKeepField() {
	ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
		ui.Checkbox(binding(a, &a.fSSHKeep), tr("断线后任务接着跑")).Key("ns-ssh-keep").Style(s.FontSize(12))
		ui.Text(a.localeText("断网、合上电脑或重启后自动接回原来的终端。远端需要有 python3")).
			Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Padding(0, 0, 0, 24))
	})
}

func (a *app) sshWorkspaceFields(host, remoteDir, branch *ui.Signal[string], focus bool) {
	suggestions := func() []string {
		a.observe()
		return a.sshHostSuggestions(host.Get())
	}
	reactiveField(a.localeText("主机"), func(caption ui.Element) {
		in := ui.TextInput(host).Placeholder(a.localeText("~/.ssh/config 里的主机，或 user@host:port")).
			Key("ns-ssh-host").LabelledBy(caption).Style(s.Width(s.Fill))
		if focus {
			in.AutoFocus()
		}
		// 没有建议时不建这一行，空行也会占一份间距。
		ui.Show(func() bool { return len(suggestions()) > 0 }, func() {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				ui.For(suggestions, func(h string) string { return h }, func(h string) {
					ui.Button(h).Key("ns-ssh-chip-"+h).Style(s.Height(24), s.Padding(0, 8), s.Radius(radiusSm), s.FontSize(12)).
						OnClick(onUI(a, func() { a.fSSHHost = h }))
				})
			})
		})
	})
	reactiveField(a.localeText("远端目录（可选）"), func(caption ui.Element) {
		ui.TextInput(remoteDir).Placeholder(a.localeText("留空进入远端家目录")).
			Key("ns-ssh-dir").LabelledBy(caption).Style(s.Width(s.Fill))
	})
	a.workspaceAgentChips(binding(a, &a.fSSHAgent), &a.fSSHAgent, a.sshAgentChoices, false)
	worktree := binding(a, &a.fSSHWorktree)
	ui.Show(func() bool { return strings.TrimSpace(remoteDir.Get()) != "" }, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Center), s.Height(30)).Children(func() {
			ui.Checkbox(worktree, tr("开独立分支")).Key("ns-ssh-worktree").Style(s.FontSize(12))
			ui.Show(worktree.Get, func() {
				ui.TextInput(branch).Placeholder(a.localeText("留空 feat/<id>")).Key("ns-ssh-branch").
					Label(a.localeText("新分支名（可选）")).Style(s.Grow(1))
			}, func() {
				ui.Text(a.localeText("在远端建 worktree，从这个目录当前的提交开始")).
					Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
			})
		})
	})
}
