package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentor/engine"
	"agentor/server"
	"github.com/coder/websocket"
)

func mustJSON(v any) []byte { return server.MustJSON(v) }

func dialWS(t *testing.T, ts *httptest.Server, sid string) *websocket.Conn {
	t.Helper()
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) +
		"/api/v1/sessions/" + sid + "/terminals/agent/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	c.SetReadLimit(8 << 20)
	return c
}

func readReady(t *testing.T, c *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	typ, data, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageText {
		t.Fatalf("期望 ready 文本帧，typ=%v err=%v", typ, err)
	}
	var msg map[string]any
	json.Unmarshal(data, &msg)
	if msg["type"] != "ready" {
		t.Fatalf("期望 type=ready，实际 %v", msg)
	}
}

func newV3TestServer(t *testing.T) (*httptest.Server, *engine.SessionManager) {
	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agents := []engine.Agent{
		{Name: "test-sh", Bin: "sh", Desc: "测试用 sh"},
	}
	sm := engine.NewSessionManager(orch, agents)
	mux := newMux(orch, nil, agents, sm)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, sm
}

// TestWSAttachSh 起一个 sh 会话，WS attach，发 input 命令，验证收到输出。
func TestWSAttachSh(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateSessionRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	c := dialWS(t, ts, s.ID)
	defer c.CloseNow()
	readReady(t, c)
	c.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "echo ws-hello\n",
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if typ == websocket.MessageBinary && strings.Contains(string(data), "ws-hello") {
			return
		}
	}
}

// TestWSReconnectAlive：attach → 断开 → 再 attach，会话仍存活且输入回显。
func TestWSReconnectAlive(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateSessionRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}

	// 第一次 attach
	c1 := dialWS(t, ts, s.ID)
	readReady(t, c1)
	c1.CloseNow()

	// 等一下让 daemon 清理
	time.Sleep(200 * time.Millisecond)

	// 第二次 attach
	c2 := dialWS(t, ts, s.ID)
	defer c2.CloseNow()
	readReady(t, c2)
	c2.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "echo after-reconnect\n",
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		typ, data, err := c2.Read(ctx)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if typ == websocket.MessageBinary && strings.Contains(string(data), "after-reconnect") {
			return
		}
	}
}

// TestWSLargeScrollback：sh 输出 200KB，WS attach 应能完整回放（>64KB）。
func TestWSLargeScrollback(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateSessionRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}
	c := dialWS(t, ts, s.ID)
	defer c.CloseNow()
	readReady(t, c)

	// 发命令生成 200KB 输出
	c.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "head -c 200000 /dev/zero | tr '\\0' x\n",
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var total int
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if typ == websocket.MessageBinary {
			total += len(data)
			// 200KB 输出 ≈ 200000 字符 + 命令回显
			if total > 180000 {
				return
			}
		}
	}
}

// TestWSDualClient：两个客户端同时 attach，A 输入两端都看到，A resize B 收到 echo。
func TestWSDualClient(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateSessionRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}
	cA := dialWS(t, ts, s.ID)
	defer cA.CloseNow()
	readReady(t, cA)

	cB := dialWS(t, ts, s.ID)
	defer cB.CloseNow()
	readReady(t, cB)

	// A 发 resize，B 应收到 resize_echo
	cA.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "resize", "cols": 100, "rows": 40,
	}))

	// A 发 input，两端都应收到 dual-sync 回显
	cA.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "echo dual-sync\n",
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	sawEchoA, sawEchoB, sawResizeEcho := false, false, false
	for !(sawEchoA && sawEchoB && sawResizeEcho) {
		readOne := func(c *websocket.Conn, which string) {
			cctx, ccancel := context.WithTimeout(ctx, 1*time.Second)
			defer ccancel()
			typ, data, err := c.Read(cctx)
			if err != nil {
				return
			}
			s := string(data)
			if strings.Contains(s, "dual-sync") {
				if which == "A" {
					sawEchoA = true
				} else {
					sawEchoB = true
				}
			}
			if typ == websocket.MessageText {
				var msg map[string]any
				json.Unmarshal(data, &msg)
				if msg["type"] == "resize_echo" {
					if msg["cols"].(float64) != 100 || msg["rows"].(float64) != 40 {
						t.Fatalf("resize_echo 尺寸不对: %v", msg)
					}
					sawResizeEcho = true
				}
			}
		}
		readOne(cA, "A")
		readOne(cB, "B")
		select {
		case <-ctx.Done():
			t.Fatalf("超时: echoA=%v echoB=%v resizeEcho=%v", sawEchoA, sawEchoB, sawResizeEcho)
		default:
		}
	}
}
