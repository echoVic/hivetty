package main

import (
	_ "embed"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
)

// 仅解析 version 字段，避免把任何配置暴露到运行时逻辑之外。
//
//go:embed mygo.json
var embeddedAppConfig []byte

func applicationVersion() string {
	if v := strings.TrimSpace(mygo.App.Version()); v != "" && v != "unknown" && v != "dev" {
		return v
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(embeddedAppConfig, &cfg) == nil && strings.TrimSpace(cfg.Version) != "" {
		return strings.TrimSpace(cfg.Version)
	}
	return "dev"
}

type updatePreferences struct {
	enabled            bool
	automaticChecks    bool
	automaticDownloads bool
	lastCheck          time.Time
}

// updateBackend 让 UI 层可脱离原生事件循环进行测试，同时由 MyGo 原生更新器负责网络、签名与安装。
type updateBackend interface {
	Enabled() bool
	CheckForUpdates()
	AutomaticChecks() bool
	AutomaticDownloads() bool
	SetAutomaticChecks(bool)
	SetAutomaticDownloads(bool)
	LastCheck() time.Time
	OnChange(func()) func()
	OnInstalled(func()) func()
}

type nativeUpdateBackend struct{}

func (nativeUpdateBackend) Enabled() bool                 { return mygo.Updater.Enabled() }
func (nativeUpdateBackend) CheckForUpdates()              { updater.CheckForUpdates() }
func (nativeUpdateBackend) AutomaticChecks() bool         { return updater.AutomaticChecks() }
func (nativeUpdateBackend) AutomaticDownloads() bool      { return updater.AutomaticDownloads() }
func (nativeUpdateBackend) SetAutomaticChecks(on bool)    { updater.SetAutomaticChecks(on) }
func (nativeUpdateBackend) SetAutomaticDownloads(on bool) { updater.SetAutomaticDownloads(on) }
func (nativeUpdateBackend) LastCheck() time.Time          { return updater.LastCheck() }
func (nativeUpdateBackend) OnChange(fn func()) func()     { return updater.OnChange(fn) }
func (nativeUpdateBackend) OnInstalled(fn func()) func()  { return updater.OnInstalled(fn) }

func configureNativeUpdater() {
	mygo.Use(updater.New(updaterOptions()))
	// 不跟着窗口走：窗口关了应用还在，后台照样会装更新。
	updater.OnInstalled(func() {
		if err := holdBundleSwap(bundleSwapDelay); err != nil {
			log.Printf("hivetty: 推迟不了换包，退出时终端会话可能被系统结束: %v", err)
		}
	})
}

func updaterMenuItem() *mygo.MenuItem {
	return updater.MenuItem()
}

// updaterOptions 给更新窗口和「检查更新…」菜单项配上中文和英文。用哪种由更新插件按应用当前的语言
// （App.Locale）选，所以设置里换了语言后，下一次打开的窗口和重建的菜单都跟着换。
func updaterOptions() updater.Options {
	return updater.Options{
		Interval: 4 * time.Hour,
		Strings: map[string]updater.Strings{
			"zh-Hans": updaterStrings(func(s string) string { return s }),
			"en":      updaterStrings(englishText),
		},
	}
}

// updaterStrings 用 tr 把更新窗口的文字换成一种语言。参数叫 tr，i18n_test 才认得出这些是界面文字、检查它们都有译文。
func updaterStrings(tr func(string) string) updater.Strings {
	return updater.Strings{
		Title:              tr("Hivetty 软件更新"),
		MenuItem:           tr("检查更新…"),
		Checking:           tr("正在检查更新…"),
		Cancel:             tr("取消"),
		OK:                 tr("知道了"),
		UpToDate:           tr("已是最新版本"),
		UpToDateMessage:    tr("%[1]s %[2]s 是目前可用的最新版本。"),
		Unavailable:        tr("当前无法自动更新"),
		UnavailableMessage: tr("%[1]s 无法在当前安装目录自行更新。请安装到有写入权限的位置；通过软件包管理器安装的应用，请使用该管理器更新。"),
		DevelopmentBuild:   tr("开发构建不支持更新，请使用正式安装的 Hivetty。"),
		Error:              tr("更新出错"),
		CheckError:         tr("检查更新失败，请检查网络后重试。"),
		InstallError:       tr("安装更新失败，请确认安装目录的写入权限后重试。"),
		Available:          tr("%[1]s 有新版本"),
		AvailableMessage:   tr("%[1]s %[2]s 已发布，当前版本为 %[3]s。是否安装更新？"),
		ReleaseNotes:       tr("更新说明"),
		AutomaticDownloads: tr("以后自动下载并安装更新（由我选择开启）"),
		Skip:               tr("跳过此版本"),
		RemindLater:        tr("稍后提醒"),
		Install:            tr("安装更新"),
		Downloading:        tr("正在下载更新…"),
		Progress:           "%[1]s / %[2]s",
		Megabytes:          "%s MB",
		Installing:         tr("正在安装更新…"),
		Ready:              tr("更新已安装"),
		ReadyMessage:       tr("%[1]s %[2]s 将在下次启动时生效，也可以现在重新启动。"),
		Later:              tr("稍后启动"),
		Relaunch:           tr("立即重新启动"),
	}
}

func (a *app) refreshUpdatePreferences() {
	if a.appUpdater == nil {
		return
	}
	a.updatePrefs = updatePreferences{
		enabled:            a.appUpdater.Enabled(),
		automaticChecks:    a.appUpdater.AutomaticChecks(),
		automaticDownloads: a.appUpdater.AutomaticDownloads(),
		lastCheck:          a.appUpdater.LastCheck(),
	}
}

func (a *app) attachUpdater(b updateBackend) {
	a.detachUpdater()
	a.appUpdater = b
	a.refreshUpdatePreferences()
	sub := a.updateSub
	offChange := b.OnChange(func() {
		if a.winClosed || a.updateSub != sub {
			return
		}
		a.update(func() {
			if a.winClosed || a.updateSub != sub {
				return
			}
			a.refreshUpdatePreferences()
		})
	})
	// 开了「自动下载并安装」时，更新插件在后台装好新版本后不开窗口，只把它记下来，
	// 等用户去点「检查更新…」才弹出「更新已安装，立即重新启动」。这里装好就替用户发起一次检查，
	// 让那个窗口自己弹出来。用户在更新窗口里点了安装的，窗口本来就开着，这一下只是把它带到前面。
	offInstalled := b.OnInstalled(func() {
		if a.winClosed || a.updateSub != sub {
			return
		}
		a.checkForUpdates()
	})
	a.updateOff = func() {
		offChange()
		offInstalled()
	}
}

func (a *app) detachUpdater() {
	a.updateSub++
	if a.updateOff != nil {
		a.updateOff()
		a.updateOff = nil
	}
	a.appUpdater = nil
}

func (a *app) checkForUpdates() {
	if a.winClosed {
		return
	}
	if a.appUpdater != nil {
		a.appUpdater.CheckForUpdates()
		return
	}
	if !a.skipDial {
		updater.CheckForUpdates()
	}
}

func (a *app) setAutomaticChecks(on bool) {
	if a.appUpdater == nil || a.winClosed || !a.updatePrefs.enabled {
		return
	}
	a.appUpdater.SetAutomaticChecks(on)
	a.refreshUpdatePreferences()
}

func (a *app) setAutomaticDownloads(on bool) {
	if a.appUpdater == nil || a.winClosed || !a.updatePrefs.enabled || !a.updatePrefs.automaticChecks {
		return
	}
	a.appUpdater.SetAutomaticDownloads(on)
	a.refreshUpdatePreferences()
}
