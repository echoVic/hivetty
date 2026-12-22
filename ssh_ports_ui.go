package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const maxSSHPortChips = 24

// sshPortsState 是「打开远端端口」弹窗和正在运行的隧道。隧道只在这次运行里有效，退出 Hivetty 就断开。
type sshPortsState struct {
	open       bool
	wid        string
	host       string
	generation int // 弹窗每开一次加一，丢掉上一次迟到的结果
	loading    bool
	connecting bool
	ports      []engine.SSHPort
	input      string
	err        string
	forwards   map[string][]*engine.SSHForward

	// 测试里换成假的。
	list  func(ctx context.Context, host string) ([]engine.SSHPort, error)
	start func(ctx context.Context, host string, port int) (*engine.SSHForward, error)
}

// sidebarPorts 是侧栏显示的本机端口；SSH 工作区显示隧道在本机的端口。
func (a *app) sidebarPorts(s *client.Workspace) []int {
	if !isSSHWorkspace(s) {
		return s.Ports
	}
	var ports []int
	for _, f := range a.sshPorts.forwards[s.ID] {
		ports = append(ports, f.LocalPort)
	}
	return ports
}

func (a *app) openSSHPorts(ws *client.Workspace) {
	st := &a.sshPorts
	st.generation++
	st.open, st.wid, st.host = true, ws.ID, ws.SSHHost
	st.loading, st.connecting, st.ports, st.input, st.err = true, false, nil, "", ""
	list := st.list
	if list == nil {
		list = engine.SSHListeningPorts
	}
	host, gen := ws.SSHHost, st.generation
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ports, err := list(ctx, host)
		a.update(func() {
			if st.generation != gen {
				return
			}
			st.loading, st.ports = false, ports[:min(len(ports), maxSSHPortChips)]
			if err != nil {
				st.err = trErr(err)
			}
		})
	}()
}

// forwardSSHPort 建立隧道（已有的直接复用），再用内嵌网页打开。
func (a *app) forwardSSHPort(port int) {
	st := &a.sshPorts
	wid, host, gen := st.wid, st.host, st.generation
	show := func(f *engine.SSHForward) {
		st.open = false
		a.selectWorkspace(wid)
		a.openWebPreview(fmt.Sprintf("http://127.0.0.1:%d", f.LocalPort))
	}
	if st.connecting {
		return
	}
	for _, f := range st.forwards[wid] {
		if f.RemotePort == port {
			show(f)
			return
		}
	}
	start := st.start
	if start == nil {
		start = engine.StartSSHForward
	}
	st.connecting, st.err = true, ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		f, err := start(ctx, host, port)
		a.update(func() {
			current := st.open && st.generation == gen
			if st.generation == gen {
				st.connecting = false
			}
			if err != nil {
				if current {
					st.err = trErr(err)
				}
				return
			}
			// 等连接时用户取消了弹窗或关了工作区，就不要这条隧道了。
			if !current || a.findWorkspace(wid) == nil {
				go f.Close()
				return
			}
			if st.forwards == nil {
				st.forwards = map[string][]*engine.SSHForward{}
			}
			st.forwards[wid] = append(st.forwards[wid], f)
			go func() {
				<-f.Done
				a.update(func() {
					if a.dropSSHForward(wid, f) {
						a.notify(trf("%s 的端口 %d 已断开", host, port))
					}
				})
			}()
			show(f)
		})
	}()
}

// dropSSHForward 从列表里去掉一条隧道；已经不在时返回 false。
func (a *app) dropSSHForward(wid string, f *engine.SSHForward) bool {
	list := a.sshPorts.forwards[wid]
	i := slices.Index(list, f)
	if i < 0 {
		return false
	}
	a.sshPorts.forwards[wid] = slices.Delete(slices.Clone(list), i, i+1)
	return true
}

func (a *app) stopSSHForward(wid string, f *engine.SSHForward) {
	if a.dropSSHForward(wid, f) {
		go f.Close()
	}
}

func (a *app) stopSSHForwards(wid string) {
	for _, f := range a.sshPorts.forwards[wid] {
		go f.Close()
	}
	delete(a.sshPorts.forwards, wid)
}

func (a *app) submitSSHPort() {
	port, err := strconv.Atoi(strings.TrimSpace(a.sshPorts.input))
	if err != nil || port < 1 || port > 65535 {
		a.sshPorts.err = tr("请输入 1 到 65535 之间的端口")
		return
	}
	a.forwardSSHPort(port)
}

func (a *app) sshPortsModal() {
	st := &a.sshPorts
	open, input, errText := binding(a, &st.open), binding(a, &st.input), binding(a, &st.err)
	closeModal := func() { st.open = false }
	a.trackOverlay(&st.open, func() {})
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 460 })
		ui.Row().Style(style.Width(style.Fill), style.Padding(14, 18, 12, 18), style.Gap(8), style.Align(style.Center), style.BorderColor(style.Palette.Border), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(func() string { a.observe(); return trf("打开 %s 的端口", st.host) }).
				Style(style.FontSize(15), style.FontWeight(style.Weight(uiWeightSemibold)), style.SingleLine(true), style.Grow(1), style.Shrink(1))
			a.formCloseButton("ssh-ports-close", "关闭", "关闭弹窗 (Esc)", closeModal)
		})
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 18, 14, 18), style.Gap(10)).Children(func() {
			ui.Show(func() bool { a.observe(); return st.loading || len(st.ports) == 0 }, func() {
				ui.Text(func() string {
					a.observe()
					if st.loading {
						return tr("正在读取远端端口…")
					}
					return tr("没有找到正在监听的端口，可以直接输入")
				}).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			})
			ui.Show(func() bool { a.observe(); return len(st.ports) > 0 }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(6)).Children(func() {
					ui.For(func() []engine.SSHPort { a.observe(); return st.ports }, func(p engine.SSHPort) int { return p.Port }, func(p engine.SSHPort) {
						label := strconv.Itoa(p.Port)
						if p.Process != "" {
							label += " · " + p.Process
						}
						ui.Button(label).Key("ssh-port-"+strconv.Itoa(p.Port)).Style(style.Height(26), style.Radius(radiusSm), style.FontSize(12), style.FontFeatures("tnum")).
							Disabled(func() bool { a.observe(); return st.connecting }).OnClick(onUI(a, func() { a.forwardSSHPort(p.Port) }))
					})
				})
			})
			reactiveField(a.localeText("其他端口"), func(caption ui.Element) {
				ui.TextInput(input).Placeholder("3000").OnSubmit(onUI(a, a.submitSSHPort)).
					Key("ssh-port-input").AutoFocus().LabelledBy(caption).Style(style.Width(style.Fill))
			})
			ui.Show(func() bool { return errText.Get() != "" }, func() {
				ui.Text(errText).Style(style.FontSize(12), style.TextColor(style.Palette.Danger))
			})
		})
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 18, 12, 18), style.Gap(8), style.Align(style.Center),
			style.Background(func() style.Color { a.observe(); return style.Hex(a.dialogPalette().SidebarBg) }), style.BorderColor(style.Palette.Border), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Text(a.localeText("只有这台 Mac 能访问，退出 Hivetty 后断开")).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.Shrink(1))
			ui.Button(a.localeText("取消")).Key("ssh-ports-cancel").OnClick(onUI(a, closeModal))
			ui.PrimaryButton(func() string {
				a.observe()
				if st.connecting {
					return tr("正在连接…")
				}
				return tr("打开")
			}).Key("ssh-ports-submit").Disabled(func() bool { a.observe(); return st.connecting || strings.TrimSpace(input.Get()) == "" }).OnClick(onUI(a, a.submitSSHPort))
		})
	})
}
