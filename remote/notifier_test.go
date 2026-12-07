package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// notifierHarness 是一个不联网、不等真实时间的 Notifier：计时器由测试手动触发，发送只记录下来。
type notifierHarness struct {
	n     *Notifier
	store *Store
	reg   *connRegistry
	fb    *fakeBackend

	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
	timers []func()
	sent   []pushRequest
	fail   error
}

func newTestNotifier(t *testing.T) *notifierHarness {
	t.Helper()
	h := &notifierHarness{store: newTestStore(t), reg: &connRegistry{}, fb: newFakeBackend(), now: time.Unix(1_800_000_000, 0)}
	if err := h.store.Update(func(c *Config) error {
		c.Enabled, c.RelayURL = true, "https://relay.example.com"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.n = newNotifier(h.store, h.reg, h.fb)
	h.n.now = func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}
	h.n.after = func(d time.Duration, f func()) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.delays = append(h.delays, d)
		h.timers = append(h.timers, f)
	}
	h.n.send = func(_ context.Context, _ *http.Client, req pushRequest, _ time.Time) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.sent = append(h.sent, req)
		return h.fail
	}
	return h
}

// phone 配对一台设备并给它一份推送订阅。
func (h *notifierHarness) phone(t *testing.T, name, endpoint string) Device {
	t.Helper()
	dev := pairTestDevice(t, h.store, name)
	if endpoint != "" {
		if err := h.store.SetPush(dev.ID, testPushSubscription(endpoint)); err != nil {
			t.Fatal(err)
		}
	}
	return dev
}

// fire 让所有等着的合并计时器到期。
func (h *notifierHarness) fire() {
	h.mu.Lock()
	timers := h.timers
	h.timers = nil
	h.mu.Unlock()
	for _, f := range timers {
		f()
	}
}

func (h *notifierHarness) sentTo() []pushRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]pushRequest(nil), h.sent...)
}

func (h *notifierHarness) waitSent(t *testing.T, n int) []pushRequest {
	t.Helper()
	waitUntil(t, "推送发出", func() bool { return len(h.sentTo()) >= n })
	time.Sleep(60 * time.Millisecond) // 多等一会儿，确认没有多发
	got := h.sentTo()
	if len(got) != n {
		t.Fatalf("应发出 %d 条推送，实际 %d 条", n, len(got))
	}
	return got
}

func payloadOf(t *testing.T, req pushRequest) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		t.Fatalf("推送内容不是 JSON: %v", err)
	}
	return p
}

// 同一个工作区 1.5 秒内的几条通知合并成一条，发最新的；不同工作区各发各的。
func TestNotifierCoalescesPerWorkspace(t *testing.T) {
	h := newTestNotifier(t)
	h.phone(t, "手机", "https://web.push.apple.com/a")
	at := h.now
	h.n.queue(Notification{WID: "ws-1", Name: "修复登录", AgentLabel: "Claude Code", State: "blocked", Text: "等待权限确认: Bash", At: at})
	h.n.queue(Notification{WID: "ws-1", Name: "修复登录", AgentLabel: "Claude Code", State: "blocked", Text: "Approve Bash command?", At: at})
	h.n.queue(Notification{WID: "ws-2", Name: "写文档", AgentLabel: "Codex", State: "done", Text: "写完了\n第二行", At: at})
	if len(h.delays) != 2 || h.delays[0] != 1500*time.Millisecond {
		t.Fatalf("每个工作区应只有一个 1.5 秒的计时器: %v", h.delays)
	}
	if len(h.sentTo()) != 0 {
		t.Fatal("计时器到期之前不应发送")
	}
	h.fire()
	sent := h.waitSent(t, 2)
	room := relayRoom(h.store.Snapshot().RelaySecret)
	byWID := map[string]pushRequest{}
	for _, req := range sent {
		byWID[payloadOf(t, req)["wid"].(string)] = req
	}
	first, second := byWID["ws-1"], byWID["ws-2"]
	p := payloadOf(t, first)
	if p["v"] != float64(1) || p["mac"] != room || p["name"] != "修复登录" || p["agent"] != "Claude Code" ||
		p["kind"] != "waiting" || p["text"] != "Approve Bash command?" || p["at"] != at.UTC().Format(time.RFC3339) {
		t.Fatalf("ws-1 应发最新的一条: %v", p)
	}
	if first.Urgency != "high" || first.Topic != pushTopic(room, "ws-1") || first.Subject != "https://relay.example.com" ||
		first.Endpoint != "https://web.push.apple.com/a" || first.VAPIDPriv != "vapid-private-key" {
		t.Fatal("ws-1 的推送请求不对")
	}
	if p := payloadOf(t, second); p["kind"] != "done" || p["text"] != "写完了" || second.Urgency != "normal" {
		t.Fatalf("ws-2 的推送内容或优先级不对: %v", p)
	}

	// 上一轮发完后，同一个工作区的下一条重新计时。
	h.n.queue(Notification{WID: "ws-1", Name: "修复登录", State: "idle", Text: "hi", At: at})
	h.fire()
	if p := payloadOf(t, h.waitSent(t, 3)[2]); p["kind"] != "notify" {
		t.Fatalf("既不是等待也不是做完时 kind 应为 notify: %v", p)
	}
}

// 名字和正文太长时截短，推送内容不超过 3 KB。
func TestNotifierKeepsPayloadSmall(t *testing.T) {
	h := newTestNotifier(t)
	h.phone(t, "手机", "https://web.push.apple.com/a")
	long := ""
	for i := 0; i < 500; i++ {
		long += "长"
	}
	h.n.queue(Notification{WID: "ws-1", Name: long, AgentLabel: "Claude Code", State: "done", Text: long})
	h.fire()
	req := h.waitSent(t, 1)[0]
	p := payloadOf(t, req)
	if n := len([]rune(p["name"].(string))); n != 40 {
		t.Fatalf("名字应截到 40 个字，实际 %d", n)
	}
	if n := len([]rune(p["text"].(string))); n != 81 {
		t.Fatalf("正文应截到 80 个字加省略号，实际 %d", n)
	}
	if len(req.Payload) > 3<<10 {
		t.Fatalf("推送内容应不超过 3 KB，实际 %d 字节", len(req.Payload))
	}
}

// 名字和正文截短后，其他字段仍可能把 JSON 推过 3 KB。
func TestNotifierRejectsOversizedPayload(t *testing.T) {
	_, err := pushRequestFor(PushSubscription{}, "https://relay.example.com", "room", Notification{
		WID: "ws-1", AgentLabel: strings.Repeat("a", 3<<10),
	})
	if !errors.Is(err, errPushPayloadLarge) {
		t.Fatal("超过 3 KB 的 JSON 应拒绝发送")
	}
}

// 正开着控制台的手机不推；没开通知的设备不推；页面 15 秒没有请求就不算在前台了。
func TestNotifierSkipsPhonesLookingAtTheConsole(t *testing.T) {
	h := newTestNotifier(t)
	looking := h.phone(t, "在看的手机", "https://web.push.apple.com/looking")
	h.phone(t, "口袋里的手机", "https://web.push.apple.com/pocket")
	h.phone(t, "没开通知的平板", "")
	sess := newSession(looking)
	h.reg.add(sess, func() {})
	sess.SetVisible(true)
	sess.touch(h.now)

	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
	h.fire()
	if sent := h.waitSent(t, 1); sent[0].Endpoint != "https://web.push.apple.com/pocket" {
		t.Fatal("只应推给没在看的手机")
	}

	h.mu.Lock()
	h.now = h.now.Add(16 * time.Second)
	h.mu.Unlock()
	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "又好了"})
	h.fire()
	h.waitSent(t, 3)
}

// 远程访问关着、或者没有配置中继时不推（推送只在经中继访问的 HTTPS 页面上能订阅）。
func TestNotifierNeedsRemoteAccessAndRelay(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"远程访问关着": func(c *Config) { c.Enabled = false },
		"没有中继":   func(c *Config) { c.RelayURL = "" },
	} {
		h := newTestNotifier(t)
		h.phone(t, "手机", "https://web.push.apple.com/a")
		if err := h.store.Update(func(c *Config) error { change(c); return nil }); err != nil {
			t.Fatal(err)
		}
		h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
		h.fire()
		time.Sleep(60 * time.Millisecond)
		if sent := h.sentTo(); len(sent) != 0 {
			t.Fatalf("%s时发出了 %d 条推送", name, len(sent))
		}
	}
}

// 每台设备每分钟最多 30 条，超出的丢弃。
func TestNotifierLimitsEachDevice(t *testing.T) {
	h := newTestNotifier(t)
	h.phone(t, "手机", "https://web.push.apple.com/a")
	for i := 0; i < 35; i++ {
		h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
		h.fire()
	}
	h.waitSent(t, 30)
}

// 推送服务说订阅失效（404/410）时删掉订阅并写回配置；别的失败只丢弃这一条。
func TestNotifierDropsDeadSubscriptions(t *testing.T) {
	h := newTestNotifier(t)
	dev := h.phone(t, "手机", "https://web.push.apple.com/a")
	hasPush := func() bool {
		for _, d := range OpenStore(h.store.path).Snapshot().Devices {
			if d.ID == dev.ID {
				return d.Push != nil
			}
		}
		return false
	}
	h.fail = errors.New("推送服务返回 HTTP 500")
	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
	h.fire()
	h.waitSent(t, 1)
	if !hasPush() {
		t.Fatal("普通失败不应删订阅")
	}
	h.mu.Lock()
	h.fail = errPushGone
	h.mu.Unlock()
	h.n.queue(Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"})
	h.fire()
	h.waitSent(t, 2)
	waitUntil(t, "失效的订阅被删除并写回配置", func() bool { return !hasPush() })
}

// push.test：立刻发一条，不合并、不看是不是在前台；失败原样告诉手机。
func TestNotifierSendsTestNotification(t *testing.T) {
	h := newTestNotifier(t)
	dev := h.phone(t, "手机", "https://web.push.apple.com/a")
	other := h.phone(t, "平板", "")
	sess := newSession(dev)
	h.reg.add(sess, func() {})
	sess.SetVisible(true)
	sess.touch(h.now)

	if err := h.n.Test(context.Background(), dev.ID); err != nil {
		t.Fatalf("Test: %v", err)
	}
	sent := h.sentTo()
	if len(sent) != 1 || len(h.delays) != 0 {
		t.Fatal("测试通知应立刻发出")
	}
	if p := payloadOf(t, sent[0]); p["text"] != "这是一条测试通知" || p["name"] != "Hivetty" || p["wid"] != "" || p["kind"] != "notify" {
		t.Fatalf("测试通知的内容不对: %v", p)
	}
	if err := h.n.Test(context.Background(), other.ID); !errors.Is(err, errNoSubscription) {
		t.Fatalf("没开通知的设备应返回 errNoSubscription，实际 %v", err)
	}
	h.fail = errPushGone
	if err := h.n.Test(context.Background(), dev.ID); !errors.Is(err, errPushGone) {
		t.Fatalf("订阅失效应告诉手机，实际 %v", err)
	}
	if h.store.Snapshot().Devices[0].Push != nil {
		t.Fatal("订阅失效后应删除")
	}
	if err := h.store.Update(func(c *Config) error { c.RelayURL = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := h.n.Test(context.Background(), dev.ID); !errors.Is(err, errPushUnavailable) {
		t.Fatalf("没有中继时应返回 errPushUnavailable，实际 %v", err)
	}
}

// Register 保存订阅，Unregister 删除；run 把后端的通知接进来。
func TestNotifierRegistersAndListens(t *testing.T) {
	h := newTestNotifier(t)
	dev := h.phone(t, "手机", "")
	if err := h.n.Register(dev.ID, *testPushSubscription("https://web.push.apple.com/a")); err != nil {
		t.Fatal(err)
	}
	if p := h.store.Snapshot().Devices[0].Push; p == nil || p.Endpoint != "https://web.push.apple.com/a" {
		t.Fatal("Register 应保存订阅")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.n.run(ctx)
	h.fb.notes <- Notification{WID: "ws-1", Name: "n", State: "done", Text: "好了"}
	waitUntil(t, "后端的通知进入合并队列", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.timers) == 1
	})
	h.fire()
	h.waitSent(t, 1)
	if err := h.n.Unregister(dev.ID); err != nil {
		t.Fatal(err)
	}
	if p := h.store.Snapshot().Devices[0].Push; p != nil {
		t.Fatal("Unregister 应删除订阅")
	}
}
