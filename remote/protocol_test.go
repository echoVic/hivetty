package remote

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

type echoDispatcher struct{}

func (echoDispatcher) Dispatch(_ context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case "echo":
		return map[string]string{"got": string(params)}, nil
	case "empty":
		return nil, nil
	default:
		return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法"}
	}
}

// testToken 是测试里唯一合法的设备 token。
const testToken = "valid-for-tests"

func testAuth(token string) (Device, bool) {
	if token == testToken {
		return Device{ID: "dev-1", Name: "测试机"}, true
	}
	return Device{}, false
}

// startServe 启动协议循环，返回连接与结束信号。
func startServe(t *testing.T, c *memConn, o ServeOptions) <-chan error {
	t.Helper()
	if o.Auth == nil {
		o.Auth = testAuth
	}
	if o.Dispatcher == nil {
		o.Dispatcher = echoDispatcher{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, c, o) }()
	return done
}

func hello(c *memConn, t *testing.T) map[string]any {
	t.Helper()
	c.send(t, map[string]any{"type": "hello", "v": 1, "token": testToken, "features": []string{}})
	return c.recv(t)
}

func TestServeSendsNothingBeforeHelloAndTimesOut(t *testing.T) {
	c := newMemConn(16)
	done := startServe(t, c, ServeOptions{HelloTimeout: 150 * time.Millisecond})
	c.expectSilence(t, 80*time.Millisecond)
	c.waitClosed(t, time.Second)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("握手超时应返回错误")
		}
	case <-time.After(time.Second):
		t.Fatal("Serve 应在握手超时后返回")
	}
}

func TestServeRejectsWrongTokenAndVersion(t *testing.T) {
	var results []bool
	var mu sync.Mutex
	record := func(ok bool) { mu.Lock(); results = append(results, ok); mu.Unlock() }

	bad := newMemConn(16)
	startServe(t, bad, ServeOptions{OnAuthResult: record})
	bad.send(t, map[string]any{"type": "hello", "v": 1, "token": "nope"})
	if msg := bad.recv(t); msg["type"] != "error" || msg["code"] != CodeUnauthorized {
		t.Fatalf("错误 token 应返回 unauthorized: %v", msg)
	}
	bad.waitClosed(t, time.Second)

	old := newMemConn(16)
	startServe(t, old, ServeOptions{OnAuthResult: record})
	old.send(t, map[string]any{"type": "hello", "v": 99, "token": testToken})
	msg := old.recv(t)
	if msg["code"] != CodeVersionUnsupported || msg["min"] != float64(1) || msg["max"] != float64(1) {
		t.Fatalf("版本不支持应返回 version_unsupported 及范围: %v", msg)
	}
	old.waitClosed(t, time.Second)

	notHello := newMemConn(16)
	startServe(t, notHello, ServeOptions{})
	notHello.send(t, map[string]any{"id": 1, "method": "echo"})
	if msg := notHello.recv(t); msg["code"] != CodeUnauthorized {
		t.Fatalf("第一条消息不是 hello 应被拒绝: %v", msg)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(results) != 1 || results[0] {
		t.Fatalf("只有 token 校验失败才应上报一次失败: %v", results)
	}
}

func TestServeHandshakeThenRequestsAndEvents(t *testing.T) {
	events := make(chan Event, 4)
	c := newMemConn(64)
	startServe(t, c, ServeOptions{
		ServerVersion: "0.4.0",
		ServerName:    "家里的 Mac mini",
		Subscribe:     func() (<-chan Event, func()) { return events, func() {} },
	})
	ready := hello(c, t)
	server, _ := ready["server"].(map[string]any)
	if ready["type"] != "ready" || ready["v"] != float64(1) || server["version"] != "0.4.0" {
		t.Fatalf("握手成功应返回 ready: %v", ready)
	}
	// 手机靠这个名字区分配对过的多台 Mac。
	if server["name"] != "家里的 Mac mini" {
		t.Fatalf("ready 应带上这台 Mac 的名字: %v", server)
	}
	if _, ok := ready["features"].([]any); !ok {
		t.Fatalf("ready 应带 features 数组: %v", ready)
	}

	c.send(t, map[string]any{"id": 7, "method": "echo", "params": map[string]string{"a": "b"}})
	res := c.recv(t)
	result, _ := res["result"].(map[string]any)
	if res["id"] != float64(7) || !strings.Contains(result["got"].(string), `"a":"b"`) {
		t.Fatalf("应返回对应 id 的结果: %v", res)
	}

	c.send(t, map[string]any{"id": 8, "method": "empty"})
	if res := c.recv(t); res["id"] != float64(8) || res["result"] == nil || res["error"] != nil {
		t.Fatalf("空结果也应带 result 字段: %v", res)
	}

	c.send(t, map[string]any{"id": 9, "method": "nope"})
	errRes := c.recv(t)
	errObj, _ := errRes["error"].(map[string]any)
	if errRes["id"] != float64(9) || errObj["code"] != CodeUnknownMethod {
		t.Fatalf("未知方法应返回 unknown_method: %v", errRes)
	}

	events <- Event{Type: "workspace.changed", Data: map[string]string{"wid": "ws-1"}}
	push := c.recv(t)
	data, _ := push["data"].(map[string]any)
	if push["event"] != "workspace.changed" || data["wid"] != "ws-1" {
		t.Fatalf("应推送事件: %v", push)
	}
}

func TestServeLimitsRequestSizeAndRate(t *testing.T) {
	c := newMemConn(256)
	startServe(t, c, ServeOptions{})
	hello(c, t)

	c.send(t, map[string]any{"id": 1, "method": "echo", "params": map[string]string{"blob": strings.Repeat("x", 70<<10)}})
	big := c.recv(t)
	if e, _ := big["error"].(map[string]any); e["code"] != CodeTooLarge {
		t.Fatalf("超过 64 KB 的参数应返回 too_large: %v", big)
	}

	for i := 0; i < 40; i++ {
		c.send(t, map[string]any{"id": 100 + i, "method": "empty"})
	}
	limited := false
	for i := 0; i < 40; i++ {
		if e, _ := c.recv(t)["error"].(map[string]any); e != nil && e["code"] == CodeRateLimited {
			limited = true
		}
	}
	if !limited {
		t.Fatal("一秒内超过 20 个请求应有 rate_limited")
	}
}

func TestServeClosesOnRevokeAndSlowClient(t *testing.T) {
	var closeConn func()
	var unregistered bool
	c := newMemConn(16)
	done := startServe(t, c, ServeOptions{
		OnAuthed: func(sess *Session, cc func()) func() {
			if sess.Device.ID != "dev-1" {
				t.Errorf("应把通过校验的设备交给 OnAuthed，实际设备 ID %q", sess.Device.ID)
			}
			closeConn = cc
			return func() { unregistered = true }
		},
	})
	hello(c, t)
	closeConn()
	c.waitClosed(t, time.Second)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("吊销后 Serve 应返回")
	}
	if !unregistered {
		t.Fatal("Serve 返回前应注销连接")
	}

	// 慢客户端：只握手、之后不再读取，事件积压超过发送队列上限后应被断开。
	events := make(chan Event, 1024)
	slow := newMemConn(1)
	startServe(t, slow, ServeOptions{Subscribe: func() (<-chan Event, func()) { return events, func() {} }})
	hello(slow, t)
	for i := 0; i < 600; i++ {
		events <- Event{Type: "workspace.changed", Data: i}
	}
	slow.waitClosed(t, 3*time.Second)
}
