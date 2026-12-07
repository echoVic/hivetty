package remote

import (
	"context"
	"sync"
	"time"
)

// foregroundWindow：页面在前台时每 3～6 秒轮询一次；这么久没有请求，就当它已经被系统挂起了
// （iOS 挂起页面时来不及报告「转到后台」）。
const foregroundWindow = 15 * time.Second

// Session 是一条通过了握手的连接：哪台设备、页面是否在前台、最近一次请求的时间。
// 推送通知据此跳过正开着控制台的手机。
type Session struct {
	Device Device

	mu          sync.Mutex
	visible     bool
	lastRequest time.Time
}

func newSession(dev Device) *Session { return &Session{Device: dev} }

// SetVisible 记下页面报告的前台状态（client.visibility）。
func (s *Session) SetVisible(visible bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visible = visible
}

// touch 记下这条连接刚发过一个请求。
func (s *Session) touch(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastRequest = now
}

// foreground 报告这条连接的页面是否在前台：报告过可见，并且 15 秒内发过请求。
func (s *Session) foreground(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible && now.Sub(s.lastRequest) <= foregroundWindow
}

type sessionKey struct{}

func withSession(ctx context.Context, s *Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

// sessionFrom 取出 Serve 放进 ctx 的 Session；不是从 Serve 来的调用返回 nil。
func sessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}
