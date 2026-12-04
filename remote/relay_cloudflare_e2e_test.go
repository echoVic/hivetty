//go:build darwin

package remote

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/flynn/noise"
)

// e2eScript 是真实部署测试用的 Worker 名字，和正式的 hivetty-relay 分开，测试结束时删除。
const e2eScript = "hivetty-relay-e2e"

// 在真实的 Cloudflare 账号上走一遍一键部署、手机配对和自动更新，结束时删掉测试 Worker 和它绑的域名。
// Token 先存进钥匙串（服务名 Hivetty Relay E2E），不经过命令行参数和环境变量：
//
//	security add-generic-password -s "Hivetty Relay E2E" -a "$USER" -w
//	HIVETTY_TEST_CF_DOMAIN=relay-e2e.example.com go test -count=1 -v -timeout 30m -run TestRelayDeployAgainstCloudflare ./remote/
//
// 域名要托管在这个 Cloudflare 账号下、还没有 DNS 记录；Token 能访问多个账号时再设 HIVETTY_TEST_CF_ACCOUNT。
func TestRelayDeployAgainstCloudflare(t *testing.T) {
	domain := os.Getenv("HIVETTY_TEST_CF_DOMAIN")
	if domain == "" {
		t.Skip("未设置 HIVETTY_TEST_CF_DOMAIN，跳过真实 Cloudflare 部署测试")
	}
	out, err := runSecurity("find-generic-password -s \"Hivetty Relay E2E\" -w\n")
	token := strings.TrimSpace(out)
	if err != nil || !cfTokenPattern.MatchString(token) {
		t.Fatalf("钥匙串里没有可用的测试 Token（服务名 Hivetty Relay E2E）: %v", err)
	}
	ctx := context.Background()
	cf := newCFClient(cloudflareAPI, token)
	account, err := (&relayDeployer{cf: cf, script: e2eScript}).pickAccount(ctx, os.Getenv("HIVETTY_TEST_CF_ACCOUNT"))
	var choose *errChooseAccount
	if errors.As(err, &choose) {
		t.Fatalf("Token 能访问多个账号，请用 HIVETTY_TEST_CF_ACCOUNT 指定: %+v", choose.accounts)
	}
	if err != nil {
		t.Fatalf("读账号失败: %s", deployErrorText(err))
	}
	deleteE2EWorker(t, cf, account) // 上次没删干净的先删掉
	t.Cleanup(func() { deleteE2EWorker(t, cf, account) })
	// 经公网连 Cloudflare 比本机的假中继慢得多，见 pairOverInternet。
	defer func(old time.Duration) { relayPhoneTimeout = old }(relayPhoneTimeout)
	relayPhoneTimeout = 15 * time.Second

	tune := func(d *relayDeployer) { d.script = e2eScript; d.waitFor = 3 * time.Minute }
	storePath := filepath.Join(t.TempDir(), "remote.json")
	base := "https://" + domain

	// 1. 一键部署（daemon 版本 0.4.4）：部署、保存设置、打开远程访问。
	g1, stop1 := startE2EGateway(t, storePath, "0.4.4", newMemorySecrets(), tune)
	if err := g1.StartDeploy(DeployRequest{Token: token, Domain: domain, AccountID: account}); err != nil {
		t.Fatal(err)
	}
	waitLong(t, 6*time.Minute, "部署结束", func() bool { d := g1.Status().RelayDeploy; return d != nil && d.State != deployRunning })
	if d := g1.Status().RelayDeploy; d.State != deployDone {
		t.Fatalf("部署应成功: %+v", d)
	} else {
		t.Logf("部署完成，还没访问到中继=%v", d.Pending)
	}
	cfg := g1.store.Snapshot()
	if !cfg.Enabled || cfg.RelayURL != base || cfg.RelayKey == "" || cfg.RelayManaged == nil ||
		cfg.RelayManaged.AccountID != account || cfg.RelayManaged.Version != "0.4.4" {
		t.Fatalf("保存的设置不对: enabled=%v url=%s keySet=%v managed=%+v", cfg.Enabled, cfg.RelayURL, cfg.RelayKey != "", cfg.RelayManaged)
	}
	waitRelayVersion(t, base, "0.4.4", 10*time.Minute)

	// 2. 手机页面能打开。
	checkPhonePage(t, base)

	// 3. 经这个中继配对手机、收发消息。
	waitLong(t, 2*time.Minute, "daemon 连上中继", func() bool { on, _ := g1.RelayState(); return on })
	phone := pairOverInternet(t, g1)
	phone.write(map[string]any{"id": 1, "method": "workspaces.list"})
	if resp := phone.mustRead(); resp["id"] != float64(1) || resp["result"] == nil {
		t.Fatalf("应返回工作区列表，实际 %v", resp)
	}
	stop1()
	waitLong(t, 30*time.Second, "旧 daemon 断开中继", func() bool { on, _ := g1.RelayState(); return !on })

	// 4. 升级到 0.4.5：daemon 连上中继后发现它旧了，用钥匙串（这里是内存）里的 Token 自动更新，访问密钥不变。
	sec := newMemorySecrets()
	if err := sec.Set(account, token); err != nil {
		t.Fatal(err)
	}
	g2, _ := startE2EGateway(t, storePath, "0.4.5", sec, tune)
	waitLong(t, 6*time.Minute, "自动更新结束", func() bool {
		m := g2.Status().RelayManaged
		return m != nil && !m.Updating && (m.Version == "0.4.5" || m.UpdateError != "")
	})
	if m := g2.Status().RelayManaged; m.Version != "0.4.5" || m.UpdateError != "" {
		t.Fatalf("自动更新应成功: %+v", m)
	}
	waitRelayVersion(t, base, "0.4.5", 3*time.Minute)
	if g2.store.Snapshot().RelayKey != cfg.RelayKey {
		t.Fatal("自动更新不应换访问密钥")
	}

	// 更新让 Worker 重启，daemon 自动重连；用原来的访问密钥还能配对，说明 Worker 上的密钥保留了。
	time.Sleep(5 * time.Second)
	waitLong(t, 2*time.Minute, "更新后重新连上中继", func() bool { on, _ := g2.RelayState(); return on })
	phone2 := pairOverInternet(t, g2)
	phone2.write(map[string]any{"id": 2, "method": "workspaces.list"})
	if resp := phone2.mustRead(); resp["id"] != float64(2) || resp["result"] == nil {
		t.Fatalf("更新后应返回工作区列表，实际 %v", resp)
	}
}

// startE2EGateway 起一个只走中继的网关（不监听端口），配置存在 storePath。
func startE2EGateway(t *testing.T, storePath, version string, sec secretStore, tune func(*relayDeployer)) (*Gateway, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g := newGateway(OpenStore(storePath), newFakeBackend(), version)
	g.ctx, g.secrets, g.tuneDeploy, g.relayRetry = ctx, sec, tune, time.Second
	go g.runRelay(ctx)
	return g, cancel
}

// pairOverInternet 经真实的中继配对一台手机并完成 hello。从这台 Mac 到 Cloudflare 的新连接时常卡住
// （实测约 15% 连不上，有时 TLS 握手要几秒），一次卡住就可能超过 daemon 等首条消息的 5 秒，
// 所以整个配对最多试 4 次，每次失败都记下来。中继本身的转发在每次连上之后都是正常的。
func pairOverInternet(t *testing.T, g *Gateway) *relayPhone {
	t.Helper()
	var err error
	for i := 1; i <= 4; i++ {
		var phone *relayPhone
		if phone, err = tryPairPhone(t, g); err == nil {
			return phone
		}
		t.Logf("第 %d 次配对没成功: %v", i, err)
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("经中继配对手机失败: %v", err)
	return nil
}

func tryPairPhone(t *testing.T, g *Gateway) (_ *relayPhone, err error) {
	t.Helper()
	p, err := g.NewPairing(ViaRelay)
	if err != nil {
		t.Fatal(err)
	}
	link := parsePairLink(t, p.URL)
	ctx, cancel := context.WithTimeout(context.Background(), relayPhoneTimeout)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(link.base, "http")+"/v1/client/"+link.room, nil)
	if err != nil {
		return nil, fmt.Errorf("连接中继: %w", err)
	}
	defer func() {
		if err != nil {
			_ = ws.CloseNow()
		}
	}()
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
		return nil, fmt.Errorf("发送握手: %w", err)
	}
	_, reply, err := ws.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("等握手回复: %w", err)
	}
	_, send, recv, err := hs.ReadMessage(nil, reply)
	if err != nil {
		return nil, fmt.Errorf("握手回复不对: %w", err)
	}
	phone := &relayPhone{t: t, ws: ws, send: send, recv: recv}
	phone.write(map[string]any{"type": "pair", "code": link.code, "device_name": "测试手机"})
	paired, _, err := phone.read()
	if err != nil {
		return nil, fmt.Errorf("等配对结果: %w", err)
	}
	token, _ := paired["token"].(string)
	if paired["type"] != "paired" || token == "" {
		return nil, fmt.Errorf("应返回 paired 和 token，实际 %v", paired)
	}
	phone.write(map[string]any{"type": "hello", "v": 1, "token": token})
	ready, _, err := phone.read()
	if err != nil {
		return nil, fmt.Errorf("等 ready: %w", err)
	}
	if ready["type"] != "ready" {
		return nil, fmt.Errorf("应返回 ready，实际 %v", ready)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return phone, nil
}

func waitLong(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时（%s）: %s", d, what)
		}
		time.Sleep(time.Second)
	}
}

// waitRelayVersion 等中继回答出指定版本。新域名的证书和 DNS 可能要几分钟。
func waitRelayVersion(t *testing.T, base, want string, d time.Duration) {
	t.Helper()
	hc := &http.Client{Timeout: 10 * time.Second}
	start, last := time.Now(), "\x00"
	waitLong(t, d, "中继版本变成 "+want, func() bool {
		got, err := fetchRelayVersion(context.Background(), hc, base)
		seen := "版本 " + got
		if err != nil {
			seen = err.Error()
		}
		if seen != last { // 只在结果变了时记一行，失败时能看出卡在 DNS、证书还是旧版本
			t.Logf("%s 后访问中继: %s", time.Since(start).Round(time.Second), seen)
			last = seen
		}
		return err == nil && got == want
	})
}

func checkPhonePage(t *testing.T, base string) {
	t.Helper()
	for path, wantType := range map[string]string{"/": "text/html", "/manifest.webmanifest": "application/manifest+json"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("打开 %s: %v", path, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) || len(body) == 0 {
			t.Fatalf("%s: HTTP %d, Content-Type %q, %d 字节", path, resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
		}
	}
}

// deleteE2EWorker 解绑测试 Worker 的域名并删除它（连同 Durable Object）。没有就什么都不做。
func deleteE2EWorker(t *testing.T, cf *cfClient, account string) {
	t.Helper()
	ctx := context.Background()
	var records []struct {
		ID       string `json:"id"`
		Hostname string `json:"hostname"`
	}
	q := url.Values{"service": {e2eScript}, "environment": {"production"}, "per_page": {"50"}}
	if err := cf.call(ctx, http.MethodGet, "/accounts/"+account+"/workers/domains/records?"+q.Encode(), cfRequest{}, &records); err != nil {
		t.Logf("列出测试域名失败: %v", err)
	}
	for _, r := range records {
		if err := cf.call(ctx, http.MethodDelete, "/accounts/"+account+"/workers/domains/"+r.ID, cfRequest{}, nil); err != nil {
			t.Errorf("解绑测试域名 %s 失败，请到 Cloudflare 控制台手动解绑: %v", r.Hostname, err)
		} else {
			t.Logf("已解绑 %s", r.Hostname)
		}
	}
	err := cf.call(ctx, http.MethodDelete, "/accounts/"+account+"/workers/services/"+e2eScript+"?force=true", cfRequest{}, nil)
	switch {
	case isCFNotFound(err):
	case err != nil:
		t.Errorf("删除测试 Worker %s 失败，请到 Cloudflare 控制台手动删除: %v", e2eScript, err)
	default:
		t.Logf("已删除 Worker %s", e2eScript)
	}
}
