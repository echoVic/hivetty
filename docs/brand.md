<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="../resources/logo-wordmark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="../resources/logo-wordmark.svg">
    <img alt="Hivetty" src="../resources/logo-wordmark.svg" height="52">
  </picture>
</p>

# Hivetty 品牌规范

> 可视化预览：[brand.html](brand.html)（与本文档同源，引用 `../resources` 下的矢量资产）。
> 产品 UI 的语义 token、状态色与选中态见 [design.md](design.md)。

**Hive（蜂巢工作区）+ tty（终端）。** 每一格蜂巢是一个工作区，提示符 `>` 指向下一格等待被点亮的格子。标记把这句话压缩成一个符号：薄荷色提示符 + 蜂蜜色蜂巢格；字标把 `hive` 与 `tty` 用两套字形分开，像一行终端提示符 `>⬡ hivetty`。

## 标记

<p align="left">
  <img src="../resources/logo-dark.svg" height="96" alt="Hivetty 标记">
  &nbsp;&nbsp;
  <img src="../resources/logo.svg" height="96" alt="Hivetty 标记（浅色）">
</p>

| 元素 | 含义 | 规格 |
| --- | --- | --- |
| `>` 提示符 | 终端 / 输入动作 | 100×100 网格，stroke 14，圆头圆角，薄荷渐变 `#5BEDD8 → #37DAC4` |
| ⬡ 蜂巢格 | 一个工作区 / 跟随提示符的光标 | 正六边形 R18，圆角 5.8，蜂蜜渐变 `#F9C25C → #EDA72E` |
| 间距 | 提示符尖端到格子左缘 4.5 | 保持“输入 → 落格”的读法，不把两者粘死或拉太远 |

深色底使用 `logo-dark.svg`，浅色底使用 `logo.svg`；单色印刷/压印使用 `logo-mono.svg`（单色路径，可整体替换为专色）。

## 应用图标

<p align="left">
  <img src="../resources/icon.png" height="128" alt="Hivetty 应用图标">
</p>

- 画布 1024×1024，透明底；squircle 824×824、圆角 185，占满 macOS 图标网格。
- 底色深墨渐变 `#182129 → #0A0F14`，顶部 2.5px 内描边提亮边缘，保证在深色 Dock 上仍有轮廓。
- 标记按墨迹居中，占图标宽度约 61%；提示符与格子的比例与独立标记一致。
- 构建时 `mygo` 从 `resources/icon.png` 生成 `AppIcon.icns`，无需手工维护 iconset。

## 字标

<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="../resources/logo-wordmark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="../resources/logo-wordmark.svg">
    <img alt="Hivetty 字标" src="../resources/logo-wordmark.svg" height="56">
  </picture>
</p>

- `hive`：Space Grotesk 500，字距 `-0.012em`，暗色底 `#EAF3F1`，亮色底 `#081715`。
- `tty`：JetBrains Mono 500，按 x-height 对齐，薄荷色（暗底 `#45E3CD` / 亮底 `#0A8C7B`），强调名字里的 “tty”。
- 所有文字已转曲为 SVG 路径，不再依赖 Inter 或本机字体；两套字体均为 SIL OFL 1.1，仓库仅保留轮廓，不附带字体文件。
- 单色场合使用 `logo-wordmark-mono.svg`（整体墨色，字标用 Space Grotesk 单字形）。

## 色板

| 色 | 值 | 用途 |
| --- | --- | --- |
| 深墨 Ink | `#0A0F14` | 图标底色（下）、品牌资产；产品窗口不使用 |
| 石墨 Graphite | `#182129` | 图标底色（上）、深色块层次 |
| 薄荷 Mint | `#45E3CD` | 品牌主色；产品 UI 的动作/选中/焦点也用它 |
| 蜂蜜 Honey | `#F7B844` | 品牌辅色；产品 UI 中 = blocked / 等待你处理 |
| 信息蓝 Info | `#38BDF8` | 未读通知、端口、提示；不承担选中态 |
| 纸白 Paper | `#FBFBFA` | 浅色底、文档留白 |

产品界面的中性表面、状态色与选中态见 [design.md](design.md)；App 内部不使用品牌 Ink 的绿调作为窗口底色。

深色底上优先用薄荷/蜂蜜的浅阶；浅色底切换到 `logo.svg` / `logo-wordmark.svg` 的深阶薄荷 `#0A8C7B` 与蜂蜜 `#CE8610`，不要直接把深色底的荧光色放在白纸上。

## 使用规则

- 标记最小尺寸 **16px**；字标 lockup 最小宽度 **96px**（再小就只用标记或纯文字）。
- 标记四周留白 ≥ 标记高度的 **25%**；不要用其他图形或文字压进留白。
- 保持提示符在左、蜂巢格在右；不要镜像、旋转、改变两者间距或比例。
- 不要给标记添加投影、外发光、描边、纹理；图标底已经是完整的 squircle，不要再套一层圆角矩形。
- 单色版本只允许整体替换为一种墨色（黑/白/专色），不要只给其中一半上色。

## 资产

| 文件 | 说明 |
| --- | --- |
| `resources/icon.svg` | 应用图标矢量源（1024） |
| `resources/icon.png` | 应用图标 1024 PNG（构建入口） |
| `resources/logo.svg` | 标记，浅色底版本 |
| `resources/logo-dark.svg` | 标记，深色底版本（App 内空态复用） |
| `resources/logo-mono.svg` | 单色标记 |
| `resources/logo-wordmark.svg` | 横排字标，浅色底 |
| `resources/logo-wordmark-dark.svg` | 横排字标，深色底 |
| `resources/logo-wordmark-mono.svg` | 横排字标，单色 |

## 重新生成

```sh
# 图标 PNG（1024）
rsvg-convert -w 1024 -h 1024 resources/icon.svg -o resources/icon.png

# 重新打包 .app（会自动生成 AppIcon.icns 并签名）
go tool mygo build -skip-dmg
```

> **注意**：修改 `resources/icon.svg` 后务必同步 `icon.png`，否则 Dock 图标不会变化；标记 SVG 则直接作为 App 内空态与文档来源。
