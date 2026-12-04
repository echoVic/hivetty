package remote

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func newDeployGateway(t *testing.T, f *fakeCloudflare) (*Gateway, *memorySecrets) {
	t.Helper()
	if !relayDeploySupported {
		t.Skip("这个系统上不支持一键部署")
	}
	g := newGateway(OpenStore(filepath.Join(t.TempDir(), "remote.json")), newFakeBackend(), "0.4.5")
	sec := newMemorySecrets()
	g.secrets, g.tuneDeploy = sec, f.tune
	return g, sec
}

func waitDeploy(t *testing.T, g *Gateway) *DeployStatus {
	t.Helper()
	waitUntil(t, "部署结束", func() bool { d := g.Status().RelayDeploy; return d != nil && d.State != deployRunning })
	return g.Status().RelayDeploy
}

func TestDeployJobSavesRelayAndToken(t *testing.T) {
	f := newFakeCloudflare(t)
	g, sec := newDeployGateway(t, f)
	if err := g.StartDeploy(DeployRequest{Token: " " + f.token + " "}); err != nil {
		t.Fatal(err)
	}
	if d := waitDeploy(t, g); d.State != deployDone || d.Pending {
		t.Fatalf("应部署成功: %+v", d)
	}
	cfg := g.store.Snapshot()
	wk := f.worker(testAccount, relayScriptName)
	if !cfg.Enabled || cfg.RelayURL != "https://hivetty-relay.alice.workers.dev" || cfg.RelayKey != wk.secrets["ACCESS_KEY"] || cfg.RelaySecret == "" {
		t.Fatal("应保存中继设置并打开远程访问")
	}
	if m := cfg.RelayManaged; m == nil || m.AccountID != testAccount || m.Version != "0.4.5" {
		t.Fatalf("应记下托管: %+v", cfg.RelayManaged)
	}
	if sec.get(testAccount) != f.token {
		t.Fatal("Token 应存进钥匙串")
	}
	st := g.Status()
	if !st.RelayDeploySupported || st.RelayManaged == nil || st.RelayManaged.Version != "0.4.5" {
		t.Fatalf("状态应带上托管信息: %+v", st)
	}
}

func TestDeployJobAsksForAccountAndConfirmation(t *testing.T) {
	f := newFakeCloudflare(t)
	second := "fedcba9876543210fedcba9876543210"
	f.accounts = append(f.accounts, DeployAccount{ID: second, Name: "Work"})
	g, sec := newDeployGateway(t, f)
	if err := g.StartDeploy(DeployRequest{Token: f.token}); err != nil {
		t.Fatal(err)
	}
	if d := waitDeploy(t, g); d.State != deployChooseAccount || len(d.Accounts) != 2 {
		t.Fatalf("应让用户选账号: %+v", d)
	}
	// 选中的账号里已经有别的 Mac 的中继：先确认，确认后换新密钥。
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, secrets: map[string]string{"ACCESS_KEY": "theirs"}, workersDev: true})
	if err := g.StartDeploy(DeployRequest{Token: f.token, AccountID: testAccount}); err != nil {
		t.Fatal(err)
	}
	if d := waitDeploy(t, g); d.State != deployConfirmReset {
		t.Fatalf("应让用户确认换密钥: %+v", d)
	}
	if g.store.Snapshot().RelayURL != "" || sec.get(testAccount) != "" {
		t.Fatal("确认之前什么都不应保存")
	}
	if err := g.StartDeploy(DeployRequest{Token: f.token, AccountID: testAccount, ResetKey: true}); err != nil {
		t.Fatal(err)
	}
	if d := waitDeploy(t, g); d.State != deployDone {
		t.Fatalf("确认后应部署成功: %+v", d)
	}
	if key := g.store.Snapshot().RelayKey; key == "theirs" || key == "" {
		t.Fatal("应换成新密钥")
	}
}

func TestDeployJobReportsFailure(t *testing.T) {
	f := newFakeCloudflare(t)
	f.subdomain = ""
	g, sec := newDeployGateway(t, f)
	if err := g.StartDeploy(DeployRequest{Token: f.token}); err != nil {
		t.Fatal(err)
	}
	if d := waitDeploy(t, g); d.State != deployFailed || d.Error != errNoWorkersDev.Error() || d.Step != "verify" {
		t.Fatalf("应报告失败的原因和步骤: %+v", d)
	}
	if g.store.Snapshot().RelayURL != "" || sec.get(testAccount) != "" {
		t.Fatal("失败时不应保存设置或 Token")
	}
}

func TestDeployJobRejectsBadInputAndOverlap(t *testing.T) {
	f := newFakeCloudflare(t)
	g, _ := newDeployGateway(t, f)
	for _, req := range []DeployRequest{{Token: "short"}, {Token: f.token, Domain: "not a domain"}, {Token: f.token, AccountID: "x"}} {
		if err := g.StartDeploy(req); err == nil {
			t.Fatal("不合法的请求应被拒绝")
		}
	}
	g.mu.Lock()
	g.deployBusy = true
	g.mu.Unlock()
	if err := g.StartDeploy(DeployRequest{Token: f.token}); !errors.Is(err, errDeployBusy) {
		t.Fatalf("正在部署时应拒绝: %v", err)
	}
}

func TestChangingRelayDropsManagedRecord(t *testing.T) {
	f := newFakeCloudflare(t)
	g, sec := newDeployGateway(t, f)
	if err := g.StartDeploy(DeployRequest{Token: f.token}); err != nil {
		t.Fatal(err)
	}
	waitDeploy(t, g)
	key := "new-key"
	if err := g.Configure(Settings{Enabled: true, RelayKey: &key}); err != nil {
		t.Fatal(err)
	}
	if g.store.Snapshot().RelayManaged == nil || sec.get(testAccount) == "" {
		t.Fatal("只改访问密钥不应取消托管")
	}
	empty := ""
	if err := g.Configure(Settings{Enabled: false, RelayURL: &empty}); err != nil {
		t.Fatal(err)
	}
	if g.store.Snapshot().RelayManaged != nil || sec.get(testAccount) != "" {
		t.Fatal("清空中继应取消托管并删掉 Token")
	}
}

func TestDeployLocalRoute(t *testing.T) {
	f := newFakeCloudflare(t)
	g, _ := newDeployGateway(t, f)
	mux := http.NewServeMux()
	g.RegisterLocalRoutes(mux)
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/remote/relay/deploy", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	resp := post(`{"token":"` + f.token + `"}`)
	var st Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil || resp.Code != http.StatusOK || st.RelayDeploy == nil {
		t.Fatalf("应开始部署并返回状态: %d %v", resp.Code, err)
	}
	waitDeploy(t, g)
	if resp := post(`{"token":"short"}`); resp.Code != http.StatusBadRequest {
		t.Fatalf("参数不对应返回 400: %d", resp.Code)
	}
}
