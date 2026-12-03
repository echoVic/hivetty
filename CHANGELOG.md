# Changelog

All notable changes to Hivetty will be documented in this file.

## [Unreleased]

### Added

- **英文界面**：主窗口、菜单、设置、命令面板和各个弹窗现在有中英文两套文字。默认跟随系统语言（系统是中文时显示中文，其它语言显示英文），也可以在「设置 → 字体与排版 → 语言 / Language」里固定为中文或 English，切换立即生效。工作区卡片上 daemon 给出的固定状态说明（如「等待输入」）也会按界面语言显示。手机远程控制台也按手机的语言显示中文或英文；daemon 返回的错误信息和 Agent 自己上报的说明暂时仍是中文。自己部署了中继的需要重新部署一次，手机上的页面才会更新。

### Changed

- **Worktree 有未提交改动时也能关闭工作区**：此前归档被拒后弹窗只能取消或去看 Diff，工作区就关不掉。现在多了「仅关闭，保留 Worktree」：终端结束、工作区从列表消失，Worktree 目录、分支和里面没提交的改动原样留在磁盘上，之后可以当本地目录重新打开。归档（会删除 Worktree 目录）仍然要求先提交或清理改动。
- **文字默认不再被加粗，观感和 Ghostty 系终端一致**：macOS 的「字体平滑」会把笔画加粗，文字越亮加得越多，深色背景上的终端文字因此比 Ghostty、cmux 粗出一半，密集的汉字看上去发糊。Hivetty 现在默认不做这种平滑（实测终端笔画宽度从约 4.2 像素降到 3.0 像素），侧栏等界面文字也一并变细。设置里的开关改名为「终端文字加粗」，现在真正决定终端文字的粗细，默认关闭；此前它默认开着却几乎看不出区别，所以升级时会统一重置为关，喜欢粗一些的可以再打开。用 `defaults` 给系统或 Hivetty 明确设置过 `AppleFontSmoothing` 的，仍以你的设置为准。

## [0.4.3] - 2026-12-03

### Added

- **同一部手机可以配对多台 Mac**：远程控制台现在把每台 Mac 的配对信息分开保存。经中继访问时，公司的 Mac 和家里的 Mac 用的是同一个网址，此前配对第二台会顶掉第一台；现在两台都保留，页面标题显示当前这台 Mac 的名字，配对了不止一台时标题变成下拉框，可以直接切换。原有的配对会自动沿用。自己部署了中继的需要重新部署一次（`cd relay && npx wrangler deploy`），手机上的页面才会更新。
- **升级 daemon 不再中断终端会话**：应用更新后，界面发现后台 daemon 还是旧版本（或它的程序文件已被换掉）时会直接升级，不用确认。升级时 daemon 不退出，而是冻结所有终端、原地换成新版本的程序再把终端接回来：进程号不变，终端里正在运行的 Agent 和命令不重启，输出不丢。交接前会先确认新程序认得交接格式，任何一步失败都会撤销、daemon 照常运行。从这一版之前的 daemon 升级仍需重启一次（会中断会话，之后按保存的状态恢复），界面会明确说明，并提供「重启 daemon」按钮。

### Fixed

- **应用更新后终端里 git 报 `Operation not permitted`、Homebrew 报「当前目录不可读」、提示符不显示分支**：应用更新会替换磁盘上的程序文件，而 daemon 还在运行旧的那一份；几分钟后 macOS 就不再认这个进程，它启动的终端在「文稿」「桌面」「下载」里做访问检查会被拒绝（读写文件本身不受影响）。现在 daemon 会报告自己的程序文件被换掉了，界面连上后立刻把它原地升级到磁盘上的版本，已经开着的终端也一并恢复，不需要重启会话。
- **daemon 重启或升级时，终端不再被当成「已退出」**：此前界面和 daemon 的连接一断，终端视图就按退出码 0 处理，可能顺手关掉标签页甚至归档工作区。现在只有 daemon 明确报告进程退出才算退出，断线的终端会重新连上。

## [0.4.2] - 2026-12-03

### Fixed

- **放大字体后不再自己缩回最小**：此前按住 ⌘ 在终端上滚动也会调字号，触控板滑一下就是好几级，放大字体后只要按着 ⌘ 时手指一动，字号就会瞬间缩到最小值。现在「⌘ + 滚动」不再调字号，字号只由 `⌘+` / `⌘=` / `⌘-` / `⌘0`、菜单和设置里的按钮来调。

## [0.4.1] - 2026-12-03

### Added

- **终端配色方案**：「设置 → 字体与排版」新增「终端配色方案」，可以从内置的 600 多套方案（Dracula、Catppuccin、Solarized、Gruvbox、Nord 等，来自 iTerm2-Color-Schemes，不需要安装 Ghostty）里选；自定义方案放在 `~/.config/hivetty/themes/`，一个文件一套，文件名即方案名，格式同 Ghostty 主题文件，和内置方案同名时以自定义的为准。下拉框支持输入筛选，选中立即生效。默认是「跟随外观」，即原来的 Hivetty 配色。

### Changed

- **主窗口跟随终端配色方案，外观主题只管弹窗**：选了配色方案后，侧栏、标签栏、终端以及 Diff / 文件 / 网页面板都使用这套方案，界面上的其余颜色由方案的背景、前景和 ANSI 16 色推算；「外观主题」（深色 / 浅色 / 跟随系统）只影响设置、新建工作区、命令面板、重命名、创建 PR 这些弹窗。没选方案时和以前一样，整个窗口跟随外观主题。
- **设置的「字体与排版」页内容超出窗口高度时可以滚动**，底部的「完成」始终可见。

## [0.4.0] - 2026-12-02

### Added

- **远程访问（手机控制台）**：在「设置 → 远程访问」开启后，手机扫码配对，即可在浏览器里查看各工作区状态与 Agent 的最新回复、新建任务、给 Agent 发消息、查看 Diff 并通过或打回（打回意见直接发给 Agent）。daemon 内置独立网关，默认关闭，只监听选定的单个地址；每台设备单独配对、可随时移除；校验 Host 与 Origin，握手通过前不发送任何数据。Claude Code 的权限确认可以在手机上直接「允许 / 拒绝」。推荐配合 Tailscale 使用；升级后需重启 daemon 才会启用。
- **远程访问中继**：手机和 Mac 不在同一个网络时，可以把仓库 `relay/` 目录里的中继部署到自己的 Cloudflare 账号，在「设置 → 远程访问」填入中继地址后用「添加设备（中继）」配对，之后手机在任何网络下都能连上。daemon 主动连到中继，Mac 不需要开任何入站端口；手机与 Mac 之间用 Noise NK 端到端加密，中继只转发密文。配了中继后可以选「不直连，只用中继」，关掉明文的直连端口。

### Fixed

- **新目录的信任确认不再吞掉预填的任务描述**：Claude Code 在新目录（包括每个新 Worktree）里会先询问是否信任该目录；此前预填的任务描述会被这个对话框吃掉。现在会等对话框处理完、终端重新就绪后再填入。
- **退出 Hivetty 时不再可能连带结束 daemon 和所有终端会话**：此前 daemon 由 GUI 直接拉起，和 GUI 同属一个进程组合；退出 GUI 时如果 macOS 的后台任务管理判定不允许或者出错，会把 daemon 和其中所有 Agent 会话一起结束。现在 macOS 上 daemon 交给 launchd 在当前登录会话里启动（不会开机自启），不在 GUI 的进程组合里。升级后需重启 daemon 才会启用。

## [0.3.1] - 2026-11-28

### Changed

- **终端改用 MyGo `terminal.Mirror` 增量帧同步**：daemon 以无头 libghostty-vt 镜像向 GUI 推送屏幕帧（首帧即完整屏幕，之后只发增量），配合 `ResizeByConn` 按连接同步终端尺寸，清屏由 daemon 统一执行后经镜像帧同步，避免两端状态分叉；无 vtscreen 的环境自动回退为原始字节流。升级后需重启 daemon（或重启电脑）才会启用，此前仍走原始字节流。
- **分组侧栏改为单一原生列表与吸顶仓库组头**：按仓库分组模式改用带 `ListState.Header` 的 `ui.List`，仓库组头在滚动时吸顶，所有工作区统一复用同一套行组件与点击选中逻辑。
- **弹窗直接基于 `ui.Modal` 定制样式**：移除自研 `sheetModal` 封装，重命名、新建工作区、设置与创建 PR 弹窗统一由 `ui.Modal` 承载。
- **终端链接改为打开时清洗**：不再流式改写终端输出中的 OSC 8 超链接，改为在 `⌘+Click` 打开与悬停预览时清洗误吞中文全角标点与反引号的 URL，终端输出保持原样。

### Fixed

- **从 Claude Code 中启动时 Agent 会话不再关闭 transcript 保存**：在 Claude Code 会话里启动 Hivetty 时，`CLAUDECODE`、`CLAUDE_CODE_CHILD_SESSION`、`CLAUDE_CODE_SESSION_ID` 等父会话标记会一路传进工作区终端，导致其中的 claude 误判为子会话、关闭 transcript 保存并无法 `--resume`；现在子终端会剔除这些会话标记，同时保留 `CLAUDE_CODE_USE_BEDROCK`、`CLAUDE_CONFIG_DIR` 等用户配置。

## [0.3.0] - 2026-11-28

### Added

- **统一分屏 Panel Tab 架构（终端 / Diff / 多 WebView / 文件与 Markdown）**：将 Diff 评审、内置 WebView 预览与文件/Markdown 查看统一纳入递归分屏树的原生标签体系，支持跨窗格拖拽重组、`⌘W` 独立关闭、`⌘D`/`⇧⌘D` 任意分屏与持久化恢复；打开预览或 Diff 时自动在右侧拆出（或复用非主 Agent 的）对照分屏，关闭右侧全部 Tab 时自动合并回单屏，彻底移除互斥抽屉与阻塞式弹窗，并支持同工作区多开多个独立 Web 预览 Tab。
- **终端 MR / PR 智能链接清洗与便捷直达**：在流式终端输出进入 Ghostty VT 前实时清洗误吞中文全角标点与反引号的 OSC 8 超链接（同步截断 ANSI 下划线 `\x1b[4m...\x1b[24m` 与光标 CSI 边界），彻底修复点击 URL 带入 `%EF%BC%88` / `%60` 乱码的问题；按住 `⌘` 悬停时自动在左下/右下角浮出真实目标预览胶囊；同时流式识别 GitLab（含自建实例）MR 与 GitHub PR，在终端右上角顶栏、侧栏卡片与 Diff 底栏常驻可点击与右键打开/复制/WebView 预览的 `MR !N` / `PR #N` 入口。

### Fixed

- **多仓库分组模式工作区切换修复**：修复侧栏开启按仓库分组后，点击未选中工作区卡片标题区域被内部输入拦截导致无法切换工作区的问题。

## [0.2.0] - 2026-11-27

### Added

- **工作区会话快照与 `--resume` 一键恢复（Session Restore）**：持久化每个工作区的目录、仓库根、分支、分屏拓扑（含标签顺序与聚焦窗格）以及捕获到的 Agent SessionID；即使整机或 daemon 重启，也可通过空态主按钮、命令面板或菜单一键重建工作区及分屏，并对 Claude Code / Codex / Gemini CLI 等工作区自动以 `--resume` 续接对话。
- **Diff 抽屉真·块级还原与 Git / PR 集成**：每个改动块新增「`↩ 还原`」按钮（经由 daemon 调用 `git apply -R` 将单 Hunk 真实还原回工作区，兼容老版本 daemon 时本地安全回退）；抽屉底栏支持直接填写 Commit Message 一键提交，或弹出单层 Sheet 表单调用本机 `gh pr create` 自动推送分支并创建 Pull Request；侧栏卡片实时异步显示可点击的 `PR #N` 状态徽标。
- **多仓库侧栏折叠分组**：工作区栏顶部新增按仓库分组切换按钮与菜单/命令面板入口，在同时开启多个仓库（如同时开发多个前后端仓库）时支持按仓库聚合并记住折叠状态，也可随时切回平铺拖拽排序视图。
- **浅色主题 / 跟随系统外观**：基于 `design_tokens.go` 新增完整语义化亮色 Token 与双主题调色板（`darkPalette` / `lightPalette`），支持设置弹窗、菜单、命令面板实时切换「深色 / 浅色 / 跟随系统」，同步刷新窗口、`ui.Theme`、`editor.DiffView`、Markdown 快览、品牌图标及所有终端 PTY 配色。

### Changed

- **无双层套壳弹窗（macOS Sheet 风格）与新建工作区弹窗重构**：将所有弹窗统一迁移至基于 `ui.DialogBase` 的轻量单层 `sheetModal`，彻底移除 `ui.Modal` 导致的双层边框重叠；重设计新建 Worktree / Agent 弹窗，采用顶栏模式切换、内联 Git 状态徽章、可点击 Agent Pill 芯片与三列分支命名行，信息密度与视觉层次显著提升。

## [0.1.0] - 2026-11-27

### Added

- **Workspace 工作区与原生 Ghostty VT 终端**：每个工作区绑定本地目录或独立 Git Worktree，支持多 Tab、无限递归左右/上下分屏、Tab 拖拽排序与跨窗格移动，以及 `hivettyd` 后台持久化与 `libghostty-vt` 无损状态重连。
- **按需 Git Worktree 与 `.hivetty.json` 生命周期**：支持选择基线分支创建隔离 Worktree，自动执行 `symlink`、`copy` 与异步 `setup` 初始化脚本，并提供一键合并回基线分支与脏 Worktree 保护提示的归档清理。
- **Diff 评审抽屉与批注回流**：内置 `ui.Outline` 树形文件目录与筛选、`editor.DiffView` 统一/并排对比、改动块上下跳转（`⌘F8` / `⇧⌘F8`）、18px 交互式 Minimap、行内评审批注一键回流终端（Send Back），以及 Markdown / 代码高亮完整文件快览与终端 `⌘+Click` 文件行号跳转。
- **内置本地 Web 预览与状态感知**：侧栏可点击监听端口直接在右侧 `WebView` 预览，支持 Claude Code / Codex Hooks 与 OSC 7501 状态协议、桌面通知与未读徽章、Liquid Glass 命令面板与通知弹窗。
- **CLI 控制面与 MCP Server**：内置 `hivetty ls / split / run / capture / send / wait` 与 JSON-RPC 2.0 `hivetty mcp` 服务端，支持通过应用菜单或命令面板一键安装 `hivetty` CLI 与 Claude Code Hooks。
- **主流 CLI Coding Agent 自动扫描与接入面板**：自动扫描本机已安装的 Claude Code / Codex / Gemini CLI / OpenCode / Copilot CLI / Pi / Kimi Code / Qwen Code / Aider / Amp / Grok Build / Antigravity CLI / Goose / Hermes Agent / OpenClaw / Cursor Agent / Cline CLI（自动过滤第三方残余 shim 并提取版本号），支持按需开关接入、快速新建工作区以及在终端中一键安装未装工具。
- **macOS 签名公证与原生自动更新**：接入 Developer ID 签名、Apple 公证、DMG 打包与 `plugins/updater/native` 原生检查/增量更新能力（应用菜单、命令面板与设置弹窗均支持手动检查与后台定时检查开关）。
