package main

import (
	"fmt"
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
	CreateRemotePairing() (client.RemotePairing, error)
	RevokeRemoteDevice(id string) error
}

const remoteLANWarning = "⚠ 同一网络内的其他人可能嗅探到访问凭据和代码，建议使用 Tailscale。"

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
		return "当前运行的 daemon 还不支持远程访问，请重启 daemon 后再试。"
	}
	return action + "失败：" + err.Error()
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
				a.remoteErr = remoteErrText("读取远程访问状态", err)
				return
			}
			a.remoteErr, a.remoteStatus = "", st
		}
	})
}

// saveRemote 保存开关与绑定地址，其余设置保持不变。
func (a *app) saveRemote(enabled bool, bindAddr string) {
	if a.remoteBusy {
		return
	}
	if enabled && bindAddr == "" {
		a.remoteErr = "没有可用的网络地址，请先连接 Tailscale 或 Wi-Fi。"
		return
	}
	a.remoteBusy = true
	req := client.RemoteUpdate{Enabled: enabled, BindAddr: bindAddr, Port: a.remoteStatus.Port, Hostnames: a.remoteStatus.Hostnames}
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.UpdateRemote(req)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText("保存", err)
				return
			}
			a.remoteErr, a.remoteStatus = "", st
			if !st.Enabled {
				a.remotePairing, a.remoteQR, a.remoteQRFor = nil, nil, ""
			}
		}
	})
}

func (a *app) createRemotePairing() {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		p, err := api.CreateRemotePairing()
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText("生成配对码", err)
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
				a.remoteErr = remoteErrText("移除设备", err)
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
		return "局域网"
	default:
		return "其他网络"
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
	pal := a.palette()
	if !a.remoteLoaded && !a.remoteBusy {
		a.loadRemoteStatus()
	}
	st := a.remoteStatus
	choices := remoteAddressChoices(st)

	ui.Column(c).FillWidth().Gap(3).Children(func() {
		ui.Text(c, "远程访问").FontSize(16).FontWeight(uiWeightSemibold)
		ui.Text(c, "在手机浏览器里给 agent 派任务、看状态和改动。手机需要能直接访问到这台 Mac（推荐 Tailscale）。").
			FontSize(12).TextColor(t.TextMuted)
	})

	if a.remoteErr != "" {
		ui.Text(c, a.remoteErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
	}
	if st.ConfigError != "" {
		ui.Text(c, st.ConfigError).FontSize(12).TextColor(ui.Hex(pal.Warn))
	}
	if !a.remoteLoaded {
		ui.Text(c, "正在读取…").FontSize(12).TextColor(t.TextMuted)
		return
	}

	enabled := st.Enabled
	ui.Toggle(c.Key("remote-enabled"), &enabled, "开启远程访问").FontSize(12)
	if enabled != st.Enabled {
		bind := st.BindAddr
		if bind == "" && len(choices) > 0 {
			bind = choices[0].IP
		}
		a.saveRemote(enabled, bind)
	}

	ui.Field(c, "绑定地址", func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			if len(choices) == 0 {
				ui.Text(c, "没有检测到可用的网络地址。").FontSize(12).TextColor(t.TextMuted)
			}
			for _, addr := range choices {
				label := fmt.Sprintf("%s（%s）", addr.IP, remoteKindLabel(addr.Kind))
				if addr.Kind == "missing" {
					label = addr.IP + "（当前不可用）"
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
			ui.Text(c, remoteLANWarning).FontSize(12).TextColor(ui.Hex(pal.Warn))
		}
	}

	if !st.Enabled {
		return
	}
	switch {
	case st.Listening:
		ui.Textf(c, "正在监听 %s", st.ListenAddr).FontSize(12).TextColor(t.TextMuted)
	case st.Error != "":
		ui.Textf(c, "暂时无法监听，每 10 秒自动重试：%s", st.Error).FontSize(12).TextColor(ui.Hex(pal.Warn))
	default:
		ui.Text(c, "正在启动监听…").FontSize(12).TextColor(t.TextMuted)
	}

	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "配对后的设备可以让 agent 在这台 Mac 上执行任何操作，请只配对你自己的设备。").
			FontSize(12).TextColor(t.TextMuted).Grow(1)
		ui.Button(c.Key("remote-pair"), "添加设备").Height(26).Radius(radiusSm).FontSize(11).
			Disabled(a.remoteBusy).OnClick(a.createRemotePairing)
	})

	if p := a.remotePairing; p != nil {
		ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
			if a.remoteQR != nil && a.remoteQRFor == p.URL {
				ui.Image(c, a.remoteQR).Size(168, 168)
			}
			ui.Column(c).Grow(1).Gap(6).Children(func() {
				if left := time.Until(p.ExpiresAt); left > 0 {
					ui.Textf(c, "用手机相机扫码，约 %d 分钟内有效，只能用一次。", int(left.Minutes())+1).FontSize(12)
				} else {
					ui.Text(c, "这个二维码已过期，请重新点「添加设备」。").FontSize(12).TextColor(ui.Hex(pal.Warn))
				}
				ui.Text(c, p.URL).FontSize(11).TextColor(t.TextMuted)
				ui.Button(c.Key("remote-copy"), "复制链接").Height(24).Radius(radiusSm).FontSize(11).OnClick(func() {
					c.WriteClipboardThen(p.URL, func(err error) {
						if err != nil {
							a.notifyErr("复制失败", err)
							return
						}
						a.notify("配对链接已复制")
					})
				})
			})
		})
	}

	ui.Textf(c, "已配对设备 · %d", len(st.Devices)).FontSize(11).FontWeight(uiWeightSemibold).TextColor(t.TextMuted)
	for _, dev := range st.Devices {
		ui.Row(c.Key("remote-dev-" + dev.ID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Gap(1).Children(func() {
				ui.Text(c, dev.Name).FontSize(12)
				used := "尚未使用"
				if !dev.LastUsedAt.IsZero() {
					used = "最近使用 " + dev.LastUsedAt.Local().Format("01-02 15:04")
				}
				ui.Textf(c, "配对于 %s · %s", dev.CreatedAt.Local().Format("2006-01-02 15:04"), used).
					FontSize(11).TextColor(t.TextMuted)
			})
			ui.Button(c.Key("remote-revoke-"+dev.ID), "移除").Height(24).Radius(radiusSm).FontSize(11).
				Disabled(a.remoteBusy).OnClick(func() { a.revokeRemoteDevice(dev.ID) })
		})
	}
}
