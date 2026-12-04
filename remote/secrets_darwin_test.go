//go:build darwin

package remote

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestKeychainSecretsSendsCommandsOnStdin(t *testing.T) {
	var scripts []string
	token := strings.Repeat("t", 24)
	out := token + "\n"
	k := keychainSecrets{service: keychainService, run: func(s string) (string, error) { scripts = append(scripts, s); return out, nil }}
	if err := k.Set(testAccount, token); err != nil {
		t.Fatal(err)
	}
	if v, err := k.Get(testAccount); err != nil || v != token {
		t.Fatalf("Get: %v", err)
	}
	if err := k.Delete(testAccount); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`add-generic-password -U -s "Hivetty Relay Deploy" -a "` + testAccount + `" -w "` + token + `"` + "\n",
		`find-generic-password -s "Hivetty Relay Deploy" -a "` + testAccount + `" -w` + "\n",
		`delete-generic-password -s "Hivetty Relay Deploy" -a "` + testAccount + `"` + "\n",
	}
	for i := range want {
		if scripts[i] != want[i] {
			t.Fatalf("第 %d 条命令不对", i)
		}
	}
	// 格式不对的 Token 或账号不拼进命令。
	if k.Set(testAccount, `bad" -w "x`) == nil || k.Set("nothex", token) == nil || len(scripts) != 3 {
		t.Fatal("格式不对时应拒绝且不执行命令")
	}
	out = "garbage with spaces\n"
	if _, err := k.Get(testAccount); !errors.Is(err, errNoSecret) {
		t.Fatalf("读出不像 Token 的内容应当作没有: %v", err)
	}
}

// 在真实的钥匙串里读写删一个测试条目。会弹出钥匙串授权时选「始终允许」。
//
//	HIVETTY_TEST_KEYCHAIN=1 go test -run TestKeychainSecretsRealKeychain ./remote/
func TestKeychainSecretsRealKeychain(t *testing.T) {
	if os.Getenv("HIVETTY_TEST_KEYCHAIN") == "" {
		t.Skip("未设置 HIVETTY_TEST_KEYCHAIN，跳过真实钥匙串测试")
	}
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	k := keychainSecrets{service: "Hivetty Test " + hex.EncodeToString(b), run: runSecurity}
	t.Cleanup(func() { _ = k.Delete(testAccount) })
	if _, err := k.Get(testAccount); !errors.Is(err, errNoSecret) {
		t.Fatalf("一开始应没有: %v", err)
	}
	for _, tok := range []string{strings.Repeat("a", 24), strings.Repeat("b", 24)} {
		if err := k.Set(testAccount, tok); err != nil {
			t.Fatal(err)
		}
		if v, err := k.Get(testAccount); err != nil || v != tok {
			t.Fatalf("应读回测试条目: %v", err)
		}
	}
	if err := k.Delete(testAccount); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Get(testAccount); !errors.Is(err, errNoSecret) {
		t.Fatalf("删掉后应没有: %v", err)
	}
	if err := k.Delete(testAccount); err != nil {
		t.Fatalf("删除不存在的条目不应报错: %v", err)
	}
}
