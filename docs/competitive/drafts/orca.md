# Orca（onorca.dev）竞品深度调研

> 目的：为开源项目 **agentor**（Go 写的本机 coding agent 并行编排工作台：headless daemon REST+SSE + MyGo 原生 GUI，当前交互模型 = 任务卡列表 + 一次性 prompt（`claude -p` 非交互）+ 只读终端输出 + diff/评审/合并）提供产品形态决策证据。Orca 是 agentor 的「第一参照」。
>
> 调研时间：2026-10-12。仓库 `stablyai/orca`，MIT，约 90.3k stars，YC 背书，最新版本截至 2026-09 为 v1.4.198。
>
> **域名独立核实（已用 curl 验证）**：
> - `https://www.orcabuild.ai/` → **HTTP 301 → `https://www.onorca.dev/`**（同一响应链）。
> - 两站 `<title>` 均为 **「Orca — The agent development environment」**，页面内 GitHub 链接均为 `github.com/stablyai/orca`。
> - **结论：onorca.dev 与 orcabuild.ai 是同一个产品**，onorca.dev 是当前主域名（旧域名 orcabuild.ai 做跳转）。不存在两个叫 Orca 的竞品。用户说的 Orca = `stablyai/orca` = onorca.dev。
>
> 证据标记：**【已证实】**= 附来源；**【推测】**= 多来源推断但无直接出处；**【查不到】**= 未见可靠来源。

---

## 0. 一句话结论（先给判断）

Orca 的核心交互模型与 agentor 当前模型**根本相反**：
- agentor：**一次性 prompt（`claude -p` 非交互）→ 只读看输出 → diff/评审/合并**，终端是「结果展示区」。
- Orca：**每个任务 = 一个独立 git worktree，worktree 里开一个真实可交互的 PTY，直接跑 Claude Code / Codex 等 agent 的原生 TUI**；用户像平时一样在终端里和 agent 持续对话、随时接管、随时追问。终端是「主操作台」，diff/编辑器/浏览器只是侧边辅助面板。
- 证据见下方 7 个维度，尤其维度 2、3。**用户「当前形态不对、问题可能在根本交互模型」的直觉，被 Orca 强烈支持。**

---

## 1. 核心组织单位：repo / workspace / session / task / kanban card 的层级

**【已证实】层级 = Repo → Worktree（=一个任务/工作区）→ Tab → Pane（PTY 终端）。**

- **Repo（仓库/项目）**：注册表里是 `Repo` 记录（id、path、displayName、badgeColor），可 `git` 或非 git 的 `folder`。UI 里以 Projects/repos 分组（首页 `acme-web4`、`acme-internal4`）。
  - 来源：https://grok-wiki.com/public/docs/stablyai-orca-2036d532bf1c/pages/04-worktrees-and-repos.md ；https://www.onorca.dev/
- **Worktree（工作区/任务卡）= 核心组织单位**：「Every task runs in its own isolated git worktree. No stashing, no branch juggling.」
  - worktree id = `<repoId>::<绝对路径>`，带元数据 `comment`、`workspaceStatus`、`linkedIssue`、`linkedPR`、父/子 lineage。
  - **任务卡 = worktree**：左侧栏叫 **WORKTREES**，每卡显示 worktree 名、分支、关联 PR 号（如 `#328`）、状态圆点。见截图 `orca-og-image.png`。
  - 来源：https://www.onorca.dev/ （"Parallel Worktrees"）；pages/04
- **看板状态（kanban）**：`WorkspaceStatusDefinition` 用户自定义，默认 `todo / in-progress / in-review / completed`（≤12 个）。状态与 git 状态正交，**只用来组织侧栏/看板**（左栏 `All / In Progress / Done` 过滤 tab）。
  - 来源：pages/04「Workspace statuses」；截图 `orca-orca-split-screen.jpg`
- **Session/Tab/Pane**：每个 worktree 内部有 tab、pane，`paneKey = ${tabId}:${leafUuid}`。一个 worktree 可并存多个终端（agent 终端 + dev server shell + 浏览器）。
  - 来源：pages/05
- **Tasks（跨 repo 聚合层）**：侧栏另有 **Tasks**，把 GitHub issues / Linear issues / PRs 跨 repo 聚合，可从任意 task 直接开 worktree。
  - 来源：首页；pages/13（`src/shared/work-items.ts`）

**【推测】**「session」在 Orca 里不是一等实体；心智模型是「worktree + 里面那个 claude 终端」。

---

## 2. 和 agent 的交互方式：一次性 prompt vs 持续对话；真实 PTY vs 聊天渲染

**【已证实】这是 Orca 与 agentor 差别最大的地方。Orca 用真实可交互 PTY 直接跑 agent 原生 TUI，既不是一次性 prompt，也不把输出渲染成聊天界面。**

- **真实 PTY**：主进程用 **`node-pty`** 起伪终端，渲染端用 **xterm**（「Renderer xterm + main/daemon PTY provider」）。「WebGL rendering, infinite splits, scrollback restored on restart」。
  - 来源：pages/01；native deps 含 `node-pty`（pages/02）；首页
- **跑的是 agent 自己的 TUI**：终端里直接是 `claude`/`codex`/`grok` 的原生交互界面。截图 `orca-og-image.png` 中央 tab 标题就是「Claude Code」，内含工具调用、文件读取、助手 prose、底部输入框。用户**可像平时一样打字、追问、随时接管**。某用户评价其为「Native TUI」。
  - 来源：截图；首页 https://www.onorca.dev/
- **持续对话/可追问**：因为是活 PTY，天然多轮。另有实验性 agent 间异步消息（`orca orchestration send/check/reply`、task DAG、decision gate）。
  - 来源：pages/09
- **初始 prompt 怎么塞**：给 agent 终端**预填草稿进交互输入框**，不是 `claude -p` 批处理。机制 `promptInjectionMode`（`argv`/`flag-prompt`/`stdin-after-start`）、`draftPromptFlag`（如 `--prefill`）、bracketed paste，要等 agent 的 `draftPasteReadySignal`。
  - 来源：pages/05（`TUI_AGENT_CONFIG` 字段表）
- **agent 状态不靠「等它跑完」**：每个 PTY 注入 `ORCA_AGENT_HOOK_PORT` 等，agent 通过 hook 主动上报 `working / blocked / waiting / done`；另有 OSC 标题解析（`working / permission / idle`）。
  - 来源：pages/05「Agent status: hooks and title signals」

> **对 agentor 的含义**：agentor 把 agent 当批处理作业；Orca 把 agent 当「可随时插拔、长驻的同事终端」。

---

## 3. 窗口布局与信息架构

**【已证实】经典三栏 IDE 布局，中央被终端/编辑器占据。**

| 区域 | 放什么 |
|---|---|
| **最左窄侧栏** | WORKTREES 任务卡列表。顶部搜索 + 状态过滤（All / In Progress / Done）。每卡 = 一个 worktree：名字、分支、PR 号、状态点。来源：截图 `orca-og-image.png`、`orca-orca-split-screen.jpg` |
| **中间主区（最大）** | Tab 化、可无限 split。默认主 tab = **agent 终端（Claude Code TUI）**；旁边 split 出 dev server shell、浏览器（Design Mode Chromium）。来源：首页 |
| **右侧面板** | **嵌入的 VS Code 编辑器**（打开 `AGENTS.md` 等 + 文件树）+ **AI / git diff 面板**（Unstaged files / Plugins / Committed on branch / PRs）。来源：截图两张 |
| **底部** | tab 栏、面包屑路径、终端状态（行数%、磁盘占用、SSH Connected）。来源：首页截图 |

- **默认打开形态**：装完 → 注册 repo → create worktree → **自动 seed 第一个终端并启动默认/自动探测到的 agent**（桌面路径 `createdWithAgent`）。即**默认画面 = 左侧任务卡 + 中间一个活的 claude 终端**，不是空工作台。
  - 来源：pages/03
- **可任意分屏**：「Split Anything — Arrange agents, terminals, browsers, diffs, and files…」
  - 来源：首页

**【推测】**侧栏默认展开哪个、右侧 diff 是否常驻等逐像素默认值，文档未给；从截图看左栏 WORKTREES 默认展开，右侧编辑器/diff 是按需 tab。

---

## 4. diff、评审、PR / 合并流程

**【已证实】diff/评审是一等公民，但定位是辅助面板，不是主流程终点。**

- **Diff 查看器**：内置 diff，可 `inline` / `side-by-side`（设置 `diffDefaultView`）；CLI `orca file diff <path>` / `open-changed --mode diff`。
  - 来源：pages/17；pages/08
- **diff 行上写批注（Notes）**：任意 diff 行挂 markdown 评论（`DiffComment`，存 `WorktreeMeta.diffComments`），UI 叫 **Notes**；可**批量发回 agent 终端**（`DiffNotesSendMenu` → `formatDiffComments` → 拉起 agent 终端）让其按批注改。
  - 来源：pages/13「Diff annotation (local notes)」；首页「Annotate AI Diffs — Drop markdown comments on any diff line, batch them, ship them back to the agent.」
- **PR/评审/合并 in-app**：原生集成 **GitHub / GitLab / Linear**。应用内看 PR、review、approve、`gh pr create`/`gh pr merge`、解冲突、看/rerun CI checks。
  - 来源：首页「GitHub & Linear, native」「Inspect CI, resolve conflicts, open PRs, all in-app」；pages/13（`gh:mergePR`、`gh:addPRReviewComment`、`gitlab:mergeMR`）
- **PR 描述可让 agent 起草**：`pull-request-context.ts` 收集 diff/log/merge-base（≤10MiB）喂给 agent。
  - 来源：pages/13

> **与 agentor 对照的关键点**：Orca 流程是「agent 一直在 worktree 终端写 → 人随时在右侧 diff 看、行上批 notes → notes 发回活终端继续改 → 人在应用内直接开/merge PR」。评审是**穿插在持续对话里的回路**，不是一次性终点。

---

## 5. 运行和预览：dev server、端口、终端、setup 脚本、worktree 生命周期

**【已证实】**

- **dev server / 预览（Design Mode）**：每个 worktree 配一个**真实 Chromium 窗口**。dev server 起来后，Orca **自动探测 PTY 输出里的 URL（`advertisedUrl`）**，改写成本地转发端口，应用内直接预览；并能**点任意 UI 元素，把其 HTML/CSS + 裁剪截图发给 agent**。
  - 来源：首页「Design Mode」；pages/10（`PortForwardEntry.advertisedUrl`）
- **终端数量**：一个 worktree 内多终端并存（agent 一个、dev server 一个）。截图 `orca-og-image.png` 右栏可见两个 shell pane。
- **setup 脚本（`orca.yaml`）**：仓库根 `orca.yaml` 声明 `scripts.setup`（worktree 创建后跑，如 `pnpm install`）、`scripts.archive`（删除前跑）。有信任弹窗（内容 SHA-256），CLI 需显式 `--run-hooks`。
  - 来源：pages/07
- **worktree 生命周期**：
  - **创建**：`worktree.create` → 解析 base ref → `git worktree add`（或 sparse checkout）→ 写元数据/lineage → **默认自动建第一个终端**。默认根 `~/orca/workspaces`，`nestWorkspaces: true`。
  - **删除**：先 `git status --porcelain` **preflight**（脏的非 force 不让删）→ 杀掉该 worktree 所有 PTY → `git worktree remove` → 清元数据。
  - 来源：pages/04 Create/Remove lifecycle；pages/17
- **headless 运行**：`orca serve` 起无窗口运行时，JSON-RPC over Unix socket / 可选 WebSocket（**默认端口 6768**），供 CLI/手机/web 客户端连。与 agentor 的 headless daemon 思路同源。
  - 来源：pages/06
- **SSH 远程 worktree**：worktree/agent 跑在远程大机器，本地 UI 操作，自动重连、端口转发、passphrase 缓存。
  - 来源：首页「SSH Worktrees」；pages/10

---

## 6. 支持哪些 agent、怎么接入

**【已证实】BYOC（自带 agent 订阅），Orca 不卖模型、不要 Orca 账号。**

- **预置目录（TuiAgent catalog）**：Claude、Codex、Copilot、Grok、OpenCode、Pi、oh-my-pi(OMP)、Gemini、Antigravity、Aider、Cursor、Droid、Hermes 等；官网首页还列了 Cursor、GitHub Copilot、Amp、OpenClaude、Goose、Auggie、Charm、Cline、Codebuff、Continue、Kiro、Mistral Vibe、Qwen Code、Rovo Dev、Kimi… 几十家。
  - 来源：首页「Bring your own agent」；pages/05
- **自动探测**：`detectInstalledAgents()` 对每个 agent 的 `detectCmd` 在 PATH 上 `which`/`where` 并行探测。未设默认时按 `TUI_AGENT_AUTO_PICK_ORDER` 取第一个：**claude > codex > grok > copilot > opencode > pi > omp > gemini > antigravity > …**。
  - 来源：pages/05
- **自定义命令**：`GlobalSettings.agentCmdOverrides` 按 agent id 覆盖启动命令；workspace 可用 `agentId: 'custom'` + 用户命令模板。**任何 PATH 上的 CLI agent 都能用，目录只是探测/信任预设/UI，不是白名单。**
  - 来源：pages/01；pages/05
- **信任预设**：`preflightTrust` 预写信任文件，避免 agent 首次菜单吞掉预填草稿。
- **agent 状态 hook 托管安装**：`orca agent hooks on/off` 帮 claude/codex/gemini/cursor 等装 hook；OpenCode/Pi 用 overlay 配置目录。
  - 来源：pages/05

---

## 7. 值得 agentor 借鉴的差异点 + 技术栈（对照 Go+MyGo）

**【已证实】技术栈：**

| 层 | Orca | agentor 对照 |
|---|---|---|
| 桌面壳 | **Electron**（electron-vite 编译 main/preload/renderer 三 target） | MyGo 原生 |
| UI | **React 19 + Vite**、Zustand、xterm.js、WebGL 分屏 | MyGo GUI |
| 语言 | **TypeScript**（Node 24，pnpm 10） | **Go** |
| PTY | **`node-pty`**（原生模块） | 需 Go pty 库 |
| 终端 | xterm + 自研分屏（leaf uuid pane） | agentor 目前只读渲染 |
| 编辑器 | **VS Code 的编辑器**（Monaco），autosave | 自研 |
| 浏览器 | 每 worktree 一个 **Chromium**（agent-browser bridge / CDP） | 【推测】agentor 暂无 |
| 持久化 | `Store`→`orca-data.json`；编排用 **better-sqlite3**（`orchestration.db`） | Go 侧自选 |
| 运行时/RPC | 长驻 `OrcaRuntimeService`，JSON-RPC over Unix socket/named pipe + WebSocket(6768) | agentor = headless daemon REST+SSE，思路同源 |
| CLI | 打包进 App 的 `orca`（`ELECTRON_RUN_AS_NODE` 跑 JS），覆盖 worktree/terminal/file/orchestration/browser/computer | 对应 agentor 的 REST 面 |
| 移动端 | iOS/Android 伴侣 App，pairing 连桌面 runtime | 【查不到】agentor 是否规划 |

来源：pages/01、pages/02、pages/06、首页。

**值得借鉴的差异点（按重要性）：**

1. **【已证实】把「活 PTY + agent 原生 TUI」做成主操作台，而非只读日志。** 最大认知差。
2. **【已证实】一个任务 = 一个 git worktree，作为侧栏一等实体**（带分支、PR 号、状态点、可点开 diff）。
3. **【已证实】初始 prompt 预填进 agent 交互输入框**，发完任务人还能回来接着聊。
4. **【已证实】diff 行挂 notes → 批量发回 agent 终端改**（评审回路化）。
5. **【已证实】自动探测 dev server URL + 内嵌浏览器 Design Mode**，点 UI 元素把 HTML/截图喂 agent。
6. **【已证实】`orca.yaml` setup/archive hook + 删除前 git status preflight。**
7. **【已证实】agent 状态靠自报 hook（working/blocked/waiting/done）+ OSC 标题**，而非轮询进程是否退出——并行工作台判断「谁卡住了」的关键。
8. **【推测】** Electron 重 vs Go 原生轻是 agentor 潜在卖点（启动快、内存小、无 node 依赖），但要意识到 Orca 用 Electron 换来「直接嵌 VS Code + Chromium」；MyGo 下需自解编辑器与预览浏览器。

---

## 7.5 源码级深挖（直接读 stablyai/orca main 分支源码）

以下结论直接来自仓库源码（非二手文档），用于回答「PTY 怎么实现 / worktree 完整生命周期 / 组织层级 / 默认布局」。

### A. 终端 / PTY 怎么实现
**【已证实】基于 `node-pty@1.1.0`（原生模块，且带自研 patch），并加了一层独立的 daemon 进程托管 PTY。**
- 依赖证据：仓库存在 `config/patches/node-pty@1.1.0.patch`，以及大量 `config/scripts/*node-pty*`、`pty-batch-flush-benchmark.mjs`、`pty-transcript-secret-scan.mjs` 等 native 脚本。
- 抽象：定义了 `IPtyProvider` 契约（`src/main/providers/pty-provider-contract.ts`），有两种实现：
  1. **本地 PTY provider**（主进程内 `node-pty`）；
  2. **Daemon PTY provider**：`DaemonPtyAdapter`（`src/main/daemon/daemon-pty-adapter.ts`）实现同一接口，但 PTY session 由**独立的 daemon 进程/sidecar** 拥有。
- 数据流：daemon 通过事件（`data` / `exit` / `resize`）把终端字节流广播给订阅者（`emitPtyListeners`、`daemon-pty-adapter-subscription-fanout.ts`），渲染端 xterm 负责绘制。存在 `markSessionDirty`、buffer snapshot、batch-flush benchmark——说明对**高吞吐输出的批量 flush 和 scrollback 缓冲**做了专门优化。
- 关键点：**daemon 用稳定 `sessionId` 持有 PTY**，进程/窗口重连后 session 可恢复（`AutomaticWorkResume`、`daemon-pty-daemon-recovery.ts`），即「重启后终端 scrollback 恢复」的实现方式。
- 安全：对 PTY transcript 做 secret 扫描（`pty-transcript-secret-scan`）。
- 对 agentor 的对照：Go 侧等价物是 `crept/pty` 之类 + 一个独立 daemon 进程持有 pty，而不是每次 `exec` 一个进程。Orca 的「PTY 由 daemon 长驻持有、UI 只是订阅者」这一架构，和 agentor「headless daemon + GUI」的分层高度一致，可直接借鉴。
- 来源：https://github.com/stablyai/orca/blob/main/src/main/daemon/daemon-pty-adapter.ts ；`src/main/providers/pty-provider-contract.ts` ；`config/patches/node-pty@1.1.0.patch`

### B. worktree 完整生命周期（源码路径）
**【已证实】`src/main/git/` 下按职责拆成多个文件，`worktree.ts` 只是统一 re-export。**
- 创建：`worktree-add.ts`（`addWorktree`，含 `addSparseWorktree` 走 sparse-checkout cone 模式）、超时常量在 `worktree-operation-options.ts`（`WORKTREE_ADD_TIMEOUT_MS` 等）。
- 删除 preflight：`worktree-removal-preflight.ts` 的 `assertWorktreeCleanForRemoval`——**非 force 时先跑 `git status --porcelain -z --untracked-files=all`**，有未提交/未跟踪改动（除被容忍的 untracked 软链外）直接抛 `"Worktree has uncommitted or untracked changes."`，**此时还没杀任何 PTY**。force 才跳过。
- 删除执行：`worktree-removal.ts`（`removeWorktree`）、删分支走 `worktree-branch-removal.ts`（`forceDeleteLocalBranch`）。
- 列表/扫描缓存：`worktree-scan-cache.ts`（`listWorktrees`/`listWorktreeGraph`，带 generation 缓存，mutation 后 `bumpWorktreeScanGeneration` 使旧扫描失效）。
- 移动：`worktree-move.ts`。
- 来源：https://github.com/stablyai/orca/blob/main/src/main/git/worktree.ts ；`worktree-removal-preflight.ts`

### C. 组织层级确认
**【已证实】层级就是 repo → worktree → tab → pane(PTY)，与本报告第 1 节一致。**
- worktree id = `<repoId>::<绝对路径>`（folder 类型可加 `::workspace:<uuid>` 后缀做多实例）；
- pane key = `${tabId}:${stableLeafUuid}`（`stableLeafId` 是分屏叶子的持久 UUID，不是数字编号）；
- 每个 spawn 的 PTY 注入 `ORCA_WORKTREE_ID` / `ORCA_TAB_ID` / `ORCA_PANE_KEY` 环境变量。
- 证据：pages/04、pages/05；源码 `src/shared/` 类型定义。

### D. 默认打开窗口布局
**【已证实】**
- 首次会话（pages/03）：注册 repo → create worktree → **默认自动建第一个终端并启动默认/自动探测的 agent**（桌面路径 `createdWithAgent`）。所以默认窗口 = **左栏 WORKTREES 任务卡 + 中间一个活的 agent TUI 终端**。
- 实际默认三栏（见两张截图）：最左 WORKTREES 任务卡列表；中间主区 tab（agent 终端为默认 tab，可 split）；右侧按需出现 VS Code 编辑器（Monaco）和/或 AI·git diff 面板。
- 来源：pages/03；截图 `orca-og-image.png`、`orca-orca-split-screen.jpg`

---

## 8. 对 agentor 当前模型的逐条检验

| agentor 当前要素 | Orca 怎么做 | 是否相同 | 差别 |
|---|---|---|---|
| **① 任务卡列表** | 左栏 **WORKTREES** 卡，一卡 = 一个 worktree，带分支/PR 号/状态点，可过滤 | **形似，实体不同** | Orca 的卡背后是**真实 git worktree**（物理隔离 + 独立分支）且直连 PR/issue；agentor 若任务卡只是逻辑任务，缺 worktree 这层 |
| **② 一次性 prompt（`claude -p` 非交互）** | 在活 PTY 里启动 agent TUI，prefill 预填初始 prompt，之后**保持可交互、可多轮、可接管** | **根本不同** | Orca 不做 `claude -p` 批处理；假设 agent 长驻可对话。agentor「发完即走」是 Orca 刻意不采用的模型 |
| **③ 只读终端输出** | 终端是**主操作台**：node-pty 真伪终端 + xterm，用户直接敲键盘和 claude TUI 交互 | **根本相反** | Orca 终端可写、可 split、可 scrollback 搜索、可随时接管；agentor 只读 → 无法中途追问/纠偏 |
| **④ diff-评审-合并** | 右侧 diff 面板（inline/side-by-side）+ diff 行挂 notes **发回活 agent 终端继续改** + in-app 开/approve/merge PR、看 CI | **部分相同、流程不同** | 都有 diff 和 PR；但 Orca 评审是**穿插在持续对话里的回路**，agentor 是「跑完→集中评审→合并」的终点模式 |

**总判断**：agentor 现状恰好在最核心的 ②③ 两点上与 Orca 相反。Orca（90k stars、YC、大公司日常使用）被验证的选择是：**worktree 物理隔离 + 真实可交互 agent TUI 为主 + diff/PR 为辅、评审可回环到 agent**。

---

## 9. 截图清单

本地目录：`/Users/bytedance/DoubaoWork/chats/2026-10-12/new-chat/agentor/docs/competitive/img/`

| 文件 | 来源 URL | 画面描述 |
|---|---|---|
| `orca-og-image.png` | https://www.onorca.dev/og-image.png | 官方社交图「Ship 100x with the agent IDE」，最能说明布局：左栏 WORKTREES 任务卡（带 #PR 号、状态点、All/In Progress/Done 过滤）；中央 tab「Claude Code」真实 TUI 终端（工具调用+助手 prose+底部输入框）；右侧两个 shell pane（dev/build 日志）+ AI/Uncommitted git diff 面板。底部标注 Free / Open source / MIT / macOS·Linux·Windows。 |
| `orca-orca-split-screen.jpg` | https://www.onorca.dev/whats-new/posters/orca-split-screen.jpg | 分屏演示：左栏 WORKTREES 卡（绿点状态 + WIP/in-worktree 标签）；中左「Claude Code」终端 pane（claude logo、大量输出、底部输入框）；中右嵌入的 VS Code 编辑器打开 `AGENTS.md`（渲染 markdown + 右侧文件树 agents/claude/github/linear/repo…）。证明「终端 + 编辑器 + 文件树」同屏。 |
| `orca-orca-cli-demo.jpg` | https://www.onorca.dev/whats-new/posters/orca-cli-demo.jpg | CLI 演示（960x540）：`orca` 命令行驱动 worktree/terminal。 |
| `orca-ssh-demo.jpg` | https://www.onorca.dev/whats-new/posters/ssh-demo.jpg | SSH 远程 worktree 演示（960x540）。 |
| `orca-github-social.png` | https://github.com/stablyai/orca | GitHub 仓库社交预览（1200x600）。 |

> 注：官网首页大幅产品演示是**视频**（webm/mp4），未抓到可下载的静态海报；以上为能抓到的官方静态截图。

---

## 10. 主要来源

- 官网：https://www.onorca.dev/
- GitHub（MIT，开源）：https://github.com/stablyai/orca
- 官方文档镜像（22 页，源码级细节）：https://grok-wiki.com/public/docs/stablyai-orca-2036d532bf1c/llms-full.txt
  - 01 Overview / 三面架构、02 安装与 native deps、03 首次会话默认形态、04 Worktrees/repos 生命周期、05 终端/PTY/agent 探测/hook、06 headless serve 与端口 6768、07 orca.yaml setup/archive、09 agent orchestration、10 SSH 远程端口转发、13 源码控制/diff 批注/PR、17 设置默认值
- 发布：https://github.com/stablyai/orca/releases （截至 2026-09 v1.4.198）

**【查不到 / 未深入】**：定价付费档细节（官网称 free/MIT）、renderer 分屏具体 React 组件命名、右侧 diff 面板是否常驻的逐像素默认值、HN/Reddit 发布帖具体讨论页（本次证据已由官方文档+官网截图充分覆盖）。
