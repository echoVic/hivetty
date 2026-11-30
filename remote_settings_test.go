package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
)

type fakeRemoteAPI struct {
	status   client.RemoteStatus
	err      error
	updates  []client.RemoteUpdate
	pairings int
	revoked  []string
}

func (f *fakeRemoteAPI) RemoteStatus() (client.RemoteStatus, error) { return f.status, f.err }

func (f *fakeRemoteAPI) UpdateRemote(req client.RemoteUpdate) (client.RemoteStatus, error) {
	f.updates = append(f.updates, req)
	f.status.Enabled, f.status.BindAddr, f.status.Port = req.Enabled, req.BindAddr, req.Port
	f.status.Listening = req.Enabled
	return f.status, nil
}

func (f *fakeRemoteAPI) CreateRemotePairing() (client.RemotePairing, error) {
	f.pairings++
	return client.RemotePairing{URL: "http://100.64.0.1:18090/#pair=CODE&pk=PK", ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
}

func (f *fakeRemoteAPI) RevokeRemoteDevice(id string) error {
	f.revoked = append(f.revoked, id)
	f.status.Devices = nil
	return nil
}

func newRemoteSettingsTester(t *testing.T, api *fakeRemoteAPI) (*app, *ui.Tester) {
	t.Helper()
	a := newTestWorkbench()
	a.remoteAPI = api
	a.fontOpen = true
	a.settingsTab = 2
	tt := ui.NewTester(a.view, 1240, 760)
	tt.Frame() // 首帧触发加载，回调在下一帧生效
	tt.Frame()
	return a, tt
}

func mustClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("点击 %q 失败: %v（当前文字: %v）", label, err, tt.Texts())
	}
	tt.Frame()
	tt.Frame()
}

func TestRemoteSettingsEnablePicksTailscaleAddress(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Port: 18090,
		Addresses: []client.RemoteAddress{
			{IP: "100.64.0.1", Kind: "tailscale"},
			{IP: "192.168.1.5", Kind: "lan"},
		},
	}}
	a, tt := newRemoteSettingsTester(t, api)
	if !tt.HasText("100.64.0.1（Tailscale）") || !tt.HasText("192.168.1.5（局域网）") {
		t.Fatalf("应列出可选地址并标注类型: %v", tt.Texts())
	}
	if tt.HasText("添加设备") {
		t.Fatal("未开启时不应显示添加设备")
	}

	mustClick(t, tt, "开启远程访问")
	if len(api.updates) != 1 || !api.updates[0].Enabled || api.updates[0].BindAddr != "100.64.0.1" || api.updates[0].Port != 18090 {
		t.Fatalf("开启时应默认绑定第一个地址（Tailscale）: %+v", api.updates)
	}
	if !a.remoteStatus.Enabled || !tt.HasText("添加设备") {
		t.Fatalf("开启后应显示添加设备: %v", tt.Texts())
	}
	if tt.HasText("同一网络内的其他人") {
		t.Fatal("绑定 Tailscale 地址时不应显示局域网警告")
	}

	mustClick(t, tt, "192.168.1.5（局域网）")
	if len(api.updates) != 2 || api.updates[1].BindAddr != "192.168.1.5" || !api.updates[1].Enabled {
		t.Fatalf("切换地址应保存并保持开启: %+v", api.updates)
	}
	found := false
	for _, s := range tt.Texts() {
		if strings.Contains(s, "同一网络内的其他人可能嗅探到访问凭据和代码") {
			found = true
		}
	}
	if !found {
		t.Fatalf("绑定局域网地址时应显示警告: %v", tt.Texts())
	}
}

func TestRemoteSettingsPairingAndRevoke(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Enabled: true, BindAddr: "100.64.0.1", Port: 18090, Listening: true, ListenAddr: "100.64.0.1:18090",
		Addresses: []client.RemoteAddress{{IP: "100.64.0.1", Kind: "tailscale"}},
		Devices:   []client.RemoteDevice{{ID: "dev-1", Name: "我的 iPhone", CreatedAt: time.Now()}},
	}}
	a, tt := newRemoteSettingsTester(t, api)
	if !tt.HasText("我的 iPhone") {
		t.Fatalf("应列出已配对设备: %v", tt.Texts())
	}

	mustClick(t, tt, "添加设备")
	if api.pairings != 1 || a.remotePairing == nil {
		t.Fatalf("应生成配对码: pairings=%d", api.pairings)
	}
	if !tt.HasText("http://100.64.0.1:18090/#pair=CODE&pk=PK") {
		t.Fatalf("应显示可复制的配对链接: %v", tt.Texts())
	}
	if a.remoteQR == nil {
		t.Fatal("应生成二维码图片")
	}

	mustClick(t, tt, "移除")
	if len(api.revoked) != 1 || api.revoked[0] != "dev-1" {
		t.Fatalf("应吊销 dev-1: %v", api.revoked)
	}
	if tt.HasText("我的 iPhone") {
		t.Fatal("吊销后设备应从列表消失")
	}
}

func TestRemoteSettingsShowsErrors(t *testing.T) {
	_, old := newRemoteSettingsTester(t, &fakeRemoteAPI{err: errors.New("HTTP 404: 404 page not found")})
	if !old.HasText("当前运行的 daemon 还不支持远程访问，请重启 daemon 后再试。") {
		t.Fatalf("旧 daemon 应给出明确说明: %v", old.Texts())
	}

	_, bound := newRemoteSettingsTester(t, &fakeRemoteAPI{status: client.RemoteStatus{
		Enabled: true, BindAddr: "100.64.0.1", Port: 18090, Error: "listen tcp 100.64.0.1:18090: bind: can't assign requested address",
		Addresses: []client.RemoteAddress{{IP: "192.168.1.5", Kind: "lan"}},
	}})
	if !bound.HasText("100.64.0.1（当前不可用）") {
		t.Fatalf("已保存但暂时不存在的地址仍应显示: %v", bound.Texts())
	}
	found := false
	for _, s := range bound.Texts() {
		if strings.Contains(s, "暂时无法监听") && strings.Contains(s, "can't assign requested address") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应显示监听失败原因: %v", bound.Texts())
	}
}
