# Canopy（canopy.itsol.tech）—— 补充同类：worktree + session 监控派

> 调研日期：2026-10-12。证据分级：【已证实】= 官网一手。
> 选它的理由：2026 年新出、有实际产品（v0.12.0）、一个 worktree 一个 agent session 的桌面工作台，**强在"session 可观测性"**。由 IT SOL（.NET 咨询公司）自用开发，free / source-available，macOS/Windows/Linux。
> 站点：https://canopy.itsol.tech/

## 1. 核心组织单位
【已证实】**Project → branch/worktree → agent session**。一个 worktree 跑一个 agent session。左栏项目/分支/worktree 同屏。
> "Canopy runs one agent session per git worktree. It shows cost, tokens, and session state across branches from one desktop window."
来源：https://canopy.itsol.tech/

## 2. 和 agent 的交互方式
【已证实】**Terminal per worktree**（tabs/splits/persistent sessions，xterm.js）+ **Inspector 侧栏**（session 状态/cost/context/tool history）。spawn Claude Code 为子进程，prompt 直连 Anthropic API，不拦截/不记录。
来源：https://canopy.itsol.tech/

## 3. 窗口布局与信息架构
【已证实】多项目一窗口，可重开同一布局。**Inspector** 显示：当前动作（"Calling Bash"）、context %（2% of 1M）、model（Opus 4.6 1M context）、cost（$0.13）、duration、lines +/-、tool calls（62）、version、rate limits（5h window 98% / 7d window 59%）、subagents。截图见 `img/canopy-inspector.png`。**macOS 刘海（notch）显示 session 状态**（running/idle/waiting for input）。
来源：https://canopy.itsol.tech/

## 4. diff、评审、PR/合并流程
【已证实】偏弱：提供 active session 的 conventional commit 建议；**task tracker links**（把 worktree 链到 Jira/YouTrack issue）。不主打 inline 评审回灌。
来源：https://canopy.itsol.tech/

## 5. 运行和预览
【已证实】每 worktree 自带 browser tab（保存登录态、收藏、设备 viewport）。Launcher：Claude Code / Codex / Gemini / LazyGit / 自定义工具。
来源：https://canopy.itsol.tech/

## 6. 支持哪些 agent、怎么接入
【已证实】Claude Code、Gemini CLI、Codex。Inspector 的 cost/token/tool-history 解析对 Claude Code 和 Gemini CLI 完整。
来源：https://canopy.itsol.tech/

## 7. 值得 agentor 借鉴的差异点 + 技术栈
【已证实】技术栈：Electron + Svelte + xterm.js + Claude Code + SQLite；local-first，签名/notarized 安装包，最小遥测。
可借鉴（对 agentor 最值钱）：
- **session 可观测性**：cost / context 用量 / tool call 历史 / rate-limit 窗口，一眼看到。
- **wait-for-input 状态提示**："which session is running, idle, or waiting for input"——agent 在等你确认时要明确提醒，别让用户在一堆终端 tab 里找。
来源：https://canopy.itsol.tech/

## 对 agentor 当前模型的检验
| agentor 现状 | Canopy | 判断 |
|---|---|---|
| 任务卡列表 | worktree/session 监控面板 | agentor 任务卡应带 session 状态（running/waiting/finished） |
| 一次性 prompt | 真终端 + Inspector | agentor 只读终端缺状态可观测 |
| 只读终端 | xterm.js 可交互 | 同其他产品 |
| diff-评审-合并 | 弱（侧重监控） | Canopy 的短板恰是 agentor 的现状（diff-评审-合并已有） |

**结论**：Canopy 证明「session 状态可观测性」（running / waiting for input / cost / rate limit）是并行 agent 工作台的刚需。agentor 当前只读终端输出，缺"哪个 agent 在等我确认、花了多少钱、context 还剩多少"这类信号——这是低成本高感知的改进点。

## 截图清单
- `img/canopy-inspector.png`（896×896，官网截图，已下载）：右侧 Claude Inspector——Calling Bash / context 2% / Opus 4.6 / $0.13 / 62 tool calls / rate limits。
