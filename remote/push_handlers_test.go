package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakePush struct {
	calls []string
	subs  []PushSubscription
	err   error
}

func (f *fakePush) Register(deviceID string, sub PushSubscription) error {
	f.calls = append(f.calls, "Register "+deviceID)
	f.subs = append(f.subs, sub)
	return f.err
}

func (f *fakePush) Unregister(deviceID string) error {
	f.calls = append(f.calls, "Unregister "+deviceID)
	return f.err
}

func (f *fakePush) Test(_ context.Context, deviceID string) error {
	f.calls = append(f.calls, "Test "+deviceID)
	return f.err
}

func registerParams(t *testing.T, change func(map[string]string)) string {
	t.Helper()
	req, _ := newTestSubscription(t)
	p := map[string]string{
		"endpoint": req.Endpoint, "p256dh": req.P256dh, "auth": req.Auth,
		"vapid_public": req.VAPIDPublic, "vapid_private": req.VAPIDPriv,
	}
	if change != nil {
		change(p)
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// 四个推送相关的方法：设备取自这条连接的握手结果，不取自参数；订阅先校验再交给 PushService。
func TestHandlersPushMethods(t *testing.T) {
	fp := &fakePush{}
	h := &Handlers{Backend: newFakeBackend(), Push: fp}
	if !slices.Contains(h.Features(), FeaturePush) {
		t.Fatalf("握手应声明 %q: %v", FeaturePush, h.Features())
	}
	sess := newSession(Device{ID: "dev-9"})
	ctx := withSession(context.Background(), sess)
	do := func(method, params string) *Error {
		t.Helper()
		_, perr := h.Dispatch(ctx, method, json.RawMessage(params))
		return perr
	}

	good := registerParams(t, func(p map[string]string) { p["device_id"] = "dev-other" })
	if perr := do("push.register", good); perr != nil {
		t.Fatalf("push.register: %v", perr)
	}
	if len(fp.subs) != 1 || fp.calls[0] != "Register dev-9" || fp.subs[0].Endpoint != "https://web.push.apple.com/QGuH3n1fV0" ||
		!strings.Contains(good, fp.subs[0].VAPIDPrivate) || !strings.Contains(good, fp.subs[0].P256dh) || !strings.Contains(good, fp.subs[0].Auth) {
		t.Fatalf("订阅应原样交给 PushService，调用记录: %v", fp.calls)
	}

	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPriv, _ := other.Bytes()
	for name, change := range map[string]func(map[string]string){
		"端点不在白名单":    func(p map[string]string) { p["endpoint"] = "https://example.com/push" },
		"端点不是 https": func(p map[string]string) { p["endpoint"] = "http://web.push.apple.com/x" },
		"p256dh 不是合法的点": func(p map[string]string) {
			p["p256dh"] = b64url.EncodeToString(append([]byte{4}, make([]byte, 64)...))
		},
		"auth 不是 16 字节": func(p map[string]string) { p["auth"] = b64url.EncodeToString(make([]byte, 15)) },
		"签名密钥不成对":       func(p map[string]string) { p["vapid_private"] = b64url.EncodeToString(otherPriv) },
		"缺少签名密钥":        func(p map[string]string) { delete(p, "vapid_private") },
	} {
		if perr := do("push.register", registerParams(t, change)); perr == nil || perr.Code != CodeBadParams {
			t.Errorf("%s：应返回 bad_params，实际 %v", name, perr)
		}
	}
	if len(fp.calls) != 1 {
		t.Fatalf("不合法的订阅不应交给 PushService: %v", fp.calls)
	}

	if perr := do("push.unregister", ``); perr != nil {
		t.Fatalf("push.unregister: %v", perr)
	}
	if perr := do("push.test", ``); perr != nil {
		t.Fatalf("push.test: %v", perr)
	}
	if got := strings.Join(fp.calls[1:], ","); got != "Unregister dev-9,Test dev-9" {
		t.Fatalf("调用不对: %s", got)
	}
	fp.err = errNoSubscription
	if perr := do("push.test", ``); perr == nil || perr.Code != CodeBadParams || perr.Message != "这台设备还没有开启通知" {
		t.Fatalf("没开通知时 push.test 应说明原因: %v", perr)
	}

	sess.touch(time.Now())
	for _, params := range []string{`{}`, `{"visible":null}`, `{"visible":"yes"}`} {
		if perr := do("client.visibility", params); perr == nil || perr.Code != CodeBadParams {
			t.Errorf("client.visibility 应要求布尔值，参数 %s，实际 %v", params, perr)
		}
	}
	if perr := do("client.visibility", `{"visible":true}`); perr != nil || !sess.foreground(time.Now()) {
		t.Fatalf("client.visibility 应记在这条连接上: %v", perr)
	}
	if perr := do("client.visibility", `{"visible":false}`); perr != nil || sess.foreground(time.Now()) {
		t.Fatalf("转到后台后不应算在前台: %v", perr)
	}

	// 不是从 Serve 来的调用没有设备信息。
	if _, perr := h.Dispatch(context.Background(), "push.unregister", nil); perr == nil || perr.Code != CodeInternal {
		t.Fatalf("没有设备信息时应返回 internal: %v", perr)
	}
	// 没接推送的 Handlers 不声明 push，也不认识这些方法。
	plain := &Handlers{Backend: newFakeBackend()}
	if slices.Contains(plain.Features(), FeaturePush) {
		t.Fatalf("没接推送时不应声明 push: %v", plain.Features())
	}
	for _, m := range []string{"push.register", "push.unregister", "push.test", "client.visibility"} {
		if _, perr := plain.Dispatch(ctx, m, nil); perr == nil || perr.Code != CodeUnknownMethod {
			t.Errorf("%s：没接推送时应是未知方法，实际 %v", m, perr)
		}
	}
}

// 网关接上了推送：握手声明 push，手机注册的订阅落到这台设备上。
func TestGatewayRegistersPushOverTheWire(t *testing.T) {
	tg := startTestGateway(t)
	devID, token := tg.pair(t)
	c, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.CloseNow()
	writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": token, "features": []string{}})
	ready := readMsg(t, c)
	if feats, _ := ready["features"].([]any); !slices.Contains(feats, any(FeaturePush)) {
		t.Fatalf("握手应声明 push: %v", ready)
	}
	writeMsg(t, c, map[string]any{"id": 1, "method": "push.register", "params": json.RawMessage(registerParams(t, nil))})
	if resp := readMsg(t, c); resp["error"] != nil {
		t.Fatalf("push.register 应成功: %v", resp)
	}
	for _, d := range tg.store.Snapshot().Devices {
		if d.ID == devID && (d.Push == nil || d.Push.Endpoint != "https://web.push.apple.com/QGuH3n1fV0") {
			t.Fatal("订阅应存到这台设备上")
		}
	}
	writeMsg(t, c, map[string]any{"id": 2, "method": "client.visibility", "params": map[string]bool{"visible": true}})
	readMsg(t, c)
	if !tg.g.reg.foreground(devID, time.Now()) {
		t.Fatal("报告了在前台的连接应让这台设备算在前台")
	}
}
