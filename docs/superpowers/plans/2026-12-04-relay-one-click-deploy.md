# 一键部署中继 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在「设置 → 远程访问」里填 Cloudflare API Token（可选再填域名）就能部署好中继并连上；之后 Hivetty 升级时 daemon 自动更新中继。

**Architecture:** daemon（`remote` 包）直接调 Cloudflare REST API，按 wrangler 4.170 的请求顺序上传手机页面（`remote/web`，已 embed）和中继 Worker（新 `relay` Go 包 embed `relay/src/index.js`）。部署作为后台任务跑，GUI 经本机接口发起并轮询进度。Token 经 `/usr/bin/security -i` 存进钥匙串；daemon 每次连上中继时读它的 `/v1/version`，比自己旧就重新部署（保留访问密钥）。

**Tech Stack:** Go 1.27（标准库：`net/http`、`mime/multipart`、`crypto/sha256`、`io/fs`），mygo UI，Cloudflare Workers JS。

**Spec:** `docs/superpowers/specs/2026-12-04-relay-one-click-deploy-design.md`

## Global Constraints

- 不加新的 Go 依赖。
- `remote`、`client` 包里每一个带汉字的字符串字面量（注释除外）都要在 `daemontext/english.go` 有英文，改完运行 `go generate ./daemontext`；`go test ./daemontext` 会指出缺的。
- GUI 文字走 `tr()`，英文写进 `i18n_en.go`；`enMessages` 是 map 字面量，已有的键（比如「取消」）不能重复写。
- Worker 名字默认 `hivetty-relay`，测试里可替换（`relayDeployer.script`）。
- 不提交、不推送：用户说提交时才提交（分支 `feat/phone-images`，和发图片一起合入）。
- 不碰 `build/darwin-arm64`，不杀正在运行的 daemon，测试 daemon 不用真实 HOME。
- 真实 Cloudflare 部署、在用户的钥匙串里写入非测试条目，都要先征得用户同意。

## File Structure

| 文件 | 职责 |
|---|---|
| `relay/src/index.js`（改） | 新增 `GET /v1/version` |
| `relay/embed.go`（新） | `package relay`，embed Worker 代码 |
| `remote/cloudflare.go`（新） | Cloudflare API 客户端：信封解析、错误、429/5xx 重试 |
| `remote/relay_deploy.go`（新） | 部署参数常量、静态资源清单、上传、部署流程、错误文案、域名整理、读中继版本 |
| `remote/secrets.go` / `secrets_darwin.go` / `secrets_other.go`（新） | Token 存储接口与钥匙串实现 |
| `remote/relay_deploy_job.go`（新） | Gateway 上的部署任务、保存结果、状态视图 |
| `remote/relay_update.go`（新） | 自动更新：版本比较、检查与重新部署、重试 |
| `remote/config.go`、`gateway.go`、`local_api.go`、`relay.go`（改） | 托管记录、Gateway 字段、本机接口与状态、连上中继后触发检查 |
| `client/remote.go`（改） | 新状态字段、`DeployRelay`、`RetryRelayUpdate` |
| `main.go`、`remote_settings.go`、`i18n_en.go`（改） | 设置界面的表单、进度、自动更新状态 |
| 测试 | `remote/cloudflare_test.go`、`remote/cloudflare_fake_test.go`（假 Cloudflare）、`remote/relay_deploy_test.go`、`remote/secrets_test.go`、`remote/secrets_darwin_test.go`、`remote/relay_deploy_job_test.go`、`remote/relay_update_test.go`、`remote/relay_test.go`（改）、`client/remote_test.go`（改）、`remote_settings_test.go`（改） |
| 文档 | `relay/README.md`、`README.md`、`CHANGELOG.md` |

---

### Task 1: 中继的版本接口、embed 与部署常量

**Files:**
- Modify: `relay/src/index.js`（`fetch` 开头）
- Create: `relay/embed.go`
- Create: `remote/relay_deploy.go`
- Create: `remote/relay_deploy_test.go`
- Modify: `remote/relay_test.go`（`TestRelayAgainstRealWorker`）

**Interfaces:**
- Produces: `relay.Script []byte`；常量 `relayScriptName`、`relayCompatDate`、`relayMigrationTag`、`relayRoomsBinding`、`relayRoomClass`、`relayAssetsBinding`；`fetchRelayVersion(ctx context.Context, hc *http.Client, base string) (string, error)`（404 返回 `""`）。

- [ ] **Step 1: 写失败的测试** `remote/relay_deploy_test.go`

```go
package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestFetchRelayVersion(t *testing.T) {
	status, body := http.StatusOK, `{"version":"0.4.5"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/version" {
			t.Errorf("路径应为 /v1/version，实际 %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	ctx := context.Background()
	if v, err := fetchRelayVersion(ctx, srv.Client(), srv.URL); err != nil || v != "0.4.5" {
		t.Fatalf("应读到版本: %q %v", v, err)
	}
	status, body = http.StatusNotFound, "not found"
	if v, err := fetchRelayVersion(ctx, srv.Client(), srv.URL); err != nil || v != "" {
		t.Fatalf("没有版本接口的旧中继应返回空字符串: %q %v", v, err)
	}
	status = http.StatusBadGateway
	if _, err := fetchRelayVersion(ctx, srv.Client(), srv.URL); err == nil {
		t.Fatal("其它状态码应报错")
	}
}
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test ./remote -run 'TestRelayDeployConfigMatchesWrangler|TestFetchRelayVersion'`
Expected: 编译失败（`relayworker` 包、常量、`fetchRelayVersion` 都不存在）。

- [ ] **Step 3: 实现**

`relay/src/index.js`，在 `fetch` 里 `const url = new URL(request.url);` 之后插入：

```js
    if (url.pathname === "/v1/version") {
      // 一键部署时写入的 Hivetty 版本，daemon 据此判断要不要更新中继。手动部署的没有这个变量，返回空字符串。
      return Response.json({ version: env.HIVETTY_VERSION || "" }, { headers: { "Cache-Control": "no-store" } });
    }
```

`relay/embed.go`：

```go
// Package relay 把中继的 Worker 代码带进 daemon，一键部署时上传到用户的 Cloudflare 账号。
// 中继本身是 src/index.js（Cloudflare Worker），手动部署见 README.md。
package relay

import _ "embed"

// Script 是中继 Worker 的代码（ES 模块），即 src/index.js。
//
//go:embed src/index.js
var Script []byte
```

`remote/relay_deploy.go`：

```go
package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// 一键部署中继：把 relay/ 的 Worker 和手机页面经 Cloudflare API 直接部署到用户的账号，
// 不需要 Node 和 wrangler。请求和 wrangler 4.170 的部署流程一致；部署参数和 relay/wrangler.jsonc 一致，由测试核对。
const (
	relayScriptName    = "hivetty-relay"
	relayCompatDate    = "2026-11-01"
	relayMigrationTag  = "v1"
	relayRoomsBinding  = "ROOMS"
	relayRoomClass     = "Room"
	relayAssetsBinding = "ASSETS"
)

// fetchRelayVersion 读中继的 /v1/version。没有这个接口的旧中继返回空字符串。
func fetchRelayVersion(ctx context.Context, hc *http.Client, base string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", nil
	default:
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&v); err != nil {
		return "", err
	}
	return v.Version, nil
}
```

`remote/relay_test.go` 的 `TestRelayAgainstRealWorker`，在 `pairedPhone` 那行之前加：

```go
	// 版本接口：wrangler dev 起的中继没有 HIVETTY_VERSION，返回空字符串。
	if v, err := fetchRelayVersion(context.Background(), http.DefaultClient, relayURL); err != nil || v != "" {
		t.Fatalf("/v1/version 应返回空版本: %q %v", v, err)
	}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test ./remote -run 'TestRelayDeployConfigMatchesWrangler|TestFetchRelayVersion' && go vet ./relay ./remote`
Expected: PASS。

- [ ] **Step 5: 对着本地 Worker 验证 JS 改动**

Run（后台）: `cd relay && npx wrangler dev --port 8787`，等到打印 Ready 后：
`HIVETTY_TEST_RELAY=http://127.0.0.1:8787 go test -count=1 -run TestRelayAgainstRealWorker ./remote/`
Expected: PASS。然后停掉 wrangler dev（按它的 PID，先确认命令行是 `wrangler dev`）。

---

### Task 2: Cloudflare API 客户端

**Files:**
- Create: `remote/cloudflare.go`
- Create: `remote/cloudflare_test.go`

**Interfaces:**
- Produces: `cloudflareAPI` 常量；`type cfError struct{ Status, Code int; Message string }`；`isCFNotFound(error) bool`；`type cfClient`（字段 `base, token string; http *http.Client; sleep func(context.Context, time.Duration) error`）；`newCFClient(base, token string) *cfClient`；`type cfRequest struct{ body []byte; contentType, auth string; header http.Header }`；`cfJSON(v any) cfRequest`；`(*cfClient).call(ctx, method, path string, req cfRequest, out any) error`；`sleepCtx(ctx, d) error`。

- [ ] **Step 1: 写失败的测试** `remote/cloudflare_test.go`

```go
package remote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func cfTestClient(t *testing.T, h http.HandlerFunc) (*cfClient, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := newCFClient(srv.URL, "tok")
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	return c, &slept
}

func TestCFClientDecodesResult(t *testing.T) {
	c, _ := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/accounts" {
			t.Errorf("请求不对: %s %s", r.Header.Get("Authorization"), r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"a1","name":"Mine"}]}`))
	})
	var out []DeployAccount
	if err := c.call(context.Background(), http.MethodGet, "/accounts", cfRequest{}, &out); err != nil || len(out) != 1 || out[0].ID != "a1" {
		t.Fatalf("应解出 result: %+v %v", out, err)
	}
}

func TestCFClientUsesUploadJWTWhenGiven(t *testing.T) {
	c, _ := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jwt-1" || r.Header.Get("Content-Type") != "text/x" || r.Header.Get("X-A") != "b" {
			t.Errorf("头不对: %v", r.Header)
		}
		_, _ = w.Write([]byte(`{"success":true,"result":null}`))
	})
	req := cfRequest{body: []byte("x"), contentType: "text/x", auth: "jwt-1", header: http.Header{"X-A": {"b"}}}
	if err := c.call(context.Background(), http.MethodPost, "/x", req, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCFClientReportsErrors(t *testing.T) {
	c, slept := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}],"result":null}`))
	})
	err := c.call(context.Background(), http.MethodGet, "/accounts", cfRequest{}, nil)
	var ce *cfError
	if !errors.As(err, &ce) || ce.Status != 403 || ce.Code != 10000 || ce.Message != "Authentication error" {
		t.Fatalf("应返回 cfError: %#v", err)
	}
	if len(*slept) != 0 {
		t.Fatal("4xx 不应重试")
	}
	if isCFNotFound(err) || !isCFNotFound(&cfError{Status: 404, Code: 10007}) || !isCFNotFound(&cfError{Status: 404, Code: 10090}) {
		t.Fatal("isCFNotFound 判断不对")
	}
}

func TestCFClientRetriesRateLimitAndServerErrors(t *testing.T) {
	var n atomic.Int32
	c, slept := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":971,"message":"slow down"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":{}}`))
	})
	if err := c.call(context.Background(), http.MethodGet, "/x", cfRequest{}, nil); err != nil || n.Load() != 2 {
		t.Fatalf("429 后应重试成功: n=%d err=%v", n.Load(), err)
	}

	n.Store(0)
	c2, slept2 := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	})
	err := c2.call(context.Background(), http.MethodGet, "/x", cfRequest{}, nil)
	var ce *cfError
	if !errors.As(err, &ce) || ce.Status != 502 || n.Load() != 4 {
		t.Fatalf("5xx 应重试 3 次后报错: n=%d err=%v", n.Load(), err)
	}
	if !slices.Equal(*slept2, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) || len(*slept) != 1 {
		t.Fatalf("重试间隔不对: %v %v", *slept, *slept2)
	}
}
```

（`DeployAccount` 定义在本任务的 `cloudflare.go` 里，Task 4 起直接使用。）

- [ ] **Step 2: 运行，确认失败**

Run: `go test ./remote -run TestCFClient`
Expected: 编译失败（`newCFClient` 等未定义）。

- [ ] **Step 3: 实现** `remote/cloudflare.go`

```go
package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// cloudflareAPI 是 Cloudflare REST API 的根地址。
const cloudflareAPI = "https://api.cloudflare.com/client/v4"

// cfNotFoundCodes 是 Cloudflare 表示「没有这个资源」的错误码（Worker、服务、workers.dev 子域），和 wrangler 的判断一致。
var cfNotFoundCodes = []int{10007, 10090, 10092}

// cfRetryDelays 是遇到 429 或 5xx 时，每次重试前的等待。
var cfRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// DeployAccount 是一个可以部署到的 Cloudflare 账号。
type DeployAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// cfError 是 Cloudflare API 返回的错误：HTTP 状态码，以及它给的第一个错误码和说明。
type cfError struct {
	Status  int
	Code    int
	Message string
}

func (e *cfError) Error() string {
	return fmt.Sprintf("Cloudflare 返回错误（HTTP %d，代码 %d）：%s", e.Status, e.Code, e.Message)
}

func isCFNotFound(err error) bool {
	var ce *cfError
	return errors.As(err, &ce) && slices.Contains(cfNotFoundCodes, ce.Code)
}

// cfClient 调用 Cloudflare API。请求体都在内存里，重试时原样再发一次。
type cfClient struct {
	base  string
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newCFClient(base, token string) *cfClient {
	return &cfClient{base: base, token: token, http: &http.Client{Timeout: 60 * time.Second}, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// cfRequest 是一次请求的内容。auth 为空时用 API Token；上传静态资源时换成 Cloudflare 发的临时 JWT。
type cfRequest struct {
	body        []byte
	contentType string
	auth        string
	header      http.Header
}

func cfJSON(v any) cfRequest {
	b, _ := json.Marshal(v)
	return cfRequest{body: b, contentType: "application/json"}
}

// call 发一个请求，把返回的 result 解到 out（可以为 nil）。429 和 5xx 等一会儿重试，最多 3 次。
func (c *cfClient) call(ctx context.Context, method, path string, req cfRequest, out any) error {
	for attempt := 0; ; attempt++ {
		status, err := c.once(ctx, method, path, req, out)
		retry := status == http.StatusTooManyRequests || status >= 500
		if err == nil || !retry || attempt >= len(cfRetryDelays) {
			return err
		}
		if c.sleep(ctx, cfRetryDelays[attempt]) != nil {
			return err
		}
	}
}

func (c *cfClient) once(ctx context.Context, method, path string, req cfRequest, out any) (int, error) {
	var body io.Reader
	if req.body != nil {
		body = bytes.NewReader(req.body)
	}
	hr, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, err
	}
	for k, v := range req.header {
		hr.Header[k] = v
	}
	auth := req.auth
	if auth == "" {
		auth = c.token
	}
	hr.Header.Set("Authorization", "Bearer "+auth)
	if req.contentType != "" {
		hr.Header.Set("Content-Type", req.contentType)
	}
	resp, err := c.http.Do(hr)
	if err != nil {
		return 0, fmt.Errorf("连不上 Cloudflare：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("连不上 Cloudflare：%w", err)
	}
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return resp.StatusCode, &cfError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw[:min(len(raw), 200)]))}
	}
	if !env.Success || resp.StatusCode >= 400 {
		e := &cfError{Status: resp.StatusCode}
		if len(env.Errors) > 0 {
			e.Code, e.Message = env.Errors[0].Code, env.Errors[0].Message
		}
		return resp.StatusCode, e
	}
	if out != nil && len(env.Result) > 0 && string(env.Result) != "null" {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return resp.StatusCode, fmt.Errorf("Cloudflare 的返回看不懂：%w", err)
		}
	}
	return resp.StatusCode, nil
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test ./remote -run TestCFClient`
Expected: PASS。

---

### Task 3: 假 Cloudflare、静态资源与脚本上传、更新

**Files:**
- Create: `remote/cloudflare_fake_test.go`
- Modify: `remote/relay_deploy.go`
- Modify: `remote/relay_deploy_test.go`

**Interfaces:**
- Consumes: Task 1 常量、`relayworker.Script`；Task 2 `cfClient`、`cfRequest`、`cfJSON`、`isCFNotFound`。
- Produces: `type relayBundle struct{ script []byte; assets fs.FS; version string }`；`defaultRelayBundle(version string) relayBundle`；`type relayAsset struct{ path, hash, mime string; data []byte }`；`relayAssets(fs.FS) ([]relayAsset, error)`；`type relayDeployer struct{ cf *cfClient; bundle relayBundle; script string; http *http.Client; waitEvery, waitFor time.Duration; step func(string) }`；方法 `scriptPath(account) string`、`report(step)`、`existing(ctx, account) (relayExisting, error)`、`uploadAssets(ctx, account) (string, error)`、`uploadScript(ctx, account, assetsJWT, migrationTag, accessKey string) error`、`update(ctx, account) error`。测试侧：`newFakeCloudflare(t) *fakeCloudflare`、`(*fakeCloudflare).deployer(version string) *relayDeployer`、`(*fakeCloudflare).tune(*relayDeployer)`、常量 `testAccount`。

- [ ] **Step 1: 写假 Cloudflare** `remote/cloudflare_fake_test.go`

```go
package remote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAccount = "0123456789abcdef0123456789abcdef"

// fakeCloudflare 模拟一键部署用到的 Cloudflare API：路径、返回格式、错误码按真实接口来，
// 并记下收到的东西供测试核对。部署好的中继也由它扮演：/v1/version 按 Host 找到对应的 Worker。
type fakeCloudflare struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	token     string
	accounts  []DeployAccount
	subdomain string                 // 账号的 workers.dev 子域，空表示没开通
	scripts   map[string]*fakeWorker // 账号/Worker 名 → Worker
	domains   map[string]string      // 自定义域名 → 账号/Worker 名
	dnsTaken  map[string]bool        // 已经有 DNS 记录的域名
	stored    map[string][]byte      // 已上传的资源：hash → 内容
	types     map[string]string      // hash → 上传时的 Content-Type
	pending   []string               // 当前上传会话还缺的 hash
	manifest  map[string]string      // 当前上传会话的清单：路径 → hash
	relayDown bool                   // 部署好的中继暂时访问不到
	calls     []string               // "METHOD 路径"
	failOnce  map[string]*cfError    // "METHOD 路径" → 下一次返回这个错误
}

type fakeWorker struct {
	module       string
	moduleType   string
	meta         map[string]any
	migrationTag string
	version      string
	secrets      map[string]string
	workersDev   bool
	manifest     map[string]string
}

func newFakeCloudflare(t *testing.T) *fakeCloudflare {
	t.Helper()
	f := &fakeCloudflare{
		t: t, token: strings.Repeat("t", 24), accounts: []DeployAccount{{ID: testAccount, Name: "Mine"}},
		subdomain: "alice", scripts: map[string]*fakeWorker{}, domains: map[string]string{}, dnsTaken: map[string]bool{},
		stored: map[string][]byte{}, types: map[string]string{}, failOnce: map[string]*cfError{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /accounts", f.listAccounts)
	mux.HandleFunc("GET /accounts/{acct}/workers/services/{name}", f.getService)
	mux.HandleFunc("POST /accounts/{acct}/workers/scripts/{name}/assets-upload-session", f.uploadSession)
	mux.HandleFunc("POST /accounts/{acct}/workers/assets/upload", f.uploadAssets)
	mux.HandleFunc("PUT /accounts/{acct}/workers/scripts/{name}", f.putScript)
	mux.HandleFunc("GET /accounts/{acct}/workers/subdomain", f.getSubdomain)
	mux.HandleFunc("POST /accounts/{acct}/workers/scripts/{name}/subdomain", f.enableSubdomain)
	mux.HandleFunc("GET /accounts/{acct}/workers/domains/records", f.listDomains)
	mux.HandleFunc("PUT /accounts/{acct}/workers/scripts/{name}/domains/records", f.putDomains)
	mux.HandleFunc("GET /v1/version", f.relayVersion)
	f.srv = httptest.NewServer(f.wrap(mux))
	t.Cleanup(f.srv.Close)
	return f
}

// worker 返回账号里的一个 Worker；测试里直接摆放已有的 Worker 也用它。
func (f *fakeCloudflare) worker(acct, name string) *fakeWorker { return f.scripts[acct+"/"+name] }

func (f *fakeCloudflare) putWorker(acct, name string, w *fakeWorker) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts[acct+"/"+name] = w
}

func (f *fakeCloudflare) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (f *fakeCloudflare) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/v1/version" {
			next.ServeHTTP(w, r)
			return
		}
		key := r.Method + " " + r.URL.Path
		f.calls = append(f.calls, key)
		if e := f.failOnce[key]; e != nil {
			delete(f.failOnce, key)
			f.fail(w, e.Status, e.Code, e.Message)
			return
		}
		want := "Bearer " + f.token
		if strings.HasSuffix(r.URL.Path, "/workers/assets/upload") {
			want = "Bearer upload-jwt"
		}
		if r.Header.Get("Authorization") != want {
			f.fail(w, http.StatusUnauthorized, 1000, "Invalid API Token")
			return
		}
		if parts := strings.Split(r.URL.Path, "/"); len(parts) > 2 && parts[1] == "accounts" &&
			!slices.ContainsFunc(f.accounts, func(a DeployAccount) bool { return a.ID == parts[2] }) {
			f.fail(w, http.StatusForbidden, 10000, "Authentication error")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (f *fakeCloudflare) reply(w http.ResponseWriter, status int, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": result})
}

func (f *fakeCloudflare) fail(w http.ResponseWriter, status, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": code, "message": msg}}, "result": nil})
}

func (f *fakeCloudflare) listAccounts(w http.ResponseWriter, r *http.Request) {
	f.reply(w, http.StatusOK, f.accounts)
}

func (f *fakeCloudflare) getService(w http.ResponseWriter, r *http.Request) {
	wk := f.worker(r.PathValue("acct"), r.PathValue("name"))
	if wk == nil {
		f.fail(w, http.StatusNotFound, 10090, "workers.api.error.service_not_found")
		return
	}
	f.reply(w, http.StatusOK, map[string]any{"default_environment": map[string]any{"script": map[string]any{"migration_tag": wk.migrationTag}}})
}

func (f *fakeCloudflare) uploadSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Manifest map[string]struct {
			Hash string `json:"hash"`
			Size int    `json:"size"`
		} `json:"manifest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Manifest) == 0 {
		f.fail(w, http.StatusBadRequest, 10021, "bad manifest")
		return
	}
	f.manifest, f.pending = map[string]string{}, nil
	for p, e := range body.Manifest {
		if !strings.HasPrefix(p, "/") || len(e.Hash) != 32 || e.Size <= 0 {
			f.fail(w, http.StatusBadRequest, 10021, "bad manifest entry "+p)
			return
		}
		f.manifest[p] = e.Hash
		if _, ok := f.stored[e.Hash]; !ok && !slices.Contains(f.pending, e.Hash) {
			f.pending = append(f.pending, e.Hash)
		}
	}
	sort.Strings(f.pending)
	if len(f.pending) == 0 {
		f.reply(w, http.StatusOK, map[string]any{"jwt": "complete-jwt", "buckets": []any{}})
		return
	}
	var buckets [][]string // 两个一桶，测试多个桶的情况
	for i := 0; i < len(f.pending); i += 2 {
		buckets = append(buckets, f.pending[i:min(i+2, len(f.pending))])
	}
	f.reply(w, http.StatusOK, map[string]any{"jwt": "upload-jwt", "buckets": buckets})
}

func (f *fakeCloudflare) uploadAssets(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("base64") != "true" || r.ParseMultipartForm(32<<20) != nil {
		f.fail(w, http.StatusBadRequest, 10021, "bad upload")
		return
	}
	for hash, files := range r.MultipartForm.File {
		fh := files[0]
		rd, _ := fh.Open()
		raw, _ := io.ReadAll(rd)
		data, err := base64.StdEncoding.DecodeString(string(raw))
		if err != nil || fh.Filename != hash {
			f.fail(w, http.StatusBadRequest, 10021, "bad part "+hash)
			return
		}
		f.stored[hash], f.types[hash] = data, fh.Header.Get("Content-Type")
		f.pending = slices.DeleteFunc(f.pending, func(h string) bool { return h == hash })
	}
	if len(f.pending) == 0 {
		f.reply(w, http.StatusCreated, map[string]any{"jwt": "complete-jwt"})
		return
	}
	f.reply(w, http.StatusAccepted, map[string]any{})
}

func (f *fakeCloudflare) putScript(w http.ResponseWriter, r *http.Request) {
	if r.ParseMultipartForm(32<<20) != nil || len(r.MultipartForm.Value["metadata"]) != 1 || len(r.MultipartForm.File["index.js"]) != 1 {
		f.fail(w, http.StatusBadRequest, 10021, "bad form")
		return
	}
	var meta map[string]any
	if json.Unmarshal([]byte(r.MultipartForm.Value["metadata"][0]), &meta) != nil {
		f.fail(w, http.StatusBadRequest, 10021, "bad metadata")
		return
	}
	if a, _ := meta["assets"].(map[string]any); a == nil || a["jwt"] != "complete-jwt" {
		f.fail(w, http.StatusBadRequest, 10021, "assets jwt missing")
		return
	}
	key := r.PathValue("acct") + "/" + r.PathValue("name")
	old := f.scripts[key]
	tag := ""
	if old != nil {
		tag = old.migrationTag
	}
	if m, ok := meta["migrations"].(map[string]any); ok {
		if oldTag, _ := m["old_tag"].(string); oldTag != tag {
			f.fail(w, http.StatusBadRequest, 10079, "migration tag mismatch")
			return
		}
		tag, _ = m["new_tag"].(string)
	} else if tag == "" {
		f.fail(w, http.StatusBadRequest, 10074, "Durable Object class needs a migration")
		return
	}
	secrets := map[string]string{}
	if keep, _ := meta["keep_bindings"].([]any); old != nil && slices.Contains(keep, any("secret_text")) {
		for k, v := range old.secrets {
			secrets[k] = v
		}
	}
	wk := &fakeWorker{meta: meta, migrationTag: tag, secrets: secrets, manifest: f.manifest}
	if old != nil {
		wk.workersDev = old.workersDev
	}
	for _, b := range meta["bindings"].([]any) {
		bm := b.(map[string]any)
		switch {
		case bm["type"] == "secret_text":
			secrets[bm["name"].(string)] = bm["text"].(string)
		case bm["type"] == "plain_text" && bm["name"] == "HIVETTY_VERSION":
			wk.version = bm["text"].(string)
		}
	}
	fh := r.MultipartForm.File["index.js"][0]
	rd, _ := fh.Open()
	src, _ := io.ReadAll(rd)
	wk.module, wk.moduleType = string(src), fh.Header.Get("Content-Type")
	f.scripts[key] = wk
	f.reply(w, http.StatusOK, map[string]any{"id": r.PathValue("name")})
}

func (f *fakeCloudflare) getSubdomain(w http.ResponseWriter, r *http.Request) {
	if f.subdomain == "" {
		f.fail(w, http.StatusNotFound, 10007, "workers.api.error.subdomain_not_found")
		return
	}
	f.reply(w, http.StatusOK, map[string]any{"subdomain": f.subdomain})
}

func (f *fakeCloudflare) enableSubdomain(w http.ResponseWriter, r *http.Request) {
	wk := f.worker(r.PathValue("acct"), r.PathValue("name"))
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if r.Header.Get("Cloudflare-Workers-Script-Api-Date") != "2025-08-01" || json.NewDecoder(r.Body).Decode(&body) != nil {
		f.fail(w, http.StatusBadRequest, 10021, "bad subdomain request")
		return
	}
	if wk == nil {
		f.fail(w, http.StatusNotFound, 10007, "workers.api.error.script_not_found")
		return
	}
	wk.workersDev = body.Enabled
	f.reply(w, http.StatusOK, map[string]any{"enabled": body.Enabled, "previews_enabled": false})
}

func (f *fakeCloudflare) listDomains(w http.ResponseWriter, r *http.Request) {
	want := r.PathValue("acct") + "/" + r.URL.Query().Get("service")
	out := []map[string]string{}
	for host, key := range f.domains {
		if key == want {
			out = append(out, map[string]string{"hostname": host, "service": r.URL.Query().Get("service")})
		}
	}
	f.reply(w, http.StatusOK, out)
}

func (f *fakeCloudflare) putDomains(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OverrideOrigin bool `json:"override_existing_origin"`
		OverrideDNS    bool `json:"override_existing_dns_record"`
		Origins        []struct {
			Hostname string `json:"hostname"`
		} `json:"origins"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Origins) == 0 {
		f.fail(w, http.StatusBadRequest, 10021, "bad domains")
		return
	}
	key := r.PathValue("acct") + "/" + r.PathValue("name")
	for _, o := range body.Origins {
		if f.dnsTaken[o.Hostname] && !body.OverrideDNS {
			f.fail(w, http.StatusConflict, 100117, "Hostname '"+o.Hostname+"' already has externally managed DNS records")
			return
		}
		if other := f.domains[o.Hostname]; other != "" && other != key && !body.OverrideOrigin {
			f.fail(w, http.StatusConflict, 100116, "Hostname is already attached to another Worker")
			return
		}
		f.domains[o.Hostname] = key
	}
	f.reply(w, http.StatusOK, nil)
}

func (f *fakeCloudflare) relayVersion(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.Host)
	key := f.domains[host]
	if key == "" && f.subdomain != "" && strings.HasSuffix(host, "."+f.subdomain+".workers.dev") {
		if wk := f.scripts[testAccount+"/"+strings.TrimSuffix(host, "."+f.subdomain+".workers.dev")]; wk != nil && wk.workersDev {
			key = testAccount + "/" + strings.TrimSuffix(host, "."+f.subdomain+".workers.dev")
		}
	}
	wk := f.scripts[key]
	if wk == nil || f.relayDown {
		http.Error(w, "no route", http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"version": wk.version})
}

// toServer 把所有请求送到测试服务器，保留原来的 Host，好让假中继按域名找到 Worker。
type toServer struct{ target *url.URL }

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Host = r.URL.Host
	r2.URL.Scheme, r2.URL.Host = t.target.Scheme, t.target.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// tune 让部署器连这个假 Cloudflare：不真的等待，访问中继也送到这里。
func (f *fakeCloudflare) tune(d *relayDeployer) {
	u, _ := url.Parse(f.srv.URL)
	d.cf.base = f.srv.URL
	d.cf.sleep = func(context.Context, time.Duration) error { return nil }
	d.http = &http.Client{Transport: toServer{u}, Timeout: 5 * time.Second}
	d.waitEvery, d.waitFor = 10*time.Millisecond, 300*time.Millisecond
}

func (f *fakeCloudflare) deployer(version string) *relayDeployer {
	d := &relayDeployer{cf: newCFClient(f.srv.URL, f.token), bundle: defaultRelayBundle(version), script: relayScriptName}
	f.tune(d)
	return d
}
```

（`relayVersion` 里 workers.dev 只认 `testAccount` 下的 Worker：测试中多账号的用例不走 workers.dev 的等待校验，见 Task 4。）

- [ ] **Step 2: 写失败的测试**，追加到 `remote/relay_deploy_test.go`（import 补上 `slices`、`testing/fstest`）：

```go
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
		t.Fatalf("上传资源: %q %v", jwt, err)
	}
	if err := d.uploadScript(ctx, testAccount, jwt, "", "key-1"); err != nil {
		t.Fatal(err)
	}
	wk := f.worker(testAccount, relayScriptName)
	if wk == nil || wk.migrationTag != relayMigrationTag || wk.version != "0.4.5" || wk.secrets["ACCESS_KEY"] != "key-1" {
		t.Fatalf("Worker 不对: %+v", wk)
	}
	if wk.module != string(relayworker.Script) || wk.moduleType != "application/javascript+module" {
		t.Fatal("Worker 代码或类型不对")
	}
	cfg := wk.meta["assets"].(map[string]any)["config"].(map[string]any)
	if cfg["run_worker_first"] != true || wk.meta["main_module"] != "index.js" || wk.meta["compatibility_date"] != relayCompatDate {
		t.Fatalf("metadata 不对: %+v", wk.meta)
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
		t.Fatalf("都上传过的文件不应再传: %q %v", jwt, err)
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
		t.Fatalf("更新应保留密钥和地址: %+v", wk)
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
```


- [ ] **Step 3: 运行，确认失败**

Run: `go test ./remote -run 'TestRelayAssets|TestRelayFirstUpload|TestRelayUploadSkips|TestRelayUpdate'`
Expected: 编译失败（`relayDeployer`、`relayAssets` 等未定义）。

- [ ] **Step 4: 实现**，追加到 `remote/relay_deploy.go`（import 增加 `bytes`、`crypto/sha256`、`encoding/base64`、`encoding/hex`、`errors`、`io/fs`、`mime`、`mime/multipart`、`net/textproto`、`path`、`strings`、`time`，以及 `relayworker "github.com/echoVic/hivetty/relay"`）：

```go
// relayBundle 是要部署的东西：Worker 代码、手机页面，以及写进中继的 Hivetty 版本。
type relayBundle struct {
	script  []byte
	assets  fs.FS
	version string
}

func defaultRelayBundle(version string) relayBundle {
	web, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err) // go:embed 的目录一定在
	}
	return relayBundle{script: relayworker.Script, assets: web, version: version}
}

// relayAsset 是手机页面里的一个文件。hash 的算法和 wrangler 的清单一致（内容的 base64 加扩展名，取摘要的前 32 位）。
type relayAsset struct {
	path string // 以 / 开头
	hash string
	mime string
	data []byte
}

// relayAssetTypes 补上 Go 的类型表里没有的扩展名；Cloudflare 按上传时给的类型回给浏览器。
var relayAssetTypes = map[string]string{".webmanifest": "application/manifest+json"}

func relayAssets(fsys fs.FS) ([]relayAsset, error) {
	var out []relayAsset
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		ext := path.Ext(p)
		typ := relayAssetTypes[ext]
		if typ == "" {
			typ = mime.TypeByExtension(ext)
		}
		if typ == "" {
			typ = "application/octet-stream"
		}
		sum := sha256.Sum256([]byte(base64.StdEncoding.EncodeToString(data) + strings.TrimPrefix(ext, ".")))
		out = append(out, relayAsset{path: "/" + p, hash: hex.EncodeToString(sum[:])[:32], mime: typ, data: data})
		return nil
	})
	return out, err
}

// relayDeployer 把中继部署到一个 Cloudflare 账号。字段在测试里可以替换。
type relayDeployer struct {
	cf        *cfClient
	bundle    relayBundle
	script    string       // Worker 名字
	http      *http.Client // 访问部署好的中继
	waitEvery time.Duration
	waitFor   time.Duration
	step      func(string) // 报告进度：verify、assets、script、route、wait
}

func (d *relayDeployer) scriptPath(account string) string {
	return "/accounts/" + account + "/workers/scripts/" + d.script
}

func (d *relayDeployer) report(step string) {
	if d.step != nil {
		d.step(step)
	}
}

// relayExisting 是账号里已有的中继 Worker。
type relayExisting struct {
	found        bool
	migrationTag string
}

func (d *relayDeployer) existing(ctx context.Context, account string) (relayExisting, error) {
	var svc struct {
		DefaultEnvironment struct {
			Script struct {
				MigrationTag string `json:"migration_tag"`
			} `json:"script"`
		} `json:"default_environment"`
	}
	err := d.cf.call(ctx, http.MethodGet, "/accounts/"+account+"/workers/services/"+d.script, cfRequest{}, &svc)
	if isCFNotFound(err) {
		return relayExisting{}, nil
	}
	if err != nil {
		return relayExisting{}, err
	}
	return relayExisting{found: true, migrationTag: svc.DefaultEnvironment.Script.MigrationTag}, nil
}

// uploadAssets 上传手机页面：先登记清单，Cloudflare 回答缺哪些文件，只传缺的。返回上传脚本时要带的 JWT。
func (d *relayDeployer) uploadAssets(ctx context.Context, account string) (string, error) {
	files, err := relayAssets(d.bundle.assets)
	if err != nil {
		return "", err
	}
	manifest := map[string]any{}
	byHash := map[string]relayAsset{}
	for _, f := range files {
		manifest[f.path] = map[string]any{"hash": f.hash, "size": len(f.data)}
		byHash[f.hash] = f
	}
	var session struct {
		JWT     string     `json:"jwt"`
		Buckets [][]string `json:"buckets"`
	}
	if err := d.cf.call(ctx, http.MethodPost, d.scriptPath(account)+"/assets-upload-session",
		cfJSON(map[string]any{"manifest": manifest}), &session); err != nil {
		return "", err
	}
	if len(session.Buckets) == 0 {
		return session.JWT, nil
	}
	completion := ""
	for _, bucket := range session.Buckets {
		body, ctype, err := assetBucketBody(bucket, byHash)
		if err != nil {
			return "", err
		}
		var done struct {
			JWT string `json:"jwt"`
		}
		if err := d.cf.call(ctx, http.MethodPost, "/accounts/"+account+"/workers/assets/upload?base64=true",
			cfRequest{body: body, contentType: ctype, auth: session.JWT}, &done); err != nil {
			return "", err
		}
		if done.JWT != "" {
			completion = done.JWT
		}
	}
	if completion == "" {
		return "", errors.New("Cloudflare 没有确认手机页面已经传完")
	}
	return completion, nil
}

// assetBucketBody 把一桶文件写成上传用的 multipart：每个文件一部分，名字是 hash，内容是 base64。
func assetBucketBody(bucket []string, byHash map[string]relayAsset) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, h := range bucket {
		f, ok := byHash[h]
		if !ok {
			return nil, "", fmt.Errorf("Cloudflare 要了一个不在清单里的文件：%s", h)
		}
		part, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {fmt.Sprintf(`form-data; name="%s"; filename="%s"`, h, h)},
			"Content-Type":        {f.mime},
		})
		if err != nil {
			return nil, "", err
		}
		if _, err := io.WriteString(part, base64.StdEncoding.EncodeToString(f.data)); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

// uploadScript 上传 Worker 并立即生效。accessKey 非空时设成新的 ACCESS_KEY，为空时保留已有的。
// migrationTag 是账号里这个 Worker 现在的迁移标记，第一次部署时为空。
func (d *relayDeployer) uploadScript(ctx context.Context, account, assetsJWT, migrationTag, accessKey string) error {
	bindings := []map[string]string{
		{"type": "durable_object_namespace", "name": relayRoomsBinding, "class_name": relayRoomClass},
		{"type": "assets", "name": relayAssetsBinding},
		{"type": "plain_text", "name": "HIVETTY_VERSION", "text": d.bundle.version},
	}
	meta := map[string]any{
		"main_module":        "index.js",
		"compatibility_date": relayCompatDate,
		"assets":             map[string]any{"jwt": assetsJWT, "config": map[string]any{"run_worker_first": true}},
		"observability":      map[string]any{"enabled": true},
	}
	if accessKey != "" {
		bindings = append(bindings, map[string]string{"type": "secret_text", "name": "ACCESS_KEY", "text": accessKey})
	} else {
		meta["keep_bindings"] = []string{"secret_text"}
	}
	meta["bindings"] = bindings
	steps := []map[string]any{{"new_sqlite_classes": []string{relayRoomClass}}}
	switch migrationTag {
	case relayMigrationTag:
	case "":
		meta["migrations"] = map[string]any{"new_tag": relayMigrationTag, "steps": steps}
	default:
		meta["migrations"] = map[string]any{"old_tag": migrationTag, "new_tag": relayMigrationTag, "steps": steps}
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("metadata", string(metaJSON)); err != nil {
		return err
	}
	part, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="index.js"; filename="index.js"`},
		"Content-Type":        {"application/javascript+module"},
	})
	if err != nil {
		return err
	}
	if _, err := part.Write(d.bundle.script); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return d.cf.call(ctx, http.MethodPut, d.scriptPath(account), cfRequest{body: buf.Bytes(), contentType: w.FormDataContentType()}, nil)
}

// update 把账号里已有的中继换成这个版本：只换代码和手机页面，访问密钥、地址和域名都不动。
func (d *relayDeployer) update(ctx context.Context, account string) error {
	ex, err := d.existing(ctx, account)
	if err != nil {
		return err
	}
	if !ex.found {
		return errors.New("这个 Cloudflare 账号里已经没有中继了，请重新一键部署")
	}
	jwt, err := d.uploadAssets(ctx, account)
	if err != nil {
		return err
	}
	return d.uploadScript(ctx, account, jwt, ex.migrationTag, "")
}
```

- [ ] **Step 5: 运行，确认通过**

Run: `go test ./remote -run 'TestRelayAssets|TestRelayFirstUpload|TestRelayUploadSkips|TestRelayUpdate|TestCFClient|TestFetchRelayVersion'`
Expected: PASS。

---

### Task 4: 完整的部署流程与错误文案

**Files:**
- Modify: `remote/relay_deploy.go`
- Modify: `remote/relay_deploy_test.go`

**Interfaces:**
- Consumes: Task 3 的 `relayDeployer` 及其方法、Task 2 `cfError`、`randomToken(n int) (string, error)`（`remote/devices.go`）、`hostnamePattern`（`remote/local_api.go`）。
- Produces: `type relayDeployInput struct{ AccountID, Domain string; ResetKey bool; CurrentURL, CurrentKey string }`；`type relayDeployResult struct{ AccountID, URL, Key string; Ready bool }`；`type errChooseAccount struct{ accounts []DeployAccount }`；`errConfirmReset`、`errNoWorkersDev`、`errBadToken`；`(*relayDeployer).deploy(ctx, relayDeployInput) (relayDeployResult, error)`；`deployErrorText(error) string`；`normalizeRelayDomain(string) (string, error)`。

- [ ] **Step 1: 写失败的测试**，追加到 `remote/relay_deploy_test.go`（import 补 `errors`）：

```go
func TestRelayDeployFirstTimeOnWorkersDev(t *testing.T) {
	f := newFakeCloudflare(t)
	d := f.deployer("0.4.5")
	var steps []string
	d.step = func(s string) { steps = append(steps, s) }
	res, err := d.deploy(context.Background(), relayDeployInput{})
	if err != nil {
		t.Fatal(err)
	}
	wk := f.worker(testAccount, relayScriptName)
	if res.URL != "https://hivetty-relay.alice.workers.dev" || res.AccountID != testAccount || !res.Ready || !wk.workersDev {
		t.Fatalf("结果不对: %+v", res)
	}
	if len(res.Key) < 40 || wk.secrets["ACCESS_KEY"] != res.Key {
		t.Fatalf("应生成访问密钥并写进 Worker: %q", res.Key)
	}
	if !slices.Equal(steps, []string{"verify", "assets", "script", "route", "wait"}) {
		t.Fatalf("进度不对: %v", steps)
	}
}

func TestRelayDeployToCustomDomain(t *testing.T) {
	f := newFakeCloudflare(t)
	res, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{Domain: "relay.example.com"})
	if err != nil || res.URL != "https://relay.example.com" || !res.Ready || f.domains["relay.example.com"] != testAccount+"/"+relayScriptName {
		t.Fatalf("应绑定域名: %+v %v", res, err)
	}
	// 再部署一次（这台 Mac 已经在用它）：域名已经绑好，不再请求绑定，密钥不变。
	put := "PUT /accounts/" + testAccount + "/workers/scripts/" + relayScriptName + "/domains/records"
	again, err := f.deployer("0.4.6").deploy(context.Background(), relayDeployInput{Domain: "relay.example.com", CurrentURL: res.URL, CurrentKey: res.Key})
	if err != nil || again.Key != res.Key || f.count(put) != 1 {
		t.Fatalf("重新部署不应重绑域名或换密钥: %+v %v calls=%d", again, err, f.count(put))
	}
}

func TestRelayDeployKeepsKeyOfThisMacsRelay(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "old"}, workersDev: true})
	res, err := f.deployer("0.4.5").deploy(context.Background(), relayDeployInput{CurrentURL: "https://hivetty-relay.alice.workers.dev", CurrentKey: "old"})
	wk := f.worker(testAccount, relayScriptName)
	if err != nil || res.Key != "old" || wk.secrets["ACCESS_KEY"] != "old" || wk.version != "0.4.5" {
		t.Fatalf("应沿用本机的访问密钥: %+v %v", res, err)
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
		t.Fatalf("确认后应换新密钥: %+v %v", res, err)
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
		t.Fatalf("应部署到选中的账号: %+v %v", res, err)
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
		t.Fatalf("访问不到中继时应成功但未就绪: %+v %v", res, err)
	}
}

func TestNormalizeRelayDomain(t *testing.T) {
	for in, want := range map[string]string{"": "", " https://Relay.Example.com/ ": "relay.example.com", "relay.example.com": "relay.example.com"} {
		if got, err := normalizeRelayDomain(in); err != nil || got != want {
			t.Fatalf("%q → %q %v，应为 %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"localhost", "relay example.com", "x.workers.dev", "https://a.com/path"} {
		if _, err := normalizeRelayDomain(bad); err == nil {
			t.Fatalf("%q 应不合法", bad)
		}
	}
}
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test ./remote -run 'TestRelayDeploy|TestNormalizeRelayDomain'`
Expected: 编译失败。

- [ ] **Step 3: 实现**，追加到 `remote/relay_deploy.go`（import 增加 `net/url`、`slices`）：

```go
// relayDeployInput 是用户发起的一次部署。
type relayDeployInput struct {
	AccountID string // 为空时，Token 只能访问一个账号才行
	Domain    string // 已整理好的主机名；为空表示用 workers.dev 地址
	ResetKey  bool   // 用户已确认：账号里别的 Mac 的中继要换新的访问密钥
	// 这台 Mac 现在的中继设置，用来认出账号里的中继是不是它在用的。
	CurrentURL string
	CurrentKey string
}

// relayDeployResult 是部署好的中继。Ready 表示在等待时间内访问到了这次部署的版本。
type relayDeployResult struct {
	AccountID string
	URL       string
	Key       string
	Ready     bool
}

// errChooseAccount 表示 Token 能访问多个账号，要用户选一个。
type errChooseAccount struct{ accounts []DeployAccount }

func (e *errChooseAccount) Error() string { return "请选择要部署到的 Cloudflare 账号" }

var (
	// errConfirmReset 表示账号里已有的中继不是这台 Mac 在用的；继续就要换访问密钥，要用户确认。
	errConfirmReset = errors.New("这个账号里已经有一个 Hivetty 中继，继续会换一个新的访问密钥")
	errNoWorkersDev = errors.New("这个 Cloudflare 账号还没开通 workers.dev 子域。请在 Cloudflare 控制台的 Workers 页面开通，或者填写自己的域名")
	// errBadToken：连账号列表都读不了，说明 Token 本身不对（复制不全、已删除或过期）。
	errBadToken = errors.New("Token 无效，请检查是否复制完整")
)

// deploy 把中继部署到账号里，并让它对外可访问。见设计文档 3.2。
func (d *relayDeployer) deploy(ctx context.Context, in relayDeployInput) (relayDeployResult, error) {
	d.report("verify")
	account, err := d.pickAccount(ctx, in.AccountID)
	if err != nil {
		return relayDeployResult{}, err
	}
	if in.Domain == "" {
		// 不填域名就要用 workers.dev 地址：先确认账号开通了子域，免得传完才发现用不了。
		if _, err := d.workersSubdomain(ctx, account); err != nil {
			return relayDeployResult{}, err
		}
	}
	ex, err := d.existing(ctx, account)
	if err != nil {
		return relayDeployResult{}, err
	}
	mine := false
	if ex.found {
		if mine, err = d.isCurrent(ctx, account, in.CurrentURL); err != nil {
			return relayDeployResult{}, err
		}
		if !mine && !in.ResetKey {
			return relayDeployResult{}, errConfirmReset
		}
	}
	key, newKey := in.CurrentKey, ""
	if !mine {
		if newKey, err = randomToken(32); err != nil {
			return relayDeployResult{}, err
		}
		key = newKey
	}
	d.report("assets")
	jwt, err := d.uploadAssets(ctx, account)
	if err != nil {
		return relayDeployResult{}, err
	}
	d.report("script")
	if err := d.uploadScript(ctx, account, jwt, ex.migrationTag, newKey); err != nil {
		return relayDeployResult{}, err
	}
	d.report("route")
	addr, err := d.publish(ctx, account, in.Domain)
	if err != nil {
		return relayDeployResult{}, err
	}
	d.report("wait")
	return relayDeployResult{AccountID: account, URL: addr, Key: key, Ready: d.waitReady(ctx, addr)}, nil
}

func (d *relayDeployer) pickAccount(ctx context.Context, want string) (string, error) {
	var accounts []DeployAccount
	if err := d.cf.call(ctx, http.MethodGet, "/accounts?per_page=50", cfRequest{}, &accounts); err != nil {
		var ce *cfError
		if errors.As(err, &ce) && ce.Status >= 400 && ce.Status < 500 && ce.Status != http.StatusTooManyRequests {
			return "", errBadToken
		}
		return "", err
	}
	switch {
	case want != "":
		if slices.ContainsFunc(accounts, func(a DeployAccount) bool { return a.ID == want }) {
			return want, nil
		}
		return "", errors.New("这个 Token 访问不到选中的 Cloudflare 账号")
	case len(accounts) == 0:
		return "", errors.New("这个 Token 访问不到任何 Cloudflare 账号，请用「创建 Token」链接重新创建")
	case len(accounts) == 1:
		return accounts[0].ID, nil
	}
	return "", &errChooseAccount{accounts: accounts}
}

func (d *relayDeployer) workersSubdomain(ctx context.Context, account string) (string, error) {
	var res struct {
		Subdomain string `json:"subdomain"`
	}
	err := d.cf.call(ctx, http.MethodGet, "/accounts/"+account+"/workers/subdomain", cfRequest{}, &res)
	if isCFNotFound(err) || (err == nil && res.Subdomain == "") {
		return "", errNoWorkersDev
	}
	return res.Subdomain, err
}

func (d *relayDeployer) boundDomains(ctx context.Context, account string) ([]string, error) {
	var records []struct {
		Hostname string `json:"hostname"`
	}
	q := url.Values{"service": {d.script}, "environment": {"production"}, "per_page": {"50"}}
	if err := d.cf.call(ctx, http.MethodGet, "/accounts/"+account+"/workers/domains/records?"+q.Encode(), cfRequest{}, &records); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(records))
	for _, r := range records {
		out = append(out, strings.ToLower(r.Hostname))
	}
	return out, nil
}

// isCurrent 判断账号里的中继是不是这台 Mac 现在用的：已配置的中继地址是这个 Worker 的 workers.dev 地址或自定义域名。
func (d *relayDeployer) isCurrent(ctx context.Context, account, currentURL string) (bool, error) {
	u, err := url.Parse(currentURL)
	if currentURL == "" || err != nil {
		return false, nil
	}
	host := strings.ToLower(u.Hostname())
	sub, err := d.workersSubdomain(ctx, account)
	if err != nil && !errors.Is(err, errNoWorkersDev) {
		return false, err
	}
	if sub != "" && host == d.script+"."+sub+".workers.dev" {
		return true, nil
	}
	bound, err := d.boundDomains(ctx, account)
	if err != nil {
		return false, err
	}
	return slices.Contains(bound, host), nil
}

// publish 让中继对外可访问，返回它的地址。域名已有 DNS 记录或绑在别的 Worker 上时由 Cloudflare 拒绝，不覆盖。
func (d *relayDeployer) publish(ctx context.Context, account, domain string) (string, error) {
	if domain != "" {
		bound, err := d.boundDomains(ctx, account)
		if err != nil {
			return "", err
		}
		if !slices.Contains(bound, domain) {
			body := map[string]any{
				"override_scope": true, "override_existing_origin": false, "override_existing_dns_record": false,
				"origins": []map[string]string{{"hostname": domain}},
			}
			if err := d.cf.call(ctx, http.MethodPut, d.scriptPath(account)+"/domains/records", cfJSON(body), nil); err != nil {
				return "", err
			}
		}
		return "https://" + domain, nil
	}
	sub, err := d.workersSubdomain(ctx, account)
	if err != nil {
		return "", err
	}
	req := cfJSON(map[string]bool{"enabled": true, "previews_enabled": false})
	req.header = http.Header{"Cloudflare-Workers-Script-Api-Date": {"2025-08-01"}}
	if err := d.cf.call(ctx, http.MethodPost, d.scriptPath(account)+"/subdomain", req, nil); err != nil {
		return "", err
	}
	return "https://" + d.script + "." + sub + ".workers.dev", nil
}

// waitReady 等部署好的中继回答出这次部署的版本。新绑的域名要签证书，可能要等一会儿。
func (d *relayDeployer) waitReady(ctx context.Context, base string) bool {
	deadline := time.Now().Add(d.waitFor)
	for {
		if v, err := fetchRelayVersion(ctx, d.http, base); err == nil && v == d.bundle.version {
			return true
		}
		if time.Now().Add(d.waitEvery).After(deadline) || sleepCtx(ctx, d.waitEvery) != nil {
			return false
		}
	}
}

// deployErrorText 把部署失败的原因写成给用户看的话；Cloudflare 的说明原样附上。
func deployErrorText(err error) string {
	var ce *cfError
	if errors.As(err, &ce) {
		switch {
		case ce.Status == http.StatusUnauthorized || ce.Code == 1000 || ce.Code == 6003 || ce.Code == 6111 || ce.Code == 9109:
			return errBadToken.Error()
		case ce.Status == http.StatusForbidden || ce.Code == 10000:
			return fmt.Sprintf("Token 缺少权限（%s）。请用「创建 Token」链接重新创建", ce.Message)
		}
	}
	return err.Error()
}

// normalizeRelayDomain 把用户填的域名整理成主机名：去掉空白、协议和末尾的斜杠，转小写。空字符串表示不绑域名。
func normalizeRelayDomain(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://"), "/")
	if s == "" {
		return "", nil
	}
	if len(s) > 253 || !strings.Contains(s, ".") || !hostnamePattern.MatchString(s) || strings.HasSuffix(s, ".workers.dev") {
		return "", fmt.Errorf("域名 %q 不合法，请填写形如 relay.example.com 的域名", strings.TrimSpace(raw))
	}
	return s, nil
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test ./remote -run 'TestRelayDeploy|TestNormalizeRelayDomain|TestRelayUpdate|TestRelayFirstUpload'`
Expected: PASS。

---

### Task 5: Token 存储（钥匙串）

**Files:**
- Create: `remote/secrets.go`、`remote/secrets_darwin.go`、`remote/secrets_other.go`
- Create: `remote/secrets_test.go`（`memorySecrets`，所有平台）、`remote/secrets_darwin_test.go`

**Interfaces:**
- Produces: `type secretStore interface{ Get(account string) (string, error); Set(account, secret string) error; Delete(account string) error }`；`errNoSecret`、`errDeployUnsupported`；`cfTokenPattern`、`cfAccountPattern`；`relayDeploySupported`（const bool）；`defaultSecretStore() secretStore`；darwin：`keychainSecrets{service string; run func(string) (string, error)}`、`runSecurity(script string) (string, error)`、`keychainService`。测试侧：`newMemorySecrets() *memorySecrets`（字段 `m map[string]string`）。

- [ ] **Step 1: 写失败的测试**

`remote/secrets_test.go`：

```go
package remote

import "sync"

// memorySecrets 是测试用的 secretStore。
type memorySecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func newMemorySecrets() *memorySecrets { return &memorySecrets{m: map[string]string{}} }

func (s *memorySecrets) Get(account string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[account]
	if !ok {
		return "", errNoSecret
	}
	return v, nil
}

func (s *memorySecrets) Set(account, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[account] = secret
	return nil
}

func (s *memorySecrets) Delete(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, account)
	return nil
}

func (s *memorySecrets) get(account string) string {
	v, _ := s.Get(account)
	return v
}
```

`remote/secrets_darwin_test.go`：

```go
//go:build darwin

package remote

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"
)

func TestKeychainSecretsSendsCommandsOnStdin(t *testing.T) {
	var scripts []string
	out := "tok_0123456789abcdefghij\n"
	k := keychainSecrets{service: keychainService, run: func(s string) (string, error) { scripts = append(scripts, s); return out, nil }}
	if err := k.Set(testAccount, "tok_0123456789abcdefghij"); err != nil {
		t.Fatal(err)
	}
	if v, err := k.Get(testAccount); err != nil || v != "tok_0123456789abcdefghij" {
		t.Fatalf("Get: %q %v", v, err)
	}
	if err := k.Delete(testAccount); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`add-generic-password -U -s "Hivetty Relay Deploy" -a "` + testAccount + `" -w "tok_0123456789abcdefghij"` + "\n",
		`find-generic-password -s "Hivetty Relay Deploy" -a "` + testAccount + `" -w` + "\n",
		`delete-generic-password -s "Hivetty Relay Deploy" -a "` + testAccount + `"` + "\n",
	}
	for i := range want {
		if scripts[i] != want[i] {
			t.Fatalf("第 %d 条命令: %q，应为 %q", i, scripts[i], want[i])
		}
	}
	// 格式不对的 Token 或账号不拼进命令。
	if k.Set(testAccount, `bad" -w "x`) == nil || k.Set("nothex", "tok_0123456789abcdefghij") == nil || len(scripts) != 3 {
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
	_, _ = rand.Read(b)
	k := keychainSecrets{service: "Hivetty Test " + hex.EncodeToString(b), run: runSecurity}
	t.Cleanup(func() { _ = k.Delete(testAccount) })
	if _, err := k.Get(testAccount); !errors.Is(err, errNoSecret) {
		t.Fatalf("一开始应没有: %v", err)
	}
	for _, tok := range []string{"tok_first_0123456789ab", "tok_second_0123456789a"} {
		if err := k.Set(testAccount, tok); err != nil {
			t.Fatal(err)
		}
		if v, err := k.Get(testAccount); err != nil || v != tok {
			t.Fatalf("应读回 %q: %q %v", tok, v, err)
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
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test ./remote -run TestKeychainSecrets`
Expected: 编译失败。

- [ ] **Step 3: 实现**

`remote/secrets.go`：

```go
package remote

import (
	"errors"
	"regexp"
)

// secretStore 保存一键部署用的 Cloudflare API Token，按 Cloudflare 账号 ID 存取。
type secretStore interface {
	Get(account string) (string, error)
	Set(account, secret string) error
	Delete(account string) error
}

var (
	// errNoSecret 表示存储里没有这个账号的 Token。
	errNoSecret          = errors.New("找不到部署用的 Token，请重新一键部署")
	errDeployUnsupported = errors.New("这个系统上不支持一键部署中继")

	// cfTokenPattern 是 Cloudflare API Token 的样子。存进钥匙串时要拼进命令，只放行这些字符。
	cfTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{20,200}$`)
	// cfAccountPattern 是 Cloudflare 账号 ID 的样子：32 位十六进制。
	cfAccountPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)
```

`remote/secrets_darwin.go`：

```go
//go:build darwin

package remote

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// relayDeploySupported：macOS 上有钥匙串，可以一键部署并自动更新中继。
const relayDeploySupported = true

// keychainService 是钥匙串里通用密码条目的服务名，账户名是 Cloudflare 账号 ID。
const keychainService = "Hivetty Relay Deploy"

func defaultSecretStore() secretStore {
	return keychainSecrets{service: keychainService, run: runSecurity}
}

// keychainSecrets 用系统的 security 工具读写钥匙串。
type keychainSecrets struct {
	service string
	run     func(script string) (string, error)
}

// runSecurity 把命令从标准输入交给 security -i，Token 不会出现在任何进程的命令行参数里。
func runSecurity(script string) (string, error) {
	cmd := exec.Command("/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(script)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if strings.Contains(msg, "-25300") { // errSecItemNotFound
			return "", errNoSecret
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("钥匙串操作失败：%s", msg)
	}
	return out.String(), nil
}

func (k keychainSecrets) Get(account string) (string, error) {
	if !cfAccountPattern.MatchString(account) {
		return "", errNoSecret
	}
	out, err := k.run(fmt.Sprintf("find-generic-password -s %q -a %q -w\n", k.service, account))
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(out)
	if !cfTokenPattern.MatchString(tok) {
		return "", errNoSecret
	}
	return tok, nil
}

func (k keychainSecrets) Set(account, secret string) error {
	if !cfAccountPattern.MatchString(account) || !cfTokenPattern.MatchString(secret) {
		return errors.New("Token 或账号 ID 格式不对，没有存进钥匙串")
	}
	_, err := k.run(fmt.Sprintf("add-generic-password -U -s %q -a %q -w %q\n", k.service, account, secret))
	return err
}

func (k keychainSecrets) Delete(account string) error {
	if !cfAccountPattern.MatchString(account) {
		return nil
	}
	_, err := k.run(fmt.Sprintf("delete-generic-password -s %q -a %q\n", k.service, account))
	if errors.Is(err, errNoSecret) {
		return nil
	}
	return err
}
```

`remote/secrets_other.go`：

```go
//go:build !darwin

package remote

// 只有 macOS 上有钥匙串，其它系统不提供一键部署中继。
const relayDeploySupported = false

func defaultSecretStore() secretStore { return noSecrets{} }

type noSecrets struct{}

func (noSecrets) Get(string) (string, error) { return "", errNoSecret }
func (noSecrets) Set(string, string) error   { return errDeployUnsupported }
func (noSecrets) Delete(string) error        { return nil }
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test ./remote -run TestKeychainSecrets && GOOS=linux go vet ./remote`
Expected: PASS（真实钥匙串的用例跳过）；linux 下也能编译。

- [ ] **Step 5: 真实钥匙串验证**

Run: `HIVETTY_TEST_KEYCHAIN=1 go test -count=1 -run TestKeychainSecretsRealKeychain ./remote/`
Expected: PASS（只写入一个随机名字的测试条目并删除）。

---

### Task 6: 托管记录、部署任务与本机接口

**Files:**
- Modify: `remote/config.go`（`Config`、`clone`）
- Modify: `remote/gateway.go`（`Gateway` 字段、`newGateway`、`Start`）
- Modify: `remote/local_api.go`（`Status`、`Status()`、`Configure`、`RegisterLocalRoutes`）
- Create: `remote/relay_deploy_job.go`
- Create: `remote/relay_deploy_job_test.go`

**Interfaces:**
- Consumes: Task 4 `relayDeployer.deploy`、`relayDeployInput`、`errChooseAccount`、`errConfirmReset`、`deployErrorText`、`normalizeRelayDomain`；Task 5 `secretStore`、`defaultSecretStore`、`relayDeploySupported`、`cfTokenPattern`、`cfAccountPattern`；`normalizeRelayURL`。
- Produces: `type RelayManaged struct{ AccountID, Version, UpdateError string }`（`Config.RelayManaged *RelayManaged`）；`type DeployStatus struct{ State, Step, Error string; Accounts []DeployAccount; Pending bool }`；`type ManagedStatus struct{ Version string; Updating bool; UpdateError string }`；`type DeployRequest struct{ Token, Domain, AccountID string; ResetKey bool }`；`Status` 新字段 `RelayDeploySupported`、`RelayManaged`、`RelayDeploy`；`(*Gateway).StartDeploy(DeployRequest) error`、`newDeployer(token string) *relayDeployer`；`errDeployBusy`；Gateway 字段 `ctx`、`secrets`、`cfBase`、`tuneDeploy`、`deploy`、`deployBusy`、`updating`、`updateChecked`；本机接口 `POST /api/v1/remote/relay/deploy`。

- [ ] **Step 1: 写失败的测试** `remote/relay_deploy_job_test.go`

```go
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
	g.secrets, g.cfBase, g.tuneDeploy = sec, f.srv.URL, f.tune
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
		t.Fatalf("应保存中继设置并打开远程访问: %+v", cfg)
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
		t.Fatalf("应换成新密钥: %q", key)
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
			t.Fatalf("%+v 应被拒绝", req)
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
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/v1/remote/relay/deploy", "application/json", strings.NewReader(`{"token":"`+f.token+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var st Status
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || st.RelayDeploy == nil {
		t.Fatalf("应开始部署并返回状态: %d %+v", resp.StatusCode, st)
	}
	waitDeploy(t, g)
	resp, err = http.Post(srv.URL+"/api/v1/remote/relay/deploy", "application/json", strings.NewReader(`{"token":"short"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("参数不对应返回 400: %d", resp.StatusCode)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test ./remote -run 'TestDeployJob|TestChangingRelay|TestDeployLocalRoute'`
Expected: 编译失败。

- [ ] **Step 3: 实现**

`remote/config.go`：`Config` 里 `RelayKey` 之后加（gofmt 会重新对齐）：

```go
	// RelayManaged 不为 nil 表示中继是一键部署的，daemon 负责在升级后更新它。
	RelayManaged *RelayManaged `json:"relay_managed,omitempty"`
```

`Config` 之后加类型，`clone` 里深拷贝：

```go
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
	if c.RelayManaged != nil {
		m := *c.RelayManaged
		c.RelayManaged = &m
	}
	return c
}
```

`remote/gateway.go`：`Gateway` 结构体加字段（`relayRetry` 之后）：

```go
	ctx        context.Context      // Start 传入的；daemon 退出时取消，部署和自动更新随之停下
	secrets    secretStore          // 一键部署用的 Token
	cfBase     string               // 测试用：假 Cloudflare API 的地址，空表示真实 API
	tuneDeploy func(*relayDeployer) // 测试用：缩短等待、换掉访问中继的 HTTP 客户端
```

`mu` 保护的字段里（`relayErr` 之后）加：

```go
	deploy        *DeployStatus // 最近一次一键部署
	deployBusy    bool
	updating      bool   // 正在检查或更新一键部署的中继
	updateChecked string // 本进程已经检查过自动更新的中继地址
```

`newGateway` 的字面量里加 `ctx: context.Background(), secrets: defaultSecretStore(),`；`Start` 里在 `newGateway` 之后加 `g.ctx = ctx`。

`remote/local_api.go`：`Status` 结构体在 `RelayError` 之后加：

```go
	// 一键部署中继：这个系统支不支持、托管中继的自动更新状态、最近一次部署的进度。
	RelayDeploySupported bool           `json:"relay_deploy_supported,omitempty"`
	RelayManaged         *ManagedStatus `json:"relay_managed,omitempty"`
	RelayDeploy          *DeployStatus  `json:"relay_deploy,omitempty"`
```

`Status()` 里 `st.RelayConnected, st.RelayError = g.RelayState()` 之后加：

```go
	st.RelayDeploySupported = relayDeploySupported
	st.RelayManaged, st.RelayDeploy = g.deployView(cfg)
```

`Configure` 的 `g.store.Update` 改为：

```go
	var dropped *RelayManaged
	if err := g.store.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port, c.Hostnames = enabled, bindAddr, port, cleaned
		if relayURL != c.RelayURL {
			// 换了中继或者不用中继了：原来那个不再由 Hivetty 管理。
			dropped, c.RelayManaged = c.RelayManaged, nil
		}
		c.RelayURL, c.RelayKey = relayURL, relayKey
		return nil
	}); err != nil {
		return err
	}
	if dropped != nil {
		_ = g.secrets.Delete(dropped.AccountID)
	}
	g.Apply()
	return nil
```

`RegisterLocalRoutes` 末尾加：

```go
	mux.HandleFunc("POST /api/v1/remote/relay/deploy", localOnly(func(w http.ResponseWriter, r *http.Request) {
		var body DeployRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "body 必须为 JSON"})
			return
		}
		if err := g.StartDeploy(body); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errDeployBusy) {
				status = http.StatusConflict
			}
			writeJSONStatus(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
```

`remote/relay_deploy_job.go`：

```go
package remote

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// 部署任务的状态，见 DeployStatus.State。
const (
	deployRunning       = "running"
	deployChooseAccount = "choose_account"
	deployConfirmReset  = "confirm_reset"
	deployFailed        = "failed"
	deployDone          = "done"
)

// DeployRequest 是一次一键部署的请求。
type DeployRequest struct {
	Token     string `json:"token"`
	Domain    string `json:"domain"`
	AccountID string `json:"account_id"`
	ResetKey  bool   `json:"reset_key"`
}

// DeployStatus 是最近一次一键部署的进度。Step 是正在做（或失败在）哪一步：verify、assets、script、route、wait。
type DeployStatus struct {
	State    string          `json:"state"`
	Step     string          `json:"step,omitempty"`
	Error    string          `json:"error,omitempty"`
	Accounts []DeployAccount `json:"accounts,omitempty"`
	// Pending 为真表示部署成功了，但在等待时间内还没访问到中继（新域名的证书可能还在签发）。
	Pending bool `json:"pending,omitempty"`
}

// ManagedStatus 是一键部署的中继的自动更新状态。
type ManagedStatus struct {
	Version     string `json:"version"`
	Updating    bool   `json:"updating,omitempty"`
	UpdateError string `json:"update_error,omitempty"`
}

var errDeployBusy = errors.New("中继正在部署或更新，请稍后再试")

// StartDeploy 校验参数后在后台开始一次一键部署，进度见 Status().RelayDeploy。
func (g *Gateway) StartDeploy(req DeployRequest) error {
	if !relayDeploySupported {
		return errDeployUnsupported
	}
	token := strings.TrimSpace(req.Token)
	if !cfTokenPattern.MatchString(token) {
		return errors.New("Token 格式不对，请检查是否复制完整")
	}
	if req.AccountID != "" && !cfAccountPattern.MatchString(req.AccountID) {
		return errors.New("Cloudflare 账号 ID 不合法")
	}
	domain, err := normalizeRelayDomain(req.Domain)
	if err != nil {
		return err
	}
	g.mu.Lock()
	if g.deployBusy || g.updating {
		g.mu.Unlock()
		return errDeployBusy
	}
	g.deployBusy = true
	g.deploy = &DeployStatus{State: deployRunning, Step: "verify"}
	g.mu.Unlock()
	cfg := g.store.Snapshot()
	go g.runDeploy(token, relayDeployInput{
		AccountID: req.AccountID, Domain: domain, ResetKey: req.ResetKey,
		CurrentURL: cfg.RelayURL, CurrentKey: cfg.RelayKey,
	})
	return nil
}

func (g *Gateway) runDeploy(token string, in relayDeployInput) {
	d := g.newDeployer(token)
	d.step = func(step string) {
		g.mu.Lock()
		g.deploy.Step = step
		g.mu.Unlock()
	}
	res, err := d.deploy(g.ctx, in)
	if err == nil {
		err = g.saveDeployed(res, token)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deployBusy = false
	st := g.deploy
	var choose *errChooseAccount
	switch {
	case errors.As(err, &choose):
		st.State, st.Accounts = deployChooseAccount, choose.accounts
	case errors.Is(err, errConfirmReset):
		st.State = deployConfirmReset
	case err != nil:
		st.State, st.Error = deployFailed, deployErrorText(err)
	default:
		st.State, st.Pending = deployDone, !res.Ready
	}
}

// saveDeployed 保存部署好的中继：地址、访问密钥、托管记录，打开远程访问，Token 存进钥匙串，然后按新设置连接。
func (g *Gateway) saveDeployed(res relayDeployResult, token string) error {
	relayURL, err := normalizeRelayURL(res.URL)
	if err != nil {
		return err
	}
	saveErr := g.secrets.Set(res.AccountID, token)
	var old *RelayManaged
	if err := g.store.Update(func(c *Config) error {
		old = c.RelayManaged
		c.Enabled = true
		c.RelayURL, c.RelayKey = relayURL, res.Key
		c.RelayManaged = &RelayManaged{AccountID: res.AccountID, Version: g.version}
		if saveErr != nil {
			c.RelayManaged.UpdateError = "Token 没能存进钥匙串，升级后要重新一键部署：" + saveErr.Error()
		}
		return nil
	}); err != nil {
		return err
	}
	if old != nil && old.AccountID != res.AccountID {
		_ = g.secrets.Delete(old.AccountID)
	}
	g.mu.Lock()
	g.updateChecked = relayURL // 刚部署的就是这个版本，连上后不用再检查
	g.mu.Unlock()
	g.Apply()
	return nil
}

func (g *Gateway) newDeployer(token string) *relayDeployer {
	d := &relayDeployer{
		cf:        newCFClient(cmp.Or(g.cfBase, cloudflareAPI), token),
		bundle:    defaultRelayBundle(g.version),
		script:    relayScriptName,
		http:      &http.Client{Timeout: 10 * time.Second},
		waitEvery: 2 * time.Second,
		waitFor:   90 * time.Second,
	}
	if g.tuneDeploy != nil {
		g.tuneDeploy(d)
	}
	return d
}

// deployView 给状态接口用：托管中继的自动更新状态，以及最近一次部署的进度（拷贝）。
func (g *Gateway) deployView(cfg Config) (*ManagedStatus, *DeployStatus) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var m *ManagedStatus
	if cfg.RelayManaged != nil {
		m = &ManagedStatus{Version: cfg.RelayManaged.Version, UpdateError: cfg.RelayManaged.UpdateError, Updating: g.updating}
	}
	var d *DeployStatus
	if g.deploy != nil {
		c := *g.deploy
		c.Accounts = slices.Clone(c.Accounts)
		d = &c
	}
	return m, d
}
```

（`tune` 会把 `d.cf.base` 改成假服务器；`cmp.Or(g.cfBase, ...)` 在测试里已经是假地址，两者一致。）

- [ ] **Step 4: 运行，确认通过**

Run: `go test -race ./remote -run 'TestDeployJob|TestChangingRelay|TestDeployLocalRoute|TestRelay|TestGateway'`
Expected: PASS，无数据竞争。

---

### Task 7: 自动更新与「重试」

**Files:**
- Create: `remote/relay_update.go`
- Create: `remote/relay_update_test.go`
- Modify: `remote/relay.go`（`relaySession` 里 `g.setRelayState(true, "")` 之后）
- Modify: `remote/local_api.go`（`RegisterLocalRoutes`）
- Modify: `remote/relay_test.go`（`fakeRelay` 加版本接口）

**Interfaces:**
- Consumes: Task 6 的 Gateway 字段与 `newDeployer`、`errDeployBusy`；Task 3 `update`；Task 1 `fetchRelayVersion`；Task 5 `errNoSecret`。
- Produces: `releaseVersion`、`versionOlder(deployed, current string) bool`；`(*Gateway).beginRelayUpdate(relayURL string, force bool) bool`、`runRelayUpdate(relayURL string)`、`RetryRelayUpdate() error`；`updateErrorText(error) string`、`errUpdateUnavailable`；本机接口 `POST /api/v1/remote/relay/update`；测试侧 `fakeRelay.version`（`setVersion(v string)`）。

- [ ] **Step 1: 给 fakeRelay 加版本接口**（`remote/relay_test.go`）

`fakeRelay` 结构体加字段 `version string // 空表示没有版本接口（旧中继），返回 404`；`newFakeRelay` 的 mux 加：

```go
	mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		v := r.version
		r.mu.Unlock()
		if v == "" {
			http.NotFound(w, req)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": v})
	})
```

并加方法：

```go
func (r *fakeRelay) setVersion(v string) {
	r.mu.Lock()
	r.version = v
	r.mu.Unlock()
}
```

（`relay_test.go` 若还没 import `encoding/json`，补上。）

- [ ] **Step 2: 写失败的测试** `remote/relay_update_test.go`

```go
package remote

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestVersionOlder(t *testing.T) {
	for _, c := range []struct {
		deployed, current string
		older             bool
	}{
		{"0.4.4", "0.4.5", true}, {"0.4.5", "0.4.5", false}, {"0.4.6", "0.4.5", false},
		{"0.9.0", "0.10.0", true}, {"", "0.4.5", true}, {"dev", "0.4.5", true},
		{"0.4.4", "hivettyd", false}, {"", "dev", false},
	} {
		if got := versionOlder(c.deployed, c.current); got != c.older {
			t.Fatalf("versionOlder(%q, %q) = %v", c.deployed, c.current, got)
		}
	}
}

// startManagedRelay 起一个连着假中继、由一键部署托管的网关：中继上报 relayVersion，daemon 版本是 daemonVersion。
func startManagedRelay(t *testing.T, f *fakeCloudflare, relayVersion, daemonVersion string, withToken bool) (*Gateway, *fakeRelay, *memorySecrets) {
	t.Helper()
	relay := newFakeRelay(t, "k")
	relay.setVersion(relayVersion)
	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	if err := store.Update(func(c *Config) error {
		c.Enabled, c.RelayURL, c.RelayKey = true, relay.srv.URL, "k"
		c.RelayManaged = &RelayManaged{AccountID: testAccount, Version: relayVersion}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	g := newGateway(store, newFakeBackend(), daemonVersion)
	sec := newMemorySecrets()
	if withToken {
		_ = sec.Set(testAccount, f.token)
	}
	g.secrets, g.cfBase, g.tuneDeploy = sec, f.srv.URL, f.tune
	g.relayRetry = 30 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g.ctx = ctx
	go g.runRelay(ctx)
	return g, relay, sec
}

func TestRelayAutoUpdatesAfterUpgrade(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "k"}, workersDev: true})
	g, _, _ := startManagedRelay(t, f, "0.4.4", "0.4.5", true)
	waitUntil(t, "中继更新到 0.4.5", func() bool { return g.store.Snapshot().RelayManaged.Version == "0.4.5" })
	wk := f.worker(testAccount, relayScriptName)
	if wk.version != "0.4.5" || wk.secrets["ACCESS_KEY"] != "k" {
		t.Fatalf("应更新代码并保留密钥: %+v", wk)
	}
	if m := g.Status().RelayManaged; m.UpdateError != "" || m.Updating {
		t.Fatalf("更新后状态不对: %+v", m)
	}
}

func TestRelayAutoUpdateSkipsWhenNotOlder(t *testing.T) {
	put := "PUT /accounts/" + testAccount + "/workers/scripts/" + relayScriptName
	for _, c := range []struct{ relay, daemon string }{{"0.4.5", "0.4.5"}, {"0.4.6", "0.4.5"}, {"0.4.4", "hivettyd"}} {
		f := newFakeCloudflare(t)
		g, relay, _ := startManagedRelay(t, f, c.relay, c.daemon, true)
		waitUntil(t, "连上中继", func() bool { on, _ := g.RelayState(); return on })
		waitUntil(t, "检查结束", func() bool { m := g.Status().RelayManaged; return m != nil && !m.Updating })
		time.Sleep(100 * time.Millisecond)
		if f.count(put) != 0 {
			t.Fatalf("中继 %s、daemon %s 时不应更新", c.relay, c.daemon)
		}
		_ = relay
	}
}

func TestRelayAutoUpdateFailureAndRetry(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "k"}, workersDev: true})
	g, _, sec := startManagedRelay(t, f, "", "0.4.5", false)
	waitUntil(t, "记下失败", func() bool { m := g.Status().RelayManaged; return m.UpdateError == errNoSecret.Error() && !m.Updating })

	_ = sec.Set(testAccount, f.token)
	if err := g.RetryRelayUpdate(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "重试成功", func() bool { m := g.Status().RelayManaged; return m.Version == "0.4.5" && m.UpdateError == "" && !m.Updating })
}

func TestRetryRelayUpdateNeedsManagedRelay(t *testing.T) {
	g := newGateway(OpenStore(filepath.Join(t.TempDir(), "remote.json")), newFakeBackend(), "0.4.5")
	if err := g.RetryRelayUpdate(); err != errUpdateUnavailable {
		t.Fatalf("没有托管的中继时应拒绝: %v", err)
	}
}

func TestUpdateErrorText(t *testing.T) {
	for _, status := range []int{401, 403} {
		if got := updateErrorText(&cfError{Status: status, Code: 10000, Message: "Authentication error"}); got != errUpdateToken.Error() {
			t.Fatalf("HTTP %d: %q", status, got)
		}
	}
	if got := updateErrorText(&cfError{Status: 500, Code: 10013, Message: "boom"}); got != (&cfError{Status: 500, Code: 10013, Message: "boom"}).Error() {
		t.Fatalf("其它错误应原样给出: %q", got)
	}
}
```

- [ ] **Step 3: 运行，确认失败**

Run: `go test ./remote -run 'TestVersionOlder|TestRelayAutoUpdate|TestRetryRelayUpdate|TestUpdateErrorText'`
Expected: 编译失败。

- [ ] **Step 4: 实现** `remote/relay_update.go`

```go
package remote

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

// 一键部署的中继在 Hivetty 升级后自动更新：daemon 每次连上中继时看一眼它的版本，
// 比自己旧就用钥匙串里的 Token 重新部署（保留访问密钥，不动地址和域名）。只升不降。

var (
	releaseVersion       = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)
	errUpdateUnavailable = errors.New("现在不能更新中继，请稍后再试")
	errUpdateToken       = errors.New("部署用的 Token 已失效或权限不够，请重新一键部署")
)

// updateErrorText 是自动更新失败的原因。Token 被拒多半是 Token 删了或过期了，让用户重新一键部署。
func updateErrorText(err error) string {
	var ce *cfError
	if errors.As(err, &ce) && (ce.Status == http.StatusUnauthorized || ce.Status == http.StatusForbidden) {
		return errUpdateToken.Error()
	}
	return deployErrorText(err)
}

// versionOlder 判断中继上的版本 deployed 是否比 current 旧。current 不是正式版本号时一律不算旧（不更新）；
// deployed 为空（手动部署或更早的中继）或不是正式版本号时算最旧。
func versionOlder(deployed, current string) bool {
	c := releaseVersion.FindStringSubmatch(current)
	if c == nil {
		return false
	}
	d := releaseVersion.FindStringSubmatch(deployed)
	if d == nil {
		return true
	}
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(d[i])
		b, _ := strconv.Atoi(c[i])
		if a != b {
			return a < b
		}
	}
	return false
}

// beginRelayUpdate 判断现在要不要检查这个中继，要的话占住「正在更新」。force 为真时，本进程检查过的地址也再查一次。
func (g *Gateway) beginRelayUpdate(relayURL string, force bool) bool {
	cfg := g.store.Snapshot()
	if cfg.RelayManaged == nil || cfg.RelayURL != relayURL || !releaseVersion.MatchString(g.version) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.updating || g.deployBusy || (!force && g.updateChecked == relayURL) {
		return false
	}
	g.updating, g.updateChecked = true, relayURL
	return true
}

// runRelayUpdate 检查中继的版本，比自己旧就重新部署。调用前要先 beginRelayUpdate 成功。
func (g *Gateway) runRelayUpdate(relayURL string) {
	defer func() {
		g.mu.Lock()
		g.updating = false
		g.mu.Unlock()
	}()
	m := g.store.Snapshot().RelayManaged
	if m == nil {
		return
	}
	deployed, err := fetchRelayVersion(g.ctx, &http.Client{Timeout: 10 * time.Second}, relayURL)
	if err != nil {
		g.noteRelayUpdate(relayURL, "", "读不到中继的版本："+err.Error())
		return
	}
	if !versionOlder(deployed, g.version) {
		// 已经不旧了（可能是另一台 Mac 更新的）：清掉以前的失败记录。
		g.noteRelayUpdate(relayURL, "", "")
		return
	}
	token, err := g.secrets.Get(m.AccountID)
	if err != nil {
		g.noteRelayUpdate(relayURL, "", err.Error())
		return
	}
	if err := g.newDeployer(token).update(g.ctx, m.AccountID); err != nil {
		g.noteRelayUpdate(relayURL, "", updateErrorText(err))
		return
	}
	g.noteRelayUpdate(relayURL, g.version, "")
}

// noteRelayUpdate 记下一次自动更新的结果；version 非空表示更新到了这个版本。中继地址已经换了就不记。
func (g *Gateway) noteRelayUpdate(relayURL, version, errText string) {
	_ = g.store.Update(func(c *Config) error {
		if c.RelayManaged == nil || c.RelayURL != relayURL {
			return nil
		}
		if version != "" {
			c.RelayManaged.Version = version
		}
		c.RelayManaged.UpdateError = errText
		return nil
	})
}

// RetryRelayUpdate 立即检查并更新一键部署的中继（设置里的「重试」）。
func (g *Gateway) RetryRelayUpdate() error {
	relayURL := g.store.Snapshot().RelayURL
	if !g.beginRelayUpdate(relayURL, true) {
		return errUpdateUnavailable
	}
	go g.runRelayUpdate(relayURL)
	return nil
}
```

`remote/relay.go` 的 `relaySession`，`g.setRelayState(true, "")` 之后加：

```go
	if g.beginRelayUpdate(target.url, false) {
		go g.runRelayUpdate(target.url)
	}
```

`remote/local_api.go` 的 `RegisterLocalRoutes` 末尾加：

```go
	mux.HandleFunc("POST /api/v1/remote/relay/update", localOnly(func(w http.ResponseWriter, r *http.Request) {
		if err := g.RetryRelayUpdate(); err != nil {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
```

- [ ] **Step 5: 运行，确认通过**

Run: `go test -race -count=1 ./remote`
Expected: PASS（整个 remote 包，包括原有中继测试），无数据竞争。

---

### Task 8: GUI 客户端

**Files:**
- Modify: `client/remote.go`
- Modify: `client/remote_test.go`

**Interfaces:**
- Consumes: Task 6、7 的本机接口与 JSON 字段。
- Produces: `client.RemoteRelayManaged{Version string; Updating bool; UpdateError string}`、`client.RemoteRelayDeploy{State, Step, Error string; Accounts []RemoteRelayAccount; Pending bool}`、`client.RemoteRelayAccount{ID, Name string}`、`client.RemoteRelayDeployRequest{Token, Domain, AccountID string; ResetKey bool}`；`RemoteStatus` 新字段 `RelayDeploySupported`、`RelayManaged`、`RelayDeploy`；`(*Client).DeployRelay(RemoteRelayDeployRequest) (RemoteStatus, error)`、`(*Client).RetryRelayUpdate() (RemoteStatus, error)`。

- [ ] **Step 1: 写失败的测试**，追加到 `client/remote_test.go`：

```go
func TestRemoteRelayDeployMethods(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"relay_deploy_supported":true,"relay_managed":{"version":"0.4.5","updating":true,"update_error":"x"},` +
			`"relay_deploy":{"state":"choose_account","step":"verify","accounts":[{"id":"a1","name":"Mine"}],"pending":true}}`))
	}))
	defer srv.Close()
	c := New(srv.URL)
	st, err := c.DeployRelay(RemoteRelayDeployRequest{Token: "tok", Domain: "relay.example.com"})
	if err != nil || !st.RelayDeploySupported || st.RelayManaged == nil || st.RelayManaged.Version != "0.4.5" || !st.RelayManaged.Updating ||
		st.RelayDeploy == nil || st.RelayDeploy.State != "choose_account" || st.RelayDeploy.Accounts[0].Name != "Mine" || !st.RelayDeploy.Pending {
		t.Fatalf("DeployRelay: %+v %v", st, err)
	}
	if _, err := c.RetryRelayUpdate(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /api/v1/remote/relay/deploy {"token":"tok","domain":"relay.example.com"}`,
		"POST /api/v1/remote/relay/update ",
	}
	if len(seen) != 2 || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("请求不对: %q", seen)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test ./client -run TestRemoteRelayDeployMethods`
Expected: 编译失败。

- [ ] **Step 3: 实现**（`client/remote.go`）

`RemoteStatus` 末尾加：

```go
	// 一键部署中继：RelayManaged 为 nil 表示中继不是一键部署的；RelayDeploy 是最近一次部署的进度。
	RelayDeploySupported bool                `json:"relay_deploy_supported"`
	RelayManaged         *RemoteRelayManaged `json:"relay_managed"`
	RelayDeploy          *RemoteRelayDeploy  `json:"relay_deploy"`
```

新增类型与方法：

```go
// RemoteRelayManaged 是一键部署的中继的自动更新状态。
type RemoteRelayManaged struct {
	Version     string `json:"version"`
	Updating    bool   `json:"updating"`
	UpdateError string `json:"update_error"`
}

// RemoteRelayAccount 是一个可以部署到的 Cloudflare 账号。
type RemoteRelayAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// RemoteRelayDeploy 是最近一次一键部署的进度。State 取 running / choose_account / confirm_reset / failed / done；
// Step 取 verify / assets / script / route / wait；Pending 表示部署成功但还没访问到中继。
type RemoteRelayDeploy struct {
	State    string               `json:"state"`
	Step     string               `json:"step"`
	Error    string               `json:"error"`
	Accounts []RemoteRelayAccount `json:"accounts"`
	Pending  bool                 `json:"pending"`
}

// RemoteRelayDeployRequest 是一次一键部署。AccountID 在 Token 能访问多个账号时填；ResetKey 表示用户已确认换访问密钥。
type RemoteRelayDeployRequest struct {
	Token     string `json:"token"`
	Domain    string `json:"domain,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	ResetKey  bool   `json:"reset_key,omitempty"`
}

// DeployRelay 开始一次一键部署，返回最新状态；进度从 RemoteStatus 轮询。
func (c *Client) DeployRelay(req RemoteRelayDeployRequest) (RemoteStatus, error) {
	var st RemoteStatus
	err := c.postJSON("/api/v1/remote/relay/deploy", req, &st)
	return st, err
}

// RetryRelayUpdate 让 daemon 立即检查并更新一键部署的中继。
func (c *Client) RetryRelayUpdate() (RemoteStatus, error) {
	var st RemoteStatus
	err := c.postJSON("/api/v1/remote/relay/update", nil, &st)
	return st, err
}
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test ./client`
Expected: PASS。

---

### Task 9: 设置界面

**Files:**
- Modify: `main.go`（`app` 结构体，远程访问设置状态那一段）
- Modify: `remote_settings.go`（`remoteAPI` 接口、`remoteSettingsTab` 的轮询、`remoteRelayFields`、新函数）
- Modify: `i18n_en.go`
- Modify: `remote_settings_test.go`

**Interfaces:**
- Consumes: Task 8 的 client 类型与方法；`a.openExternalURL(string) error`（`terminal_workspace.go`）；测试里的 `a.openExternal` 字段。
- Produces: `relayTokenURL`；`(*app).remoteRelayDeploy`、`startRelayDeploy(resetKey bool)`、`retryRelayUpdate()`、`pollRemoteWhilePending`；`remoteDeployStepText(step string) string`。

- [ ] **Step 1: 写失败的测试**，`remote_settings_test.go`：

`fakeRemoteAPI` 加字段 `deploys []client.RemoteRelayDeployRequest`、`deployResult *client.RemoteRelayDeploy`、`retries int`，加方法：

```go
func (f *fakeRemoteAPI) DeployRelay(req client.RemoteRelayDeployRequest) (client.RemoteStatus, error) {
	f.deploys = append(f.deploys, req)
	f.status.RelayDeploy = &client.RemoteRelayDeploy{State: "running", Step: "verify"}
	if f.deployResult != nil {
		f.status.RelayDeploy = f.deployResult
	}
	return f.status, nil
}

func (f *fakeRemoteAPI) RetryRelayUpdate() (client.RemoteStatus, error) {
	f.retries++
	if f.status.RelayManaged != nil {
		f.status.RelayManaged.Updating, f.status.RelayManaged.UpdateError = true, ""
	}
	return f.status, nil
}
```

新测试：

```go
func TestRemoteSettingsRelayDeploy(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{Port: 18090, RelayDeploySupported: true}}
	a, tt := newRemoteSettingsTester(t, api)
	var opened string
	a.openExternal = func(u string) error { opened = u; return nil }

	mustClick(t, tt, "一键部署中继…")
	mustClick(t, tt, "创建 Token")
	if opened != relayTokenURL || !strings.Contains(opened, "workers_scripts") {
		t.Fatalf("应打开预填权限的创建页面: %q", opened)
	}
	a.remoteDeployToken, a.remoteDeployDomain = " tok_0123456789abcdefghij ", " relay.example.com "
	tt.Frame()
	mustClick(t, tt, "部署")
	if len(api.deploys) != 1 || api.deploys[0].Token != "tok_0123456789abcdefghij" || api.deploys[0].Domain != "relay.example.com" || api.deploys[0].ResetKey {
		t.Fatalf("部署请求不对: %+v", api.deploys)
	}
	api.status.RelayDeploy = &client.RemoteRelayDeploy{State: "running", Step: "assets"}
	tt.Advance(remotePollEvery + time.Second)
	tt.Frame()
	if !tt.HasText("正在上传手机页面…") {
		t.Fatalf("部署中应轮询并显示进度（远程访问没开也要轮询）: %v", tt.Texts())
	}

	api.status.RelayDeploy = &client.RemoteRelayDeploy{State: "done", Step: "wait"}
	api.status.RelayURL, api.status.Enabled = "https://relay.example.com", true
	api.status.RelayManaged = &client.RemoteRelayManaged{Version: "0.4.5"}
	tt.Advance(remotePollEvery + time.Second)
	tt.Frame()
	tt.Frame()
	if a.remoteDeployOpen || a.remoteDeployToken != "" || !tt.HasText("由 Hivetty 管理，升级后自动更新（当前 0.4.5）") || !tt.HasText("一键部署中继…") {
		t.Fatalf("部署成功后应收起表单、清掉 Token、显示托管状态: %v", tt.Texts())
	}
}

func TestRemoteSettingsRelayDeployChoicesAndErrors(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{Port: 18090, RelayDeploySupported: true}}
	api.deployResult = &client.RemoteRelayDeploy{State: "choose_account", Accounts: []client.RemoteRelayAccount{{ID: "a1", Name: "Work"}, {ID: "a2", Name: "Home"}}}
	a, tt := newRemoteSettingsTester(t, api)
	mustClick(t, tt, "一键部署中继…")
	a.remoteDeployToken = strings.Repeat("t", 24)
	tt.Frame()
	mustClick(t, tt, "部署")
	if !tt.HasText("Work") || !tt.HasText("Home") {
		t.Fatalf("应列出账号: %v", tt.Texts())
	}
	mustClick(t, tt, "Home")
	api.deployResult = &client.RemoteRelayDeploy{State: "confirm_reset"}
	mustClick(t, tt, "部署")
	if api.deploys[1].AccountID != "a2" {
		t.Fatalf("应带上选中的账号: %+v", api.deploys[1])
	}
	if !tt.HasText("这个账号里已经有一个 Hivetty 中继。继续会换一个新的访问密钥，其它用这个中继的 Mac 需要重新填写。") {
		t.Fatalf("应提示会换密钥: %v", tt.Texts())
	}
	api.deployResult = &client.RemoteRelayDeploy{State: "failed", Error: "Token 无效，请检查是否复制完整"}
	mustClick(t, tt, "继续部署")
	if !api.deploys[2].ResetKey || api.deploys[2].AccountID != "a2" {
		t.Fatalf("确认后应带 reset_key: %+v", api.deploys[2])
	}
	if !tt.HasText("部署失败：Token 无效，请检查是否复制完整") || a.remoteDeployToken == "" {
		t.Fatalf("失败时应显示原因并保留 Token: %v", tt.Texts())
	}
	mustClick(t, tt, "取消")
	if a.remoteDeployOpen || a.remoteDeployToken != "" {
		t.Fatal("取消应收起表单并清掉 Token")
	}
}

func TestRemoteSettingsRelayUpdateError(t *testing.T) {
	api := &fakeRemoteAPI{status: client.RemoteStatus{Port: 18090, RelayURL: "https://relay.example.com",
		RelayManaged: &client.RemoteRelayManaged{Version: "0.4.4", UpdateError: "找不到部署用的 Token，请重新一键部署"}}}
	_, tt := newRemoteSettingsTester(t, api)
	if !tt.HasText("中继自动更新失败：找不到部署用的 Token，请重新一键部署") {
		t.Fatalf("应显示自动更新失败: %v", tt.Texts())
	}
	if tt.HasText("一键部署中继…") {
		t.Fatal("不支持一键部署的系统上不应出现入口")
	}
	mustClick(t, tt, "重试")
	if api.retries != 1 || !tt.HasText("正在更新中继…") {
		t.Fatalf("重试后应显示正在更新: %d %v", api.retries, tt.Texts())
	}
}
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test . -run 'TestRemoteSettingsRelay'`
Expected: 编译失败（接口方法、字段、`relayTokenURL` 未定义）。

- [ ] **Step 3: 实现**

`main.go`，`remoteNextPoll time.Time` 之后加：

```go
	// 一键部署中继的表单：是否展开、填的 Token 和域名、Token 能访问多个账号时选中的账号。
	// remoteDeploySent 记下这次表单已经发出过部署，用来和 daemon 里上一次部署留下的结果区分开。
	remoteDeployOpen    bool
	remoteDeployToken   string
	remoteDeployDomain  string
	remoteDeployAccount string
	remoteDeploySent    bool
	remoteDeployPending bool // 部署成功但中继还没能访问，收起表单后提示一句
```

`remote_settings.go`：

1. `remoteAPI` 接口加：

```go
	DeployRelay(client.RemoteRelayDeployRequest) (client.RemoteStatus, error)
	RetryRelayUpdate() (client.RemoteStatus, error)
```

2. import 加 `net/url`。常量区加：

```go
// relayTokenURL 打开 Cloudflare 创建 API Token 的页面，名字和一键部署要用的权限都已预填。
var relayTokenURL = "https://dash.cloudflare.com/profile/api-tokens?" + url.Values{
	"permissionGroupKeys": {`[{"key":"workers_scripts","type":"edit"},{"key":"account_settings","type":"read"},` +
		`{"key":"zone","type":"read"},{"key":"workers_routes","type":"edit"},{"key":"dns","type":"edit"}]`},
	"accountId": {"*"},
	"zoneId":    {"all"},
	"name":      {"Hivetty Relay"},
}.Encode()
```

3. `remoteSettingsTab` 里，把 `a.remoteRelayFields(c, t)` 之后到 `switch {`（监听状态）之前的这段：

```go
	if !st.Enabled {
		return
	}
	// 监听和中继连接都是 daemon 在后台建立的，……
	if pending := ...; !pending {
		...
	}
```

替换为：

```go
	a.pollRemoteWhilePending(c, st)
	if !st.Enabled {
		return
	}
```

并新增：

```go
// pollRemoteWhilePending：监听、中继连接都是 daemon 在后台建立的，保存设置时拿到的状态往往还是「未就绪」；
// 一键部署和自动更新也在后台跑。还没有结果时每 2 秒再读一次，有结果后停止。部署不要求远程访问已开启。
func (a *app) pollRemoteWhilePending(c *ui.Context, st client.RemoteStatus) {
	pending := st.Enabled && ((st.BindAddr != "" && !st.Listening) || (st.RelayURL != "" && !st.RelayConnected))
	if d := st.RelayDeploy; d != nil && d.State == "running" {
		pending = true
	}
	if m := st.RelayManaged; m != nil && m.Updating {
		pending = true
	}
	if !pending {
		a.remoteNextPoll = time.Time{}
		return
	}
	if a.remoteBusy {
		return
	}
	now := c.Now()
	if a.remoteNextPoll.IsZero() {
		a.remoteNextPoll = now.Add(remotePollEvery)
	} else if !now.Before(a.remoteNextPoll) {
		a.remoteNextPoll = now.Add(remotePollEvery)
		a.loadRemoteStatus()
	}
	c.After(a.remoteNextPoll.Sub(now))
}
```

4. `remoteRelayFields` 里，中继地址下面那句说明改为按是否支持一键部署选文字：

```go
			hint := tr("中继部署在你自己的 Cloudflare 账号下（见仓库 relay/ 目录）。手机和这台 Mac 之间端到端加密，中继只转发密文。")
			if st.RelayDeploySupported {
				hint = tr("中继部署在你自己的 Cloudflare 账号下：可以用下面的「一键部署中继」，也可以按仓库 relay/ 目录的说明手动部署。手机和这台 Mac 之间端到端加密，中继只转发密文。")
			}
			ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted)
```

函数末尾（状态 `switch` 之后）加 `a.remoteRelayDeploy(c, t)`。

5. 新增：

```go
func remoteDeployStepText(step string) string {
	switch step {
	case "verify":
		return tr("正在验证 Token…")
	case "assets":
		return tr("正在上传手机页面…")
	case "script":
		return tr("正在上传中继…")
	case "route":
		return tr("正在开启中继地址…")
	case "wait":
		return tr("正在等待中继可以访问…")
	}
	return tr("正在部署…")
}

// closeRelayDeploy 收起一键部署的表单，Token 不留在界面上。
func (a *app) closeRelayDeploy() {
	a.remoteDeployOpen, a.remoteDeploySent = false, false
	a.remoteDeployToken, a.remoteDeployAccount = "", ""
}

// remoteRelayDeploy 是中继区域里自动更新的状态，以及「一键部署」的入口和表单。
func (a *app) remoteRelayDeploy(c *ui.Context, t *ui.Theme) {
	pal := a.dialogPalette()
	st := a.remoteStatus
	if m := st.RelayManaged; m != nil {
		switch {
		case m.Updating:
			ui.Text(c, tr("正在更新中继…")).FontSize(12).TextColor(t.TextMuted)
		case m.UpdateError != "":
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Textf(c, tr("中继自动更新失败：%s"), trDaemon(m.UpdateError)).FontSize(12).TextColor(ui.Hex(pal.Warn)).Grow(1)
				ui.Button(c.Key("remote-relay-retry"), tr("重试")).Height(26).Radius(radiusSm).FontSize(11).
					Disabled(a.remoteBusy).OnClick(a.retryRelayUpdate)
			})
		default:
			ui.Textf(c, tr("由 Hivetty 管理，升级后自动更新（当前 %s）"), m.Version).FontSize(12).TextColor(t.TextMuted)
		}
	}
	if !st.RelayDeploySupported {
		return
	}
	dep := st.RelayDeploy
	if a.remoteDeploySent && dep != nil && dep.State == "done" {
		a.remoteDeployPending = dep.Pending
		a.closeRelayDeploy()
	}
	if !a.remoteDeployOpen {
		if a.remoteDeployPending {
			ui.Text(c, tr("中继已部署，域名证书可能还在签发，稍后会自动连上。")).FontSize(12).TextColor(t.TextMuted)
		}
		ui.Button(c.Key("remote-deploy-open"), tr("一键部署中继…")).Height(26).Radius(radiusSm).FontSize(11).
			Disabled(a.remoteBusy).OnClick(func() { a.remoteDeployOpen, a.remoteDeployPending = true, false })
		return
	}

	running := a.remoteDeploySent && dep != nil && dep.State == "running"
	ui.Field(c, "Cloudflare API Token", func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("remote-deploy-token"), &a.remoteDeployToken).Password().Placeholder(tr("粘贴 Token")).Grow(1)
				ui.Button(c.Key("remote-deploy-create-token"), tr("创建 Token")).Height(26).Radius(radiusSm).FontSize(11).
					OnClick(func() { _ = a.openExternalURL(relayTokenURL) })
			})
			ui.Text(c, tr("打开 Cloudflare 控制台，名字和权限已经填好，创建后把 Token 复制到这里。")).FontSize(11).TextColor(t.TextMuted)
		})
	})
	ui.Field(c, tr("域名（可选）"), func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.TextInput(c.Key("remote-deploy-domain"), &a.remoteDeployDomain).Placeholder("relay.example.com").FillWidth()
			ui.Text(c, tr("不填就用 workers.dev 地址，但它在中国大陆通常打不开。可以填一个托管在这个 Cloudflare 账号下、还没有 DNS 记录的域名。")).
				FontSize(11).TextColor(t.TextMuted)
		})
	})

	confirm := false
	needAccount := false
	if a.remoteDeploySent && dep != nil {
		switch dep.State {
		case "running":
			ui.Text(c, remoteDeployStepText(dep.Step)).FontSize(12).TextColor(t.TextMuted)
		case "failed":
			ui.Textf(c, tr("部署失败：%s"), trDaemon(dep.Error)).FontSize(12).TextColor(ui.Hex(pal.Warn))
		case "choose_account":
			needAccount = a.remoteDeployAccount == ""
			ui.Text(c, tr("这个 Token 能访问多个 Cloudflare 账号，选一个部署：")).FontSize(12).TextColor(t.TextMuted)
			for _, acc := range dep.Accounts {
				on := a.remoteDeployAccount == acc.ID
				ui.Toggle(c.Key("remote-deploy-account-"+acc.ID), &on, acc.Name).FontSize(12)
				if on && a.remoteDeployAccount != acc.ID {
					a.remoteDeployAccount = acc.ID
				}
			}
		case "confirm_reset":
			confirm = true
			ui.Text(c, tr("这个账号里已经有一个 Hivetty 中继。继续会换一个新的访问密钥，其它用这个中继的 Mac 需要重新填写。")).
				FontSize(12).TextColor(ui.Hex(pal.Warn))
		}
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		label := tr("部署")
		if confirm {
			label = tr("继续部署")
		}
		ready := strings.TrimSpace(a.remoteDeployToken) != "" && !running && !needAccount && !a.remoteBusy
		ui.Button(c.Key("remote-deploy-start"), label).Height(26).Radius(radiusSm).FontSize(11).
			Disabled(!ready).OnClick(func() { a.startRelayDeploy(confirm) })
		ui.Button(c.Key("remote-deploy-cancel"), tr("取消")).Height(26).Radius(radiusSm).FontSize(11).
			Disabled(running).OnClick(a.closeRelayDeploy)
	})
}

func (a *app) startRelayDeploy(resetKey bool) {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	req := client.RemoteRelayDeployRequest{
		Token: strings.TrimSpace(a.remoteDeployToken), Domain: strings.TrimSpace(a.remoteDeployDomain),
		AccountID: a.remoteDeployAccount, ResetKey: resetKey,
	}
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.DeployRelay(req)
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("部署中继"), err)
				return
			}
			a.remoteErr, a.remoteStatus, a.remoteDeploySent = "", st, true
		}
	})
}

func (a *app) retryRelayUpdate() {
	if a.remoteBusy {
		return
	}
	a.remoteBusy = true
	api := a.remoteClient()
	a.remoteRun(func() func() {
		st, err := api.RetryRelayUpdate()
		return func() {
			a.remoteBusy = false
			if err != nil {
				a.remoteErr = remoteErrText(tr("更新中继"), err)
				return
			}
			a.remoteErr, a.remoteStatus = "", st
		}
	})
}
```

`i18n_en.go`：在中继那几条附近加（「取消」已存在，不要重复）：

```go
	"中继部署在你自己的 Cloudflare 账号下：可以用下面的「一键部署中继」，也可以按仓库 relay/ 目录的说明手动部署。手机和这台 Mac 之间端到端加密，中继只转发密文。": "The relay runs in your own Cloudflare account. Use “Deploy a relay” below, or deploy it by hand as described in the repository's relay/ folder. Traffic between the phone and this Mac is end-to-end encrypted; the relay only forwards ciphertext.",
	"一键部署中继…": "Deploy a relay…",
	"粘贴 Token":  "Paste the token",
	"创建 Token":  "Create token",
	"打开 Cloudflare 控制台，名字和权限已经填好，创建后把 Token 复制到这里。": "Opens the Cloudflare dashboard with the name and permissions filled in. Create the token and paste it here.",
	"域名（可选）": "Domain (optional)",
	"不填就用 workers.dev 地址，但它在中国大陆通常打不开。可以填一个托管在这个 Cloudflare 账号下、还没有 DNS 记录的域名。": "Leave it empty to use a workers.dev address, which is usually blocked in mainland China. Or enter a domain on this Cloudflare account that has no DNS record yet.",
	"部署":   "Deploy",
	"继续部署": "Deploy anyway",
	"正在验证 Token…":   "Checking the token…",
	"正在上传手机页面…":     "Uploading the phone page…",
	"正在上传中继…":       "Uploading the relay…",
	"正在开启中继地址…":     "Setting up the relay address…",
	"正在等待中继可以访问…":   "Waiting for the relay to come online…",
	"正在部署…":         "Deploying…",
	"部署失败：%s":       "Deployment failed: %s",
	"这个 Token 能访问多个 Cloudflare 账号，选一个部署：": "This token can reach several Cloudflare accounts. Pick one to deploy to:",
	"这个账号里已经有一个 Hivetty 中继。继续会换一个新的访问密钥，其它用这个中继的 Mac 需要重新填写。": "This account already has a Hivetty relay. Deploying gives it a new access key, and other Macs using it will need the new key.",
	"中继已部署，域名证书可能还在签发，稍后会自动连上。": "The relay is deployed. Its domain certificate may still be on the way; Hivetty connects once it is ready.",
	"由 Hivetty 管理，升级后自动更新（当前 %s）": "Managed by Hivetty and updated after each upgrade (now %s)",
	"正在更新中继…":    "Updating the relay…",
	"中继自动更新失败：%s": "Could not update the relay: %s",
	"重试":         "Retry",
	"部署中继":       "Deploying the relay",
	"更新中继":       "Updating the relay",
```

（`remoteErrText(action, err)` 拼成 `action + tr("失败：") + …`，「失败：」的英文是 `" failed: "`，所以动作译成动名词。）

- [ ] **Step 4: 运行，确认通过**

Run: `go test . -run 'TestRemoteSettings|TestEveryUIStringHasEnglish|TestEnglishUIHasNoChineseLeft'`
Expected: PASS。若 `TestEveryUIStringHasEnglish` 报缺译文，按报出的原文补进 `i18n_en.go`。

---

### Task 10: daemon 文字的英文、文档与整体验证

**Files:**
- Modify: `daemontext/english.go`、`remote/web/daemon_texts.js`（生成）
- Modify: `relay/README.md`、`README.md`、`CHANGELOG.md`

- [ ] **Step 1: daemon 文字补英文**

`daemontext/english.go` 加一段：

```go
	// ── 一键部署中继 ──
	"Cloudflare 返回错误（HTTP %d，代码 %d）：%s": "Cloudflare returned an error (HTTP %d, code %d): %s",
	"连不上 Cloudflare：%w":                "Could not reach Cloudflare: %w",
	"Cloudflare 的返回看不懂：%w":            "Could not understand Cloudflare's response: %w",
	"Cloudflare 没有确认手机页面已经传完":         "Cloudflare did not confirm that the phone page was uploaded",
	"Cloudflare 要了一个不在清单里的文件：%s":      "Cloudflare asked for a file that is not in the manifest: %s",
	"这个 Cloudflare 账号里已经没有中继了，请重新一键部署": "The relay is no longer in this Cloudflare account. Deploy it again.",
	"请选择要部署到的 Cloudflare 账号":          "Choose the Cloudflare account to deploy to",
	"这个账号里已经有一个 Hivetty 中继，继续会换一个新的访问密钥": "This account already has a Hivetty relay; deploying gives it a new access key",
	"这个 Cloudflare 账号还没开通 workers.dev 子域。请在 Cloudflare 控制台的 Workers 页面开通，或者填写自己的域名": "This Cloudflare account has no workers.dev subdomain yet. Set one up on the Workers page of the Cloudflare dashboard, or enter your own domain",
	"这个 Token 访问不到选中的 Cloudflare 账号":                       "This token cannot reach the chosen Cloudflare account",
	"这个 Token 访问不到任何 Cloudflare 账号，请用「创建 Token」链接重新创建": "This token cannot reach any Cloudflare account. Create a new one with the “Create token” link",
	"Token 无效，请检查是否复制完整":                       "The token is not valid. Check that it was copied in full",
	"Token 缺少权限（%s）。请用「创建 Token」链接重新创建":         "The token is missing a permission (%s). Create a new one with the “Create token” link",
	"域名 %q 不合法，请填写形如 relay.example.com 的域名":    "%q is not a valid domain. Enter one like relay.example.com",
	"找不到部署用的 Token，请重新一键部署":                    "The deploy token was not found. Deploy the relay again.",
	"这个系统上不支持一键部署中继":                           "Deploying a relay is not supported on this system",
	"钥匙串操作失败：%s":                               "Keychain error: %s",
	"Token 或账号 ID 格式不对，没有存进钥匙串":                "The token or account ID is malformed, so it was not saved to the keychain",
	"中继正在部署或更新，请稍后再试":                          "The relay is being deployed or updated. Try again in a moment",
	"现在不能更新中继，请稍后再试":                           "The relay cannot be updated right now. Try again later",
	"Token 格式不对，请检查是否复制完整":                      "The token looks malformed. Check that it was copied in full",
	"Cloudflare 账号 ID 不合法":                      "Invalid Cloudflare account ID",
	"Token 没能存进钥匙串，升级后要重新一键部署：%s":              "The token could not be saved to the keychain, so the relay must be deployed again after upgrading: %s",
	"读不到中继的版本：%s":                              "Could not read the relay's version: %s",
	"部署用的 Token 已失效或权限不够，请重新一键部署":              "The deploy token has expired or lacks a permission. Deploy the relay again.",
```

Run: `go test ./daemontext`。按报出的缺项（如有）补齐，再 `go generate ./daemontext` 更新 `remote/web/daemon_texts.js`，再跑一次 `go test ./daemontext`。
Expected: PASS。

- [ ] **Step 2: 文档**

`relay/README.md` 的「## 部署」改为两节：「### 一键部署（推荐）」——在 Hivetty「设置 → 远程访问」点「一键部署中继…」，用「创建 Token」链接创建 Token 并粘贴，可选填一个托管在同一 Cloudflare 账号下、还没有 DNS 记录的域名（中国大陆建议填），点「部署」；部署后 Hivetty 升级时自动更新中继，Token 存在 macOS 钥匙串里，清空中继地址时一并删除。「### 手动部署」——保留原来的 wrangler 步骤原文。

`README.md` 中继一节第 1 步改为：在「设置 → 远程访问」点「一键部署中继…」，填 Cloudflare API Token（可选再填域名）即可，Hivetty 会部署好、填好设置并在升级后自动更新；也可以按 `relay/README.md` 手动部署。第 2 步（填地址和密钥）注明「手动部署时」。

`CHANGELOG.md` 的 `[Unreleased]` → `### Added` 加：

```markdown
- **一键部署中继**：「设置 → 远程访问」里点「一键部署中继…」，填一个 Cloudflare API Token（「创建 Token」链接会打开已经预填好权限的创建页面），可选再填一个自己的域名，Hivetty 就会直接把中继和手机页面部署到你的 Cloudflare 账号、填好中继地址和访问密钥并连上，不需要装 Node 和 wrangler。Token 保存在 macOS 钥匙串里，之后 Hivetty 升级时自动更新中继上的手机页面，失败时在设置里显示原因并可重试。账号里已经有别的 Mac 部署的中继时，会先提示需要换访问密钥再继续。中国大陆网络下 workers.dev 地址通常打不开，建议填一个托管在同一 Cloudflare 账号下、还没有 DNS 记录的域名。
```

- [ ] **Step 3: 整体验证**

Run: `gofmt -l . ; go vet ./... && go tool mygo vet . && go test -count=1 ./...`
Expected: gofmt 无输出，vet 通过，全部测试 PASS。

- [ ] **Step 4: 需要用户配合的真实验证**（先征得同意）

1. 「创建 Token」链接：请用户在已登录 Cloudflare 的浏览器里打开 `relayTokenURL`，确认 5 项权限都已预填；有被丢掉或不需要的，回来调整 `relayTokenURL` 和设计文档 4.5。
2. 真实部署：用户提供一个按上面链接创建的 Token。用隔离 HOME 的沙盒 daemon（不碰正在用的 daemon），把 `relayDeployer.script` 换成 `hivetty-relay-e2e`（临时测试改动，验证后还原），走一遍：部署到 workers.dev → 手机页面能打开、扫码配对 → 改小版本号触发自动更新 → 在 Cloudflare 控制台删除 `hivetty-relay-e2e`，删除钥匙串里的测试条目。
