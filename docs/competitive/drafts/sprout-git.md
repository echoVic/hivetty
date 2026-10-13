# SproutGit（sproutgit.dev）—— 补充同类：Git desktop 派的 worktree 工作台

> 调研日期：2026-10-12。证据分级：【已证实】= 官网一手。
> 选它的理由：2026 年新出的、有实际产品与下载（Early Preview v0.2.23）、worktree-first 的桌面工作台，代表"Git GUI 派"路线。MIT 开源，macOS/Linux/Windows。
> 站点：https://sproutgit.dev/

## 1. 核心组织单位
【已证实】**worktree-first 的 Git desktop**。左栏列出所有 worktree（`main` [persistent]、`feature/auth`、`bugfix/nav`、`agent/refactor`），每个带磁盘路径（`~/Projects/worktrees/main`）。
> "every task — yours or an agent's — gets its own isolated checkout. Launch any coding agent, follow every session live, and ship from one place."
来源：https://sproutgit.dev/

## 2. 和 agent 的交互方式
【已证实】**双模式**：在 worktree 里 launch agent，"as a terminal session or an integrated chat"——终端会话或内嵌聊天，用户二选一。"follow every session live"。
来源：https://sproutgit.dev/

## 3. 窗口布局与信息架构
【已证实】左栏 worktree 列表；主区 tabs：**Graph / Changes / Terminal / Files**。顶部面包屑显示当前 repo 与分支。Graph 是 commit graph 视图。截图见 `img/sproutgit-main.png`。
来源：https://sproutgit.dev/

## 4. diff、评审、PR/合并流程
【已证实】Changes tab 看 diff；Git desktop 原生 commit/PR；有 workspace hooks。
来源：https://sproutgit.dev/

## 5. 运行和预览
【已证实】集成终端 per worktree。自定义 commands 可接任意命令；"a roster of ad-hoc ACP agents is on the way"（ACP agent 路线在建）。
来源：https://sproutgit.dev/

## 6. 支持哪些 agent、怎么接入
【已证实】Claude Code、Codex CLI、Gemini CLI、Cursor、Kiro。BYO model：Anthropic / OpenAI / Google / OpenRouter / 任意 OpenAI-compatible endpoint（provider registry 在建）。
来源：https://sproutgit.dev/

## 7. 值得 agentor 借鉴的差异点 + 技术栈
【已证实/推测】技术栈：开源 Git GUI（类 GitKraken/Fork 路线）+ worktree 管理 + 内嵌 agent。MIT。
可借鉴：
- **terminal-session OR integrated-chat 双模式**：让用户选交互形态。
- **worktree 作为左栏一等公民**（每条带路径），agentor 的任务卡应能透出 worktree/分支全貌。
- **commit graph 可视化分支**。

## 对 agentor 当前模型的检验
| agentor 现状 | SproutGit | 判断 |
|---|---|---|
| 任务卡列表 | worktree 列表（平铺，带路径） | agentor 任务卡若不透出 worktree/分支，用户会丢全貌 |
| 一次性 prompt | terminal 或 chat 双模式 | 给用户选择权 |
| 只读终端 | integrated terminal 可交互 | agentor 只读偏保守 |
| diff-评审-合并 | Changes/Graph tab | 基础够用 |

**结论**：SproutGit 代表"Git GUI 派"——把 worktree 当分支管，agent 只是终端里的一个进程。提醒 agentor：纯任务卡容易丢掉 worktree/分支全貌，左栏透出 worktree 路径与状态是刚需。

## 截图清单
- `img/sproutgit-main.png`（880×568，官网截图，已下载）：左栏 worktree 列表 + 主区 Graph/Changes/Terminal/Files tab。
