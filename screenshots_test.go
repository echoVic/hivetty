package main

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

// 生成主页和 README 用的产品截图：真实界面代码 + 一套演示数据，由 ui.Tester 直接画成图，
// 不开窗口，也不碰正在用的 daemon 和 ~。平时跳过，要出图时：
//
//	HIVETTY_SCREENSHOTS=/tmp/shots go test -run TestProductScreenshots .
//
// 每个画面出 4 张：<名字>[-dark][-en].png，2 倍分辨率。

const shotScale = 2

type shotScene struct {
	name string
	w, h float32 // 窗口大小，单位是点
	crop image.Rectangle
	open func(t *testing.T, d *shotDemo)
}

var shotScenes = []shotScene{
	{name: "hero", w: 1360, h: 840},
	{name: "diff", w: 1360, h: 840, open: openShotDiff},
	{name: "review", w: 1360, h: 840, open: openShotReview},
	{name: "notify", w: 1360, h: 840, crop: image.Rect(0, 0, 630, 340), open: openShotNotify},
	{name: "palette", w: 1000, h: 760, crop: image.Rect(210, 135, 790, 625), open: openShotPalette},
	{name: "worktree", w: 1000, h: 760, crop: image.Rect(145, 115, 855, 655), open: openShotWorktree},
}

func TestProductScreenshots(t *testing.T) {
	out := os.Getenv("HIVETTY_SCREENSHOTS")
	if out == "" {
		t.Skip("设 HIVETTY_SCREENSHOTS=<目录> 才出图")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// 终端库按 ~ 找缓存，要赶在换掉 HOME 之前载入，否则会重新下载。
	warm, err := terminal.New(terminal.Options{Conn: &daemonConn{closed: make(chan struct{})}})
	if err != nil {
		t.Fatal(err)
	}
	warm.Close()
	for _, lang := range []string{langZH, langEN} {
		for _, dark := range []bool{false, true} {
			for _, sc := range shotScenes {
				name := sc.name
				if dark {
					name += "-dark"
				}
				if lang == langEN {
					name += "-en"
				}
				t.Run(name, func(t *testing.T) {
					previous := currentLang()
					setUILang(lang)
					t.Cleanup(func() { setUILang(previous) })
					d := newShotDemo(t, sc, lang == langEN, dark)
					if sc.open != nil {
						sc.open(t, d)
					}
					d.tt.Advance(1200 * time.Millisecond)
					writeShot(t, filepath.Join(out, name+".png"), d.tt.Image(), sc.crop)
				})
			}
		}
	}
}

type shotDemo struct {
	a    *app
	tt   *ui.Tester
	en   bool
	home string
	repo string
}

func (d *shotDemo) l(zh, en string) string {
	if d.en {
		return en
	}
	return zh
}

func (d *shotDemo) wait(t *testing.T, what string) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); !d.tt.HasText(what); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("没有等到 %q: %q", what, d.tt.Texts())
		}
		d.tt.Frame()
	}
}

func newShotDemo(t *testing.T, sc shotScene, en, dark bool) *shotDemo {
	t.Helper()
	// 换掉 HOME，截图里的路径就是 ~/work/…，也读不到真实的 ~/.ssh/config。
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	d := &shotDemo{en: en, home: home, repo: filepath.Join(home, "work", "shop")}
	d.a = d.workbench(dark)

	d.term(t, "w-pay", "agent", dark, d.claudeOutput())
	d.term(t, "w-pay", "dev", dark, d.devOutput())
	d.term(t, "w-pay", "tests", dark, d.testOutput())
	su := d.a.workspaceViewState(d.a.findWorkspace("w-pay"))
	if sc.name != "diff" && sc.name != "review" { // Diff 自己会在右边分出一栏
		left := su.focusedPaneID
		su.splitLeaf(su.splitLeaf(left, splitHorizontal, "dev"), splitVertical, "tests")
		su.findLeafByTID("agent").tabs = []string{"agent"}
		su.focusedPaneID = left
	}

	locale := "zh-Hans"
	if en {
		locale = "en"
	}
	d.tt = ui.NewTesterWith(d.a.view, sc.w, sc.h, ui.TesterOptions{Dark: dark, ReduceMotion: true})
	d.tt.SetScale(shotScale)
	d.tt.SetTitleBar(ui.TitleBar{Height: titleBarHeight, Left: 70, Bottom: 26})
	d.tt.SetLocale(locale)
	d.tt.Frame()
	return d
}

func (d *shotDemo) workbench(dark bool) *app {
	a := newTestWorkbench()
	a.homeDir, a.repoDir = d.home, d.repo
	a.leftSize = 270
	a.sidebarGrouped = true
	a.themeMode, a.activeDark = themeModeLight, dark
	if dark {
		a.themeMode = themeModeDark
	}
	a.agents = nil
	for _, name := range []string{"claude", "codex", "gemini", "opencode", "shell"} {
		a.agents = append(a.agents, client.Agent{Name: name, Bin: name, Available: true})
	}

	add, del := 0, 0
	files := d.diffFiles()
	for _, f := range files {
		add, del = add+f.Add, del+f.Del
	}
	work := func(name string) string { return filepath.Join(d.home, "work", name) }
	agent := func(name, state string) client.WorkspaceTerminal {
		return client.WorkspaceTerminal{ID: "agent", Role: "agent", Title: name, Alive: true, AgentState: state}
	}
	login := agent("codex", "blocked")
	login.StateReason = client.StateReason{Source: "hook", Detail: "等待权限确认: Bash", Subject: "pnpm db:migrate --dry-run"}

	a.workspaces = []client.Workspace{
		{
			ID: "w-pay", Name: d.l("新增支付回调", "Add payment webhook"), Kind: "worktree", RepoRoot: d.repo,
			Dir: work("shop-webhook"), Branch: "feat/webhook", BaseBranch: "main", Dirty: true, Ahead: 3,
			DiffAdd: add, DiffDel: del, DiffFiles: len(files), Ports: []int{5173}, Agent: "claude", Alive: true, AgentState: "working",
			StatusText: d.l("正在补接入说明", "writing the docs"),
			Terminals: []client.WorkspaceTerminal{
				agent("claude", "working"),
				{ID: "dev", Role: client.TerminalRoleDev, Title: "pnpm dev", Alive: true, DevID: "dev", URL: "http://localhost:5173/"},
				{ID: "tests", Role: "shell", Title: "tests", Alive: true},
			},
		},
		{
			ID: "w-login", Name: d.l("修复登录超时", "Fix login timeout"), Kind: "worktree", RepoRoot: d.repo,
			Dir: work("shop-login"), Branch: "feat/login-timeout", BaseBranch: "main", Dirty: true, Ahead: 1, Behind: 2,
			DiffAdd: 38, DiffDel: 9, DiffFiles: 3, Agent: "codex", Alive: true, AgentState: "blocked", StatusKind: "permission",
			StateReason: login.StateReason, UnreadCount: 1, Terminals: []client.WorkspaceTerminal{login},
		},
		{
			ID: "w-shop", Name: "shop", Kind: "local", RepoRoot: d.repo, Dir: d.repo, Branch: "main", Agent: "shell", Alive: true, AgentState: "idle",
			Terminals: []client.WorkspaceTerminal{{ID: "agent", Role: "agent", Title: "shell", Alive: true}},
		},
		{
			ID: "w-docs", Name: d.l("文档站改版", "Docs redesign"), Kind: "worktree", RepoRoot: work("docs-site"),
			Dir: work("docs-redesign"), Branch: "feat/redesign", BaseBranch: "main", Ahead: 5, Agent: "claude", Alive: true, AgentState: "done",
			StatusText: d.l("首页和导航改好了", "home and nav are ready"), ReviewState: "approved",
			Terminals: []client.WorkspaceTerminal{agent("claude", "done")},
		},
		{
			ID: "w-ssh", Name: d.l("压测支付接口", "Load-test payments"), Kind: "ssh", SSHHost: "devbox", RemoteDir: "~/shop",
			Branch: "main", Agent: "claude", Alive: true, AgentState: "working", StatusText: d.l("第 3 轮，共 5 轮", "round 3 of 5"),
			Terminals: []client.WorkspaceTerminal{agent("claude", "working")},
		},
	}
	a.selID = "w-pay"
	a.workspaceTabs = map[string]workspaceTabState{
		"w-pay": {Pinned: true, Color: "blue"}, "w-docs": {Color: "purple"}, "w-ssh": {Color: "gold"},
	}
	a.prMap = map[string]*client.PRStatus{
		"w-pay":  {Number: 42, URL: "https://github.com/example/shop/pull/42", State: "OPEN"},
		"w-docs": {Number: 18, URL: "https://github.com/example/docs-site/pull/18", State: "OPEN"},
	}
	a.diffMap["w-pay"] = &client.Diff{TaskID: "w-pay", Branch: "feat/webhook", BaseBranch: "main", Files: files, Add: add, Del: del}

	at := time.Date(2026, 12, 23, 10, 21, 0, 0, time.Local)
	a.notifyHistory = []notifyRecord{
		{ID: "n1", WID: "w-login", TID: "agent", Workspace: d.l("修复登录超时", "Fix login timeout"), Title: "Codex",
			Body: d.l("等待权限确认: Bash", "waiting for permission: Bash"), At: at.Add(5 * time.Minute)},
		{ID: "n2", WID: "w-docs", TID: "agent", Workspace: d.l("文档站改版", "Docs redesign"), Title: "Claude",
			Body: d.l("首页和导航改好了", "Home and nav are ready"), At: at, Read: true},
	}
	return a
}

func (d *shotDemo) term(t *testing.T, sid, tid string, dark bool, text string) {
	t.Helper()
	term, err := terminal.New(terminal.Options{
		Conn: &daemonConn{closed: make(chan struct{})}, Font: terminal.Font{Size: 13},
		Theme: parallelTerminalThemeFor(dark), Keybinds: workbenchTerminalKeybinds(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	term.Feed([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	d.a.termViews[termKey(sid, tid)] = &termEntry{key: termKey(sid, tid), sid: sid, tid: tid, term: term}
}

const (
	sgrBold  = "\x1b[1m"
	sgrDim   = "\x1b[2m"
	sgrGreen = "\x1b[32m"
	sgrCyan  = "\x1b[36m"
	sgrOff   = "\x1b[0m"
)

func (d *shotDemo) claudeOutput() string {
	tool := func(name, arg, note string) string {
		s := sgrGreen + "● " + sgrOff + sgrBold + name + sgrOff + " " + arg
		if note != "" {
			s += " " + sgrDim + note + sgrOff
		}
		return s + "\n"
	}
	files := d.diffFiles()
	lines := func(i int) string { return fmt.Sprintf("(+%d)", files[i].Add) }
	ok := func(s string) string { return "  " + sgrGreen + "✓" + sgrOff + " " + s + "\n" }
	return sgrBold + "Claude Code" + sgrOff + sgrDim + " · ~/work/shop-webhook (feat/webhook)" + sgrOff + "\n\n" +
		sgrCyan + "> " + sgrOff + d.l("给支付回调加上验签，补好单测", "Verify payment webhooks, with tests") + "\n\n" +
		tool("Read", "src/routes.ts, src/payments/client.ts", "") +
		tool("Write", files[0].Path, lines(0)) +
		tool("Write", files[1].Path, lines(1)) +
		tool("Edit", files[3].Path, lines(3)) +
		tool("Bash", "pnpm test payments", "") +
		ok("accepts a valid signature") +
		ok("rejects a tampered body") +
		ok("rejects events older than five minutes") + "\n" +
		sgrGreen + "● " + sgrOff + d.l("验签已经接到 /webhooks/payment，测试都过了。", "The check now guards /webhooks/payment and all tests pass.") + "\n" +
		"  " + d.l("接下来把接入说明写进 README。", "Next I'll add setup notes to the README.") + "\n\n" +
		sgrCyan + "✳ " + d.l("正在写 README.md…", "Editing README.md…") + sgrOff + "\n\n" +
		sgrCyan + "> " + sgrOff
}

// fixOutput 是作者收到第一轮意见以后的样子。
func (d *shotDemo) fixOutput() string {
	tool := func(name, arg string) string {
		return sgrGreen + "● " + sgrOff + sgrBold + name + sgrOff + " " + arg + "\n"
	}
	return sgrBold + "Claude Code" + sgrOff + sgrDim + " · ~/work/shop-webhook (feat/webhook)" + sgrOff + "\n\n" +
		sgrGreen + "● " + sgrOff + d.l("验签已经接到 /webhooks/payment，测试都过了。", "The check now guards /webhooks/payment and all tests pass.") + "\n\n" +
		sgrCyan + "> " + sgrOff + d.l("[hivetty 审查意见] Codex 审查了你的改动\n  （第 1 轮，最多 3 轮），认为下面这些必须改。\n  逐条核实：说得对的就改；说得不对的不要改。",
		"[hivetty review] Codex reviewed your changes\n  (round 1 of at most 3) and thinks the following\n  must be fixed. Check each one.") + "\n\n" +
		"  1. src/payments/webhook.ts:14\n  2. src/routes.ts:17\n\n" +
		sgrGreen + "● " + sgrOff + d.l("两条都成立，我来改。", "Both are right. Fixing them now.") + "\n\n" +
		tool("Read", "src/payments/webhook.ts, src/routes.ts") +
		tool("Edit", "src/payments/webhook.ts") + "\n" +
		sgrCyan + "✳ " + d.l("正在改 src/routes.ts…", "Editing src/routes.ts…") + sgrOff + "\n\n" +
		sgrCyan + "> " + sgrOff
}

func (d *shotDemo) devOutput() string {
	hmr := func(at, file string) string {
		return sgrDim + at + sgrOff + " " + sgrCyan + "[vite]" + sgrOff + " " + sgrGreen + "hmr update " + sgrOff + sgrDim + file + sgrOff + "\n"
	}
	return sgrDim + "> shop@1.8.0 dev\n> vite" + sgrOff + "\n\n" +
		"  " + sgrGreen + sgrBold + "VITE" + sgrOff + sgrGreen + " v7.1.2" + sgrOff + "  " + sgrDim + "ready in" + sgrOff + " 312 ms\n\n" +
		"  " + sgrGreen + "➜" + sgrOff + "  " + sgrBold + "Local" + sgrOff + ":   " + sgrCyan + "http://localhost:5173/" + sgrOff + "\n" +
		"  " + sgrDim + "➜  Network: use --host to expose" + sgrOff + "\n\n" +
		hmr("10:18:04", "/src/pages/Checkout.tsx") +
		hmr("10:19:37", "/src/pages/Checkout.tsx") +
		hmr("10:22:51", "/src/pages/Orders.tsx")
}

func (d *shotDemo) testOutput() string {
	ok := func(s string) string { return "   " + sgrGreen + "✓" + sgrOff + " " + s + "\n" }
	prompt := sgrGreen + "➜" + sgrOff + "  " + sgrCyan + "shop-webhook" + sgrOff + " "
	return prompt + "pnpm test payments\n\n" +
		" " + sgrGreen + "✓" + sgrOff + " src/payments/webhook.test.ts " + sgrDim + "(3 tests)" + sgrOff + "\n" +
		ok("accepts a valid signature") + ok("rejects a tampered body") + ok("rejects events older than five minutes") + "\n" +
		sgrDim + " Test Files  " + sgrOff + sgrGreen + "1 passed" + sgrOff + sgrDim + " (1)" + sgrOff + "\n" +
		sgrDim + "      Tests  " + sgrOff + sgrGreen + "3 passed" + sgrOff + sgrDim + " (3)" + sgrOff + "\n\n" + prompt
}

// diffFiles 是演示用的改动，增删行数从正文里数出来，和界面上别处的数字对得上。
func (d *shotDemo) diffFiles() []client.DiffFile {
	mk := func(path, header, body string) client.DiffFile {
		f := client.DiffFile{Path: path, Content: fmt.Sprintf("diff --git a/%s b/%s\n%s\n%s", path, path, header, strings.TrimSuffix(body, "\n"))}
		for _, line := range strings.Split(body, "\n") {
			switch {
			case strings.HasPrefix(line, "+"):
				f.Add++
			case strings.HasPrefix(line, "-"):
				f.Del++
			}
		}
		return f
	}
	created := func(path, src string) client.DiffFile {
		src = strings.TrimSuffix(src, "\n")
		body := "+" + strings.ReplaceAll(src, "\n", "\n+")
		return mk(path, fmt.Sprintf("new file mode 100644\nindex 0000000..3f1c9ae\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@", path, strings.Count(body, "\n")+1), body)
	}
	changed := func(path, hunk, body string) client.DiffFile {
		return mk(path, fmt.Sprintf("index 8d1f0c2..b7e4a19 100644\n--- a/%s\n+++ b/%s\n%s", path, path, hunk), body)
	}
	return []client.DiffFile{
		created("src/payments/webhook.ts", `import { createHmac, timingSafeEqual } from "node:crypto";

const MAX_AGE_MS = 5 * 60 * 1000;

export class WebhookError extends Error {}

`+d.l("/** 验证支付回调：先看时间，再比签名。 */", "/** Verifies a payment webhook: age first, then signature. */")+`
export function verifyWebhook(
  body: string,
  signature: string,
  sentAt: number,
  secret: string,
): void {
  if (Date.now() - sentAt > MAX_AGE_MS) {
    throw new WebhookError("webhook is too old");
  }
  const expected = createHmac("sha256", secret)
    .update(sentAt + "." + body)
    .digest();
  const actual = Buffer.from(signature, "hex");
  if (
    actual.length !== expected.length ||
    !timingSafeEqual(actual, expected)
  ) {
    throw new WebhookError("invalid signature");
  }
}
`),
		created("src/payments/webhook.test.ts", `import { expect, test } from "vitest";
import { sign } from "./testing";
import { verifyWebhook } from "./webhook";

const secret = "test-secret";

test("accepts a valid signature", () => {
  const now = Date.now();
  verifyWebhook("{}", sign("{}", now, secret), now, secret);
});

test("rejects a tampered body", () => {
  const now = Date.now();
  const sig = sign("{}", now, secret);
  expect(() => verifyWebhook("[]", sig, now, secret)).toThrow("invalid");
});

test("rejects events older than five minutes", () => {
  const old = Date.now() - 6 * 60 * 1000;
  const sig = sign("{}", old, secret);
  expect(() => verifyWebhook("{}", sig, old, secret)).toThrow("too old");
});
`),
		changed("README.md", "@@ -31,3 +31,7 @@ pnpm dev", ` ## Payments

+Set `+"`PAYMENT_WEBHOOK_SECRET`"+` before you start the server.
+Requests to `+"`/webhooks/payment`"+` without a valid signature
+get a 401.
+
 ## Deploy
`),
		changed("src/routes.ts", "@@ -12,6 +13,14 @@ export const app = new Hono();", ` app.get("/orders/:id", showOrder);

-app.post("/webhooks/payment", async (c) => {
-  const event = await c.req.json();
+app.post("/webhooks/payment", async (c) => {
+  const body = await c.req.text();
+  verifyWebhook(
+    body,
+    c.req.header("x-signature") ?? "",
+    Number(c.req.header("x-sent-at")),
+    env.PAYMENT_WEBHOOK_SECRET,
+  );
+  const event = JSON.parse(body);
   await applyPayment(event);
   return c.body(null, 204);
 });
`),
	}
}

func openShotDiff(t *testing.T, d *shotDemo) {
	a, tt := d.a, d.tt
	a.openDiffTab("w-pay")
	a.publish()
	tt.Frame()
	pd := a.diffStates["w-pay\x00src/payments/webhook.ts"]
	if pd == nil || pd.state == nil {
		t.Fatal("没有打开 webhook.ts 的 Diff")
	}
	pd.state.OnGutterButton(editor.DiffLineRange{Side: editor.DiffNew, Start: 2, End: 2})
	tt.Frame()
	tt.Type(d.l("五分钟写成配置项吧，沙盒环境会重放旧回调", "Make this configurable: the sandbox replays old events"))
	if err := tt.Click(d.l("保存", "Save")); err != nil {
		t.Fatal(err)
	}
	a.comments["w-pay"] = append(a.comments["w-pay"], &diffComment{ID: "shot-2", File: "src/routes.ts", Side: editor.DiffNew, FileLine: 20,
		Body: d.l("验签失败要返回 401，别抛 500", "Return 401 when the check fails, not 500")})
	a.publish()
	tt.Frame()
}

// openShotReview 是审查循环进行到一半：Codex 审完第一轮，Claude 正在改，意见挂在对应的行上。
func openShotReview(t *testing.T, d *shotDemo) {
	a, tt := d.a, d.tt
	d.term(t, "w-pay", "agent", a.activeDark, d.fixOutput())
	at := time.Date(2026, 12, 31, 10, 21, 0, 0, time.Local)
	ws := a.findWorkspace("w-pay")
	ws.Terminals = append(ws.Terminals[:1:1], client.WorkspaceTerminal{ID: "review", Role: "agent", Title: d.l("审查 · Codex", "Review · Codex"), Alive: true, DetectedAgent: "codex", AgentState: "done"})
	ws.Ports, ws.StatusText = nil, ""
	ws.ReviewLoop = &client.ReviewLoop{ID: "review-1", Author: "claude", Reviewer: "codex", ReviewerTID: "review", Round: 1, MaxRounds: 3, Phase: client.LoopFixing, StartedAt: at,
		Rounds: []client.ReviewRound{{N: 1, At: at, Findings: []client.ReviewFinding{
			{Severity: client.SeverityMust, File: "src/payments/webhook.ts", Line: 14, Body: d.l(
				"请求没带 x-sent-at 时，sentAt 是 NaN，这个比较永远不成立，过期检查就被绕过了。先确认它是有效数字。",
				"Without an x-sent-at header, sentAt is NaN and this comparison is never true, so the age check is skipped. Check that it is a valid number first.")},
			{Severity: client.SeverityMust, File: "src/routes.ts", Line: 17, Body: d.l(
				"WebhookError 没有人接，验签失败会返回 500，README 里写的是 401。",
				"Nothing catches WebhookError, so a failed check returns 500, while the README says 401.")},
			{Severity: client.SeveritySuggest, File: "src/payments/webhook.test.ts", Line: 18, Body: d.l(
				"补一个没带时间的测试。", "Add a test for a missing timestamp.")},
		}}}}
	d.term(t, "w-pay", "review", a.activeDark, "")
	a.reviewDiffSeen = map[string]string{"w-pay": "review-1/1"} // 演示数据就是审查时的代码，不用重新采集
	a.openDiffTab("w-pay")
	a.publish()
	tt.Frame()
	if err := tt.Click("src/payments/webhook.ts:14"); err != nil { // 滚到这条意见挂着的那一行
		t.Fatal(err)
	}
}

func openShotNotify(t *testing.T, d *shotDemo) {
	if err := d.tt.Click("🔔 1"); err != nil {
		t.Fatal(err)
	}
}

func openShotPalette(t *testing.T, d *shotDemo) {
	d.tt.Key(ui.Cmd, ui.KeyP)
	if !d.a.paletteOpen {
		t.Fatal("没有打开命令面板")
	}
}

func openShotWorktree(t *testing.T, d *shotDemo) {
	seed := filepath.Join(d.home, "seed")
	if err := os.MkdirAll(filepath.Dir(d.repo), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, d.home, "init", "-q", "-b", "main", seed)
	gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, d.home, "clone", "-q", seed, d.repo)
	gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "more")
	gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "more")
	d.a.fetchForBase = func(ctx context.Context, dir, branch string) (string, error) {
		return engine.FetchForBase(ctx, dir, branch)
	}
	d.a.workspaces[0].Dir = "~/work/shop" // 弹窗默认填当前工作区的目录
	d.tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	d.wait(t, d.l("main 比 origin/main 落后 2 个提交", "main is behind origin/main by 2 commit(s)"))
	d.tt.Type(d.l("订单导出", "Export orders"))
	d.a.update(func() {
		d.a.fPrompt = d.l("订单列表加一个导出 CSV 的按钮，导出当前筛选的结果。", "Add a button to the order list that exports the filtered rows as CSV.")
	})
	d.tt.Frame()
}

// writeShot 补上系统画的红黄绿三个按钮，再按 crop（单位是点）裁剪保存。
func writeShot(t *testing.T, path string, src image.Image, crop image.Rectangle) {
	t.Helper()
	img := image.NewRGBA(src.Bounds())
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
	for i, c := range []color.RGBA{{0xff, 0x5f, 0x57, 0xff}, {0xfe, 0xbc, 0x2e, 0xff}, {0x28, 0xc8, 0x40, 0xff}} {
		drawDisc(img, float64(20+20*i)*shotScale, 19*shotScale, 6*shotScale, c)
	}
	var out image.Image = img
	if !crop.Empty() {
		out = img.SubImage(image.Rect(crop.Min.X*shotScale, crop.Min.Y*shotScale, crop.Max.X*shotScale, crop.Max.Y*shotScale))
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, out); err != nil {
		t.Fatal(err)
	}
}

func drawDisc(img *image.RGBA, cx, cy, r float64, c color.RGBA) {
	const sub = 4 // 每个像素取 4×4 个点做抗锯齿
	for y := int(cy - r - 1); y <= int(cy+r+1); y++ {
		for x := int(cx - r - 1); x <= int(cx+r+1); x++ {
			hit := 0
			for i := range sub * sub {
				dx := float64(x) + (float64(i%sub)+0.5)/sub - cx
				dy := float64(y) + (float64(i/sub)+0.5)/sub - cy
				if dx*dx+dy*dy <= r*r {
					hit++
				}
			}
			if hit == 0 {
				continue
			}
			bg, k := img.RGBAAt(x, y), float64(hit)/(sub*sub)
			mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-k) + float64(b)*k + 0.5) }
			img.SetRGBA(x, y, color.RGBA{mix(bg.R, c.R), mix(bg.G, c.G), mix(bg.B, c.B), 0xff})
		}
	}
}
