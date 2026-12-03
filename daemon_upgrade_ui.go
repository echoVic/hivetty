package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// ── 界面：发现 daemon 还是旧版本时提示升级 ──
//
// 应用更新后 daemon 进程还是旧的。能交接的 daemon（见 daemon_upgrade.go）升级时终端里的
// 进程不重启；更早的版本只能重启 daemon，会话会中断，之后按保存的状态自动恢复。

// setDaemonInfo 记下连接上的 daemon 的版本和它是否支持升级交接。
func (a *app) setDaemonInfo(h client.HealthInfo) {
	a.daemonChecked = true
	a.daemonVersion = h.Version
	a.daemonHandoff = h.Handoff
	a.daemonExeChanged = h.ExeChanged
}

// daemonConnected 在连上 daemon 后调用：记下它的版本；需要升级时，能不中断会话就直接升，
// 否则弹窗说明要重启、由用户决定什么时候做。
func (a *app) daemonConnected(h client.HealthInfo) {
	a.setDaemonInfo(h)
	if !a.daemonOutdated() {
		return
	}
	if a.daemonHandoff > 0 {
		a.upgradeDaemon()
	} else {
		a.daemonUpgradeOpen = true
	}
}

// daemonOutdated 报告本机的 daemon 是否需要升级：和应用不是同一个版本，
// 或者它运行的程序文件已经被换掉（见 exeIdentity）。
// 内嵌在界面进程里的 daemon 和远端 daemon 不归这里管。
func (a *app) daemonOutdated() bool {
	return a.connOK && a.daemonChecked && a.stopDaemon == nil && isLoopbackAddr(a.listenAddr) &&
		(a.daemonVersion != applicationVersion() || a.daemonExeChanged)
}

// daemonVersionLabel 是给人看的 daemon 版本；很早的 daemon 不报版本号。
func (a *app) daemonVersionLabel() string {
	if a.daemonVersion == "" {
		return tr("较早的版本")
	}
	return "v" + a.daemonVersion
}

// daemonUpgradeButton 在侧栏底部放一个升级入口，只在 daemon 版本落后时出现。
func (a *app) daemonUpgradeButton(c *ui.Context) {
	if !a.daemonOutdated() {
		return
	}
	pal := a.palette()
	label := tr("升级 daemon")
	if a.daemonUpgrading {
		label = tr("升级中…")
	}
	btn := ui.ButtonBase(c.Key("sb-daemon-upgrade")).Height(22).Padding(0, 8, 0, 8).Radius(radiusSm).Center().
		Background(ui.Hex(pal.HoneyBg)).TextColor(ui.Hex(pal.Honey)).
		Label(label).Tooltip(trf("后台 daemon 是%s，应用是 v%s；升级前它启动的终端可能在「文稿」等目录里出权限问题", a.daemonVersionLabel(), applicationVersion())).
		Disabled(a.daemonUpgrading)
	btn.Children(func() { ui.Text(c, label).FontSize(11).FontWeight(uiWeightMedium) })
	if btn.Clicked() {
		a.daemonUpgradeOpen = true
	}
}

// daemonUpgradeDialog 是点了升级入口后的确认弹窗。
func (a *app) daemonUpgradeDialog(c *ui.Context) {
	title := tr("升级后台 daemon")
	stale := tr("应用更新会替换磁盘上的程序文件，而 daemon 还在运行旧的那一份；过几分钟 macOS 就不再认它，它启动的终端在「文稿」「桌面」「下载」里会出权限问题（例如 git 报 Operation not permitted）。")
	msg := fmt.Sprintf(tr("后台 daemon 是%s，应用是 v%s。%s\n\n升级不会中断终端会话：正在运行的 Agent 和命令保持运行，界面会重新连上。"),
		a.daemonVersionLabel(), applicationVersion(), stale)
	action := tr("升级")
	if a.daemonHandoff == 0 {
		title = tr("重启后台 daemon 以完成升级")
		msg = fmt.Sprintf(tr("后台 daemon 还是%s，这个版本不支持不中断会话的升级，需要重启它。")+stale+tr("\n\n重启会中断所有终端会话；工作区会按保存的状态恢复，Claude Code 等 Agent 会用 --resume 接回原来的对话。建议在 Agent 都空闲时再做。之后的升级不再需要重启。"),
			a.daemonVersionLabel())
		action = tr("重启 daemon")
	}
	if ui.AlertDialog(c, &a.daemonUpgradeOpen, title, msg, tr("稍后"), action) == 1 {
		a.upgradeDaemon()
	}
}

// upgradeDaemon 把 daemon 换成和应用同一个版本：能交接就不中断会话地升级，否则重启它。
func (a *app) upgradeDaemon() {
	if a.daemonUpgrading || !a.daemonOutdated() {
		return
	}
	a.daemonUpgrading = true
	cli, addr, repoDir := a.cli, a.listenAddr, a.repoDir
	handoff := a.daemonHandoff > 0
	want := applicationVersion()
	go func() {
		var err error
		if handoff {
			err = cli.UpgradeDaemon()
		} else {
			err = restartLocalDaemon(cli, addr, repoDir)
		}
		var h client.HealthInfo
		if err == nil {
			h, err = waitDaemonCurrent(cli, want, 20*time.Second)
		}
		a.update(func() {
			a.daemonUpgrading = false
			if err != nil {
				a.notifyErr(tr("daemon 升级没有成功"), err)
				return
			}
			a.setDaemonInfo(h)
			a.reconnectTerminals()
			if handoff {
				a.notify(tr("daemon 已升级到 v") + h.Version + tr("，终端会话没有中断"))
			} else {
				a.notify(tr("daemon 已重启并升级到 v") + h.Version)
			}
		})
	}()
}

// waitDaemonCurrent 等 daemon 报出 want 这个版本、并且运行的就是磁盘上的程序。
// 到时间还不是，说明 daemon 的程序路径上不是这个版本。
func waitDaemonCurrent(cli *client.Client, want string, timeout time.Duration) (client.HealthInfo, error) {
	deadline := time.Now().Add(timeout)
	var last client.HealthInfo
	var lastErr error
	for {
		h, err := cli.HealthInfo()
		if err == nil && h.Version == want && !h.ExeChanged {
			return h, nil
		}
		last, lastErr = h, err
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if lastErr != nil {
		return last, fmt.Errorf(tr("daemon 没有回应: %w"), lastErr)
	}
	if last.Version == want {
		return last, errors.New(tr("daemon 没有换到磁盘上的新程序"))
	}
	return last, fmt.Errorf(tr("daemon 仍是 v%s：它运行的程序路径上不是 v%s"), last.Version, want)
}

// restartLocalDaemon 停掉本机 daemon 再拉起来，用于不支持交接的旧版本。
//
// 这里不走 ensureDaemon：它等 2.5 秒没等到 daemon 就会在界面进程里起一个内嵌的 daemon，
// 而工作区多的时候新 daemon 恢复会话需要更久，那样两边会各恢复一遍同一批会话。
func restartLocalDaemon(cli *client.Client, addr, repoDir string) error {
	listenAddr := normalizeListenAddr(addr)
	if err := stopDaemonService(listenAddr); err != nil {
		return fmt.Errorf(tr("停不掉旧 daemon: %w"), err)
	}
	deadline := time.Now().Add(25 * time.Second)
	for {
		if _, err := cli.HealthInfo(); err != nil {
			break
		}
		if time.Now().After(deadline) {
			return errors.New(tr("旧 daemon 在 25 秒内没有退出"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := spawnDetachedDaemon(listenAddr, repoDir); err != nil {
		return fmt.Errorf(tr("拉不起新 daemon: %w"), err)
	}
	deadline = time.Now().Add(90 * time.Second)
	for {
		if _, err := cli.HealthInfo(); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New(tr("新 daemon 在 90 秒内没有就绪"))
		}
		time.Sleep(100 * time.Millisecond)
	}
}
