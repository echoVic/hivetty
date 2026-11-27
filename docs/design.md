# Hivetty 产品 UI 设计语言 v2

> 品牌身份（标记、字标、品牌色）见 [brand.md](brand.md)；本文约束 **App 内部界面**。
> 旧 agentor 时代的 [ui-redesign.md](ui-redesign.md) 已标记为历史规格，不再作为实现依据。

## 1. 原则

1. **温润石墨深灰表面**：窗口/侧栏/终端/面板采用 Ghostty / macOS 原生石墨深灰（`#1C1D22` / `#232429` / `#2C2E36`），对比柔和且有层级。
2. **中性高对比选中态 + 品牌色极简点缀**：侧栏选中与激活 Tab 采用中性抬升炭灰实底（`#343742` + 细描边 `#434756`）；品牌薄荷 `#45E3CD` 仅保留给小面积重点（`Working` 状态、光标、活跃 Tab 点、主按钮），蜂蜜 `#F7B844` 仅用于 `blocked`。
3. **单色克制侧栏**：`[agent]` 徽标、状态摘要、分支名、端口号与侧栏 Diff 计数使用中性灰/白；Diff 红绿对比仅留在 Diff 抽屉内展示；未读通知只保留右上角蓝点与中性文本，不用大块蓝底/蓝框。
4. **终端内容独占色彩舞台**：通过 `tkAnsi0`–`tkAnsi15` 为终端输出定制 Ghostty 风格 16 色盘，结合系统默认 `SF Mono / Menlo` + `PingFang SC`（`13 pt`、`LineHeight: 1.06`、默认开启 macOS `Thicken`）保持中英文清晰厚实。

## 2. Token

所有颜色集中定义在 [design_tokens.go](../design_tokens.go)；其他 Go 文件只引用常量（`design_tokens_test.go` 中的 `TestNoRawColors` 强制拦截散落色值）。

### 表面

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkBg` / `tkTerminalBg` | `#1C1D22` | 窗口底、终端与代码底 |
| `tkSidebarBg` | `#232429` | 侧栏、终端标签栏 |
| `tkSurface` | `#2C2E36` | 面板、弹窗、Diff 抽屉 |
| `tkSurfaceHov` | `#2A2C34` | hover 行 |
| `tkSurfaceSel` | `#343742` | 选中工作区、激活终端 Tab（抬升炭灰实底） |
| `tkSelTrack` | `#434756` | 选中卡片 `1px` 细描边与进度条轨道 |
| `tkBorder` / `tkBorderStrong` | `#2F313A` / `#454957` | `1px` 描边 / 强描边 |

### 文字

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkText` / `tkTextStrong` | `#E5E7EE` / `#FFFFFF` | 正文 / 强强调文字 |
| `tkMuted` / `tkTextFaint` | `#9094A0` / `#6B6F7B` | 次要文字、路径、微标签 |
| `tkSelTitle` | `#FFFFFF` | 选中行主标题与非告警状态字 |
| `tkSelSub` | `#B4B9C7` | 选中行副文字、港口/通知/Diff 中性计数 |
| `tkBranch` / `tkSelBranch` | `#AEB3C0` / `#D5D9E4` | 普通分支 / 选中行分支 |

### 品牌 / 语义状态

| Token | 值 | 用途 |
| --- | --- | --- |
| `tkAccent` | `#45E3CD` | `Working` 状态、光标、焦点、主按钮 |
| `tkAccentHover` / `tkAccentPress` | `#5BEDD8` / `#2FC9B4` | 主按钮悬停 / 按下 |
| `tkAccentText` | `#052E2B` | 薄荷底上的文字 |
| `tkHoney`（`tkWarn`） | `#F7B844` | `blocked` / 权限请求 / 等待处理 |
| `tkHoneyBg` | `#332B1A` | `blocked` 工作区卡片底（未选中时） |
| `tkSuccess` | `#3FB950` | `Done`、通过、Diff Added 底 |
| `tkDanger` | `#F85149` | `Error`、打回、Diff Deleted 底 |
| `tkNotify` | `#38BDF8` | 未读通知 `● N` 角标圆点 |
| `tkDiffAdd` / `tkDiffDel` | `#7EE787` / `#FF7B72` | Diff 抽屉内行级增删文字 |

### 终端 ANSI 16 色

`tkAnsi0`–`tkAnsi15`（`#2A2C34` / `#E06C75` / `#69C98E` / `#E5C07B` / `#6CB2F7` / `#C678DD` / `#56B6C2` / `#D7DAE3` 与亮色 `#636877`–`#F5F7FA`）专用于 `parallelTerminalTheme()`。

## 3. 选中态与状态矩阵

| 状态 | Token / 表现 |
| --- | --- |
| Selected | `tkSurfaceSel`（`#343742`）+ `1px` `tkSelTrack` 描边；`tkSelTitle` 标题 + `tkSelSub` 副文 + 清晰保留 `working`/`blocked`/`error` 语义状态点 |
| Working / 进行中 | `tkAccent`（`#45E3CD`）`✳ Working` + 可选进度条 |
| Done / 已完成 | `tkSuccess`（`#3FB950`）`✓ Done` |
| Blocked / Waiting | `tkHoney`（`#F7B844`）+ 未选中时 `tkHoneyBg` 与 `2px` 左条 |
| Error / 失败 | `tkDanger`（`#F85149`）`✕ Error` |
| Unread / 未读 | 右上角 `tkNotify` `● N` 圆点 + 中性文本 |

## 4. 圆角 / 字号 / 间距

- 圆角：`radiusXs 4` / `radiusSm 6` / `radiusMd 8` / `radiusLg 10`。
- 字号：`fontSizeMicro 10` / `Caption 11` / `Body 12` / `Emphasis 13` / `Title 16`。
- 终端默认排版：`SF Mono / Menlo + PingFang SC`（`"monospace, Menlo, PingFang SC"`），`13 pt`，`LineHeight: 1.06`（预设 `1.00 / 1.06 / 1.16`），默认开启 `Thicken`；`Fira Code`、`JetBrains Mono`、`Sarasa Mono SC`、`Maple Mono NF CN` 等可在 `⌘,` 中手动切换。

## 5. 验证

```sh
go test -run 'TestNoRawColors|TestStateColorSemantics|TestBrandMarkSVG|TestFontSettingsModalAndPersistence' .
go tool mygo build -skip-dmg
```
