package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
	"rsc.io/qr"
)

// remoteAPI 是「远程访问」分页对 daemon 的全部依赖，*client.Client 满足它。
type remoteAPI interface {
	RemoteStatus() (client.RemoteStatus, error)
	UpdateRemote(client.RemoteUpdate) (client.RemoteStatus, error)
	CreateRemotePairing(via string) (client.RemotePairing, error)
	RevokeRemoteDevice(id string) error
}

const remotePollEvery = 2 * time.Second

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
			a.remoteErr, a.remoteStatus = "", st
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
	prev := a.remoteStatus
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.UpdateRemote(req)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("保存"), err)
				return
			}
			a.remoteErr, a.remoteStatus = "", st
			if !st.Enabled || pairingAddressChanged(prev, st) {
				// 屏幕上的配对链接是按旧地址生成的，留着只会让手机连到错的地方。
				a.remotePairing, a.remoteQR, a.remoteQRFor = nil, nil, ""
			}
			if req.RelayURL != nil {
				// 中继设置已保存：让输入框重新带入已保存的值，密钥不留在界面上。
				a.remoteRelaySet = false
			}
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
				a.remoteStatus = st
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

func (a *app) remoteSettingsTab(c *ui.Context, t *ui.Theme) {
	pal := a.dialogPalette()
	if !a.remoteLoaded && !a.remoteBusy {
		a.loadRemoteStatus()
	}
	st := a.remoteStatus
	choices := remoteAddressChoices(st)

	ui.Column(c).FillWidth().Gap(3).Children(func() {
		ui.Text(c, tr("远程访问")).FontSize(16).FontWeight(uiWeightSemibold)
		ui.Text(c, tr("在手机浏览器里给 agent 派任务、看状态和改动。手机要么能直接访问到这台 Mac（推荐 Tailscale），要么经中继连接，后者在任何网络下都能用。")).
			FontSize(12).TextColor(t.TextMuted)
	})

	if a.remoteErr != "" {
		ui.Text(c, a.remoteErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
	}
	if st.ConfigError != "" {
		ui.Text(c, trDaemon(st.ConfigError)).FontSize(12).TextColor(ui.Hex(pal.Warn))
	}
	if !a.remoteLoaded {
		ui.Text(c, tr("正在读取…")).FontSize(12).TextColor(t.TextMuted)
		return
	}

	enabled := st.Enabled
	ui.Toggle(c.Key("remote-enabled"), &enabled, tr("开启远程访问")).FontSize(12)
	if enabled != st.Enabled {
		bind := st.BindAddr
		if bind == "" && st.RelayURL == "" && len(choices) > 0 {
			bind = choices[0].IP
		}
		a.saveRemote(enabled, bind)
	}

	ui.Field(c, tr("绑定地址"), func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			if len(choices) == 0 {
				ui.Text(c, tr("没有检测到可用的网络地址。")).FontSize(12).TextColor(t.TextMuted)
			}
			if st.RelayURL != "" {
				// 配了中继就可以不开直连端口：直连是明文 HTTP，只用中继更稳妥。
				relayOnly := st.BindAddr == ""
				on := relayOnly
				ui.Toggle(c.Key("remote-addr-none"), &on, tr("不直连，只用中继")).FontSize(12)
				if on && !relayOnly {
					a.saveRemote(st.Enabled, "")
				}
			}
			for _, addr := range choices {
				label := fmt.Sprintf("%s（%s）", addr.IP, remoteKindLabel(addr.Kind))
				if addr.Kind == "missing" {
					label = addr.IP + tr("（当前不可用）")
				}
				selected := addr.IP == st.BindAddr
				on := selected
				ui.Toggle(c.Key("remote-addr-"+addr.IP), &on, label).FontSize(12)
				if on && !selected {
					a.saveRemote(st.Enabled, addr.IP)
				}
			}
		})
	})

	for _, addr := range choices {
		if addr.IP == st.BindAddr && (addr.Kind == "lan" || addr.Kind == "other") {
			ui.Text(c, tr(remoteLANWarning)).FontSize(12).TextColor(ui.Hex(pal.Warn))
		}
	}

	a.remoteRelayFields(c, t)

	if !st.Enabled {
		return
	}
	// 监听和中继连接都是 daemon 在后台建立的，保存设置时拿到的状态往往还是「未就绪」：
	// 没就绪就每 2 秒再读一次，就绪后停止。
	if pending := (st.BindAddr != "" && !st.Listening) || (st.RelayURL != "" && !st.RelayConnected); !pending {
		a.remoteNextPoll = time.Time{}
	} else if !a.remoteBusy {
		now := c.Now()
		if a.remoteNextPoll.IsZero() {
			a.remoteNextPoll = now.Add(remotePollEvery)
		} else if !now.Before(a.remoteNextPoll) {
			a.remoteNextPoll = now.Add(remotePollEvery)
			a.loadRemoteStatus()
		}
		c.After(a.remoteNextPoll.Sub(now))
	}
	switch {
	case st.BindAddr == "":
	case st.Listening:
		ui.Textf(c, tr("正在监听 %s"), st.ListenAddr).FontSize(12).TextColor(t.TextMuted)
	case st.Error != "":
		ui.Textf(c, tr("暂时无法监听，每 10 秒自动重试：%s"), trDaemon(st.Error)).FontSize(12).TextColor(ui.Hex(pal.Warn))
	default:
		ui.Text(c, tr("正在启动监听…")).FontSize(12).TextColor(t.TextMuted)
	}

	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, tr("配对后的设备可以让 agent 在这台 Mac 上执行任何操作，请只配对你自己的设备。")).
			FontSize(12).TextColor(t.TextMuted).Grow(1)
		// 两条路都开着时让用户选：直连链接只在同一网络内能打开，中继链接到哪都能用。
		direct, relay := st.BindAddr != "", st.RelayURL != ""
		pair := func(key, label, via string) {
			ui.Button(c.Key(key), label).Height(26).Radius(radiusSm).FontSize(11).
				Disabled(a.remoteBusy).OnClick(func() { a.createRemotePairing(via) })
		}
		switch {
		case direct && relay:
			pair("remote-pair", tr("添加设备（直连）"), client.RemoteViaDirect)
			pair("remote-pair-relay", tr("添加设备（中继）"), client.RemoteViaRelay)
		case relay:
			pair("remote-pair-relay", tr("添加设备"), client.RemoteViaRelay)
		default:
			pair("remote-pair", tr("添加设备"), client.RemoteViaDirect)
		}
	})

	if p := a.remotePairing; p != nil {
		ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
			if a.remoteQR != nil && a.remoteQRFor == p.URL {
				ui.Image(c, a.remoteQR).Size(168, 168)
			}
			ui.Column(c).Grow(1).Gap(6).Children(func() {
				if left := time.Until(p.ExpiresAt); left > 0 {
					ui.Textf(c, tr("用手机相机扫码，约 %d 分钟内有效，只能用一次。"), int(left.Minutes())+1).FontSize(12)
				} else {
					ui.Text(c, tr("这个二维码已过期，请重新点「添加设备」。")).FontSize(12).TextColor(ui.Hex(pal.Warn))
				}
				ui.Text(c, p.URL).FontSize(11).TextColor(t.TextMuted)
				ui.Button(c.Key("remote-copy"), tr("复制链接")).Height(24).Radius(radiusSm).FontSize(11).OnClick(func() {
					c.WriteClipboardThen(p.URL, func(err error) {
						if err != nil {
							a.notifyErr(tr("复制失败"), err)
							return
						}
						a.notify(tr("配对链接已复制"))
					})
				})
			})
		})
	}

	ui.Textf(c, tr("已配对设备 · %d"), len(st.Devices)).FontSize(11).FontWeight(uiWeightSemibold).TextColor(t.TextMuted)
	for _, dev := range st.Devices {
		ui.Row(c.Key("remote-dev-" + dev.ID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(1).Children(func() {
				ui.Text(c, trDaemon(dev.Name)).FontSize(12)
				used := tr("尚未使用")
				if !dev.LastUsedAt.IsZero() {
					used = tr("最近使用 ") + dev.LastUsedAt.Local().Format("01-02 15:04")
				}
				ui.Textf(c, tr("配对于 %s · %s"), dev.CreatedAt.Local().Format("2006-01-02 15:04"), used).
					FontSize(11).TextColor(t.TextMuted)
			})
			ui.Button(c.Key("remote-revoke-"+dev.ID), tr("移除")).Height(24).Radius(radiusSm).FontSize(11).
				Disabled(a.remoteBusy).OnClick(func() { a.revokeRemoteDevice(dev.ID) })
		})
	}
}

// remoteRelayFields 是中继设置：地址、访问密钥和连接状态。
func (a *app) remoteRelayFields(c *ui.Context, t *ui.Theme) {
	pal := a.dialogPalette()
	st := a.remoteStatus
	// 输入框里是草稿；已保存的地址变了（首次加载或保存成功）就把草稿换成新值。
	if !a.remoteRelaySet || a.remoteRelayFor != st.RelayURL {
		a.remoteRelaySet, a.remoteRelayFor = true, st.RelayURL
		a.remoteRelayURL, a.remoteRelayKey = st.RelayURL, ""
	}

	ui.Field(c, tr("中继地址"), func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.TextInput(c.Key("remote-relay-url"), &a.remoteRelayURL).Placeholder(tr("https://hivetty-relay.你的子域.workers.dev")).FillWidth()
			ui.Text(c, tr("中继部署在你自己的 Cloudflare 账号下（见仓库 relay/ 目录）。手机和这台 Mac 之间端到端加密，中继只转发密文。")).
				FontSize(11).TextColor(t.TextMuted)
		})
	})
	ui.Field(c, tr("访问密钥"), func() {
		hint := tr("可选，对应部署中继时设置的 ACCESS_KEY")
		if st.RelayKeySet {
			hint = tr("已设置，留空表示不修改")
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("remote-relay-key"), &a.remoteRelayKey).Placeholder(hint).Grow(1)
			dirty := strings.TrimSpace(a.remoteRelayURL) != st.RelayURL || strings.TrimSpace(a.remoteRelayKey) != ""
			ui.Button(c.Key("remote-relay-save"), tr("保存中继设置")).Height(26).Radius(radiusSm).FontSize(11).
				Disabled(a.remoteBusy || !dirty).OnClick(a.saveRemoteRelay)
		})
	})

	switch {
	case st.RelayURL == "" || !st.Enabled:
	case st.RelayConnected:
		ui.Text(c, tr("已连接中继")).FontSize(12).TextColor(t.TextMuted)
	case st.RelayError != "":
		ui.Textf(c, tr("中继未连接，正在自动重试：%s"), trDaemon(st.RelayError)).FontSize(12).TextColor(ui.Hex(pal.Warn))
	default:
		ui.Text(c, tr("正在连接中继…")).FontSize(12).TextColor(t.TextMuted)
	}
}
