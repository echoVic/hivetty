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
	vias     []string
	revoked  []string
}

func (f *fakeRemoteAPI) RemoteStatus() (client.RemoteStatus, error) { return f.status, f.err }

func (f *fakeRemoteAPI) UpdateRemote(req client.RemoteUpdate) (client.RemoteStatus, error) {
	f.updates = append(f.updates, req)
	f.status.Enabled, f.status.BindAddr, f.status.Port = req.Enabled, req.BindAddr, req.Port
	f.status.Listening = req.Enabled && req.BindAddr != ""
	if req.RelayURL != nil {
		f.status.RelayURL = *req.RelayURL
	}
	if req.RelayKey != nil {
		f.status.RelayKeySet = *req.RelayKey != ""
	}
	return f.status, nil
}

func (f *fakeRemoteAPI) CreateRemotePairing(via string) (client.RemotePairing, error) {
	f.pairings++
	f.vias = append(f.vias, via)
	link := "http://100.64.0.1:18090/#pair=CODE&pk=PK"
	if via == client.RemoteViaRelay {
		link = f.status.RelayURL + "/#pair=CODE&pk=PK&room=ROOM"
	}
	return client.RemotePairing{URL: link, ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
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
	// 窗口要够高：这一页在矮窗口里会在弹窗内滚动，滚出可视区的按钮点不到。
	tt := ui.NewTester(a.view, 1240, 1100)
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

func TestRemoteSettingsRelayOnly(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Port:      18090,
		Addresses: []client.RemoteAddress{{IP: "192.168.1.5", Kind: "lan"}},
	}}
	a, tt := newRemoteSettingsTester(t, api)
	if tt.HasText("不直连，只用中继") {
		t.Fatal("没配置中继时不应出现「只用中继」选项")
	}

	a.remoteRelayURL, a.remoteRelayKey = " https://relay.example.dev ", "k1"
	tt.Frame()
	mustClick(t, tt, "保存中继设置")
	if len(api.updates) != 1 {
		t.Fatalf("应保存一次，实际 %+v", api.updates)
	}
	up := api.updates[0]
	if up.RelayURL == nil || *up.RelayURL != "https://relay.example.dev" || up.RelayKey == nil || *up.RelayKey != "k1" || up.Enabled {
		t.Fatalf("应保存中继地址和密钥，且不改动开关: %+v", up)
	}
	if a.remoteRelayKey != "" {
		t.Fatal("保存后密钥输入框应清空，不把密钥留在界面上")
	}

	// 配了中继之后开启：不再自动挑一个局域网地址去监听。
	mustClick(t, tt, "开启远程访问")
	up = api.updates[1]
	if !up.Enabled || up.BindAddr != "" || up.RelayURL != nil {
		t.Fatalf("有中继时开启应保持不直连，且不动中继设置: %+v", up)
	}
	if !tt.HasText("不直连，只用中继") || !tt.HasText("正在连接中继…") {
		t.Fatalf("应显示只用中继的选项和连接状态: %v", tt.Texts())
	}
	if tt.HasText("同一网络内的其他人") {
		t.Fatal("只用中继时不应显示局域网警告")
	}

	// 只有中继这一条路时，只有一个「添加设备」，生成的是中继链接。
	mustClick(t, tt, "添加设备")
	if len(api.vias) != 1 || api.vias[0] != client.RemoteViaRelay {
		t.Fatalf("应生成中继配对链接: %v", api.vias)
	}
	if !tt.HasText("https://relay.example.dev/#pair=CODE&pk=PK&room=ROOM") {
		t.Fatalf("应显示中继配对链接: %v", tt.Texts())
	}

	// 状态没就绪时定时刷新；连上之后显示出来。
	api.status.RelayConnected = true
	tt.Advance(remotePollEvery + time.Second)
	tt.Frame()
	if !tt.HasText("已连接中继") {
		t.Fatalf("中继连上后应自动刷新出状态: %v", tt.Texts())
	}

	// 清空中继地址：它是唯一的通路，远程访问随之关闭，密钥一并清掉。
	a.remoteRelayURL = ""
	tt.Frame()
	mustClick(t, tt, "保存中继设置")
	up = api.updates[len(api.updates)-1]
	if up.Enabled || up.RelayURL == nil || *up.RelayURL != "" || up.RelayKey == nil || *up.RelayKey != "" {
		t.Fatalf("清空中继应关闭远程访问并清掉密钥: %+v", up)
	}
}

func TestRemoteSettingsDirectAndRelayOfferBothPairings(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Enabled: true, BindAddr: "100.64.0.1", Port: 18090, Listening: true, ListenAddr: "100.64.0.1:18090",
		Addresses: []client.RemoteAddress{{IP: "100.64.0.1", Kind: "tailscale"}},
		RelayURL:  "https://relay.example.dev", RelayKeySet: true, RelayError: "连不上中继：timeout",
	}}
	_, tt := newRemoteSettingsTester(t, api)
	found := false
	for _, s := range tt.Texts() {
		if strings.Contains(s, "中继未连接") && strings.Contains(s, "timeout") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应显示中继连接失败的原因: %v", tt.Texts())
	}
	mustClick(t, tt, "添加设备（中继）")
	mustClick(t, tt, "添加设备（直连）")
	if len(api.vias) != 2 || api.vias[0] != client.RemoteViaRelay || api.vias[1] != client.RemoteViaDirect {
		t.Fatalf("两种配对方式都应可用: %v", api.vias)
	}

	mustClick(t, tt, "不直连，只用中继")
	if up := api.updates[len(api.updates)-1]; up.BindAddr != "" || !up.Enabled || up.RelayURL != nil {
		t.Fatalf("选「只用中继」应去掉绑定地址并保持开启: %+v", up)
	}
}

// 配对链接是按保存时的地址生成的：地址一改，屏幕上的旧二维码就指向错的地方，不能再留着。
func TestRemoteSettingsDropsPairingWhenItsAddressChanges(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{
		Enabled: true, Port: 18090,
		Addresses: []client.RemoteAddress{{IP: "100.64.0.1", Kind: "tailscale"}},
		RelayURL:  "https://old-relay.example.dev", RelayConnected: true,
	}}
	a, tt := newRemoteSettingsTester(t, api)

	mustClick(t, tt, "添加设备")
	if !tt.HasText("https://old-relay.example.dev/#pair=CODE&pk=PK&room=ROOM") {
		t.Fatalf("应显示旧中继的配对链接: %v", tt.Texts())
	}

	// 只改访问密钥：链接里没有密钥，二维码照样能用。
	a.remoteRelayKey = "k2"
	tt.Frame()
	mustClick(t, tt, "保存中继设置")
	if a.remotePairing == nil || !tt.HasText("https://old-relay.example.dev/#pair=CODE&pk=PK&room=ROOM") {
		t.Fatalf("只改密钥不应清掉配对二维码: %v", tt.Texts())
	}

	a.remoteRelayURL = "https://relay.example.dev"
	tt.Frame()
	mustClick(t, tt, "保存中继设置")
	if a.remotePairing != nil || a.remoteQR != nil || tt.HasText("https://old-relay.example.dev/#pair=CODE&pk=PK&room=ROOM") {
		t.Fatalf("中继地址改了之后应清掉旧的配对二维码: %v", tt.Texts())
	}
	mustClick(t, tt, "添加设备")
	if !tt.HasText("https://relay.example.dev/#pair=CODE&pk=PK&room=ROOM") {
		t.Fatalf("重新添加应使用新的中继地址: %v", tt.Texts())
	}

	// 直连地址改了也一样。
	mustClick(t, tt, "100.64.0.1（Tailscale）")
	if up := api.updates[len(api.updates)-1]; up.BindAddr != "100.64.0.1" {
		t.Fatalf("应保存新的绑定地址: %+v", up)
	}
	if a.remotePairing != nil {
		t.Fatalf("绑定地址改了之后应清掉旧的配对二维码: %v", tt.Texts())
	}
}
