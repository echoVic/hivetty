package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type testGateway struct {
	g     *Gateway
	store *Store
	fb    *fakeBackend
	base  string // http://127.0.0.1:port
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// startTestGateway 在 127.0.0.1 的随机端口上启动网关（Port 0 表示由系统分配）。
func startTestGateway(t *testing.T) *testGateway {
	t.Helper()
	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	if err := store.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port = true, "127.0.0.1", 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fb := newFakeBackend()
	g := Start(ctx, store, fb, "0.4.0-test")
	waitUntil(t, "网关开始监听", func() bool { return g.Addr() != "" })
	return &testGateway{g: g, store: store, fb: fb, base: "http://" + g.Addr()}
}

func (tg *testGateway) pair(t *testing.T) (deviceID, token string) {
	t.Helper()
	code, _, err := tg.store.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"code": code, "device_name": "测试手机"})
	resp, err := http.Post(tg.base+"/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("配对应成功，实际 %d %s", resp.StatusCode, b)
	}
	var out struct {
		DeviceID string `json:"device_id"`
		Token    string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.DeviceID, out.Token
}

func (tg *testGateway) dial(t *testing.T, header http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return websocket.Dial(ctx, "ws://"+tg.g.Addr()+"/ws", &websocket.DialOptions{HTTPHeader: header})
}

func readMsg(t *testing.T, c *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var msg map[string]any
	if err := wsjson.Read(ctx, c, &msg); err != nil {
		t.Fatalf("读取服务端消息失败: %v", err)
	}
	return msg
}

func writeMsg(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, c, v); err != nil {
		t.Fatalf("发送失败: %v", err)
	}
}

func TestGatewayPairHandshakeRequestAndEvent(t *testing.T) {
	tg := startTestGateway(t)
	deviceID, token := tg.pair(t)
	if deviceID == "" || token == "" {
		t.Fatal("配对应返回设备 ID 与 token")
	}

	c, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.CloseNow()
	writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": token, "features": []string{}})
	ready := readMsg(t, c)
	server, _ := ready["server"].(map[string]any)
	if ready["type"] != "ready" || server["version"] != "0.4.0-test" {
		t.Fatalf("握手应成功: %v", ready)
	}
	if features, _ := ready["features"].([]any); !slices.Contains(features, any(FeatureImages)) {
		t.Fatalf("握手应声明支持图片: %v", ready["features"])
	}

	writeMsg(t, c, map[string]any{"id": 1, "method": "workspaces.list"})
	res := readMsg(t, c)
	list, _ := res["result"].([]any)
	if res["id"] != float64(1) || len(list) != 1 {
		t.Fatalf("应返回工作区列表: %v", res)
	}

	tg.fb.events <- Event{Type: "workspace.changed", Data: WorkspaceSummary{WID: "ws-1", State: "blocked"}}
	push := readMsg(t, c)
	data, _ := push["data"].(map[string]any)
	if push["event"] != "workspace.changed" || data["state"] != "blocked" {
		t.Fatalf("应收到推送: %v", push)
	}
}

func TestGatewayRevokeClosesLiveConnection(t *testing.T) {
	tg := startTestGateway(t)
	deviceID, token := tg.pair(t)
	c, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": token})
	readMsg(t, c)

	if err := tg.store.Revoke(deviceID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var msg map[string]any
	if err := wsjson.Read(ctx, c, &msg); err == nil {
		t.Fatalf("吊销后连接应被关闭，却读到 %v", msg)
	}

	c2, _, err := tg.dial(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.CloseNow()
	writeMsg(t, c2, map[string]any{"type": "hello", "v": 1, "token": token})
	if msg := readMsg(t, c2); msg["code"] != CodeUnauthorized {
		t.Fatalf("吊销后的 token 应被拒绝: %v", msg)
	}
}

func TestGatewayRejectsForeignHostAndOrigin(t *testing.T) {
	tg := startTestGateway(t)

	req, _ := http.NewRequest(http.MethodGet, tg.base+"/", nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("Host 不在允许范围应返回 403，实际 %d", resp.StatusCode)
	}

	code, _, _ := tg.store.NewPairingCode()
	body, _ := json.Marshal(map[string]string{"code": code})
	preq, _ := http.NewRequest(http.MethodPost, tg.base+"/pair", bytes.NewReader(body))
	preq.Header.Set("Origin", "http://evil.example")
	presp, err := http.DefaultClient.Do(preq)
	if err != nil {
		t.Fatal(err)
	}
	presp.Body.Close()
	if presp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨源配对应返回 403，实际 %d", presp.StatusCode)
	}
	if len(tg.store.Snapshot().Devices) != 0 {
		t.Fatal("跨源配对不应产生设备")
	}

	_, wresp, err := tg.dial(t, http.Header{"Origin": []string{"http://evil.example"}})
	if err == nil {
		t.Fatal("跨源 WebSocket 应被拒绝")
	}
	if wresp == nil || wresp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨源 WebSocket 应返回 403，实际 %+v", wresp)
	}

	same, _, err := tg.dial(t, http.Header{"Origin": []string{tg.base}})
	if err != nil {
		t.Fatalf("同源 WebSocket 应被接受: %v", err)
	}
	same.CloseNow()
}

func TestGatewayAllowsConfiguredHostname(t *testing.T) {
	tg := startTestGateway(t)
	if err := tg.store.Update(func(c *Config) error { c.Hostnames = []string{"mac.tailnet.ts.net"}; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"mac.tailnet.ts.net", "MAC.tailnet.ts.net:443"} {
		req, _ := http.NewRequest(http.MethodGet, tg.base+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("白名单里的主机名 %s 应被接受，实际 %d", host, resp.StatusCode)
		}
	}
}

func TestGatewayServesShellWithSecurityHeaders(t *testing.T) {
	tg := startTestGateway(t)
	resp, err := http.Get(tg.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `<script src="app.js"></script>`) {
		t.Fatalf("应返回页面外壳: %d %s", resp.StatusCode, body)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "connect-src 'self' ws://" + tg.g.Addr(), "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP 缺少 %q: %s", want, csp)
		}
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("缺少安全响应头: %v", resp.Header)
	}
}

func TestGatewayRateLimitsPairingAndAuthFailures(t *testing.T) {
	tg := startTestGateway(t)
	post := func() int {
		resp, err := http.Post(tg.base+"/pair", "application/json", strings.NewReader(`{"code":"wrong"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; i < 5; i++ {
		if got := post(); got != http.StatusForbidden {
			t.Fatalf("第 %d 次错误配对应返回 403，实际 %d", i+1, got)
		}
	}
	if got := post(); got != http.StatusTooManyRequests {
		t.Fatalf("每分钟第 6 次配对应返回 429，实际 %d", got)
	}

	for i := 0; i < 10; i++ {
		c, _, err := tg.dial(t, nil)
		if err != nil {
			t.Fatalf("第 %d 次握手前的连接应被接受: %v", i+1, err)
		}
		writeMsg(t, c, map[string]any{"type": "hello", "v": 1, "token": "wrong"})
		readMsg(t, c)
		c.CloseNow()
	}
	_, resp, err := tg.dial(t, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("连续 10 次握手失败后应拒绝新连接，err=%v resp=%+v", err, resp)
	}
}

func TestGatewayRetriesBindAndStopsWhenDisabled(t *testing.T) {
	occupier, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := occupier.Addr().(*net.TCPAddr).Port

	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	_ = store.Update(func(c *Config) error { c.Enabled, c.BindAddr, c.Port = true, "127.0.0.1", port; return nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := newGateway(store, newFakeBackend(), "t")
	g.retryEvery = 40 * time.Millisecond
	go g.run(ctx)

	waitUntil(t, "端口被占用时报告失败原因", func() bool { return g.ListenError() != "" })
	if g.Addr() != "" {
		t.Fatal("绑定失败时不应报告监听地址")
	}
	occupier.Close()
	waitUntil(t, "端口释放后自动恢复", func() bool { return g.Addr() == "127.0.0.1:"+strconv.Itoa(port) })
	if g.ListenError() != "" {
		t.Fatalf("恢复后应清空失败原因: %q", g.ListenError())
	}

	_ = store.Update(func(c *Config) error { c.Enabled = false; return nil })
	g.Apply()
	waitUntil(t, "关闭后停止监听", func() bool { return g.Addr() == "" })
	if _, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 300*time.Millisecond); err == nil {
		t.Fatal("关闭远程访问后端口不应再可连")
	}
}
