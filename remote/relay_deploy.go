package remote

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/textproto"
	"path"
	"slices"
	"strings"
	"time"

	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	relayworker "github.com/echoVic/hivetty/relay"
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
		typ := mime.TypeByExtension(ext)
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
	cf         *cfClient
	bundle     relayBundle
	script     string       // Worker 名字
	http       *http.Client // 访问部署好的中继
	waitEvery  time.Duration
	waitFor    time.Duration
	lookupAuth func(ctx context.Context, nameservers []string, host string) (bool, error)
	dnsGrace   time.Duration
	step       func(string) // 报告进度：verify、assets、script、route、wait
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
	if session.JWT == "" {
		return "", errors.New("Cloudflare 没有返回静态资源上传凭证")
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
			return nil, "", errors.New("Cloudflare 要了一个不在清单里的文件")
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
	return d.cf.call(ctx, http.MethodPut, d.scriptPath(account), cfRequest{body: buf.Bytes(), contentType: w.FormDataContentType(), sensitive: []string{accessKey, assetsJWT}}, nil)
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
	var subdomain string
	if in.Domain == "" {
		// 不填域名就要用 workers.dev 地址：先确认账号开通了子域，免得传完才发现用不了。
		if subdomain, err = d.workersSubdomain(ctx, account); err != nil {
			return relayDeployResult{}, err
		}
	}
	ex, err := d.existing(ctx, account)
	if err != nil {
		return relayDeployResult{}, err
	}
	mine := false
	if ex.found {
		if mine, err = d.isCurrent(ctx, account, in.CurrentURL, subdomain); err != nil {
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
	addr, err := d.publish(ctx, account, in.Domain, subdomain)
	if err != nil {
		return relayDeployResult{}, err
	}
	d.report("wait")
	ready := d.waitReady(ctx, account, in.Domain, addr)
	return relayDeployResult{AccountID: account, URL: addr, Key: key, Ready: ready}, nil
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

type relayDomainRecord struct {
	Hostname string `json:"hostname"`
	ZoneID   string `json:"zone_id"`
}

func (d *relayDeployer) boundDomains(ctx context.Context, account string) ([]relayDomainRecord, error) {
	var records []relayDomainRecord
	q := url.Values{"service": {d.script}, "environment": {"production"}, "per_page": {"50"}}
	if err := d.cf.call(ctx, http.MethodGet, "/accounts/"+account+"/workers/domains/records?"+q.Encode(), cfRequest{}, &records); err != nil {
		return nil, err
	}
	return records, nil
}

// isCurrent 判断账号里的中继是不是这台 Mac 现在用的：已配置的中继地址是这个 Worker 的 workers.dev 地址或自定义域名。
func (d *relayDeployer) isCurrent(ctx context.Context, account, currentURL, sub string) (bool, error) {
	u, err := url.Parse(currentURL)
	if currentURL == "" || err != nil {
		return false, nil
	}
	host := strings.ToLower(u.Hostname())
	if sub == "" && strings.HasSuffix(host, ".workers.dev") {
		sub, err = d.workersSubdomain(ctx, account)
		if err != nil && !errors.Is(err, errNoWorkersDev) {
			return false, err
		}
	}
	if sub != "" && host == d.script+"."+sub+".workers.dev" {
		return true, nil
	}
	bound, err := d.boundDomains(ctx, account)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(bound, func(r relayDomainRecord) bool { return strings.EqualFold(r.Hostname, host) }), nil
}

// publish 让中继对外可访问，返回它的地址。域名已有 DNS 记录或绑在别的 Worker 上时由 Cloudflare 拒绝，不覆盖。
func (d *relayDeployer) publish(ctx context.Context, account, domain, sub string) (string, error) {
	if domain != "" {
		bound, err := d.boundDomains(ctx, account)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(bound, func(r relayDomainRecord) bool { return strings.EqualFold(r.Hostname, domain) }) {
			body := map[string]any{
				"override_scope": false, "override_existing_origin": false, "override_existing_dns_record": false,
				"origins": []map[string]string{{"hostname": domain}},
			}
			if err := d.cf.call(ctx, http.MethodPut, d.scriptPath(account)+"/domains/records", cfJSON(body), nil); err != nil {
				return "", err
			}
		}
		return "https://" + domain, nil
	}
	req := cfJSON(map[string]bool{"enabled": true, "previews_enabled": false})
	req.header = http.Header{"Cloudflare-Workers-Script-Api-Date": {"2025-08-01"}}
	if err := d.cf.call(ctx, http.MethodPost, d.scriptPath(account)+"/subdomain", req, nil); err != nil {
		return "", err
	}
	return "https://" + d.script + "." + sub + ".workers.dev", nil
}

// authNameservers 从中继的域名绑定找到所在区域，再读取该区域的权威 DNS 服务器。
func (d *relayDeployer) authNameservers(ctx context.Context, account, domain string) ([]string, error) {
	bound, err := d.boundDomains(ctx, account)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(bound, func(r relayDomainRecord) bool { return strings.EqualFold(r.Hostname, domain) })
	if i < 0 || bound[i].ZoneID == "" {
		return nil, fmt.Errorf("no zone ID for %s", domain)
	}
	var zone struct {
		NameServers []string `json:"name_servers"`
	}
	if err := d.cf.call(ctx, http.MethodGet, "/zones/"+url.PathEscape(bound[i].ZoneID), cfRequest{}, &zone); err != nil {
		return nil, err
	}
	return zone.NameServers, nil
}

// lookupAuthoritative 逐个用 TCP 直查权威 DNS，避免让本机解析器查中继域名。
func lookupAuthoritative(ctx context.Context, nameservers []string, host string) (bool, error) {
	var dialer net.Dialer
	var lastErr error
	notFound := false
	for _, ns := range nameservers {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		resolver := &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp", net.JoinHostPort(ns, "53"))
			},
		}
		addrs, err := resolver.LookupHost(ctx, host+".")
		if err == nil && len(addrs) > 0 {
			return true, nil
		}
		var dnsErr *net.DNSError
		if err == nil || (errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
			notFound = true
		} else {
			lastErr = err
		}
	}
	// 只要有服务器答复域名还没有地址，就继续等 DNS。全都查不到时才退回固定等待。
	if notFound {
		return false, nil
	}
	return false, lastErr
}

// waitDNS 先直查权威 DNS。太早用系统解析器访问会拿到「域名不存在」，本机和代理可能缓存这个结果长达 30 分钟。
func (d *relayDeployer) waitDNS(ctx context.Context, account, domain string) bool {
	nameservers, err := d.authNameservers(ctx, account, domain)
	if err == nil && len(nameservers) > 0 {
		for ctx.Err() == nil {
			found, err := d.lookupAuth(ctx, nameservers, domain)
			if err != nil {
				break
			}
			if found {
				return true
			}
			if sleepCtx(ctx, d.waitEvery) != nil {
				return false
			}
		}
	}
	// 取不到服务器或连不上权威 DNS 时，先留一点时间让 DNS 生效。
	return ctx.Err() == nil && sleepCtx(ctx, d.dnsGrace) == nil
}

// waitReady 等部署好的中继回答出这次部署的版本。新绑的域名要签证书，可能要等一会儿。
func (d *relayDeployer) waitReady(ctx context.Context, account, domain, base string) bool {
	ctx, cancel := context.WithTimeout(ctx, d.waitFor)
	defer cancel()
	if domain != "" && !d.waitDNS(ctx, account, domain) {
		return false
	}
	for ctx.Err() == nil {
		if v, err := fetchRelayVersion(ctx, d.http, base); err == nil && v == d.bundle.version {
			return true
		}
		if sleepCtx(ctx, d.waitEvery) != nil {
			return false
		}
	}
	return false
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
	if s == "" {
		return "", nil
	}
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://"), "/")
	invalid := errors.New("域名不合法，请填写形如 relay.example.com 的域名")
	if len(s) > 253 || !strings.Contains(s, ".") || strings.HasSuffix(s, ".workers.dev") || s == "workers.dev" || net.ParseIP(s) != nil {
		return "", invalid
	}
	for label := range strings.SplitSeq(s, ".") {
		if len(label) > 63 || !hostnamePattern.MatchString(label) {
			return "", invalid
		}
	}
	return s, nil
}
