package remote

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/flynn/noise"
)

// fakeRelay 用 Go 复刻中继 Worker 的转发规则（relay/src/index.js），让 daemon 这一侧
// 能在单元测试里跑完整链路。两边的规则必须保持一致。
type fakeRelay struct {
	srv       *httptest.Server
	accessKey string

	mu      sync.Mutex
	daemons map[string]*websocket.Conn
	clients map[string]map[uint32]*websocket.Conn
	nextID  uint32
	version string // 空表示没有版本接口（旧中继）
}

func newFakeRelay(t *testing.T, accessKey string) *fakeRelay {
	t.Helper()
	r := &fakeRelay{accessKey: accessKey, daemons: map[string]*websocket.Conn{}, clients: map[string]map[uint32]*websocket.Conn{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/version", r.handleVersion)
	mux.HandleFunc("GET /v1/daemon/{room}", r.handleDaemon)
	mux.HandleFunc("GET /v1/client/{room}", r.handleClient)
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

func (r *fakeRelay) handleVersion(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	v := r.version
	r.mu.Unlock()
	if v == "" {
		http.NotFound(w, req)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"version": v})
}

func relayFrame(kind byte, id uint32, payload []byte) []byte {
	frame := make([]byte, relayHeaderLen+len(payload))
	frame[0] = kind
	binary.BigEndian.PutUint32(frame[1:], id)
	copy(frame[relayHeaderLen:], payload)
	return frame
}

func (r *fakeRelay) handleDaemon(w http.ResponseWriter, req *http.Request) {
	room := req.PathValue("room")
	secret := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if relayRoom(secret) != room || (r.accessKey != "" && req.Header.Get("X-Relay-Key") != r.accessKey) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	c, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(relayReadLimit)
	r.mu.Lock()
	old := r.daemons[room]
	r.daemons[room] = c
	r.mu.Unlock()
	if old != nil {
		go old.Close(4000, "replaced")
	}
	ctx := req.Context()
	for {
		_, frame, err := c.Read(ctx)
		if err != nil {
			break
		}
		if len(frame) < relayHeaderLen {
			continue
		}
		id := binary.BigEndian.Uint32(frame[1:])
		r.mu.Lock()
		client := r.clients[room][id]
		r.mu.Unlock()
		if client == nil {
			continue
		}
		switch frame[0] {
		case relayFrameData:
			_ = client.Write(ctx, websocket.MessageBinary, frame[relayHeaderLen:])
		case relayFrameClose:
			// Close 会等对端回 close 帧；放到后台，免得一台不再读取的手机卡住整条转发。
			go client.Close(4002, "closed by daemon")
		}
	}
	r.mu.Lock()
	var orphans []*websocket.Conn
	if r.daemons[room] == c {
		delete(r.daemons, room)
		for _, client := range r.clients[room] {
			orphans = append(orphans, client)
		}
	}
	r.mu.Unlock()
	for _, client := range orphans {
		go client.Close(4001, "daemon offline")
	}
}

func (r *fakeRelay) handleClient(w http.ResponseWriter, req *http.Request) {
	room := req.PathValue("room")
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(securePacketMax)
	r.mu.Lock()
	daemon := r.daemons[room]
	r.nextID++
	id := r.nextID
	if daemon != nil {
		if r.clients[room] == nil {
			r.clients[room] = map[uint32]*websocket.Conn{}
		}
		r.clients[room][id] = c
	}
	r.mu.Unlock()
	if daemon == nil {
		_ = c.Close(4001, "daemon offline")
		return
	}
	ctx := req.Context()
	_ = daemon.Write(ctx, websocket.MessageBinary, relayFrame(relayFrameOpen, id, nil))
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			break
		}
		_ = daemon.Write(ctx, websocket.MessageBinary, relayFrame(relayFrameData, id, data))
	}
	r.mu.Lock()
	delete(r.clients[room], id)
	r.mu.Unlock()
	_ = daemon.Write(context.Background(), websocket.MessageBinary, relayFrame(relayFrameClose, id, nil))
}

// dropDaemon 从中继这一侧掐断 daemon 的连接，模拟网络中断。
func (r *fakeRelay) dropDaemon() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.daemons {
		_ = c.CloseNow()
	}
}

func (r *fakeRelay) daemonCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.daemons)
}

type relayGateway struct {
	g     *Gateway
	store *Store
	fb    *fakeBackend
	relay *fakeRelay
}

// startRelayGateway 启动一个只走中继、不监听任何端口的网关，连到假中继。
func startRelayGateway(t *testing.T, relay *fakeRelay, key string) *relayGateway {
	t.Helper()
	rg := startRelayGatewayAt(t, relay.srv.URL, key)
	rg.relay = relay
	return rg
}

func startRelayGatewayAt(t *testing.T, relayURL, key string) *relayGateway {
	t.Helper()
	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fb := newFakeBackend()
	g := newGateway(store, fb, "0.4.0-test")
	g.relayRetry = 30 * time.Millisecond
	go g.run(ctx)
	go g.runRelay(ctx)
	if err := g.Configure(Settings{Enabled: true, RelayURL: &relayURL, RelayKey: &key}); err != nil {
		t.Fatal(err)
	}
	return &relayGateway{g: g, store: store, fb: fb}
}

func (rg *relayGateway) waitConnected(t *testing.T) {
	t.Helper()
	waitUntil(t, "daemon 连上中继", func() bool { on, _ := rg.g.RelayState(); return on })
}

// relayPhone 是测试里的手机：经假中继连到 daemon，并以发起方身份完成 Noise NK 握手。
type relayPhone struct {
	t    *testing.T
	ws   *websocket.Conn
	send *noise.CipherState
	recv *noise.CipherState
}

type pairLink struct{ base, code, pk, room string }

func parsePairLink(t *testing.T, raw string) pairLink {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q, err := url.ParseQuery(u.Fragment)
	if err != nil {
		t.Fatal(err)
	}
	return pairLink{base: u.Scheme + "://" + u.Host, code: q.Get("pair"), pk: q.Get("pk"), room: q.Get("room")}
}

// relayPhoneTimeout 是测试手机每次连接、收、发的超时。本机的假中继很快；经真实 Cloudflare 的测试会调大。
var relayPhoneTimeout = 3 * time.Second

func dialRelayPhone(t *testing.T, link pairLink) (*relayPhone, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), relayPhoneTimeout)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(link.base, "http")+"/v1/client/"+link.room, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	ws.SetReadLimit(securePacketMax)
	pub, err := base64.RawURLEncoding.DecodeString(link.pk)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite: noiseSuite, Random: rand.Reader, Pattern: noise.HandshakeNK, Initiator: true,
		Prologue: securePrologue(link.room), PeerStatic: pub,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, first); err != nil {
		return nil, err
	}
	_, reply, err := ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	_, send, recv, err := hs.ReadMessage(nil, reply)
	if err != nil {
		return nil, err
	}
	return &relayPhone{t: t, ws: ws, send: send, recv: recv}, nil
}

func (p *relayPhone) write(v any) {
	p.t.Helper()
	msg, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), relayPhoneTimeout)
	defer cancel()
	for {
		n, flag := len(msg), chunkFinal
		if n > secureChunkSize {
			n, flag = secureChunkSize, chunkMore
		}
		packet, err := p.send.Encrypt(nil, nil, append([]byte{flag}, msg[:n]...))
		if err != nil {
			p.t.Fatal(err)
		}
		if err := p.ws.Write(ctx, websocket.MessageBinary, packet); err != nil {
			p.t.Fatalf("手机发送失败: %v", err)
		}
		if msg = msg[n:]; flag == chunkFinal {
			return
		}
	}
}

// read 读一条完整消息；连接被断开时返回错误。packets 是这条消息用了几个密文包。
func (p *relayPhone) read() (msg map[string]any, packets int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), relayPhoneTimeout)
	defer cancel()
	var raw []byte
	for {
		_, packet, err := p.ws.Read(ctx)
		if err != nil {
			return nil, packets, err
		}
		plain, err := p.recv.Decrypt(nil, nil, packet)
		if err != nil {
			return nil, packets, err
		}
		packets++
		raw = append(raw, plain[1:]...)
		if plain[0] == chunkFinal {
			break
		}
	}
	return msg, packets, json.Unmarshal(raw, &msg)
}

func (p *relayPhone) mustRead() map[string]any {
	p.t.Helper()
	msg, _, err := p.read()
	if err != nil {
		p.t.Fatalf("手机读取失败: %v", err)
	}
	return msg
}

// pairedPhone 走完「配对 → hello → ready」，返回已就绪的手机和它的设备 token。
func (rg *relayGateway) pairedPhone(t *testing.T) (*relayPhone, pairLink, string, string) {
	t.Helper()
	rg.waitConnected(t)
	p, err := rg.g.NewPairing(ViaRelay)
	if err != nil {
		t.Fatal(err)
	}
	link := parsePairLink(t, p.URL)
	phone, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatalf("握手应成功: %v", err)
	}
	phone.write(map[string]any{"type": "pair", "code": link.code, "device_name": "测试手机"})
	paired := phone.mustRead()
	token, _ := paired["token"].(string)
	deviceID, _ := paired["device_id"].(string)
	if paired["type"] != "paired" || token == "" || deviceID == "" {
		t.Fatalf("应返回 paired 和 token，实际 %v", paired)
	}
	phone.write(map[string]any{"type": "hello", "v": 1, "token": token})
	ready := phone.mustRead()
	if ready["type"] != "ready" {
		t.Fatalf("应返回 ready，实际 %v", ready)
	}
	if features, _ := ready["features"].([]any); !slices.Contains(features, any(FeatureImages)) {
		t.Fatalf("经中继的握手也应声明支持图片: %v", ready["features"])
	}
	return phone, link, token, deviceID
}

func TestRelayPairHelloRequestAndEvent(t *testing.T) {
	rg := startRelayGateway(t, newFakeRelay(t, ""), "")
	phone, link, _, _ := rg.pairedPhone(t)

	if link.base != rg.relay.srv.URL || link.room != relayRoom(rg.store.Snapshot().RelaySecret) {
		t.Fatalf("配对链接应指向中继和本机的房间: %+v", link)
	}
	if devs := rg.store.Snapshot().Devices; len(devs) != 1 || devs[0].Name != "测试手机" {
		t.Fatalf("应登记一台设备，实际 %+v", devs)
	}

	phone.write(map[string]any{"id": 7, "method": "workspaces.list"})
	resp := phone.mustRead()
	list, _ := resp["result"].([]any)
	if resp["id"] != float64(7) || len(list) != 1 {
		t.Fatalf("应返回工作区列表，实际 %v", resp)
	}

	rg.fb.events <- Event{Type: "workspace.changed", Data: map[string]string{"wid": "ws-1"}}
	if ev := phone.mustRead(); ev["event"] != "workspace.changed" {
		t.Fatalf("应推送事件，实际 %v", ev)
	}
}

func TestRelayReusesTokenAndRejectsBadOnes(t *testing.T) {
	rg := startRelayGateway(t, newFakeRelay(t, ""), "")
	_, link, token, _ := rg.pairedPhone(t)

	again, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatal(err)
	}
	again.write(map[string]any{"type": "hello", "v": 1, "token": token})
	if ready := again.mustRead(); ready["type"] != "ready" {
		t.Fatalf("已配对的设备应能直接 hello，实际 %v", ready)
	}

	bad, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatal(err)
	}
	bad.write(map[string]any{"type": "hello", "v": 1, "token": "not-a-token"})
	if msg := bad.mustRead(); msg["type"] != "error" || msg["code"] != CodeUnauthorized {
		t.Fatalf("错误的 token 应被拒绝，实际 %v", msg)
	}

	// 配对码只能用一次。
	reuse, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatal(err)
	}
	reuse.write(map[string]any{"type": "pair", "code": link.code, "device_name": "第二台"})
	if msg := reuse.mustRead(); msg["type"] != "error" || msg["code"] != CodePairingInvalid {
		t.Fatalf("用过的配对码应被拒绝，实际 %v", msg)
	}
	if n := len(rg.store.Snapshot().Devices); n != 1 {
		t.Fatalf("不应多出设备，实际 %d 台", n)
	}
}

// 拿错公钥（或者根本不是我们的客户端）时，daemon 解不开握手包，直接断开，一个字节都不回。
func TestRelayDropsClientsThatFailTheHandshake(t *testing.T) {
	rg := startRelayGateway(t, newFakeRelay(t, ""), "")
	_, link, _, _ := rg.pairedPhone(t)

	other, err := noiseSuite.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongKey := link
	wrongKey.pk = base64.RawURLEncoding.EncodeToString(other.Public)
	if _, err := dialRelayPhone(t, wrongKey); websocket.CloseStatus(err) != 4002 {
		t.Fatalf("公钥不对时应被 daemon 断开（4002），实际 %v", err)
	}

	// 握手和房间号绑定：把握手包原样发到别的房间不会成功。这里用错误的房间号生成握手包。
	wrongRoom := link
	wrongRoom.room = relayRoom("someone-else")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pub, _ := base64.RawURLEncoding.DecodeString(link.pk)
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite: noiseSuite, Random: rand.Reader, Pattern: noise.HandshakeNK, Initiator: true,
		Prologue: securePrologue(wrongRoom.room), PeerStatic: pub,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, _, _, _ := hs.WriteMessage(nil, nil)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(link.base, "http")+"/v1/client/"+link.room, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_ = ws.Write(ctx, websocket.MessageBinary, first)
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != 4002 {
		t.Fatalf("为别的房间生成的握手包应被拒绝，实际 %v", err)
	}
}

func TestRelaySplitsLargeMessagesIntoChunks(t *testing.T) {
	rg := startRelayGateway(t, newFakeRelay(t, ""), "")
	rg.fb.diffText = strings.Repeat("+改动\n", 40000) // 约 320 KB，远超一个密文包
	phone, _, _, _ := rg.pairedPhone(t)

	phone.write(map[string]any{"id": 1, "method": "workspace.diff", "params": map[string]string{"wid": "ws-1"}})
	resp, packets, err := phone.read()
	if err != nil {
		t.Fatal(err)
	}
	files := resp["result"].(map[string]any)["files"].([]any)
	if got := files[0].(map[string]any)["text"]; got != rg.fb.diffText {
		t.Fatalf("大消息应完整送达，实际长度 %d", len(got.(string)))
	}
	if packets < 5 {
		t.Fatalf("大消息应拆成多个密文包，实际 %d 个", packets)
	}

	// 手机发来的消息同样可以分块，但总长有上限。
	phone.write(map[string]any{"id": 2, "method": "workspace.send", "params": map[string]string{"wid": "ws-1", "text": strings.Repeat("x", 70000)}})
	if resp := phone.mustRead(); resp["id"] != float64(2) || resp["error"].(map[string]any)["code"] != CodeTooLarge {
		t.Fatalf("超过 64 KB 的参数应返回 too_large，实际 %v", resp)
	}
	phone.write(map[string]any{"id": 3, "method": "workspace.send", "params": map[string]string{"wid": "ws-1", "text": strings.Repeat("x", wsReadLimit)}})
	if _, _, err := phone.read(); websocket.CloseStatus(err) != 4002 {
		t.Fatalf("超过读取上限的消息应导致断开，实际 %v", err)
	}
}

func TestRelayRevokeClosesTheConnection(t *testing.T) {
	rg := startRelayGateway(t, newFakeRelay(t, ""), "")
	phone, _, _, deviceID := rg.pairedPhone(t)
	if err := rg.store.Revoke(deviceID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := phone.read(); websocket.CloseStatus(err) != 4002 {
		t.Fatalf("设备被移除后连接应被断开，实际 %v", err)
	}
}

func TestRelayReconnectsAndFollowsConfig(t *testing.T) {
	rg := startRelayGateway(t, newFakeRelay(t, ""), "")
	phone, link, token, _ := rg.pairedPhone(t)

	rg.relay.dropDaemon()
	if _, _, err := phone.read(); websocket.CloseStatus(err) != 4001 {
		t.Fatalf("daemon 掉线时手机应收到 4001，实际 %v", err)
	}
	waitUntil(t, "daemon 重新连上中继", func() bool {
		on, _ := rg.g.RelayState()
		return on && rg.relay.daemonCount() == 1
	})
	back, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatalf("重连后手机应能再次握手: %v", err)
	}
	back.write(map[string]any{"type": "hello", "v": 1, "token": token})
	if ready := back.mustRead(); ready["type"] != "ready" {
		t.Fatalf("重连后应能照常使用，实际 %v", ready)
	}

	// 关掉远程访问：中继连接随之断开，手机被踢下线。
	if err := rg.g.Configure(Settings{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "关闭后断开中继", func() bool {
		on, _ := rg.g.RelayState()
		return !on && rg.relay.daemonCount() == 0
	})
	if _, _, err := back.read(); err == nil {
		t.Fatal("关闭远程访问后手机连接应断开")
	}
	if st := rg.g.Status(); st.RelayURL != rg.relay.srv.URL || st.RelayConnected || st.RelayError != "" {
		t.Fatalf("关闭后应保留中继地址且没有报错: %+v", st)
	}

	// 手机在 daemon 不在线时连进来，中继直接告诉它 4001。
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(link.base, "http")+"/v1/client/"+link.room, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != 4001 {
		t.Fatalf("daemon 不在线时应收到 4001，实际 %v", err)
	}
}

func TestRelayAccessKey(t *testing.T) {
	relay := newFakeRelay(t, "s3cret")
	rg := startRelayGateway(t, relay, "wrong")
	waitUntil(t, "访问密钥不对时给出原因", func() bool {
		on, errText := rg.g.RelayState()
		return !on && strings.Contains(errText, "访问密钥")
	})
	st := rg.g.Status()
	if !st.RelayKeySet || st.RelayConnected {
		t.Fatalf("状态应显示已设置密钥但未连接: %+v", st)
	}
	key := "s3cret"
	if err := rg.g.Configure(Settings{Enabled: true, RelayKey: &key}); err != nil {
		t.Fatal(err)
	}
	rg.waitConnected(t)
	if _, errText := rg.g.RelayState(); errText != "" {
		t.Fatalf("连上后不应再有报错，实际 %q", errText)
	}
}

func TestNormalizeRelayURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                                  "",
		"  https://Relay.Example.dev/  ":    "https://relay.example.dev",
		"https://relay.example.dev:8443":    "https://relay.example.dev:8443",
		"http://localhost:8787":             "http://localhost:8787",
		"http://127.0.0.1:8787/":            "http://127.0.0.1:8787",
		"http://relay.example.dev":          "!",
		"http://10.0.0.5:8787":              "!",
		"relay.example.dev":                 "!",
		"wss://relay.example.dev":           "!",
		"https://relay.example.dev/room":    "!",
		"https://relay.example.dev/?a=1":    "!",
		"https://user:pw@relay.example.dev": "!",
	} {
		got, err := normalizeRelayURL(in)
		if want == "!" {
			if err == nil {
				t.Errorf("%q 应被拒绝，实际得到 %q", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("normalizeRelayURL(%q) = %q, %v；应为 %q", in, got, err, want)
		}
	}
}

func TestRelaySettingsThroughLocalAPI(t *testing.T) {
	g, srv := newLocalAPI(t)
	var st Status

	// 只填中继、不选绑定地址，也可以开启。
	code := doJSON(t, http.MethodPut, srv.URL+"/api/v1/remote", map[string]any{"enabled": true, "relay_url": "https://relay.example.dev/", "relay_key": "k"}, &st)
	if code != http.StatusOK || st.RelayURL != "https://relay.example.dev" || !st.RelayKeySet || st.Listening {
		t.Fatalf("应保存中继设置，实际 %d %+v", code, st)
	}
	cfg := g.store.Snapshot()
	if cfg.RelaySecret == "" || cfg.PrivateKey == "" {
		t.Fatal("填了中继地址后应生成房间密钥和 daemon 密钥")
	}

	// 旧版 GUI 保存时不带中继字段：中继设置保持原样。
	code = doJSON(t, http.MethodPut, srv.URL+"/api/v1/remote", map[string]any{"enabled": true}, &st)
	if code != http.StatusOK || st.RelayURL != "https://relay.example.dev" || !st.RelayKeySet {
		t.Fatalf("不带中继字段时应保持不变，实际 %d %+v", code, st)
	}
	if g.store.Snapshot().RelaySecret != cfg.RelaySecret {
		t.Fatal("房间密钥不应在保存设置时变化，否则已配对的手机会找不到房间")
	}

	var p Pairing
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/v1/remote/pairing", map[string]string{"via": "relay"}, &p); code != http.StatusOK {
		t.Fatalf("应能生成中继配对链接，实际 %d", code)
	}
	link := parsePairLink(t, p.URL)
	if link.base != "https://relay.example.dev" || link.code == "" || link.pk == "" || link.room != relayRoom(cfg.RelaySecret) {
		t.Fatalf("中继配对链接不对: %s", p.URL)
	}
	// 没有绑定地址时，不指定方式也走中继；明确要直连则报错。
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/v1/remote/pairing", nil, &p); code != http.StatusOK || !strings.HasPrefix(p.URL, "https://relay.example.dev/#pair=") {
		t.Fatalf("默认应走中继，实际 %d %s", code, p.URL)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/v1/remote/pairing", map[string]string{"via": "direct"}, nil); code != http.StatusConflict {
		t.Fatalf("没有绑定地址时直连配对应返回 409，实际 %d", code)
	}

	for _, bad := range []string{"http://relay.example.dev", "relay.example.dev", "https://relay.example.dev/x"} {
		if code := doJSON(t, http.MethodPut, srv.URL+"/api/v1/remote", map[string]any{"enabled": true, "relay_url": bad}, nil); code != http.StatusBadRequest {
			t.Fatalf("中继地址 %q 应被拒绝，实际 %d", bad, code)
		}
	}
	// 清空中继地址后，没有绑定地址就不能保持开启。
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/v1/remote", map[string]any{"enabled": true, "relay_url": ""}, nil); code != http.StatusBadRequest {
		t.Fatalf("既没有绑定地址也没有中继时不能开启，实际 %d", code)
	}
}

func TestServePairsBeforeHello(t *testing.T) {
	conn := newMemConn(16)
	done := make(chan error, 1)
	paired := Device{ID: "dev-1", Name: "手机"}
	go func() {
		done <- Serve(context.Background(), conn, ServeOptions{
			Auth:       func(token string) (Device, bool) { return paired, token == "tok" },
			Dispatcher: &Handlers{Backend: newFakeBackend()},
			Pair: func(code, name string) (Device, string, *Error) {
				if code != "good" {
					return Device{}, "", &Error{Code: CodePairingInvalid}
				}
				return paired, "tok", nil
			},
		})
	}()
	conn.in <- []byte(`{"type":"pair","code":"good","device_name":"手机"}`)
	var msg map[string]any
	_ = json.Unmarshal(<-conn.out, &msg)
	if msg["type"] != "paired" || msg["token"] != "tok" || msg["device_id"] != "dev-1" {
		t.Fatalf("应返回 paired，实际 %v", msg)
	}
	conn.in <- []byte(`{"type":"hello","v":1,"token":"tok"}`)
	_ = json.Unmarshal(<-conn.out, &msg)
	if msg["type"] != "ready" {
		t.Fatalf("配对后 hello 应返回 ready，实际 %v", msg)
	}
	_ = conn.Close("test")
	<-done

	// 没有配置 Pair 的连接（直连）不接受 pair 消息。
	direct := newMemConn(16)
	go func() {
		done <- Serve(context.Background(), direct, ServeOptions{
			Auth:       func(string) (Device, bool) { return Device{}, false },
			Dispatcher: &Handlers{Backend: newFakeBackend()},
		})
	}()
	direct.in <- []byte(`{"type":"pair","code":"good"}`)
	_ = json.Unmarshal(<-direct.out, &msg)
	if msg["type"] != "error" || msg["code"] != CodeUnauthorized {
		t.Fatalf("直连上的 pair 应被当作未授权，实际 %v", msg)
	}
	var perr *Error
	if err := <-done; !errors.As(err, &perr) || perr.Code != CodeUnauthorized {
		t.Fatalf("Serve 应以 unauthorized 结束，实际 %v", err)
	}
}

// 对着真正的中继 Worker 跑一遍同样的流程，确认它和上面的假中继行为一致。
// 先在 relay/ 目录里执行 npx wrangler dev，再用
//
//	HIVETTY_TEST_RELAY=http://127.0.0.1:8787 go test -run TestRelayAgainstRealWorker ./remote/
//
// 没有设置这个环境变量时跳过。
func TestRelayAgainstRealWorker(t *testing.T) {
	relayURL := os.Getenv("HIVETTY_TEST_RELAY")
	if relayURL == "" {
		t.Skip("未设置 HIVETTY_TEST_RELAY，跳过真实中继测试")
	}
	rg := startRelayGatewayAt(t, relayURL, os.Getenv("HIVETTY_TEST_RELAY_KEY"))
	rg.fb.diffText = strings.Repeat("+改动\n", 40000)
	// 版本接口：wrangler dev 起的中继没有 HIVETTY_VERSION，返回空字符串。
	if v, err := fetchRelayVersion(context.Background(), http.DefaultClient, relayURL); err != nil || v != "" {
		t.Fatalf("/v1/version 应返回空版本: %q %v", v, err)
	}
	phone, link, token, deviceID := rg.pairedPhone(t)

	phone.write(map[string]any{"id": 1, "method": "workspaces.list"})
	if resp := phone.mustRead(); resp["id"] != float64(1) || resp["result"] == nil {
		t.Fatalf("应返回工作区列表，实际 %v", resp)
	}
	rg.fb.events <- Event{Type: "workspace.changed", Data: map[string]string{"wid": "ws-1"}}
	if ev := phone.mustRead(); ev["event"] != "workspace.changed" {
		t.Fatalf("应推送事件，实际 %v", ev)
	}
	phone.write(map[string]any{"id": 2, "method": "workspace.diff", "params": map[string]string{"wid": "ws-1"}})
	resp, packets, err := phone.read()
	if err != nil || packets < 5 {
		t.Fatalf("大消息应拆成多个密文包送达: packets=%d err=%v", packets, err)
	}
	if got := resp["result"].(map[string]any)["files"].([]any)[0].(map[string]any)["text"]; got != rg.fb.diffText {
		t.Fatal("大消息内容不完整")
	}
	phone.write(map[string]any{"id": 3, "method": "workspace.commit", "params": map[string]string{
		"wid": "ws-1", "target": "reviewed-target", "message": "Commit over relay",
	}})
	if res := phone.mustRead(); res["id"] != float64(3) || res["error"] != nil || rg.fb.lastCall() != "Commit ws-1 reviewed-target Commit over relay" {
		t.Fatalf("encrypted relay commit: response=%v call=%q", res, rg.fb.lastCall())
	}
	phone.write(map[string]any{"id": 4, "method": "workspace.pr", "params": map[string]string{
		"wid": "ws-1", "target": "reviewed-target", "title": "Draft over relay", "base": "main",
	}})
	if res := phone.mustRead(); res["id"] != float64(4) || res["error"] != nil || rg.fb.lastCall() != "PR ws-1 reviewed-target Draft over relay  main" {
		t.Fatalf("encrypted relay PR: response=%v call=%q", res, rg.fb.lastCall())
	}

	// 两台手机同时在线，互不串线。
	second, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatal(err)
	}
	second.write(map[string]any{"type": "hello", "v": 1, "token": token})
	if ready := second.mustRead(); ready["type"] != "ready" {
		t.Fatalf("第二条连接应就绪，实际 %v", ready)
	}
	second.write(map[string]any{"id": 9, "method": "options.get"})
	if resp := second.mustRead(); resp["id"] != float64(9) {
		t.Fatalf("第二条连接应收到自己的响应，实际 %v", resp)
	}

	// 公钥不对：daemon 断开它，手机收到 4002。
	other, _ := noiseSuite.GenerateKeypair(rand.Reader)
	wrongKey := link
	wrongKey.pk = base64.RawURLEncoding.EncodeToString(other.Public)
	if _, err := dialRelayPhone(t, wrongKey); websocket.CloseStatus(err) != 4002 {
		t.Fatalf("公钥不对时应收到 4002，实际 %v", err)
	}

	// 没有房间密钥的人认领不了房间。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	daemonURL := "ws" + strings.TrimPrefix(relayURL, "http") + "/v1/daemon/" + link.room
	_, httpResp, err := websocket.Dial(ctx, daemonURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer wrong"}}})
	if err == nil || httpResp == nil || httpResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误的房间密钥应返回 401，实际 %v %v", httpResp, err)
	}
	// 别的网站的页面不能连进房间。
	_, httpResp, err = websocket.Dial(ctx, "ws"+strings.TrimPrefix(relayURL, "http")+"/v1/client/"+link.room,
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://evil.example"}}})
	if err == nil || httpResp == nil || httpResp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨站连接应返回 403，实际 %v %v", httpResp, err)
	}

	// 移除设备：它的两条连接都被断开。
	if err := rg.store.Revoke(deviceID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*relayPhone{phone, second} {
		if _, _, err := p.read(); websocket.CloseStatus(err) != 4002 {
			t.Fatalf("设备被移除后应收到 4002，实际 %v", err)
		}
	}

	// 关掉远程访问后，手机再连会被告知 Mac 不在线。
	third, err := dialRelayPhone(t, link)
	if err != nil {
		t.Fatal(err)
	}
	if err := rg.g.Configure(Settings{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := third.read(); websocket.CloseStatus(err) != 4001 {
		t.Fatalf("daemon 下线时在线的手机应收到 4001，实际 %v", err)
	}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(relayURL, "http")+"/v1/client/"+link.room, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != 4001 {
		t.Fatalf("daemon 不在线时新连进来的手机应收到 4001，实际 %v", err)
	}
}
