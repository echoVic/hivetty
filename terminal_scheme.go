package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ── 终端配色方案 ──
//
// 配色方案是 iTerm2-Color-Schemes 那一套：背景、前景、光标、选区加 ANSI 16 色。
// 内置的几百套随 terminal 插件编进程序，不依赖用户装没装 Ghostty；
// 用户自己的方案放在 ~/.config/hivetty/themes/，一个文件一套，文件名就是方案名，
// 内容是 Ghostty 主题文件的格式（见 terminal.ParseGhosttyTheme）。
//
// 选了方案后，整个主窗口（侧栏、标签栏、终端、Diff / 文件 / 网页面板）都跟着方案走，
// 界面要用的其余颜色由 paletteFromScheme 从方案里推算；
// 「外观主题」（深色 / 浅色 / 跟随系统）只管设置、新建工作区、命令面板这些弹窗。
// 没选方案时主窗口和弹窗一样跟随外观主题。

// termSchemeFollowLabel 是设置里「不选方案」那一项的文字。
const termSchemeFollowLabel = "跟随外观（Hivetty 默认）"

// loadedScheme 是一个已读入的方案，连同由它推算出的界面配色。
type loadedScheme struct {
	term *terminal.Theme
	pal  themePalette
	ui   *ui.Theme
}

// builtinSchemes 是随程序内置的方案，builtinSchemeNames 是它们排好序的名字。
var builtinSchemes, builtinSchemeNames = loadBuiltinSchemes()

// loadBuiltinSchemes 取出 terminal 插件内置的全部方案。
//
// 插件按名字查方案时总会先看用户的 Ghostty 主题目录（~/.config/ghostty/themes），
// 没有只取内置方案的接口；Hivetty 不该受另一个应用的配置影响，
// 所以在启动时（包初始化阶段，还没有别的 goroutine 读环境变量）
// 把配置目录临时指到一个空目录，取出纯内置的那一份，之后不再经过插件查名字。
func loadBuiltinSchemes() (map[string]*terminal.Theme, []string) {
	if empty, err := os.MkdirTemp("", "hivetty-schemes-"); err == nil {
		defer os.RemoveAll(empty)
		old, had := os.LookupEnv("XDG_CONFIG_HOME")
		os.Setenv("XDG_CONFIG_HOME", empty)
		defer func() {
			if had {
				os.Setenv("XDG_CONFIG_HOME", old)
			} else {
				os.Unsetenv("XDG_CONFIG_HOME")
			}
		}()
	}
	names := terminal.GhosttyThemes()
	schemes := make(map[string]*terminal.Theme, len(names))
	for _, name := range names {
		if th, err := terminal.GhosttyTheme(name); err == nil {
			schemes[name] = th
		}
	}
	names = slices.DeleteFunc(names, func(n string) bool { return schemes[n] == nil })
	return schemes, names
}

// userSchemesDir 是用户放自定义方案的目录：$XDG_CONFIG_HOME/hivetty/themes，
// 没设 XDG_CONFIG_HOME 时是 ~/.config/hivetty/themes。
func userSchemesDir() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "hivetty", "themes")
}

// userSchemeNames 列出用户目录里的方案，按名字排序。
func userSchemeNames() []string {
	dir := userSchemesDir()
	if dir == "" {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return names
}

// findScheme 按名字找方案：用户目录里的优先，其次是内置的。
func findScheme(name string) (*terminal.Theme, error) {
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, fmt.Errorf(tr("配色方案名 %q 不合法"), name)
	}
	if dir := userSchemesDir(); dir != "" {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			th, err := terminal.ParseGhosttyTheme(data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
			}
			return th, nil
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
	}
	if th := builtinSchemes[name]; th != nil {
		return th, nil
	}
	return nil, fmt.Errorf(tr("没有名为 %q 的配色方案"), name)
}

func loadTermScheme(name string) (*loadedScheme, error) {
	th, err := findScheme(name)
	if err != nil {
		return nil, err
	}
	pal := paletteFromScheme(th)
	return &loadedScheme{term: th, pal: pal, ui: uiThemeForPalette(pal)}, nil
}

// setTermScheme 换成名为 name 的方案；空字符串表示跟随外观。
// 方案读不出来时返回错误，原来的方案不变。
func (a *app) setTermScheme(name string) error {
	name = strings.TrimSpace(name)
	var sch *loadedScheme
	if name != "" {
		var err error
		if sch, err = loadTermScheme(name); err != nil {
			return err
		}
	}
	a.termScheme, a.scheme = name, sch
	a.applyTerminalThemeAll()
	if a.win != nil {
		_ = a.win.SetBackgroundColor(a.palette().Bg)
	}
	a.saveLayoutIfChanged()
	return nil
}

// palette 是主窗口的配色：选了终端配色方案就用方案推算出的，否则跟随外观主题。
func (a *app) palette() themePalette {
	if a.scheme != nil {
		return a.scheme.pal
	}
	return a.dialogPalette()
}

// terminalTheme 是所有终端当前该用的颜色。
func (a *app) terminalTheme() *terminal.Theme {
	if a.scheme != nil {
		return a.scheme.term
	}
	return terminalThemeForPalette(paletteFor(a.activeDark))
}

// mainTheme 是主窗口里控件用的主题；dialog 是外观主题对应的那一份。
func (a *app) mainTheme(dialog *ui.Theme) *ui.Theme {
	if a.scheme != nil {
		return a.scheme.ui
	}
	return dialog
}

// ensureTermSchemeOptions 准备设置里的方案列表：「跟随外观」、用户目录里的方案、内置方案。
// 每次打开设置重新读一遍用户目录。
func (a *app) ensureTermSchemeOptions() {
	if len(a.termSchemeOptions) > 0 {
		return
	}
	opts := append([]string{termSchemeFollowLabel}, userSchemeNames()...)
	for _, name := range builtinSchemeNames {
		if !slices.Contains(opts, name) {
			opts = append(opts, name)
		}
	}
	a.termSchemeOptions = opts
}

func termSchemeLabel(name string) string {
	if name == "" {
		return termSchemeFollowLabel
	}
	return name
}

func parseTermSchemeLabel(label string) string {
	if label == termSchemeFollowLabel {
		return ""
	}
	return label
}

// paletteFromScheme 由一个终端配色方案推算出整套界面配色。
//
// 表面和文字的各个层次取背景到前景之间的固定比例（比例照着 Hivetty 自带的深色配色量出来），
// 语义色取 ANSI 里对应的颜色；某个颜色在这个方案里对背景太淡就退回 Hivetty 自带的。
// Agent 的品牌色不属于方案，沿用自带配色。
func paletteFromScheme(th *terminal.Theme) themePalette {
	bg, fg := th.Background, th.Foreground
	dark := 299*int(bg.R)+587*int(bg.G)+114*int(bg.B) < 128*1000
	pal := paletteFor(dark)
	// 往「更亮」和「更暗」两头混色时的目标。
	lift, sink := style.RGB(255, 255, 255), style.RGB(0, 0, 0)
	if !dark {
		lift, sink = sink, lift
	}
	tone := func(t float32) string { return colorHex(bg.Mix(fg, t)) }
	// text 是文字用的层次：有的方案前景本身就淡（比如 Solarized），
	// 按比例取出来会看不清，这时往更深（浅色方案）或更亮（深色方案）推到够 min 为止。
	text := func(t float32, min float64) string {
		c := bg.Mix(fg, t)
		for k := float32(0.1); contrastRatio(c, bg) < min && k <= 1; k += 0.1 {
			c = bg.Mix(fg, t).Mix(lift, k)
		}
		return colorHex(c)
	}
	// ansi 取 ANSI 色里第一个能用的，都不行就用自带配色里的 fallback。
	// 能用指对背景够清楚，而且确实是个彩色：有的方案（比如 Solarized）把亮色那 8 个做成了灰。
	ansi := func(fallback string, idx ...int) style.Color {
		for _, i := range idx {
			c := th.Palette[i]
			if contrastRatio(c, bg) >= 2.5 && int(max(c.R, c.G, c.B))-int(min(c.R, c.G, c.B)) >= 40 {
				return c
			}
		}
		return style.Hex(fallback)
	}

	accent := ansi(pal.Accent, 6, 4, 14, 12)
	warn := ansi(pal.Warn, 3, 11)
	success := ansi(pal.Success, 2, 10)
	danger := ansi(pal.Danger, 1, 9)
	info := ansi(pal.Notify, 4, 12)
	strong := fg.Mix(lift, 0.6)

	pal.Dark = dark
	pal.Bg, pal.TerminalBg = colorHex(bg), colorHex(bg)
	pal.SidebarBg = tone(0.035)
	pal.SurfaceHov = tone(0.07)
	pal.Surface = tone(0.08)
	pal.Border = tone(0.095)
	pal.SurfaceSel = tone(0.12)
	pal.SelBadgeBg = tone(0.17)
	pal.SelTrack = tone(0.19)
	pal.BorderStrong = tone(0.20)

	pal.Text = colorHex(fg)
	pal.TextStrong, pal.SelTitle = colorHex(strong), colorHex(strong)
	pal.TextFaint = text(0.45, 2.2)
	pal.Muted = text(0.62, 3.5)
	pal.Branch = text(0.73, 4)
	pal.SelSub = text(0.76, 4)
	pal.SelBranch = text(0.92, 4.5)

	pal.Accent = colorHex(accent)
	pal.AccentHover = colorHex(accent.Mix(lift, 0.15))
	pal.AccentPress = colorHex(accent.Mix(sink, 0.15))
	pal.AccentText = colorHex(readableOn(accent))
	pal.Honey, pal.Warn = colorHex(warn), colorHex(warn)
	pal.HoneyBg = colorHex(bg.Mix(warn, 0.14))
	pal.Success, pal.DiffAdd = colorHex(success), colorHex(success)
	pal.Danger, pal.DiffDel = colorHex(danger), colorHex(danger)
	pal.Notify, pal.Port = colorHex(info), colorHex(info)
	pal.NotifyBg = colorHex(bg.Mix(info, 0.18))
	pal.NotifyText = colorHex(info.Mix(fg, 0.3))
	pal.NotifyTextSel, pal.PortSel = colorHex(info.Mix(fg, 0.5)), colorHex(info.Mix(fg, 0.5))

	for i, c := range th.Palette {
		pal.ANSI[i] = colorHex(c)
	}
	return pal
}

// readableOn 返回压在 c 这个底色上读得清的文字颜色：偏深或偏浅的同色调，
// 同色调不够清楚时用纯黑或纯白。
func readableOn(c style.Color) style.Color {
	black, white := style.RGB(0, 0, 0), style.RGB(255, 255, 255)
	best := func(x, y style.Color) style.Color {
		if contrastRatio(x, c) >= contrastRatio(y, c) {
			return x
		}
		return y
	}
	if tinted := best(c.Mix(black, 0.85), c.Mix(white, 0.92)); contrastRatio(tinted, c) >= 4.5 {
		return tinted
	}
	return best(black, white)
}

// contrastRatio 是 WCAG 的对比度，1（一样）到 21（黑对白）。
func contrastRatio(a, b style.Color) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func relLuminance(c style.Color) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// colorHex 把颜色写成 themePalette 里用的十六进制字符串（不带透明度）。
func colorHex(c style.Color) string {
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
}
