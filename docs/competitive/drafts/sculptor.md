# Sculptor（imbue.com/sculptor，Imbue 出品）竞品调研草稿

> 调研日期：2026-10-12。公司：Imbue（CEO Kanjun Qiu）。macOS Apple Silicon + Linux 桌面 app（Intel / Windows 在路上）。
> 状态：**Beta，免费**（需自带 Anthropic access：API key 或 Claude Pro/Max）。2025-04 最初是「抓 agent 代码问题」的 research preview，2025-09 重建成「并行 coding agent 的 UI」。页面最后更新 2026-05-01。
> 主源：https://imbue.com/sculptor/ 、https://imbue.com/blog/containers 、https://www.everydev.ai/developers/imbue 、https://www.augmentcode.com/tools/best-devin-alternatives 、https://www.augmentcode.com/tools/best-ai-coding-agent-desktop-apps

---

## 1. 核心组织单位

**两层：repo（本地主 checkout）→ agent（=1 个并行容器 / 1 条 branch / 1 段保存的 session）。**

- 每个 agent 跑在**自己的 Docker 容器**里：copy-on-write clone 你的 repo + 隔离的依赖环境。「Every agent runs in its own container, so they can all execute code safely in parallel.」(https://imbue.com/sculptor/)
- 不用 git worktree 的理由：「Unlike git worktrees—which share your local environment and require reinstalling dependencies for every agent—Sculptor containers keep your machine safe.」(同上)
- 左侧栏就是 **agent 列表**（截图 `img/sculptor-hero.png`）：顶部「+ New Agent ⌘N」，下面每个 agent 一行：状态点（灰=待/完成，绿=运行）、截断标题、时间戳、branch 名（`sculptor/add-responsive…`）。底部是 repo 选择器 + trash/设置/help。
- **session 持久化**：「Sculptor saves every agent session with its plans, chats, tool calls, and code changes all intact. You can reopen a past session anytime to pick up where you left off.」——历史 session 可重开，不用重新 prompt。(https://imbue.com/sculptor/)
- 没有显式 project/repo 树（不像 Conductor/Crystal 那样分 project），agent 列表就是主组织方式。

## 2. 和 agent 的交互方式

**主交互 = 多轮对话（chat bubble 风，工具调用折叠成块），不是一次性 prompt。没有把 agent TUI 嵌进 PTY。**

- 中心区是聊天 thread（截图 `img/sculptor-hero.png`）：
  - 用户消息是白色圆角 bubble；
  - agent 回复是正文 prose；
  - 工具调用折叠成「**2 Called Tools**」「**Ran command `ls -la sculptor/frontend/`**」块，可展开；
  - 底部 composer「Type a message…」+ model picker（`Sonnet`）+ 发送键；
  - 状态栏显示「100% Context Remaining」和版本号 `v1 — 0.2.4rc1`。
- 这是**解析 agent 输出自绘聊天**的路线（「Called Tools」块就是结构化渲染），不是 PTY 嵌 TUI。
- 右侧有 **Terminal / Logs** tab，但那是容器内日志/终端，不是 agent TUI。
- 多轮：agent 可以追问/停下，用户在 composer 继续发消息。

## 3. 窗口布局与信息架构

三栏（截图 `img/sculptor-hero.png`）：

- **左栏**：`+ New Agent ⌘N` + agent 列表（状态点 + 标题 + 时间 + branch）。
- **中心**：聊天 thread + composer。
- **右侧面板**：tab 切换 **Plan / Changes / Suggestions / Terminal / Logs**。
  - 顶部还有全局按钮：`Merge ▾` 下拉 + 绿色「**Syncing…**」按钮（Pairing Mode 开关/状态）。
  - Changes tab：「Uncommitted Changes 1」+ `+72 -5` + commit message 输入框 + Commit 按钮 + 内联 diff viewer（文件头 `sculptor/frontend/src/component… +72 -5`，逐行红绿）。
- 信息架构：**左=有哪些 agent，中=和这个 agent 聊，右=计划/改动/建议/日志**。和 Conductor 几乎同构，差别在 Sculptor 右栏多了 **Suggestions**（自动抓问题）和 **Plan** tab。

## 4. diff、评审、PR/合并流程

**特色：不靠 GitHub PR，而靠「Pairing Mode 双向同步 + Merge 对话框 Fetch/Push」。**

- **Pairing Mode（一键）**：把 agent 容器里的工作拉进你本地 repo，保持文件和 git 状态同步，你在自己的 IDE 里测、commit；「the sync works both ways, the agent sees your edits and comments in real time」。(https://imbue.com/sculptor/)
- **Merge 对话框**（截图见官网）：`Agent: sculptor/change-app-color-to-green` ↔ `Local: main`，中间 **Fetch / Push** 两个按钮；「Use the buttons to perform git operations between branches of your local repo and the branch inside the Agent's container.」有未提交改动会警告，冲突会标出来。(https://imbue.com/sculptor/)
- 「Keep what you want, drop what you don't, and Sculptor will flag potential merge conflicts automatically. If conflicts do come up, you can hand them back to the agent to resolve.」
- **Suggestions（beta）**：自动指出 agent 代码的问题——缺测试、风格违规、内存泄漏、race condition——并建议修复，让你更有信心合并。未来还要做 instruction audit（「don't use eval」这类规则审查）。(https://imbue.com/sculptor/ 、https://sourceforge.net/software/product/Line0/alternatives)
- **没有看到 GitHub PR / CI / Checks 集成**——它的合并模型是「本地 branch ↔ 容器 branch」手动 Fetch/Push，比 Conductor 轻。

## 5. 运行和预览

- 每个 agent 在独立 Docker 容器里跑代码、装依赖、起服务，**不碰你本机**。(https://imbue.com/blog/containers)
- 启动优化：支持 **dev container**——把依赖装进 Docker image 一次，之后容器秒起；博客标题「How we made sandboxed coding agents 10x faster to start」。(https://imbue.com/blog/containers)
- Pairing Mode 下你在**自己本机的 dev 环境**里跑 dev server、即时看 agent 改动（agent 容器 ↔ 本地 repo 双向同步）。(https://imbue.com/sculptor/)
- 未来：用自己的 Dockerfile，或让 Sculptor 从 repo 自动生成 Dockerfile。
- 依赖：必须装 Docker（这是它比 worktree 方案重的地方）。(https://www.augmentcode.com/tools/best-ai-coding-agent-desktop-apps)

## 6. 支持哪些 agent、怎么接入

- **Claude Code + Codex** 两家。「We support Claude Code and Codex! Ping us on Twitter or join our Discord to request others.」(https://imbue.com/sculptor/)
- Codex 是 2025-12 加上的：「paste in your OpenAI API key and switch your model.」
- 接入方式：在 Sculptor 里登录 Claude（订阅/API key）或粘 OpenAI API key；agent 运行在容器内。
- 其他 agent（OpenCode / Copilot）alpha / 路线图里。
- **Pairing Mode** 让你在本地 dev 环境里随时在 agent 之间跳。

## 7. 值得 agentor 借鉴的差异点 + 技术栈

**值得借鉴：**
1. **隔离粒度的选择**：Sculptor 押「Docker 容器 + copy-on-write + dev container 镜像复用」，而不是 git worktree。好处是依赖/服务/端口完全隔离、不污染本机；代价是重（要 Docker）。这是 agentor 要做的架构抉择：worktree（轻、共享本机环境）vs 容器（重、强隔离）。
2. **Pairing Mode 双向同步**：不是「agent 跑完 → 你看 diff → 你合并」，而是 agent 工作期间你的 IDE 和容器**实时双向同步**，你边写它边看。这比「一次性交付 diff」高一个交互层级。
3. **Suggestions / Plan tab**：把「自动审查 agent 代码问题」做成右栏一等 tab，而不是合并前才看 diff。
4. **Context Remaining 指示**：聊天底部常驻「100% Context Remaining」，让用户感知 agent 上下文还剩多少。
5. **session 全量持久化**（plans + chats + tool calls + diffs）可重开——和 Conductor 一致。

**技术栈（部分证实/推测）：**
- 桌面 app（mac Apple Silicon + Linux），Electron 类壳（推测，未在官网证实）。
- Docker 容器 per agent，copy-on-write 文件系统，dev container 镜像复用。
- 前端聊天 UI + 内联 diff viewer；model picker（Sonnet/Codex）。
- 未来路线：forking agents（从 session 历史分叉）、custom MCP、instruction audit。

---

## 附：截图清单

| 文件 | 内容 |
|---|---|
| `img/sculptor-hero.png` | 主界面三栏：左 New Agent + agent 列表（状态点/时间/branch），中聊天 thread（用户 bubble、agent prose、折叠 Called Tools/Ran command、composer + Sonnet picker、100% Context Remaining），右 Plan/Changes/Suggestions/Terminal/Logs tab + Changes 内联 diff + 右上 Merge ▾ / Syncing…。 |
| `img/sculptor-secondary.png` | 官网第二张配图（1200×675）。 |
| 未下载但已读画面（官网 https://imbue.com/sculptor/ ） | ①并行 agent 列表 + Start Task 弹窗（Create more 开关）；②Pairing Mode：Sculptor Changes 面板 ↔ 本地 VS Code 打开同一文件 diff；③Merge 对话框（Agent branch ↔ Local main，Fetch/Push 按钮）；④session 重开 + Start Task 弹窗。 |

---

## 对 agentor 当前模型的检验

agentor 当前四要素：**任务卡列表 / 一次性 prompt（claude -p 非交互）/ 只读终端输出 / diff-评审-合并**。

1. **任务卡列表** — Sculptor 左栏就是「agent 列表」（带状态点 + branch + 时间），和 agentor 任务卡列表形态最像。但 Sculptor 的列表项是**正在运行/可重开的 session**，不是抽象任务卡。
2. **一次性 prompt（claude -p）** — Sculptor 是**多轮对话**，且 session 持久化可重开。它有「New Agent」快速起一个 agent，但起完就是持续对话。→ 又一家证明主力是对话而非一次性跑。
3. **只读终端输出** — Sculptor 把工具调用折叠成「Called Tools」块、把命令折叠成「Ran command」块，是**结构化聊天**，终端/日志退为右栏 tab。agentor 的只读终端输出在这里是最原始的一档。
4. **diff-评审-合并** — Sculptor 不走 PR，而走 **Pairing Mode 实时双向同步 + Merge 对话框 Fetch/Push + Suggestions 自动抓问题**。它的合并不是「看完 diff 点合并」，而是「开发过程中就双向同步、边测边合」。这和 agentor「diff-评审-合并」的批处理模型差异最大。

**总判**：Sculptor 在交互模型上和 Conductor 同向（多轮对话 + 结构化右栏），但在**隔离模型**上选了另一条路（Docker 容器 vs Conductor 的 worktree/microVM），并把**合并**从「PR 批处理」改成「Pairing Mode 实时同步」。对 agentor 的启示：(a) 交互层——多轮对话 + 结构化工具块是标配；(b) 隔离层——要在 worktree（轻）和容器（强隔离）之间做选择，Sculptor 证明容器路线有 dev container 这种「10x faster start」的工程解法；(c) 合并层——Pairing Mode 提示「边做边同步边测」可能比「做完再 review diff」更符合 flow。
