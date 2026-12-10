package main

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"rsc.io/qr"
)

// remoteAPI 是「远程访问」分页对 daemon 的全部依赖，*client.Client 满足它。
type remoteAPI interface {
	RemoteStatus() (client.RemoteStatus, error)
	UpdateRemote(client.RemoteUpdate) (client.RemoteStatus, error)
	CreateRemotePairing(via string) (client.RemotePairing, error)
	RevokeRemoteDevice(id string) error
	DeployRelay(client.RemoteRelayDeployRequest) (client.RemoteStatus, error)
	RetryRelayUpdate() (client.RemoteStatus, error)
}

const remotePollEvery = 2 * time.Second

// relayTokenURL 打开 Cloudflare 创建 API Token 的页面，名字和一键部署要用的权限都已预填。
var relayTokenURL = "https://dash.cloudflare.com/profile/api-tokens?" + url.Values{
	"permissionGroupKeys": {`[{"key":"workers_scripts","type":"edit"},{"key":"account_settings","type":"read"},` +
		`{"key":"zone","type":"read"},{"key":"workers_routes","type":"edit"},{"key":"dns","type":"edit"}]`},
	"accountId": {"*"},
	"zoneId":    {"all"},
	"name":      {"Hivetty Relay"},
}.Encode()

const remoteLANWarning = "⚠ 同一网络内的其他人可能嗅探到访问凭据和代码，建议使用 Tailscale 或中继。"

func (a *app) remoteClient() remoteAPI {
	if a.remoteAPI != nil {
		return a.remoteAPI
	}
	return a.cli
}

// remoteRun 在后台执行 fn，再把它返回的回调放回 UI 线程执行。测试（skipDial）里同步执行，保证确定性。
func (a *app) remoteRun(fn func() func()) {
	run := func() {
		if apply := fn(); apply != nil {
			a.update(apply)
		}
	}
	if a.skipDial {
		run()
		return
	}
	go run()
}

func (a *app) openRemoteSettingsModal() {
	a.notifyOpen = false
	a.paletteOpen = false
	a.settingsTab = 2
	a.fontOpen = true
	a.loadRemoteStatus()
}

func remoteErrText(action string, err error) string {
	if strings.Contains(err.Error(), "HTTP 404") {
		return tr("当前运行的 daemon 还不支持远程访问，请重启 daemon 后再试。")
	}
	return action + tr("失败：") + trErr(err)
}

func (a *app) loadRemoteStatus() {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.RemoteStatus()
		return func() {
			a.remoteBusy, a.remoteLoaded = false, true
			if err != nil {
				a.remoteErr = remoteErrText(tr("读取远程访问状态"), err)
				return
			}
			a.applyRemoteStatus(st, false)
		}
	})
}

// saveRemote 保存开关与绑定地址，其余设置（包括中继）保持不变。bindAddr 为空表示不直连、只用中继。
func (a *app) saveRemote(enabled bool, bindAddr string) {
	if enabled && bindAddr == "" && a.remoteStatus.RelayURL == "" {
		a.remoteErr = tr("没有可用的网络地址，请先连接 Tailscale 或 Wi-Fi，或者填写中继地址。")
		return
	}
	a.updateRemote(client.RemoteUpdate{Enabled: enabled, BindAddr: bindAddr})
}

// saveRemoteRelay 保存中继地址和访问密钥。密钥输入框留空表示不修改；清空中继地址时密钥一并清掉。
func (a *app) saveRemoteRelay() {
	st := a.remoteStatus
	relayURL := strings.TrimSpace(a.remoteRelayURL)
	req := client.RemoteUpdate{Enabled: st.Enabled, BindAddr: st.BindAddr, RelayURL: &relayURL}
	if key := strings.TrimSpace(a.remoteRelayKey); key != "" || relayURL == "" {
		req.RelayKey = &key
	}
	if relayURL == "" && st.BindAddr == "" {
		// 中继是唯一的通路，去掉它就没有可用的连接方式了。
		req.Enabled = false
	}
	a.updateRemote(req)
}

func (a *app) updateRemote(req client.RemoteUpdate) {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	req.Port, req.Hostnames = a.remoteStatus.Port, a.remoteStatus.Hostnames
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.UpdateRemote(req)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("保存"), err)
				return
			}
			a.applyRemoteStatus(st, req.RelayURL != nil)
		}
	})
}

// pairingAddressChanged 判断两次设置之间，配对链接里用到的地址（直连地址、端口、主机名、中继地址）是否变了。
// 访问密钥不在链接里，只改它不算。
func pairingAddressChanged(prev, st client.RemoteStatus) bool {
	return prev.BindAddr != st.BindAddr || prev.Port != st.Port || prev.RelayURL != st.RelayURL ||
		!slices.Equal(prev.Hostnames, st.Hostnames)
}

func (a *app) createRemotePairing(via string) {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		p, err := api.CreateRemotePairing(via)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("生成配对码"), err)
				return
			}
			a.remoteErr, a.remotePairing = "", &p
			a.remoteQR, a.remoteQRFor = nil, ""
			if code, qerr := qr.Encode(p.URL, qr.M); qerr == nil {
				if img, derr := ui.DecodeImage(code.PNG()); derr == nil {
					a.remoteQR, a.remoteQRFor = img, p.URL
				}
			}
		}
	})
}

func (a *app) revokeRemoteDevice(id string) {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		err := api.RevokeRemoteDevice(id)
		st, stErr := api.RemoteStatus()
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("移除设备"), err)
				return
			}
			a.remoteErr = ""
			if stErr == nil {
				a.applyRemoteStatus(st, false)
			}
		}
	})
}

func remoteKindLabel(kind string) string {
	switch kind {
	case "tailscale":
		return "Tailscale"
	case "lan":
		return tr("局域网")
	default:
		return tr("其他网络")
	}
}

// remoteAddressChoices 返回可选地址；已保存但当前不存在的地址（比如 Tailscale 暂时断开）也保留一项。
func remoteAddressChoices(st client.RemoteStatus) []client.RemoteAddress {
	out := append([]client.RemoteAddress(nil), st.Addresses...)
	if st.BindAddr == "" {
		return out
	}
	for _, addr := range out {
		if addr.IP == st.BindAddr {
			return out
		}
	}
	return append(out, client.RemoteAddress{IP: st.BindAddr, Kind: "missing"})
}

func remoteDeployStepText(step string) string {
	switch step {
	case "verify":
		return tr("正在验证 Token…")
	case "assets":
		return tr("正在上传手机页面…")
	case "script":
		return tr("正在上传中继…")
	case "route":
		return tr("正在开启中继地址…")
	case "wait":
		return tr("正在等待中继可以访问…")
	}
	return tr("正在部署…")
}

// closeRelayDeploy 收起一键部署的表单，Token 不留在界面上。
func (a *app) closeRelayDeploy() {
	a.remoteDeployOpen, a.remoteDeploySent = false, false
	a.remoteDeployToken, a.remoteDeployAccount, a.remoteDeployErr = "", "", ""
}

func (a *app) startRelayDeploy(resetKey bool) {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	req := client.RemoteRelayDeployRequest{
		Token: strings.TrimSpace(a.remoteDeployToken), Domain: strings.TrimSpace(a.remoteDeployDomain),
		AccountID: a.remoteDeployAccount, ResetKey: resetKey,
	}
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.DeployRelay(req)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteDeployErr = remoteErrText(tr("部署中继"), err)
				return
			}
			a.remoteDeployErr, a.remoteDeploySent = "", true
			a.applyRemoteStatus(st, false)
		}
	})
}

func (a *app) retryRelayUpdate() {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.RetryRelayUpdate()
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("更新中继"), err)
				return
			}
			a.applyRemoteStatus(st, false)
		}
	})
}

func (a *app) applyRemoteStatus(st client.RemoteStatus, resetRelayDraft bool) {
	if !st.Enabled || pairingAddressChanged(a.remoteStatus, st) {
		a.remotePairing, a.remoteQR, a.remoteQRFor = nil, nil, ""
	}
	a.remoteErr, a.remoteStatus = "", st
	if dep := st.RelayDeploy; a.remoteDeploySent && dep != nil && dep.State == "done" {
		a.remoteDeployPending = dep.Pending
		a.remotePairing, a.remoteQR, a.remoteQRFor = nil, nil, ""
		a.closeRelayDeploy()
		resetRelayDraft = true
	}
	if resetRelayDraft || !a.remoteRelaySet || a.remoteRelayFor != st.RelayURL {
		a.remoteRelaySet, a.remoteRelayFor = true, st.RelayURL
		a.remoteRelayURL, a.remoteRelayKey = st.RelayURL, ""
	}
}

func (a *app) remoteSettingsTab(_ *ui.Theme) {
	muted := s.TextColor(s.Palette.TextMuted)
	status := func() client.RemoteStatus { a.observe(); return a.remoteStatus }
	busy := func() bool { a.observe(); return a.remoteBusy }
	a.pollRemoteWhilePending()
	ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
		ui.Text(a.localeText("远程访问")).Style(s.FontSize(16), s.FontWeight(s.Weight(uiWeightSemibold)))
		ui.Text(a.localeText("在手机浏览器里给 agent 派任务、看状态和改动。手机要么能直接访问到这台 Mac（推荐 Tailscale），要么经中继连接，后者在任何网络下都能用。")).Style(s.FontSize(12), muted)
	})
	remoteStatusText(func() string { a.observe(); return a.remoteErr }, s.TextColor(s.Palette.Danger))
	remoteStatusText(func() string { return trDaemon(status().ConfigError) }, a.remoteWarningColor())
	ui.Show(func() bool { a.observe(); return a.remoteLoaded }, func() {
		enabled := settingsSignal(func() bool { return status().Enabled })
		reactiveToggle(enabled, a.localeText("开启远程访问")).Key("remote-enabled").Style(s.FontSize(12)).Disabled(busy).
			OnChange(onUI(a, func() {
				st := a.remoteStatus
				bind := st.BindAddr
				if choices := remoteAddressChoices(st); bind == "" && st.RelayURL == "" && len(choices) > 0 {
					bind = choices[0].IP
				}
				a.saveRemote(enabled.Peek(), bind)
				enabled.Set(a.remoteStatus.Enabled)
			}))
		a.remoteAddressFields(status, busy)
		a.remoteRelayFields(status, busy)
		ui.Show(func() bool { return status().Enabled }, func() {
			ui.Show(func() bool { return status().BindAddr != "" }, func() {
				ui.Text(func() string {
					st := status()
					switch {
					case st.Listening:
						return trf("正在监听 %s", st.ListenAddr)
					case st.Error != "":
						return trf("暂时无法监听，每 10 秒自动重试：%s", trDaemon(st.Error))
					default:
						return tr("正在启动监听…")
					}
				}).Style(s.FontSize(12), s.TextColor(func() s.Color {
					st := status()
					if !st.Listening && st.Error != "" {
						return s.Hex(a.dialogPalette().Warn)
					}
					return s.Palette.TextMuted
				}))
			})
			a.remotePairingFields(status, busy)
			a.remoteDevices(status, busy)
		})
	}, func() {
		ui.Text(a.localeText("正在读取…")).Style(s.FontSize(12), muted)
	})
}

func (a *app) remoteWarningColor() s.Attr {
	return s.TextColor(func() s.Color { a.observe(); return s.Hex(a.dialogPalette().Warn) })
}

func remoteStatusText(text func() string, color s.Attr) {
	ui.Show(func() bool { return text() != "" }, func() { ui.Text(text).Style(s.FontSize(12), color) })
}

func (a *app) remoteAddressFields(status func() client.RemoteStatus, busy func() bool) {
	choices := func() []client.RemoteAddress { return remoteAddressChoices(status()) }
	addressToggle := func(addr, key string, label func() string) {
		selected := settingsSignal(func() bool { return status().BindAddr == addr })
		reactiveToggle(selected, label).Key(key).Style(s.FontSize(12)).Disabled(busy).OnChange(onUI(a, func() {
			if selected.Peek() && a.remoteStatus.BindAddr != addr {
				a.saveRemote(a.remoteStatus.Enabled, addr)
			}
			selected.Set(a.remoteStatus.BindAddr == addr)
		}))
	}
	reactiveField(a.localeText("绑定地址"), func(_ ui.Element) {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Show(func() bool { return len(choices()) == 0 }, func() {
				ui.Text(a.localeText("没有检测到可用的网络地址。")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Show(func() bool { return status().RelayURL != "" }, func() {
				addressToggle("", "remote-addr-none", a.localeText("不直连，只用中继"))
			})
			ui.For(choices, func(addr client.RemoteAddress) string { return addr.IP }, func(addr client.RemoteAddress) {
				addressToggle(addr.IP, "remote-addr-"+addr.IP, func() string {
					a.observe()
					if addr.Kind == "missing" {
						return addr.IP + tr("（当前不可用）")
					}
					return addr.IP + "（" + remoteKindLabel(addr.Kind) + "）"
				})
			})
		})
	})
	ui.Show(func() bool {
		st := status()
		for _, addr := range remoteAddressChoices(st) {
			if addr.IP == st.BindAddr && (addr.Kind == "lan" || addr.Kind == "other") {
				return true
			}
		}
		return false
	}, func() { ui.Text(a.localeText(remoteLANWarning)).Style(s.FontSize(12), a.remoteWarningColor()) })
}

func (a *app) remoteRelayFields(status func() client.RemoteStatus, busy func() bool) {
	muted := s.TextColor(s.Palette.TextMuted)
	urlDraft := binding(a, &a.remoteRelayURL)
	keyDraft := binding(a, &a.remoteRelayKey)
	reactiveField(a.localeText("中继地址"), func(caption ui.Element) {
		ui.TextInput(urlDraft).Placeholder(a.localeText("https://hivetty-relay.你的子域.workers.dev")).Key("remote-relay-url").LabelledBy(caption).Style(s.Width(s.Fill))
		ui.Text(func() string {
			if status().RelayDeploySupported {
				return tr("中继部署在你自己的 Cloudflare 账号下：可以用下面的「一键部署中继」，也可以按仓库 relay/ 目录的说明手动部署。手机和这台 Mac 之间端到端加密，中继只转发密文。")
			}
			return tr("中继部署在你自己的 Cloudflare 账号下（见仓库 relay/ 目录）。手机和这台 Mac 之间端到端加密，中继只转发密文。")
		}).Style(s.FontSize(11), muted)
	})
	reactiveField(a.localeText("访问密钥"), func(caption ui.Element) {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.TextInput(keyDraft).Placeholder(func() string {
				if status().RelayKeySet {
					return tr("已设置，留空表示不修改")
				}
				return tr("可选，对应部署中继时设置的 ACCESS_KEY")
			}).Key("remote-relay-key").LabelledBy(caption).Style(s.Grow(1))
			ui.Button(a.localeText("保存中继设置")).Key("remote-relay-save").Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).
				Disabled(func() bool {
					return busy() || (strings.TrimSpace(urlDraft.Get()) == status().RelayURL && strings.TrimSpace(keyDraft.Get()) == "")
				}).OnClick(onUI(a, a.saveRemoteRelay))
		})
	})
	ui.Show(func() bool { st := status(); return st.Enabled && st.RelayURL != "" }, func() {
		ui.Text(func() string {
			st := status()
			switch {
			case st.RelayConnected:
				return tr("已连接中继")
			case st.RelayError != "":
				return trf("中继未连接，正在自动重试：%s", trDaemon(st.RelayError))
			default:
				return tr("正在连接中继…")
			}
		}).Style(s.FontSize(12), s.TextColor(func() s.Color {
			st := status()
			if !st.RelayConnected && st.RelayError != "" {
				return s.Hex(a.dialogPalette().Warn)
			}
			return s.Palette.TextMuted
		}))
	})
	a.remoteRelayDeploy(status, busy)
}

func (a *app) remoteRelayDeploy(status func() client.RemoteStatus, busy func() bool) {
	muted := s.TextColor(s.Palette.TextMuted)
	managed := func() *client.RemoteRelayManaged { return status().RelayManaged }
	updateFailed := func() bool { m := managed(); return m != nil && !m.Updating && m.UpdateError != "" }
	remoteStatusText(func() string {
		a.uiLocale.Get()
		if m := managed(); m != nil {
			if m.Updating {
				return tr("正在更新中继…")
			}
			if m.UpdateError == "" {
				return trf("由 Hivetty 管理，升级后自动更新（当前 %s）", m.Version)
			}
		}
		return ""
	}, muted)
	ui.Show(updateFailed, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text(func() string {
				a.uiLocale.Get()
				if m := managed(); m != nil {
					return trf("中继自动更新失败：%s", trDaemon(m.UpdateError))
				}
				return ""
			}).Style(s.FontSize(12), a.remoteWarningColor(), s.Grow(1))
			ui.Button(a.localeText("重试")).Key("remote-relay-retry").Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).
				Disabled(busy).OnClick(onUI(a, a.retryRelayUpdate))
		})
	})

	ui.Show(func() bool { return status().RelayDeploySupported }, func() {
		open := binding(a, &a.remoteDeployOpen)
		running := func() bool { dep := status().RelayDeploy; return dep != nil && dep.State == "running" }
		ui.Show(open, func() { a.remoteRelayDeployForm(status, busy, running) }, func() {
			ui.Show(func() bool { return !status().RelayConnected && a.remoteDeployPending }, func() {
				ui.Text(a.localeText("中继已部署，域名证书可能还在签发，稍后会自动连上。")).Style(s.FontSize(12), muted)
			})
			ui.Button(a.localeText("一键部署中继…")).Key("remote-deploy-open").Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).
				Disabled(func() bool { m := managed(); return busy() || running() || (m != nil && m.Updating) }).
				OnClick(onUI(a, func() { a.remoteDeployOpen, a.remoteDeployPending = true, false }))
		})
	})
}

func (a *app) remoteRelayDeployForm(status func() client.RemoteStatus, busy, running func() bool) {
	muted := s.TextColor(s.Palette.TextMuted)
	token := binding(a, &a.remoteDeployToken)
	domain := binding(a, &a.remoteDeployDomain)
	account := binding(a, &a.remoteDeployAccount)
	deployment := func() *client.RemoteRelayDeploy {
		st := status()
		if a.remoteDeploySent {
			return st.RelayDeploy
		}
		return nil
	}
	state := func() string {
		if dep := deployment(); dep != nil {
			return dep.State
		}
		return ""
	}
	confirm := func() bool { return state() == "confirm_reset" }
	locked := func() bool { return busy() || running() || confirm() }
	reactiveField(a.localeText("Cloudflare API Token"), func(caption ui.Element) {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.TextInput(token).Password(true).ReadOnly(locked).Placeholder(a.localeText("粘贴 Token")).
				Key("remote-deploy-token").LabelledBy(caption).Style(s.Grow(1))
			ui.Button(a.localeText("创建 Token")).Key("remote-deploy-create-token").Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).
				OnClick(func() { _ = a.openExternalURL(relayTokenURL) })
		})
		ui.Text(a.localeText("打开 Cloudflare 控制台，名字和权限已经填好，创建后把 Token 复制到这里。")).Style(s.FontSize(11), muted)
	})
	reactiveField(a.localeText("域名（可选）"), func(caption ui.Element) {
		ui.TextInput(domain).ReadOnly(locked).Placeholder("relay.example.com").Key("remote-deploy-domain").LabelledBy(caption).Style(s.Width(s.Fill))
		ui.Text(a.localeText("不填就用 workers.dev 地址，但它在中国大陆通常打不开。可以填一个托管在这个 Cloudflare 账号下、还没有 DNS 记录的域名。")).Style(s.FontSize(11), muted)
	})
	remoteStatusText(func() string {
		a.uiLocale.Get()
		if dep := deployment(); dep != nil && dep.State == "running" {
			return remoteDeployStepText(dep.Step)
		}
		return ""
	}, muted)
	remoteStatusText(func() string {
		a.uiLocale.Get()
		if dep := deployment(); dep != nil && dep.State == "failed" {
			return trf("部署失败：%s", trDaemon(dep.Error))
		}
		return ""
	}, a.remoteWarningColor())
	ui.Show(func() bool { return state() == "choose_account" }, func() {
		ui.Text(a.localeText("这个 Token 能访问多个 Cloudflare 账号，选一个部署：")).Style(s.FontSize(12), muted)
		ui.RadioGroup(func() {
			ui.For(func() []client.RemoteRelayAccount {
				if dep := deployment(); dep != nil {
					return dep.Accounts
				}
				return nil
			}, func(acc client.RemoteRelayAccount) string { return acc.ID }, func(acc client.RemoteRelayAccount) {
				ui.Radio(account, acc.ID, acc.Name).Key("remote-deploy-account-" + acc.ID).Style(s.FontSize(12)).Disabled(busy)
			})
		})
	})
	ui.Show(confirm, func() {
		ui.Text(a.localeText("这个账号里已经有一个 Hivetty 中继。继续会换一个新的访问密钥，其它用这个中继的 Mac 需要重新填写。")).Style(s.FontSize(12), a.remoteWarningColor())
	})
	remoteStatusText(func() string { a.observe(); return a.remoteDeployErr }, a.remoteWarningColor())
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Button(func() string {
			if confirm() {
				return a.localeText("继续部署")()
			}
			return a.localeText("部署")()
		}).Key("remote-deploy-start").Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).
			Disabled(func() bool {
				return busy() || running() || strings.TrimSpace(token.Get()) == "" || (state() == "choose_account" && account.Get() == "")
			}).OnClick(onUI(a, func() { a.startRelayDeploy(confirm()) }))
		ui.Button(a.localeText("取消")).Key("remote-deploy-cancel").Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).
			Disabled(func() bool { return busy() || running() }).OnClick(onUI(a, a.closeRelayDeploy))
	})
}

// The Remote tab owns the polling timer. Closing settings also disposes this tab.
func (a *app) pollRemoteWhilePending() {
	c := ui.Current()
	ui.Watch(func() bool {
		a.observe()
		if !a.remoteLoaded || a.remoteBusy {
			return false
		}
		st := a.remoteStatus
		return (st.Enabled && ((st.BindAddr != "" && !st.Listening) || (st.RelayURL != "" && !st.RelayConnected))) ||
			(st.RelayDeploy != nil && st.RelayDeploy.State == "running") || (st.RelayManaged != nil && st.RelayManaged.Updating)
	}, func(pending, _ bool) {
		if pending {
			ui.OnCleanup(c.After(remotePollEvery, onUI(a, a.loadRemoteStatus)))
		}
	})
}

func (a *app) remotePairingFields(status func() client.RemoteStatus, busy func() bool) {
	c := ui.Current()
	muted := s.TextColor(s.Palette.TextMuted)
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Text(a.localeText("配对后的设备可以让 agent 在这台 Mac 上执行任何操作，请只配对你自己的设备。")).Style(s.FontSize(12), muted, s.Grow(1))
		pair := func(key, bothLabel, via string) {
			ui.Button(func() string {
				st := status()
				if st.BindAddr != "" && st.RelayURL != "" {
					return tr(bothLabel)
				}
				return tr("添加设备")
			}).Key(key).Style(s.Height(26), s.Radius(radiusSm), s.FontSize(11)).Disabled(busy).
				OnClick(onUI(a, func() { a.createRemotePairing(via) }))
		}
		ui.Show(func() bool { st := status(); return st.BindAddr != "" || st.RelayURL == "" }, func() {
			pair("remote-pair", "添加设备（直连）", client.RemoteViaDirect)
		})
		ui.Show(func() bool { return status().RelayURL != "" }, func() {
			pair("remote-pair-relay", "添加设备（中继）", client.RemoteViaRelay)
		})
	})
	ui.DynamicOn(func() *client.RemotePairing { a.observe(); return a.remotePairing }, func(p *client.RemotePairing) {
		if p == nil {
			return
		}
		left := time.Until(p.ExpiresAt)
		expired := ui.NewSignal(left <= 0)
		if left > 0 {
			ui.OnCleanup(c.After(left, func() { expired.Set(true) }))
		}
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Show(func() bool { a.observe(); return a.remoteQR != nil && a.remoteQRFor == p.URL }, func() {
				ui.Image(func() ui.ImageSource { a.observe(); return a.remoteQR }).Style(s.Width(168), s.Height(168))
			})
			ui.Column().Style(s.Grow(1), s.Gap(6)).Children(func() {
				ui.Show(expired, func() {
					ui.Text(a.localeText("这个二维码已过期，请重新点「添加设备」。")).Style(s.FontSize(12), a.remoteWarningColor())
				}, func() {
					ui.Text(func() string {
						a.observe()
						return trf("用手机相机扫码，约 %d 分钟内有效，只能用一次。", max(1, int(time.Until(p.ExpiresAt).Minutes())+1))
					}).Style(s.FontSize(12))
				})
				ui.Text(p.URL).Style(s.FontSize(11), muted)
				ui.Button(a.localeText("复制链接")).Key("remote-copy").Style(s.Height(24), s.Radius(radiusSm), s.FontSize(11)).OnClick(func() {
					c.WriteClipboardThen(p.URL, func(err error) {
						defer a.publish()
						if err != nil {
							a.notifyErr(tr("复制失败"), err)
							return
						}
						a.notify(tr("配对链接已复制"))
					})
				})
			})
		})
	})
}

func (a *app) remoteDevices(status func() client.RemoteStatus, busy func() bool) {
	muted := s.TextColor(s.Palette.TextMuted)
	ui.Text(func() string { return trf("已配对设备 · %d", len(status().Devices)) }).Style(s.FontSize(11), s.FontWeight(s.Weight(uiWeightSemibold)), muted)
	ui.For(func() []client.RemoteDevice { return status().Devices }, func(dev client.RemoteDevice) string { return dev.ID }, func(dev client.RemoteDevice) {
		ui.Row().Key("remote-dev-"+dev.ID).Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(1)).Children(func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
					ui.Text(func() string { a.observe(); return trDaemon(dev.Name) }).Style(s.FontSize(12))
					if dev.Push {
						ui.Text(a.localeText("通知")).Style(s.Padding(1, 6, 1, 6), s.Radius(radiusXs), s.FontSize(10), s.FontWeight(s.Weight(uiWeightSemibold)), s.SingleLine(true),
							s.Background(func() s.Color { a.observe(); return s.Hex(a.dialogPalette().Accent).Alpha(0.16) }), s.TextColor(s.Palette.Accent))
					}
				})
				ui.Text(func() string {
					a.observe()
					used := tr("尚未使用")
					if !dev.LastUsedAt.IsZero() {
						used = tr("最近使用 ") + dev.LastUsedAt.Local().Format("01-02 15:04")
					}
					return trf("配对于 %s · %s", dev.CreatedAt.Local().Format("2006-01-02 15:04"), used)
				}).Style(s.FontSize(11), muted)
			})
			ui.Button(a.localeText("移除")).Key("remote-revoke-"+dev.ID).Style(s.Height(24), s.Radius(radiusSm), s.FontSize(11)).
				Disabled(busy).OnClick(onUI(a, func() { a.revokeRemoteDevice(dev.ID) }))
		})
	})
}
