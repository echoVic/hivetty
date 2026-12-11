package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"

	"github.com/egoist/mygo/ui"
)

var testNativeUpdaterOnce sync.Once

func ensureTestNativeUpdater() {
	testNativeUpdaterOnce.Do(func() {
		mygo.Use(updater.New(updaterOptions()))
	})
}

type stubUpdateBackend struct {
	checkCount   int
	installed    func()
	installedOff int
}

func (b *stubUpdateBackend) Enabled() bool              { return true }
func (b *stubUpdateBackend) CheckForUpdates()           { b.checkCount++ }
func (b *stubUpdateBackend) AutomaticChecks() bool      { return true }
func (b *stubUpdateBackend) AutomaticDownloads() bool   { return false }
func (b *stubUpdateBackend) SetAutomaticChecks(bool)    {}
func (b *stubUpdateBackend) SetAutomaticDownloads(bool) {}
func (b *stubUpdateBackend) LastCheck() time.Time       { return time.Time{} }
func (b *stubUpdateBackend) OnChange(func()) func()     { return func() {} }
func (b *stubUpdateBackend) OnInstalled(fn func()) func() {
	b.installed = fn
	return func() {
		b.installedOff++
		b.installed = nil
	}
}

type fakeUpdateBackend struct {
	nativeUpdateBackend
	checkCount int
	changed    func()
	offCount   int
}

func (b *fakeUpdateBackend) Enabled() bool    { return true }
func (b *fakeUpdateBackend) CheckForUpdates() { b.checkCount++ }
func (b *fakeUpdateBackend) OnChange(fn func()) func() {
	b.changed = fn
	return func() {
		b.offCount++
		b.changed = nil
	}
}

func TestUpdaterOptionsValidAndNativePluginBuilds(t *testing.T) {
	opts := updaterOptions()
	if opts.Interval != 4*time.Hour {
		t.Fatalf("期望 4h 检查间隔，实际 %v", opts.Interval)
	}
	if opts.Language != "" {
		t.Fatalf("更新窗口的语言应跟随应用（留空），实际 %q", opts.Language)
	}
	if s, ok := opts.Strings["zh-Hans"]; !ok || s.MenuItem != "检查更新…" {
		t.Fatalf("zh-Hans 本地化文案缺失: %+v", opts.Strings)
	}
	_ = updater.New(opts)
}

func TestApplicationVersionAndCommandPaletteCheckUpdates(t *testing.T) {
	old := mygo.App.Version()
	mygo.App.SetVersion("9.8.7")
	t.Cleanup(func() { mygo.App.SetVersion(old) })
	if got := applicationVersion(); got != "9.8.7" {
		t.Fatalf("期望读取打包版本号 9.8.7，实际 %q", got)
	}

	config, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var release struct{ Version string }
	if err := json.Unmarshal(config, &release); err != nil || release.Version == "" {
		t.Fatalf("mygo.json 版本号无效: %q (%v)", release.Version, err)
	}
	mygo.App.SetVersion("dev")
	if got := applicationVersion(); got != release.Version {
		t.Fatalf("期望 dev 回退读取 mygo.json 版本号 %q，实际 %q", release.Version, got)
	}

	a := newTestWorkbench()
	b := &stubUpdateBackend{}
	a.attachUpdater(b)
	t.Cleanup(a.detachUpdater)

	items := a.paletteItems("检查更新")
	var found *paletteItem
	for i := range items {
		if items[i].id == "cmd-check-updates" {
			found = &items[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("命令面板缺少检查更新条目: %+v", items)
	}
	found.run()
	if b.checkCount != 1 {
		t.Fatalf("点击命令面板检查更新未触发 CheckForUpdates: got %d", b.checkCount)
	}
}

// 后台自动装好更新后，要自己弹出「更新已安装，立即重新启动」，不能等用户去点「检查更新…」。
func TestBackgroundInstallShowsRelaunchWindow(t *testing.T) {
	a := newTestWorkbench()
	b := &stubUpdateBackend{}
	a.attachUpdater(b)
	t.Cleanup(a.detachUpdater)
	if b.installed == nil {
		t.Fatal("没有订阅更新装好的通知")
	}
	b.installed()
	if b.checkCount != 1 {
		t.Fatalf("更新装好后应发起一次检查，让更新窗口提示重新启动；实际检查了 %d 次", b.checkCount)
	}

	// 窗口关了、解绑之后，迟到的通知不再弹窗
	stale := b.installed
	a.winClosed = true
	a.detachUpdater()
	if b.installedOff != 1 {
		t.Fatalf("解绑时应取消订阅一次，实际 %d 次", b.installedOff)
	}
	stale()
	if b.checkCount != 1 {
		t.Fatalf("解绑后不应再发起检查，实际检查了 %d 次", b.checkCount)
	}
}

func TestFontModalUpdaterActionsAndSafeDetach(t *testing.T) {
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	ensureTestNativeUpdater()

	a := newTestWorkbench()
	a.fontOpen = true
	b := &fakeUpdateBackend{}
	a.attachUpdater(b)
	t.Cleanup(a.detachUpdater)

	tt := ui.NewTester(a.view, 1240, 960) // 够高，设置页底部的更新选项不用滚动就能点到
	if !a.updatePrefs.automaticChecks || a.updatePrefs.automaticDownloads {
		t.Fatalf("默认应开启自动检查且关闭自动下载: %+v", a.updatePrefs)
	}

	tt.Click("检查更新…")
	if b.checkCount != 1 {
		t.Fatalf("期望点击检查更新按钮触发 CheckForUpdates，实际 %d", b.checkCount)
	}

	tt.Click("自动检查更新")
	tt.Click("自动下载并安装")
	if updater.AutomaticDownloads() {
		t.Fatal("自动检查关闭时不应允许启用自动下载并安装")
	}

	tt.Click("自动检查更新")
	tt.Click("自动下载并安装")
	data, err := os.ReadFile(filepath.Join(dir, "updater.json"))
	if err != nil {
		t.Fatalf("读取 updater.json 失败: %v", err)
	}
	var saved struct {
		Checks    *bool `json:"automaticChecks"`
		Downloads bool  `json:"automaticDownloads"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("解析 updater.json 失败: %v", err)
	}
	if saved.Checks == nil || !*saved.Checks || !saved.Downloads {
		t.Fatalf("updater 偏好未持久化: %s", data)
	}

	// 外部更新窗口修改偏好时通过 OnChange 刷新 UI 状态
	updater.SetAutomaticDownloads(false)
	updater.SetAutomaticChecks(false)
	b.changed()
	tt.Frame()
	if a.updatePrefs.automaticDownloads || a.updatePrefs.automaticChecks {
		t.Fatalf("外部偏好变更未同步刷新: %+v", a.updatePrefs)
	}

	// 关闭窗口并解绑后，延迟回调和检查调用均应被忽略
	stale := b.changed
	a.winClosed = true
	a.detachUpdater()
	a.detachUpdater()
	updater.SetAutomaticChecks(true)
	stale()
	a.checkForUpdates()
	if b.offCount != 1 || a.updatePrefs.automaticChecks || b.checkCount != 1 {
		t.Fatalf("窗口关闭后解绑不安全: off=%d prefs=%+v checks=%d", b.offCount, a.updatePrefs, b.checkCount)
	}
}
