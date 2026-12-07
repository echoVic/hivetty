package remote

import (
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		"/macs.js":              "javascript",
		"/images.js":            "javascript",
		"/folders.js":           "javascript",
		"/push.js":              "javascript",
		"/sw.js":                "javascript",
		"/icon-192.png":         "image/png",
		"/icon-512.png":         "image/png",
		"/icon-180.png":         "image/png",
		"/i18n.js":              "javascript",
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
	for _, name := range []string{"app.js", "relay.js", "macs.js", "i18n.js", "images.js", "folders.js", "push.js", "sw.js"} {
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
		// 配对信息按 Mac 分开登记（见 macs.js）：别的房间是另一条记录，拿不到这台的 token。
		"macs.enroll(room, pk)"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少中继相关的逻辑 %q", want)
		}
	}
	// 同一个房间的公钥变了就不能再用旧 token（行为由 TestWebMacListKeepsEachMacSeparate 检查）。
	if macs := readAsset(t, "macs.js"); !strings.Contains(macs, "m.pk !== (pk || '')") || !strings.Contains(macs, "m.token = ''") {
		t.Fatal("macs.js 应在公钥变化时作废旧 token")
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

// 同一部手机配对多台 Mac（公司的、家里的）：各自的配对信息分开保存，互不覆盖。
// 逻辑在 web/macs.js 里，用 node 跑 testdata/macs_check.js 检查。
func TestWebMacListKeepsEachMacSeparate(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过网页端逻辑检查")
	}
	js, err := filepath.Abs(filepath.Join("web", "macs.js"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "macs_check.js"), js).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("macs.js 检查没通过: %v\n%s", err, out)
	}
}

// 页面必须用 macs.js 保存配对信息，并在握手后记下 Mac 的名字、提供切换。
func TestWebAppUsesMacList(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"HVMacs.open", "m.server.name", "switchMac", "macs.enroll(room, pk)"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 应包含 %q", want)
		}
	}
	if strings.Contains(js, "hv.token") || strings.Contains(js, "hv.room") {
		t.Fatal("app.js 不应再直接读写单份的配对信息，统一走 macs.js")
	}
	html := readAsset(t, "index.html")
	if strings.Index(html, `src="macs.js"`) < 0 || strings.Index(html, `src="macs.js"`) > strings.Index(html, `src="app.js"`) {
		t.Fatal("index.html 应在 app.js 之前加载 macs.js")
	}
}

func TestCleanComputerName(t *testing.T) {
	for in, want := range map[string]string{
		"小明的 MacBook Pro\n": "小明的 MacBook Pro",
		"  a\x00b\tc  ":     "abc",
		"":                  "",
	} {
		if got := cleanComputerName(in); got != want {
			t.Errorf("cleanComputerName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanComputerName(strings.Repeat("名", 200)); len([]rune(got)) != 80 {
		t.Errorf("过长的名字应截到 80 个字符，实际 %d", len([]rune(got)))
	}
	if computerName() == "" {
		t.Errorf("这台电脑应能取到一个名字")
	}
}

// 控制台页面里每一处 t('…') 的中文原文都要在 i18n.js 里有英文，否则英文手机上会夹着中文。
func TestWebConsoleStringsAllHaveEnglish(t *testing.T) {
	// 页面的文字在 app.js 里；通知的文字在 push.js 里（Service Worker 也用它）。
	sources := map[string]string{"app.js": readAsset(t, "app.js"), "push.js": readAsset(t, "push.js"), "sw.js": readAsset(t, "sw.js")}
	table := readAsset(t, "i18n.js")
	en := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^\s+("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'): ("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'),$`).FindAllStringSubmatch(table, -1) {
		en[m[1][1:len(m[1])-1]] = m[2][1 : len(m[2])-1]
	}
	if len(en) < 60 {
		t.Fatalf("只从 i18n.js 读到 %d 条译文，解析可能出了问题", len(en))
	}
	han := regexp.MustCompile(`\p{Han}`)
	var missing []string
	used := map[string]bool{"Hivetty 远程控制台": true}
	for _, src := range sources {
		for _, m := range regexp.MustCompile(`\bt\('((?:[^'\\]|\\.)*)'\)`).FindAllStringSubmatch(src, -1) {
			used[m[1]] = true
			if _, ok := en[m[1]]; !ok {
				missing = append(missing, m[1])
			}
		}
	}
	if len(missing) > 0 {
		t.Errorf("这些文字在 i18n.js 里没有英文：%q", missing)
	}
	for zh, e := range en {
		if !used[zh] {
			t.Errorf("i18n.js 里的 %q 页面已经不用了，请删掉", zh)
		}
		if han.MatchString(e) {
			t.Errorf("%q 的英文译文里还有中文：%q", zh, e)
		}
	}
	// 页面里不应再有绕过 t() 直接写的中文（注释除外）。
	for name, src := range sources {
		for i, line := range strings.Split(src, "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 && !strings.Contains(code[:j], "http") {
				code = code[:j]
			}
			code = regexp.MustCompile(`\bt\('(?:[^'\\]|\\.)*'\)`).ReplaceAllString(code, "")
			if han.MatchString(code) {
				t.Errorf("%s 第 %d 行有没经过 t() 的中文：%s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
	html := readAsset(t, "index.html")
	order := []int{strings.Index(html, `src="daemon_texts.js"`), strings.Index(html, `src="i18n.js"`), strings.Index(html, `src="app.js"`)}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Fatal("index.html 应依次加载 daemon_texts.js、i18n.js、app.js")
	}
}

// 手机的语言是中文时显示中文，其它语言显示英文；没有译文的文字原样显示。
func TestWebConsoleLanguageFollowsThePhone(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过网页端逻辑检查")
	}
	js, err := filepath.Abs(filepath.Join("web", "i18n.js"))
	if err != nil {
		t.Fatal(err)
	}
	for langs, want := range map[string]string{
		"zh-CN,en": "zh|新建任务|feat/login 分支|等待输入|运行中: npm test|终端|需要写权限|执行中 (42%)|重启主终端: 启动终端: pty: argv 为空|工作区不存在: 未知仓库|HTTP 500: 内容过长",
		"zh-Hant":  "zh|新建任务|feat/login 分支|等待输入|运行中: npm test|终端|需要写权限|执行中 (42%)|重启主终端: 启动终端: pty: argv 为空|工作区不存在: 未知仓库|HTTP 500: 内容过长",
		"en-US,zh": "en|New task|feat/login 分支|waiting for input|running: npm test|Terminal|需要写权限|working (42%)|Restarting the main terminal: Starting the terminal: pty: argv is empty|Workspace not found: unknown repository|HTTP 500: The content is too long",
		"ja-JP":    "en|New task|feat/login 分支|waiting for input|running: npm test|Terminal|需要写权限|working (42%)|Restarting the main terminal: Starting the terminal: pty: argv is empty|Workspace not found: unknown repository|HTTP 500: The content is too long",
		"":         "zh|新建任务|feat/login 分支|等待输入|运行中: npm test|终端|需要写权限|执行中 (42%)|重启主终端: 启动终端: pty: argv 为空|工作区不存在: 未知仓库|HTTP 500: 内容过长",
	} {
		out, err := exec.Command(node, filepath.Join("testdata", "i18n_check.js"), js, langs).CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("语言 %q：得到 %q（%v），应为 %q", langs, got, err, want)
		}
	}
}

// 附图：分块逻辑在 web/images.js 里，用 node 跑 testdata/images_check.js 检查，
// 每一块的参数都要在协议的上限以内（上限按 daemon 这边的常量传进去，两边不会各改各的）。
func TestWebImageUploadChunks(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过网页端逻辑检查")
	}
	js, err := filepath.Abs(filepath.Join("web", "images.js"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "images_check.js"), js, strconv.Itoa(maxParamsBytes)).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("images.js 检查没通过: %v\n%s", err, out)
	}
}

// 页面只在 Mac 声明支持图片时显示附图入口，并用协议里的名字上传、发送。
func TestWebAppAttachesImages(t *testing.T) {
	images := readAsset(t, "images.js")
	for _, want := range []string{"'image.upload'", "'image/jpeg'", "MAX_EDGE = 2048"} {
		if !strings.Contains(images, want) {
			t.Fatalf("images.js 应包含 %s", want)
		}
	}
	if strings.Contains(images, "createObjectURL") {
		t.Fatal("页面的 CSP 不允许 blob: 图片地址，images.js 不能用 createObjectURL")
	}
	js := readAsset(t, "app.js")
	for _, want := range []string{"m.features", "indexOf('" + FeatureImages + "')", "images: ids", "req.images = ids", "HVImages.uploader(rpc)"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 应包含 %s", want)
		}
	}
	html := readAsset(t, "index.html")
	if i := strings.Index(html, `src="images.js"`); i < 0 || i > strings.Index(html, `src="app.js"`) {
		t.Fatal("index.html 应在 app.js 之前加载 images.js")
	}
	if css := readAsset(t, "app.css"); !strings.Contains(css, ".thumb") || !strings.Contains(css, ".attach-btn") {
		t.Fatal("app.css 应有缩略图和附图按钮的样式")
	}
}

// 选目录：Mac 声明 fs 时，新建任务页可以浏览 Mac 上的文件夹；面包屑的拆法用 node 跑 testdata/folders_check.js 检查。
func TestWebAppBrowsesMacFolders(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"'fs.list'", "indexOf('" + FeatureFolders + "')", "HVFolders.crumbs(", "HVFolders.lastKey(",
		"req.dir = ", "req.repo_id = ", "'#/new/pick'", "'#/new/browse'", "newTask: newDraft()"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 应包含 %s", want)
		}
	}
	html := readAsset(t, "index.html")
	if i := strings.Index(html, `src="folders.js"`); i < 0 || i > strings.Index(html, `src="app.js"`) {
		t.Fatal("index.html 应在 app.js 之前加载 folders.js")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过网页端逻辑检查")
	}
	abs, err := filepath.Abs(filepath.Join("web", "folders.js"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "folders_check.js"), abs).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("folders.js 检查没通过: %v\n%s", err, out)
	}
}

// 推送相关的纯逻辑在 web/push.js 里（通知的文字、配对链接、点通知打开的地址、设置页显示哪种情况、签名密钥的格式），
// 用 node 跑 testdata/push_check.js 检查；它生成的签名密钥必须是 daemon 认的格式。
func TestWebPushHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过网页端逻辑检查")
	}
	js, err := filepath.Abs(filepath.Join("web", "push.js"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "push_check.js"), js).Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) != 3 || fields[0] != "OK" {
		// 只贴 stderr（断言失败的信息）；stdout 上是它生成的签名密钥。
		var ee *exec.ExitError
		var stderr []byte
		if errors.As(err, &ee) {
			stderr = ee.Stderr
		}
		t.Fatalf("push.js 检查没通过: %v\n%s", err, stderr)
	}
	if _, err := parseVAPID(fields[1], fields[2]); err != nil {
		t.Fatalf("页面生成的签名密钥 daemon 不认: %v", err)
	}
}

// 页面接上了推送：Service Worker、设置页、粘贴配对链接、点通知打开工作区，名字都和协议一致。
func TestWebAppOffersNotifications(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{
		"'push.register'", "'push.unregister'", "'push.test'", "'client.visibility'", "indexOf('" + FeaturePush + "')",
		"HVPush.start(window)", "HVPush.parsePairLink(", "HVPush.parseOpen(", "#/settings", "serviceWorker.addEventListener('message'",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 应包含 %s", want)
		}
	}
	sw := readAsset(t, "sw.js")
	for _, want := range []string{
		"importScripts('daemon_texts.js', 'i18n.js', 'push.js')", "addEventListener('push'", "showNotification(",
		"addEventListener('notificationclick'", "postMessage({ open:", "openWindow(",
	} {
		if !strings.Contains(sw, want) {
			t.Errorf("sw.js 应包含 %s", want)
		}
	}
	push := readAsset(t, "push.js")
	for _, want := range []string{"register('sw.js')", "userVisibleOnly: true", "namedCurve: 'P-256'", "vapid_public", "vapid_private", "p256dh"} {
		if !strings.Contains(push, want) {
			t.Errorf("push.js 应包含 %s", want)
		}
	}
	html := readAsset(t, "index.html")
	if i := strings.Index(html, `src="push.js"`); i < 0 || i > strings.Index(html, `src="app.js"`) || i < strings.Index(html, `src="i18n.js"`) {
		t.Fatal("index.html 应在 i18n.js 之后、app.js 之前加载 push.js")
	}
	if !strings.Contains(html, `<link rel="apple-touch-icon" href="icon-180.png">`) {
		t.Fatal("index.html 应声明 apple-touch-icon（添加到主屏幕时的图标）")
	}
	var manifest struct {
		ID    string `json:"id"`
		Icons []struct {
			Src, Sizes, Type string
		} `json:"icons"`
	}
	if err := json.Unmarshal([]byte(readAsset(t, "manifest.webmanifest")), &manifest); err != nil {
		t.Fatalf("manifest 不是合法的 JSON: %v", err)
	}
	if manifest.ID != "./" || len(manifest.Icons) != 2 || manifest.Icons[0].Src != "icon-192.png" || manifest.Icons[0].Sizes != "192x192" ||
		manifest.Icons[1].Src != "icon-512.png" || manifest.Icons[1].Sizes != "512x512" || manifest.Icons[0].Type != "image/png" {
		t.Fatalf("manifest 应有 id 和 192、512 两个图标: %+v", manifest)
	}
	for name, size := range map[string]int{"icon-192.png": 192, "icon-512.png": 512, "icon-180.png": 180} {
		cfg, err := png.DecodeConfig(strings.NewReader(readAsset(t, name)))
		if err != nil || cfg.Width != size || cfg.Height != size {
			t.Errorf("%s 应是 %d×%d 的 PNG: %+v %v", name, size, size, cfg, err)
		}
	}
}
