# Crystal（github.com/stravu/crystal）竞品调研草稿

> 调研日期：2026-10-12。作者：Stravu（jordan@stravu.com），MIT 许可，3.1k star。
> **重要状态：Crystal 已于 2026 年 2 月停更（deprecated），官方继任者是 Nimbalyst（nimbalyst.com，github.com/Nimbalyst/nimbalyst）。** 仓库归档式保留，仍可下载使用，但不再更新。继任者转向「AI-native workspace + Monaco/RevoGrid/Excalidraw 多编辑器」，形态已变。
> 主源：https://github.com/stravu/crystal 、https://raw.githubusercontent.com/stravu/crystal/main/README.md 、https://github.com/stravu/crystal/tree/main/docs 、https://raw.githubusercontent.com/stravu/crystal/main/docs/CRYSTAL_ARCHITECTURE.md 、https://raw.githubusercontent.com/stravu/crystal/main/docs/SESSION_OUTPUT_SYSTEM.md 、https://raw.githubusercontent.com/stravu/crystal/main/package.json

---

## 0. 产品状态（先讲清楚）

- README 首屏即「Crystal Is Now Nimbalyst / Deprecated: February 2026」。(https://github.com/stravu/crystal)
- 迁移到 https://nimbalyst.com/ ，文档 https://docs.nimbalyst.com/ 。
- Nimbalyst 新特性：agents stream edits 进打开的编辑器；Monaco / RevoGrid / Excalidraw 多编辑器；local-first 文件模型（Markdown/JSON/CSV）；保留 git worktree 隔离。**它已经不是 Crystal 这个「worktree 管理器」形态了**。
- 因此本调研聚焦 **Crystal 本身（停更前形态）**——这恰恰是 agentor 最该看的参照，因为它和 agentor 定位最像（开源、Electron、本机 worktree 并行）。

## 1. 核心组织单位

**两层：project（=1 个 repo）→ session（=1 个 agent 会话 / 1 个 git worktree / 1 条 branch）。**

- DB schema：`projects 1—N sessions 1—N session_outputs / conversation_messages / execution_diffs / prompt_markers`。(https://raw.githubusercontent.com/stravu/crystal/main/docs/CRYSTAL_ARCHITECTURE.md)
- `projects` 字段：name / path / system_prompt / run_script / main_branch。
- `sessions` 字段：project_id / name / prompt / status / worktree_path / branch_name / archived。
- 侧边栏是「PROJECTS & SESSIONS」树：project 文件夹下面挂 session 节点，每个节点带状态点（截图 `img/crystal-create.png`：Snake/Pong/Flappy Bird Clone 三个 project，下面各有多个 session）。
- **session 生命周期**：Created → Initializing（建 worktree）→ Running → **Waiting（需要用户输入）** → Running → Completed / Error / Stopped → Archived。(同上)
- **关键：有 Waiting 态**——说明 agent 可以停下来等人追问，不是一次性跑完就结束。

## 2. 和 agent 的交互方式

**主交互 = 多轮对话（但 UI 是「终端风 transcript」，不是 iMessage chat bubble）。同时有独立的 Terminal tab（PTY）。**

- 它**不是把 Claude Code 的 TUI 嵌进 PTY**，而是**解析 Claude 的结构化输出（stream-json）自己渲染**：
  - SESSION_OUTPUT_SYSTEM.md：「Raw JSON messages from Claude are stored as-is in the database. Stdout/stderr outputs are stored directly. No formatting or transformation happens at storage time.」「For JSON messages, a **formatted stdout version** is sent to the frontend for the Output view. The original JSON is also sent for the **Messages view**.」(https://raw.githubusercontent.com/stravu/crystal/main/docs/SESSION_OUTPUT_SYSTEM.md)
  - 即双视图：**Output view**（把 JSON 格式化成人类可读的 transcript）和 **Messages view**（原始 JSON）。截图 `img/crystal-create.png` 的 Output 就是这种格式：`[10:59:03 AM] 🤖 Assistant` / `🔧 Tool: TodoWrite` + Parameters / Result 块，黑底等宽字体——**是 Crystal 自己画的 transcript，不是 Claude Code 原生 TUI**。
- **多轮追问**：底部 composer「Continue conversation… (⌘↩ to send)」+ Continue 按钮 + `ultrathink` 勾选；提示「This will interrupt the current session if running and restart with conversation history.」(截图 `img/crystal-create.png`)
- **PTY 确实存在**：依赖 `@homebridge/node-pty-prebuilt-multiarch`，main/src/services 里有 `terminalSessionManager.ts` / `terminalPanelManager.ts`。但 PTY 用在独立的 **Terminal tab**（开 shell / dev server / 浏览器预览），而不是承载 agent TUI。(https://raw.githubusercontent.com/stravu/crystal/main/package.json)
- **结论（针对 agentor 最关心的问题）**：Crystal 走的是 **「stream-json 解析 + 自绘 transcript」路线**，不是「PTY 嵌 TUI」。PTY 只用来跑通用终端/预览。这和 agentor 现在「只读终端输出」的区别在于：Crystal 把输出**结构化**了（Assistant/Tool/Result 分块、可折叠、存 DB、可回放），而不是裸日志流。

## 3. 窗口布局与信息架构

三栏（截图 `img/crystal-create.png` / `crystal-diff.png` / `crystal-run.png`）：

- **左栏**：顶部 Sessions / Prompts 两个 tab；下面 PROJECTS & SESSIONS 树（project 文件夹 → session 节点，状态点）；底部 New Project。右侧还有一个** Prompt History** 侧栏（`#1 make a snake game… just now · 46s (ongoing)`）。
- **中心主区**：
  - 头部：session 名 + worktree 路径面包钉（`…/worktrees/make-snake-1`）+ 状态 pill（Running）+ 三个动作按钮：**Rebase from local main / Rebase to main / </> Open IDE**。
  - 右上 tab：**Output / Messages / Changes / Terminal**（四选一覆盖中心区）。
  - 主体：Output=transcript 流；底部「Claude is working…」+ 计时器 + Cancel；composer + ultrathink。
- **没有右侧三栏的 Changes 面板**——diff 是 Changes tab 全屏切换，不是常驻侧栏。

## 4. diff、评审、PR/合并流程

**偏轻：本地 diff + rebase，没有 PR 流程、没有 inline 评论、没有 CI。**

- Changes tab（截图 `img/crystal-diff.png`）：「File Changes +29 -0 1 file」；左子窗是 **Commits 列表**（Select All Commits、可点选/Shift 选 commit），右子窗是 **Unified / Side-by-side** diff。
- 合并动作只有头部的两个按钮：**Rebase from local main**（把 main 合进 worktree）和 **Rebase to main**（把 worktree 推回 main）。**没有 GitHub PR、没有 Checks、没有评审评论回流。**
- Git 操作流（ARCHITECTURE.md）：Rebase from main = `git fetch origin && git rebase origin/main`；Squash = `git reset --soft origin/main && git commit`；Diff = `git diff origin/main` 后 parse 存 DB。
- 对比 Conductor：Crystal 的评审闭环是**断的**——你只能看 diff/rebase，不能让 agent 根据评论继续改。这大概也是它被更重的 Conductor / Nimbalyst 取代的原因之一。

## 5. 运行和预览

- `projects.run_script` 字段：每个 project 配一条运行脚本；`runCommandManager.ts` + `scriptExecutionTracker.ts` 管理。
- Run 按钮（截图 `img/crystal-run.png` 右下角蓝色 `Run`）触发后，在 **Terminal tab** 里起进程，并**直接弹出浏览器预览**（截图里是 Chrome 打开 snake game，URL 指向 `/private/tmp/demo/worktrees/make-…`）。
- worktree 生命周期：session 创建时建 worktree（`worktreeManager.ts` + `worktreeNameGenerator.ts`），archive 时清理。任务队列（Bull / simpleTaskQueue）串行处理建 worktree / git 操作 / 清理。
- 没有 dev server 端口管理的证据；没有 cloud/容器——纯本机 worktree。

## 6. 支持哪些 agent、怎么接入

- README：「Run multiple **Codex and Claude Code** AI sessions in parallel git worktrees.」(https://github.com/stravu/crystal)
- package.json 直接 **bundled `@anthropic-ai/claude-code ^2.0.0`** + `openai ^5.1.1` + `@anthropic-ai/sdk`。即 Claude Code 作为 npm 包内嵌，Codex 走 OpenAI SDK。
- 有 `cliManagerFactory.ts` + `cliToolRegistry.ts` + `docs/ADDING_NEW_CLI_TOOLS.md` + `docs/IMPLEMENTING_NEW_CLI_AGENTS.md`——**架构上为接入更多 CLI agent 预留了注册表**（但这两个文档本次 fetch 失败，未能读到接入细节，标「查不到」）。
- 有 MCP：`@modelcontextprotocol/sdk` + `mcpPermissionBridge.ts` / `mcpPermissionServer.ts` / `permissionManager.ts`——给 agent 用 MCP 工具时的权限桥。

## 7. 值得 agentor 借鉴的差异点 + 技术栈

**值得借鉴：**
1. **「DB 是 single source of truth，JSON 原样存，展示时再格式化」**——transcript、tool calls、diff 全部结构化落库（better-sqlite3），session 切换时从 DB 重放。这解决了 agentor「只读终端输出」无法回放/检索/评论的问题。
2. **Output / Messages / Changes / Terminal 四 tab 分离**：把「给人看的 transcript」「给机器看的 JSON」「diff」「真终端」显式分开，而不是混在一个终端流里。
3. **Waiting 态 + Continue conversation composer**：明确支持 agent 停下等人追问。
4. **worktree 名字可生成、session 可 archive、可 Open IDE 跳出去**——本机流体验完整。
5. **它的死法也是教训**：Crystal 停更转向 Nimbalyst，说明「纯 worktree 管理器 + 本地 rebase」形态太轻，缺 PR/CI/评审回流/协作，用户最终流向 Conductor 那类重闭环产品。

**技术栈（已证实）：**
- Electron 37 + React + Zustand + Vite（`frontend/`）+ 主进程 TS（`main/src/`）。
- better-sqlite3（本地 DB）、Bull/simpleTaskQueue（任务队列）、`@homebridge/node-pty-prebuilt-multiarch`（PTY 终端）、XTerm.js（终端渲染）、Express（内嵌 API server）、PostHog（埋点）。
- pnpm monorepo（`frontend/` + `main/` + `shared/`），Node ≥22.14，Playwright 测试。
- 打包：electron-builder，mac universal / linux deb+AppImage / win nsis。

---

## 附：截图清单

| 文件 | 内容 |
|---|---|
| `img/crystal-create.png` | 主界面：左 project→session 树，中头部（Running / Rebase / Open IDE）+ Output tab 的 transcript（Assistant/TodoWrite 块）+ Continue composer + ultrathink，右 Prompt History。 |
| `img/crystal-diff.png` | Changes tab：File Changes 统计、Commits 列表、Unified/Side-by-side diff（index.html 全绿）。 |
| `img/crystal-run.png` | Terminal tab：Run 后弹出 Chrome 预览 snake game；session 节点显示 Running + 播放键。 |

---

## 对 agentor 当前模型的检验

agentor 当前四要素：**任务卡列表 / 一次性 prompt（claude -p 非交互）/ 只读终端输出 / diff-评审-合并**。

1. **任务卡列表** — Crystal 用「project → session（=worktree）」树，session 是带 worktree_path / branch / status 的实体。和 agentor 任务卡思路接近，但 Crystal 的 session 有**明确的 Waiting/Completed/Archived 状态机**和 worktree 绑定。
2. **一次性 prompt（claude -p）** — Crystal 虽然最初是「给一个 prompt 跑」，但有 Waiting 态 + Continue conversation composer，**支持中途追问**。它的输出不是 `claude -p` 的一次性 stdout，而是流式 JSON 存库。→ agentor 押 `claude -p` 一次性，连 Crystal 都已经多轮了。
3. **只读终端输出** — 这是和 Crystal 差距最大的地方：Crystal 把输出**解析成 JSON 存 DB，再渲染成分块 transcript（Output view）**，还有 Messages view 看原始 JSON，另有独立 PTY Terminal tab。agentor 的「只读终端输出」= 裸日志，既不结构化、也不能回放、也不能交互。
4. **diff-评审-合并** — Crystal 只有 commit 列表 + side-by-side diff + Rebase 按钮，**没有 inline 评论、没有 PR、没有评审回流**。这是它的短板（也是它被取代的原因）。agentor 如果已有 diff/评审/合并，这一点上 Crystal 反而是反面教材——**光有 diff 不够，得有「评论 → 回流给 agent」的闭环**。

**总判**：Crystal 证明了「stream-json 解析 + 结构化 transcript + worktree」这条路能走通并攒到 3.1k star，但它的死（转向 Nimbalyst）也证明**「轻量 worktree 管理器 + 本地 rebase」留不住用户**。对 agentor 的直接启示：(a) 别用裸终端输出，要把 agent 输出结构化落库再渲染；(b) 一次性 prompt 要升级成可追问的多轮；(c) diff/评审要往「评论回流 + PR/CI」闭环走，别停在本地 rebase。
