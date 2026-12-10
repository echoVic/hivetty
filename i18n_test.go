package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/echoVic/hivetty/engine"
	"github.com/egoist/mygo/ui"
)

// useEnglish 让这个测试在英文界面下运行，结束后恢复原来的界面语言。
func useEnglish(t *testing.T) {
	t.Helper()
	previous := currentLang()
	setUILang("en")
	t.Cleanup(func() { setUILang(previous) })
}

// trSources 找出代码里所有以字面量调用翻译函数的原文。
func trSources(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, i := range translatedArgs(path, c.Fun) {
				if i >= len(c.Args) {
					continue
				}
				lit, ok := c.Args[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: %v", fset.Position(lit.Pos()), err)
				}
				if _, seen := out[s]; !seen {
					out[s] = fset.Position(lit.Pos()).String()
				}
			}
			return true
		})
	}
	return out
}

// translatedArgs includes helpers that translate their label and tooltip arguments.
func translatedArgs(path string, fn ast.Expr) []int {
	switch f := fn.(type) {
	case *ast.SelectorExpr:
		switch f.Sel.Name {
		case "localeText":
			return []int{0}
		case "formCloseButton":
			return []int{1, 2}
		case "terminalPaneIcon":
			return []int{5, 6}
		case "diffIconButton":
			return []int{5, 6}
		}
	case *ast.Ident:
		switch f.Name {
		case "tr", "trf":
			return []int{0}
		case "text":
			if path == "font.go" {
				return []int{0} // Alias for a.localeText.
			}
		case "button":
			if path == "main.go" {
				return []int{2, 3}
			}
			if path == "diff_drawer.go" {
				return []int{1, 2, 3}
			}
		case "reviewAction":
			if path == "diff_drawer.go" {
				return []int{2}
			}
		case "nav":
			if path == "web_preview.go" {
				return []int{2, 3}
			}
		case "pair":
			if path == "remote_settings.go" {
				return []int{1}
			}
		}
	}
	return nil
}

var formatVerbRE = regexp.MustCompile(`%(?:\[(\d+)\])?[-+# 0]*\d*(?:\.\d+)?([a-zA-Z%])`)

// formatVerbs 列出格式串里每个参数位置用的动词，按位置排序，用来比较原文和译文。
func formatVerbs(s string) []string {
	var out []string
	next := 0
	for _, m := range formatVerbRE.FindAllStringSubmatch(s, -1) {
		if m[2] == "%" {
			continue
		}
		if m[1] != "" {
			next, _ = strconv.Atoi(m[1])
		} else {
			next++
		}
		out = append(out, strconv.Itoa(next)+m[2])
	}
	sort.Strings(out)
	return out
}

func TestEveryUIStringHasEnglish(t *testing.T) {
	sources := trSources(t)
	if len(sources) < 400 {
		t.Fatalf("只找到 %d 条界面翻译原文，扫描可能出了问题", len(sources))
	}
	// 定义成常量、显示时用 tr(常量) 翻译的那几条。
	viaConst := []string{fontOptionAuto, fontOptionSystemMono, termSchemeFollowLabel, remoteLANWarning}

	var missing []string
	for zh, pos := range sources {
		if _, ok := enMessages[zh]; !ok {
			missing = append(missing, pos+": "+strconv.Quote(zh))
		}
	}
	for _, zh := range viaConst {
		if _, ok := enMessages[zh]; !ok {
			missing = append(missing, "常量: "+strconv.Quote(zh))
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("这些界面文字还没有英文译文，请补到 i18n_en.go：\n%s", strings.Join(missing, "\n"))
	}

	var stale, verbs, cjk []string
	for zh, en := range enMessages {
		if _, used := sources[zh]; !used && !slices.Contains(viaConst, zh) {
			stale = append(stale, strconv.Quote(zh))
		}
		if !slices.Equal(formatVerbs(zh), formatVerbs(en)) {
			verbs = append(verbs, strconv.Quote(zh)+" → "+strconv.Quote(en))
		}
		if strings.IndexFunc(en, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
			cjk = append(cjk, strconv.Quote(en))
		}
	}
	sort.Strings(stale)
	sort.Strings(verbs)
	if len(stale) > 0 {
		t.Errorf("i18n_en.go 里这些原文代码里已经没有了，请删掉：\n%s", strings.Join(stale, "\n"))
	}
	if len(verbs) > 0 {
		t.Errorf("这些译文的格式动词和原文对不上：\n%s", strings.Join(verbs, "\n"))
	}
	if len(cjk) > 0 {
		t.Errorf("这些英文译文里还有中文：\n%s", strings.Join(cjk, "\n"))
	}
}

func TestTrFollowsUILanguage(t *testing.T) {
	if got := tr("新建工作区"); got != "新建工作区" {
		t.Fatalf("中文界面下 tr 应原样返回，实际 %q", got)
	}
	useEnglish(t)
	if got := tr("新建工作区"); got != "New workspace" {
		t.Fatalf("英文界面下 tr = %q", got)
	}
	if got := trf("已创建工作区：%s", "demo"); got != "Workspace created: demo" {
		t.Fatalf("trf = %q", got)
	}
	if got := tr("JetBrains Mono"); got != "JetBrains Mono" {
		t.Fatalf("没有译文的文字应原样返回，实际 %q", got)
	}
	// 下拉框里选中的是显示出来的英文，解析前要能还原成原文。
	if got := untr(tr(fontOptionAuto)); got != fontOptionAuto {
		t.Fatalf("untr 应把译文还原成原文，实际 %q", got)
	}
	if untr("JetBrains Mono") != "JetBrains Mono" {
		t.Fatalf("不是译文的文字 untr 应原样返回")
	}
	for tag, want := range map[string]string{"": langZH, "zh-Hans": langZH, "zh-Hant-TW": langZH, "zh": langZH, "en": langEN, "en-US": langEN, "ja": langEN, "de-DE": langEN} {
		if got := langForTag(tag); got != want {
			t.Errorf("langForTag(%q) = %q, want %q", tag, got, want)
		}
	}
}

// hanTexts 返回界面上还带中文的文字。
func hanTexts(tt *ui.Tester, allow ...string) []string {
	var out []string
	for _, s := range tt.Texts() {
		if slices.Contains(allow, s) {
			continue
		}
		if strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
			out = append(out, s)
		}
	}
	return out
}

// 英文界面下，主窗口和各个弹窗里不应再出现中文（语言选项本身除外）。
func TestEnglishUIHasNoChineseLeft(t *testing.T) {
	useEnglish(t)
	if os.Getenv("XDG_CONFIG_HOME") == "" {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	}
	a := newTestWorkbench()
	for i := range a.workspaces {
		a.workspaces[i].StateReason.Detail = "等待输入"    // daemon 发来的固定说明，界面显示时翻译
		a.workspaces[i].Name = "ws-" + strconv.Itoa(i) // 工作区名字是用户起的，同样不在范围内
	}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	allow := []string{"语言 / Language", "中文"}

	check := func(screen string) {
		t.Helper()
		a.publish()
		tt.Frame()
		if left := hanTexts(tt, allow...); len(left) > 0 {
			t.Errorf("%s 还有没翻译的文字：%q", screen, left)
		}
	}
	check("主窗口")
	if !tt.HasText("Diff") {
		t.Fatalf("主窗口没渲染出来: %q", tt.Texts())
	}

	a.openFontModal()
	check("设置 · 字体与排版")
	if !tt.HasText("Typography settings") || !tt.HasText("Terminal color scheme") {
		t.Fatalf("设置页应显示英文，实际: %q", tt.Texts())
	}
	a.settingsTab = 1
	check("设置 · Agent 接入")
	a.settingsTab = 2
	check("设置 · 远程访问")
	a.fontOpen = false

	a.openCreate()
	check("新建工作区弹窗")
	a.createOpen = false

	a.openCommandPalette()
	check("命令面板")
	a.paletteOpen = false

	a.openRenameCurrent()
	check("重命名弹窗")
	a.renameOpen = false

	a.setDaemonInfo(clientHealthOutdated())
	a.daemonUpgradeOpen = true
	check("daemon 升级弹窗")
}

func TestLanguageSettingSwitchesUI(t *testing.T) {
	previous := currentLang()
	setUILang("zh-Hans")
	t.Cleanup(func() { setUILang(previous) })
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	a.openFontModal()
	a.publish()
	tt.Frame()
	if !tt.HasText("语言 / Language") || !tt.HasText("字体与排版设置") {
		t.Fatalf("设置里应有语言选项，文本: %q", tt.Texts())
	}
	if err := tt.Click("English"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.languageIndex() != 2 || !tt.HasText("Typography settings") || tt.HasText("字体与排版设置") {
		t.Fatalf("选 English 后界面应变成英文，文本: %q", tt.Texts())
	}
	if err := tt.Click("中文"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.languageIndex() != 1 || !tt.HasText("字体与排版设置") {
		t.Fatalf("选中文后界面应变回中文，文本: %q", tt.Texts())
	}
}

func TestDaemonPhrasesAreTranslatedForDisplay(t *testing.T) {
	if got := trDaemon("等待输入"); got != "等待输入" {
		t.Fatalf("中文界面下应原样显示，实际 %q", got)
	}
	useEnglish(t)
	for in, want := range map[string]string{
		"等待输入":           "waiting for input",
		"运行中: npm test":  "running: npm test",
		"疑似等待权限确认":       "probably waiting for a permission decision",
		"重命名为 fix-login": "renamed to fix-login",
		"需要写权限":          "需要写权限", // Agent 自己报的说明，不在固定用语里，原样显示
		"":               "",
	} {
		if got := trDaemon(in); got != want {
			t.Errorf("trDaemon(%q) = %q, want %q", in, got, want)
		}
	}
}

// daemon 返回的错误按界面语言显示；界面每个请求都告诉 daemon 当前语言（daemon 写进终端的提示据此选语言）。
func TestDaemonErrorsShowInUILanguage(t *testing.T) {
	var langs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		langs = append(langs, r.Header.Get(engine.UILanguageHeader))
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad_request","message":"重启主终端: 启动终端: pty: argv 为空"}`))
	}))
	defer srv.Close()
	c := newGUIClient(srv.URL)

	_, err := c.RenameWorkspace("w1", "x")
	if got := trErr(err); got != "重启主终端: 启动终端: pty: argv 为空" {
		t.Fatalf("中文界面下应原样显示，实际 %q", got)
	}
	useEnglish(t)
	_, err = c.RenameWorkspace("w1", "x")
	if got, want := trErr(err), "Restarting the main terminal: Starting the terminal: pty: argv is empty"; got != want {
		t.Fatalf("trErr = %q, want %q", got, want)
	}
	if !slices.Equal(langs, []string{"zh", "en"}) {
		t.Fatalf("请求头里的界面语言 = %q", langs)
	}

	a := newTestWorkbench()
	a.notifyErr(tr("重命名失败"), err)
	a.notifyErr(tr("重命名失败"), errors.New("工作区 w9 已合并"))
	if n := len(a.pendingToasts); n != 2 {
		t.Fatalf("应有 2 条提示，实际 %d", n)
	}
	if got := a.pendingToasts[1].Title + " / " + a.pendingToasts[1].Description; got != "Rename failed / Workspace w9 is already merged" {
		t.Fatalf("提示 = %q", got)
	}
	if trErr(nil) != "" {
		t.Fatalf("trErr(nil) 应为空")
	}
}

// 归档被脏 Worktree 拒绝时，弹窗里转述的 daemon 原话也要按界面语言显示。
func TestDirtyArchiveDetailShowsInUILanguage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"dirty_worktree","message":"engine: worktree /tmp/wt-1 有 2 个未提交改动（a.txt, new.txt），请先在终端里提交或丢弃","files":["a.txt","new.txt"]}`))
	}))
	defer srv.Close()
	useEnglish(t)
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-2", "agent", "waiting\n")
	a.skipDial = false
	a.cli = newGUIClient(srv.URL)

	a.archiveWorkspaceWithFeedback("s-2", true)
	deadline := time.Now().Add(5 * time.Second)
	for !a.dirtyArchiveOpen && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		a.runPendingUpdates()
	}
	if !a.dirtyArchiveOpen {
		t.Fatalf("应弹出脏 Worktree 弹窗")
	}
	if !strings.Contains(a.dirtyArchiveMsg, "engine: worktree /tmp/wt-1 has 2 uncommitted changes (a.txt, new.txt)") {
		t.Fatalf("弹窗里的 daemon 原话没有翻译：%q", a.dirtyArchiveMsg)
	}
	// 工作区名是用户起的（测试里是中文），不翻译；daemon 的原话不能再有中文。
	if strings.Contains(a.dirtyArchiveMsg, "未提交改动") {
		t.Fatalf("英文界面的弹窗里还有 daemon 的中文原话：%q", a.dirtyArchiveMsg)
	}
}

// 更新窗口和「检查更新…」菜单项不钉死语言：两种语言的文字都给更新插件，由它按应用当前语言选。
func TestUpdaterHasBothLanguages(t *testing.T) {
	opts := updaterOptions()
	if opts.Language != "" {
		t.Fatalf("更新插件的语言应跟随应用，实际钉在 %q", opts.Language)
	}
	zh, en := opts.Strings["zh-Hans"], opts.Strings["en"]
	if zh.MenuItem != "检查更新…" || en.MenuItem != "Check for updates…" {
		t.Fatalf("菜单项：中文 %q，英文 %q", zh.MenuItem, en.MenuItem)
	}
	zv, ev := reflect.ValueOf(zh), reflect.ValueOf(en)
	for i := 0; i < ev.NumField(); i++ {
		name := ev.Type().Field(i).Name
		z, e := zv.Field(i).String(), ev.Field(i).String()
		if z == "" || e == "" {
			t.Errorf("%s 没有文字（中文 %q，英文 %q）", name, z, e)
		}
		if regexp.MustCompile(`\p{Han}`).MatchString(e) {
			t.Errorf("英文的 %s 里还有中文：%q", name, e)
		}
	}
}
