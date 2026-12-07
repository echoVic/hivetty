package remote

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

var (
	// ErrPairingInvalid 表示配对码不存在、已使用、已过期或已因多次输错而作废。
	ErrPairingInvalid = errors.New("配对码无效或已过期")
	// ErrDeviceNotFound 表示要吊销的设备不存在。
	ErrDeviceNotFound = errors.New("设备不存在")
)

const (
	pairingTTL      = 5 * time.Minute
	pairingMaxFails = 5
	// 设备的最近使用时间最多每小时落盘一次，避免每次握手都写文件。
	lastUsedPersistEvery = time.Hour
)

type pairingCode struct {
	hash    [32]byte
	expires time.Time
	fails   int
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewPairingCode 生成一个 128 位的一次性配对码，5 分钟内有效；同一时间只保留最新的一个。
func (s *Store) NewPairingCode() (string, time.Time, error) {
	code, err := randomToken(16)
	if err != nil {
		return "", time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires := s.now().Add(pairingTTL)
	s.pairing = &pairingCode{hash: sha256.Sum256([]byte(code)), expires: expires}
	return code, expires, nil
}

// Redeem 用配对码换取设备 token。成功后配对码立即作废；token 明文只在这里返回一次。
func (s *Store) Redeem(code, deviceName string) (Device, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pairing
	if p == nil {
		return Device{}, "", ErrPairingInvalid
	}
	if !s.now().Before(p.expires) {
		s.pairing = nil
		return Device{}, "", ErrPairingInvalid
	}
	got := sha256.Sum256([]byte(code))
	if subtle.ConstantTimeCompare(got[:], p.hash[:]) != 1 {
		p.fails++
		if p.fails >= pairingMaxFails {
			s.pairing = nil
		}
		return Device{}, "", ErrPairingInvalid
	}
	s.pairing = nil

	token, err := randomToken(32)
	if err != nil {
		return Device{}, "", err
	}
	idSuffix, err := randomToken(6)
	if err != nil {
		return Device{}, "", err
	}
	name := strings.TrimSpace(deviceName)
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	if name == "" {
		name = "未命名设备"
	}
	dev := Device{ID: "dev-" + idSuffix, Name: name, TokenHash: hashToken(token), CreatedAt: s.now()}
	if err := s.updateLocked(func(c *Config) error {
		c.Devices = append(c.Devices, dev)
		return nil
	}); err != nil {
		return Device{}, "", err
	}
	return dev, token, nil
}

// Authenticate 用常数时间比较校验设备 token，并更新最近使用时间。
func (s *Store) Authenticate(token string) (Device, bool) {
	if token == "" {
		return Device{}, false
	}
	want := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	found := -1
	for i := range s.cfg.Devices {
		if subtle.ConstantTimeCompare([]byte(s.cfg.Devices[i].TokenHash), []byte(want)) == 1 {
			found = i
		}
	}
	if found < 0 {
		return Device{}, false
	}
	now := s.now()
	if now.Sub(s.cfg.Devices[found].LastUsedAt) >= lastUsedPersistEvery {
		_ = s.updateLocked(func(c *Config) error {
			c.Devices[found].LastUsedAt = now
			return nil
		})
	}
	return s.cfg.Devices[found], true
}

// OnRevoke 注册设备被吊销时的回调（网关用它断开该设备的现有连接）。
func (s *Store) OnRevoke(fn func(deviceID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRevoke = append(s.onRevoke, fn)
}

// Revoke 吊销一台设备：token 立即失效，并通知已注册的回调。
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	idx := -1
	for i, d := range s.cfg.Devices {
		if d.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return ErrDeviceNotFound
	}
	err := s.updateLocked(func(c *Config) error {
		c.Devices = append(c.Devices[:idx], c.Devices[idx+1:]...)
		return nil
	})
	callbacks := append([]func(string){}, s.onRevoke...)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, fn := range callbacks {
		fn(id)
	}
	return nil
}

// SetPush 保存一台设备的推送订阅（覆盖旧的）；sub 为 nil 时删除。
func (s *Store) SetPush(deviceID string, sub *PushSubscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(func(c *Config) error {
		for i := range c.Devices {
			if c.Devices[i].ID != deviceID {
				continue
			}
			if sub == nil {
				c.Devices[i].Push = nil
				return nil
			}
			cp := *sub
			cp.UpdatedAt = s.now()
			c.Devices[i].Push = &cp
			return nil
		}
		return ErrDeviceNotFound
	})
}

// dropPush 删掉一台设备已经失效的订阅。只在端点还是 endpoint 时删：
// 推送服务回应之前手机可能已经换了新订阅，不能把新的删掉。设备不在了不算错。
func (s *Store) dropPush(deviceID, endpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.cfg.Devices {
		if d.ID == deviceID && d.Push != nil && d.Push.Endpoint == endpoint {
			return s.updateLocked(func(c *Config) error {
				for i := range c.Devices {
					if c.Devices[i].ID == deviceID {
						c.Devices[i].Push = nil
					}
				}
				return nil
			})
		}
	}
	return nil
}
