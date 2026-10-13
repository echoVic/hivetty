# Vibe Kanban（BloopAI/vibe-kanban，vibekanban.com）

> 调研日期：2026-10-12。证据分级：【已证实】= 官方 README/官网一手；【推测】= 二手/推断。
> 产品定位：Web/本地看板工作台，规划层（kanban issue）+ 执行层（workspace，每个 workspace 一个 agent 的 branch+terminal+dev server）。
> GitHub：https://github.com/BloopAI/vibe-kanban ；站点：https://vibekanban.com

## ⚠️ 状态：公司已关停，项目转开源社区维护
【已证实】2026-04-10 创始人 Louis Knight-Webb 发博客 "Goodbye bloop"：bloop 公司关停，"The Vibe Kanban project will live on, open source and community maintained"。2025-06 发布，自称"第一个做 multi-agent support、diff commenting、live preview、click-to-edit、remote access 的"。远程服务（kanban issues/comments/projects/organisations）关停 30 天后移除，**转纯本地架构**；本地 workspaces 继续可用。
> "the vast majority are free users and we couldn't find a business model"——商业模式失败。
来源：https://www.vibekanban.com/blog/shutdown ；https://github.com/BloopAI/vibe-kanban（README 顶部 "Vibe Kanban is sunsetting"）

## 1. 核心组织单位
【已证实】**两层模型：kanban issue（规划）→ workspace（执行）。**
- 看板列：To Do → In Progress → Review → Done（移动卡片自动触发执行）。
- 一个 issue 建一个 workspace；每个 workspace = 一条独立 git branch/worktree + 一个 terminal + 一个 dev server。
> "Move a task card through To Do → In Progress → Review → Done to automatically create an isolated git worktree, start the linked agent, capture diffs and logs in the UI"（LobeHub skill 描述，与 README 互证）。
来源：https://github.com/BloopAI/vibe-kanban ；https://lobehub.com/skills/neversight-learn-skills.dev-vibe-kanban

## 2. 和 agent 的交互方式
【已证实】**workspace 内是真实终端（spawn agent CLI），评审期可把意见 inline 回灌 agent 会话——是闭环追问，不是只读。**
- 起 workspace：描述任务（一次性 prompt 起手）。
- 评审：在 diff 上留 inline comment，**"send feedback directly to the agent without leaving the UI"**——把反馈发回正在跑/已停的 agent 会话。
- 另有 **click-to-edit**：直接点 UI 元素编辑并回灌。
> README："Review diffs and leave inline comments — send feedback directly to the agent without leaving the UI"。
来源：https://github.com/BloopAI/vibe-kanban

## 3. 窗口布局与信息架构
【已证实】Web UI。左侧 kanban 看板（issue 卡片分列）；点进 workspace 后：分支状态 / 终端 / dev server / **内置浏览器预览（built-in browser with devtools, inspect mode, device emulation）**。
来源：https://github.com/BloopAI/vibe-kanban ；https://www.agentlist.top/en/projects/BloopAI-vibe-kanban/

## 4. diff、评审、PR/合并流程
【已证实，七家里评审闭环最完整】
- diff viewer + **inline comments → 直接回灌 agent**（不用离开 UI）。
- **Create pull requests and merge**：开 PR 时带 AI-generated description，到 GitHub 上 review，merge。
- 可选开 GitHub PR。
来源：https://github.com/BloopAI/vibe-kanban

## 5. 运行和预览
【已证实】`npx vibe-kanban` 一键起（本地 backend + web app）。
- 端口：`PORT`（生产=server 端口 / dev=前端端口）、`BACKEND_PORT`、`FRONTEND_PORT=3000`、`HOST=127.0.0.1`、`MCP_HOST/MCP_PORT`（自带 MCP server）。
- 开发：Rust + Node≥20 + pnpm≥8；`pnpm run dev` 起 backend+web，空白 DB 从 `dev_assets_seed` 复制；`packages/local-web` 是 web app。
- 每 project 可配 custom setup / dev scripts。
- worktree 生命周期：`DISABLE_WORKTREE_CLEANUP` 可关闭 orphan/expired workspace 自动清理（即默认会自动清理孤儿 worktree）。
- 支持远程部署：SSH 打开项目（VSCode Remote-SSH）、Cloudflare/ngrok tunnel、self-hosting Docker（`vibekanban.com/docs/self-hosting/deploy-docker`）。
来源：https://github.com/BloopAI/vibe-kanban（README Development/Environment Variables）

## 6. 支持哪些 agent、怎么接入
【已证实】10+：Claude Code、Codex、Gemini CLI、GitHub Copilot、Amp、Cursor、OpenCode、Droid、CCR、Qwen Code。
- 接入：Settings → Agents → 各自 env 变量（Claude=`ANTHROPIC_API_KEY`、Codex=`OPENAI_API_KEY`、Gemini=`GOOGLE_API_KEY`、OpenCode 内置 auth）。
- Claude/Gemini 走 native MCP/bridge；Codex 走 script-based setup。
来源：https://claudskills.com/skills/vibe-kanban/SKILL.md ；https://blog.brightcoding.dev/2026/06/10/why-top-devs-are-ditching-plain-claude-code-for-vibe-kanban

## 7. 值得 agentor 借鉴的差异点 + 技术栈
【已证实】技术栈：Rust 后端 + Node/pnpm 前端（local-web）+ 本地 DB + 自带 MCP server；可 self-host Docker。
可借鉴：
- **issue（规划）→ workspace（执行）两层分离**：先看板规划，再起隔离 workspace 执行。
- **diff inline comment → 回灌 agent** 的评审闭环。
- **每 workspace 内置 dev server + 浏览器预览（devtools/inspect/device emulation）**。
- **失败教训（对开源 agentor 最值钱）**：免费用户占绝大多数、远程服务撑不起商业模式 → 关停。agentor 应坚持本地优先，别押注远程服务收费。
来源：https://www.vibekanban.com/blog/shutdown

## 对 agentor 当前模型的检验
| agentor 现状 | Vibe Kanban | 判断 |
|---|---|---|
| 任务卡列表 | **看板列（ToDo/InProgress/Review/Done）**，比平铺任务卡多一个显式 **Review 列** | agentor 的"任务卡列表"没有把"待评审"显式成状态列 |
| 一次性 prompt | 起 workspace 时一次性描述，但评审期 inline comment 持续回灌 | agentor 缺"评审意见回灌 agent"闭环 |
| 只读终端 | workspace 真终端 + dev server + 浏览器预览 | agentor 只读终端，缺预览/dev server |
| diff-评审-合并 | diff inline comment→回灌→GitHub PR→merge，闭环最完整 | agentor 的 diff-评审-合并是断点（评审完无法回流 agent） |

**结论**：Vibe Kanban 是与 agentor 当前形态**最接近的已关停样本**——同样是 kanban + worktree + diff 评审模型。它证明两件事：(1) kanban+worktree+diff 这条路有人走通过且体验被认可；(2) 但作为商业产品因免费用户太多、远程服务收不上钱而死。agentor 走开源、本地优先，恰好避开它的死因；但它的「inline comment 回灌 agent」和「Review 列」是 agentor 四要素里缺的两块。

## 截图清单
- `img/vibe-kanban-overview.png`（3044×2160，GitHub vibe-kanban-screenshot-overview.png，已下载）：看板总览。
- `img/vibe-kanban-workspace.png`（3430×1348，GitHub vibe-kanban-screenshot-workspace.png，已下载）：单个 workspace 视图。
