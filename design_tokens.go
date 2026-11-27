package main

// ── Design Tokens v2 ──
//
// 原则：
//   - 产品界面与侧栏保持温润石墨深灰与中性炭灰层次，把色彩对比留给终端输出与 Diff 抽屉；
//   - 选中行采用中性高对比炭灰实底（Linear / Cursor 风格），品牌薄荷只作为精致小点缀（运行态、光标、焦点、主按钮）；
//   - 品牌蜂蜜只承担“blocked 等待处理”，避免大面积彩色块破坏阅读节奏。
//
// 所有十六进制颜色只允许出现在本文件；其他 Go 文件必须引用这里的语义常量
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
