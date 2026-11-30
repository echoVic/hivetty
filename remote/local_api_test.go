package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newLocalAPI(t *testing.T) (*Gateway, *httptest.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g := Start(ctx, OpenStore(filepath.Join(t.TempDir(), "remote.json")), newFakeBackend(), "t")
	mux := http.NewServeMux()
	g.RegisterLocalRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return g, srv
}

func doJSON(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rd)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
	}
	return resp.StatusCode
}

func TestLocalAPIEnablePairAndRevoke(t *testing.T) {
	g, srv := newLocalAPI(t)
	base := srv.URL + "/api/v1/remote"

	var st Status
	if code := doJSON(t, http.MethodGet, base, nil, &st); code != http.StatusOK || st.Enabled || st.Listening {
		t.Fatalf("初始应为关闭: code=%d %+v", code, st)
	}
	if st.Devices == nil || st.Addresses == nil || st.Hostnames == nil {
		t.Fatalf("列表字段应是空数组而不是 null: %+v", st)
	}

	if code := doJSON(t, http.MethodPost, base+"/pairing", nil, nil); code != http.StatusConflict {
		t.Fatalf("未开启时不能生成配对码，实际 %d", code)
	}

	port := freePort(t)
	if code := doJSON(t, http.MethodPut, base, map[string]any{"enabled": true, "bind_addr": "127.0.0.1", "port": port}, &st); code != http.StatusOK {
		t.Fatalf("开启应成功，实际 %d", code)
	}
	waitUntil(t, "网关按新配置开始监听", func() bool { return g.Addr() != "" })
	doJSON(t, http.MethodGet, base, nil, &st)
	if !st.Enabled || !st.Listening || st.Port != port || st.BindAddr != "127.0.0.1" {
		t.Fatalf("状态应反映已开启并监听: %+v", st)
	}

	var p Pairing
	if code := doJSON(t, http.MethodPost, base+"/pairing", nil, &p); code != http.StatusOK {
		t.Fatalf("生成配对码应成功，实际 %d", code)
	}
	if !strings.HasPrefix(p.URL, "http://"+g.Addr()+"/#pair=") || !strings.Contains(p.URL, "&pk=") || p.ExpiresAt.IsZero() {
		t.Fatalf("配对 URL 不符合预期: %+v", p)
	}
	code := strings.TrimPrefix(strings.SplitN(p.URL, "&pk=", 2)[0], "http://"+g.Addr()+"/#pair=")
	dev, _, err := g.store.Redeem(code, "手机")
	if err != nil {
		t.Fatalf("URL 里的配对码应可用: %v", err)
	}

	doJSON(t, http.MethodGet, base, nil, &st)
	if len(st.Devices) != 1 || st.Devices[0].ID != dev.ID || st.Devices[0].Name != "手机" {
		t.Fatalf("状态应列出已配对设备: %+v", st.Devices)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "token") || strings.Contains(string(raw), "private_key") {
		t.Fatalf("状态里不应出现 token 哈希或私钥: %s", raw)
	}

	if code := doJSON(t, http.MethodDelete, base+"/devices/"+dev.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("吊销应成功，实际 %d", code)
	}
	if code := doJSON(t, http.MethodDelete, base+"/devices/"+dev.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("重复吊销应返回 404，实际 %d", code)
	}
}

func TestLocalAPIValidatesConfig(t *testing.T) {
	_, srv := newLocalAPI(t)
	base := srv.URL + "/api/v1/remote"
	for name, body := range map[string]map[string]any{
		"监听所有网卡":  {"enabled": true, "bind_addr": "0.0.0.0", "port": 18190},
		"不是 IP":   {"enabled": true, "bind_addr": "mac.local", "port": 18190},
		"开启但没选地址": {"enabled": true, "bind_addr": "", "port": 18190},
		"特权端口":    {"enabled": true, "bind_addr": "127.0.0.1", "port": 80},
		"非法主机名":   {"enabled": false, "bind_addr": "", "hostnames": []string{"bad host!"}},
	} {
		if code := doJSON(t, http.MethodPut, base, body, nil); code != http.StatusBadRequest {
			t.Fatalf("%s 应返回 400，实际 %d", name, code)
		}
	}
}

func TestLocalAPIRejectsNonLoopbackAndBrowserOrigins(t *testing.T) {
	g, _ := newLocalAPI(t)
	mux := http.NewServeMux()
	g.RegisterLocalRoutes(mux)

	remoteReq := httptest.NewRequest(http.MethodGet, "/api/v1/remote", nil)
	remoteReq.RemoteAddr = "100.100.1.2:5555"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, remoteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非回环来源应被拒绝，实际 %d", rec.Code)
	}

	browserReq := httptest.NewRequest(http.MethodPost, "/api/v1/remote/pairing", nil)
	browserReq.RemoteAddr = "127.0.0.1:5555"
	browserReq.Header.Set("Origin", "http://evil.example")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, browserReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("带 Origin 的请求（来自网页）应被拒绝，实际 %d", rec.Code)
	}
}

func TestClassifyIP(t *testing.T) {
	for ip, want := range map[string]string{
		"100.64.0.1": "tailscale", "100.127.255.254": "tailscale", "100.128.0.1": "other",
		"192.168.1.8": "lan", "10.0.0.3": "lan", "172.16.5.5": "lan", "8.8.8.8": "other",
	} {
		if got := classifyIP(net.ParseIP(ip)); got != want {
			t.Fatalf("classifyIP(%s) = %q，期望 %q", ip, got, want)
		}
	}
}
