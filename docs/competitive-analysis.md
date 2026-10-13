# agentor 竞品分析报告：本机多 coding agent 并行工作台的形态抉择

> 调研日期：2026-10-12，2026-10-13 补充 herdr、brgr、Orca 任务交接，并新增 §8 差异点定位、§9 运行时选型。本文由 `drafts/` 下各竞品草稿整合而成，所有事实均可追溯到草稿内来源链接；冲突处以 Orca 深挖版与各家官方源为准。只做调研，未改 agentor 代码。

---

## 0. 摘要

- 核心发现：agentor 当前的「一次性 prompt（`claude -p` 非交互）+ 只读终端输出」，正是**已关停的 Terragon** 的云端后台任务形态——fire-and-forget，人无法中途接管、追问、纠偏。
- 所有**存活并被验证**的本机产品（Orca / Conductor / Superset / Claude Squad / Canopy / SproutGit）都以**一个可接管、可对话、可重连的持久 agent 会话**为核心，终端是「主操作台」而非「结果展示区」。
- 评审闭环的标配是 **diff 行批注 → 发回活 agent 继续改**（Orca / Conductor / Vibe Kanban 都有），而不是「跑完→集中审→合并」的一次性终点。
- 失败样本给出反例：Terragon（纯云后台）2026-02 关停、Vibe Kanban（bloop）2026-04 关停转社区、Crystal 2026-02 停更转向 Nimbalyst——**纯一次性跑 + 缺评审回流 + 远程收费**是死因共性。
- 结论指向：agentor 的形态问题不在「任务卡 vs worktree」，而在最核心的交互模型——应把 agent 从批处理作业升级为「daemon 托管、可 attach 的持久 PTY 会话」。
- **herdr 是最直接的对手**：同为单二进制、后台持有 PTY 的「agent 会话运行时」（Rust，43.7k star，Apache-2.0），但它**明确不做评审层**（无 diff/PR/review），只做终端/会话/状态/编排 runtime——这给 agentor 留出了评审闭环与 GUI 可视化的差异空间。
- **新差异点（§8）**：「herdr 式会话托管 + Orca 式任务交接 + 合并闸在人」。三家各缺一块：herdr 不做评审；Orca 的交接是给 agent 的 CLI，只传自由文本、不回流结果；brgr（「把 Orca 编排带进 herdr」）由 owner agent 当裁判，人没有评审界面。目前没有产品同时做到「交接 + 结构化上下文 + 必经人的 diff 评审才合并」。
- **运行时选型（§9）**：herdr 的公开 socket API 只能按行读取文本快照，拿不到终端字节流，GUI 无法通过它嵌入可交互终端。推荐自研 PTY 托管为主，herdr 作为可选的状态与编排后端；herdr 现为 Apache-2.0（2026-07-22 由 AGPL + 商业双许可改来），通过 socket 调用不影响 agentor 的 MIT 许可。

---

## 1. 调研范围与方法

### 1.1 竞品清单与状态

| 竞品 | 域名 / 仓库 | 状态（含日期） |
|---|---|---|
| **Orca** | onorca.dev ；github.com/stablyai/orca | **活跃**，MIT，约 90.3k star，截至 2026-09 v1.4.198，YC 背书 |
| **herdr** | herdr.dev ；github.com/herdrdev/herdr | **活跃**，**Apache-2.0**，约 43.7k star，v0.9.3（2026-09-29），YC、融 $6M；Rust 单二进制无 Electron |
| **brgr** | github.com/justn-hyeok/brgr ；docs.rs/crate/brgr-cli | **实验性**，MIT，3 star，单人 + AI 写码，仅 Apple Silicon macOS 15，v2.13.9 |
| **Conductor** | conductor.build（Melty Labs） | **活跃**，2026-10 仍密集发版，已出 iOS/Cloud/多人协作/MCP/REST API |
| **Superset** | superset.sh ；docs.superset.sh | **活跃**，商业桌面 app 永久免费、BYO 订阅 |
| **Sculptor** | imbue.com/sculptor（Imbue） | **Beta 免费**，页面最后更新 2026-05-01 |
| **Claude Squad** | github.com/smtg-ai/claude-squad | **活跃**（Go TUI，AGPL-3.0；第三方称末提交约 2026-08-20，待核） |
| **SproutGit** | sproutgit.dev | **Early Preview**（MIT，v0.2.23） |
| **Canopy** | canopy.itsol.tech | **免费 / source-available**（v0.12.0，IT SOL 自用） |
| **Vibe Kanban** | github.com/BloopAI/vibe-kanban | ⚠️ **bloop 公司 2026-04-10 关停**，项目转开源社区维护、转纯本地 |
| **Crystal** | github.com/stravu/crystal | ⚠️ **2026-02 停更（deprecated）**，官方继任者 Nimbalyst |
| **Terragon** | terragonlabs.com ；terragon-labs/terragon-oss | ⚠️ **2026-02-09 服务关停**，开源快照（Apache-2.0） |

### 1.2 身份核实结论
- **Orca = onorca.dev**：经 curl 验证，`https://www.orcabuild.ai/` **HTTP 301 → `https://www.onorca.dev/`**，两站 title 均为「Orca — The agent development environment」，GitHub 链接均为 `github.com/stablyai/orca`，MIT，约 9.03 万 star。**onorca.dev 是当前主域名，orcabuild.ai 为旧跳转，不存在两个 Orca。**（以 Orca 深挖版为准）
- **Superset ≠ Apache Superset**：superset.sh 是「多 agent 开发 IDE」桌面 app，与 BI 工具 apache/superset 同名无关。
- **Crystal ≠ 现在的 Nimbalyst**：本文只评 Crystal 停更前形态。
- **herdr 仓库迁移**：早期 `ogulcancelik/herdr` 已 **301 重定向到 `herdrdev/herdr`**（GitHub API 验证同一仓库改名）。
- **herdr 许可证时间线**（LICENSE 文件提交历史，`commits?path=LICENSE`）：2026-03-22 initial release → 2026-05-26「docs: clarify dual licensing」（**AGPL-3.0 + 商业双许可**）→ **2026-07-22「chore: relicense herdr under apache-2.0」（当前）**。即「AGPL+双许可」是 7 月前的旧状态，现在是 Apache-2.0，两种说法各对一个时间点。已发布的 Apache-2.0 版本不可撤回，但未来新版本理论上可再换许可。

### 1.3 证据分级
- 【已证实】= 附来源 URL（官网/文档/GitHub README/源码）。
- 【推测】= 多来源推断无直接出处。
- 【查不到】= 未见可靠来源，文中如实标注。

---

## 2. 对比矩阵

### 表 A：身份与形态

| 竞品 | 技术栈 | 组织单位 | 是否 PTY | agent 交互方式 |
|---|---|---|---|---|
| **Orca** | Electron + React19 + node-pty + xterm + Monaco + SQLite | Repo→**Worktree(=任务卡)**→Tab→Pane | ✅ 真 PTY 跑 agent 原生 TUI | 活终端持续对话，prefill 预填起手 |
| **herdr** | Rust 单二进制（无 Electron）+ 后台 server + 本地 socket API | Workspace(repo/task)→Tab→Pane(=真终端) | ✅ **server 持有真 PTY**，detach/SSH 断不死，重启可 resume 续接 | attach 进活 PTY 持续对话；鼠标原生 + tmux 前缀键 |
| **brgr** | Rust（tokio/clap/sha2），寄生在 herdr pane 上；CLI + herdr 插件双形态 | task(=1 个 brgr run) 挂 owner session，每 task 一 worktree 一 pane，递归成父子树 | ⚠️ **PTY 自动化但方向相反**：读 herdr pane 屏幕文字 + 注按键，非嵌 GUI | 人对 owner agent 说人话；owner↔worker 可问答（未答问题阻塞候选） |
| **Conductor** | macOS 桌面 + Cloud microVM，bundled harness | project(repo)→workspace(branch)→session(chat tab) | ✅ Big Terminal Mode 可切 | 默认结构化多轮 chat（运行中可 steer），另留 PTY 模式 |
| **Superset** | 桌面 app + 本地 host daemon(tRPC) + 独立 terminal daemon | Project(host repo)→Workspace(branch)→Agent session | ✅ terminal daemon（split-pane，host 重启不丢） | chat composer 起手 + 持久可写终端 |
| **Sculptor** | 桌面 + Docker 容器 per agent（COW + devcontainer） | repo→agent(=容器/branch/可重开 session) | ❌ 自绘 chat（工具折叠块），Terminal tab=容器日志 | 多轮 chat，session 全量持久化可重开 |
| **Claude Squad** | Go + tmux + git worktree + gh | session(=tmux 窗 + worktree + branch) | ✅ 真 tmux PTY | attach 进 pane 持续 reprompt；`-y` 无人值守 |
| **Vibe Kanban** | Rust 后端 + Node/pnpm web + 自带 MCP server | kanban issue(规划)→workspace(执行) | ✅ workspace 真终端 | diff inline comment 回灌 agent |
| **Crystal** | Electron+React+better-sqlite3+node-pty | project→session(=worktree) | ⚠️ PTY 仅 Terminal tab；agent 走 stream-json 自绘 transcript | 多轮 transcript（Waiting 态 + Continue composer） |
| **SproutGit** | Git GUI 桌面 + worktree | worktree（左栏列表，带路径） | ✅ integrated terminal | terminal session 或 integrated chat 二选一 |
| **Canopy** | Electron+Svelte+xterm.js+SQLite | project→branch/worktree→session | ✅ xterm.js 终端 per worktree | 真终端 + Inspector 监控（cost/context/状态） |
| **Terragon** | Next.js/turbo + Postgres + Redis + WebSocket + 云 sandbox | Task（web 列表 Today/Yesterday/Older） | ❌ 云端无本地终端，仅进度流 | **纯一次性后台 prompt（fire-and-forget）** |
| **agentor 当前** | Go headless daemon(REST+SSE) + MyGo 原生 GUI | 任务卡列表（逻辑任务） | ❌ 只读终端输出 | **一次性 prompt（claude -p 非交互）** |

### 表 B：流程与工程

| 竞品 | 窗口布局 | diff/评审/合并 | 运行 / 预览 / worktree 生命周期 | 支持 agent 与接入 |
|---|---|---|---|---|
| **Orca** | 三栏：左 WORKTREES 任务卡 / 中 agent 终端（可无限 split）/ 右 Monaco 编辑器 + diff 面板 | diff 行挂 notes→批量发回活终端改；in-app 开/approve/merge PR、看 CI、解冲突 | 每 worktree 真 Chromium（Design Mode，自动探测 dev URL、点 UI 回喂 agent）；`orca.yaml` setup/archive；删前 git status preflight；`orca serve` 无窗口运行时（默认端口 6768）；SSH 远程 worktree | 自动探测 PATH 上 CLI；claude>codex>grok>copilot>… 顺序；任意 CLI 可自定义 |
| **herdr** | 鼠标原生：侧栏把 agent 状态向上 rollup（blocked/working/idle/done）；左 spaces 侧栏 / 中 pane 分屏 | ❌ **无 diff/PR/评审**（终端 runtime，这层是空的） | dev server/测试就跑普通 pane；`worktree.create/open/remove`（remove 不删 branch）；多机 `herdr machine add` 走 SSH；Vercel Sandbox 插件把每 agent 关进 Firecracker microVM、改动以 git patch 回本地 | 开箱探测 22 agent；`herdr integration install` 装 hook 获会话续接；本地 socket API（newline-delimited JSON）+ 1548 社区插件 |
| **brgr** | 纯终端无 GUI：herdr pane 分屏，owner 占一半、worker 旁 stack；「Open brgr status」=终端里只读 board（不显示产物内容） | worker 产出**封存 diff（sha2 digest）**；评审=**owner agent accept/reject**（人不直接评）；`apply/land` 用 git apply/--3way，冲突写 marker 报错；无 PR/CI/inline | 干净 Git 源→每 task 独立 worktree；accept 后关 pane；worktree 在「不会丢东西」时自动删；无 dev server/预览 | owner：Codex/Claude Code；worker：Claude/Codex/Gemini/Copilot/Pi/OpenCode/Cursor/Devin/Cline/OMP 等；`harness add`+授权 scratch run 接入 |
| **Conductor** | 三栏：左 workspace 列表 / 中聊天 thread / 右 Files·Changes·Checks·Review + Run/Terminal | Diff Viewer inline comment→变 composer attachment 发回 agent；Checks 盯 CI；PR 起草/盯 status；Merge 后 archive | Run scripts（`.conductor/settings.toml` 可 check-in）；Local=worktree，Cloud=microVM（关 app 继续跑）；registry `~/.conductor/workspaces/index.json`；REST+MCP | bundled Claude Code/Codex/OpenCode，Cursor 走 API；Big Terminal 可起 amp/pi/copilot/gemini |
| **Superset** | 左导航（Workspaces/Automations/Tasks&PRs + Projects pinned 树）/ 右 composer | 内置 diff viewer（可编辑改动）；stage/commit/push/open PR 一体 | host daemon 绑 127.0.0.1（`/trpc/health.check`）；terminal daemon 独立持久；terminal scripts=setup/run/teardown 生命周期；跨设备 relay | Claude Code/Codex/Amp/Gemini + built-in chat；CLI + TS SDK + MCP server |
| **Sculptor** | 三栏：左 agent 列表 / 中 chat / 右 Plan·Changes·Suggestions·Terminal·Logs | 不走 PR：**Pairing Mode 实时双向同步** + Merge 对话框 Fetch/Push；Suggestions 自动抓问题 | 每 agent 独立 Docker 容器（COW clone repo）；devcontainer 镜像复用实现秒起；必须装 Docker | Claude Code + Codex（粘贴 key）；其余在路线图 |
| **Claude Squad** | 单 TUI：上 session 列表 / 下 preview tab↔diff tab（`tab` 切换） | diff tab 查看；`c`=checkout+暂停；`s`=commit+push（gh） | 依赖 tmux+gh；每 task 自动 worktree；无 dev server；config `~/.claude-squad/config.json` | 默认 `claude`；`-p`/profiles 换 codex/aider/gemini，本质任意 CLI |
| **Vibe Kanban** | Web：左 kanban 看板 / 右 workspace（分支+终端+dev server+浏览器预览） | diff inline comment→回灌 agent；click-to-edit；AI 描述 PR→GitHub review→merge | `npx vibe-kanban`；端口 PORT/BACKEND_PORT/FRONTEND_PORT=3000；默认自动清理 orphan worktree；可 self-host Docker、SSH、tunnel | 10+：Claude/Codex/Gemini/Copilot/Amp/Cursor/OpenCode/Droid/CCR/Qwen；Claude/Gemini 走 MCP bridge |
| **Crystal** | 三栏：左 project→session 树 / 中 Output·Messages·Changes·Terminal tab / 右 Prompt History | **偏断**：commit 列表 + side-by-side diff + Rebase 两按钮；**无 PR、无 inline 评论、无评审回流** | 每 project 一条 run_script；Run 后 Terminal tab 起进程 + 弹浏览器预览；纯本机 worktree | bundled @anthropic-ai/claude-code + OpenAI SDK；预留 CLI 注册表 |
| **SproutGit** | 左 worktree 列表 / 主区 Graph·Changes·Terminal·Files tab | Changes tab diff + Git 原生 commit/PR + workspace hooks | integrated terminal per worktree；ACP agents 在建 | Claude/Codex/Gemini/Cursor/Kiro；BYO model（OpenAI 兼容） |
| **Canopy** | 多项目一窗；右侧 **Inspector**（动作/context%/cost/tool calls/rate limits）；macOS 刘海显状态 | **偏弱**：conventional commit 建议 + Jira/YouTrack issue↔worktree 链接 | 每 worktree 自带 browser tab（存登录/viewport）；Launcher 起 claude/codex/gemini/lazygit | Claude Code/Gemini CLI/Codex；spawn 为子进程直连官方 API |
| **Terragon** | Web：左任务分组列表 / 右 New Task composer | 自动 AI commit+PR push，人在 GitHub 审；本地无 diff UI | 每 agent 云 sandbox 容器；apps/www:3000 + broadcast WS + docs:3001；需本地 tunnel | Claude Code/Codex/Amp/Gemini；BYO 订阅；Automations 定时/事件触发 |
| **agentor 当前** | 两栏：左任务卡列表（Tabs 筛选）/ 右任务头 + 终端·Diff 双 Tabs（只读输出）+ 评审组（v2.1） | 三源 diff（工作区+暂存区+相对 main 提交）→ approve/reject → 本地 merge 回 main（冲突自动回滚）；评审后**无回流** | Go daemon REST+SSE；每任务独立 worktree+分支；`claude -p` 非交互；无 setup 脚本 / 归档 | 内置 demo + 自动探测 claude/codex/opencode + `-agent` 自定义；`-agentenv` 注入 base URL/API key |

### 表 C：任务交接与编排（多 agent 之间怎么派活、谁裁判、结果怎么回）

| 竞品 | 交接/编排方式 | 传递的上下文 | 谁当裁判 | 结果如何回流 | 是否可视化 | 防过期信号机制 |
|---|---|---|---|---|---|---|
| **Orca** | 两种互斥：**Full Handoff**（`worktree create --agent --prompt`，原 agent 停手、不等结果）／**Supervised**（Run→Task→Dispatch 三层 DAG，coordinator 循环） | **只有一段自由文本 brief**（--prompt）；不自动带 diff/摘要/文件，由发起 agent 自己写清 Target/Change/Constraints/Acceptance | decision gate（coordinator-owned，可 agent 自动 resolve，也可拉人） | Full handoff **不回流**（发起方靠卡片状态/未读红点被动看）；Supervised 用 `worker_done`（outcome+三句摘要+文件清单）回流 coordinator 收件箱 | 卡片状态机(todo/in-progress/in-review/completed)+侧栏未读红点；DAG 图可视化【查不到/很弱】 | **`consumer_fenced` 唯一围栏通知** + 按 Dispatch id 精确寻址 + 验收对照 active Dispatch + 断路器(连失败 3 次) + 「缺席不动作」原则 |
| **herdr** | agent 间用 CLI/socket 互派活（一个 agent 创建 workspace、给另一个 agent 发 prompt、等它 blocked）；**不建 Run/Task/Dispatch 数据模型** | 给 pane/agent 发 prompt 文本；`agent.prompt --until done/blocked` 一次性下发并等状态 | 无显式裁判层（终端 runtime 不做评审） | `agent.wait --until done/blocked` 观察语义状态；blocked 说明 agent 等输入 | 侧栏状态 rollup；无编排图 | server 级 `agent_status` 语义状态（idle/working/blocked/done）+ 事件订阅（agent_status_changed） |
| **brgr** | owner agent(Codex/Claude) 在自己 pane 跑 brgr CLI，旁边 pane 开 N 个 worker；worker 可递归开 child（parent edge） | task 带 `--criterion`(验收标准)/`--scope`/`--role`/`--snapshot-path`(未提交文件)；`--requires-write/browser/mcp` 准入路由 | **owner agent 当裁判**（accept/reject/land），人只对 owner 说一句话 | worker 写 report → brgr **seal 成 v1 result JSON(sha2 digest)** → `FROM BRGR` 通知打进 owner pane；显式 accept 后才 `git apply` | 仅终端只读 board（最近 20 task，不显示产物内容）；无 GUI | 未答问题阻塞成功候选；失败/通知重复到 `result --ack`；`probe_evidence_changed` 检测 CLI 屏幕改版 |
| **Conductor** | workspace 内运行中发消息 steer；workspace 之间不做 DAG 编排 | 结构化 chat + 文件 chip | PR reviewer（人/agent）在 Review 面板 | Checks 盯 CI；PR 状态条 | 三栏 GUI（左 workspace/中 chat/右 Review） | Checks（git status/CI/deploy）状态轮询 |
| **Claude Squad** | 无 agent 间交接；人手动 `N` 开新 session、`↵/o` attach | 起 session 时可带 prompt（人手写） | 人自己 | 无（TUI，人盯着） | 单 TUI session 列表 | 无 |
| **agentor 当前** | **无 agent 间交接/编排**（单任务一次性跑） | 一次性 prompt 文本 | 人评审（approve/reject 本地 merge） | 评审后**无回流 agent** | 任务卡列表 + 只读终端 | 无 |

---

## 3. 逐竞品章节

### 3.1 Orca（第一参照，最详细）

![Orca 官方社交图](competitive/img/orca-og-image.png)

- **组织单位**：Repo → Worktree（=任务卡，左栏 WORKTREES 一卡一 worktree，带分支/PR 号/状态点，自定义 todo/in-progress/in-review/completed）→ Tab → Pane(PTY)。另有跨 repo 的 Tasks 聚合 GitHub/Linear issue。
- **交互方式**：主进程 `node-pty` 起伪终端、xterm 渲染，终端里直接是 `claude`/`codex` 原生 TUI——**可像平时一样打字追问、随时接管**；初始 prompt 用 prefill 预填进输入框（非 `claude -p` 批处理）。agent 状态靠 hook 自报 `working/blocked/waiting/done` + OSC 标题解析。
- **布局**：左 WORKTREES 任务卡 / 中央活 agent 终端（可无限 split，可并放 dev server shell + 浏览器）/ 右 Monaco 编辑器 + AI·git diff 面板。
- **diff/评审/合并**：diff 行挂 markdown notes → 批量发回 agent 终端继续改；应用内看/批/merge PR、看 rerun CI、解冲突；PR 描述可让 agent 起草。
- **运行/预览**：每 worktree 一个真 Chromium（Design Mode：自动探测 PTY 输出里的 URL、点 UI 把 HTML/截图喂 agent）；`orca.yaml` 声明 setup/archive hook；删 worktree 前先 `git status --porcelain` preflight；`orca serve` 无窗口运行时（JSON-RPC over Unix socket / WebSocket 默认 6768）；SSH 远程 worktree。
- **支持 agent**：自动探测 PATH 上的 CLI（claude>codex>grok>copilot>opencode>pi>…），任意 CLI 可自定义命令，目录只是探测/信任预设。
- **技术栈**：Electron + React19 + node-pty（带自研 patch）+ xterm + Monaco + better-sqlite3；长驻 `OrcaRuntimeService`，**PTY 由 daemon 用稳定 sessionId 持有、UI 只是订阅者，重连后 scrollback 可恢复**。
- **任务交接与编排**（摘自 orca-handoff.md）：Orca 把交活明确拆成两条互斥路径——① **Full Handoff**（`orca worktree create --agent codex --prompt "<brief>" --no-parent`）：把活连同所有权甩给新 worktree/新 agent，**原 agent 停手、不等结果**；交接上下文**只有一段自由文本 brief**（指南要求把 Target/Change/Constraints/Acceptance 写进去，不自动带 diff/摘要/文件）。② **Supervised Orchestration**（`orca orchestration ...`，实验性需手动开）：Run→Task→Dispatch 三层 DAG，worker 发**恰好一次的 `worker_done`**（outcome+三句摘要+文件清单）回流 coordinator，心跳只证活不证完。防过期信号的核心是 **`consumer_fenced` 围栏通知**（旧 worker 得知自己已被替换/结算的唯一通道）+ 按 Dispatch id 精确寻址 + 断路器（连失败 3 次即 circuit_broken）+ 「缺席/超时不授权破坏性动作」。整套编排 CLI 是**喂给 agent 的契约**，人主要在 GUI 做 decision gate 裁判或直接钻活终端；DAG 图可视化现状【查不到/很弱】。
- 来源：https://www.onorca.dev/ ；https://github.com/stablyai/orca ；https://grok-wiki.com/public/docs/stablyai-orca-2036d532bf1c/llms-full.txt ；交接深挖 https://github.com/stablyai/orca/blob/main/skill-guides/orca-cli.md 、https://github.com/stablyai/orca/blob/main/skill-guides/orchestration.md

### 3.2 herdr（herdr.dev，最直接的对手）

> 「the runtime your coding agents live on」——tmux for agents。Rust 单二进制、无 Electron；后台 server 持有真 PTY，每 pane 一个 agent 并行。**不做评审层**。

- **组织单位**：Workspace（每 repo/任务一个）→ Tab（布局，如 agents/logs/server/review）→ Pane（真终端）；agent = pane 里被识别的进程。侧栏把 agent 状态（blocked/working/idle/done）向上 rollup 到 workspace。
- **交互方式**：attach 进活 PTY 持续对话；鼠标原生（点 pane/拖分隔线/右键菜单）+ tmux 前缀键（`ctrl+b`）；`herdr agent attach <name>` 直接连某个 agent。
- **是否 PTY**：✅ server 持有真 PTY，可 split/resize；`ctrl+b q` detach 后 server 和 agent 照跑；SSH/关客户端断开不死。
- **布局**：鼠标原生多 pane 分屏；状态点 + 侧栏 rollup，一眼看哪个 workspace 需要人。
- **diff/评审/合并**：❌ **没有**。herdr 是终端 runtime，无 diff viewer/PR/review（唯一沾边的是 Vercel Sandbox 插件把改动以 git patch 回本地 review）。
- **运行/预览/worktree 生命周期**：dev server/测试跑在普通 pane；`worktree.create/open/remove`（remove 跑 `git worktree remove` 且**不删 branch**）；生命周期事件 `worktree.created/opened/removed`；多机 `herdr machine add <host>` 走 SSH；session 重启后用 agent 自己的 resume 命令续接（`claude --resume`、`codex resume` 等 18 家；原文「原进程不跨重启存活」，是 resume 重拉起而非老进程不死）。
- **状态检测（关键）**：双权威——装了生命周期 hook 的 agent 由 hook 上报；其余读 pane**底部实时缓冲屏幕快照** + TOML manifest 匹配（可配远程自动更新 + 本地覆盖）。`blocked` 刻意从严，匹配不上 fallback idle。**查看判断依据：`herdr agent explain <target>`**（命中规则/manifest 版本/idle fallback 原因全输出）。
- **扩展模型**：本地 socket API（newline-delimited JSON over unix socket/命名管道，非严格 JSON-RPC，`herdr api schema` 导 JSON Schema）；`agent.prompt --until done/blocked` 一次下发并等完成；插件 = `herdr-plugin.toml` manifest（actions/events/panes）；第三方集成 Raycast（社区）+ Vercel Sandbox（官方，每 agent 一个 Firecracker microVM）。
- **支持 agent**：开箱探测 22 个（Claude Code/Codex/Cursor/opencode/Grok/Copilot/Hermes/Pi/Amp/Kiro…）；`herdr integration install` 装 hook 获会话续接。
- **状态/许可证**：活跃，v0.9.3（2026-09-29）+ 每日 preview build，43.7k star，YC、融 $6M。**Apache-2.0**（2026-07-22 从 AGPL+商业双许可重许可而来，见 §1.2）。
- 来源：https://herdr.dev ｜ https://github.com/herdrdev/herdr ｜ https://herdr.dev/docs/session-state/ ｜ https://herdr.dev/docs/socket-api/ ｜ https://herdr.dev/docs/agents/

### 3.3 brgr（github.com/justn-hyeok/brgr，实验性编排壳）

> 「把 Orca 的编排部分带进 herdr」——不是独立 GUI，而是跑在 herdr pane 系统上的 Rust CLI + herdr 插件：owner agent 在自己 pane 派活，旁边 pane 并行开 N 个 worker，自动点掉所有信任/继续提示，**结果由 owner agent 决定 accept/reject 后才落 diff**。

- **组织单位**：task（=1 个 brgr run）挂 owner session；每 task 一个 worktree + 一个 herdr pane；递归时 task 成父子树。board 只列最近 20 个 task，无 project 树/无 kanban。
- **交互方式**：人对 owner agent 说一句话派活；owner 跑 brgr CLI；worker 在 pane 全自动跑。多轮：owner↔worker 可用 `message send/list/wait/ack` 问答，**未答问题阻塞成功候选**。
- **是否 PTY**：⚠️ 是 PTY 自动化但方向相反——brgr **读 herdr pane 的屏幕文字做模式匹配 + 往 pane 注按键**（自动应答 trust/Enter-to-continue/MCP 提示；不认识的屏幕 3 分钟后 fail），不是把 agent TUI 嵌进 GUI。worker 跑各 CLI 自己的 TUI。
- **布局**：纯终端无 GUI；herdr pane 分屏（owner 占一半、worker 旁 stack）；「Open brgr status」是终端里只读 board（不显示 prompt 和产物内容）。
- **diff/评审/合并**：worker 产出**封存 diff（sha2 digest）**；评审 = **owner agent accept/reject**（人不直接评）；`apply/land` 用 `git apply`/`--3way`，冲突写 marker 并以非零退出报错。无 PR/CI/inline 评论。
- **运行/预览/worktree 生命周期**：干净 Git 源才开独立 worktree（dirty 拒绝）；accept 后关 pane；worktree 在「不会丢东西」时自动删（`--keep-worktree` 保留）。无 dev server/预览。
- **支持 agent**：owner = Codex/Claude Code；worker = Claude Code/Codex/Gemini CLI/Copilot CLI/Pi/OpenCode/Cursor CLI/Devin/Cline/OMP/Command Code。接入 = `harness add` + 授权 scratch run + manifest contract test。worker 一律最高权限（`--yolo`，作者明说「只指向你信任的代码」）。
- **状态**：极早期——3 star、单人、AI 写码（「No line of brgr is guaranteed to have been read by a human」）、仅 Apple Silicon macOS 15、未签名、两个 readiness 检查 open；resume/in-flight steering/undo 全 deferred。
- **对 agentor 的信号**：brgr 验证了「owner agent 当裁判 + 封存 diff 显式 accept + 自动点无人值守提示」这个内核可跑通，但它**把人从评审位完全拿掉、也无任何 GUI**。agentor 的机会位 = 保留这套「派活-封存-accept-apply」状态机，再把**人的可视化评审位**做回来。
- 来源：https://github.com/justn-hyeok/brgr ｜ https://docs.rs/crate/brgr-cli ｜ https://raw.githubusercontent.com/justn-hyeok/brgr/main/docs/guides/reference.md

### 3.4 Conductor（conductor.build，Melty Labs）

![Conductor 主界面](competitive/img/conductor-hero-light.webp)

- **组织单位**：project(1 repo) → workspace(1 branch/1 worktree/1 cloud sandbox) → session(1 agent chat tab)。「workspace 是委派单位，branch/PR 是集成单位」；workspace 生命周期 initializing/ready/sleeping/archived。
- **交互方式**：默认**结构化多轮 chat**（tool calls 折叠、文件 chip），运行中发消息会 steer 进当前 turn；另设 **Big Terminal Mode（⌘⇧T）** 把中心面板换成真终端直接敲 `claude`。
- **布局**：左 workspace 列表 / 中聊天 thread + composer / 右 Files·Changes·Checks·Review + Run/Terminal，右上角 PR 状态条（Ready to merge / Merge）。
- **diff/评审/合并**：inline comment → 变 composer attachment 发回 agent；Checks 盯 git status/CI/deploy；PR 起草、盯 status、修 failing check；Merge 后 archive。
- **运行/预览**：Run scripts（`.conductor/settings.toml` 可 check-in 共享）；Local=worktree，Cloud=microVM（关 app 继续跑，desktop/iOS/浏览器可开）；REST `api.conductor.build/v0` + MCP server。
- **支持 agent**：bundled Claude Code/Codex/OpenCode，Cursor 走 API；Big Terminal 可起 amp/pi/copilot/gemini。
- 来源：https://www.conductor.build/docs ；https://www.conductor.build/docs/reference/harnesses ；https://www.conductor.build/docs/concepts/workflow

### 3.5 Superset（superset.sh）

![Superset 首页](competitive/img/superset-home.png)

- **组织单位**：Project(host 上的 repo) → Workspace(从 checkout 分叉的 branch) → Agent session → Tasks&PRs → Automations。
- **交互方式**：首页 chat composer（选 agent/model/host/branch）起手，底下挂**独立持久 terminal daemon**（split-pane，可写）；Race agents = 同 prompt 多 agent 多分支 merge best diff。
- **布局**：左导航（Workspaces/Automations/Tasks&PRs + Projects pinned 树）/ 右主区 composer。
- **diff/评审/合并**：内置 diff viewer（可直接编辑改动）；stage/commit/push/open PR 一体。
- **运行/预览**：本地 host daemon 绑 127.0.0.1（`/trpc/health.check`）；**terminal daemon 独立——host 重启而 PTY 会话不丢**；terminal scripts=setup/run/teardown 生命周期；跨设备 relay；CLI + TypeScript SDK + MCP server。
- **支持 agent**：Claude Code/Codex/Amp/Gemini + built-in chat。
- 来源：https://docs.superset.sh/ ；https://docs.superset.sh/cli/cli-reference

### 3.6 Sculptor（imbue.com/sculptor）

![Sculptor 主界面](competitive/img/sculptor-hero.png)

- **组织单位**：repo → agent(=独立 Docker 容器/branch/可重开 session)；左栏就是 agent 列表。
- **交互方式**：结构化多轮 chat（工具调用折叠成块），session 全量持久化（plans+chats+tool calls+diffs）可重开；不嵌 agent TUI。
- **布局**：左 agent 列表 / 中 chat / 右 Plan·Changes·Suggestions·Terminal·Logs。
- **diff/评审/合并**：不走 PR——**Pairing Mode 容器↔本地 repo 实时双向同步** + Merge 对话框 Fetch/Push；Suggestions 自动抓缺测试/内存泄漏/race 等问题。
- **运行/预览**：每 agent 独立 Docker 容器（COW clone repo），devcontainer 镜像复用实现秒起；必须装 Docker。
- **支持 agent**：Claude Code + Codex（粘 key）。
- 来源：https://imbue.com/sculptor/ ；https://imbue.com/blog/containers

### 3.7 Claude Squad（smtg-ai/claude-squad）

![Claude Squad TUI](competitive/img/claude-squad-screenshot.png)

- **组织单位**：session（=tmux 窗 + git worktree + branch），平铺列表无 kanban。
- **交互方式**：`↵/o` attach 进真 tmux PTY 持续 reprompt，`ctrl-q` detach；`-y/--autoyes` 后台无人值守。
- **布局**：单 TUI，上 session 列表 / 下 preview tab↔diff tab。
- **diff/评审/合并**：`c`=checkout+暂停，`s`=commit+push（gh）；无回灌。
- **运行/预览**：依赖 tmux+gh，无 dev server；config `~/.claude-squad/config.json`。
- **支持 agent**：默认 `claude`，`-p`/profiles 换 codex/aider/gemini。
- 来源：https://github.com/smtg-ai/claude-squad

### 3.8 Vibe Kanban（BloopAI/vibe-kanban）⚠️ 已关停

![Vibe Kanban 看板总览](competitive/img/vibe-kanban-overview.png)

- **状态**：bloop 公司 2026-04-10 关停，转开源社区维护、转纯本地。
- **组织单位**：kanban issue（To Do/In Progress/Review/Done，规划）→ workspace（执行，=branch+terminal+dev server）。
- **交互方式**：起手描述任务；评审期 diff inline comment 直接回灌 agent；click-to-edit。
- **布局**：Web 看板 / workspace 内终端 + dev server + 内置浏览器预览（devtools/inspect/设备模拟）。
- **diff/评审/合并**：inline comment 回灌 + AI 描述 PR → GitHub review → merge（闭环最完整）。
- **运行/预览**：`npx vibe-kanban`，FRONTEND_PORT=3000，默认自动清理 orphan worktree，可 self-host Docker。
- **支持 agent**：10+（Claude/Codex/Gemini/Copilot/Amp/Cursor/OpenCode/Droid/CCR/Qwen）。
- 来源：https://github.com/BloopAI/vibe-kanban ；https://www.vibekanban.com/blog/shutdown

### 3.9 Crystal（stravu/crystal）⚠️ 已停更

![Crystal 主界面](competitive/img/crystal-create.png)

- **状态**：2026-02 deprecated，继任者 Nimbalyst。
- **组织单位**：project → session（=worktree）；状态机含 Created→Running→**Waiting(等人输入)**→Completed→Archived。
- **交互方式**：**stream-json 解析自绘 transcript**（非嵌 TUI），Waiting 态 + Continue conversation composer；PTY 只在独立 Terminal tab。
- **布局**：左 project→session 树 / 中 Output·Messages·Changes·Terminal tab。
- **diff/评审/合并**：偏断——commit 列表 + side-by-side diff + Rebase 两按钮，**无 PR、无 inline 评论、无评审回流**（被重闭环产品取代的原因）。
- **运行/预览**：每 project 一条 run_script，Run 后弹浏览器预览；纯本机 worktree。
- **支持 agent**：bundled @anthropic-ai/claude-code + OpenAI SDK。
- 来源：https://github.com/stravu/crystal

### 3.10 SproutGit（sproutgit.dev，Early Preview）

![SproutGit 主界面](competitive/img/sproutgit-main.png)

- **组织单位**：worktree-first Git desktop，左栏 worktree 列表（带磁盘路径）。
- **交互方式**：在 worktree 里起 agent，terminal session 或 integrated chat 二选一。
- **布局**：左 worktree 列表 / 主区 Graph·Changes·Terminal·Files tab。
- **diff/评审/合并**：Changes tab diff + Git 原生 commit/PR + workspace hooks。
- **运行/预览**：integrated terminal per worktree。
- **支持 agent**：Claude/Codex/Gemini/Cursor/Kiro，BYO model（OpenAI 兼容）。
- 来源：https://sproutgit.dev/

### 3.11 Canopy（canopy.itsol.tech）

![Canopy Inspector](competitive/img/canopy-inspector.png)

- **组织单位**：project → branch/worktree → session，一 worktree 一 session。
- **交互方式**：xterm.js 真终端 per worktree + Inspector 侧栏（当前动作/context%/cost/tool calls/rate limits）；macOS 刘海显 running/idle/waiting-for-input。
- **布局**：多项目一窗，右侧 Inspector 监控。
- **diff/评审/合并**：偏弱——conventional commit 建议 + Jira/YouTrack issue 链接。
- **运行/预览**：每 worktree 自带 browser tab（存登录/viewport）；Launcher 起 claude/codex/gemini/lazygit。
- **支持 agent**：Claude Code/Gemini CLI/Codex，spawn 为子进程直连官方 API。
- 来源：https://canopy.itsol.tech/

### 3.12 Terragon（terragonlabs.com）⚠️ 已关停（云反例）

![Terragon dashboard](competitive/img/terragon-dashboard.png)

- **状态**：2026-02-09 服务关停，开源快照（Apache-2.0）。
- **组织单位**：Task（web 列表 Today/Yesterday/Older）。
- **交互方式**：**纯一次性后台 prompt**——New Task composer 写 prompt 选 model/repo/branch 点 Execute，agent 在云 sandbox 无人值守跑，进度流到浏览器。
- **布局**：web dashboard 任务分组列表 + composer。
- **diff/评审/合并**：自动 AI commit+PR push，人在 GitHub 审。
- **运行/预览**：每 agent 云 sandbox 容器；apps/www:3000 + broadcast WS；需本地 tunnel。
- **支持 agent**：Claude Code/Codex/Amp/Gemini，BYO 订阅。
- 来源：https://www.terragonlabs.com/ ；https://github.com/terragon-labs/terragon-oss

---

## 4. 横向洞察

### 4.1 共性模式（存活产品都做了）
1. **持久可接管的 agent 会话**：Orca/Superset 把 PTY 交给 daemon 长驻持有、UI 只是订阅者，关 GUI 不丢会话、可重连恢复 scrollback。这是「工作台」与「一次性跑脚本」的根本分野。
2. **评审意见回流 agent**：Orca(diff notes)、Conductor(inline comment→composer)、Vibe Kanban(inline comment→回灌)——评审是穿插在持续对话里的回路，不是一次性终点。
3. **agent 状态自报**：Orca(hook working/blocked/waiting/done)、Canopy(running/idle/waiting-for-input + cost/context/rate-limit)、Crystal(Waiting 态)——并行工作台必须能一眼看出「谁卡住了、谁在等我确认」。
4. **worktree 物理隔离 + 生命周期管理**：创建→跑→删前 git status preflight→清理，是标配；setup/archive hook（Orca `orca.yaml`、Conductor `.conductor/settings.toml`、Superset terminal scripts）已成事实标准。
5. **多入口可编程**：Orca/Superset/Conductor 都送 CLI + SDK + MCP server，把工作台当可编程后端——与 agentor 的 headless 野心同向。
6. **状态检测的事实标准 = hook + 屏幕快照 manifest 双轨**：herdr 用「生命周期 hook 权威（装了插件的 agent）+ 底部屏幕快照 TOML manifest（其余 agent）」两套权威源，且 `blocked` 从严、可 `agent explain` 查判断依据；Orca 用 hook 自报 + OSC 标题解析。这比「PTY 退出事件」可靠得多——完成/卡住是语义状态，不是进程表象。
7. **任务交接/编排都是给 agent 用的 CLI，人在环中的位置很弱**：Orca 的 `orca orchestration ...`、brgr 的 brgr CLI、herdr 的 `agent.prompt/wait` 全是喂给 agent 的命令契约；人要么说一句话派活、要么在 GUI 做 decision gate 裁判。brgr 甚至把评审完全交给 owner agent、人只能看一个不显示产物的只读 board——**人正在从评审位上被挤出去**，这既是趋势也是 agentor 可以反着做（把人的可视化评审位做回来）的差异点。

### 4.2 反例教训（为什么死/停更）
- **Terragon（2026-02 关停）**：纯云后台 fire-and-forget，烧沙箱/compute/tunnel，「笔记本睡了还能跑」撑不起商业模式；且人失去对 agent 的实时控制。
- **Vibe Kanban（2026-04 关停）**：体验领先（第一个做 multi-agent/diff comment/live preview），但免费用户占绝大多数、远程服务收不上钱。教训：**开源产品别押注远程服务收费，坚持本地优先**。
- **Crystal（2026-02 停更）**：「轻量 worktree 管理器 + 本地 rebase」形态太轻，缺 PR/CI/**评审回流**/协作，用户流向 Conductor 那类重闭环产品。
- **共同死因**：一次性跑 + 缺评审回流 + 商业模式（或形态太轻）。agentor 当前形态恰好踩在「一次性 + 只读」这条被证伪的路上。

---

## 5. 对 agentor 当前四要素的检验

| agentor 当前要素 | 存活竞品怎么做 | 结论 |
|---|---|---|
| **① 任务卡列表** | Orca/Conductor/Crystal/Sculptor 的卡背后是**真实 git worktree**（带分支/PR 号/状态点/生命周期），不是抽象逻辑任务；herdr 把 pane 状态向上 rollup 到 workspace；brgr 只有最近 20 task 的只读 board | agentor 任务卡需绑定 worktree/branch/状态，否则丢全貌 |
| **② 一次性 prompt（claude -p 非交互）** | 所有存活产品都是**持续多轮对话**（Orca prefill 后活终端、Conductor chat、Sculptor session 重开、herdr attach 进活 PTY）；一次性派单只是 Dispatcher/Routines 这类补充入口；brgr 把一次性派活当 owner agent 的动作、worker 全自动跑 | **根本分歧点**：agentor 押 `claude -p` 与主流相反，这是形态问题的核心 |
| **③ 只读终端输出** | Orca/Conductor/Claude Squad/Canopy/**herdr** 都是**可写 PTY**（可 split、可 scrollback 搜索、可随时接管）；**herdr 更进一步：server 持有 PTY，detach/SSH 断/重启都不死**；Crystal 至少把输出结构化落库可回放 | agentor 只读日志 = 最原始一档，无法中途追问/纠偏/回放 |
| **④ diff-评审-合并** | Orca/Conductor/Vibe Kanban 都是 **diff 批注→发回活 agent 继续改→in-app PR/CI/merge**；**herdr 这一层完全不做**（纯 runtime）；**brgr 把评审交给 owner agent（封存 diff + accept/reject），人不直接评** | agentor 缺「评审意见回流 agent」闭环与 PR/CI 状态；herdr/brgr 证明评审层正被「agent 自审」取代，反而是 agentor 做「人在环可视化评审」的空位 |

**总判断**：agentor 在 ②③ 两点上与存活竞品根本相反，而这恰是交互模型核心。形态问题不在「任务卡 vs worktree」，而在「一次性非交互 + 只读终端」这套假设本身。

---

## 6. 技术可行性（摘要自 `drafts/pty-feasibility.md`）

- **MyGo terminal 本身就是完整终端模拟器**（libghostty-vt）：Command 模式已实验跑通（`terminal.Options{Command:[]string{"/bin/bash"}}` 出现可交互 bash 提示符）；**Conn 模式天然双向**——"what the terminal reads from it shows, and what is typed is written to it"，键盘输入转发到远端 PTY 零新 API；`Resize` 已留回调接口。
- **daemon 侧要从 `exec.Cmd` 改成 PTY 托管**：现有 `engine/runner.go` 是管道采集（非 PTY），跑 TUI 会退化。Go 生态事实标准是 **`creack/pty`**（纯 Go、无 cgo、跨平台，本机缓存没有，需新增）。
- **传输推荐 WebSocket**：MyGo `plugins/websocket` 是 webview 侧 JS 桥，Go 侧需新增 `gorilla/websocket`（或 `nhooyr.io/websocket`）；继续走 SSE+POST 每条按键一个 HTTP 请求，不推荐。
- **推荐方案 B：daemon 托管 PTY + GUI attach**（与 Orca「PTY 由 daemon 持有、UI 订阅」同构）：关 GUI 不丢会话，CLI/多客户端可 attach。
- **新增依赖仅两个纯 Go 库**：`creack/pty`（daemon PTY 托管）+ `gorilla/websocket`（双向流）。
- **落地两步走**：① 过渡（~1 天，零新依赖）：保留输出日志视图做监控，加「交互终端」按钮，GUI 本地 Command 模式在 worktree 起 PTY 人工接管；② 完整 B（~1–1.5 周）：daemon 改 PTY 托管，加 `/api/tasks/{id}/pty` WebSocket 端点，GUI Conn 模式接 WS。

---

## 7. 推荐形态与拍板决策

> **总判断**：agentor 的问题不在视觉层，在交互模型——**它把「长驻可对话的 agent」当成了「批处理作业」来编排**。在世竞品没有一家用「一次性 prompt + 只读日志」做主交互；与 agentor 当前模型最像的三个样本（Terragon、Vibe Kanban、Crystal）已全部关停或停更。出路是换模型：**worktree 会话 + daemon 托管的可交互持久 PTY + 可回灌的评审回路**。这正好是 agentor 现有架构（headless daemon + GUI/CLI 双客户端 + worktree 引擎）顺理成章的进化，MyGo 也已实测能支撑。

### 7.1 对当前模型的判决（四要素）

| 当前要素 | 判决 | 依据 |
|---|---|---|
| ① 任务卡列表 | **改造**：升级为「worktree 会话」实体，包含 repo 归属、分支、agent、终端组、评审维度 | Orca 左栏 WORKTREES（卡 = 真实 worktree，带分支/PR 号/状态点）；Conductor「workspace = 委派单位，branch/PR = 集成单位」；Superset Project→Workspace |
| ② 一次性 prompt（`claude -p`） | **降级保留**：GUI 主流程不再「发完即走」，初始 prompt 改为预填进活会话；`-p` 批处理只留给 CLI/CI 派单和 demo | Orca 用 prefill 预填 TUI 输入框，不做 `-p` 批处理；Conductor 运行中可 steer；Claude Squad attach 后继续 reprompt；Crystal 有 Waiting 态 |
| ③ 只读终端输出 | **废弃**：改为 daemon 托管、GUI attach 的可交互持久 PTY，作为主操作台，随时追问、随时接管 | Orca 终端即主操作台；Superset terminal daemon 独立持久；Conductor Big Terminal；Claude Squad 可写 PTY；MyGo Conn 模式本身双向（§6） |
| ④ diff-评审-合并 | **保留框架，改造成回路**：三源 diff / 评审 / 冲突回滚合并是现有优势，但要加「行内批注 → 回灌 agent 继续改」 | Orca diff 行 notes 批量发回活终端；Conductor inline comment 变成 composer 附件；Vibe Kanban inline 回灌；Crystal 没有回流，用户流失 |

### 7.2 推荐形态

**组织层级**：Repo（一个 daemon 实例，沿用 `-repo`）→ **Worktree 会话**（分支 + 终端组 + 评审维度，核心实体）→ 终端 Tab（agent PTY 是默认 tab，可再加 shell tab）。对标 Orca 的 repo → worktree → tab → pane；MVP 不做自由分屏，用 `ui.Tabs` 承载同一会话里的 agent 终端和 shell 终端。

**主交互：PTY + agent 原生 TUI，不做结构化聊天。** 在「不自研循环、不解析成伪聊天界面」的约束下，这是推导出来的结论：
- Conductor 的聊天路线要解析每家 agent 的结构化输出（Claude 的 stream-json、Codex 另一套）再自绘对话流。每接一个新 agent 就要写一套适配器，等于自研渲染层，会锁死 agent 生态，与 BYO 的承诺冲突。
- Orca 的 TUI 路线和 agent 无关：终端里能跑的 agent 都能原生工作，不需要适配。
- 走「解析 + 自绘」路线的 Crystal 已停更；在 MyGo 里自绘聊天还要补 markdown、流式、tool-call 折叠，投入产出远不如嵌原生 TUI。
- 新建会话时的初始 prompt 用 bracketed paste 预填进 TUI 输入框（同 Orca 的 paste 方式）。

**窗口布局（延续 v2.1 的减负原则）**：

```
┌────────────────────────────────────────────────────────────────────────────┐
│ ◧ agentor · acme-web (main)          ● daemon   ↻   [＋ 新建 Worktree ⌘N]   │
├─────────────┬────────────────────────────────────────────┬─────────────────┤
│ WORKTREES   │ [✳ claude] [❯ dev] [＋]                     │ Diff        ✕   │
│             ├────────────────────────────────────────────┤ (⌘D 按需展开)   │
│ ▶ feat/login│                                              │ ▸ 文件树         │
│   [claude]  │                                              │   main.go +9 −2 │
│   working   │     agent 原生 TUI（活会话，                  │   README   +5   │
│ ────────────│     可打字追问、可随时接管）                   │ ─────────────── │
│ ▶ feat/pay  │                                              │ 行内批注          │
│   [codex]   │     ▊                                        │  L42 建议重试     │
│   idle      │                                              │ [⏎ 发回 agent]  │
│ ────────────│                                              │ ─────────────── │
│ ○ feat/docs │                                              │ ✔ 通过  ✘ 打回  │
│   [demo]    │                                              │ ⇥ 合并回 main   │
└─────────────┴────────────────────────────────────────────┴─────────────────┘
```

- 左栏：worktree 会话卡，显示分支、agent 徽标、状态（状态点 + 状态词两个通道）。
- 中栏：会话内的终端 Tabs。agent PTY 固定是默认 tab，[＋] 可开 shell tab；tab 由 daemon 持有，GUI 重连不丢。
- 右栏：Diff 默认收起（⌘D 展开），包含文件树、行内批注、评审和合并按钮。
- 默认打开时自动选中最近活跃的会话，中间直接就是活的 TUI，而不是空工作台。

**worktree 会话的完整生命周期**：
1. 新建：选 base 分支、agent，可选填初始 prompt。
2. setup：执行仓库根目录 `agentor.toml` 里的 setup 脚本，首次运行要求信任确认。
3. agent TUI 在 PTY 里运行，初始 prompt 预填进去。
4. 人随时追问或接管；多个会话并行推进，状态在左栏一屏可读。
5. 评审回路：⌘D 看 diff → 行内批注 → 「发回 agent」→ agent 继续改，可以循环。
6. 评审通过后合并回 main（保留现有的冲突自动回滚），或用 gh 开 PR（见 D4）。
7. 归档：删除 worktree 前做 `git status` preflight，有未提交改动就拒绝（参照 Orca `assertWorktreeCleanForRemoval`）。
8. 全程由 daemon 持有会话：GUI 关窗或重启后重新 attach，scrollback 不丢。

**并行状态检测，分两档**：
- MVP 用启发式（和 agent 无关）：PTY 是否存活 + 最近输出活跃度 + 尽量解析 OSC 标题，得出 `working / idle / blocked / exited` 四种状态。
- 增强版用 hook 自报：daemon 开一个本地 HTTP 端点，给 agent 注入 `AGENTOR_HOOK_URL`，由 agent 自报 working/blocked/waiting/done（Orca 的 hook 模式）；不支持 hook 的 agent 回落到启发式。
- 评审结论（approved/rejected/merged）是独立维度，和运行状态互不影响。

**评审回路、运行预览、setup 的位置**：
- 批注回灌：diff 行批注格式化后，用 bracketed paste 发进 PTY。
- dev server：在会话里开一个 shell tab 跑 `agentor.toml` 的 run 预设；PTY 输出里的 URL 做成可点击，用系统浏览器打开，**不内嵌浏览器**。
- setup 脚本放在仓库根目录的 `agentor.toml`（setup / run / archive），提交到仓库即可团队共享。

### 7.3 关键依据（决策 → 证据）

| 设计决策 | 证据 |
|---|---|
| PTY 活终端为主操作台 | Orca 主操作台（9.03 万 star）；Claude Squad attach；Conductor 保留 Big Terminal |
| 不做结构化聊天 | 约束要求；Crystal 走解析路线后停更；Conductor 需要按 harness 逐个解析，与 BYO 泛化冲突 |
| worktree 会话作为实体 | Orca WORKTREES；Conductor workspace；Superset 两级抽象 |
| 预填而不是 `-p` | Orca 的 prompt 注入（promptInjectionMode） |
| daemon 托管会话、关窗不丢 | Superset host/terminal daemon 分离；Orca `daemon-pty-adapter` + 会话恢复 |
| 行内批注回灌 | Orca notes 发回；Conductor inline → composer；Vibe Kanban 回灌 |
| 两档状态检测 | Orca hook 自报 + OSC 标题 fallback |
| setup 与删除 preflight | Orca `orca.yaml` + `assertWorktreeCleanForRemoval`；Conductor `.conductor/settings.toml` |
| 反面警示 | Terragon（2026-02 关停）、Vibe Kanban（2026-04 关停）、Crystal（2026-02 停更） |

### 7.4 与当前实现相比要改的根本点

| 层 | P0 | P1 | P2 |
|---|---|---|---|
| **GUI（MyGo）** | `terminal.Conn` 换成 WebSocket 双向 Conn（键盘转发 + Resize，约 80 行）；任务卡改为 worktree 会话卡；内容区改为会话内终端 Tabs | Diff 面板行内批注 + 发回 agent；新建面板改为「新建 Worktree」（初始 prompt 可选） | URL 可点击、归档入口、hook 状态展示 |
| **daemon / engine** | `runner.go` 从 `exec.Cmd` 改为 `creack/pty` 托管（约 200 行），新增 `gorilla/websocket`；PTY 会话与 GUI 解耦，重启可恢复 | 批注存储 + 回灌格式化；`agentor.toml` + 信任确认；归档 + 删除 preflight | hook 端点 + 环境变量注入；demo-agent 改成可交互的模拟脚本 |
| **API** | `WS /api/worktrees/{id}/pty`（双向流 + resize 帧）+ tab 开关端点 | `POST .../comments`、`.../comments/send`（回灌）、`.../archive` | — |

- 保留：`-p` 批处理通道给 CLI/CI；REST 资源从 task 改名为 worktree，`/api/tasks` 保留一段兼容期；SSE 保留给不需要 attach 的监控。
- 节奏估计：M0 活终端主干约 1–1.5 周（PTY 可行性实验的口径）→ M1 形态切换约 1 周 → M2 评审回路约 1 周 → M3 生命周期约 1 周；MVP 合计约 4–5 周。M0 有实验依据，M1–M3 是设计层面的粗估，开工前需要复核。

### 7.5 差异化定位

> **已被 §8 更新**：补入 herdr 与 brgr 后，定位从下面的「轻量版 Orca」升级为「会话托管 + 任务交接 + 合并闸在人」（§8.1）。轻量从唯一卖点变成底座属性。本节保留作为上一版记录。

**agentor = Orca 的核心体验，装进一个 Go 单二进制。**
- 轻：Go 单二进制，空闲几十 MB 内存（Orca 是 Electron + Chromium）。
- headless daemon 是一等公民：REST + WebSocket + CLI，`agentorctl attach` 可以从终端进入同一个会话；GUI 关窗或重启不丢 agent。
- 本机优先：MIT、无账号、无云、无订阅（Vibe Kanban 死于远程服务收不上钱，也佐证这一点）。

**MVP 明确不做**：内嵌 Chromium / Design Mode（用可点击 URL + 系统浏览器代替）、Monaco 编辑器（用「在 IDE 中打开」跳转代替）、agent 间编排 DAG、SSH 远程 worktree、移动端、Linear/GitLab 等多平台集成、自绘聊天界面、自定义看板状态列。

### 7.6 需要用户拍板的决策点

| 编号 | 决策 | 选项 | 推荐 |
|---|---|---|---|
| **D1** | 主交互路线 | A. PTY + 原生 TUI ／ B. 结构化聊天为主、PTY 为辅 | **A**：和 agent 无关，Orca 已验证，MyGo 已实测可行；B 需要逐个 agent 写解析适配，违背「不做伪 agent」 |
| **D2** | MVP 范围 | A. 单 repo 对应单 daemon ／ B. 多 repo 注册表 | **A**：架构不用改；B 至少多 2 周，放到下个版本 |
| **D3** | 状态检测 | A. 启发式打底 + hook 增强 ／ B. 只用 hook ／ C. 只用启发式 | **A**：B 对 claude/codex 以外的 agent 完全看不到状态；C 永远猜不准 blocked |
| **D4** | 合并路线 | A. 本地合并回 main 为主 ／ B. gh 开 PR 为主 ／ C. 双轨 | **A**：没有外部依赖，是现有能力；检测到 gh 时再亮出 PR 按钮，作为 P2 增强 |

> D1–D4 的推荐在补入 herdr / brgr 之后**保持不变**（新证据进一步强化了 D1 和 D3），并新增 D5–D7。完整的最新决策表见 §8.5。

拍板后，下一步是出 v3.0 完整规格（新形态全量规格，不是 v2.2 delta），再按 M0→M3 落地。

---

## 8. 差异点更新：会话托管 + 任务交接 + 人回到评审位

> 本章回应用户提出的方向：「在 herdr 的基础上，还能实现 Orca 的任务交接」。依据：`drafts/herdr.md`、`drafts/orca-handoff.md`、`drafts/brgr.md`（均附一手来源）。运行时怎么选见 §9。

**结论**：方向成立。三家证据恰好留出一个空位：herdr 只做运行时，明确不碰评审；Orca 的交接是给 agent 用的 CLI（实验性、结果不回流、GUI 里查不到图形任务图）；brgr 直接把人从评审位拿掉。**目前没有一家同时做到「agent 间交接 + 结构化交接上下文 + 结果必须经过人的 diff 评审才能进 main」。**

初步方向需要精确成四点：
1. 「herdr 的会话托管」指的是托管**语义**（后台持有会话、关窗不丢、重启续接、状态可解释），不等于依赖 herdr 这个软件（§9 说明为什么）。
2. 「Orca 的任务交接」指 **full handoff（轻量交接）**，MVP 不做 supervised orchestration（Run/Task/Dispatch + DAG 的重契约，Orca 自己也是实验性、需手动开启）。
3. 「人回到评审位」指**合并闸在人**：任何结果进 main 之前必须经过人的 diff 评审。
4. 「任务图」MVP 用缩进树，不做画布。

### 8.1 差异点定位

**一句话：agent 之间可以把任务交接出去，人只在验收位出现。每次交接带结构化上下文包，结果封存后必须经过人的 diff 评审才能合并，全部装在一个 Go 单二进制的原生 GUI 里。**

| 对手 | 它强在哪（如实承认） | agentor 强在哪 | agentor 弱在哪 |
|---|---|---|---|
| **herdr**（43.7k star，Apache-2.0） | 运行时成熟度远超：自动探测 22 个 agent，hook + 屏幕匹配两套状态来源且能 `agent explain`，重启后用各家 resume 命令续接，SSH 多机，社区插件 1,548 个，Vercel 官方 Sandbox 插件 | 它明确不做的正是 agentor 的主体：三源 diff、行内批注、合并闸；它也没有交接语义（只有 worktree create，没有所有权转移、brief、结果回流） | 运行时要自建；社区量级差距大 |
| **Orca**（9.03 万 star） | 全家桶：内嵌 Chromium、Monaco、应用内 PR/CI、SSH、移动端 | 交接是**给人用的工作流**：Orca 的 full handoff 只传一段自由文本、不回流结果、没有确认闸；其 decision gate 可以由 coordinator agent 裁决，而 agentor 的合并闸永远在人 | 生态与集成面差距大 |
| **brgr**（3 star，单人维护） | 「封存 diff → 显式 accept → 才 apply」的内核极简，作者每日自用；递归子 agent、主子问答都已实现 | 人有评审位：brgr 的只读 board 连产物内容都不显示，没有 diff viewer、没有合并按钮，作者自述「没有一行代码保证被人读过」 | 强制人审一定慢于 owner agent 自动裁决——这是定位选择，不是纯优势 |

三家的共同空洞是**人作为验收者的界面**，这是 agentor 能占住的位置。

### 8.2 GUI 能做好、TUI 做不好的部分

| 能力 | MyGo GUI | TUI 的局限 |
|---|---|---|
| diff 行内批注评审 | 文件树 + 逐行着色 + 行级批注 + 批量发回（三源 diff 已跑通） | 单列文本流，没有文件树和行级批注 UI；brgr 的 `diff TASK` 是整段打到终端 |
| 任务图 | MVP 用 `ui.Tree` 缩进树：父子缩进 + 来源徽标 + 状态点 + 待评审红点沿树汇总；画布泳道放到 P2 | 只能 ASCII 缩进树（brgr `status --tree`），没有状态色和折叠 |
| 交接上下文编辑 | 四个字段的多行编辑 + 自动附件清单 + diff stat 预览 + 确认按钮 | 多行结构化中文编辑是已知痛点 |
| 多任务一览 | 10 个以上并行会话，谁卡住、谁待评审一屏可读 | 受行宽限制，只能滚动列表 |
| 封存报告阅读 | 结构化结果卡（三句摘要 + stat + 文件清单），一键展开 diff | 只能输出 JSON |
| 状态可解释 | 状态点悬停显示判定依据（hook 上报 / 命中的屏幕规则），相当于 herdr `agent explain` 的悬停版 | 需要另敲命令 |

**GUI 不占优的地方**：SSH 远程是 herdr 主场；资源占用比 TUI 高一个量级（仍比 Electron 低一个量级）；键盘流和脚本用户不需要 GUI——agentor 的答案是 CLI 一等公民，而不是用 GUI 硬拼；插件生态短期追不上。所以**不在运行时体验上和 herdr 竞争，只在「交接语义 + 评审闸 + 可视化」上竞争**。

### 8.3 交接在 agentor 里的产品形态

**谁发起**
- 人发起：在任意会话的操作条点「交接出去 ⌘H」，打开交接编辑器（MVP）。
- agent 发起：agent 在会话里调用 `agentorctl handoff`，daemon 弹出非模态确认卡，人可以批准、编辑 brief 或拒绝（P1）。
- **agent 发起的交接默认必须人确认**：交接会新建 worktree、占用并行额度、产生一条要人评审的线。设置里可以按 agent 开白名单。这是和 Orca「投递成功即完成、没有闸」的刻意差异。

**上下文包（显式可编辑）**
- brief 四个字段：Target（范围）、Change（要产出什么）、Constraints（不许动什么）、Acceptance（怎么证明完成）。对齐 Orca Task spec 的自包含要求，把自由文本升级为结构化模板。
- 自动附件（比 Orca 多做的一步）：源会话分支名、三源 diff stat、改动文件清单，只读可预览。Orca 明确不自动带 diff 和文件上下文，这是它真实的摩擦点。
- 接收方默认从 main 或指定 base 新开独立分支，父会话的改动不自动跟过去（叠加分支留到 P2）。交接记录落盘，事后可审计。

**任务图**：MVP 是左栏 `ui.Tree` 缩进树，加「↳ 来自 feat/login」来源徽标。不做画布 DAG，原因有三：画布自绘成本高，也违背减负原则；full handoff 下交接关系本来就是树，缩进没有歧义；Orca 的 GUI 里也查不到图形 DAG。

**结果回流：封存 → 人审 → 合并或打回**
1. 接收方 agent 通过 hook 自报完成（或启发式判定为 idle）后，daemon **封存结果**（借鉴 brgr 的 seal）：三句摘要（改了什么 / 发现了什么 / 还剩什么）+ 三源 diff 快照 + 文件清单 + base commit。完成信号是结构化的封存事件，不是进程退出（与 brgr、Orca 的 `worker_done` 同义）。
2. 状态变为「待评审」，出现红点；窗口失焦时发系统通知。
3. 人在 Diff 面板评审：顶部是封存报告卡，下方是行内批注。
4. 通过 → 合并回 main（保留冲突自动回滚）；打回 → 批注和理由格式化后粘贴回接收方 agent 的 PTY（复用已有的回灌），可以多轮。
5. 发起方回流通知（补 Orca 不回流的坑）：合并或打回后，向发起方 agent 的 PTY 注入一行结果；如果发起会话已经退出，就写到卡片状态行。

**布局线框（在 §7.2 三栏基础上做三处增量：左栏缩进树、中栏交接确认横幅、右栏封存报告卡）**

```
┌──────────────────────────────────────────────────────────────────────────────┐
│ ◧ agentor · acme-web (main)            ● daemon   ↻   [＋ 新建 Worktree ⌘N]  │
├──────────────┬─────────────────────────────────────────┬─────────────────────┤
│ WORKTREES    │ ⤴ claude 请求交接 → codex                 │ Diff           ✕   │
│              │ brief: 修复登录超时（Target/Change/       │ (⌘D)               │
│ ▶ feat/login │  Constraints/Acceptance 四段）            │ ┌─ 封存报告 ──────┐ │
│   [claude] ● │ 附件: diff +12 −3 · 3 files [预览]       │ │改了 x/y；发现 z；  │ │
│   ├─↳ feat/  │ [批准交接] [编辑 brief] [拒绝]            │ │剩 w。+12 −3 files │ │
│   │  login-x1│───────────────────────────────────────────│ └─────────────────┘ │
│   │  [codex] │ [✳ claude] [❯ dev] [＋]                  │ ▸ 文件树             │
│   │  待评审◉ │                                           │   main.go  +9 −2    │
│   └─↳ feat/  │                                           │ 行内批注…            │
│      x2-fix  │     agent 原生 TUI（活会话，              │ [⏎ 批注发回 agent]   │
│      [demo]▶ │     可打字追问、可随时接管）               │ ─────────────────── │
│ ──────────── │                                           │ [✔ 通过] [✘ 打回]   │
│ ▶ feat/pay   │     ▊                                     │ [⇥ 合并回 main]     │
│   [codex] ○  │                                           │                     │
└──────────────┴─────────────────────────────────────────┴─────────────────────┘
```

交接几乎完全由已有能力组合而成：新建 Worktree + brief 预填 + 现有 diff/批注/合并 + 现有回灌。新增的只有交接记录、封存报告卡、树形左栏和确认横幅。

### 8.4 对 §7 的更新

- **保持**：D1 的 PTY + 原生 TUI（herdr 43.7k star 再次验证活 PTY 托管是主流）；worktree 会话实体；两档状态检测（herdr 同样是 hook 优先、屏幕匹配兜底、blocked 从严）；批注回灌；daemon 托管会话；v2.1 减负原则（交接不新增常驻区域，全部按需出现）。
- **调整**：
  1. 差异化定位从「轻量版 Orca」升级为 §8.1 的价值主张。
  2. MVP 不做清单新增两条：不做 supervised orchestration（Run/Task/Dispatch、coordinator、DAG 推到下个版本）；不做画布任务图。
  3. 会话生命周期在评审环节为交接产物增加「封存 → 人审 → 合并或打回回灌」支线，主流程不变。
  4. 状态检测增加「判定依据可解释」（借鉴 `agent explain`）。

### 8.5 决策点（D1–D7，最新）

| 编号 | 决策 | 选项 | 推荐 |
|---|---|---|---|
| **D1** | 主交互路线 | A. PTY + 原生 TUI ／ B. 结构化聊天为主 | **A**（不变，herdr 新证据强化） |
| **D2** | MVP 范围 | A. 单 repo 单 daemon ／ B. 多 repo 注册表 | **A**（不变；交接产生的多个会话仍在同一 repo 内） |
| **D3** | 状态检测 | A. 启发式打底 + hook 增强 ／ B. 只 hook ／ C. 只启发式 | **A**（不变），增加悬停显示判定依据 |
| **D4** | 合并路线 | A. 本地合并为主 ／ B. gh 开 PR 为主 ／ C. 双轨 | **A**（不变）；交接产物和普通会话共用同一道「人审 → 合并」闸 |
| **D5（新）** | 交接 MVP 范围 | A. 只做 full handoff + 评审回流 ／ B. 一开始就做 DAG 编排 | **A**：结构化 brief + 确认闸 + 封存结果 + 人审合并 + 缩进树。B 是给 agent 用的重契约，Orca 自己都是实验性、需手动开启；先验证交接本身有人用 |
| **D6（新）** | 谁能发起交接 | A. MVP 只允许人发起，agent 发起放 P1 ／ B. 一开始两者都支持 | **A**；agent 发起时默认必须人确认，可按 agent 设白名单 |
| **D7（新）** | 运行时基座 | ① 依赖 herdr ／ ② 自研 PTY ／ ③ 自研为主 + herdr 可选适配器 | **③**，详见 §9。前提：交接、评审、封存语义定义在 agentor 自己的 API 层，不透传 herdr 概念，保证运行时可替换 |

### 8.6 风险与反证

1. **Orca 补上 GUI 任务图和结构化交接**（它已有 OrchestrationPage 等组件，转正完全可能）。应对：不拼功能面（必输），拼组合（Go 单二进制 + 本机无账号 + 合并闸在人）和执行速度。
2. **herdr 生态长出评审层**（Vercel Sandbox 插件已经把「改动以 git patch 回本地」做成官方集成，已有端倪）。应对：TUI 插件做不出行内批注 + 文件树 + 报告卡（§8.2）；更关键的是让进 main 的路只经过 agentor daemon。
3. **交接 / 编排需求本身未被大规模验证**（最重要的反证）：Orca 的编排是实验性、需手动开启；brgr 只有 3 star。应对：full handoff 是**便宜的增强而不是赌注**，几乎全是已有能力的组合；用得少就退化为「新建 Worktree」，不伤主干；MVP 坚决不做 DAG。
4. **人的评审位成为吞吐瓶颈**：brgr 把裁决交给 owner agent、Orca 允许 coordinator 拍板，都是因为人审不过来。应对：让 agent 先产出预审摘要（三句式 + 自检结论），人只做终审；同时如实承认这是定位选择，agentor 面向「需要人把关的开发流程」，全自动无人值守不是目标场景。
5. **运行时绑定风险**：见 §9。

### 8.7 关键依据

| 决策 | 证据 |
|---|---|
| 交接只做 full handoff，不做 DAG | Orca 指南把 Full Handoff 和 Supervised Orchestration 列为互斥路径；后者是给 agent 的重契约、实验性（`drafts/orca-handoff.md`） |
| 合并闸在人 | brgr 的人只能看不显示产物的只读 board；Orca decision gate 可由 coordinator 裁决（`drafts/brgr.md`、`drafts/orca-handoff.md`） |
| 四字段结构化 brief | Orca Task spec 的自包含契约；其 full handoff 只有自由文本 |
| 自动附 diff stat 和文件清单 | Orca 明确不自动携带 diff、文件、分支上下文 |
| 封存后再人审 | brgr sha2 封存 + 显式 accept 才 apply；Orca `worker_done` 是结构化完成信号而非进程退出 |
| 打回回灌 | Orca diff notes 发回活终端；brgr revise |
| 缩进树而不是画布 | MyGo `ui.Tree` 原生可用，Canvas 成本高；Orca GUI 没有图形 DAG 的证据 |
| agent 发起需人确认 | 成本外溢；Orca 信任预设先例 |
| 状态可解释 + 两档检测 | herdr `agent explain` + hook / 屏幕匹配双来源（https://herdr.dev/docs/agents/ ） |
| 发起方回流通知 | Orca full handoff 明确「Do not wait for the receiving agent to finish」，不回流 |

---

## 9. 运行时选型：直接用 herdr，还是自研 PTY 托管

> 依据：`drafts/runtime-and-engine.md`、`drafts/herdr.md`、https://herdr.dev/docs/socket-api/ 。

**结论：选 ③——自研 PTY 托管为主，herdr 做成可选的「状态与编排」后端；GUI 的终端不能通过 herdr 嵌入。**

### 9.1 决定性事实：herdr 的公开 API 拿不到终端字节流【已核实】

GUI 要把 agent 的原生 TUI 当主操作台，MyGo terminal 需要原始 ANSI 字节流。herdr 的公开 socket API（https://herdr.dev/docs/socket-api/ ）：
- `pane.read` 只按**行**返回文本，source 可选 visible / recent / recent-unwrapped / detection（detection 就是状态检测用的底部屏幕快照），参数是行数；
- 方法清单里没有订阅原始输出字节流的方法，事件只有 `pane.output_matched`、`pane.wait_for_output`；
- `pane.resize` 调的是分屏比例，不是终端行列数；
- pane-graphics 的 socket API 已被移除，官方说明没有替代方案。

所以写不出能接到 MyGo terminal 的连接，GUI 最多只能显示文本快照并转发按键（没有 alternate screen、鼠标、bracketed paste），做不到可交互 TUI。**「以 herdr 为运行时、agentor 只做 GUI + 交接层」在终端这一块走不通。**

### 9.2 API 覆盖面

| GUI 需要的能力 | herdr 方法 | 判定 |
|---|---|---|
| 终端字节流 attach | `pane.read`（按行文本） | ❌ 不能 |
| 键盘输入 | `pane.send_text` / `send_keys` / `send_input` | ✅ |
| 终端行列 resize | `pane.resize` 只调分屏比例 | ⚠️ 部分 |
| agent 状态订阅 | `pane.agent_status_changed` 事件、`agent.list/get` | ✅ |
| 状态判定依据 | `agent.explain` | ✅ |
| worktree 管理 | `worktree.create/open/remove` + 生命周期事件 | ✅ |
| 下发 prompt 并等完成 | `agent.prompt`（带 `wait`） | ✅ |
| 会话持久 | server 持有 PTY；重启后靠 agent 的 resume 命令续接 | ✅ |

### 9.3 依赖风险

| 风险 | 说明 |
|---|---|
| 一人维护 | 核心开发基本一人，bus factor ≈ 1 |
| 协议仍在快速变化 | v0.9.x，每日 preview；外部 pane-graphics API 已被移除过一次 |
| 许可证可能再变 | 已从 AGPL + 商业双许可改为 Apache-2.0；公司融资后未来仍可能调整 |
| 安装门槛 | 用户要额外装 Rust 二进制、起 herdr server、装集成 hook |
| Windows | 走命名管道，能用但不是重点平台 |
| 叙事削弱 | 「Go 单二进制即可运行」变成「依赖一个 Rust 后台进程」 |
| 行为不可控 | TUI 渲染、scrollback、鼠标协议都在 herdr 手里，要改只能提 PR 等发版 |

### 9.4 许可影响

- **许可证时间线【已核实】**：2026-03 首次发布 → 2026-05-26「docs: clarify dual licensing」（AGPL + 商业双许可）→ 2026-07-22「chore: relicense herdr under apache-2.0」。来源：https://github.com/herdrdev/herdr/commits/HEAD/LICENSE 。用户此前记得的 AGPL 是 5–7 月期间的真实状态。
- **现在（Apache-2.0）**：Apache-2.0 定义中，衍生作品不包括「保持可分离、或仅按名链接 / 绑定其接口」的作品。agentor（MIT）作为独立进程，通过本地 socket 调用独立运行的 herdr，落在这个豁免内，可以继续 MIT 发布【条文推断，非 herdr 官方声明】。
- **假如仍是 AGPL（对照）**：AGPL §13 针对「通过网络与软件交互的用户」。本地 socket 调用独立进程是否触发，法律上本身有争议；即使不传染，AGPL 对链接和聚合的解释空间远大于 Apache，分发会谨慎得多。7 月改为 Apache 对 agentor 是实质利好。
- **Apache-2.0 不可撤回**：已发布的 Apache 版本永远可用；但不能保证将来的新版本还是 Apache。若采用，应锁定版本。

### 9.5 推荐理由

1. agentor 的差异化在评审闭环、人在评审位和原生 GUI，不在终端运行时本身（herdr 草稿也得出「正面硬拼运行时必输」）。
2. GUI 的终端渲染无论选谁做后端，都必须自己拿 PTY 字节流（§9.1）。
3. 把产品命脉放在一人维护的 v0.x 协议上，风险过高。
4. herdr 仍有价值：engine 抽象出 `Runtime` 接口，默认 `localRuntime`（`creack/pty` 自研 PTY + WebSocket）；`herdrRuntime` 适配器只桥接会话生命周期、agent 状态和 worktree 管理，不做终端嵌入。这样既保住「Go 单二进制能跑」，也不拒绝 herdr 用户。
5. 工作量：Runtime 接口抽象约 2 天；localRuntime 约 1 周（`drafts/pty-feasibility.md`）；herdrRuntime 适配器约 2–3 天（可放后）。

### 9.6 实现交接 + 人在评审位需要新增的引擎能力

现有 engine：`Task{ID, Name, Branch, Dir, Command, Agent, Env}` + `Runner` 状态机（pending → running → done/failed）+ `Review` + `Diff` + `Merge`。以下全部是加字段、加表，不改现有语义。

| 能力 | 数据模型 / API 草案 | 借鉴 | 工作量 | 优先级 |
|---|---|---|---|---|
| 交接协议 | `Handoff{ID, FromTaskID, ToTaskID, Brief, Status, ...}`；`POST /api/tasks/{id}/handoff`（建接收方任务、投递 brief、停原任务）、`GET /api/handoffs` | Orca full handoff | 2–3 天 | P0 |
| 上下文打包（可编辑） | `HandoffContext{Target, Change, Constraints, Acceptance, DiffRef, Files, Summary}`，落盘 `.agentor/handoff-<id>.md`；`GET/PUT /api/handoffs/{id}/context` | Orca Task spec；§8.3 自动附件 | 2 天 | P0 |
| 防过期完成信号 | `TaskState.DispatchEpoch`（每次重跑或交接 +1）；评审、结算接口必须带 epoch，不匹配返回 `409 fenced`；GUI 提示「已重新派发，旧结果作废」 | Orca `consumer_fenced` + dispatch id 权威 | 2 天 | P0 |
| 结果回流（封存报告） | `Report{Outcome, Summary, FilesModified, ReportPath}`，接入现有 Review / Merge | brgr seal；Orca `worker_done` | 1–2 天 | P1 |
| 任务间依赖（DAG） | `Task.Deps []string`，新增 `StatusReady`；依赖全部完成后自动 ready | Orca Run/Task | 2 天 | P2（D5 推荐 MVP 不做） |
| agent 状态检测 | `AgentStatus ∈ {working, blocked, idle, done}` + `Reason`；hook 写 `.agentor/state.json` 优先，输出缓冲 + TOML manifest 匹配兜底；`GET /api/tasks/{id}/explain` | herdr hook + 屏幕快照 manifest + `agent explain` | 3–5 天 | P2（与 §7 的 M0–M3 合并排期） |

P0 约 1 周，加上 P1 即构成「会话托管 + full handoff + 人在评审位」的最小闭环。以上工作量是设计层估算，开工前需复核；排期上排在 §7.4 的 M0（活终端主干）之后。

---

## 附录 A：来源链接汇总

- Orca：https://www.onorca.dev/ ｜ https://github.com/stablyai/orca ｜ https://grok-wiki.com/public/docs/stablyai-orca-2036d532bf1c/llms-full.txt ｜ 交接深挖 https://github.com/stablyai/orca/blob/main/skill-guides/orca-cli.md ｜ https://github.com/stablyai/orca/blob/main/skill-guides/orchestration.md
- herdr：https://herdr.dev ｜ https://github.com/herdrdev/herdr ｜ https://herdr.dev/docs/session-state/ ｜ https://herdr.dev/docs/socket-api/ ｜ https://herdr.dev/docs/agents/ ｜ 许可证提交历史 https://github.com/herdrdev/herdr/commits/HEAD/LICENSE ｜ https://vercel.com/changelog/give-every-agent-in-herdr-its-own-vercel-sandbox
- brgr：https://github.com/justn-hyeok/brgr ｜ https://docs.rs/crate/brgr-cli ｜ https://raw.githubusercontent.com/justn-hyeok/brgr/main/docs/guides/reference.md
- Conductor：https://www.conductor.build/docs ｜ https://www.conductor.build/docs/reference/harnesses ｜ https://www.conductor.build/docs/concepts/workflow ｜ https://www.conductor.build/docs/api
- Superset：https://docs.superset.sh/ ｜ https://docs.superset.sh/cli/cli-reference ｜ https://docs.superset.sh/sdk/reference
- Sculptor：https://imbue.com/sculptor/ ｜ https://imbue.com/blog/containers
- Claude Squad：https://github.com/smtg-ai/claude-squad
- Vibe Kanban：https://github.com/BloopAI/vibe-kanban ｜ https://www.vibekanban.com/blog/shutdown
- Crystal：https://github.com/stravu/crystal
- SproutGit：https://sproutgit.dev/
- Canopy：https://canopy.itsol.tech/
- Terragon：https://www.terragonlabs.com/ ｜ https://github.com/terragon-labs/terragon-oss

## 附录 B：截图清单（相对路径 `competitive/img/`）

| 文件 | 竞品 | 画面 |
|---|---|---|
| `orca-og-image.png` | Orca | 三栏：WORKTREES 卡 / Claude Code 真 TUI / shell pane + diff 面板 |
| `orca-orca-split-screen.jpg` | Orca | 分屏：Claude Code 终端 + 嵌入 VS Code 打开 AGENTS.md |
| `orca-orca-cli-demo.jpg` | Orca | orca CLI 演示 |
| `orca-ssh-demo.jpg` | Orca | SSH 远程 worktree 演示 |
| `orca-github-social.png` | Orca | GitHub 仓库社交预览 |
| `conductor-hero-light.webp` | Conductor | 主界面三栏（浅色） |
| `conductor-hero-dark.webp` | Conductor | 主界面三栏（深色） |
| `superset-home.png` | Superset | 左导航 + Projects + "What should we build next?" composer |
| `sculptor-hero.png` | Sculptor | agent 列表 + chat + Plan/Changes/Suggestions tab |
| `sculptor-secondary.png` | Sculptor | 官网第二张配图 |
| `claude-squad-screenshot.png` | Claude Squad | TUI 全貌：session 列表 + preview/diff |
| `vibe-kanban-overview.png` | Vibe Kanban | 看板总览 |
| `vibe-kanban-workspace.png` | Vibe Kanban | 单个 workspace 视图 |
| `crystal-create.png` | Crystal | project→session 树 + Output transcript |
| `crystal-diff.png` | Crystal | Changes tab：commits + side-by-side diff |
| `crystal-run.png` | Crystal | Terminal tab 跑 Run + 弹浏览器预览 |
| `sproutgit-main.png` | SproutGit | worktree 列表 + Graph/Changes/Terminal/Files tab |
| `canopy-inspector.png` | Canopy | Claude Inspector：动作/context/cost/tool calls/rate limits |
| `terragon-dashboard.png` | Terragon | web 任务列表 + New Task composer |
| （无静态图） | herdr | 官网 hero 为 MP4 视频（https://github.com/user-attachments/assets/043ec09f-4bdd-41d5-aee0-8fda6b83e267）；画面：左 spaces 侧栏 + agent 状态点 + 三 pane（活 Claude Code TUI / `bun run dev` / codex 测试输出） |
| （无静态图） | brgr | 纯终端无 GUI，未截图；「Open brgr status」为终端里只读 board |
