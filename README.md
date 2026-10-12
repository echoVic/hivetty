# agentor

**并行 agent 编排工作台 —— 用 Go 和 MyGo 打造、以引擎为中心的轻量 ADE。**

让任意 CLI 编程 agent（Claude Code、Codex、OpenCode……）各自在独立的 git worktree 中并行工作，
实时观察它们。**一个 Go 二进制，几十 MB 内存，无 Electron。**

> 当前能力：引擎（worktree 编排 + 并行 agent 进程管理 + 输出流订阅 + diff 评审/合并）+
> 两种前端 —— headless daemon（REST + SSE API）+ MyGo 原生 GUI（daemon 客户端）、CLI。

## 为什么值得看

| 对比 | Orca（Electron + TS） | agentor（Go + MyGo） |
| --- | --- | --- |
| 运行时 | 自带 Chromium，安装包上百 MB | 系统 WebView / 原生 GPU 渲染 |
| 二进制 | ~100MB+ | ~7MB 量级 |
| 空闲内存 | ~200MB+ | 原生 UI ~44MB / webview ~62MB |
| 空闲 CPU | 有后台常驻开销 | 0% |
| 架构 | App 为中心 | **引擎（headless）与 UI 分离**，已提供 REST/SSE API |

## 演示

两个 demo-agent 各自在独立 worktree（`feat/task-1`、`feat/task-2`）中并行"修复 Bug"：

![运行中](docs/demo-running.jpg)

完成后状态流转为"已完成"，终端保留完整日志：

![完成](docs/demo-screenshot.jpg)

## 架构

```
┌─ 前端（三种，共用同一套引擎）────────────────────┐
│                                                  │
│  A. MyGo 原生 GUI（main.go）— daemon 客户端      │
│     任务列表 │ 终端（SSE 实时输出） │ diff 视图   │
│     评审条：通过 / 打回 / 合并                    │
│                                                  │
│  B. headless daemon（cmd/agentord）              │
│     REST: /api/tasks...  SSE: /api/tasks/{id}/stream│
│                                                  │
│  C. CLI（cmd/agentorctl）                        │
│     list / status / tail / start / stop / diff   │
│     / review / merge                             │
└──────────────┬───────────────────────────────────┘
               │  REST + SSE
┌──────────────▼───────────────────────────────────┐
│ engine 包（纯 Go，零 UI 依赖）                    │
│  · git 仓库初始化 / 独立 worktree 编排            │
│  · Runner：并行 agent 管理（CLI 进程 或 进程内 RunFunc）│
│  · 输出环形缓冲 + 订阅流（SSE/终端共用）          │
│  · 任务状态机：pending → running → done/failed   │
│  · 重启语义：done/failed 后可重新 Start，输出清空 │
│  · diff 采集（三源合并） / 评审 / 合并回 main      │
│  · 内置 lightweight agent（可选）：进程内 agent 循│
│      环 —— LLM 决定 → worktree 内执行工具 → 回喂 │
└──────────────────────────────────────────────────┘
```

- **API-first**：引擎以 daemon 形态对外暴露 REST + SSE，GUI/CLI/CI 只是不同的客户端。
- **评审工作流**：任务完成后在 worktree 上采集 diff（工作区 + 暂存区 + 相对 main 的提交，含未跟踪文件），评审打上 approved/rejected 结论，通过后一键合并回 main（冲突自动回滚，主仓库保持干净）。
- **BYO agent，两种形态**：
  - **CLI 型（主路径）**：agentor 真实运行 Claude Code / Codex / OpenCode 等 agent CLI（prompt 作为命令末参注入，worktree 内执行），并通过环境变量让它们直连自定义端点（base URL + API key）。
  - **内置 lightweight agent（可选）**：没有现成 CLI 时，引擎内置的进程内 agent 循环（OpenAI-compatible / Anthropic Messages 双协议 + worktree 内工具集）可直接接任意 LLM API。

## 快速开始

要求：Go 1.27.1+。Linux 原生 UI 需要 GTK3 运行时。

### 方式一：headless daemon + MyGo GUI（推荐）

```sh
go run ./cmd/agentord -demo -port 18080          # 起 daemon（自动初始化并并行拉起 2 个 demo-agent）
go run . 127.0.0.1:18080                         # GUI：daemon 客户端（任务列表 / 终端 / diff / 评审 / 合并）
```

### 方式二：headless daemon + CLI（API-first）

```sh
go run ./cmd/agentord -demo -port 18080          # 起 daemon
go run ./cmd/agentorctl list                     # 看任务
go run ./cmd/agentorctl tail task-1              # 实时跟踪某个任务的输出
go run ./cmd/agentorctl diff task-1              # 查看改动（文件级统计）
go run ./cmd/agentorctl review task-1 approve -n "实现合理"   # 评审通过
go run ./cmd/agentorctl merge task-1             # 合并回 main
```

daemon 默认绑定 `127.0.0.1:18080`，`--demo` 会自动完成：
1. 初始化演示仓库：`~/.cache/agentor-demo/repo`（幂等）
2. 创建两个 worktree：`wt-task-1`（`feat/task-1`）、`wt-task-2`（`feat/task-2`）
3. 并行启动 demo-agent，输出经 SSE 实时推送

### agentorctl 子命令

```
agentorctl agents               列出已注册 agent（含可用性）
agentorctl create <名称> -agent <agent> -p "<prompt>" [-branch <分支>]   创建任务
agentorctl list                列出所有任务（表格，含评审结论）
agentorctl status <id>         查看单个任务详情（含评审）
agentorctl tail <id>           跟踪实时输出（Ctrl+C 退出）
agentorctl start <id>          启动 / 重跑任务
agentorctl stop <id>           停止任务
agentorctl diff <id>           查看任务 worktree 的改动统计
agentorctl review <id> approve [-n 备注]   评审通过（带可选备注）
agentorctl review <id> reject  [-n 备注]   评审打回
agentorctl merge <id>          把已评审通过的分支合并回 main
```

### HTTP API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/healthz` | 存活探针，返回 repo 路径 |
| GET | `/api/agents` | 已注册 agent 列表（CLI + 内置 lightweight，含可用性探测；key 永不返回） |
| POST | `/api/tasks` | 创建任务（body: `{"name","prompt","agent","branch?","id?"}`），agent 为内置 lightweight 型时以进程内 agent 循环运行；自动建 worktree + 登记为 pending |
| GET | `/api/tasks` | 所有任务（含 review 结论） |
| GET | `/api/tasks/{id}` | 单个任务 |
| POST | `/api/tasks/{id}/start` | 启动 / 重跑（done 后重跑会清空输出） |
| POST | `/api/tasks/{id}/stop` | 停止 |
| GET | `/api/tasks/{id}/stream` | SSE：`snapshot` → `output`* → `exit`（完成后关闭） |
| GET | `/api/tasks/{id}/diff` | 采集 worktree 改动（文件级 numstat + 完整 diff 文本 + 逐文件 `content` 片段） |
| GET/POST | `/api/tasks/{id}/review` | 查 / 提交评审结论（body: `{"verdict":"approve|reject","note":"…"}`，非法结论 400） |
| POST | `/api/tasks/{id}/merge` | 合并分支回 main（运行中 409；已合并幂等 409；冲突自动回滚并返回错误） |

SSE 事件示例（多行输出按 SSE 规范逐行加 `data:` 前缀）：

```
event: snapshot
data: {"id":"task-1","name":"修复登录 Bug","status":"running","exitCode":-1,"review":{"verdict":"","note":""}}

event: output
data: [demo-agent] 任务：修复登录 Bug
data: ▶ 分析仓库结构…
data: …

event: exit
data: {"id":"task-1","status":"done","exitCode":0}
```

## 接入真实 agent（一键配置）

agentor 内置 agent 注册表：**demo**（模拟 agent，恒可用）+ 自动探测 PATH 里的
**claude / codex / opencode**（找到即注册）+ 通过 `-apiagent` 注册的
**内置 lightweight agent**（可选，不依赖本机 CLI）。
`agentorctl agents` 可查看全部 agent 及其可用性。
引擎只要求 agent 是"能在 worktree 目录里运行的命令行程序"，prompt 会作为命令的
最后一个参数注入。

### 方式一：直接用已注册的 agent 创建任务

```sh
go run ./cmd/agentord -demo=false -repo /path/to/repo    # 起 daemon（非 demo，用你的仓库）
go run ./cmd/agentorctl agents                            # 看注册了哪些 agent
go run ./cmd/agentorctl create "新增支付回调" -agent claude -p "实现支付回调接口并补充测试"
go run ./cmd/agentorctl start <id>                        # 启动
go run ./cmd/agentorctl tail <id>                         # 实时跟踪
go run ./cmd/agentorctl diff <id> && review/merge         # 评审闭环
```

claude 默认以 `-p`（非交互）运行，自动写文件需按你的安全策略追加权限参数，
例如 `-agent claude:/path/to/claude:-p:--permission-mode:acceptEdits`。

### 方式二：注册自定义 agent（任意 CLI）

```sh
go run ./cmd/agentord -demo=false -repo /path/to/repo \
  -agent myagent=/opt/bin/my-agent:-p:--verbose
go run ./cmd/agentorctl create "我的任务" -agent myagent -p "帮我干这个"
```

`-agent` 可重复指定多个；格式为 `name=bin[:arg[:arg…]]`。

### 方式三：真实 agent + 自定义 base URL / API key（推荐用于已有 agent 的场景）

很多真实 coding agent 原生支持"自定义端点 + API key"直连，不需要 OAuth 登录：
Claude Code 认 `ANTHROPIC_BASE_URL` + `ANTHROPIC_API_KEY`（可指向兼容网关/代理），
OpenCode / Codex 也有各自的 provider 配置。agentor 用 `-agentenv` 把这些环境变量
注入到真实 agent 子进程——**编排的是真实 agent，不是自研循环**：

```sh
# 方式 A：按 agent 注入（多个变量写多条 -agentenv）
go run ./cmd/agentord -demo=false -repo /path/to/repo \
  -agentenv claude=ANTHROPIC_BASE_URL=https://your-gateway.example.com \
  -agentenv claude=ANTHROPIC_API_KEY=sk-xxx \
  -agentenv codex=OPENAI_BASE_URL=https://your-gateway.example.com/v1 \
  -agentenv codex=OPENAI_API_KEY=sk-xxx
go run ./cmd/agentorctl create "实现支付回调" -agent claude -p "实现支付回调接口并补充测试"
go run ./cmd/agentorctl start <id> && tail <id>
```

```sh
# 方式 B：直接 export（daemon 子进程自动继承），适合单端点场景
export ANTHROPIC_BASE_URL=https://your-gateway.example.com
export ANTHROPIC_API_KEY=sk-xxx
go run ./cmd/agentord -demo=false -repo /path/to/repo
go run ./cmd/agentorctl create "实现支付回调" -agent claude -p "…"
```

claude 自动写文件需追加权限参数（非交互直连场景），例如
`-agent claude:/path/to/claude:-p:--permission-mode:acceptEdits`。

### 方式四（可选）：内置 lightweight agent（不依赖本机 CLI）

没有现成 agent CLI、但有一个 OpenAI-compatible / Anthropic Messages API 时，
可用引擎内置的进程内 agent 循环（工具：读/写文件、列目录、跑命令，限定 worktree）：

```sh
export AGENTOR_API_KEY=sk-xxx                # 或按 agent 单独设置 AGENTOR_DEEPSEEK_API_KEY
go run ./cmd/agentord -demo=false -repo /path/to/repo \
  -apiagent deepseek=openai:deepseek-chat:https://api.deepseek.com/v1
go run ./cmd/agentorctl agents                # deepseek 已注册（内置 lightweight 型）
go run ./cmd/agentorctl create "实现支付回调" -agent deepseek -p "…"
go run ./cmd/agentorctl start <id>            # 引擎直接与 LLM API 对话完成 agent 循环
```

它复用同一套 worktree / 状态机 / diff / 评审 / 合并，与 CLI 型任务形态一致。

### API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/agents` | 列出已注册 agent（CLI + 内置 lightweight，含可用性；key 永不返回） |
| POST | `/api/tasks` | 创建任务（body: `{"name","prompt","agent","branch?","id?"}`）→ 建 worktree + 登记为 pending |

<!-- 原有替换 demo-agent 的说明保留如下，作为兜底手写路径 -->
替换 demo-agent 的旧方式（手写 TaskSpec）：

```go
specs := []engine.TaskSpec{
    {ID: "task-1", Name: "修复登录 Bug", Branch: "feat/task-1",
     Command: []string{"codex", "exec", "修复登录 Bug，并补充回归测试"}},
    {ID: "task-2", Name: "新增支付回调", Branch: "feat/task-2",
     Command: []string{"opencode", "run", "实现支付回调接口"}},
}
```

daemon 自定义仓库：`agentord -demo=false -repo /path/to/repo`，之后通过 API 手动 Add/Start。

## 目录结构

```
agentor/
├── main.go                 MyGo 原生 UI：daemon 客户端（任务列表 / 终端 / diff / 评审 / 合并）
├── main_test.go            视图状态与标签测试
├── main_feed_test.go       终端 Conn+Feed 渲染测试（SSE 输出注入）
├── client/                 daemon 的 Go 客户端（REST + SSE 解析，多行 data 累积）
├── cmd/
│   ├── agentord/           headless daemon（REST + SSE）+ handler 测试
│   └── agentorctl/         daemon 的 CLI 客户端（list/status/tail/start/stop/diff/review/merge）
├── engine/                 核心引擎（纯 Go，零 UI 依赖）
│   ├── engine.go           git 仓库初始化 / worktree 编排 / 任务模型
│   ├── apiagent.go         内置 lightweight agent（可选）：进程内 agent 循环执行器
│   │                         + 工具集（read/write/list/run_command，限定 worktree）
│   ├── runner.go           Runner：进程/进程内任务管理、输出环形缓冲、订阅流、状态机、评审记录
│   ├── ringbuf.go          线程安全环形缓冲（保留最近 64KB 输出）
│   ├── diff.go             diff 采集（三源合并）/ 评审结论 / 合并回 main（冲突回滚）
│   ├── demo.go             演示环境一键准备（GUI 与 daemon 共用）
│   ├── demo_agent.go       内置 demo-agent 脚本（embed）
│   └── scripts/demo-agent.sh   模拟 coding agent 行为的演示脚本
└── docs/                   演示截图
```

## 路线图（方向）

- [x] 引擎：worktree 编排 + 并行 agent + 状态机
- [x] Runner：进程管理、输出订阅流、重启语义
- [x] headless daemon：REST + SSE API，引擎/UI 彻底分离
- [x] diff 评审工作流：三源 diff 采集 / approve / reject / 合并回 main（冲突回滚）
- [x] GUI 改连 daemon：SSE 实时输出渲染、diff 视图、评审条（通过/打回/合并）
- [x] diff 内容逐文件预览：左文件列表点选 + 右侧逐行着色（hunk 青 / 新增绿 / 删除玫红）
- [x] 真实 agent 接入：内置注册表（demo + 自动探测 claude/codex/opencode）+ `-agent` 自定义 + `POST /api/tasks` 一键建任务
- [x] 真实 agent + 自定义 base URL/API key：`-agentenv name=KEY=VAL` 注入子进程（Claude Code 直连 ANTHROPIC_BASE_URL 等，无 OAuth 无头直连验证通过）
- [x] 内置 lightweight agent（可选）：`-apiagent name=protocol:model:baseURL` + 环境变量 key，进程内 agent 循环（工具调用、worktree 内执行、回喂），OpenAI-compatible 与 Anthropic Messages 双协议
- [ ] 成本跟踪 / 预算、checkpoint 恢复
- [ ] MyGo 桌面 GUI 打磨（菜单、托盘、快捷键、GUI 内建任务）
- [ ] Web 控制台（UI 设计稿已出）

## License

MIT
