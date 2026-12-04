package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	relayworker "github.com/echoVic/hivetty/relay"
)

// 一键部署用 Go 常量描述中继的配置；手动部署用 relay/wrangler.jsonc。两边必须一致。
func TestRelayDeployConfigMatchesWrangler(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "relay", "wrangler.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string // wrangler.jsonc 里只有整行注释，去掉后就是 JSON
	for _, l := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "//") {
			lines = append(lines, l)
		}
	}
	var cfg struct {
		Name              string `json:"name"`
		Main              string `json:"main"`
		CompatibilityDate string `json:"compatibility_date"`
		Assets            struct {
			Directory      string `json:"directory"`
			Binding        string `json:"binding"`
			RunWorkerFirst bool   `json:"run_worker_first"`
		} `json:"assets"`
		DurableObjects struct {
			Bindings []struct {
				Name      string `json:"name"`
				ClassName string `json:"class_name"`
			} `json:"bindings"`
		} `json:"durable_objects"`
		Migrations []struct {
			Tag              string   `json:"tag"`
			NewSqliteClasses []string `json:"new_sqlite_classes"`
		} `json:"migrations"`
		Observability struct {
			Enabled bool `json:"enabled"`
		} `json:"observability"`
	}
	if err := json.Unmarshal([]byte(strings.Join(lines, "\n")), &cfg); err != nil {
		t.Fatalf("wrangler.jsonc 解析失败: %v", err)
	}
	if cfg.Name != relayScriptName || cfg.CompatibilityDate != relayCompatDate || cfg.Main != "src/index.js" {
		t.Fatalf("名字、兼容日期或入口不一致: %+v", cfg)
	}
	if cfg.Assets.Directory != "../remote/web" || cfg.Assets.Binding != relayAssetsBinding || !cfg.Assets.RunWorkerFirst {
		t.Fatalf("静态资源配置不一致: %+v", cfg.Assets)
	}
	if len(cfg.DurableObjects.Bindings) != 1 || cfg.DurableObjects.Bindings[0].Name != relayRoomsBinding || cfg.DurableObjects.Bindings[0].ClassName != relayRoomClass {
		t.Fatalf("Durable Object 绑定不一致: %+v", cfg.DurableObjects)
	}
	if len(cfg.Migrations) != 1 || cfg.Migrations[0].Tag != relayMigrationTag ||
		len(cfg.Migrations[0].NewSqliteClasses) != 1 || cfg.Migrations[0].NewSqliteClasses[0] != relayRoomClass {
		t.Fatalf("迁移不一致: %+v", cfg.Migrations)
	}
	if !cfg.Observability.Enabled {
		t.Fatal("observability 应开启")
	}
	src, err := os.ReadFile(filepath.Join("..", "relay", "src", "index.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(relayworker.Script, src) || !bytes.Contains(src, []byte(`"/v1/version"`)) {
		t.Fatal("打包的 Worker 代码应是 relay/src/index.js，且带 /v1/version")
	}
}

type handlerTransport struct{ http.Handler }

func (tr handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	rec := httptest.NewRecorder()
	tr.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func handlerClient(h http.Handler) *http.Client {
	return &http.Client{Transport: handlerTransport{h}}
}

func TestFetchRelayVersion(t *testing.T) {
	status, body := http.StatusOK, `{"version":"0.4.5"}`
	hc := handlerClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/version" {
			t.Errorf("路径应为 /v1/version，实际 %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	ctx := context.Background()
	if v, err := fetchRelayVersion(ctx, hc, "https://relay.example.test"); err != nil || v != "0.4.5" {
		t.Fatalf("应读到版本: %q %v", v, err)
	}
	status, body = http.StatusNotFound, "not found"
	if v, err := fetchRelayVersion(ctx, hc, "https://relay.example.test"); err != nil || v != "" {
		t.Fatalf("没有版本接口的旧中继应返回空字符串: %q %v", v, err)
	}
	status = http.StatusBadGateway
	if _, err := fetchRelayVersion(ctx, hc, "https://relay.example.test"); err == nil {
		t.Fatal("其它状态码应报错")
	}
}
func TestRelayAssetsHashLikeWrangler(t *testing.T) {
	files, err := relayAssets(fstest.MapFS{"a.js": {Data: []byte("hello")}, "m.webmanifest": {Data: []byte("{}")}})
	if err != nil || len(files) != 2 {
		t.Fatalf("应有两个文件: %+v %v", files, err)
	}
	// SHA-256(base64("hello") + "js") 的前 32 个十六进制字符。
	if files[0].path != "/a.js" || files[0].hash != "5d81cb7e2afd1222f0934e57f4fb0db8" || !strings.HasPrefix(files[0].mime, "text/javascript") {
		t.Fatalf("a.js 不对: %+v", files[0])
	}
	if files[1].mime != "application/manifest+json" {
		t.Fatalf("webmanifest 的类型不对: %q", files[1].mime)
	}
	web, err := relayAssets(defaultRelayBundle("0.4.5").assets)
	if err != nil || !slices.ContainsFunc(web, func(a relayAsset) bool { return a.path == "/index.html" }) {
		t.Fatalf("手机页面应包含 /index.html: %v", err)
	}
}

func TestRelayFirstUploadSendsEverything(t *testing.T) {
	f := newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	ctx := context.Background()
	jwt, err := d.uploadAssets(ctx, testAccount)
	if err != nil || jwt != "complete-jwt" {
		t.Fatalf("上传资源: %v", err)
	}
	if err := d.uploadScript(ctx, testAccount, jwt, "", "key-1"); err != nil {
		t.Fatal(err)
	}
	wk := f.worker(testAccount, relayScriptName)
	if wk == nil || wk.migrationTag != relayMigrationTag || wk.version != "0.4.5" || wk.secrets["ACCESS_KEY"] != "key-1" {
		t.Fatal("Worker 不对")
	}
	if wk.module != string(relayworker.Script) || wk.moduleType != "application/javascript+module" {
		t.Fatal("Worker 代码或类型不对")
	}
	cfg := wk.meta["assets"].(map[string]any)["config"].(map[string]any)
	if cfg["run_worker_first"] != true || wk.meta["main_module"] != "index.js" || wk.meta["compatibility_date"] != relayCompatDate {
		t.Fatal("metadata 不对")
	}
	web, _ := relayAssets(d.bundle.assets)
	if len(wk.manifest) != len(web) || len(f.stored) != len(web) {
		t.Fatalf("清单应包含全部 %d 个文件: manifest=%d stored=%d", len(web), len(wk.manifest), len(f.stored))
	}
	for _, a := range web {
		if f.types[a.hash] != a.mime || string(f.stored[a.hash]) != string(a.data) {
			t.Fatalf("%s 上传得不对", a.path)
		}
	}
	if f.count("POST /accounts/"+testAccount+"/workers/assets/upload") < 2 {
		t.Fatal("文件多于两个时应分多个桶上传")
	}
}

func TestRelayUploadSkipsAssetsCloudflareHas(t *testing.T) {
	f := newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	ctx := context.Background()
	if _, err := d.uploadAssets(ctx, testAccount); err != nil {
		t.Fatal(err)
	}
	before := f.count("POST /accounts/" + testAccount + "/workers/assets/upload")
	jwt, err := d.uploadAssets(ctx, testAccount)
	if err != nil || jwt != "complete-jwt" || f.count("POST /accounts/"+testAccount+"/workers/assets/upload") != before {
		t.Fatalf("都上传过的文件不应再传: %v", err)
	}
}

func TestRelayUpdateKeepsKeyAndSkipsMigration(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "old"}, workersDev: true})
	if err := f.deployer("0.4.5").update(context.Background(), testAccount); err != nil {
		t.Fatal(err)
	}
	wk := f.worker(testAccount, relayScriptName)
	if wk.version != "0.4.5" || wk.secrets["ACCESS_KEY"] != "old" || !wk.workersDev {
		t.Fatal("更新应保留密钥和地址")
	}
	if _, ok := wk.meta["migrations"]; ok {
		t.Fatal("已经迁移过的不应再带迁移")
	}
	if keep, _ := wk.meta["keep_bindings"].([]any); !slices.Contains(keep, any("secret_text")) {
		t.Fatalf("应带 keep_bindings: %v", wk.meta["keep_bindings"])
	}
}

func TestRelayUpdateNeedsTheWorker(t *testing.T) {
	f := newFakeCloudflare(t)
	err := f.deployer("0.4.5").update(context.Background(), testAccount)
	if err == nil || !strings.Contains(err.Error(), "已经没有中继") {
		t.Fatalf("账号里没有中继时应报错: %v", err)
	}
}
func TestRelayDeployFirstTimeOnWorkersDev(t *testing.T) {
	f := newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	d.lookupAuth = func(context.Context, []string, string) (bool, error) {
		t.Fatal("workers.dev 不应查询权威 DNS")
		return false, nil
	}
	var steps []string
	d.step = func(s string) { steps = append(steps, s) }
	res, err := d.deploy(context.Background(), relayDeployInput{})
	if err != nil {
		t.Fatal(err)
	}
	wk := f.worker(testAccount, relayScriptName)
	if res.URL != "https://hivetty-relay.alice.workers.dev" || res.AccountID != testAccount || !res.Ready || !wk.workersDev {
		t.Fatal("结果不对")
	}
	if len(res.Key) < 40 || wk.secrets["ACCESS_KEY"] != res.Key {
		t.Fatal("应生成访问密钥并写进 Worker")
	}
	if !slices.Equal(steps, []string{"verify", "assets", "script", "route", "wait"}) {
		t.Fatalf("进度不对: %v", steps)
	}
}

func TestRelayDeployToCustomDomain(t *testing.T) {
	const domain = "relay.example.com"
	f := newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	lookups, lookupsAtFirstHTTP := 0, 0
	d.lookupAuth = func(_ context.Context, nameservers []string, host string) (bool, error) {
		if host != domain || !slices.Equal(nameservers, []string{"ns1.example.test", "ns2.example.test"}) {
			t.Fatalf("权威 DNS 查询参数不对: nameservers=%v host=%q", nameservers, host)
		}
		lookups++
		return lookups >= 3, nil
	}
	f.onVersionRequest = func() {
		lookupsAtFirstHTTP = lookups
		f.onVersionRequest = nil
	}
	res, err := d.deploy(context.Background(), relayDeployInput{Domain: domain})
	if err != nil || res.URL != "https://relay.example.com" || !res.Ready || f.domains[domain] != testAccount+"/"+relayScriptName {
		t.Fatalf("应绑定域名: %v", err)
	}
	if got := f.count("GET /zones/" + testZone); got != 1 {
		t.Fatalf("新绑域名后应读取权威 DNS 服务器，实际读取 %d 次", got)
	}
	if lookupsAtFirstHTTP != 3 {
		t.Fatalf("应在第 3 次 DNS 查询找到记录后才访问中继，实际查询 %d 次", lookupsAtFirstHTTP)
	}
	// 再部署一次（这台 Mac 已经在用它）：域名已经绑好，不再请求绑定，密钥不变。
	put := "PUT /accounts/" + testAccount + "/workers/scripts/" + relayScriptName + "/domains/records"
	again, err := f.deployer("0.4.6").deploy(context.Background(), relayDeployInput{Domain: domain, CurrentURL: res.URL, CurrentKey: res.Key})
	if err != nil || again.Key != res.Key || f.count(put) != 1 {
		t.Fatalf("重新部署不应重绑域名或换密钥: %v calls=%d", err, f.count(put))
	}
}

func TestRelayDeployDNSWaitTimesOutWithoutHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeCloudflare(t)
		d := f.deployer("0.4.5")
		d.waitFor, d.waitEvery = 5*time.Millisecond, 2*time.Millisecond
		lookups := 0
		d.lookupAuth = func(context.Context, []string, string) (bool, error) {
			lookups++
			return false, nil
		}
		res, err := d.deploy(context.Background(), relayDeployInput{Domain: "relay.example.com"})
		if err != nil || res.Ready || lookups != 3 || f.count("GET /v1/version") != 0 {
			t.Fatalf("DNS 等待超时应部署成功但未就绪，且不访问中继: err=%v ready=%t lookups=%d HTTP=%d",
				err, res.Ready, lookups, f.count("GET /v1/version"))
		}
	})
}

func TestRelayDeployFallsBackWhenAuthoritativeDNSUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name             string
		zoneStatus       int
		emptyNameservers bool
		graceExceedsWait bool
		wantLookups      int
	}{
		{name: "lookup error", wantLookups: 1},
		{name: "zone error", zoneStatus: http.StatusNotFound},
		{name: "empty nameservers", emptyNameservers: true},
		{name: "grace exceeds deadline", graceExceedsWait: true, wantLookups: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeCloudflare(t)
				if tc.zoneStatus != 0 {
					f.failOnce["GET /zones/"+testZone] = &cfError{Status: tc.zoneStatus, Message: "zone not found"}
				}
				if tc.emptyNameservers {
					f.nameServers = nil
				}
				d := f.deployer("0.4.5")
				if tc.graceExceedsWait {
					d.waitFor = d.dnsGrace / 2
				}
				lookups := 0
				d.lookupAuth = func(context.Context, []string, string) (bool, error) {
					lookups++
					return false, errors.New("TCP port 53 is unreachable")
				}
				start := time.Now()
				f.onVersionRequest = func() {
					if elapsed := time.Since(start); elapsed != d.dnsGrace {
						t.Errorf("应在 DNS 退回等待 %v 后访问中继，实际等待 %v", d.dnsGrace, elapsed)
					}
				}
				res, err := d.deploy(context.Background(), relayDeployInput{Domain: "relay.example.com"})
				wantReady := !tc.graceExceedsWait
				if err != nil || res.Ready != wantReady || lookups != tc.wantLookups {
					t.Fatalf("退回等待结果不对: err=%v ready=%t lookups=%d，应查询 %d 次", err, res.Ready, lookups, tc.wantLookups)
				}
				if tc.graceExceedsWait && f.count("GET /v1/version") != 0 {
					t.Fatal("退回等待超时不应访问中继")
				}
			})
		})
	}
}

func TestRelayDeployCanceledDuringDNSWaitKeepsResult(t *testing.T) {
	f := newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.lookupAuth = func(context.Context, []string, string) (bool, error) {
		cancel()
		return false, context.Canceled
	}
	res, err := d.deploy(ctx, relayDeployInput{Domain: "relay.example.com"})
	if err != nil || res.URL != "https://relay.example.com" || res.Ready || f.count("GET /v1/version") != 0 {
		t.Fatalf("取消 DNS 等待应保留已成功的部署，且不访问中继: err=%v ready=%t HTTP=%d",
			err, res.Ready, f.count("GET /v1/version"))
	}
}

func TestLookupAuthoritativeNetworkError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// IPv6 链路本地地址指定了不存在的接口，连接会失败，也不会查询真实 DNS。
	found, err := lookupAuthoritative(ctx, []string{"fe80::1%4294967295"}, "relay.example.test")
	var dnsErr *net.DNSError
	if found || !errors.As(err, &dnsErr) || dnsErr.IsNotFound {
		t.Fatalf("连不上权威 DNS 应返回网络错误: found=%t err=%v", found, err)
	}
}

func TestRelayDeployKeepsKeyOfThisMacsRelay(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "old"}, workersDev: true})
	res, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{CurrentURL: "https://hivetty-relay.alice.workers.dev", CurrentKey: "old"})
	wk := f.worker(testAccount, relayScriptName)
	if err != nil || res.Key != "old" || wk.secrets["ACCESS_KEY"] != "old" || wk.version != "0.4.5" {
		t.Fatalf("应沿用本机的访问密钥: %v", err)
	}
}

func TestRelayDeployAsksBeforeTakingOverAnotherRelay(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "theirs"}, workersDev: true})
	put := "PUT /accounts/" + testAccount + "/workers/scripts/" + relayScriptName
	if _, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{CurrentURL: "https://other.example.com"}); !errors.Is(err, errConfirmReset) || f.count(put) != 0 {
		t.Fatalf("应先让用户确认，不动 Worker: %v", err)
	}
	res, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{ResetKey: true})
	if err != nil || res.Key == "theirs" || f.worker(testAccount, relayScriptName).secrets["ACCESS_KEY"] != res.Key {
		t.Fatalf("确认后应换新密钥: %v", err)
	}
}

func TestRelayDeployAsksForAccount(t *testing.T) {
	f := newFakeCloudflare(t)
	second := "fedcba9876543210fedcba9876543210"
	f.accounts = append(f.accounts, DeployAccount{ID: second, Name: "Work"})
	var choose *errChooseAccount
	if _, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{}); !errors.As(err, &choose) || len(choose.accounts) != 2 {
		t.Fatalf("多个账号时应让用户选: %v", err)
	}
	d := f.deployer("0.4.5")
	d.waitFor = 0
	res, err := d.deploy(context.Background(), relayDeployInput{AccountID: second})
	if err != nil || res.AccountID != second || f.worker(second, relayScriptName) == nil {
		t.Fatalf("应部署到选中的账号: %v", err)
	}
	if _, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{AccountID: "00000000000000000000000000000000"}); err == nil {
		t.Fatal("访问不到的账号应报错")
	}
}

func TestRelayDeployErrors(t *testing.T) {
	ctx := context.Background()
	f := newFakeCloudflare(t)
	f.subdomain = ""
	if _, err := f.deployer("0.4.5").deploy(ctx, relayDeployInput{}); !errors.Is(err, errNoWorkersDev) {
		t.Fatalf("没开通 workers.dev 应提示: %v", err)
	}
	if f.count("PUT /accounts/"+testAccount+"/workers/scripts/"+relayScriptName) != 0 {
		t.Fatal("没开通 workers.dev 时应在上传之前就停下")
	}

	f = newFakeCloudflare(t)
	f.dnsTaken["relay.example.com"] = true
	_, err := f.deployer("0.4.5").deploy(ctx, relayDeployInput{Domain: "relay.example.com"})
	if err == nil || !strings.Contains(deployErrorText(err), "already has externally managed DNS records") {
		t.Fatalf("域名已有记录时应原样给出 Cloudflare 的原因: %v", err)
	}

	f = newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	d.cf.token = "tok_wrong_wrong_wrong_wrong"
	if _, err := d.deploy(ctx, relayDeployInput{}); deployErrorText(err) != "Token 无效，请检查是否复制完整" {
		t.Fatalf("Token 不对: %v", err)
	}

	f = newFakeCloudflare(t)
	f.failOnce["PUT /accounts/"+testAccount+"/workers/scripts/"+relayScriptName] = &cfError{Status: 403, Code: 10000, Message: "Authentication error"}
	if _, err := f.deployer("0.4.5").deploy(ctx, relayDeployInput{}); !strings.HasPrefix(deployErrorText(err), "Token 缺少权限（Authentication error）") {
		t.Fatalf("权限不够: %v", deployErrorText(err))
	}

	// 部署成功但中继一时访问不到（比如证书还在签发）：不算失败，只是没就绪。
	f = newFakeCloudflare(t)
	f.relayDown = true
	if res, err := f.deployer("0.4.5").deploy(ctx, relayDeployInput{}); err != nil || res.Ready {
		t.Fatalf("访问不到中继时应成功但未就绪: %v", err)
	}
}

func TestNormalizeRelayDomain(t *testing.T) {
	for in, want := range map[string]string{"": "", " https://Relay.Example.com/ ": "relay.example.com", "relay.example.com": "relay.example.com"} {
		if got, err := normalizeRelayDomain(in); err != nil || got != want {
			t.Fatalf("%q → %q %v，应为 %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"localhost", "relay example.com", "x.workers.dev", "https://a.com/path", "https://", "a..example.com", "a.-example.com", "127.0.0.1"} {
		if _, err := normalizeRelayDomain(bad); err == nil {
			t.Fatalf("%q 应不合法", bad)
		}
	}
}
