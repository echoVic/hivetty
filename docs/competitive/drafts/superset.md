# Superset（superset.sh / docs.superset.sh）

> 调研日期：2026-10-12。证据分级：【已证实】= 官方 docs/官网一手；【推测】= 二手/推断。
> **先确认是哪个产品**：是 superset.sh，一个"IDE for multi-agent development"桌面 app，**不是 Apache Superset（BI 工具，apache/superset）**。同名不同项目。
> 创始团队：Kiet Ho、Satya Patel、Avi Peltz（前 YC 公司 CTO），产品跑在 Vercel 上。桌面 app free forever，BYO agent 订阅。
> 站点：https://superset.sh ；文档：https://docs.superset.sh

## 1. 核心组织单位
【已证实】五概念（"The Superset Model"）：**Project（repo checked out on a host）→ Workspace（从 host checkout 分叉出的 branch/worktree）→ Agent session → Tasks & PRs → Automations**。
- 左侧栏导航：New Workspace / Search / Workspaces / Automations / Tasks & PRs；下方 PROJECTS 分组 pinned repos（截图见 `img/superset-home.png`）。
- 关键定义（CLI 文档原文）："A project is a repository checked out on a host. Projects are host-owned... Workspaces branch off a host's checkout."
来源：https://docs.superset.sh/ ；https://docs.superset.sh/cli/cli-reference

## 2. 和 agent 的交互方式
【已证实】**首页是聊天式 composer，但底下挂着持久可写终端 daemon——既是 chat 发起，又是真 PTY。**
- 首页 "What should we build next?"：输入框 "What do you want to do?"，右侧选 agent（Claude）/ model（Default）/ host（MacBook Pro ⊕）/ branch（main）。下面给快捷 prompt（"Set up this project for Superset"、"Explain to me how this repository works"、"Find a small bug in this codebase and fix it"）。
- **Race agents on one task**：same prompt → 多 agent → isolated branches → merge the best diff。
- 底层是 **terminal daemon**（见第 5 条），支持 split-pane，可写。
来源：https://docs.superset.sh/ （首页截图）；https://www.mintlify.com/superset-sh/superset

## 3. 窗口布局与信息架构
【已证实】左栏导航（New Workspace/Search/Workspaces/Automations/Tasks&PRs + PROJECTS pinned 树）+ 中间主区（composer / 工作台）。截图：左侧 projects（acme-web、Superset）下挂 `local` 子项，主区中央是大 composer。
来源：https://docs.superset.sh/ （`img/superset-home.png`）

## 4. diff、评审、PR/合并流程
【已证实】
- **Built-in diff viewer**："Inspect and edit agent changes without leaving the app"。
- **Review and ship**："Stage, commit, push, and open PRs from the built-in diff viewer."
- Tasks & PRs 是一等导航项。
来源：https://docs.superset.sh/ ；https://www.freshcrate.ai/projects/superset

## 5. 运行和预览（对 agentor 架构参考价值最高）
【已证实】**本地 host daemon + terminal daemon 分离——和 agentor 的 headless daemon + GUI 架构几乎同构。**
- `superset start --daemon`：spawn 本地 host server binary，轮询 `/trpc/health.check` 最多 10s，写 manifest；**只绑 127.0.0.1**。CLI 和桌面 app 都跟这个 daemon 说话。
- **terminal daemon 独立**："The terminal daemon keeps running after the host server stops, so the next `superset start` picks up the same terminals."（host 重启，终端/agent 会话不丢）。`superset stop --terminals` 才连终端 daemon 一起杀（"ends every terminal and agent on the machine"）。
- 配置 `~/.superset/config.json`；安装根 `~/.local/share/superset`；CLI 自动更新（`--auto-update` 每小时查 release）。
- 鉴权：浏览器 OAuth 存 ~/.superset/config.json；或 `--api-key sk_live_…`（CI 用）。
- **Terminal scripts（原 presets）**：`.superset/config.json` 里的 setup/run/teardown 生命周期脚本，execution-mode = new-tab / split-pane / new-tab-split-pane / sequential。即"workspace preset"（自动装依赖、起 dev）。
- **跨设备 relay**：workspaces 可以 hosted on another machine，通过 relay 访问（"Work across devices"）。
- CLI Beta；另有 **TypeScript SDK** 和 **MCP Server**（让 agent 反过来驱动 Superset）。
来源：https://docs.superset.sh/cli/cli-reference ；https://docs.superset.sh/sdk/reference

## 6. 支持哪些 agent、怎么接入
【已证实】Claude Code、Codex、Amp、Gemini 等，或 built-in chat。
- CLI：`superset workspaces create --agent <preset 如 "claude" | HostAgentConfig UUID> --prompt ... [--command 一次性 shell]`。
- `--command` 是在 workspace 目录跑一次性 shell，与 `--agent/--prompt` 独立。
来源：https://docs.superset.sh/cli/cli-reference ；https://docs.superset.sh/sdk/reference

## 7. 值得 agentor 借鉴的差异点 + 技术栈
【已证实/推测】技术栈：桌面 app + 本地 host server（**tRPC**，`/trpc/health.check`）+ 独立 terminal daemon；文档里出现 `bun run dev`，【推测】app 侧用 Bun/TypeScript。
对 agentor 最值钱的三点：
1. **host daemon 与 terminal daemon 分离**：GUI/backend 可重启而 PTY 会话不丢——agentor 的 headless daemon 设计应直接抄这个生命周期。
2. **Project(host-owned) → Workspace(branch) 两级抽象**，外加 Automations（定时唤醒，"wake up to a reviewable workspace"）。
3. **三入口**：桌面 GUI + CLI + TypeScript SDK + MCP server——让 agent 也能驱动工作台。
来源：https://docs.superset.sh/

## 对 agentor 当前模型的检验
| agentor 现状 | Superset | 判断 |
|---|---|---|
| 任务卡列表 | Projects / Workspaces / Tasks&PRs 导航树（非 kanban） | 形态不同，但"任务"是一等概念 |
| 一次性 prompt | 首页 composer 像一次性，但底下 terminal daemon 可持续交互 | agentor 缺"一次性起手 + 可接续对话" |
| 只读终端 | **可写持久 terminal daemon（split pane），host 重启不丢会话** | **agentor 只读终端 vs Superset 持久可写 PTY = 最大架构差距** |
| diff-评审-合并 | diff viewer 内 stage/commit/push/open PR | 相近，Superset 更顺手 |

**结论**：Superset 是与 agentor **架构同构度最高**的对标（headless local daemon + 桌面 GUI + REST/tRPC + worktree + diff）。它把"terminal daemon 独立、host 重启不丢会话"做成了核心体验，还送 CLI/SDK/MCP 三入口。agentor 当前「只读终端输出」在 Superset 的「持久可写 PTY daemon」面前，是明显的体验降级。agentor 若要差异化，应把 Go daemon 的 PTY 会话持久化做成卖点，而不是停在只读日志。

## 截图清单
- `img/superset-home.png`（750×459，docs 首页截图，已下载）：左栏导航 + Projects pinned + 中央 "What should we build next?" composer。
