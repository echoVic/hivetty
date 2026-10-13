package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// wsConn 是基于 coder/websocket 的 MyGo terminal.Conn 实现。
type wsConn struct {
	mu     sync.Mutex
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	readBuf []byte
	readErr error
	wake    chan struct{}

	writeMu sync.Mutex
}

func newWSConn(base, sid string) (*wsConn, error) {
	if !strings.HasPrefix(base, "http") {
		base = "http://" + base
	}
	wsURL := strings.Replace(base, "http://", "ws://", 1) +
		"/api/v1/sessions/" + sid + "/terminals/agent/ws"

	ctx, cancel := context.WithCancel(context.Background())
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{})
	if err != nil {
		cancel()
		return nil, err
	}
	c.SetReadLimit(8 << 20)
	w := &wsConn{
		conn: c, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1),
	}
	// 读掉 ready 文本帧
	if _, _, err := c.Read(ctx); err != nil {
		cancel()
		return nil, err
	}
	go w.readPump()
	return w, nil
}

func (w *wsConn) wakeUp() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *wsConn) readPump() {
	for {
		typ, data, err := w.conn.Read(w.ctx)
		w.mu.Lock()
		if err != nil {
			w.readErr = err
			w.mu.Unlock()
			w.wakeUp()
			return
		}
		if typ == websocket.MessageBinary {
			w.readBuf = append(w.readBuf, data...)
		}
		w.mu.Unlock()
		w.wakeUp()
	}
}

func (w *wsConn) Read(p []byte) (int, error) {
	for {
		w.mu.Lock()
		if len(w.readBuf) > 0 {
			n := copy(p, w.readBuf)
			w.readBuf = w.readBuf[n:]
			w.mu.Unlock()
			return n, nil
		}
		err := w.readErr
		w.mu.Unlock()
		if err != nil {
			return 0, err
		}
		<-w.wake
	}
}

func (w *wsConn) Write(p []byte) (int, error) {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	msg, _ := json.Marshal(map[string]any{"type": "input", "data": string(p)})
	ctx, cancel := context.WithTimeout(w.ctx, 2*time.Second)
	defer cancel()
	if err := w.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *wsConn) Resize(cols, rows int) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	msg, _ := json.Marshal(map[string]any{"type": "resize", "cols": cols, "rows": rows})
	ctx, cancel := context.WithTimeout(w.ctx, 2*time.Second)
	defer cancel()
	return w.conn.Write(ctx, websocket.MessageText, msg)
}

func (w *wsConn) Close() error {
	w.cancel()
	if w.conn != nil {
		_ = w.conn.Close(websocket.StatusNormalClosure, "bye")
	}
	return nil
}

var _ io.ReadWriteCloser = (*wsConn)(nil)
