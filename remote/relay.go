package remote

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/flynn/noise"
)

// 中继让手机在任何网络下都能连到 daemon：daemon 主动往外连到中继的「房间」，手机打开中继
// 上的页面后连进同一个房间，中继在两者之间原样转发密文。daemon 不需要开任何入站端口。
//
// daemon 与中继之间只有一条 WebSocket，上面跑多台手机的虚连接。每个二进制帧是：
//
//	[1 字节类型][4 字节连接号，大端][载荷]
//
// 类型 1 = 有手机连进来（中继 → daemon），2 = 数据（双向，载荷就是手机那条连接上的一个
// 二进制消息），3 = 这条虚连接结束（双向）。
const (
	relayFrameOpen  byte = 1
	relayFrameData  byte = 2
	relayFrameClose byte = 3
	relayHeaderLen       = 5

	relayMaxConns         = 16
	relayInboxSize        = 64
	relayReadLimit        = securePacketMax + relayHeaderLen
	relayDialTimeout      = 15 * time.Second
	relayHandshakeTimeout = 10 * time.Second
	relayWriteTimeout     = 15 * time.Second
	relayPingEvery        = 25 * time.Second
	relayPingTimeout      = 10 * time.Second
	// 一次连接维持超过这个时长，下次断开就从最短的间隔开始重连。
	relayStableAfter = 30 * time.Second
)

// 重连间隔（秒）。断开后逐步放慢，避免中继不可用时空转。
var relayBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 30 * time.Second}

// relayTarget 是一次中继连接所依据的配置；配置变了就断开重连。
type relayTarget struct {
	url    string // https://relay.example.com
	secret string
	key    string
}

func (t relayTarget) active() bool { return t.url != "" && t.secret != "" }

func relayTargetOf(cfg Config) relayTarget {
	if !cfg.Enabled || cfg.RelayURL == "" {
		return relayTarget{}
	}
	return relayTarget{url: cfg.RelayURL, secret: cfg.RelaySecret, key: cfg.RelayKey}
}

// relayRoom 由房间密钥算出房间号。手机只知道房间号，冒充不了 daemon；
// 中继用同样的算法核对 daemon 出示的密钥，自己不需要存任何东西。
func relayRoom(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// normalizeRelayURL 校验中继地址，返回不带路径的 scheme://host。
// 必须是 https；只有本机地址允许 http，方便用 wrangler dev 调试。
func normalizeRelayURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("中继地址不合法，应形如 https://relay.example.workers.dev")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("中继地址只需要填到域名，不要带路径或参数")
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("中继地址必须是 https")
		}
	default:
		return "", fmt.Errorf("中继地址必须是 https")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

func relayDaemonURL(t relayTarget) string {
	return "ws" + strings.TrimPrefix(t.url, "http") + "/v1/daemon/" + relayRoom(t.secret)
}

// relayLink 是到中继的一条 WebSocket，以及上面的所有虚连接。
type relayLink struct {
	ws *websocket.Conn
	// ending 在到中继的这条连接开始结束时关闭（关掉了远程访问、换了配置、daemon 退出、连接断了）。
	ending <-chan struct{}

	mu    sync.Mutex
	conns map[uint32]*relayConn
}

func (l *relayLink) writeFrame(ctx context.Context, kind byte, id uint32, payload []byte) error {
	frame := make([]byte, relayHeaderLen+len(payload))
	frame[0] = kind
	binary.BigEndian.PutUint32(frame[1:], id)
	copy(frame[relayHeaderLen:], payload)
	wctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	err := l.ws.Write(wctx, websocket.MessageBinary, frame)
	if err != nil {
		// 写不出去说明这条链路已经不可用；直接关掉，读循环会随之结束并触发重连。
		_ = l.ws.CloseNow()
	}
	return err
}

func (l *relayLink) get(id uint32) *relayConn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conns[id]
}

func (l *relayLink) isEnding() bool {
	select {
	case <-l.ending:
		return true
	default:
		return false
	}
}

func (l *relayLink) closeAll() {
	l.mu.Lock()
	conns := make([]*relayConn, 0, len(l.conns))
	for _, c := range l.conns {
		conns = append(conns, c)
	}
	l.mu.Unlock()
	for _, c := range conns {
		c.shut(false)
	}
}

// relayConn 是中继上的一条虚连接，对应一台手机的一条 WebSocket。
type relayConn struct {
	id    uint32
	link  *relayLink
	inbox chan []byte
	done  chan struct{}
	once  sync.Once
}

func (c *relayConn) ReadPacket(ctx context.Context) ([]byte, error) {
	select {
	case p := <-c.inbox:
		return p, nil
	case <-c.done:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *relayConn) WritePacket(ctx context.Context, p []byte) error {
	select {
	case <-c.done:
		return io.ErrClosedPipe
	default:
	}
	return c.link.writeFrame(ctx, relayFrameData, c.id, p)
}

func (c *relayConn) Close(string) error {
	c.shut(true)
	return nil
}

// shut 结束这条虚连接；notify 为 true 时告诉中继把手机那头也断开。
func (c *relayConn) shut(notify bool) {
	c.once.Do(func() {
		close(c.done)
		c.link.mu.Lock()
		delete(c.link.conns, c.id)
		c.link.mu.Unlock()
		// 整条连接在结束时不单独通知：中继发现 Mac 断线后会告诉每台手机「Mac 不在线」（4001）。
		// 各条虚连接的会话此时也在收尾并调用 Close，抢在前面发出去的话，手机看到的原因就成了「被 Mac 断开」。
		if notify && !c.link.isEnding() {
			_ = c.link.writeFrame(context.Background(), relayFrameClose, c.id, nil)
		}
	})
}

func (g *Gateway) setRelayState(connected bool, errText string) {
	g.mu.Lock()
	g.relayOn, g.relayErr = connected, errText
	g.mu.Unlock()
}

// runRelay 按配置维持到中继的连接：没配置就等着，断了就重连，配置变了就换。
func (g *Gateway) runRelay(ctx context.Context) {
	attempt := 0
	for {
		target := relayTargetOf(g.store.Snapshot())
		if !target.active() {
			g.setRelayState(false, "")
			select {
			case <-ctx.Done():
				return
			case <-g.relayWake:
			}
			attempt = 0
			continue
		}
		started := time.Now()
		err := g.relaySession(ctx, target)
		if ctx.Err() != nil {
			g.setRelayState(false, "")
			return
		}
		if relayTargetOf(g.store.Snapshot()) != target {
			// 是配置变化导致的断开，不算失败，立刻按新配置来。
			attempt = 0
			continue
		}
		if time.Since(started) >= relayStableAfter {
			attempt = 0
		}
		text := "连接已断开，正在重连"
		if err != nil {
			text = err.Error()
		}
		g.setRelayState(false, text)
		delay := relayBackoff[min(attempt, len(relayBackoff)-1)]
		if g.relayRetry > 0 {
			delay = g.relayRetry
		}
		attempt++
		select {
		case <-ctx.Done():
			g.setRelayState(false, "")
			return
		case <-g.relayWake:
		case <-time.After(delay):
		}
	}
}

func relayDialError(resp *http.Response, err error) error {
	if resp != nil {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return errors.New("中继拒绝了连接，请检查访问密钥")
		case http.StatusNotFound:
			return errors.New("这个地址上没有 Hivetty 中继，请检查中继地址")
		}
	}
	return fmt.Errorf("连不上中继：%w", err)
}

// relaySession 建立一次中继连接并一直服务到断开。返回 nil 表示正常断开。
func (g *Gateway) relaySession(ctx context.Context, target relayTarget) error {
	static, err := g.store.staticKey()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	header := http.Header{"Authorization": {"Bearer " + target.secret}}
	if target.key != "" {
		header.Set("X-Relay-Key", target.key)
	}
	dctx, cancelDial := context.WithTimeout(ctx, relayDialTimeout)
	ws, resp, err := websocket.Dial(dctx, relayDaemonURL(target), &websocket.DialOptions{HTTPHeader: header})
	cancelDial()
	if err != nil {
		return relayDialError(resp, err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(relayReadLimit)

	link := &relayLink{ws: ws, ending: ctx.Done(), conns: map[uint32]*relayConn{}}
	defer link.closeAll()
	g.setRelayState(true, "")
	if g.beginRelayUpdate(target.url, false) {
		go g.runRelayUpdate(target.url)
	}

	// 配置变了就结束这次连接，由 runRelay 按新配置重连。返回前等它退出，
	// 免得它在连接结束后还抢走一个本该由 runRelay 收到的唤醒信号。
	watcherDone := make(chan struct{})
	defer func() { cancel(); <-watcherDone }()
	go func() {
		defer close(watcherDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-g.relayWake:
				if relayTargetOf(g.store.Snapshot()) != target {
					cancel()
					return
				}
			}
		}
	}()
	// 定时 ping：既防止中间的 NAT 和代理因为空闲掐掉连接，也能及时发现连接已经死了。
	go func() {
		tick := time.NewTicker(relayPingEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				pctx, cancelPing := context.WithTimeout(ctx, relayPingTimeout)
				err := ws.Ping(pctx)
				cancelPing()
				if err != nil {
					_ = ws.CloseNow()
					return
				}
			}
		}
	}()

	prologue := securePrologue(relayRoom(target.secret))
	for {
		kind, frame, err := ws.Read(ctx)
		if err != nil {
			if ctx.Err() != nil || websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return fmt.Errorf("中继连接断开：%w", err)
		}
		if kind != websocket.MessageBinary || len(frame) < relayHeaderLen {
			continue
		}
		id, payload := binary.BigEndian.Uint32(frame[1:]), frame[relayHeaderLen:]
		switch frame[0] {
		case relayFrameOpen:
			g.relayOpen(ctx, link, id, static, prologue)
		case relayFrameData:
			c := link.get(id)
			if c == nil {
				continue
			}
			select {
			case c.inbox <- payload:
			default:
				// 手机发得比我们处理得快到这种程度，不正常，断开它。
				c.shut(true)
			}
		case relayFrameClose:
			if c := link.get(id); c != nil {
				c.shut(false)
			}
		}
	}
}

// relayOpen 为新连进来的手机起一条虚连接。只由读循环调用，所以不会和自己并发。
func (g *Gateway) relayOpen(ctx context.Context, link *relayLink, id uint32, static noise.DHKey, prologue []byte) {
	if old := link.get(id); old != nil {
		// 中继不会重复使用还活着的连接号；真出现了，说明旧的那条已经没用了。
		old.shut(false)
	}
	c := &relayConn{id: id, link: link, inbox: make(chan []byte, relayInboxSize), done: make(chan struct{})}
	link.mu.Lock()
	full := len(link.conns) >= relayMaxConns
	if !full {
		link.conns[id] = c
	}
	link.mu.Unlock()
	if full {
		_ = link.writeFrame(ctx, relayFrameClose, id, nil)
		return
	}
	go func() {
		defer c.shut(true)
		hctx, cancel := context.WithTimeout(ctx, relayHandshakeTimeout)
		sc, err := acceptSecure(hctx, c, static, prologue, wsReadLimit)
		cancel()
		if err != nil {
			return
		}
		h := g.handlers()
		_ = Serve(ctx, sc, ServeOptions{
			Auth:          g.store.Authenticate,
			Dispatcher:    h,
			Features:      h.Features(),
			Subscribe:     g.backend.Subscribe,
			ServerVersion: g.version,
			ServerName:    g.name,
			OnAuthed:      g.reg.add,
			Pair:          g.relayPair,
		})
	}()
}

// relayPair 处理隧道里的配对请求。中继上看不到来源 IP，所以所有手机共用一个限额；
// 配对码本身有 128 位，并且连续输错 5 次就作废，限额只是多一层保险。
func (g *Gateway) relayPair(code, deviceName string) (Device, string, *Error) {
	if !g.pairLimit.allow("relay") {
		return Device{}, "", &Error{Code: CodeRateLimited, Message: "尝试次数过多，请稍后再试"}
	}
	dev, token, err := g.store.Redeem(code, deviceName)
	if err != nil {
		return Device{}, "", &Error{Code: CodePairingInvalid, Message: "配对码无效或已过期"}
	}
	return dev, token, nil
}
