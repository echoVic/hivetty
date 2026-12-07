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
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Web Push（设计见 docs/superpowers/specs/2026-12-05-phone-push-design.md §5.3、§5.4）：
// 按 RFC 8291 加密推送内容（aes128gcm），用手机生成的 VAPID 密钥按 RFC 8292 签名，POST 给推送服务。

const (
	pushRecordSize = 4096
	// 一条记录放得下的明文：记录大小减去 16 字节 GCM 标签和 1 字节填充分隔符。
	maxPushPlaintext = pushRecordSize - 16 - 1
	pushTTLSeconds   = 3600
	vapidLifetime    = 12 * time.Hour
)

var (
	errPushGone         = errors.New("推送订阅已失效")
	errBadSubscription  = errors.New("推送订阅无效")
	errPushPayloadLarge = errors.New("推送内容过大")
)

var b64url = base64.RawURLEncoding

// decodeB64URL 解码 base64url，容忍末尾的 = 填充（有的浏览器导出时带）。
func decodeB64URL(s string) ([]byte, error) {
	return b64url.DecodeString(strings.TrimRight(s, "="))
}

// encryptPush 按 RFC 8291 加密一条推送。uaPublic 是订阅里的 p256dh（65 字节未压缩点），
// authSecret 是订阅里的 auth（16 字节）。asPriv、salt 为 nil 时随机生成，测试里传固定值。
func encryptPush(plaintext, uaPublic, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > maxPushPlaintext {
		return nil, errPushPayloadLarge
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil || len(authSecret) != 16 {
		return nil, errBadSubscription
	}
	if asPriv == nil {
		if asPriv, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
			return nil, err
		}
	}
	if salt == nil {
		salt = make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
	}
	shared, err := asPriv.ECDH(ua)
	if err != nil {
		return nil, errBadSubscription
	}
	asPublic := asPriv.PublicKey().Bytes()
	keyInfo := append(append([]byte("WebPush: info\x00"), uaPublic...), asPublic...)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// 头部：盐（16）‖ 记录大小（4，大端）‖ 公钥长度（1）‖ 发送方临时公钥（65）。只有一条记录，填充分隔符是 0x02。
	out := make([]byte, 0, 16+4+1+len(asPublic)+len(plaintext)+1+gcm.Overhead())
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, pushRecordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plaintext...), 0x02), nil), nil
}

// parseVAPID 把手机传来的 VAPID 密钥对（base64url：65 字节公钥、32 字节私钥）还原，并核对两者是一对。
func parseVAPID(public, private string) (*ecdsa.PrivateKey, error) {
	pub, err1 := decodeB64URL(public)
	d, err2 := decodeB64URL(private)
	if err1 != nil || err2 != nil {
		return nil, errBadSubscription
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return nil, errBadSubscription
	}
	derived, err := key.PublicKey.Bytes()
	if err != nil || !bytes.Equal(derived, pub) {
		return nil, errBadSubscription
	}
	return key, nil
}

// vapidHeader 生成 RFC 8292 的 Authorization 头：JWT 的 aud 是推送端点的 scheme://host，
// sub 是联系地址（Apple 要求有），用中继地址。
func vapidHeader(endpoint, subject string, key *ecdsa.PrivateKey, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errBadSubscription
	}
	claims, err := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(vapidLifetime).Unix(), "sub": subject})
	if err != nil {
		return "", err
	}
	signing := b64url.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64url.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return "vapid t=" + signing + "." + b64url.EncodeToString(sig) + ", k=" + b64url.EncodeToString(pub), nil
}

// pushHostAllowed：只向已知的推送服务发请求（§5.4）。
func pushHostAllowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "fcm.googleapis.com", host == "updates.push.services.mozilla.com":
		return true
	case strings.HasSuffix(host, ".push.apple.com"), strings.HasSuffix(host, ".notify.windows.com"):
		return true
	}
	return false
}

// validatePushSubscription 检查手机注册的订阅：端点在白名单里，p256dh 是合法的 P-256 点（65 字节未压缩），
// auth 是 16 字节，VAPID 公钥和私钥是一对。
func validatePushSubscription(sub PushSubscription) error {
	if len(sub.Endpoint) > 2048 || !pushHostAllowed(sub.Endpoint) {
		return errBadSubscription
	}
	ua, err := decodeB64URL(sub.P256dh)
	if err != nil {
		return errBadSubscription
	}
	if _, err := ecdh.P256().NewPublicKey(ua); err != nil {
		return errBadSubscription
	}
	if auth, err := decodeB64URL(sub.Auth); err != nil || len(auth) != 16 {
		return errBadSubscription
	}
	_, err = parseVAPID(sub.VAPIDPublic, sub.VAPIDPrivate)
	return err
}

// pushRequest 是一条待发的推送。
type pushRequest struct {
	Endpoint, P256dh, Auth string
	VAPIDPublic, VAPIDPriv string
	Subject                string // VAPID 的 sub：中继地址
	Payload                []byte
	Urgency                string // high / normal
	Topic                  string // 同一工作区的未送达消息只留最新一条
}

// sendPush 加密、签名并发送一条推送。404/410 返回 errPushGone（订阅已失效，调用方删除它）。
func sendPush(ctx context.Context, client *http.Client, req pushRequest, now time.Time) error {
	if !pushHostAllowed(req.Endpoint) {
		return errBadSubscription
	}
	uaPublic, err1 := decodeB64URL(req.P256dh)
	auth, err2 := decodeB64URL(req.Auth)
	if err1 != nil || err2 != nil {
		return errBadSubscription
	}
	key, err := parseVAPID(req.VAPIDPublic, req.VAPIDPriv)
	if err != nil {
		return err
	}
	body, err := encryptPush(req.Payload, uaPublic, auth, nil, nil)
	if err != nil {
		return err
	}
	authz, err := vapidHeader(req.Endpoint, req.Subject, key, now)
	if err != nil {
		return err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, req.Endpoint, bytes.NewReader(body))
	if err != nil {
		return errBadSubscription
	}
	hr.Header.Set("Content-Type", "application/octet-stream")
	hr.Header.Set("Content-Encoding", "aes128gcm")
	hr.Header.Set("TTL", strconv.Itoa(pushTTLSeconds))
	hr.Header.Set("Urgency", req.Urgency)
	if req.Topic != "" {
		hr.Header.Set("Topic", req.Topic)
	}
	hr.Header.Set("Authorization", authz)
	resp, err := client.Do(hr)
	if err != nil {
		// http.Client 的错误（*url.Error）带着完整的订阅端点，不能写入日志或返回给手机，只留里面的原因。
		var ue *url.Error
		if !errors.As(err, &ue) {
			return errors.New("连不上推送服务")
		}
		return fmt.Errorf("连不上推送服务: %w", ue.Err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return errPushGone
	}
	return fmt.Errorf("推送服务返回 HTTP %d", resp.StatusCode)
}

// pushTopic 是一个工作区的 Topic：base64url(SHA-256(房间号 + 工作区 ID)) 的前 32 个字符。
func pushTopic(room, wid string) string {
	sum := sha256.Sum256([]byte(room + wid))
	return b64url.EncodeToString(sum[:])[:32]
}
