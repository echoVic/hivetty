package remote

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

// 推送通知（设计见 docs/superpowers/specs/2026-12-05-phone-push-design.md §5.2）。

const (
	// pushCoalesce：同一个工作区这么久之内的几条通知只推最新的一条。
	// Claude 对同一次权限请求会先后发 PermissionRequest 和 Notification(permission_prompt)。
	pushCoalesce    = 1500 * time.Millisecond
	pushPerMinute   = 30
	pushSendTimeout = 10 * time.Second
	pushNameRunes   = 40
	pushTextRunes   = 80
	maxPushJSON     = 3 << 10
)

var (
	errNoSubscription  = errors.New("这台设备还没有开启通知")
	errPushUnavailable = errors.New("经中继访问时才能推送通知")
)

// Notification 是一条要推到手机的工作区通知。State 是通知发出时工作区的状态。
type Notification struct {
	WID        string
	Name       string
	AgentLabel string
	State      string
	Text       string
	At         time.Time
}

// PushService 是 Handlers 对推送的依赖，由 Notifier 实现。
type PushService interface {
	// Register 保存一台设备的订阅（已经校验过），重复注册覆盖旧的。
	Register(deviceID string, sub PushSubscription) error
	Unregister(deviceID string) error
	// Test 立刻给这台设备发一条测试通知，把失败原样返回。
	Test(ctx context.Context, deviceID string) error
}

// pushPayload 是推送的明文，手机上的 sw.js 据此显示通知。
type pushPayload struct {
	V     int       `json:"v"`
	Mac   string    `json:"mac"` // 这台 Mac 的中继房间号，页面据此找到是哪台 Mac
	WID   string    `json:"wid"`
	Name  string    `json:"name"`
	Agent string    `json:"agent"`
	Kind  string    `json:"kind"` // waiting / done / notify
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
}

// Notifier 把工作区通知推到配对的手机：合并、跳过正开着控制台的手机、限速，订阅失效时删掉它。
type Notifier struct {
	store   *Store
	reg     *connRegistry
	backend Backend
	client  *http.Client
	limit   *hitLimiter

	// 下面三个测试里会换掉。
	now   func() time.Time
	after func(d time.Duration, f func())
	send  func(ctx context.Context, client *http.Client, req pushRequest, now time.Time) error

	mu      sync.Mutex
	ctx     context.Context
	pending map[string]Notification // 每个工作区等着发的最新一条
}

func newNotifier(store *Store, reg *connRegistry, backend Backend) *Notifier {
	return &Notifier{
		store: store, reg: reg, backend: backend,
		// 推送服务不该重定向；跟着跳就可能把请求发到白名单以外的地址。
		client: &http.Client{Timeout: pushSendTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		limit:   newHitLimiter(pushPerMinute, time.Minute),
		now:     time.Now,
		after:   func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		send:    sendPush,
		ctx:     context.Background(),
		pending: map[string]Notification{},
	}
}

// run 接收后端的通知，直到 ctx 取消。
func (n *Notifier) run(ctx context.Context) {
	n.mu.Lock()
	n.ctx = ctx
	n.mu.Unlock()
	notes, stop := n.backend.Notifications()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case note, ok := <-notes:
			if !ok {
				return
			}
			n.queue(note)
		}
	}
}

// queue 记下一个工作区最新的通知；这个工作区没有计时器在等时开一个，到期时发最新的那条。
func (n *Notifier) queue(note Notification) {
	n.mu.Lock()
	_, waiting := n.pending[note.WID]
	n.pending[note.WID] = note
	n.mu.Unlock()
	if waiting {
		return
	}
	wid := note.WID
	n.after(pushCoalesce, func() {
		n.mu.Lock()
		latest, ok := n.pending[wid]
		delete(n.pending, wid)
		n.mu.Unlock()
		if ok {
			n.flush(latest)
		}
	})
}

// target 是推送的公共部分：中继地址（VAPID 的 sub）和房间号。没开远程访问或没配中继时不能推。
func pushTarget(cfg Config) (relayURL, room string, ok bool) {
	if !cfg.Enabled || cfg.RelayURL == "" {
		return "", "", false
	}
	return cfg.RelayURL, relayRoom(cfg.RelaySecret), true
}

func truncateRunes(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}

func pushRequestFor(sub PushSubscription, relayURL, room string, note Notification) (pushRequest, error) {
	p := pushPayload{
		V: 1, Mac: room, WID: note.WID, Name: truncateRunes(note.Name, pushNameRunes), Agent: note.AgentLabel,
		Kind: "notify", Text: firstLine(note.Text, pushTextRunes), At: note.At.UTC().Truncate(time.Second),
	}
	urgency := "normal"
	switch note.State {
	case "blocked":
		p.Kind, urgency = "waiting", "high"
	case "done":
		p.Kind = "done"
	}
	body, err := json.Marshal(p)
	if err != nil {
		return pushRequest{}, err
	}
	if len(body) > maxPushJSON {
		return pushRequest{}, errPushPayloadLarge
	}
	return pushRequest{
		Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth,
		VAPIDPublic: sub.VAPIDPublic, VAPIDPriv: sub.VAPIDPrivate,
		Subject: relayURL, Payload: body, Urgency: urgency, Topic: pushTopic(room, note.WID),
	}, nil
}

// flush 把一条通知发给每台开了通知、又没在看控制台的设备。
func (n *Notifier) flush(note Notification) {
	cfg := n.store.Snapshot()
	relayURL, room, ok := pushTarget(cfg)
	if !ok {
		return
	}
	now := n.now()
	for _, d := range cfg.Devices {
		if d.Push == nil || n.reg.foreground(d.ID, now) {
			continue
		}
		if !n.limit.allow(d.ID) {
			log.Printf("hivettyd: 给「%s」的推送超过每分钟 %d 条，丢弃一条", d.Name, pushPerMinute)
			continue
		}
		req, err := pushRequestFor(*d.Push, relayURL, room, note)
		if err != nil {
			continue
		}
		go func() {
			if err := n.deliver(context.Background(), d.ID, req); err != nil {
				log.Printf("hivettyd: 给「%s」推送通知失败: %v", d.Name, err)
			}
		}()
	}
}

// deliver 发一条推送，不重试。推送服务说订阅失效时删掉这台设备的订阅。
func (n *Notifier) deliver(ctx context.Context, deviceID string, req pushRequest) error {
	n.mu.Lock()
	base := n.ctx
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, pushSendTimeout)
	defer cancel()
	stop := context.AfterFunc(base, cancel) // daemon 退出时不等推送服务
	defer stop()
	err := n.send(ctx, n.client, req, n.now())
	if errors.Is(err, errPushGone) {
		if derr := n.store.dropPush(deviceID, req.Endpoint); derr != nil {
			log.Printf("hivettyd: 删除失效的推送订阅失败: %v", derr)
		}
	}
	return err
}

// Register 实现 PushService。
func (n *Notifier) Register(deviceID string, sub PushSubscription) error {
	return n.store.SetPush(deviceID, &sub)
}

// Unregister 实现 PushService。
func (n *Notifier) Unregister(deviceID string) error {
	return n.store.SetPush(deviceID, nil)
}

// Test 实现 PushService：不合并、不看是不是在前台、不计入限速。
func (n *Notifier) Test(ctx context.Context, deviceID string) error {
	cfg := n.store.Snapshot()
	relayURL, room, ok := pushTarget(cfg)
	if !ok {
		return errPushUnavailable
	}
	for _, d := range cfg.Devices {
		if d.ID != deviceID {
			continue
		}
		if d.Push == nil {
			return errNoSubscription
		}
		req, err := pushRequestFor(*d.Push, relayURL, room, Notification{Name: "Hivetty", Text: "这是一条测试通知", At: n.now()})
		if err != nil {
			return err
		}
		return n.deliver(ctx, deviceID, req)
	}
	return ErrDeviceNotFound
}
