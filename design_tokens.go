package main

// ── Design Tokens v1 ──
//
// 原则：
//   - 产品界面保持中性黑表面，不把品牌 Ink 的绿调铺进工作区；
//   - 品牌薄荷只承担“动作 / 选中 / 焦点”，品牌蜂蜜只承担“等待你处理”；
//   - 终端 ANSI 与语义状态保留功能色，不被品牌色覆盖。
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
	tkHoneyBg     = "#241D10" // blocked 工作区卡片底

	// 表面（中性黑）
	tkBg           = "#0E1014"
	tkSidebarBg    = "#14161A"
	tkSurface      = "#1A1D24"
	tkSurfaceHov   = "#222630"
	tkSurfaceSel   = "#13292D" // 选中行：薄荷暗底，而非蓝底
	tkBorder       = "#252932"
	tkBorderStrong = "#3A4552"
	tkTerminalBg   = "#0E1014"

	// 文字
	tkText          = "#E6EDF3"
	tkTextStrong    = "#FFFFFF"
	tkMuted         = "#8E96A4"
	tkTextFaint     = "#6E7681"
	tkSelTitle      = "#FFFFFF"
	tkSelSub        = "#CFEFE9" // 选中行副文字（薄荷灰）
	tkSelBranch     = "#D8FBF4" // 选中行分支
	tkBranch        = "#A8B1C0"
	tkPort          = "#60A5FA" // 端口 / 技术信息（info）
	tkPortSel       = "#BAE6FD"
	tkNotifyText    = "#93C5FD"
	tkNotifyTextSel = "#BAE6FD"

	// 状态
	tkWarn     = tkHoney // 兼容旧名：等待 / 阻塞 = 品牌蜂蜜
	tkSuccess  = "#3FB950"
	tkDanger   = "#F85149"
	tkNotify   = "#38BDF8" // info：未读通知
	tkNotifyBg = "#132238"

	// 选中态辅助 / Diff
	tkSelTrack   = "#1B4A45" // 选中行里的进度轨道
	tkSelBadgeBg = "#123B36" // 选中行里的 diff 徽章底
	tkDiffAdd    = "#7EE787" // diff + 文字
	tkDiffDel    = "#FF7B72" // diff − 文字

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
