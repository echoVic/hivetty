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
// 实现 io.ReadWriteCloser 与 Resize(cols, rows int) error，供 terminal.Options.Conn 直接接入。
type wsConn struct {
	mu     sync.Mutex
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	readBuf  []byte
	readErr  error
	exitCode int
	hasExit  bool
	wake     chan struct{}

	writeMu   sync.Mutex
	closeOnce sync.Once
}

func newWSConn(base, wid string) (*wsConn, error) {
	return newWSConnContext(context.Background(), base, wid, "agent")
}

func newWSConnContext(parent context.Context, base, wid, tid string) (*wsConn, error) {
	if tid == "" {
		tid = "agent"
	}
	wsURL := toWSBase(base) + "/api/v1/workspaces/" + wid + "/terminals/" + tid + "/ws"

	dialCtx, dialCancel := context.WithTimeout(parent, 5*time.Second)
	defer dialCancel()

	c, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(8 << 20)

	// 读掉服务端握手 ready 文本帧。
	if _, _, err := c.Read(dialCtx); err != nil {
		_ = c.CloseNow()
		return nil, err
	}

	ctx, cancel := context.WithCancel(parent)
	w := &wsConn{
		conn:   c,
		ctx:    ctx,
		cancel: cancel,
		wake:   make(chan struct{}, 1),
	}
	go w.readPump()
	return w, nil
}

func toWSBase(base string) string {
	base = strings.TrimRight(base, "/")
	switch {
	case strings.HasPrefix(base, "https://"):
		return "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		return "ws://" + strings.TrimPrefix(base, "http://")
	case strings.HasPrefix(base, "ws://"), strings.HasPrefix(base, "wss://"):
		return base
	default:
		return "ws://" + base
	}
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
		switch typ {
		case websocket.MessageBinary:
			w.readBuf = append(w.readBuf, data...)
		case websocket.MessageText:
			var msg struct {
				Type string `json:"type"`
				Code int    `json:"code"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "exit" {
				w.exitCode = msg.Code
				w.hasExit = true
				w.readErr = io.EOF
				w.mu.Unlock()
				w.wakeUp()
				return
			}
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
			if len(w.readBuf) == 0 {
				w.readBuf = nil // 释放大 scrollback 的底层切片引用
			}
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
	msg, err := json.Marshal(map[string]any{"type": "input", "data": string(p)})
	if err != nil {
		return 0, err
	}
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
	msg, err := json.Marshal(map[string]any{"type": "resize", "cols": cols, "rows": rows})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(w.ctx, 2*time.Second)
	defer cancel()
	return w.conn.Write(ctx, websocket.MessageText, msg)
}

// ExitCode 返回服务端通过 exit 文本帧告知的真实退出码。
func (w *wsConn) ExitCode() (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.exitCode, w.hasExit
}

func (w *wsConn) Close() error {
	w.closeOnce.Do(func() {
		w.cancel()
		if w.conn != nil {
			_ = w.conn.Close(websocket.StatusNormalClosure, "bye")
		}
	})
	return nil
}

var _ io.ReadWriteCloser = (*wsConn)(nil)
