# Conductor（conductor.build）竞品调研草稿

> 调研日期：2026-10-12。产品方：Melty Labs（Charlie Holtz 团队），macOS 桌面应用 + Cloud。
> 状态：**活跃开发中**，2026 年仍在密集发版（changelog 到 2026-10），已推出 iOS 端、Cloud、多人协作、MCP、REST API。免费使用（不转售模型用量）。
> 主源：https://www.conductor.build/docs 、https://www.conductor.build/docs/reference/harnesses 、https://www.conductor.build/docs/concepts/workflow 、https://www.conductor.build/docs/concepts/agent-modes 、https://www.conductor.build/docs/reference/big-terminal-mode 、https://www.conductor.build/docs/api

---

## 1. 核心组织单位

**三层模型：project（=1 个 repo）→ workspace（=1 个 branch / 1 个 git worktree / 1 个 cloud sandbox）→ session（=1 个 agent 聊天 tab）。**

- 「The workspace is the unit of delegation. The branch and pull request are the unit of integration.」——一个 workspace = 一个可交付的工作单元（一个 feature / bugfix / experiment），自带 branch 和 working tree。(https://www.conductor.build/docs/concepts/workflow)
- 「Separate workspaces have separate branches and pull requests. Multiple chats in one workspace share the same branch and current code state.」——同一 workspace 里可以开多个 session（多个 agent chat tab），共享文件、branch、运行中的进程。(https://www.conductor.build/docs/reference/harnesses)
- 第三方归纳一致：「project (1 repo) → workspace (1 branch, 1 git worktree, 1 cloud sandbox) → session (1 agent chat tab)」。(https://docs.ref.tools/plans/integrations/conductor-cloud)
- workspace 生命周期：`initializing / ready / sleeping / archived`，可 archive（侧边栏收进 History，含聊天记录可恢复）、sleep（保留可见、可恢复）。(https://www.conductor.build/docs/api)
- 侧边栏可用 **sections** 分组组织 workspace；未发送草稿的 workspace 显示铅笔图标。(https://www.conductor.build/changelog/page/3 、/page/2)
- 创建入口：⌘⇧N 或 ⌘N（Dispatcher 对话框），可从 branch / PR / GitHub issue / Linear issue 直接创建 workspace。(https://www.conductor.build/docs/concepts/workflow 、https://www.conductor.build/changelog/0.63.0-cursor-support-dispatcher)

**结论**：不是 kanban card，而是「repo → worktree 工作区 → 聊天 tab」三层；workspace 是一等公民，session 是挂在 workspace 下的对话。

## 2. 和 agent 的交互方式

**主交互 = 持续多轮对话（iMessage-like chat），不是一次性 prompt。** 同时保留「真实终端」作为一等公民入口（Big Terminal Mode）。

- 聊天界面是中心面板：用户消息 bubble、附件、agent 回复流式渲染、可折叠的「N tool calls」块、内嵌文件 chip（如 `conductor-app-hero.webp +0 -0`）。截图见 `img/conductor-hero-light.webp`。
- 支持随时追问、steer：「messages sent while it works are steered into the running turn」。session status 为 `idle / working / errored`，发 prompt 后会先 `idle` 再转 `working`。(https://www.conductor.build/docs/api)
- **但它也能嵌入真实可交互终端**：Big Terminal Mode（⌘⇧T）把中心面板换成完整终端，可从 preset 直接起 `claude` / `codex` / `opencode` / `amp` / `pi` / `copilot` / `gemini`，tool approval 开关决定是否 `--dangerously-skip-permissions`。终端 session 重启后恢复，支持 preset。(https://www.conductor.build/docs/reference/big-terminal-mode)
- 即：Conductor **默认走「解析 agent 输出渲染成聊天」路线**（Claude Code / Codex 的结构化输出），但**显式提供 PTY 终端模式**给终端党——两条路都留。
- Agent modes：Plan Mode（先出计划再改码，可批准/反馈）、Fast Mode、thinking/reasoning level、Codex personalities、Codex goals（`/goal` 让 agent 跨轮持续追求一个目标）、Checkpoints、Skills。这些是 session 级开关。(https://www.conductor.build/docs/concepts/agent-modes)
- 还有 **Dispatcher**（⌘N 弹出的 prompt 派发框，可勾「create more」连续派单）和 **Routines**（webhook 触发的预置 prompt，每次在新 workspace 跑）——面向「批量派活」。(https://www.conductor.build/changelog/0.63.0-cursor-support-dispatcher 、https://www.conductor.build/docs/api)

## 3. 窗口布局与信息架构

三栏 + 顶部 tab strip（截图 `img/conductor-hero-light.webp`）：

- **最左窄栏（rail）**：Home / Create / Search；下面 Pinned、My workspaces（标题 + 时间）、Team（头像）。PRO 徽标在底部。
- **中心主区**：顶部是 **workspace tab strip**（`Landing page copy | Write Landing… | Starting conve✏ | Adjust Feature✏ | +`），即一个窗口里多 workspace 切换；下面是聊天 thread + composer（model picker 如 `GPT-5.6 Sol High`、附件、发送）。右上角是 PR 状态条：`#8376` 外链、`Ready to merge` 绿 pill、`Merge` 按钮。
- **右侧面板**：tab 切换 `All files / Changes 74 / Checks / Review`。Changes 是文件列表（文件名 + 加减行数 + 状态图标）；底部还有 `Run / Terminal / +` 子 tab，带 `Start Dev ⌘R` 按钮和播放键，提示「Test your changes here.」。
- 整体信息架构：**左边管「有哪些活」，中间管「和这个 agent 聊什么」，右边管「改了什么、能不能合、怎么跑起来」**。

## 4. diff、评审、PR/合并流程

这是 Conductor 最重的一块，形成完整闭环：

- **Diff Viewer**（⌘⇧D）：review changed files，可在 diff 上**留 inline comment**；「Inline comments become composer attachments that you can send back to the agent」——评审意见直接变成给 agent 的消息。(https://www.conductor.build/docs/concepts/workflow)
- **Review action**：让 agent 自己做一轮 review；右侧还有 `Review` tab。
- **Checks tab**：合并前看 git status、CI（GitHub Actions）、deployments、comments、todos；冲突时让 agent 帮忙解。
- **PR**（⌘⇧P）：Conductor 可帮起草 PR 描述、回复 review comment、修 failing check；开 PR 后持续盯 GitHub status checks。(https://www.conductor.build/docs/concepts/workflow)
- **Merge**：approve + checks 绿 + comments resolved + todos 完成后点 Merge；之后 archive workspace。
- 第三方佐证：「one-click PRs, inline CI/CD checks, AI code review comments you can drop straight into chat」「You can edit files directly in the diff before merging.」(https://www.paralect.com/stack/top-agentic-ides 、https://nocodeworkflows.co/tools/conductor)
- Diff 本质：每个 workspace 是真 git worktree，diff = `git -C <worktree> diff $(git merge-base <base> HEAD)`（committed+uncommitted）。(http://raw.githubusercontent.com/hyldmo/conductor-remote/HEAD/FINDINGS.md)

## 5. 运行和预览

- 每个 workspace 有自己的 app process；用 **Run 按钮**跑保存的 run scripts（monorepo / 测试 / 脚本可配多个），在 `Settings > Repo > Scripts` 或 `.conductor/settings.local` 配置，可 check-in `.conductor/settings.toml` 共享。(https://www.conductor.build/changelog/page/4 、https://www.conductor.build/docs/concepts/agent-modes)
- 右侧底部 `Run / Terminal` tab，`Start Dev ⌘R` 起 dev server；Spotlight testing 可快速 sanity check。(https://www.conductor.build/docs/concepts/workflow)
- **Local workspace = git worktree**；**Cloud workspace = isolated microVM**（repo 和依赖预装，关 app 后 agent 继续跑，可从 desktop / iOS / 浏览器打开）。(https://www.conductor.build/changelog/page/3 、https://www.conductor.build/?trk=public_post-text)
- 架构层面：workspace 目录里有 `.conductor/` 树；registry 在 `~/.conductor/workspaces/index.json`（可被 `CONDUCTOR_WORKSPACES_ROOT` 覆盖）。(http://raw.githubusercontent.com/kirmad/clawdevbox/HEAD/docs/design.md)
- **REST + MCP**：`https://api.conductor.build/v0`，含 projects / workspaces / sessions / messages / status / cancel / routines / 只读 SQL（`session_transcripts_view`）；另有 Conductor MCP server 让外部 agent 创建/管理 cloud workspace、读 session、留 inline comment。(https://www.conductor.build/docs/api 、https://www.conductor.build/changelog/0.82.0-conductor-mcp)

## 6. 支持哪些 agent、怎么接入

**「harness」四层：Conductor（编排）→ Harness（agent 运行时）→ Agent session（聊天 tab）→ Model。**(https://www.conductor.build/docs/reference/harnesses)

| Harness | 接入方式 | 计费 |
|---|---|---|
| Claude Code | Conductor **自带托管可执行文件**，也可用自己装的 | Claude 订阅 / Console / API |
| Codex | 自带托管，也可自装 | OpenAI 订阅 / ChatGPT credits / API key |
| Cursor | 走 **Cursor API**，需 `CURSOR_API_KEY`（Settings > Harnesses > Cursor） | Cursor plan / API |
| OpenCode | 自带托管，provider key 在 Settings > Harnesses > OpenCode | OpenRouter / Baseten / Vercel AI Gateway / Copilot / 本地模型等 |

- Big Terminal Mode 里还能起 `amp / pi / copilot / gemini`（作为裸终端命令，非托管 harness）。(https://www.conductor.build/docs/reference/big-terminal-mode)
- MCP server 配置在 Claude Code / Codex / Cursor Composer 工作流里。

## 7. 值得 agentor 借鉴的差异点 + 技术栈

**值得借鉴：**
1. **「workspace = 委派单位，branch/PR = 集成单位」**这句话把任务卡、分支、PR、archive 串成一条生命周期线——比 agentor 现在「任务卡列表 + diff 评审合并」更有状态机感。
2. **多轮 chat 是主交互**，一次性 prompt 只是入口（Dispatcher/Routines）；「发消息时 agent 还在跑就 steed 进当前 turn」是关键体验。
3. **评审意见回流到聊天**：inline comment → composer attachment → 发回 agent，形成「人审 → agent 改」闭环，而不是审完就结束。
4. **保留 PTY 终端作为可切换模式**（Big Terminal Mode），同时默认渲染结构化聊天——两条路都给用户。
5. **session status 机**（idle/working/errored）+ 轮询 transcript（`?after=<last id>`）是 headless daemon 设计的好参照。
6. **REST API + MCP + Routines(webhook)** 把工作台变成可编程后端——和 agentor 的 headless daemon 野心同向。

**技术栈（推测/部分证实）：**
- macOS 原生/跨端桌面 app（Yalc/Next 官网）；Cloud 是 microVM；本地是真 git worktree。
- 自带 Claude Code / Codex / OpenCode 可执行文件（bundled harness），说明走「子进程 + 结构化输出解析」路线，而非自己重写 agent loop。
- 有 `.conductor/settings.toml` check-in 配置、workspace registry JSON、只读 SQL 查询 transcript。

---

## 附：截图清单

| 文件 | 内容 |
|---|---|
| `img/conductor-hero-light.webp` | 主界面三栏：左 workspace 列表、中聊天 thread（含 tool calls 折叠、文件 chip、人评 comment、composer）、右 Changes 文件列表 + Run/Terminal + `Ready to merge`/Merge 按钮。浅色。 |
| `img/conductor-hero-dark.webp` | 同 hero 深色版。 |

---

## 对 agentor 当前模型的检验

agentor 当前四要素：**任务卡列表 / 一次性 prompt（claude -p 非交互）/ 只读终端输出 / diff-评审-合并**。逐条对照：

1. **任务卡列表** — Conductor 不用 kanban card，而用「workspace（=branch+worktree）列表」+ sections 分组。卡片和 workspace 的差别：卡片是任务抽象，workspace 是**带 git 状态和生命周期的一等实体**（sleeping/archived/可恢复聊天记录）。→ agentor 的任务卡如果只是卡片，可能缺「这个任务对应哪条 branch、哪个 worktree、现在什么状态」的实体绑定。
2. **一次性 prompt（claude -p）** — Conductor 主交互是**持续多轮 chat**，一次性派单（Dispatcher/Routines）只是补充入口。agentor 押注 `claude -p` 非交互，与 Conductor 的「默认多轮、可 steer」相反。这是最根本的形态分歧：Conductor 证明主流形态是**对话式工作台**，headless 一次性跑更适合 Routines/CI 触发，而不是日常主力。
3. **只读终端输出** — Conductor 既渲染结构化聊天（tool calls 折叠、文件 chip），又**把真终端做成可切换的中心面板**（Big Terminal Mode，能直接敲 `claude`）。agentor 的「只读终端输出」是两者里最弱的一档：既不是结构化聊天，也不能交互。
4. **diff-评审-合并** — Conductor 把这条线做成闭环：Diff Viewer inline comment → comment 变 composer attachment → 发回 agent 改 → Checks tab 盯 CI → PR → Merge → archive。agentor 有 diff/评审/合并，但缺「评审意见自动回流给 agent 继续改」这一环，也缺 PR/Checks 状态。

**总判**：agentor 当前形态在 Conductor 的坐标系里更像「Routines / 一次性 dispatch」那一层，而 Conductor 的产品主力是「workspace 里的持续对话 + 结构化 review 回流」。如果用户觉得形态不对，Conductor 的证据指向：**问题不在任务卡 vs worktree，而在「一次性非交互 prompt + 只读终端」这套交互模型本身**——头部产品都在做多轮对话 + 可回流的评审。
