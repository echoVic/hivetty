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

- **Workspace 工作区模型**：每个工作区绑定任意本地目录或独立 Git Worktree（支持跨多个 Git 仓库与 `main`/`master` 等任意默认主分支），内置主终端与可分屏/多 Tab 的辅助终端（`⌘D` / `⇧⌘D` / `⌘T`），左侧侧栏实时展示工作区目录、Git 分支与脏状态、Orca Diff `+add −del` 变更徽章、监听端口及 Agent 状态。
- **开箱零配置 Hooks 感知**：`hivettyd` 启动时自动在用户缓存目录生成无侵入的 PATH Shims 与 Hooks 包装（支持 Claude Code / Codex），无需手工改全局配置文件，即可感知 `working` / `blocked` / `done` / `exited` 状态并触发系统通知。
- **持久化 Daemon 架构**：终端 PTY 由 `hivettyd` 托管，GUI 退出或重启后可无损重连恢复所有运行中的工作区与终端历史；单命令 `hivetty` 或双击 `Hivetty.app` 均会自动补全环境变量并连接/拉起本地 daemon。
- **按需 Git Worktree + Diff 评审流**：按 `⇧⌘N` 可选择任意 Git 仓库创建 Worktree / Agent 隔离工作区；点击侧栏 `+add −del` 徽章或按 `⇧⌘G` 打开右侧 Diff 抽屉查看改动，支持逐文件浏览、行内批注回传（Send Back）、合并回主分支与合并后一键归档清理。
- **多端协同（API-first）**：`hivetty`（MyGo 原生 GUI）、`hivettyd`（REST + WebSocket daemon）、`hivettyctl`（CLI 客户端）共用同一套纯 Go `engine` 引擎。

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

### `hivettyctl` 常用命令

```sh
hivettyctl agents                                   # 列出已注册与探测到的本机 CLI Agent
hivettyctl workspaces list                          # 列出所有工作区（简写：hivettyctl ws list）
hivettyctl workspaces new -name feat -kind worktree -agent claude
hivettyctl workspaces attach <wid> [tid]            # 交互式 attach 到指定工作区终端
hivettyctl workspaces term <wid>                    # 为工作区新增一个 shell 终端
hivettyctl workspaces rename [<wid>] <name>         # 重命名工作区
hivettyctl workspaces status [<wid>] [text]         # 更新工作区侧栏状态标签
hivettyctl workspaces notify -title "..." <message> # 发送通知与未读标记
hivettyctl workspaces read [<wid>]                  # 清除未读通知计数
hivettyctl workspaces diff <wid>                    # 查看 worktree 改动统计
hivettyctl workspaces merge <wid>                   # 合并分支回 main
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
| POST | `/api/v1/workspaces/{wid}/restart` | 重启工作区主终端 |
| POST | `/api/v1/workspaces/{wid}/notify` | 发送通知与未读标记 |
| POST | `/api/v1/workspaces/{wid}/read` | 清除未读通知计数 |
| GET/POST | `/api/v1/workspaces/{wid}/terminals` | 列出 / 新增工作区终端标签 |
| DELETE | `/api/v1/workspaces/{wid}/terminals/{tid}` | 关闭工作区指定辅助终端 |
| GET | `/api/v1/workspaces/{wid}/terminals/{tid}/ws` | 终端双向 PTY WebSocket 流 |
| GET | `/api/v1/workspaces/{wid}/diff` | 采集 worktree Diff |
| POST | `/api/v1/workspaces/{wid}/review` | 提交评审结论 |
| POST | `/api/v1/workspaces/{wid}/send-back` | 行内批注回传并推进 Epoch |
| POST | `/api/v1/workspaces/{wid}/merge` | 合并分支回 main |
| POST | `/api/v1/hook` | 接收 `hivettyctl hook` 上报的 Agent 状态事件 |

## 目录结构

```
hivetty/
├── main.go                    MyGo 原生 GUI：侧栏工作区列表 / 快捷键 / 菜单 / 窗口入口
├── terminal_workspace.go      递归分屏树、多 Tab 终端渲染、退出恢复栏、OSC 通知处理
├── new_workspace_modal.go     新建工作区 / Worktree / Agent 弹窗（⇧⌘N）
├── diff_drawer.go             右侧 Diff 评审抽屉、行内批注与合并操作
├── palette_and_notify.go      命令面板（⌘K）、通知中心、macOS 原生桌面通知与 Hook 检查
├── layout_state.go            分屏布局与本地状态持久化
├── daemon_bootstrap.go        GUI 自动拉起 / 连接 hivettyd 与内嵌回退
├── wsgui.go                   GUI 终端 WebSocket 连接与双向字节转发
├── mygo.json                  应用包配置（Hivetty / dev.hivetty.app）
├── resources/                 品牌标记与字标（logo*.svg）与桌面图标（icon.svg / icon.png）
├── docs/design.md             产品 UI 设计语言：中性表面 / 薄荷动作 / 蜂蜜等待 / 状态矩阵
├── docs/brand.md              品牌规范：标记 / 图标 / 字标 / 色板 / 使用规则（可视预览 docs/brand.html）
├── client/                    daemon Go 客户端（workspaces / agents / diff / review）
├── server/                    daemon HTTP + WebSocket 路由处理器
├── cmd/
│   ├── hivettyd/              headless daemon 入口
│   └── hivettyctl/            CLI 客户端与 hook 子命令入口
└── engine/                    纯 Go 核心引擎（workspace / worktree / hooks / shims / pty / diff）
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
