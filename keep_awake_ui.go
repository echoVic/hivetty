package main

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// loadKeepAwake 读取「Agent 干活时不让电脑睡眠」的开关。旧 daemon 不支持，读不到就不显示这一项。
func (a *app) loadKeepAwake() {
	if a.skipDial || a.cli == nil {
		return
	}
	go func() {
		st, err := a.cli.KeepAwake()
		a.update(func() {
			if err == nil {
				a.keepAwake = st
			}
		})
	}()
}

func (a *app) setKeepAwake(on bool) {
	go func() {
		st, err := a.cli.SetKeepAwake(on)
		a.update(func() {
			if err != nil {
				a.notifyErr(tr("保存设置失败"), err)
				return
			}
			a.keepAwake = st
		})
	}()
}

func (a *app) keepAwakeSetting() {
	muted := style.TextColor(style.Palette.TextMuted)
	ui.Show(func() bool { a.observe(); return a.keepAwake.Supported }, func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(4), style.Padding(0, 0, 4, 0)).Children(func() {
			on := settingsSignal(func() bool { a.observe(); return a.keepAwake.Enabled })
			ui.Checkbox(on, tr("Agent 干活时不让电脑睡眠")).Key("keep-awake").Style(style.FontSize(12)).
				OnChange(onUI(a, func() { a.setKeepAwake(on.Peek()) }))
			ui.Text(func() string {
				a.observe()
				text := tr("只防闲置睡眠：屏幕照常关，合上盖子还是会睡。Agent 停下后恢复；配对过手机的多等 30 分钟，方便你在手机上接着处理。")
				if a.keepAwake.Active {
					text = tr("现在正在防止睡眠。") + text
				}
				return text
			}).Style(style.FontSize(11), muted, style.Width(style.Fill), style.Padding(0, 0, 0, 24))
		})
	})
}
