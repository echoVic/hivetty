# Terragon（terragonlabs.com）—— ⚠️ 云端沙箱型，已关停，作为反例参照

> 调研日期：2026-10-12。证据分级：【已证实】= terragonlabs.com / terragon-oss 仓库一手。
> **先确认性质：云端后台 agent 编排服务，不是本机工作台。** 定位为"remote background agent orchestrator for running Claude Code, Codex, and other coding CLIs in the cloud"。
> 站点：https://www.terragonlabs.com/ ；开源快照：https://github.com/terragon-labs/terragon-oss （Apache-2.0）

## ⚠️ 状态：已关停
【已证实】**2026-02-09 服务关闭，所有 sandbox 终止**；开源快照时间戳 2026-01-16（"as-is, no guarantees of maintenance/support/completeness"）。官方推荐替代：Claude Code Web（Anthropic 官方）、Codex Web（OpenAI 官方）。
> "After a lot of reflection, we made the difficult decision to wind down Terragon. As of February 9th, 2026, the service has been shut down and all sandboxes have been terminated."
来源：https://www.terragonlabs.com/ ；https://aidenapp.org/terragon-alternative

## 1. 核心组织单位
【已证实】**Task**。网页面板任务列表，按 Today / Yesterday / Older 分组（截图 `img/terragon-dashboard.png`）。每个 task 自动分配唯一分支，agent 工作 checkpoint 后 push 到 GitHub。
> "Tasks are automatically assigned unique branches, and agent work is checkpointed and pushed to GitHub with AI-generated commits and Pull Requests. The git workflow can be disabled."
来源：https://github.com/terragon-labs/terragon-oss

## 2. 和 agent 的交互方式
【已证实】**后台一次性 prompt 为主（fire-and-forget）**——这正是 agentor 当前模型的云端版。
- Web "New Task" composer：写 prompt（选 model=Sonnet 4.5、repo=terragon-labs/terragon、branch=main、点 Execute），agent 在**云端 sandbox** 无人值守跑，实时进度流到浏览器，完成时 browser notification。
- 起任务的入口很分散：web 面板、`terry` CLI、GitHub issue/PR 评论、Slack @-mention、手机。
- 本地交接：`terry` CLI 把任务拉到本地接管/继续；自带 MCP server，可从 Cursor/Claude Code 管 task。
来源：https://github.com/terragon-labs/terragon-oss ；https://aicode.danvoronov.com/ua/2025-07/

## 3. 窗口布局与信息架构
【已证实】Web dashboard。左侧导航 + 任务列表（Today/Yesterday/Older），主区 New Task composer（model 选择 + Execute + repo/branch 选择器）。
来源：https://github.com/terragon-labs/terragon-oss （截图）

## 4. diff、评审、PR/合并流程
【已证实】AI-generated commits + PR 自动 push 到 GitHub；人在 GitHub 上 review。**本地无 diff 评审 UI**（云端无本地终端）。git workflow 可关。
来源：https://github.com/terragon-labs/terragon-oss

## 5. 运行和预览（云端，反例）
【已证实】**每 agent 一个隔离 sandbox container（独立 repo 拷贝）**，在云里跑；agent 可读写文件、跑测试，不影响本地。
- 本地开发栈（oss 仓库）：Node v20+、pnpm v10.14+、Docker（PostgreSQL/Redis 容器）、Stripe CLI（webhook）、turbo monorepo。
- 服务端口：apps/www（主 app）:3000、apps/broadcast（WebSocket 实时流）、apps/docs:3001。ORM = drizzle。
- 需本地 tunnel（ngrok/cloudflare）让 sandbox 与本地通信。
来源：https://github.com/terragon-labs/terragon-oss

## 6. 支持哪些 agent、怎么接入
【已证实】Claude Code、OpenAI Codex、Amp、Gemini。**BYO 订阅/API key**。Automations：定时任务、issue/PR 事件触发。
来源：https://github.com/terragon-labs/terragon-oss

## 7. 值得 agentor 借鉴的差异点 + 技术栈
【已证实】技术栈：Next.js/turbo monorepo + Postgres + Redis + WebSocket + 云 sandbox。
**作为反例的教训（对 agentor 最重要）**：
- 云端编排层要养沙箱、养 compute、养 tunnel，烧钱；"笔记本睡了还能跑"是卖点但撑不起商业模式，最终关停。
- agentor 走**本机路线**：compute 留给用户自己机器，无 sandbox 成本、无云端账单，这是与 Terragon 的本质分野，也是它能活下来的原因方向。
来源：https://aidenapp.org/terragon-alternative ；https://www.terragonlabs.com/

## 对 agentor 当前模型的检验
| agentor 现状 | Terragon | 判断 |
|---|---|---|
| 任务卡列表 | web 任务列表（Today/Yesterday/Older） | **最像 agentor 当前的任务列表形态** |
| 一次性 prompt（claude -p 非交互） | **纯一次性后台 prompt**（云端 fire-and-forget） | agentor 当前模型 = Terragon 的本机版，而 Terragon 死于此体验 |
| 只读终端 | 云端无本地终端，只有进度流 | 同样"看不到/碰不到 agent" |
| diff-评审-合并 | 自动 PR，人在 GitHub 审 | 相近 |

**结论**：Terragon 就是「一次性 prompt + 后台无人值守 + 自动 PR + 无本地终端交互」的纯云版本，**已关停**。agentor 用户觉得"形态不对"，证据正在于此：纯 fire-and-forget 让用户失去对 agent 的实时控制感（不能 attach、不能追问、不能预览）。本机工作台应往"可 attach、可追问、可预览"走（见 Claude Squad / Orca / Superset），而不是往 Terragon 的纯后台走。**agentor 应明确把自己和 Terragon 区隔开：我们是本机可交互，不是云端放后台跑。**

## 截图清单
- `img/terragon-dashboard.png`（896×658，terragon-oss README 截图，已下载）：web dashboard，左侧任务分组列表 + 右侧 New Task composer（Sonnet 4.5 / Execute / terragon-labs/terragon / main）。
