package main

import (
	"bytes"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/transfer"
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
