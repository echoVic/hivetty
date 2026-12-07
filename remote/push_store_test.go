package remote

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func pairTestDevice(t *testing.T, s *Store, name string) Device {
	t.Helper()
	code, _, err := s.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	dev, _, err := s.Redeem(code, name)
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

func testPushSubscription(endpoint string) *PushSubscription {
	return &PushSubscription{Endpoint: endpoint, P256dh: "p", Auth: "a", VAPIDPublic: "vapid-public-key", VAPIDPrivate: "vapid-private-key"}
}

// 推送订阅跟着设备存在远程访问配置里：重开 daemon 还在，移除设备时一起删掉；
// Snapshot 拿到的是副本，改它不影响配置。
func TestStoreKeepsPushSubscriptions(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	dev := pairTestDevice(t, s, "手机")
	if err := s.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/a")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPush("dev-nope", testPushSubscription("https://web.push.apple.com/a")); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("没有这台设备时应返回 ErrDeviceNotFound，实际 %v", err)
	}
	snap := s.Snapshot()
	if p := snap.Devices[0].Push; p == nil || p.Endpoint != "https://web.push.apple.com/a" || !p.UpdatedAt.Equal(now) {
		t.Fatal("订阅应保存下来并记下时间")
	}
	snap.Devices[0].Push.Endpoint = "changed"
	if s.Snapshot().Devices[0].Push.Endpoint != "https://web.push.apple.com/a" {
		t.Fatal("改 Snapshot 的副本不应影响配置")
	}
	if p := OpenStore(s.path).Snapshot().Devices[0].Push; p == nil || p.VAPIDPrivate != "vapid-private-key" {
		t.Fatal("重新打开配置后订阅应还在")
	}

	// 推送服务说订阅失效时删掉它；但这期间手机已经换了新订阅的，不能误删新的。
	if err := s.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/b")); err != nil {
		t.Fatal(err)
	}
	if err := s.dropPush(dev.ID, "https://web.push.apple.com/a"); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot().Devices[0].Push; p == nil || p.Endpoint != "https://web.push.apple.com/b" {
		t.Fatal("旧端点失效不应删掉新订阅")
	}
	if err := s.dropPush(dev.ID, "https://web.push.apple.com/b"); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot().Devices[0].Push; p != nil {
		t.Fatal("失效的订阅应删掉")
	}

	if err := s.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/c")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPush(dev.ID, nil); err != nil {
		t.Fatal(err)
	}
	if p := s.Snapshot().Devices[0].Push; p != nil {
		t.Fatal("SetPush(nil) 应删掉订阅")
	}
}

// Mac 的设置页要知道哪台设备开了通知，但拿不到订阅的内容。
func TestLocalAPIShowsWhichDevicesGetNotifications(t *testing.T) {
	g, srv := newLocalAPI(t)
	dev := pairTestDevice(t, g.store, "手机")
	pairTestDevice(t, g.store, "平板")
	if err := g.store.SetPush(dev.ID, testPushSubscription("https://web.push.apple.com/secret-endpoint")); err != nil {
		t.Fatal(err)
	}
	var st Status
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/v1/remote", nil, &st); code != http.StatusOK {
		t.Fatalf("GET 状态失败: %d", code)
	}
	if len(st.Devices) != 2 || !st.Devices[0].Push || st.Devices[1].Push {
		t.Fatalf("应标出开了通知的设备: %+v", st.Devices)
	}
	var raw map[string]any
	doJSON(t, http.MethodGet, srv.URL+"/api/v1/remote", nil, &raw)
	if b, _ := json.Marshal(raw); strings.Contains(string(b), "secret-endpoint") || strings.Contains(string(b), "vapid-private-key") {
		t.Fatal("状态里不应出现订阅内容")
	}
}
