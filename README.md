<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="resources/logo-wordmark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="resources/logo-wordmark.svg">
    <img alt="Hivetty" src="resources/logo-wordmark.svg" height="48">
  </picture>
</p>

# Hivetty

**Native Go + MyGo (Ghostty VT) workspace terminal for running CLI coding agents side by side.**

开箱零配置的 macOS 原生终端工作台：左侧以 **Workspace（工作区）** 为核心组织本地目录与按需开启的 Git Worktree，内置持久化 daemon（`hivettyd`）保存 PTY 会话，通过自动注入 PATH Shims 与 Hooks 感知 Claude Code / Codex 状态并发送桌面通知，并支持内联 Diff 评审与批注回传。

> **一个 Go 原生桌面应用 + Headless Daemon + CLI，几十 MB 内存，无 Electron。**

## 核心特性

- **Workspace 工作区模型**：每个工作区绑定任意本地目录或独立 Git Worktree（支持跨多个 Git 仓库、`⇧⌘N` 创建时自由选择基线分支 `base_branch`），内置主终端与可无限递归分屏/多 Tab 的辅助终端（`⌘D` / `⇧⌘D` / `⌘T` / `⇧⌘Enter`），左侧侧栏以高对比中性炭灰选中态呈现工作区目录、Git 分支与脏状态、Diff 计数、监听端口及 Agent 状态。
- **开箱零配置 Hooks 与原生 OSC 7501 协议**：`hivettyd` 启动时自动在用户缓存目录生成无侵入的 PATH Shims 与 Hooks 包装（支持 Claude Code / Codex），并原生支持 **OSC 7501 Program Status 协议**（`working` 进度条、`blocked` 分类、`sub-tasks` 子任务状态与能力探测），配合桌面通知与 `⇧⌘U` 一键跳往待处理工作区。
- **持久化 Daemon 与无损重连（`libghostty-vt`）**：终端 PTY 由 `hivettyd` 托管，服务端通过无头 `libghostty-vt`（[engine/vtscreen](engine/vtscreen)）维护真实虚拟屏幕状态；GUI 退出或重启后下发精确尺寸 + 完整 VT 快照并用 `ResizeByConn` 同步，配合自动 Session ID 提取与 `--resume` 续接，断线/重启均不花屏、不丢会话。
- **按需 Git Worktree + `.hivetty.json` 生命周期初始化 + Diff 评审流**：按 `⇧⌘N` 可选基线分支创建 Worktree 隔离工作区，自动按仓库 `.hivetty.json` / `.hivetty.local.json` 执行 `symlink`（如 `.env`）、`copy` 与异步 `setup` 初始化脚本；点击侧栏 Diff 计数或按 `⇧⌘G` 打开右侧 Diff 抽屉查看改动，支持逐文件浏览、行内批注回传（Send Back）、合并回对应基线分支与合并后一键归档清理。
- **剪贴板贴图 / Finder 文件直传终端**：在终端按 `⌘V` 粘贴截图图片时自动落盘为 `/tmp/hivetty-paste/paste-*.png` 并填入安全引用路径（自动清理 24 小时前旧图），粘贴或拖入 Finder 文件直接转为 shell 安全引用路径，方便向 Claude Code / Codex / OpenCode 发送 UI 截图与附件。
- **Rex 风格控制面 CLI + Stdio MCP Server**：除 `hivettyctl` 外，已内置 `hivetty ls / split / run / capture / send / wait`（支持环境变量 `HIVETTY_WORKSPACE_ID` 上下文自感知与 `--json`）以及标准 JSON-RPC 2.0 `hivetty mcp` 服务端，便于 Coding Agent 之间直接派活、读屏与协作。

## 快速开始

要求：Go 1.27+（macOS 原生 GUI 基于 `github.com/egoist/mygo` Ghostty VT）。

### 安装

```sh
go install github.com/echoVic/hivetty@latest
go install github.com/echoVic/hivetty/cmd/hivettyd@latest
go install github.com/echoVic/hivetty/cmd/hivettyctl@latest
```

### 方式一：直接启动 Hivetty GUI / 打包 macOS `.app`（推荐）

```sh
go run .                         # 单命令启动：自动连接/拉起 daemon 并打开默认本地工作区
go run . /path/to/project        # 指定仓库或任意目录启动
go tool mygo build               # 构建 build/Hivetty.app 与安装包
```

从 `Hivetty.app` 启动后，可通过菜单栏或命令面板（`⌘P`）一键执行 **安装 CLI 命令到 PATH (`hivetty`)**，也可在终端运行：

```sh
/Applications/Hivetty.app/Contents/MacOS/Hivetty install-cli
```

### 方式二：分离运行 Headless Daemon + GUI / CLI

```sh
go run ./cmd/hivettyd -demo -port 18080             # 启动带演示工作区的 daemon
go run . -addr 127.0.0.1:18080                      # GUI 连接已运行的 daemon
go run ./cmd/hivettyctl workspaces list             # CLI 查看所有工作区
```

### Rex 风格控制面 CLI & `hivettyctl` 常用命令

安装 CLI 到 PATH 后，可在任意工作区终端里免参数操作当前/其他工作区：

```sh
hivetty ls --json                                   # 列出全部工作区与状态
hivetty split -dir horizontal -title "test"         # 在当前工作区拆分新窗格
hivetty run -wait -- go test ./...                  # 在新窗格执行命令并等待退出码与输出
hivetty capture --lines 80                          # 读取终端尾部输出快照
hivetty send "请继续执行\n"                         # 向指定终端注入输入
hivetty wait -state done,blocked -timeout 120s      # 阻塞等待 Agent 状态变更
hivetty mcp                                         # 启动 Stdio MCP Server
```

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
hivettyctl workspaces archive <wid>                 # 归档/关闭工作区
```

环境变量：
- `HIVETTY_ADDR`：daemon 地址（默认 `127.0.0.1:18080`）
- `HIVETTY_WORKSPACE_ID`：当前工作区 ID（由 `hivettyd` 自动注入子进程）
- `HIVETTY_TERMINAL_ID`：当前终端 ID

### 主要 HTTP / WebSocket API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/healthz` | 存活探针与仓库信息 |
| GET | `/api/v1/agents` | 已注册与可用 Agent 列表 |
| GET/POST | `/api/v1/workspaces` | 列出 / 新建工作区 |
| GET | `/api/v1/workspaces/{wid}` | 获取单个工作区状态与终端列表 |
| PATCH | `/api/v1/workspaces/{wid}` | 重命名工作区或更新 `status_text` |
| DELETE | `/api/v1/workspaces/{wid}` | 归档/关闭工作区 |
| POST | `/api/v1/workspaces/{wid}/restart` | 重启工作区主终端（支持 `--resume` 续接） |
| POST | `/api/v1/workspaces/{wid}/run` | 在新窗格/终端执行命令（支持 `wait` / `split`） |
| GET | `/api/v1/events` | daemon 实时 SSE 状态与分屏事件流 |
| POST | `/api/v1/workspaces/{wid}/notify` | 发送通知与未读标记 |
| POST | `/api/v1/workspaces/{wid}/read` | 清除未读通知计数 |
| GET/POST | `/api/v1/workspaces/{wid}/terminals` | 列出 / 新增工作区终端标签 |
| GET | `/api/v1/workspaces/{wid}/terminals/{tid}/output` | 读取终端清洗后尾部输出快照 |
| DELETE | `/api/v1/workspaces/{wid}/terminals/{tid}` | 关闭工作区指定辅助终端 |
| GET | `/api/v1/workspaces/{wid}/terminals/{tid}/ws` | 终端双向 PTY WebSocket 流（含 VT 快照与 `resize_echo`） |
| GET | `/api/v1/workspaces/{wid}/diff` | 采集 worktree Diff |
| POST | `/api/v1/workspaces/{wid}/review` | 提交评审结论 |
| POST | `/api/v1/workspaces/{wid}/send-back` | 行内批注回传并推进 Epoch |
| POST | `/api/v1/workspaces/{wid}/merge` | 合并分支回基线分支 |
| POST | `/api/v1/hook` | 接收 `hivettyctl hook` 上报的 Agent 状态事件 |

### Worktree 生命周期初始化（`.hivetty.json` / `.hivetty.local.json`）

在 Git 仓库根目录放置 `.hivetty.json`（及可选个人覆盖 `.hivetty.local.json`），新建 Worktree 时会自动在启动终端前执行 `symlink` / `copy`（不覆盖已有文件、校验路径不越权），随后在后台按序执行 `setup` 命令并在侧栏显示进度：

```json
{
  "worktree": {
    "symlink": [".env", ".env.local"],
    "copy": [".vscode/settings.json"],
    "setup": ["pnpm install --frozen-lockfile"]
  }
}
```

## 目录结构

```
hivetty/
├── main.go                    MyGo 原生 GUI：侧栏工作区列表 / 快捷键 / 菜单 / 窗口入口
├── paste_image.go             剪贴板 PNG 落盘与 Finder 文件路径粘贴（OnPaste）
├── design_tokens.go           设计语言 v2 集中式语义色板与几何/字号 Token
├── font.go                    系统字体栈（SF Mono / Menlo）、行高与字体设置弹窗（⌘,）
├── terminal_workspace.go      递归分屏树、多 Tab 终端渲染、退出恢复栏、OSC 通知处理
├── new_workspace_modal.go     新建工作区 / Worktree / Agent 弹窗（⇧⌘N，可选基线分支）
├── diff_drawer.go             右侧 Diff 评审抽屉、行内批注与合并操作
├── palette_and_notify.go      命令面板（⌘P）、通知中心、macOS 原生桌面通知与 Hook 检查
├── layout_state.go            分屏布局与本地状态持久化
├── daemon_bootstrap.go        GUI 自动拉起 / 连接 hivettyd 与内嵌回退
├── wsgui.go                   GUI 终端 WebSocket 连接、尺寸握手同步与 resize_echo 队列
├── mygo.json                  应用包配置（Hivetty / dev.hivetty.app）
├── resources/                 品牌标记与字标（logo*.svg）与桌面图标（icon.svg / icon.png）
├── docs/design.md             产品 UI 设计语言 v2：石墨深灰 / 炭灰选中 / 薄荷点缀 / ANSI 16 色
├── docs/brand.md              品牌规范：标记 / 图标 / 字标 / 色板 / 使用规则（可视预览 docs/brand.html）
├── client/                    daemon Go 客户端（workspaces / agents / diff / review / events）
├── ctl/                       Rex 风格 CLI 控制面（ls / split / run / capture / send / wait）
├── mcp/                       JSON-RPC 2.0 Stdio MCP Server
├── server/                    daemon HTTP + WebSocket + SSE 路由处理器
├── cmd/
│   ├── hivettyd/              headless daemon 入口
│   └── hivettyctl/            CLI 客户端与 hook 子命令入口
└── engine/                    纯 Go 核心引擎（workspace / worktree / hooks / shims / pty / osc7501 / vtscreen / diff）
```

## 开发与验证

```sh
go build -o /tmp/hivetty .
go build -o /tmp/hivettyd ./cmd/hivettyd
go build -o /tmp/hivettyctl ./cmd/hivettyctl
go vet ./...
go tool mygo vet .
go test -v ./...
```

## License

MIT
