package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 让测试只看到随应用内置的方案，不受开发机上 ~/.config 里的主题文件影响。
// 返回这次测试用的配置目录。
func isolateGhosttyThemes(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	return dir
}

func mustScheme(t *testing.T, name string) *terminal.Theme {
	t.Helper()
	th, err := findScheme(name)
	if err != nil {
		t.Fatalf("内置方案 %q 读不出来: %v", name, err)
	}
	return th
}

func writeTheme(t *testing.T, dir, name, bg string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "background = " + bg + "\nforeground = e0e0e0\npalette = 1=#ff5555\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 自定义方案只从 Hivetty 自己的目录读；另一个应用（Ghostty）的主题目录不该影响 Hivetty。
func TestUserSchemesComeFromHivettyDirOnly(t *testing.T) {
	cfg := isolateGhosttyThemes(t)
	writeTheme(t, filepath.Join(cfg, "hivetty", "themes"), "My Night", "101820")
	writeTheme(t, filepath.Join(cfg, "hivetty", "themes"), "Dracula", "000001")
	writeTheme(t, filepath.Join(cfg, "ghostty", "themes"), "Ghostty Only", "202020")
	writeTheme(t, filepath.Join(cfg, "ghostty", "themes"), "Nord", "000002")

	a := newTestWorkbench()
	a.ensureTermSchemeOptions()
	opts := a.termSchemeOptions
	if len(opts) < 3 || opts[0] != termSchemeFollowLabel || opts[1] != "Dracula" || opts[2] != "My Night" {
		t.Fatalf("列表应以「跟随外观」和用户目录里的方案开头，实际开头 %q", opts[:min(len(opts), 4)])
	}
	if slices.Contains(opts, "Ghostty Only") {
		t.Fatalf("Ghostty 主题目录里的文件不应出现在列表里")
	}
	if n := len(slices.DeleteFunc(slices.Clone(opts), func(s string) bool { return s != "Dracula" })); n != 1 {
		t.Fatalf("和内置方案同名的自定义方案只应列一次，实际 %d 次", n)
	}

	if err := a.setTermScheme("My Night"); err != nil {
		t.Fatal(err)
	}
	if got := a.palette().TerminalBg; got != "#101820" {
		t.Fatalf("自定义方案的背景 = %s", got)
	}
	// 同名时用户目录里的优先。
	if err := a.setTermScheme("Dracula"); err != nil {
		t.Fatal(err)
	}
	if got := a.palette().TerminalBg; got != "#000001" {
		t.Fatalf("用户目录里的 Dracula 应盖过内置的，背景 = %s", got)
	}
	// Ghostty 目录里的同名文件不影响内置方案。
	if err := a.setTermScheme("Nord"); err != nil {
		t.Fatal(err)
	}
	if got := a.palette().TerminalBg; got == "#000002" {
		t.Fatalf("内置的 Nord 被 Ghostty 主题目录里的同名文件盖掉了")
	}
	if err := a.setTermScheme("Ghostty Only"); err == nil {
		t.Fatalf("只存在于 Ghostty 主题目录的方案不应能选中")
	}
	if err := a.setTermScheme("../ghostty/themes/Ghostty Only"); err == nil {
		t.Fatalf("带路径的方案名应被拒绝")
	}
}

func TestPaletteFromSchemeTakesSchemeColors(t *testing.T) {
	isolateGhosttyThemes(t)
	cases := []struct {
		name string
		dark bool
	}{
		{"Dracula", true},
		{"Catppuccin Mocha", true},
		{"iTerm2 Solarized Light", false},
		{"GitHub Light Default", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			th := mustScheme(t, tc.name)
			pal := paletteFromScheme(th)
			if pal.Dark != tc.dark {
				t.Fatalf("Dark = %v, want %v", pal.Dark, tc.dark)
			}
			if pal.TerminalBg != colorHex(th.Background) || pal.Bg != colorHex(th.Background) {
				t.Errorf("背景应取方案背景 %s，实际 Bg=%s TerminalBg=%s", colorHex(th.Background), pal.Bg, pal.TerminalBg)
			}
			if pal.Text != colorHex(th.Foreground) {
				t.Errorf("文字应取方案前景 %s，实际 %s", colorHex(th.Foreground), pal.Text)
			}
			for i, c := range th.Palette {
				if pal.ANSI[i] != colorHex(c) {
					t.Errorf("ANSI[%d] = %s, want %s", i, pal.ANSI[i], colorHex(c))
				}
			}
			if pal.SidebarBg == pal.Bg {
				t.Errorf("侧栏底色应和终端背景有区分，都是 %s", pal.Bg)
			}
			// 语义色取的是方案自己的颜色，终端里本来也是这么显示的，要求放宽一些；
			// 次要文字是推算出来的，要读得清。
			for label, hex := range map[string]string{
				"Accent": pal.Accent, "Warn": pal.Warn, "Success": pal.Success,
				"Danger": pal.Danger, "Notify": pal.Notify,
			} {
				c := style.Hex(hex)
				if r := contrastRatio(c, th.Background); r < 2.5 {
					t.Errorf("%s %s 对背景 %s 的对比度只有 %.2f", label, hex, pal.Bg, r)
				}
				if int(max(c.R, c.G, c.B))-int(min(c.R, c.G, c.B)) < 40 {
					t.Errorf("%s %s 是灰色，状态颜色应当是彩色", label, hex)
				}
			}
			if r := contrastRatio(style.Hex(pal.Muted), th.Background); r < 3.5 {
				t.Errorf("次要文字 %s 对背景 %s 的对比度只有 %.2f", pal.Muted, pal.Bg, r)
			}
			if r := contrastRatio(style.Hex(pal.AccentText), style.Hex(pal.Accent)); r < 4.5 {
				t.Errorf("强调色 %s 上的文字 %s 对比度只有 %.2f", pal.Accent, pal.AccentText, r)
			}
		})
	}
}

func TestTermSchemeDrivesMainWindowNotDialogs(t *testing.T) {
	isolateGhosttyThemes(t)
	a := newTestWorkbench()
	a.themeMode = themeModeDark
	a.activeDark = true

	if a.palette() != darkPalette || a.terminalTheme().Background != style.Hex(darkPalette.TerminalBg) {
		t.Fatalf("没选方案时主窗口应跟随外观")
	}

	if err := a.setTermScheme("Dracula"); err != nil {
		t.Fatal(err)
	}
	dracula := mustScheme(t, "Dracula")
	if got := a.terminalTheme(); got.Background != dracula.Background || got.Palette != dracula.Palette {
		t.Fatalf("终端应使用 Dracula 的颜色，实际背景 %v", got.Background)
	}
	if a.palette().SidebarBg == darkPalette.SidebarBg || a.palette().TerminalBg != colorHex(dracula.Background) {
		t.Fatalf("主窗口配色应来自 Dracula，实际 %+v", a.palette())
	}
	if a.dialogPalette() != darkPalette {
		t.Fatalf("弹窗配色应仍是外观主题的深色")
	}

	// 外观切到浅色：弹窗变浅，主窗口还是 Dracula。
	a.setThemeMode(themeModeLight)
	if a.dialogPalette() != lightPalette {
		t.Fatalf("外观切浅色后弹窗应为浅色")
	}
	if !a.palette().Dark || a.terminalTheme().Background != dracula.Background {
		t.Fatalf("外观切浅色不应改动终端配色方案")
	}

	// 改回跟随外观。
	if err := a.setTermScheme(""); err != nil {
		t.Fatal(err)
	}
	if a.palette() != lightPalette || a.terminalTheme().Background != style.Hex(lightPalette.TerminalBg) {
		t.Fatalf("取消方案后主窗口应回到外观主题的浅色")
	}
}

func TestSetTermSchemeRejectsUnknownName(t *testing.T) {
	isolateGhosttyThemes(t)
	a := newTestWorkbench()
	if err := a.setTermScheme("Dracula"); err != nil {
		t.Fatal(err)
	}
	if err := a.setTermScheme("没有这个方案"); err == nil {
		t.Fatalf("不存在的方案应报错")
	}
	if a.termScheme != "Dracula" || a.palette().TerminalBg != colorHex(mustScheme(t, "Dracula").Background) {
		t.Fatalf("报错后应保持原来的方案，实际 %q", a.termScheme)
	}
}

func TestTermSchemePersists(t *testing.T) {
	isolateGhosttyThemes(t)
	layoutPath := filepath.Join(t.TempDir(), "layout.json")

	a := newTestWorkbench()
	a.layoutPath = layoutPath
	if err := a.setTermScheme("Catppuccin Mocha"); err != nil {
		t.Fatal(err)
	}

	b := newTestWorkbench()
	b.layoutPath = layoutPath
	b.loadLayoutState()
	if b.termScheme != "Catppuccin Mocha" {
		t.Fatalf("重启后 termScheme = %q", b.termScheme)
	}
	if b.terminalTheme().Background != mustScheme(t, "Catppuccin Mocha").Background {
		t.Fatalf("重启后终端没有用回保存的方案")
	}

	// 保存的方案后来找不到了（比如自定义主题文件被删）：退回跟随外观。
	if err := a.setTermScheme("Dracula"); err != nil {
		t.Fatal(err)
	}
	a.termScheme = "已经删掉的方案"
	a.saveLayoutIfChanged()
	c := newTestWorkbench()
	c.layoutPath = layoutPath
	c.loadLayoutState()
	if c.termScheme != "" || c.palette() != paletteFor(c.activeDark) {
		t.Fatalf("方案找不到时应退回跟随外观，实际 %q", c.termScheme)
	}
}

func TestTermSchemeSettingAndRender(t *testing.T) {
	isolateGhosttyThemes(t)
	a := newTestWorkbench()
	attachFakeTerm(t, a, "s-1", "agent", "scheme ok\n")
	tt := ui.NewTester(a.view, 1100, 700)

	// 在设置里打开方案下拉框，输入筛选，点选 Dracula。
	a.openFontModal()
	a.publish()
	tt.Frame()
	label, ok := tt.Find("终端配色方案")
	if !ok {
		t.Fatalf("设置里应有终端配色方案，文本: %q", tt.Texts())
	}
	if len(a.termSchemeOptions) < 100 || a.termSchemeOptions[0] != termSchemeFollowLabel {
		t.Fatalf("方案列表应以「跟随外观」开头并包含内置方案，实际 %d 项", len(a.termSchemeOptions))
	}
	tt.ClickAt(ui.Point{X: label.X + 60, Y: label.Y + label.H + 18})
	tt.Type("drac")
	if err := tt.Click("Dracula"); err != nil {
		t.Fatalf("筛选后点选 Dracula 失败: %v", err)
	}
	if a.termScheme != "Dracula" {
		t.Fatalf("点选后 termScheme = %q", a.termScheme)
	}
	if !tt.HasText("完成") {
		t.Fatalf("设置内容变长后底部的「完成」仍应可见")
	}

	// 关掉设置：侧栏左边缘（卡片左侧的留白）应是由方案推算出的侧栏底色。
	a.fontOpen = false
	a.publish()
	tt.Frame()
	want := style.Hex(a.palette().SidebarBg)
	got := tt.Image().RGBAAt(3, 400)
	if got.R != want.R || got.G != want.G || got.B != want.B {
		t.Fatalf("侧栏底色 = #%02X%02X%02X, want %s", got.R, got.G, got.B, a.palette().SidebarBg)
	}
}
