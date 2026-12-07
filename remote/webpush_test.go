package remote

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// rfcB64 解码 RFC 里的 base64url 示例值（示例里为了排版插了空白）。
func rfcB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64URL(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatalf("base64url 解码失败: %v", err)
	}
	return b
}

// RFC 8291 附录 A：固定的密钥、盐和 auth，输出必须逐字节相同。
func TestEncryptPushMatchesRFC8291Example(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(rfcB64(t, `yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw`))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(asPriv.PublicKey().Bytes(), rfcB64(t, `BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIg
      Dll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8`)) {
		t.Fatal("示例的发送方公钥对不上，测试数据抄错了")
	}
	got, err := encryptPush([]byte("When I grow up, I want to be a watermelon"),
		rfcB64(t, `BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-
      JvLexhqUzORcx aOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4`), rfcB64(t, `BTBZMqHH6r4Tts7J_aSIgg`),
		asPriv, rfcB64(t, `DGv6ra1nlYgDCS1FRnbzlw`))
	if err != nil {
		t.Fatal(err)
	}
	want := append(rfcB64(t, `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z 9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
		mlMoZIIgDll6e3vCYLocInmYWAmS6Tlz AC8wEqKK6PBru3jl7A8`),
		rfcB64(t, `8pfeW0KbunFT06SuDKoJH9Ql87S1QUrd irN6GcG7sFz1y1sqLgVi1VhjVkHsUoEs bI_0LpXMuGvnzQ`)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("加密结果与 RFC 8291 附录 A 不同\n得到 %x\n应为 %x", got, want)
	}
}

// decryptPush 按接收方（手机）的做法解密，用来检查随机密钥和盐的正常路径。
func decryptPush(t *testing.T, body []byte, uaPriv *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	if len(body) < 21 || binary.BigEndian.Uint32(body[16:20]) != pushRecordSize {
		t.Fatalf("头部不对: %x", body[:min(len(body), 21)])
	}
	salt, idLen := body[:16], int(body[20])
	asPub := body[21 : 21+idLen]
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := uaPriv.ECDH(as)
	if err != nil {
		t.Fatal(err)
	}
	info := append(append([]byte("WebPush: info\x00"), uaPriv.PublicKey().Bytes()...), asPub...)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatalf("缺少填充分隔符: %x", plain)
	}
	return plain[:len(plain)-1]
}

// newTestSubscription 造一个手机订阅：p256dh 的私钥留着解密用；VAPID 密钥对按手机的格式编码。
func newTestSubscription(t *testing.T) (pushRequest, *ecdh.PrivateKey) {
	t.Helper()
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	vapid, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := vapid.Bytes()
	pub, _ := vapid.PublicKey.Bytes()
	return pushRequest{
		Endpoint: "https://web.push.apple.com/QGuH3n1fV0", P256dh: b64url.EncodeToString(ua.PublicKey().Bytes()),
		Auth: b64url.EncodeToString(auth), VAPIDPublic: b64url.EncodeToString(pub), VAPIDPriv: b64url.EncodeToString(d),
		Subject: "https://relay.example.com", Urgency: "high", Topic: pushTopic("room1", "ws-1"),
	}, ua
}

func TestVAPIDHeaderIsSignedForThePushService(t *testing.T) {
	req, _ := newTestSubscription(t)
	key, err := parseVAPID(req.VAPIDPublic, req.VAPIDPriv)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	h, err := vapidHeader(req.Endpoint, req.Subject, key, now)
	if err != nil {
		t.Fatal(err)
	}
	var jwt, k string
	if _, err := fmtSscan(h, &jwt, &k); err != nil {
		t.Fatalf("Authorization 格式不对: %v", err)
	}
	if k != req.VAPIDPublic {
		t.Fatal("k 应是 VAPID 公钥")
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatal("JWT 应有三段")
	}
	sig := rfcB64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("JWT 签名验证不过")
	}
	var head map[string]string
	_ = json.Unmarshal(rfcB64(t, parts[0]), &head)
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	_ = json.Unmarshal(rfcB64(t, parts[1]), &claims)
	if head["alg"] != "ES256" || head["typ"] != "JWT" || claims.Aud != "https://web.push.apple.com" ||
		claims.Exp != now.Add(12*time.Hour).Unix() || claims.Sub != "https://relay.example.com" {
		t.Fatalf("JWT 内容不对: %v %+v", head, claims)
	}

	other, _ := newTestSubscription(t)
	if _, err := parseVAPID(req.VAPIDPublic, other.VAPIDPriv); !errors.Is(err, errBadSubscription) {
		t.Fatalf("公钥和私钥不是一对时应拒绝，实际 %v", err)
	}
}

// fmtSscan 拆出 "vapid t=<jwt>, k=<key>"。
func fmtSscan(h string, jwt, k *string) (int, error) {
	rest, ok := strings.CutPrefix(h, "vapid t=")
	if !ok {
		return 0, errors.New("缺少 vapid t=")
	}
	*jwt, *k, ok = strings.Cut(rest, ", k=")
	if !ok {
		return 0, errors.New("缺少 k=")
	}
	return 2, nil
}

func TestPushHostAllowed(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://web.push.apple.com/abc":                      true,
		"https://api.push.apple.com/abc":                      true,
		"https://fcm.googleapis.com/fcm/send/abc":             true,
		"https://updates.push.services.mozilla.com/wpush/v2/": true,
		"https://wns2-par02p.notify.windows.com/w/?token=x":   true,
		"http://fcm.googleapis.com/fcm/send/abc":              false,
		"https://fcm.googleapis.com:8443/x":                   false,
		"https://user@fcm.googleapis.com/x":                   false,
		"https://push.apple.com.evil.example/x":               false,
		"https://evilpush.apple.com/x":                        false,
		"https://127.0.0.1/x":                                 false,
		"not a url":                                           false,
	} {
		if got := pushHostAllowed(endpoint); got != want {
			t.Errorf("%s: 应为 %v", endpoint, want)
		}
	}
}

// fakePushService 是本地的推送服务：所有请求都连到它，按路径里的状态码回应，并记下最后一个请求。
func fakePushService(t *testing.T) (*http.Client, *http.Request, *[]byte) {
	t.Helper()
	var last http.Request
	var body []byte
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = *r
		body, _ = io.ReadAll(r.Body)
		code := http.StatusCreated
		switch {
		case strings.HasSuffix(r.URL.Path, "/gone"):
			code = http.StatusGone
		case strings.HasSuffix(r.URL.Path, "/missing"):
			code = http.StatusNotFound
		case strings.HasSuffix(r.URL.Path, "/busy"):
			code = http.StatusTooManyRequests
		case strings.HasSuffix(r.URL.Path, "/broken"):
			code = http.StatusInternalServerError
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(ts.Close)
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ts.Listener.Addr().String())
	}
	tr.TLSClientConfig.InsecureSkipVerify = true
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}, &last, &body
}

func TestSendPushPostsAnEncryptedSignedMessage(t *testing.T) {
	client, last, body := fakePushService(t)
	req, ua := newTestSubscription(t)
	req.Payload = []byte(`{"v":1,"wid":"ws-1"}`)
	if err := sendPush(context.Background(), client, req, time.Now()); err != nil {
		t.Fatalf("sendPush: %v", err)
	}
	h := last.Header
	if h.Get("Content-Encoding") != "aes128gcm" || h.Get("TTL") != "3600" || h.Get("Urgency") != "high" ||
		h.Get("Topic") != req.Topic || len(req.Topic) != 32 || !strings.HasPrefix(h.Get("Authorization"), "vapid t=") {
		t.Fatal("推送请求头不对")
	}
	if got := decryptPush(t, *body, ua, rfcB64(t, req.Auth)); string(got) != string(req.Payload) {
		t.Fatalf("手机解密出来的内容不对: %q", got)
	}

	for path, want := range map[string]error{"/gone": errPushGone, "/missing": errPushGone} {
		r := req
		r.Endpoint = "https://web.push.apple.com" + path
		if err := sendPush(context.Background(), client, r, time.Now()); !errors.Is(err, want) {
			t.Fatalf("%s 应返回 %v，实际 %v", path, want, err)
		}
	}
	for _, path := range []string{"/busy", "/broken"} {
		r := req
		r.Endpoint = "https://web.push.apple.com" + path
		if err := sendPush(context.Background(), client, r, time.Now()); err == nil || errors.Is(err, errPushGone) {
			t.Fatalf("%s 应是普通错误（丢弃、不删订阅），实际 %v", path, err)
		}
	}
	r := req
	r.Endpoint = "https://example.com/push"
	if err := sendPush(context.Background(), client, r, time.Now()); !errors.Is(err, errBadSubscription) {
		t.Fatalf("白名单外的端点不应发送，实际 %v", err)
	}
	r = req
	r.Payload = make([]byte, maxPushPlaintext+1)
	if err := sendPush(context.Background(), client, r, time.Now()); !errors.Is(err, errPushPayloadLarge) {
		t.Fatalf("超长内容应拒绝，实际 %v", err)
	}
}

// 网络错误会显示给手机并写入日志，不能带上订阅地址。
func TestSendPushNetworkErrorHidesEndpoint(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	defer transport.CloseIdleConnections()

	// httptest 的证书与白名单端点域名不同，TLS 握手应失败。
	req, _ := newTestSubscription(t)
	req.Endpoint = "https://web.push.apple.com/synthetic-subscription"
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	err := sendPush(context.Background(), client, req, time.Now())
	if err == nil || strings.Contains(err.Error(), "synthetic-subscription") {
		t.Fatal("网络错误应隐藏订阅地址")
	}
	// 原因要留着（证书不对、超时、代理不通），否则推不出去时无从排查。
	if !strings.Contains(err.Error(), "x509") {
		t.Fatalf("网络错误应带上原因，得到 %q", err)
	}
}
