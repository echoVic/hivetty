package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return OpenStore(filepath.Join(t.TempDir(), "remote.json"))
}

func TestStorePersistsConfigWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	s := OpenStore(path)
	if cfg := s.Snapshot(); cfg.Enabled || len(cfg.Devices) != 0 {
		t.Fatalf("新配置应为关闭且没有设备: %+v", cfg)
	}
	if err := s.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port = true, "100.64.0.1", 18090
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("配置文件应已写入: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("配置文件权限应为 0600，实际 %v", st.Mode().Perm())
	}
	pk, err := s.PublicKey()
	if err != nil || len(pk) < 40 {
		t.Fatalf("开启后应生成密钥对，pk=%q err=%v", pk, err)
	}
	reopened := OpenStore(path)
	cfg := reopened.Snapshot()
	if !cfg.Enabled || cfg.BindAddr != "100.64.0.1" || cfg.Port != 18090 {
		t.Fatalf("重新打开后配置应保持: %+v", cfg)
	}
	if pk2, _ := reopened.PublicKey(); pk2 != pk {
		t.Fatalf("公钥应稳定不变: %q != %q", pk2, pk)
	}
}

func TestStoreCorruptFileIsTreatedAsDisabledAndKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := OpenStore(path)
	if s.LoadError() == nil {
		t.Fatal("损坏的配置应报告 LoadError")
	}
	if s.Snapshot().Enabled {
		t.Fatal("损坏的配置应按关闭处理")
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Fatalf("读取阶段不应改写原文件: %q", b)
	}
	if err := s.Update(func(c *Config) error { c.BindAddr = "100.64.0.1"; return nil }); err != nil {
		t.Fatalf("用户重新保存应成功: %v", err)
	}
	if s.LoadError() != nil {
		t.Fatal("重新保存后 LoadError 应清空")
	}
}

func TestPairingCodeSingleUseExpiryAndFailureLimit(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }

	code, expires, err := s.NewPairingCode()
	if err != nil || len(code) < 20 {
		t.Fatalf("NewPairingCode: code=%q err=%v", code, err)
	}
	if got := expires.Sub(now); got != 5*time.Minute {
		t.Fatalf("配对码应 5 分钟过期，实际 %v", got)
	}
	dev, token, err := s.Redeem(code, "  我的 iPhone  ")
	if err != nil || token == "" || dev.Name != "我的 iPhone" || !strings.HasPrefix(dev.ID, "dev-") {
		t.Fatalf("Redeem: dev=%+v token=%q err=%v", dev, token, err)
	}
	if _, _, err := s.Redeem(code, "again"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("配对码只能用一次，实际 %v", err)
	}

	expired, _, _ := s.NewPairingCode()
	now = now.Add(5*time.Minute + time.Second)
	if _, _, err := s.Redeem(expired, "late"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("过期配对码应失效，实际 %v", err)
	}

	guarded, _, _ := s.NewPairingCode()
	for i := 0; i < 5; i++ {
		if _, _, err := s.Redeem("wrong-code", "x"); !errors.Is(err, ErrPairingInvalid) {
			t.Fatalf("错误配对码应被拒绝，实际 %v", err)
		}
	}
	if _, _, err := s.Redeem(guarded, "x"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("失败 5 次后配对码应作废，实际 %v", err)
	}

	older, _, _ := s.NewPairingCode()
	newer, _, _ := s.NewPairingCode()
	if _, _, err := s.Redeem(older, "x"); !errors.Is(err, ErrPairingInvalid) {
		t.Fatalf("生成新配对码后旧的应失效，实际 %v", err)
	}
	// 上一行用旧码试了一次，算一次失败，但没到 5 次，新码仍应可用。
	if _, _, err := s.Redeem(newer, "x"); err != nil {
		t.Fatalf("新配对码应可用，实际 %v", err)
	}
}

func TestDeviceTokenIsHashedAuthenticatedAndRevocable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	s := OpenStore(path)
	code, _, _ := s.NewPairingCode()
	dev, token, err := s.Redeem(code, "手机")
	if err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), token) {
		t.Fatal("配置文件里不应出现明文 token")
	}
	if got, ok := s.Authenticate(token); !ok || got.ID != dev.ID {
		t.Fatalf("正确 token 应通过校验: %+v ok=%v", got, ok)
	}
	if _, ok := s.Authenticate(token + "x"); ok {
		t.Fatal("错误 token 不应通过")
	}
	if _, ok := s.Authenticate(""); ok {
		t.Fatal("空 token 不应通过")
	}
	if got, ok := OpenStore(path).Authenticate(token); !ok || got.ID != dev.ID {
		t.Fatal("重新打开后 token 仍应有效")
	}

	var revoked []string
	s.OnRevoke(func(id string) { revoked = append(revoked, id) })
	if err := s.Revoke(dev.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(revoked) != 1 || revoked[0] != dev.ID {
		t.Fatalf("吊销应触发回调: %v", revoked)
	}
	if _, ok := s.Authenticate(token); ok {
		t.Fatal("吊销后 token 应失效")
	}
	if err := s.Revoke(dev.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("重复吊销应返回 ErrDeviceNotFound，实际 %v", err)
	}
}

func TestDefaultConfigPathSitsNextToDaemonState(t *testing.T) {
	p := DefaultConfigPath("127.0.0.1:18080")
	if p == "" {
		t.Skip("当前环境没有用户配置目录")
	}
	if filepath.Base(p) != "remote-127.0.0.1_18080.json" || filepath.Base(filepath.Dir(p)) != "hivetty" {
		t.Fatalf("配置路径不符合预期: %s", p)
	}
}
