// Package remote 实现远程控制台：一个内置在 daemon 里的网关，
// 让手机浏览器通过一条 WebSocket 给 agent 派任务、看状态并做评审。
package remote

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// DefaultPort 是远程网关的默认监听端口。
const DefaultPort = 18090

// Device 是一台已配对的设备。TokenHash 是设备 token 的 SHA-256（十六进制），明文 token 不落盘。
type Device struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	TokenHash  string    `json:"token_hash"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	// Push 是这台设备的推送订阅；没开通知时为 nil。
	Push *PushSubscription `json:"push,omitempty"`
}

// PushSubscription 是手机浏览器的 Web Push 订阅，加上手机生成的 VAPID 签名密钥对（都是 base64url）。
// 同一部手机把同一份交给它配对的每台 Mac。
type PushSubscription struct {
	Endpoint     string    `json:"endpoint"`
	P256dh       string    `json:"p256dh"`
	Auth         string    `json:"auth"`
	VAPIDPublic  string    `json:"vapid_public"`
	VAPIDPrivate string    `json:"vapid_private"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Config 是远程访问的持久化配置。
type Config struct {
	Enabled   bool     `json:"enabled"`
	BindAddr  string   `json:"bind_addr,omitempty"`
	Port      int      `json:"port,omitempty"`
	Hostnames []string `json:"hostnames,omitempty"`
	// PrivateKey 是 daemon 的 X25519 私钥（base64）。公钥随配对下发；经中继连接时用它做端到端加密的握手。
	PrivateKey string `json:"private_key,omitempty"`
	// RelayURL 是中继的地址（https://…），为空表示不用中继。
	RelayURL string `json:"relay_url,omitempty"`
	// RelaySecret 是 daemon 在中继上认领房间用的密钥；房间号是它的 SHA-256，手机只知道房间号。
	RelaySecret string `json:"relay_secret,omitempty"`
	// RelayKey 是中继的访问密钥（部署中继时设置的 ACCESS_KEY），中继没设就留空。
	RelayKey string `json:"relay_key,omitempty"`
	// RelayManaged 不为 nil 表示中继是一键部署的，daemon 负责在升级后更新它。
	RelayManaged *RelayManaged `json:"relay_managed,omitempty"`
	Devices      []Device      `json:"devices,omitempty"`
}

// RelayManaged 记录一键部署的中继。Token 不在这里，在钥匙串里。
type RelayManaged struct {
	AccountID string `json:"account_id"`
	// Version 是最近一次部署成功的 Hivetty 版本。
	Version string `json:"version"`
	// UpdateError 是最近一次自动更新失败的原因，成功后清空。
	UpdateError string `json:"update_error,omitempty"`
}

func (c Config) clone() Config {
	c.Hostnames = append([]string(nil), c.Hostnames...)
	c.Devices = append([]Device(nil), c.Devices...)
	for i := range c.Devices {
		if p := c.Devices[i].Push; p != nil {
			cp := *p
			c.Devices[i].Push = &cp
		}
	}
	if c.RelayManaged != nil {
		m := *c.RelayManaged
		c.RelayManaged = &m
	}
	return c
}

// Store 保管远程访问配置、已配对设备与当前配对码，所有方法线程安全。
type Store struct {
	path string
	now  func() time.Time

	mu       sync.Mutex
	cfg      Config
	loadErr  error
	pairing  *pairingCode
	onRevoke []func(deviceID string)
}

// DefaultConfigPath 返回与 daemon 状态文件同目录的远程访问配置路径。
func DefaultConfigPath(listenAddr string) string {
	p := engine.DefaultDaemonStatePath(listenAddr)
	if p == "" {
		return ""
	}
	dir, base := filepath.Split(p)
	return filepath.Join(dir, "remote-"+strings.TrimPrefix(base, "daemon-"))
}

// OpenStore 读取配置文件。文件不存在按空配置处理；文件损坏按「远程访问关闭」处理，
// 原因由 LoadError 返回，原文件保持不动，直到下一次 Update 成功保存。
func OpenStore(path string) *Store {
	s := &Store{path: path, now: time.Now}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.loadErr = err
		}
		return s
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		s.loadErr = err
		return s
	}
	s.cfg = cfg
	return s
}

// Snapshot 返回当前配置的副本。
func (s *Store) Snapshot() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.clone()
}

// LoadError 返回读取配置文件时的错误；配置正常或已重新保存时为 nil。
func (s *Store) LoadError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

// Update 在配置副本上执行 fn 并原子落盘；fn 返回错误或保存失败时配置保持不变。
func (s *Store) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(fn)
}

func (s *Store) updateLocked(fn func(*Config) error) error {
	next := s.cfg.clone()
	if err := fn(&next); err != nil {
		return err
	}
	if next.Enabled && next.PrivateKey == "" {
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		next.PrivateKey = base64.StdEncoding.EncodeToString(key.Bytes())
	}
	if next.RelayURL != "" && next.RelaySecret == "" {
		secret, err := randomToken(32)
		if err != nil {
			return err
		}
		next.RelaySecret = secret
	}
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.cfg = next
	s.loadErr = nil
	return nil
}

func (s *Store) saveLocked(cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// PublicKey 返回 daemon X25519 公钥（base64url，无填充）；尚未生成密钥时返回错误。
func (s *Store) PublicKey() (string, error) {
	s.mu.Lock()
	raw := s.cfg.PrivateKey
	s.mu.Unlock()
	if raw == "" {
		return "", errors.New("尚未生成 daemon 密钥")
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", err
	}
	key, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}
