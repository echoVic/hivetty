package remote

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

//go:embed web
var webFS embed.FS

func init() {
	// Go 的 MIME 表不认识 .webmanifest；配合 nosniff 必须给出明确类型。
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

const (
	defaultRetryEvery = 10 * time.Second
	wsReadLimit       = 128 << 10 // 协议层再按 64 KB 返回 too_large；这里只防止超大帧占内存
	pairBodyLimit     = 4 << 10
)

// hitLimiter 按 key 统计滑动窗口内的次数。
type hitLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newHitLimiter(max int, window time.Duration) *hitLimiter {
	return &hitLimiter{max: max, window: window, hits: map[string][]time.Time{}}
}

func (l *hitLimiter) countLocked(key string, now time.Time) int {
	kept := l.hits[key][:0]
	for _, at := range l.hits[key] {
		if now.Sub(at) < l.window {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.hits, key)
	} else {
		l.hits[key] = kept
	}
	return len(kept)
}

// allow 记一次并返回是否仍在限额内。
func (l *hitLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.countLocked(key, now) >= l.max {
		return false
	}
	l.hits[key] = append(l.hits[key], now)
	return true
}

func (l *hitLimiter) hit(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits[key] = append(l.hits[key], time.Now())
}

func (l *hitLimiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.countLocked(key, time.Now()) >= l.max
}

func (l *hitLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

// connRegistry 记录每台设备的现有连接：吊销设备时用来立即断开，推送通知时用来判断手机是不是正开着控制台。
type connRegistry struct {
	mu    sync.Mutex
	next  int
	byDev map[string]map[int]regConn
}

type regConn struct {
	sess  *Session
	close func()
}

func (r *connRegistry) add(sess *Session, closeConn func()) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	dev := sess.Device.ID
	if r.byDev == nil {
		r.byDev = map[string]map[int]regConn{}
	}
	if r.byDev[dev] == nil {
		r.byDev[dev] = map[int]regConn{}
	}
	r.next++
	id := r.next
	r.byDev[dev][id] = regConn{sess: sess, close: closeConn}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.byDev[dev], id)
	}
}

func (r *connRegistry) closeDevice(deviceID string) {
	r.mu.Lock()
	closers := make([]func(), 0, len(r.byDev[deviceID]))
	for _, c := range r.byDev[deviceID] {
		closers = append(closers, c.close)
	}
	r.mu.Unlock()
	for _, fn := range closers {
		fn()
	}
}

// foreground 报告这台设备是否有一条连接的页面在前台。
func (r *connRegistry) foreground(deviceID string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.byDev[deviceID] {
		if c.sess.foreground(now) {
			return true
		}
	}
	return false
}

// wsConn 把 WebSocket 适配成协议层的 Conn。
type wsConn struct{ c *websocket.Conn }

func (w *wsConn) ReadJSON(ctx context.Context, v any) error  { return wsjson.Read(ctx, w.c, v) }
func (w *wsConn) WriteJSON(ctx context.Context, v any) error { return wsjson.Write(ctx, w.c, v) }
func (w *wsConn) Close(reason string) error {
	return w.c.Close(websocket.StatusNormalClosure, reason)
}

// Gateway 是远程访问的 HTTP/WebSocket 网关。它按配置监听一个地址；
// 绑定失败不影响 daemon，定时重试直到成功。
type Gateway struct {
	store      *Store
	backend    Backend
	images     *ImageStore // 手机上传的图片，所有连接共用
	version    string
	name       string // 这台 Mac 给人看的名字，握手时告诉手机
	reg        *connRegistry
	push       *Notifier // 把工作区通知推到配对的手机
	pairLimit  *hitLimiter
	authLimit  *hitLimiter
	retryEvery time.Duration
	wake       chan struct{}
	relayWake  chan struct{}
	relayRetry time.Duration // 测试用：大于 0 时固定用这个重连间隔

	ctx           context.Context      // Start 传入的；daemon 退出时取消，部署和自动更新随之停下
	secrets       secretStore          // 一键部署用的 Token
	tuneDeploy    func(*relayDeployer) // 测试用：缩短等待、换掉访问中继的 HTTP 客户端
	relayConfigMu sync.Mutex           // 串行保存中继配置和钥匙串条目

	mu            sync.Mutex
	srv           *http.Server
	stopConns     context.CancelFunc
	wantAddr      string
	listenOn      string
	listenErr     string
	relayOn       bool
	relayErr      string
	deploy        *DeployStatus // 最近一次一键部署
	deployBusy    bool
	updating      bool            // 正在检查或更新一键部署的中继
	updateChecked map[string]bool // 本进程已经检查过自动更新的中继地址
}

func newGateway(store *Store, backend Backend, version string) *Gateway {
	g := &Gateway{
		store: store, backend: backend, version: version, name: computerName(),
		images:        NewImageStore(DefaultImageDir()),
		reg:           &connRegistry{},
		pairLimit:     newHitLimiter(5, time.Minute),
		authLimit:     newHitLimiter(10, time.Minute),
		retryEvery:    defaultRetryEvery,
		wake:          make(chan struct{}, 1),
		relayWake:     make(chan struct{}, 1),
		ctx:           context.Background(),
		updateChecked: make(map[string]bool),
		secrets:       defaultSecretStore(),
	}
	g.push = newNotifier(store, g.reg, backend)
	store.OnRevoke(g.reg.closeDevice)
	return g
}

func (g *Gateway) handlers() *Handlers {
	return &Handlers{Backend: g.backend, Images: g.images, Push: g.push}
}

// Start 创建网关并在后台按配置维持监听，ctx 取消时关闭。
func Start(ctx context.Context, store *Store, backend Backend, version string) *Gateway {
	g := newGateway(store, backend, version)
	g.ctx = ctx
	go g.run(ctx)
	go g.runRelay(ctx)
	go g.push.run(ctx)
	return g
}

// Apply 让网关立即按最新配置重新对齐监听状态和中继连接。
func (g *Gateway) Apply() {
	for _, ch := range []chan struct{}{g.wake, g.relayWake} {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// RelayState 返回是否已连上中继，以及最近一次失败的原因。
func (g *Gateway) RelayState() (connected bool, errText string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.relayOn, g.relayErr
}

// Addr 返回实际监听地址（host:port），未监听时为空。
func (g *Gateway) Addr() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listenOn
}

// ListenError 返回最近一次绑定失败的原因，正常时为空。
func (g *Gateway) ListenError() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listenErr
}

func (g *Gateway) run(ctx context.Context) {
	tick := time.NewTicker(g.retryEvery)
	defer tick.Stop()
	for {
		g.reconcile()
		select {
		case <-ctx.Done():
			g.stop()
			return
		case <-g.wake:
		case <-tick.C:
		}
	}
}

func (g *Gateway) reconcile() {
	cfg := g.store.Snapshot()
	want := ""
	if cfg.Enabled && cfg.BindAddr != "" {
		want = net.JoinHostPort(cfg.BindAddr, strconv.Itoa(cfg.Port))
	}
	g.mu.Lock()
	running, cur := g.srv != nil, g.wantAddr
	g.mu.Unlock()
	if running && cur == want {
		return
	}
	if running {
		g.stop()
	}
	if want == "" {
		g.mu.Lock()
		g.listenErr = ""
		g.mu.Unlock()
		return
	}
	ln, err := net.Listen("tcp", want)
	if err != nil {
		g.mu.Lock()
		g.listenErr = err.Error()
		g.mu.Unlock()
		return
	}
	connCtx, stopConns := context.WithCancel(context.Background())
	srv := &http.Server{Handler: g.handler(connCtx), ReadHeaderTimeout: 5 * time.Second}
	g.mu.Lock()
	g.srv, g.stopConns, g.wantAddr, g.listenOn, g.listenErr = srv, stopConns, want, ln.Addr().String(), ""
	g.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
}

func (g *Gateway) stop() {
	g.mu.Lock()
	srv, stopConns := g.srv, g.stopConns
	g.srv, g.stopConns, g.wantAddr, g.listenOn = nil, nil, "", ""
	g.mu.Unlock()
	if srv == nil {
		return
	}
	stopConns() // WebSocket 连接已被劫持，Shutdown 管不到，靠取消它们的 ctx 来断开
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func (g *Gateway) handler(connCtx context.Context) http.Handler {
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err) // 内嵌目录缺失属于构建错误
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("POST /pair", g.handlePair)
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) { g.handleWS(connCtx, w, r) })

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.hostAllowed(r.Host) {
			http.Error(w, "Host not allowed", http.StatusForbidden)
			return
		}
		h := w.Header()
		// r.Host 已通过白名单校验，可以安全地写进 CSP；显式列出 ws/wss 是因为旧版 Safari 的 'self' 不含 WebSocket。
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' ws://"+r.Host+" wss://"+r.Host+
			"; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// hostAllowed 只接受实际监听地址，以及配置的主机名白名单（带不带端口都行）。挡住 DNS 重绑定。
func (g *Gateway) hostAllowed(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if host == strings.ToLower(g.Addr()) {
		return true
	}
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	for _, allowed := range g.store.Snapshot().Hostnames {
		if name == strings.ToLower(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

// sameOrigin 要求带 Origin 的请求必须与 Host 同源。浏览器的跨站请求一定带 Origin；
// 不带 Origin 的是非浏览器客户端，它们本来就能伪造任何请求头，靠 token 把关。
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *Gateway) handlePair(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if !g.pairLimit.allow(clientIP(r)) {
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"error": CodeRateLimited})
		return
	}
	var body struct {
		Code       string `json:"code"`
		DeviceName string `json:"device_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, pairBodyLimit)).Decode(&body); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": CodeBadParams})
		return
	}
	dev, token, err := g.store.Redeem(body.Code, body.DeviceName)
	if err != nil {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "pairing_invalid"})
		return
	}
	writeJSONStatus(w, http.StatusOK, map[string]string{"device_id": dev.ID, "token": token})
}

func (g *Gateway) handleWS(connCtx context.Context, w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if g.authLimit.blocked(ip) {
		http.Error(w, CodeRateLimited, http.StatusTooManyRequests)
		return
	}
	// Origin 已由 sameOrigin 校验，这里关掉库自带的检查，避免两套规则不一致。
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(wsReadLimit)
	h := g.handlers()
	_ = Serve(connCtx, &wsConn{c: c}, ServeOptions{
		Auth:          g.store.Authenticate,
		Dispatcher:    h,
		Features:      h.Features(),
		Subscribe:     g.backend.Subscribe,
		ServerVersion: g.version,
		ServerName:    g.name,
		OnAuthResult: func(ok bool) {
			if ok {
				g.authLimit.reset(ip)
			} else {
				g.authLimit.hit(ip)
			}
		},
		OnAuthed: g.reg.add,
	})
}
