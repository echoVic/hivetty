<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="resources/logo-wordmark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="resources/logo-wordmark.svg">
    <img alt="Hivetty" src="resources/logo-wordmark.svg" height="48">
  </picture>
</p>

# Hivetty

**同时开着好几个 Claude Code、Codex，总有一个停在那儿等你点同意，还得挨个终端去找。Hivetty 把它们收进一个 Mac 窗口，谁在等你，按 `⇧⌘U` 直接跳过去。**

A native macOS terminal for running Claude Code, Codex and other CLI coding agents side by side. Free and open source.

**[下载 Mac 版](https://github.com/echoVic/hivetty/releases/latest)** · [官网](https://hivetty.echovic.com) · [更新日志](CHANGELOG.md) · [提问题](https://github.com/echoVic/hivetty/issues)

免费开源（MIT） · Apple 芯片 · macOS 13 或更高 · 不用注册账号

<a href="https://hivetty.echovic.com/#film"><img alt="看 47 秒短片：Hivetty 怎么用" src="docs/images/film.jpg"></a>

<sub>点图去官网看短片，中文解说，有英文字幕。片中界面是动画重制，任务和代码是示例。</sub>

## 它能帮你做什么

### 谁在等你，一眼就知道

每个任务一张卡片，写着跑到哪了、在哪个分支、改了多少行。要你确认的会排到侧栏最上面，写明在等什么，比如要运行哪条命令，点一下就到，同时发桌面通知。关掉窗口，任务也接着跑。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/notify-dark.webp">
  <img alt="侧栏最上面的「等你处理」写着哪个任务在等确认、要执行什么命令，旁边是通知列表" src="docs/images/notify.webp">
</picture>

### 改了什么，就在旁边看

按 `⇧⌘G` 打开改动。哪行不对，就在那行写句批注发回给 Agent 接着改。也可以只还原其中一块，或者直接提交、提 PR。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/diff-dark.webp">
  <img alt="终端和 Diff 并排，代码行上写了批注，下方可以发回给 Agent、提交、通过、打回或合并" src="docs/images/diff.webp">
</picture>

### 人不在电脑前，用手机管

手机扫码配对，浏览器打开就能用，不用装 App。可以看进度、给 Agent 发话、派新任务、看改动。Claude Code 要执行命令时，直接点「允许」或「拒绝」。

远程访问默认关闭。配对的手机能控制这台 Mac，只配对自己的设备。[怎么连、要注意什么](#远程访问手机控制台)

<img alt="手机页面：任务列表、点允许或拒绝、查看改动" src="docs/images/phone.webp">

### 还有这些

- **几件事同时改，互不影响**：每个任务可以开自己的 Git Worktree 和分支。新建前先获取远端的最新提交，归档前列出会删掉什么。
- **网页项目点一下就能看**：标题栏的 `▶` 启动开发服务器，好了以后自动打开网页预览。
- **Agent 干活时电脑不会闲置睡眠**：屏幕照常关，干完再睡。合上盖子还是会睡。
- **代码在开发机上也行**：用 SSH 连过去，直接在远端开 Agent、派任务。合上电脑或断网，远端的任务接着跑，回来自动接上。
- **认得 17 种 CLI Agent**：Claude Code、Codex、Gemini CLI、OpenCode 等，自动找出本机装了哪些。
- **让另一个 Agent 审**：Claude Code 或 Codex 写完，另开一个来审，必须改的意见自动发回给作者，改完再审，直到没有必须改的，或满了轮数。
- **Agent 也能指挥它**：用命令行或 MCP 开窗格、跑命令、读输出，把活派给另一个 Agent。
- **重启电脑也能接上**：目录、分屏和对话都记着，一键恢复。
- **原生应用，不是 Electron**：内存只占数十 MB，内置 600 多套终端配色。

每一项的细节见[功能详解](#功能详解)。

## 安装与快速开始

### 方式一：下载 macOS 正式安装包（推荐）

前往 [GitHub Releases](https://github.com/echoVic/hivetty/releases/latest) 或 [hivetty.echovic.com](https://hivetty.echovic.com) 下载已由 Apple Developer ID 签名并公证的 `hivetty-*-arm64.dmg`（支持应用内原生自动更新）。

打开 DMG，把 Hivetty 拖进 Applications。启动后按 `⇧⌘N`，选目录、选 Agent，就能开始。

安装 `Hivetty.app` 后，可通过菜单栏或命令面板（`⌘P`）一键安装 `hivetty` CLI 到 `PATH`，也可直接在终端运行：

```sh
/Applications/Hivetty.app/Contents/MacOS/Hivetty install-cli
```

### 方式二：从源码运行与构建

要求：macOS Apple Silicon + Go 1.27+。

```sh
go run .                         # 单命令启动：自动连接/拉起 daemon 并打开默认工作区
go run . /path/to/project        # 指定仓库或任意目录启动
go tool mygo build               # 构建 build/Hivetty.app 与安装包
```

或者直接安装二进制：

```sh
go install github.com/echoVic/hivetty@latest
go install github.com/echoVic/hivetty/cmd/hivettyd@latest
go install github.com/echoVic/hivetty/cmd/hivettyctl@latest
```

### 方式三：分离运行 Headless Daemon + GUI / CLI

```sh
go run ./cmd/hivettyd -demo -port 18080             # 启动带演示工作区的 daemon
go run . -addr 127.0.0.1:18080                      # GUI 连接已运行的 daemon
go run ./cmd/hivettyctl workspaces list             # CLI 查看所有工作区
```

## 功能详解

开箱零配置的 macOS 原生终端工作台：左侧以 **Workspace（工作区）** 为核心组织本地目录与按需开启的 Git Worktree；右侧通过统一分屏 **Panel Tab** 架构在同一递归分屏树中协同呈现终端、Diff 评审、多实例内置 WebView 预览与文件 / Markdown 查看；底层由持久化 daemon（`hivettyd`）托管 PTY 会话并通过无侵入 Hooks 感知 Agent 状态与发送桌面通知。

> **Go 原生桌面应用 + Headless Daemon + CLI，仅占数十 MB 内存，无 Electron。**

- **Workspace 工作区与多仓库分组**：每个工作区可绑定任意本地目录或独立 Git Worktree（`⇧⌘N` 创建时支持自由选择基线分支 `base_branch`）；同时开发多个项目时支持按仓库折叠分组或切换为平铺拖拽排序。右键侧栏工作区可设标签颜色或固定到顶部。侧栏卡片显示路径、Git 分支与脏状态、Diff 计数、监听端口、Agent 状态与 MR/PR 徽标。
- **SSH 终端**：点左下角「＋ Worktree」旁的箭头选「连接 SSH 主机…」（或按 `⇧⌘N` 切到「SSH 主机」），从 `~/.ssh/config` 选一台或直接填 `user@host:port`，即可登录开发机或虚拟机；新标签和分屏连同一台主机。新建时可以顺便选 Agent、写任务，填了远端目录还能勾选「开独立分支」，在远端另开一个 worktree。勾选「断线后任务接着跑」（默认打开，远端要有 `python3`）后，断网、合上电脑或退出 Hivetty 都不影响远端的任务，网络恢复后自动接回原来的画面；没人连着超过 7 天才会结束。认证交给系统 `ssh`，密钥、Kerberos、跳板机配置照常生效，Hivetty 不保存密码。只在 `.zshrc` 里设置的 ssh agent、Kerberos 环境变量可能传不到 SSH 工作区，请在 `~/.ssh/config` 里用 `IdentityAgent` 指定 agent。远端的新版 Claude Code 会直接显示状态并发通知；要输密码或验证码的主机，在终端里登录一次就行：新标签和下面这些功能都会复用这条连接，终端全关后保留 10 分钟（`~/.ssh/config` 里自己配了 `ControlPath` 的，按你的配置来）。还可以在 Diff 面板里查看、批注、还原和提交远端仓库的改动，用远端的 `gh` 提 PR，把远端端口接到本机打开，粘贴或拖入图片和文件（自动传到远端），并在右键菜单里接入 Codex 的状态。手机上同样能看 Diff、提交、通过或打回。
- **等你处理与防睡眠**：侧栏顶部列出等你确认或出错的终端，写明在等什么，点一下就到。Agent 干活时电脑不会闲置睡眠（屏幕照常关，合上盖子还是会睡），配对过手机的在 Agent 停下后多等 30 分钟；可以在「设置 → Agent 接入」里关掉。
- **一键启动开发服务器**：标题栏的 `▶` 运行这个仓库的启动命令，好了以后自动打开网页预览，再点一下停止；右键可以重启、换一条命令或修改命令。
- **统一分屏 Panel Tab 架构**：终端、Diff 评审、多实例内置 WebView 预览与文件 / Markdown 查看统一纳入递归分屏树的原生标签体系，支持跨窗格拖拽重组、`⌘D` / `⇧⌘D` 任意分屏、`⌘W` 独立关闭与布局持久化。打开 Diff、WebView 或文件预览时自动向右拆出对照分屏（或复用到非主 Agent 的旁侧窗格），关闭右侧全部 Tab 后自动合拢回单屏。
- **Diff 评审闭环与 Git / PR 集成**：`⇧⌘G` 打开 Diff 面板，提供树形文件筛选、统一 / 并排对比、交互式 Minimap 与改动块跳转；支持单 Hunk 真实还原（`git apply -R`）、行内批注一键回流终端（Send Back）、就地 Commit、调用 `gh pr create` 一键提 PR，以及合并回基线分支与归档清理。
- **让 Agent 审（审查循环）**：作者是主终端里的 Claude Code 或 Codex，等它停下来，在 Diff 面板底部点「让 Agent 审」，选 Claude Code 或 Codex 当审查方、最多几轮（1 到 5）。审查方在右侧分屏打开；必须改的意见发回给作者，同时显示在 Diff 对应的行上，作者改完再审，直到没有必须改的、满了轮数，或两边意见不一致需要你来定。最后一轮的意见不再发给作者，只列在 Diff 里；只选 1 轮就是只审不改。可以勾选「每轮意见先给我看」，改过再发。关掉窗口照样进行，停下来时通知一次。审查通过不等于评审通过，合并前仍要你点「✔ 通过」。审查方只能读，跑不了测试。用 Codex 当审查方要 0.136.0 或更新的版本，它自己配置的 MCP 工具会被关掉；仓库自带 Codex 的 MCP 配置时，要先在这个目录里打开一次 Codex 并选择信任。Codex 内置的「新建对话」工具关不掉，只能在提示词里要求它不用。暂不支持 SSH 工作区。
- **终端 MR / PR 智能链接清洗与便捷直达**：在流式终端输出进入终端网格前实时清洗误吞中文标点或反引号的 OSC 8 超链接，按住 `⌘` 悬停时在底部自动浮出真实目标预览胶囊；同时自动识别 GitLab / GitHub / Gitee / Bitbucket 的 MR 与 PR 链接，在终端顶栏、侧栏卡片与 Diff 底栏常驻可点击与右键打开 / 复制 / 内置 WebView 预览入口。
- **持久化 Daemon、无损重连与 Session Restore**：终端 PTY 由 `hivettyd` 托管，服务端通过无头 `libghostty-vt`（[engine/vtscreen](engine/vtscreen)）维护完整虚拟屏状态；GUI 重启后无损重连不花屏、不丢会话。同时持久化工作区目录、分屏拓扑与 Agent Session ID，整机或 daemon 重启后可通过 `--resume` 一键续接对话。
- **主流 CLI Coding Agent 自动扫描与零配置 Hooks**：自动扫描本机已安装的 17+ 主流 CLI Coding Agent（Claude Code / Codex / Gemini CLI / OpenCode 等），支持按需开关接入、在终端中一键安装，以及在「设置 → Agent 接入」检查更新。识别到安装渠道时可在终端升级。`hivettyd` 启动时在用户缓存目录生成无侵入 PATH Shims 与 Hooks，原生支持 **OSC 7501 状态协议**（进度条、`blocked` 分类、子任务状态），配合桌面通知与 `⇧⌘U` 一键跳往待处理工作区。
- **`.hivetty.json` 生命周期、三态外观与贴图直传**：按仓库 `.hivetty.json` / `.hivetty.local.json` 自动执行 `symlink`、`copy`，以及 Agent 启动前的 `setup` 命令（头一次先问你）；支持深色 / 浅色 / 跟随系统三种外观实时切换；终端配色方案可单独选择（内置 600 多套方案，不需要安装 Ghostty；自定义方案放在 `~/.config/hivetty/themes/`，一个文件一套，格式同 Ghostty 主题文件），侧栏、标签栏和各面板跟随方案，外观主题只影响设置这类弹窗；终端 `⌘V` 粘贴截图自动落盘并插入路径，也支持拖入或粘贴 Finder 文件路径。
- **控制面 CLI 与 Stdio MCP Server**：内置 `hivetty ls / split / run / capture / send / wait / review`（支持 `HIVETTY_WORKSPACE_ID` 上下文自感知与 `--json`）、`hivettyctl` 与标准 JSON-RPC 2.0 `hivetty mcp` 服务端，便于脚本与 Agent 之间直接派活、读屏与协作。
- **远程访问（手机控制台）**：在「设置 → 远程访问」开启后用手机扫码配对，即可在手机浏览器里查看各工作区状态与 Agent 的最新回复、新建任务（可以浏览 Mac 家目录下的文件夹选目录）、给 Agent 发消息、查看 Diff 并通过或打回。`hivettyd` 内置独立网关，默认关闭，只监听选定的单个地址，每台设备单独配对、可随时移除。可以直连（推荐配合 Tailscale），也可以经自己部署的中继在任何网络下使用，中继上端到端加密。

## 常用快捷键

| 快捷键 | 功能 |
| --- | --- |
| `⌘N` / `⇧⌘N` | 快速新建本地工作区 / 打开 Worktree 与 Agent 配置弹窗 |
| `⌘T` / `⌘W` | 当前工作区新建终端 Tab / 关闭当前 Tab 或分屏 |
| `⌘D` / `⇧⌘D` | 向右横向分屏 / 向下纵向分屏 |
| `⇧⌘Enter` | 放大聚焦当前窗格 / 还原分屏 |
| `⌥⌘←/→/↑/↓` · `⌘[` / `⌘]` | 在分屏窗格间切换焦点 |
| `⇧⌘[` / `⇧⌘]` | 切换当前窗格内上一个 / 下一个 Panel Tab |
| `⇧⌘G` | 在对照分屏打开或聚焦 Diff 评审面板 |
| `⌘P`（或 `⇧⌘P`） | 打开命令面板 |
| `⌘B` | 展开 / 收起左侧工作区栏 |
| `⇧⌘U` | 跳转到最新未读待处理工作区 |
| `⇧⌘R` | 重命名当前工作区 |
| `⌘F` | 在终端、Diff 或文件预览中查找 |
| `⌘,` | 打开外观主题、终端配色方案、字体与排版设置 |
| `⌘1` – `⌘9` | 快速切换前 9 个工作区 |

## 控制面 CLI & `hivettyctl` 常用命令

安装 CLI 到 `PATH` 后，可在任意工作区终端里免参数操作当前或其他工作区：

```sh
hivetty ls --json                                   # 列出全部工作区与状态
hivetty split -dir horizontal -title "test"         # 在当前工作区拆分新窗格
hivetty run -wait -- go test ./...                  # 在新窗格执行命令并等待退出码与输出
hivetty capture --lines 80                          # 读取终端尾部输出快照
hivetty send "请继续执行\n"                         # 向指定终端注入输入
hivetty send -when-ready -submit "跑一下测试"       # 目标在等人确认时，等它处理完再发
hivetty wait -state done,blocked -timeout 120s      # 阻塞等待 Agent 状态变更
hivetty review start -by codex -rounds 3 -wait      # 让 Codex 审当前工作区的改动，等到停下来（通过时退出码为 0）
hivetty review status                               # 审到第几轮、有哪些意见（另有 continue / stop）
hivetty mcp                                         # 启动 Stdio MCP Server
```

目标终端正在等人确认（比如 Agent 的权限请求）时，`send` 不会发送，并告诉你它在等什么：这时的回车可能会替你点头。确实要回答那个确认，加 `-force`。

完整 `hivettyctl` 管理命令：

```sh
hivettyctl agents                                   # 列出已注册与探测到的本机 CLI Agent
hivettyctl workspaces list                          # 列出所有工作区（简写：hivettyctl ws list）
hivettyctl workspaces new -name feat -kind worktree -base main -agent claude
hivettyctl workspaces attach <wid> [tid]            # 交互式 attach 到指定工作区终端
hivettyctl workspaces term <wid>                    # 为工作区新增一个 shell 终端
hivettyctl workspaces rename [<wid>] <name>         # 重命名工作区
hivettyctl workspaces status [<wid>] [text]         # 更新工作区侧栏状态标签
hivettyctl workspaces notify -title "..." <message> # 发送通知与未读标记
hivettyctl workspaces read [<wid>]                  # 清除未读通知计数
hivettyctl workspaces diff <wid>                    # 查看 worktree 改动统计
hivettyctl workspaces merge <wid>                   # 合并分支回基线分支
hivettyctl workspaces archive <wid>                 # 归档/关闭工作区（加 -delete-branch 同时删掉已合并的分支）
```

环境变量：
- `HIVETTY_ADDR`：daemon 地址（默认 `127.0.0.1:18080`）
- `HIVETTY_WORKSPACE_ID`：当前工作区 ID（由 `hivettyd` 自动注入子进程）
- `HIVETTY_TERMINAL_ID`：当前终端 ID

## 远程访问（手机控制台）

Hivetty 在 Mac 上运行时，可以用手机浏览器给 Agent 派任务、看状态和最新回复、看 Diff 并通过或打回。

1. 让手机能直接访问到这台 Mac。推荐在两台设备上都装 [Tailscale](https://tailscale.com) 并登录同一账号；同一 Wi-Fi 也可以。
2. 打开「设置 → 远程访问」（或应用菜单「远程访问设置…」），开启并选择绑定地址。
3. 点「添加设备」，用手机相机扫描二维码。二维码 5 分钟内有效，只能用一次。

需要知道的几点：

- **配对的设备等于完全控制这台 Mac。** 能给 Agent 发话，就能让它以你的身份执行任何操作。只配对你自己的设备，丢失设备后立即在设置里「移除」。
- **直连是明文 HTTP。** 走 Tailscale 时由它加密；走普通局域网时，同一网络里的人可能嗅探到访问凭据和代码。
- 远程访问默认关闭，只监听你选定的那一个地址（默认端口 `18090`）。
- 手机上可以看 Agent 的最新回复和屏幕文字，也可以在 Diff 页暂存并提交全部本地改动，或推送开发分支并在 GitHub 创建草稿 PR。创建 PR 需要 Mac 上的 `gh` 已登录，且工作区的 `origin` 指向 GitHub。完整终端和本地合并在 Mac 上操作。
- **新目录的信任确认。** Claude Code 在新目录（包括每个新 Worktree）里会先问「是否信任此目录」，默认选中「No, exit」。这时工作区显示「等你确认」，任务描述会先扣住；在手机上按 `↓` 再按 `↵ 回车` 选中「Yes, I trust this folder」后，任务才会发给 Agent。
- **「允许 / 拒绝」按钮目前只支持 Claude Code。** 其他 Agent 请对照屏幕文字，用页面底部的按键应答。Claude Code 开着 auto mode 时大多数操作不会弹确认。
- 升级到带这项功能的版本后，需要重启 daemon（或重启电脑）才会生效。

### 不在同一个网络时：中继

手机和 Mac 不在同一个网络、又不想装 Tailscale 时，可以部署一个中继。Mac 上的 daemon 主动连到中继，手机打开中继上的页面，中继在两者之间转发。Mac 不需要开任何入站端口。

1. 在「设置 → 远程访问」点「一键部署中继…」，填入 Cloudflare API Token，可选填一个自己的域名。Hivetty 会部署中继、填好设置，并在升级后自动更新中继。也可以按 [中继部署说明](relay/README.md) 手动部署。`workers.dev` 地址在中国大陆通常打不开，建议绑定自己的域名。
2. 手动部署时，在「设置 → 远程访问」填入中继地址（以及访问密钥，如果部署时设置了），点「保存中继设置」，等到显示「已连接中继」。
3. 点「添加设备（中继）」，用手机扫码。之后手机在任何网络下打开这个地址都能用。

手机和 Mac 之间是端到端加密的：手机在配对时拿到 Mac 的公钥，之后的内容都在两端加解密，中继只转发密文。不过手机上的页面是由中继提供的，所以中继要部署在你自己信任的账号下。配了中继之后可以在绑定地址里选「不直连，只用中继」，把明文的直连端口关掉。

### 手机通知

经中继访问时，可以让手机在 Agent 等你确认或做完时收到系统通知，不用一直开着页面。在手机页面右上角的「⚙」里打开「通知」。

- **iPhone 要先把页面添加到主屏幕**（分享按钮 →「添加到主屏幕」），再从主屏幕打开，才能开启通知。主屏幕上的应用如果没有带上原来的配对，在 Mac 的「添加设备（中继）」里复制链接，粘贴到手机设置页的「粘贴配对链接」里。
- 通知由 Mac 直接发给 Apple / Google 的推送服务，内容是加密的，中继不经手。Mac 睡眠或离线时不会有通知。
- 锁屏上会显示工作区名和 Agent 回复的第一行。
- 手机正开着控制台时不推。子 Agent 做完、Claude 做完后闲置一分钟的提醒也不推。
- 直连（同一 Wi-Fi 或 Tailscale）时没有通知：浏览器只在 HTTPS 页面上提供推送。
- Android 的推送走 Google 的服务，在中国大陆收不到；iPhone 不受影响。

## Worktree 生命周期初始化（`.hivetty.json` / `.hivetty.local.json`）

在 Git 仓库根目录放置 `.hivetty.json`（及可选个人覆盖 `.hivetty.local.json`），新建 Worktree 时先执行 `symlink` / `copy`（不覆盖已有文件、校验路径不越权），再在主终端里按序运行 `setup` 命令，全部成功后才启动 Agent、填入任务：

```json
{
  "worktree": {
    "symlink": [".env", ".env.local"],
    "copy": [".vscode/settings.json"],
    "setup": ["pnpm install --frozen-lockfile"]
  }
}
```

- `setup` 是仓库带来的命令，头一次会在终端里列出来问你要不要运行。同意后，这个仓库的这组命令不再问；命令有改动会重新问。答 `n` 只跳过这一次，直接启动 Agent。
- 有一条没成功就停下，不启动 Agent，终端留在 shell 里给你处理。处理好以后重启工作区，Agent 会启动，任务会填进输入框，由你按回车。
- 运行中按 `Ctrl-C` 可以停下。

新建时会先从远端获取最新提交，弹窗里写明基准分支落后多少，点一下就能改成从远端分支开始。归档时会列出要删的东西，分支已经合并的可以一起删掉。

### 启动开发服务器（`run`）

标题栏的 `▶` 用哪条命令，可以写在同一个文件里：

```json
{ "run": "pnpm dev" }
```

有好几个服务时给每个起个名字，`▶` 启动第一个，其余的在右键菜单里：

```json
{ "run": { "web": "pnpm dev", "api": "go run ./cmd/api" } }
```

- 命令在 Worktree 目录里用你自己的 shell 运行，日志在单独的标签页里。
- 和 `setup` 一样，仓库带来的命令头一次运行前会问你，命令有改动会重新问。
- 没写 `run` 时，点 `▶` 会让你填一条（有 `package.json` 的会先填好建议）。你填的命令只存在这台电脑上，优先于仓库里的。

## 主要 HTTP / WebSocket API

<details>
<summary>展开接口列表</summary>

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/healthz` | 存活探针与仓库信息 |
| GET / POST | `/api/v1/agents` · `/api/v1/agents/rescan` | 查询或重扫可用 CLI Agent 列表 |
| GET / POST | `/api/v1/workspaces` | 列出 / 新建工作区 |
| GET / PATCH / DELETE | `/api/v1/workspaces/{wid}` | 获取、重命名/更新状态或归档工作区（`?delete_branch=<commit>` 同时删分支） |
| GET | `/api/v1/workspaces/{wid}/archive-preview` | 归档会删掉什么、分支合并了没有（`?fetch=1` 先获取远端） |
| GET / PUT / POST | `/api/v1/workspaces/{wid}/dev-server` | 查询 / 修改启动命令，启动开发服务器 |
| POST | `/api/v1/workspaces/{wid}/restart` | 重启工作区主终端（支持 `--resume` 续接） |
| POST | `/api/v1/workspaces/{wid}/run` | 在新窗格/终端执行命令（支持 `wait` / `split`） |
| GET | `/api/v1/events` | daemon 实时 SSE 状态与分屏事件流 |
| POST | `/api/v1/workspaces/{wid}/notify` · `/read` | 发送通知与未读标记 / 清除未读计数 |
| GET / POST | `/api/v1/workspaces/{wid}/terminals` | 列出 / 新增工作区终端标签 |
| GET | `/api/v1/workspaces/{wid}/terminals/{tid}/output` | 读取终端清洗后尾部输出快照 |
| POST | `/api/v1/workspaces/{wid}/terminals/{tid}/input` · `/wait` | 注入终端输入 / 等待状态变更 |
| DELETE | `/api/v1/workspaces/{wid}/terminals/{tid}` | 关闭工作区指定辅助终端 |
| GET | `/api/v1/workspaces/{wid}/terminals/{tid}/ws` | 终端双向 PTY WebSocket 流（含 VT 快照与 `resize_echo`） |
| GET | `/api/v1/workspaces/{wid}/diff` | 采集 worktree Diff |
| POST | `/api/v1/workspaces/{wid}/diff/revert-hunk` | 单 Hunk 真实还原 |
| POST | `/api/v1/workspaces/{wid}/review` · `/send-back` | 提交评审结论 / 行内批注回传并推进 Epoch |
| GET / POST / DELETE | `/api/v1/workspaces/{wid}/review-loop` | 查询 / 开始 / 停止审查循环（POST `/continue` 继续或把意见发给作者） |
| POST | `/api/v1/workspaces/{wid}/git/commit` · `/merge` | 就地提交改动 / 合并分支回基线分支 |
| GET / POST | `/api/v1/workspaces/{wid}/git/pr` | 查询或创建 GitHub Pull Request |
| POST | `/api/v1/state/save` | 立即持久化会话快照 |
| POST | `/api/v1/hook` | 接收 `hivettyctl hook` 上报的 Agent 状态事件 |
| GET / PUT | `/api/v1/settings` | 查询 / 修改 daemon 设置（Agent 干活时不让电脑睡眠） |
| GET / PUT | `/api/v1/remote` | 查询 / 修改远程访问设置（仅限本机回环访问） |
| POST / DELETE | `/api/v1/remote/pairing` · `/api/v1/remote/devices/{id}` | 生成一次性配对码 / 移除已配对设备（仅限本机回环访问） |

</details>

## 目录结构

<details>
<summary>展开目录说明</summary>

```text
hivetty/
├── main.go                    MyGo 原生 GUI：侧栏工作区列表 / 分组 / 快捷键 / 菜单 / 窗口入口
├── panel_tabs.go              统一分屏 Panel Tab 模型（终端 / Diff / WebView / 文件）、侧边自动分屏与拖拽移动
├── terminal_workspace.go      递归分屏树、多 Tab 终端渲染、退出恢复栏、OSC 通知处理
├── terminal_links.go          流式 OSC 8 链接清洗、⌘+Hover 目标预览胶囊与 MR / PR 自动识别
├── diff_drawer.go             Diff 评审面板：文件树筛选、对比视图、Minimap 与批注回流
├── diff_actions_ui.go         Diff 底栏操作：单 Hunk 还原、Commit、创建 PR 与合并归档
├── review_loop_ui.go          审查循环：开始弹窗、Diff 顶部的状态条与行内意见
├── web_preview.go             多实例内置 WebView 预览 Panel Tab 与地址栏控制
├── file_preview.go            文件源码与 Markdown 双模查看 Panel Tab
├── new_workspace_modal.go     新建 Worktree / Agent 工作区弹窗（⇧⌘N）
├── session_restore.go         会话快照采集与 --resume 一键恢复
├── sidebar_and_theme.go       多仓库分组折叠与浅色 / 深色 / 跟随系统外观切换
├── terminal_scheme.go         终端配色方案：内置与自定义方案的读取，并由方案推算主窗口界面配色
├── i18n.go / i18n_en.go       界面语言：中文原文经 tr 显示，英文译文表与语言切换
├── agent_settings.go          本机 CLI Coding Agent 扫描列表、接入开关与一键安装弹窗
├── palette_and_notify.go      命令面板（⌘P）、通知中心、macOS 原生桌面通知与 Hook 检查
├── paste_image.go             剪贴板截图落盘与 Finder 文件路径粘贴
├── design_tokens.go           设计语言 v2 集中式语义色板与几何/字号 Token
├── font.go                    系统字体栈（SF Mono / Menlo）、行高与设置弹窗（⌘,）
├── layout_state.go            分屏布局、Panel Tab 与本地状态持久化
├── update.go                  原生自动更新配置与偏好同步
├── cli_install.go             一键安装 CLI 到 PATH 与内置命令行分发
├── daemon_bootstrap.go        GUI 自动拉起 / 连接 hivettyd 与环境隔离
├── remote_settings.go         设置弹窗「远程访问」分页：开关、绑定地址、中继、配对二维码与设备列表
├── wsgui.go                   GUI 终端 WebSocket 连接、尺寸握手同步与 resize_echo 队列
├── mygo.json                  应用包配置（Hivetty / dev.hivetty.app）
├── resources/                 品牌标记、字标（logo*.svg）与桌面图标（icon.svg / icon.png）
├── docs/
│   ├── design.md              产品 UI 设计语言 v2
│   ├── images/               README 配图
│   ├── brand.md               品牌规范与视觉规则（可视预览 docs/brand.html）
│   └── RELEASING.md           macOS 签名、公证与自动更新发版说明
├── client/                    daemon Go 客户端
├── ctl/                       控制面 CLI 命令（ls / split / run / capture / send / wait / review）
├── mcp/                       JSON-RPC 2.0 Stdio MCP Server
├── server/                    daemon HTTP + WebSocket + SSE 路由处理器
├── remote/                    远程访问网关：设备配对、消息协议、中继连接与端到端加密、本机管理接口与内嵌手机网页（web/）
├── relay/                     中继（Cloudflare Worker + Durable Object），可选，自行部署
├── cmd/
│   ├── hivettyd/              headless daemon 入口
│   └── hivettyctl/            CLI 客户端与 hook 子命令入口
└── engine/                    核心引擎（workspace / worktree / hooks / shims / pty / osc7501 / vtscreen / diff）
```

</details>

## 开发与验证

```sh
test -z "$(gofmt -l .)"
go vet ./...
go tool mygo vet .
go test -count=1 ./...
go build -o /tmp/hivetty .
go build -o /tmp/hivettyd ./cmd/hivettyd
go build -o /tmp/hivettyctl ./cmd/hivettyctl
```

界面改了以后，用这条命令重出产品截图（演示数据，不开窗口）：

```sh
HIVETTY_SCREENSHOTS=/tmp/shots go test -count=1 -run TestProductScreenshots .
```

## 打赏

如果 Hivetty 帮到了你，可以扫码请我喝杯咖啡，金额随意。

<img src="docs/images/wechat.png" alt="微信收款码" width="200">

打赏为自愿馈赠，不提供任何商品或服务，也不解锁任何功能。

## License

MIT
