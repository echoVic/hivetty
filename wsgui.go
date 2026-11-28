package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/echoVic/hivetty/engine/pty"
)

type wsEventKind uint8

const (
	wsEventData wsEventKind = iota
	wsEventResize
)

type wsEvent struct {
	kind wsEventKind
	data []byte
	cols int
	rows int
}

// wsConn 是基于 coder/websocket 的 MyGo terminal.Conn 实现。
// 实现 io.ReadWriteCloser、Resize(cols, rows int) error，以及与服务端同步初始尺寸/流内 resize_echo。
type wsConn struct {
	mu     sync.Mutex
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	initCols     int
	initRows     int
	format       string
	trimFirstRaw bool
	attached     bool
	closed       bool
	term         interface{ Resize(cols, rows int) }

	events   []wsEvent
	readErr  error
	exitCode int
	hasExit  bool
	wake     chan struct{}

	writeMu   sync.Mutex
	closeOnce sync.Once
	osc8      osc8Sanitizer
	mrScanner *reviewLinkScanner
}

func newWSConn(base, wid string) (*wsConn, error) {
	return dialWSConn(context.Background(), base, wid, "agent", false, nil)
}

func newWSConnContext(parent context.Context, base, wid, tid string) (*wsConn, error) {
	return dialWSConn(parent, base, wid, tid, true, nil)
}

func newWSConnContextWithLinks(parent context.Context, base, wid, tid string, onReviewLink func(reviewLink)) (*wsConn, error) {
	return dialWSConn(parent, base, wid, tid, true, onReviewLink)
}

func dialWSConn(parent context.Context, base, wid, tid string, holdRead bool, onReviewLink func(reviewLink)) (*wsConn, error) {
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
	c.SetReadLimit(16 << 20)

	// 读取服务端握手 ready 文本帧，解析服务端真实行列尺寸与快照格式。
	_, rawReady, err := c.Read(dialCtx)
	if err != nil {
		_ = c.CloseNow()
		return nil, err
	}
	var ready struct {
		Type            string `json:"type"`
		Cols            int    `json:"cols"`
		Rows            int    `json:"rows"`
		Format          string `json:"format"`
		ScrollbackBytes int    `json:"scrollback_bytes"`
	}
	_ = json.Unmarshal(rawReady, &ready)
	if ready.Cols <= 0 {
		ready.Cols = 80
	}
	if ready.Rows <= 0 {
		ready.Rows = 24
	}

	ctx, cancel := context.WithCancel(parent)
	var scanner *reviewLinkScanner
	if onReviewLink != nil {
		scanner = newReviewLinkScanner(onReviewLink)
	}
	w := &wsConn{
		conn:         c,
		ctx:          ctx,
		cancel:       cancel,
		initCols:     ready.Cols,
		initRows:     ready.Rows,
		format:       ready.Format,
		trimFirstRaw: ready.Format != "snapshot" && ready.ScrollbackBytes >= (1<<20),
		attached:     !holdRead,
		wake:         make(chan struct{}, 1),
		mrScanner:    scanner,
	}
	go w.readPump()
	return w, nil
}

// InitialSize 返回服务端 ready 帧通告的初始列数与行数。
func (w *wsConn) InitialSize() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.initCols, w.initRows
}

// Format 返回服务端 ready 帧声明的历史快照格式（"snapshot" 或 "raw"）。
func (w *wsConn) Format() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.format
}

// Attach 将客户端 Terminal 绑定到连接并先同步到服务端初始尺寸，然后再放行 Read 消费快照与实时流。
func (w *wsConn) Attach(t interface{ Resize(cols, rows int) }) {
	w.mu.Lock()
	w.term = t
	cols, rows := w.initCols, w.initRows
	w.mu.Unlock()

	if t != nil && cols > 0 && rows > 0 {
		t.Resize(cols, rows)
	}

	w.mu.Lock()
	w.attached = true
	w.mu.Unlock()
	w.wakeUp()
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
		var scanData []byte
		w.mu.Lock()
		if err != nil {
			w.readErr = err
			w.mu.Unlock()
			w.wakeUp()
			return
		}
		switch typ {
		case websocket.MessageBinary:
			if w.trimFirstRaw {
				data = pty.TrimWrappedRawScrollback(data)
				w.trimFirstRaw = false
			}
			if len(data) > 0 {
				data = w.osc8.Process(data)
			}
			if len(data) > 0 {
				if w.mrScanner != nil {
					scanData = append([]byte(nil), data...)
				}
				if n := len(w.events); n > 0 && w.events[n-1].kind == wsEventData {
					w.events[n-1].data = append(w.events[n-1].data, data...)
				} else {
					w.events = append(w.events, wsEvent{kind: wsEventData, data: append([]byte(nil), data...)})
				}
			}
		case websocket.MessageText:
			var msg struct {
				Type string `json:"type"`
				Code int    `json:"code"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(data, &msg) == nil {
				switch msg.Type {
				case "resize_echo":
					if msg.Cols > 0 && msg.Rows > 0 {
						w.events = append(w.events, wsEvent{kind: wsEventResize, cols: msg.Cols, rows: msg.Rows})
					}
				case "exit":
					w.exitCode = msg.Code
					w.hasExit = true
					w.readErr = io.EOF
					w.mu.Unlock()
					w.wakeUp()
					return
				}
			}
		}
		w.mu.Unlock()
		if len(scanData) > 0 && w.mrScanner != nil {
			w.mrScanner.Feed(scanData)
		}
		w.wakeUp()
	}
}

func (w *wsConn) Read(p []byte) (int, error) {
	for {
		w.mu.Lock()
		if w.closed {
			err := w.readErr
			if err == nil {
				err = io.EOF
			}
			w.mu.Unlock()
			return 0, err
		}
		if !w.attached {
			w.mu.Unlock()
			<-w.wake
			continue
		}
		if len(w.events) > 0 {
			ev := w.events[0]
			if ev.kind == wsEventResize {
				w.events = w.events[1:]
				if len(w.events) == 0 {
					w.events = nil
				}
				term := w.term
				w.mu.Unlock()
				if term != nil && ev.cols > 0 && ev.rows > 0 {
					term.Resize(ev.cols, ev.rows)
				}
				continue
			}
			n := copy(p, ev.data)
			if n < len(ev.data) {
				w.events[0].data = ev.data[n:]
			} else {
				w.events = w.events[1:]
				if len(w.events) == 0 {
					w.events = nil // 释放大 scrollback 的底层切片引用
				}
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

// ClearScreen 通知服务端同步清理虚拟屏幕与环形 scrollback。
func (w *wsConn) ClearScreen() error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	msg, err := json.Marshal(map[string]any{"type": "clear"})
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
		w.mu.Lock()
		w.closed = true
		w.mu.Unlock()
		w.wakeUp()
		w.cancel()
		if w.conn != nil {
			_ = w.conn.Close(websocket.StatusNormalClosure, "bye")
		}
	})
	return nil
}

var _ io.ReadWriteCloser = (*wsConn)(nil)
