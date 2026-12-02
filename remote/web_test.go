package remote

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func readAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := webFS.ReadFile("web/" + name)
	if err != nil {
		t.Fatalf("内嵌资源 %s 缺失: %v", name, err)
	}
	return string(b)
}

func TestWebAssetsAreServedWithCorrectTypes(t *testing.T) {
	tg := startTestGateway(t)
	for path, wantType := range map[string]string{
		"/app.js":               "javascript",
		"/relay.js":             "javascript",
		"/app.css":              "text/css",
		"/manifest.webmanifest": "application/manifest+json",
	} {
		resp, err := http.Get(tg.base + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("%s 应可访问，实际 %d", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, wantType) {
			t.Fatalf("%s 的 Content-Type 应含 %q，实际 %q", path, wantType, ct)
		}
	}
	resp, err := http.Get(tg.base + "/nope.txt")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在的路径应返回 404，实际 %d", resp.StatusCode)
	}
}

// 页面只能用文本节点展示 daemon 发来的内容，并且必须满足 CSP（不能有内联脚本或内联事件）。
func TestWebAppNeverInjectsHTML(t *testing.T) {
	for _, name := range []string{"app.js", "relay.js"} {
		js := readAsset(t, name)
		for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
			if strings.Contains(js, banned) {
				t.Fatalf("%s 不得使用 %s", name, banned)
			}
		}
	}
	html := readAsset(t, "index.html")
	if regexp.MustCompile(`(?i)<script(\s[^>]*)?>\s*[^<\s]`).MatchString(html) {
		t.Fatal("index.html 不得包含内联脚本")
	}
	if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(html) {
		t.Fatal("index.html 不得包含内联事件处理")
	}
	if strings.Contains(html, "<style") || strings.Contains(html, "style=") {
		t.Fatal("index.html 不得包含内联样式")
	}
}

// 页面调用的方法名、错误码必须与协议层一致，防止两边各改各的。
func TestWebAppUsesProtocolNames(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, name := range []string{
		"workspaces.list", "workspace.detail", "workspace.create", "workspace.send",
		"workspace.key", "workspace.diff", "workspace.review", "options.get",
		"workspace.changed", "workspace.added", "workspace.removed",
		"permission_seq", "repo_id", "last_message", "screen_text", "can_decide",
		CodeUnauthorized, CodeVersionUnsupported, CodeStale, CodeNotFound,
	} {
		if !strings.Contains(js, name) {
			t.Fatalf("app.js 应引用协议名 %q", name)
		}
	}
	if !strings.Contains(js, "v: 1") {
		t.Fatal("握手应声明协议版本 1")
	}
}

// 走查时发现的两个问题的回归保护：
// 1. 浏览器会自动请求 /favicon.ico，页面必须自己声明图标，否则控制台里一直有一个 404。
// 2. agent 持续输出时状态不变、daemon 不发事件，页面必须定时刷新，否则屏幕文字会停在旧内容。
func TestWebPageDeclaresIconAndPolls(t *testing.T) {
	if html := readAsset(t, "index.html"); !strings.Contains(html, `<link rel="icon" href="data:,">`) {
		t.Fatal("index.html 应声明一个空图标，避免浏览器请求 /favicon.ico")
	}
	js := readAsset(t, "app.js")
	if !strings.Contains(js, "setInterval(") || !strings.Contains(js, "document.hidden") {
		t.Fatal("app.js 应在页面可见时定时刷新当前页面的数据")
	}
}

// 列表卡片和详情页都要标出是哪个 agent 在干活。
func TestWebPageShowsAgentLabel(t *testing.T) {
	js := readAsset(t, "app.js")
	if !strings.Contains(js, "agent_label") || !strings.Contains(js, "agentChip(w)") || !strings.Contains(js, "agentChip(d)") {
		t.Fatal("app.js 应在列表卡片和详情页显示 agent_label")
	}
	if css := readAsset(t, "app.css"); !strings.Contains(css, ".agent") {
		t.Fatal("app.css 应有 agent 标签的样式")
	}
}

// 按键栏要有退格和清行；按键、发消息之后要显示等待提示并尽快刷新屏幕文字，
// 不能让人干等下一次定时刷新。
func TestWebPageHasEditKeysAndWaitsForTheTerminal(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"'backspace'", "'ctrl-u'", "function awaitScreen(", "awaitScreen(wid)"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少 %s", want)
		}
	}
	css := readAsset(t, "app.css")
	for _, want := range []string{".waiting", "@keyframes", "prefers-reduced-motion"} {
		if !strings.Contains(css, want) {
			t.Fatalf("app.css 缺少 %s", want)
		}
	}
}

// 经中继时，页面来自中继：配对码和 token 只能走加密通道，不能交给中继的 HTTP 接口。
func TestWebPagePairsThroughTheEncryptedChannelOnRelay(t *testing.T) {
	html := readAsset(t, "index.html")
	if strings.Index(html, `src="relay.js"`) < 0 || strings.Index(html, `src="relay.js"`) > strings.Index(html, `src="app.js"`) {
		t.Fatal("index.html 应先加载 relay.js 再加载 app.js")
	}
	js := readAsset(t, "app.js")
	for _, want := range []string{"q.get('room')", "type: 'pair'", "m.type === 'paired'", "'/v1/client/'", "HVRelay.connect", "code === 4001",
		// 换了房间或公钥就不能再用旧 token。
		"store.getItem('hv.room') !== room || store.getItem('hv.pk') !== pk"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少中继相关的逻辑 %q", want)
		}
	}
	// 走中继的分支必须在发起 POST /pair 之前返回。
	relayBranch, post := strings.Index(js, "if (room) {"), strings.Index(js, "fetch('pair'")
	if relayBranch < 0 || post < 0 || relayBranch > post {
		t.Fatal("经中继配对时不应调用 POST /pair")
	}
	relay := readAsset(t, "relay.js")
	for _, want := range []string{"Noise_NK_25519_AESGCM_SHA256", secureProtocol, "X25519", "AES-GCM"} {
		if !strings.Contains(relay, want) {
			t.Fatalf("relay.js 应包含 %q，与 daemon 端保持一致", want)
		}
	}
}
