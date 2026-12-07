package remote

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ProtocolVersion 是手机与 daemon 之间消息协议的版本。
const ProtocolVersion = 1

const (
	defaultHelloTimeout = 5 * time.Second
	sendQueueSize       = 256
	maxParamsBytes      = 64 << 10
	requestsPerSecond   = 20
)

// 错误码，与设计文档逐字一致。
const (
	CodeUnauthorized       = "unauthorized"
	CodeVersionUnsupported = "version_unsupported"
	CodeUnknownMethod      = "unknown_method"
	CodeBadParams          = "bad_params"
	CodeNotFound           = "not_found"
	CodeTerminalExited     = "terminal_exited"
	CodeStale              = "stale"
	CodeRateLimited        = "rate_limited"
	CodeTooLarge           = "too_large"
	CodePermissionDenied   = "permission_denied"
	CodeTimeout            = "timeout"
	CodeInternal           = "internal"
	CodePairingInvalid     = "pairing_invalid"
)

// Conn 是一条已建立的双向消息通道。直连时由 WebSocket 实现；
// 以后的中继由「中继连接 + 端到端解密」实现，协议与业务代码不变。
type Conn interface {
	ReadJSON(ctx context.Context, v any) error
	WriteJSON(ctx context.Context, v any) error
	Close(reason string) error
}

// Error 是协议层返回给客户端的错误。
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Event 是推送给客户端的一条事件。
type Event struct {
	Type string
	Data any
}

// Dispatcher 执行一个协议方法。
type Dispatcher interface {
	Dispatch(ctx context.Context, method string, params json.RawMessage) (any, *Error)
}

// ServeOptions 配置一条连接的协议循环。
type ServeOptions struct {
	Auth          func(token string) (Device, bool)
	Dispatcher    Dispatcher
	Subscribe     func() (<-chan Event, func()) // 可为 nil
	ServerVersion string
	// Features 是握手时告诉手机的功能列表（如 "images"），手机据此决定显示哪些功能；nil 表示没有。
	Features []string
	// ServerName 是这台 Mac 给人看的名字，握手通过后告诉手机：同一部手机配对了多台 Mac 时靠它区分。
	ServerName   string
	HelloTimeout time.Duration // 0 表示 5 秒
	// OnAuthResult 在 token 校验后调用，供网关做失败限速；可为 nil。
	OnAuthResult func(ok bool)
	// Pair 处理握手之前的配对请求：手机经中继连进来时没有单独的 HTTP 接口可用，
	// 配对码就在加密隧道里换成设备 token，随后照常发 hello。为 nil 时不接受配对（直连走 POST /pair）。
	Pair func(code, deviceName string) (Device, string, *Error)
	// OnAuthed 在握手通过后调用，closeConn 用于从外部断开这条连接（设备被吊销时）；可为 nil。
	// sess 与 Dispatch 的 ctx 里的是同一个（见 sessionFrom）。
	OnAuthed func(sess *Session, closeConn func()) (unregister func())
}

type inbound struct {
	Type  string `json:"type"`
	V     int    `json:"v"`
	Token string `json:"token"`
	// Code 与 DeviceName 只出现在 pair 消息里。
	Code       string `json:"code"`
	DeviceName string `json:"device_name"`

	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type serverInfo struct {
	Version string `json:"version"`
	Name    string `json:"name,omitempty"`
}

type readyMsg struct {
	Type     string     `json:"type"`
	V        int        `json:"v"`
	Features []string   `json:"features"`
	Server   serverInfo `json:"server"`
}

type pairedMsg struct {
	Type     string `json:"type"`
	DeviceID string `json:"device_id"`
	Token    string `json:"token"`
}

type rejectMsg struct {
	Type string `json:"type"`
	Code string `json:"code"`
	Min  int    `json:"min,omitempty"`
	Max  int    `json:"max,omitempty"`
}

type responseMsg struct {
	ID     int64  `json:"id"`
	Result any    `json:"result,omitempty"`
	Error  *Error `json:"error,omitempty"`
}

type pushMsg struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

var errSlowClient = errors.New("remote: 客户端读取过慢，已断开")

// rateWindow 是每连接的固定窗口计数器。
type rateWindow struct {
	max    int
	window time.Duration
	start  time.Time
	n      int
}

func (r *rateWindow) allow(now time.Time) bool {
	if now.Sub(r.start) >= r.window {
		r.start, r.n = now, 0
	}
	r.n++
	return r.n <= r.max
}

func reject(ctx context.Context, c Conn, msg rejectMsg) error {
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = c.WriteJSON(wctx, msg)
	_ = c.Close(msg.Code)
	return &Error{Code: msg.Code, Message: "握手被拒绝"}
}

// Serve 在一条连接上运行协议：先握手，通过之前不发送任何数据；之后处理请求并推送事件。
// 连接结束时返回（握手失败、对端断开、被吊销或读取过慢）。
func Serve(ctx context.Context, c Conn, o ServeOptions) error {
	timeout := o.HelloTimeout
	if timeout <= 0 {
		timeout = defaultHelloTimeout
	}
	readFirst := func() (inbound, error) {
		hctx, cancelHello := context.WithTimeout(ctx, timeout)
		defer cancelHello()
		var m inbound
		err := c.ReadJSON(hctx, &m)
		if err != nil {
			_ = c.Close("hello_timeout")
		}
		return m, err
	}
	first, err := readFirst()
	if err != nil {
		return err
	}
	if first.Type == "pair" && o.Pair != nil {
		dev, token, perr := o.Pair(first.Code, first.DeviceName)
		if perr != nil {
			return reject(ctx, c, rejectMsg{Type: "error", Code: perr.Code})
		}
		wctx, cancelWrite := context.WithTimeout(ctx, timeout)
		err := c.WriteJSON(wctx, pairedMsg{Type: "paired", DeviceID: dev.ID, Token: token})
		cancelWrite()
		if err != nil {
			_ = c.Close("closed")
			return err
		}
		if first, err = readFirst(); err != nil {
			return err
		}
	}
	if first.Type != "hello" {
		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeUnauthorized})
	}
	if first.V != ProtocolVersion {
		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeVersionUnsupported, Min: ProtocolVersion, Max: ProtocolVersion})
	}
	dev, ok := o.Auth(first.Token)
	if o.OnAuthResult != nil {
		o.OnAuthResult(ok)
	}
	if !ok {
		return reject(ctx, c, rejectMsg{Type: "error", Code: CodeUnauthorized})
	}

	sess := newSession(dev)
	ctx, cancel := context.WithCancel(withSession(ctx, sess))
	defer cancel()
	if o.OnAuthed != nil {
		unregister := o.OnAuthed(sess, cancel)
		defer unregister()
	}

	queue := make(chan any, sendQueueSize)
	features := o.Features
	if features == nil {
		features = []string{}
	}
	queue <- readyMsg{Type: "ready", V: ProtocolVersion, Features: features, Server: serverInfo{Version: o.ServerVersion, Name: o.ServerName}}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-queue:
				if err := c.WriteJSON(ctx, m); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	// enqueue 不阻塞：队列满说明对端读取过慢，断开让它重连后整体刷新，不拖累 daemon。
	enqueue := func(m any) bool {
		select {
		case queue <- m:
			return true
		default:
			cancel()
			return false
		}
	}

	if o.Subscribe != nil {
		events, unsub := o.Subscribe()
		defer unsub()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-events:
					if !ok || !enqueue(pushMsg{Event: ev.Type, Data: ev.Data}) {
						return
					}
				}
			}
		}()
	}

	limiter := &rateWindow{max: requestsPerSecond, window: time.Second}
	for {
		var in inbound
		if err := c.ReadJSON(ctx, &in); err != nil {
			_ = c.Close("closed")
			return err
		}
		if in.Method == "" {
			continue
		}
		sess.touch(time.Now())
		var (
			result any
			perr   *Error
		)
		switch {
		case !limiter.allow(time.Now()):
			perr = &Error{Code: CodeRateLimited, Message: "请求过于频繁，请稍后再试"}
		case len(in.Params) > maxParamsBytes:
			perr = &Error{Code: CodeTooLarge, Message: "消息过大"}
		default:
			result, perr = o.Dispatcher.Dispatch(ctx, in.Method, in.Params)
		}
		msg := responseMsg{ID: in.ID}
		if perr != nil {
			msg.Error = perr
		} else {
			if result == nil {
				result = struct{}{}
			}
			msg.Result = result
		}
		if !enqueue(msg) {
			_ = c.Close("slow_client")
			return errSlowClient
		}
	}
}
