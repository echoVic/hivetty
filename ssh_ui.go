package main

import (
	"bytes"
	"slices"
	"strings"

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

// refuseSSH 在 wid 是 SSH 工作区时弹出提示并返回 true。
func (a *app) refuseSSH(wid, message string) bool {
	if !isSSHWorkspace(a.findWorkspace(wid)) {
		return false
	}
	a.notify(message)
	return true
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
		Name: strings.TrimSpace(a.fName), Agent: "shell", Kind: "ssh",
		SSHHost: host, RemoteDir: strings.TrimSpace(a.fRemoteDir),
	}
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
				a.fName, a.fSSHHost, a.fRemoteDir = "", "", ""
			}
			a.rememberSSHHost(host)
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(trf("已创建工作区：%s", ws.Name))
		})
	}()
}

func (a *app) sshWorkspaceFields(host, remoteDir *ui.Signal[string]) {
	suggestions := func() []string {
		a.observe()
		return a.sshHostSuggestions(host.Get())
	}
	reactiveField(a.localeText("主机"), func(caption ui.Element) {
		ui.TextInput(host).Placeholder(a.localeText("~/.ssh/config 里的主机，或 user@host:port")).
			Key("ns-ssh-host").LabelledBy(caption).Style(s.Width(s.Fill))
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
}
