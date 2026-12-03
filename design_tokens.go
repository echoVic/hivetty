package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// ── Design Tokens v2 + Dark / Light 调色板 ──
//
// 原则：
//   - 产品界面与侧栏保持温润石墨深灰 / 清爽浅灰 Neutral 层次，把色彩对比留给终端输出与 Diff 抽屉；
//   - 选中行采用中性高对比炭灰/柔和石板实底（Linear / Cursor 风格），品牌薄荷只作为精致小点缀；
//   - 品牌蜂蜜只承担“blocked 等待处理”，避免大面积彩色块破坏阅读节奏。
//
// 所有十六进制颜色只允许出现在本文件；其他 Go 文件必须引用这里的语义常量或 themePalette 字段
// （design_tokens_test.go 中的 TestNoRawColors 会扫描并阻止颜色重新散落）。
const (
	// 品牌
	tkAccent      = "#45E3CD" // 品牌薄荷：动作、选中、焦点、Diff
	tkAccentHover = "#5BEDD8"
	tkAccentPress = "#2FC9B4"
	tkAccentText  = "#052E2B" // 薄荷底上的文字
	tkHoney       = "#F7B844" // 品牌蜂蜜：等待、权限请求、需要你处理
	tkHoneyBg     = "#332B1A" // blocked 工作区卡片底

	// 表面（温润石墨深灰，对齐 Ghostty / macOS 原生质感）
	tkBg           = "#1C1D22"
	tkSidebarBg    = "#232429"
	tkSurface      = "#2C2E36"
	tkSurfaceHov   = "#2A2C34"
	tkSurfaceSel   = "#343742" // 选中行：线性克制的抬升炭灰实底
	tkBorder       = "#2F313A"
	tkBorderStrong = "#454957"
	tkTerminalBg   = "#1C1D22"

	// 文字
	tkText          = "#E5E7EE"
	tkTextStrong    = "#FFFFFF"
	tkMuted         = "#9094A0"
	tkTextFaint     = "#6B6F7B"
	tkSelTitle      = "#FFFFFF"
	tkSelSub        = "#B4B9C7" // 选中行副文字（中性银灰）
	tkSelBranch     = "#D5D9E4" // 选中行分支
	tkBranch        = "#AEB3C0"
	tkPort          = "#60A5FA" // 端口 / 技术信息（info）
	tkPortSel       = "#BAE6FD"
	tkNotifyText    = "#93C5FD"
	tkNotifyTextSel = "#BAE6FD"

	// 状态
	tkWarn     = tkHoney // 兼容旧名：等待 / 阻塞 = 品牌蜂蜜
	tkSuccess  = "#3FB950"
	tkDanger   = "#F85149"
	tkNotify   = "#38BDF8" // info：未读通知
	tkNotifyBg = "#1F3047"

	// 选中态辅助 / Diff
	tkSelTrack   = "#434756" // 选中行细描边与进度轨道
	tkSelBadgeBg = "#3E4250" // 选中行里的 diff 徽章底
	tkDiffAdd    = "#7EE787" // diff + 文字
	tkDiffDel    = "#FF7B72" // diff − 文字

	// 终端 ANSI 16 色（面向 #1C1D22 校准的 Ghostty 风格柔和鲜明调色盘）
	tkAnsi0  = "#2A2C34"
	tkAnsi1  = "#E06C75"
	tkAnsi2  = "#69C98E"
	tkAnsi3  = "#E5C07B"
	tkAnsi4  = "#6CB2F7"
	tkAnsi5  = "#C678DD"
	tkAnsi6  = "#56B6C2"
	tkAnsi7  = "#D7DAE3"
	tkAnsi8  = "#636877"
	tkAnsi9  = "#F07F88"
	tkAnsi10 = "#8FD9A8"
	tkAnsi11 = "#F2D08B"
	tkAnsi12 = "#82C2FF"
	tkAnsi13 = "#D792EC"
	tkAnsi14 = "#6CD0DC"
	tkAnsi15 = "#F5F7FA"

	// Agent 领域色：外部品牌色，不作为通用强调色
	tkAgentClaude   = "#E58C4B"
	tkAgentCodex    = "#2DD4BF"
	tkAgentOpenCode = "#B085F5"
	tkAgentShell    = "#7BA7D9"
	tkAgentDemo     = "#8B98A5"
	tkAgentDefault  = "#7BA7D9"

	// 浅色主题调色板（仅定义在 design_tokens.go）
	ltAccent      = "#0D9488"
	ltAccentHover = "#0F766E"
	ltAccentPress = "#115E59"
	ltAccentText  = "#FFFFFF"
	ltHoney       = "#D97706"
	ltHoneyBg     = "#FEF3C7"

	ltBg           = "#F7F8FA"
	ltSidebarBg    = "#EFEFF3"
	ltSurface      = "#FFFFFF"
	ltSurfaceHov   = "#E6E8EE"
	ltSurfaceSel   = "#E1E7F0"
	ltBorder       = "#DCDFE6"
	ltBorderStrong = "#C4C9D4"
	ltTerminalBg   = "#FFFFFF"

	ltText          = "#1A1D24"
	ltTextStrong    = "#0D0F14"
	ltMuted         = "#5E6472"
	ltTextFaint     = "#8B919E"
	ltSelTitle      = "#111318"
	ltSelSub        = "#4A505E"
	ltSelBranch     = "#262A34"
	ltBranch        = "#4B5260"
	ltPort          = "#2563EB"
	ltPortSel       = "#1D4ED8"
	ltNotifyText    = "#0369A1"
	ltNotifyTextSel = "#0C4A6E"

	ltSuccess  = "#16A34A"
	ltDanger   = "#DC2626"
	ltNotify   = "#0284C7"
	ltNotifyBg = "#E0F2FE"

	ltSelTrack   = "#C6CDDB"
	ltSelBadgeBg = "#D5DCE8"
	ltDiffAdd    = "#15803D"
	ltDiffDel    = "#DC2626"

	ltAnsi0  = "#24292F"
	ltAnsi1  = "#CF222E"
	ltAnsi2  = "#116329"
	ltAnsi3  = "#9A6700"
	ltAnsi4  = "#0969DA"
	ltAnsi5  = "#8250DF"
	ltAnsi6  = "#1B7C83"
	ltAnsi7  = "#6E7781"
	ltAnsi8  = "#57606A"
	ltAnsi9  = "#A40E26"
	ltAnsi10 = "#1A7F37"
	ltAnsi11 = "#BF8700"
	ltAnsi12 = "#218BFF"
	ltAnsi13 = "#A475F9"
	ltAnsi14 = "#3192AA"
	ltAnsi15 = "#1F2328"

	ltAgentClaude   = "#C2591B"
	ltAgentCodex    = "#0D9488"
	ltAgentOpenCode = "#7C3AED"
	ltAgentShell    = "#2563EB"
	ltAgentDefault  = "#2563EB"

	// 几何 / 字号阶梯
	radiusXs float32 = 4
	radiusSm float32 = 6
	radiusMd float32 = 8
	radiusLg float32 = 10

	fontSizeMicro    float32 = 10
	fontSizeCaption  float32 = 11
	fontSizeBody     float32 = 12
	fontSizeEmphasis float32 = 13
	fontSizeTitle    float32 = 16
)

const (
	themeModeDark   = "dark"
	themeModeLight  = "light"
	themeModeSystem = "system"
)

type themePalette struct {
	Dark          bool
	Accent        string
	AccentHover   string
	AccentPress   string
	AccentText    string
	Honey         string
	HoneyBg       string
	Bg            string
	SidebarBg     string
	Surface       string
	SurfaceHov    string
	SurfaceSel    string
	Border        string
	BorderStrong  string
	TerminalBg    string
	Text          string
	TextStrong    string
	Muted         string
	TextFaint     string
	SelTitle      string
	SelSub        string
	SelBranch     string
	Branch        string
	Port          string
	PortSel       string
	NotifyText    string
	NotifyTextSel string
	Warn          string
	Success       string
	Danger        string
	Notify        string
	NotifyBg      string
	SelTrack      string
	SelBadgeBg    string
	DiffAdd       string
	DiffDel       string
	AgentClaude   string
	AgentCodex    string
	AgentOpenCode string
	AgentShell    string
	AgentDefault  string
	ANSI          [16]string
}

var darkPalette = themePalette{
	Dark:          true,
	Accent:        tkAccent,
	AccentHover:   tkAccentHover,
	AccentPress:   tkAccentPress,
	AccentText:    tkAccentText,
	Honey:         tkHoney,
	HoneyBg:       tkHoneyBg,
	Bg:            tkBg,
	SidebarBg:     tkSidebarBg,
	Surface:       tkSurface,
	SurfaceHov:    tkSurfaceHov,
	SurfaceSel:    tkSurfaceSel,
	Border:        tkBorder,
	BorderStrong:  tkBorderStrong,
	TerminalBg:    tkTerminalBg,
	Text:          tkText,
	TextStrong:    tkTextStrong,
	Muted:         tkMuted,
	TextFaint:     tkTextFaint,
	SelTitle:      tkSelTitle,
	SelSub:        tkSelSub,
	SelBranch:     tkSelBranch,
	Branch:        tkBranch,
	Port:          tkPort,
	PortSel:       tkPortSel,
	NotifyText:    tkNotifyText,
	NotifyTextSel: tkNotifyTextSel,
	Warn:          tkWarn,
	Success:       tkSuccess,
	Danger:        tkDanger,
	Notify:        tkNotify,
	NotifyBg:      tkNotifyBg,
	SelTrack:      tkSelTrack,
	SelBadgeBg:    tkSelBadgeBg,
	DiffAdd:       tkDiffAdd,
	DiffDel:       tkDiffDel,
	AgentClaude:   tkAgentClaude,
	AgentCodex:    tkAgentCodex,
	AgentOpenCode: tkAgentOpenCode,
	AgentShell:    tkAgentShell,
	AgentDefault:  tkAgentDefault,
	ANSI: [16]string{
		tkAnsi0, tkAnsi1, tkAnsi2, tkAnsi3, tkAnsi4, tkAnsi5, tkAnsi6, tkAnsi7,
		tkAnsi8, tkAnsi9, tkAnsi10, tkAnsi11, tkAnsi12, tkAnsi13, tkAnsi14, tkAnsi15,
	},
}

var lightPalette = themePalette{
	Dark:          false,
	Accent:        ltAccent,
	AccentHover:   ltAccentHover,
	AccentPress:   ltAccentPress,
	AccentText:    ltAccentText,
	Honey:         ltHoney,
	HoneyBg:       ltHoneyBg,
	Bg:            ltBg,
	SidebarBg:     ltSidebarBg,
	Surface:       ltSurface,
	SurfaceHov:    ltSurfaceHov,
	SurfaceSel:    ltSurfaceSel,
	Border:        ltBorder,
	BorderStrong:  ltBorderStrong,
	TerminalBg:    ltTerminalBg,
	Text:          ltText,
	TextStrong:    ltTextStrong,
	Muted:         ltMuted,
	TextFaint:     ltTextFaint,
	SelTitle:      ltSelTitle,
	SelSub:        ltSelSub,
	SelBranch:     ltSelBranch,
	Branch:        ltBranch,
	Port:          ltPort,
	PortSel:       ltPortSel,
	NotifyText:    ltNotifyText,
	NotifyTextSel: ltNotifyTextSel,
	Warn:          ltHoney,
	Success:       ltSuccess,
	Danger:        ltDanger,
	Notify:        ltNotify,
	NotifyBg:      ltNotifyBg,
	SelTrack:      ltSelTrack,
	SelBadgeBg:    ltSelBadgeBg,
	DiffAdd:       ltDiffAdd,
	DiffDel:       ltDiffDel,
	AgentClaude:   ltAgentClaude,
	AgentCodex:    ltAgentCodex,
	AgentOpenCode: ltAgentOpenCode,
	AgentShell:    ltAgentShell,
	AgentDefault:  ltAgentDefault,
	ANSI: [16]string{
		ltAnsi0, ltAnsi1, ltAnsi2, ltAnsi3, ltAnsi4, ltAnsi5, ltAnsi6, ltAnsi7,
		ltAnsi8, ltAnsi9, ltAnsi10, ltAnsi11, ltAnsi12, ltAnsi13, ltAnsi14, ltAnsi15,
	},
}

func paletteFor(dark bool) themePalette {
	if dark {
		return darkPalette
	}
	return lightPalette
}

func normalizeThemeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case themeModeLight:
		return themeModeLight
	case themeModeSystem:
		return themeModeSystem
	default:
		return themeModeDark
	}
}

func themeSourceFor(mode string) mygo.ThemeSource {
	switch normalizeThemeMode(mode) {
	case themeModeLight:
		return mygo.ThemeLight
	case themeModeSystem:
		return mygo.ThemeSystem
	default:
		return mygo.ThemeDark
	}
}

func parallelThemeFor(dark bool) *ui.Theme {
	return uiThemeForPalette(paletteFor(dark))
}

// uiThemeForPalette 把一套配色变成控件用的主题。
func uiThemeForPalette(pal themePalette) *ui.Theme {
	var t *ui.Theme
	if pal.Dark {
		t = ui.DarkTheme()
	} else {
		t = ui.LightTheme()
	}
	t.Dark = pal.Dark
	t.Background = ui.Hex(pal.Bg)
	t.Surface = ui.Hex(pal.Surface)
	t.SurfaceHover = ui.Hex(pal.SurfaceHov)
	t.SurfacePressed = ui.Hex(pal.Border)
	t.Border = ui.Hex(pal.Border)
	t.Text = ui.Hex(pal.Text)
	t.TextMuted = ui.Hex(pal.Muted)
	t.Accent = ui.Hex(pal.Accent)
	t.AccentHover = ui.Hex(pal.AccentHover)
	t.AccentPressed = ui.Hex(pal.AccentPress)
	t.AccentText = ui.Hex(pal.AccentText)
	t.Danger = ui.Hex(pal.Danger)
	t.Warning = ui.Hex(pal.Warn)
	t.Success = ui.Hex(pal.Success)
	t.Selection = ui.Hex(pal.Accent).Alpha(0.16)
	t.Focus = ui.Hex(pal.Accent)
	t.Radius = radiusMd
	t.FontSize = fontSizeEmphasis
	return t
}

func parallelTerminalThemeFor(dark bool) *terminal.Theme {
	return terminalThemeForPalette(paletteFor(dark))
}

// terminalThemeForPalette 是 Hivetty 自带配色下终端用的颜色。
func terminalThemeForPalette(pal themePalette) *terminal.Theme {
	tt := terminal.DarkTheme()
	if !pal.Dark {
		tt = terminal.LightTheme()
	}
	tt.Background = ui.Hex(pal.TerminalBg)
	tt.Foreground = ui.Hex(pal.Text)
	tt.Cursor = ui.Hex(pal.Accent)
	tt.CursorText = ui.Hex(pal.AccentText)
	tt.Selection = ui.Hex(pal.Accent).Alpha(0.24)
	for i := range pal.ANSI {
		tt.Palette[i] = ui.Hex(pal.ANSI[i])
	}
	return tt
}

func stateColorFor(pal themePalette, st string) ui.Color {
	switch st {
	case "working":
		return ui.Hex(pal.Accent)
	case "blocked":
		return ui.Hex(pal.Warn)
	case "done":
		return ui.Hex(pal.Success)
	case "error":
		return ui.Hex(pal.Danger)
	default:
		return ui.Hex(pal.Muted)
	}
}

func agentStateMetaFor(pal themePalette, st, kind string, progress *int) (sym, label string, col ui.Color) {
	switch st {
	case "blocked":
		col = ui.Hex(pal.Warn)
		switch kind {
		case "permission":
			return "🔐", "Permission", col
		case "question":
			return "❓", "Question", col
		case "auth":
			return "🔑", "Auth", col
		default:
			return "⏳", "Waiting", col
		}
	case "error":
		return "✕", "Error", ui.Hex(pal.Danger)
	case "working":
		col = ui.Hex(pal.Accent)
		if progress != nil {
			return "✳", fmt.Sprintf("Working %d%%", *progress), col
		}
		return "✳", "Working", col
	case "done":
		return "✓", "Done", ui.Hex(pal.Success)
	case "exited":
		return "○", "Exited", ui.Hex(pal.Muted)
	default:
		return "●", "Idle", ui.Hex(pal.Muted)
	}
}

func agentBadgeColorFor(pal themePalette, name string) ui.Color {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "claude":
		return ui.Hex(pal.AgentClaude)
	case "codex":
		return ui.Hex(pal.AgentCodex)
	case "opencode":
		return ui.Hex(pal.AgentOpenCode)
	case "shell":
		return ui.Hex(pal.AgentShell)
	default:
		return ui.Hex(pal.AgentDefault)
	}
}

func reviewMiniFor(pal themePalette, v string) (string, ui.Color) {
	switch v {
	case "approved":
		return "✔", ui.Hex(pal.Success)
	case "rejected":
		return "✘", ui.Hex(pal.Danger)
	case "merged":
		return "⇥", ui.Hex(pal.Text)
	default:
		return "", ui.Hex(pal.Muted)
	}
}
