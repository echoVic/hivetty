package remote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAccount = "0123456789abcdef0123456789abcdef"
const testZone = "123456789abcdef0123456789abcdef0"

// fakeCloudflare 模拟一键部署用到的 Cloudflare API：路径、返回格式、错误码按真实接口来，
// 并记下收到的东西供测试核对。部署好的中继也由它扮演：/v1/version 按 Host 找到对应的 Worker。
type fakeCloudflare struct {
	t    *testing.T
	http *http.Client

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

	nameServers      []string
	onVersionRequest func()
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
		nameServers: []string{"ns1.example.test", "ns2.example.test"},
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
	mux.HandleFunc("GET /zones/"+testZone, f.getZone)
	mux.HandleFunc("GET /v1/version", f.relayVersion)
	f.http = handlerClient(f.wrap(mux))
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
		key := r.Method + " " + r.URL.Path
		f.calls = append(f.calls, key)
		if r.URL.Path == "/v1/version" {
			next.ServeHTTP(w, r)
			return
		}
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
	defer r.MultipartForm.RemoveAll()
	for hash, files := range r.MultipartForm.File {
		fh := files[0]
		rd, _ := fh.Open()
		raw, _ := io.ReadAll(rd)
		_ = rd.Close()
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
	defer r.MultipartForm.RemoveAll()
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
	_ = rd.Close()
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
			out = append(out, map[string]string{
				"hostname": host, "service": r.URL.Query().Get("service"), "zone_id": testZone, "zone_name": "example.com",
			})
		}
	}
	f.reply(w, http.StatusOK, out)
}

func (f *fakeCloudflare) getZone(w http.ResponseWriter, r *http.Request) {
	f.reply(w, http.StatusOK, map[string]any{"name_servers": f.nameServers})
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
	if f.onVersionRequest != nil {
		f.onVersionRequest()
	}
	host := strings.ToLower(r.URL.Hostname())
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

// tune 让部署器连这个假 Cloudflare，缩短等待，替换 DNS 查询，并把中继请求也送到这里。
func (f *fakeCloudflare) tune(d *relayDeployer) {
	d.cf.base = "https://cloudflare.example.test"
	d.cf.http = f.http
	d.cf.sleep = func(context.Context, time.Duration) error { return nil }
	d.http = f.http
	d.waitEvery, d.waitFor = 10*time.Millisecond, 300*time.Millisecond
	d.lookupAuth = func(context.Context, []string, string) (bool, error) { return true, nil }
	d.dnsGrace = 5 * time.Millisecond
}

func (f *fakeCloudflare) deployer(version string) *relayDeployer {
	d := &relayDeployer{cf: newCFClient("https://cloudflare.example.test", f.token), bundle: defaultRelayBundle(version), script: relayScriptName}
	f.tune(d)
	return d
}
