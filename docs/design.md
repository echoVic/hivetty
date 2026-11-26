# Hivetty 产品 UI 设计语言 v1

> 品牌身份（标记、字标、品牌色）见 [brand.md](brand.md)；本文约束 **App 内部界面**。
> 旧 agentor 时代的 [ui-redesign.md](ui-redesign.md) 已标记为历史规格，不再作为实现依据。

## 1. 原则

1. **中性黑表面**：窗口/侧栏/终端/面板使用 `#0E1014` / `#14161A` / `#1A1D24`，不把品牌 Ink 的绿调铺进工作区。
2. **品牌色只做强调**：薄荷 `#45E3CD` = 动作 / 选中 / 焦点 / 进行中；蜂蜜 `#F7B844` = 等待你处理。
3. **功能色不被品牌覆盖**：成功 `#3FB950`、错误 `#F85149`、通知 `#38BDF8` 保留语义。
4. **技术信息等宽**：分支、路径、端口、agent、Diff 行号用 SF Mono 等宽字体。
5. **深色是产品界面唯一形态**；品牌页的浅色纸面只用于文档与营销。

## 2. Token

所有颜色集中定义在 [design_tokens.go](../design_tokens.go)；其他 Go 文件只引用常量。

### 表面

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkBg` | `#0E1014` | 窗口底 |
| `tkSidebarBg` | `#14161A` | 侧栏、终端标签栏 |
| `tkSurface` | `#1A1D24` | 面板、Diff 抽屉 |
| `tkSurfaceHov` | `#222630` | hover 行 |
| `tkSurfaceSel` | `#13292D` | 选中行：薄荷暗底 |
| `tkBorder` / `tkBorderStrong` | `#252932` / `#3A4552` | 1px 描边 / 强描边 |
| `tkTerminalBg` | `#0E1014` | 终端与代码底 |

### 文字

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkText` | `#E6EDF3` | 正文 |
| `tkMuted` | `#8E96A4` | 次要文字、路径 |
| `tkTextFaint` | `#6E7681` | 微标签、空闲状态点 |
| `tkSelTitle` | `#FFFFFF` | 选中行标题 |
| `tkSelSub` | `#CFEFE9` | 选中行副文字 |
| `tkSelBranch` | `#D8FBF4` | 选中行分支 |
| `tkBranch` | `#A8B1C0` | 普通分支 |
| `tkPort` / `tkPortSel` | `#60A5FA` / `#BAE6FD` | 端口（info） |

### 品牌 / 交互

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkAccent` | `#45E3CD` | 主按钮、选中、焦点、进行中 |
| `tkAccentHover` / `tkAccentPress` | `#5BEDD8` / `#2FC9B4` | 悬停 / 按下 |
| `tkAccentText` | `#052E2B` | 薄荷底上的文字 |
| `tkHoney`（`tkWarn`） | `#F7B844` | blocked / 权限请求 / 等待你处理 |
| `tkHoneyBg` | `#241D10` | blocked 工作区卡片底 |

### 状态 / 领域

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkSuccess` | `#3FB950` | Done、通过、Diff Added 底 |
| `tkDanger` | `#F85149` | Error、打回、Diff Deleted 底 |
| `tkNotify` | `#38BDF8` | 未读通知（info） |
| `tkDiffAdd` / `tkDiffDel` | `#7EE787` / `#FF7B72` | Diff 徽章文字 |
| `tkAgentClaude` | `#E58C4B` | Claude 徽标（外部品牌色） |
| `tkAgentCodex` | `#2DD4BF` | Codex 徽标 |
| `tkAgentOpenCode` | `#B085F5` | OpenCode 徽标 |
| `tkAgentShell` / `tkAgentDemo` | `#7BA7D9` / `#8B98A5` | Shell / Demo 徽标 |

Agent 色是领域例外，只用于 `[agent]` 徽标，不作为通用强调色。

## 3. 状态与选中态

| 状态 | Token | 颜色 |
| --- | --- | --- |
| Working / 进行中 | `tkAccent` | `#45E3CD` |
| Done / 已完成 | `tkSuccess` | `#3FB950` |
| Blocked / Waiting for you | `tkHoney` | `#F7B844` |
| Error / 失败 | `tkDanger` | `#F85149` |
| Idle / Exited | `tkMuted` | `#8E96A4` |
| Unread / 未读 | `tkNotify` | `#38BDF8` |

- **选中行**：`tkSurfaceSel` 暗底 + 2px `tkAccent` 左条；标题 `tkSelTitle`，副文字 `tkSelSub`，分支 `tkSelBranch`。
- **blocked 行**：`tkHoneyBg` 暗底 + 2px `tkHoney` 左条；状态文字用蜂蜜。
- **unread 行**：`tkNotifyBg` 底 + `tkNotify` 1.5px 描边，与选中态区分。
- **终端标签点**：Working 薄荷、Done 绿、Blocked 蜂蜜、Error 红、Idle/Exited 灰。
- 蓝色只用于 info（未读、端口、通知），**不再用于选中**。

## 4. 圆角 / 字号 / 间距

- 圆角：`radiusXs 4` / `radiusSm 6` / `radiusMd 8` / `radiusLg 10`；卡片 8，控件 6，小徽章 4，面板 10。进度条等 1–2px 微元素除外。
- 字号：`fontSizeMicro 10` / `Caption 11` / `Body 12` / `Emphasis 13` / `Title 16`；状态点、角标等 7–9px 属于图形尺度例外，不算正文层级。
- 间距 4 基：4 / 8 / 12 / 16；控件高 22 / 24 / 26 / 28 / 32。

## 5. 禁止

- 不在 `design_tokens.go` 之外写 `#RRGGBB`；`TestNoRawColors` 会失败。
- 不用蓝色做选中、hover 或主按钮。
- 不用品牌薄荷/蜂蜜铺大面积底色；选中底只用 `tkSurfaceSel`。
- 不把品牌 Ink `#0A0F14` 当作产品窗口底色。
- 不把按钮、卡片、面板的圆角写成 5/7/9 之类的中间值。

## 6. 验证

```sh
go test -run 'TestNoRawColors|TestStateColorSemantics|TestBrandMarkSVG' .
go tool mygo build -skip-dmg
```

桌面端以真实 Hivetty 窗口截图做回归：侧栏选中、blocked 卡片、Diff 抽屉、终端标签点四处必须与状态矩阵一致。
