package remote

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type sessionDispatcher struct{ got chan *Session }

func (d sessionDispatcher) Dispatch(ctx context.Context, _ string, _ json.RawMessage) (any, *Error) {
	d.got <- sessionFrom(ctx)
	return nil, nil
}

// 握手通过后，Serve 把这条连接的 Session（设备、前台状态、最近请求时间）放进 Dispatch 的 ctx，
// 交给 OnAuthed 的也是同一个。
func TestServeGivesDispatchTheSession(t *testing.T) {
	got := make(chan *Session, 1)
	var authed *Session
	c := newMemConn(16)
	startServe(t, c, ServeOptions{
		Dispatcher: sessionDispatcher{got: got},
		OnAuthed: func(s *Session, _ func()) func() {
			authed = s
			return func() {}
		},
	})
	hello(c, t)
	c.send(t, map[string]any{"id": 1, "method": "anything"})
	c.recv(t)
	s := <-got
	if s == nil || s != authed || s.Device.ID != "dev-1" {
		t.Fatal("Dispatch 应拿到 OnAuthed 对应设备的同一个 Session")
	}
	if s.foreground(time.Now()) {
		t.Fatal("页面没报告在前台时不应算在前台")
	}
	s.SetVisible(true)
	if !s.foreground(time.Now()) {
		t.Fatal("报告了在前台、刚发过请求，应算在前台")
	}
}

// 一台设备在前台 = 它至少有一条连接报告了 visible，并且这条连接 15 秒内发过请求。
func TestConnRegistryKnowsWhichDevicesAreLooking(t *testing.T) {
	r := &connRegistry{}
	now := time.Unix(1_800_000_000, 0)
	a, b := newSession(Device{ID: "dev-1"}), newSession(Device{ID: "dev-1"})
	unregA := r.add(a, func() {})
	r.add(b, func() {})
	a.touch(now)
	b.touch(now)
	if r.foreground("dev-1", now) {
		t.Fatal("两条连接都没报告在前台")
	}
	a.SetVisible(true)
	if !r.foreground("dev-1", now.Add(15*time.Second)) || r.foreground("dev-2", now) {
		t.Fatal("dev-1 的一条连接在前台，dev-2 没有连接")
	}
	if r.foreground("dev-1", now.Add(16*time.Second)) {
		t.Fatal("15 秒没有请求，应当作页面已被挂起")
	}
	a.touch(now.Add(20 * time.Second))
	if !r.foreground("dev-1", now.Add(21*time.Second)) {
		t.Fatal("又发了请求，应回到前台")
	}
	unregA()
	if r.foreground("dev-1", now.Add(21*time.Second)) {
		t.Fatal("在前台的那条连接断开后，这台设备不在前台")
	}
}
