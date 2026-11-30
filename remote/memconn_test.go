package remote

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

// memConn 是 Conn 的内存实现：证明协议层不依赖 WebSocket，以后换成中继连接也能复用。
type memConn struct {
	in     chan []byte
	out    chan []byte
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	reason string
}

func newMemConn(outBuf int) *memConn {
	return &memConn{in: make(chan []byte, 1024), out: make(chan []byte, outBuf), closed: make(chan struct{})}
}

func (m *memConn) ReadJSON(ctx context.Context, v any) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return io.EOF
	case b := <-m.in:
		return json.Unmarshal(b, v)
	}
}

func (m *memConn) WriteJSON(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	select {
	case m.out <- b:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return io.ErrClosedPipe
	}
}

func (m *memConn) Close(reason string) error {
	m.once.Do(func() {
		m.mu.Lock()
		m.reason = reason
		m.mu.Unlock()
		close(m.closed)
	})
	return nil
}

func (m *memConn) send(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	m.in <- b
}

func (m *memConn) recv(t *testing.T) map[string]any {
	t.Helper()
	select {
	case b := <-m.out:
		var msg map[string]any
		if err := json.Unmarshal(b, &msg); err != nil {
			t.Fatalf("服务端发来的不是 JSON 对象: %s", b)
		}
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("等待服务端消息超时")
		return nil
	}
}

func (m *memConn) expectSilence(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case b := <-m.out:
		t.Fatalf("此时服务端不应发送任何数据，却收到 %s", b)
	case <-time.After(d):
	}
}

func (m *memConn) waitClosed(t *testing.T, d time.Duration) string {
	t.Helper()
	select {
	case <-m.closed:
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.reason
	case <-time.After(d):
		t.Fatal("连接应被服务端关闭")
		return ""
	}
}
