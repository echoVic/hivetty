# Claude Squad（smtg-ai/claude-squad）

> 调研日期：2026-10-12。证据分级：【已证实】= 来自 README/官方文档一手；【推测】= 二手或推断；【待查】= 没查到。
> 产品定位：Go 写的 TUI 终端应用，用 tmux + git worktree 并行跑多个本地 coding agent。AGPL-3.0。
> 官网/GitHub：https://github.com/smtg-ai/claude-squad ，站点 https://smtg-ai.github.io/claude-squad/

## 状态 / 停更说明
- 【已证实】开源、AGPL-3.0、二进制名 `cs`，Homebrew 安装 `brew install claude-squad`。
- 【待查/第三方说法】第三方对比站 codeagentswarm.com（2026-10-05）称"Last public commit on August 20, 2026"——未直接核验 GitHub 提交时间，标注为第三方说法。
- 【已证实】存在一个 TypeScript/Bun/SolidJS + OpenTUI 的重写分支 `claude-squad-ts`（npm），说明社区在往更现代 TUI 迁移。https://www.npmjs.com/package/claude-squad-ts

## 1. 核心组织单位
【已证实】组织单位是 **session**：一个 session = 一个 tmux 窗口 + 一个独立 git worktree + 一条独立分支。不是 kanban、不是 task 卡，是**平铺的 session 列表**。
> "Each task gets its own isolated git workspace, so no conflicts" / "tmux to create isolated terminal sessions; git worktrees to isolate codebases so each session works on its own branch"。
来源：https://github.com/smtg-ai/claude-squad（README）

## 2. 和 agent 的交互方式（关键）
【已证实】**直接 attach 到真实可交互 PTY（tmux pane），不是把输出渲染成聊天界面。**
- `n` = 新建空 session；`N` = 新建 session 并带一个 prompt（起会话可一次性给 prompt）。
- `↵/o` = **Attach to the selected session to reprompt**——直接钻进 tmux pane，在 agent 里面对面持续对话/追问；`ctrl-q` = Detach。
- `-y / --autoyes` = 实验性"yolo"模式，所有 instance 自动 accept（claude code & aider），让 agent 后台无人值守跑完。
来源：https://github.com/smtg-ai/claude-squad（README Usage/Menu）

## 3. 窗口布局与信息架构
【已证实】单 TUI 窗口：上半部分 session 列表；下半部分在 **preview tab（agent 实时终端输出）** 和 **diff tab** 之间用 `tab` 切换；`shift-↓/↑` 在 diff 视图滚动；底部一行快捷键菜单。
来源：https://github.com/smtg-ai/claude-squad（README Menu / screenshot assets/screenshot.png）

## 4. diff、评审、PR/合并流程
【已证实】
- `c` = **Checkout**：commits changes 并 pause 当前 session（把 agent 暂停，改动落下来审）。
- `s` = **Commit and push branch to github**（依赖 `gh` CLI）。
- `r` = Resume a paused session（审完/改完再让它继续）。
- README 定位句："Review changes before applying them, checkout changes before pushing them"。
- 【已证实】**没有** inline comment → 回灌 agent 的能力（TUI 形态限制）。
来源：https://github.com/smtg-ai/claude-squad

## 5. 运行和预览
【已证实】前置依赖：`tmux`、`gh` CLI（README Prerequisites）。`cs` 直接启动，无 dev server/端口概念（纯本地 TUI）。每个 task 自动建 git worktree。配置存 `~/.claude-squad/config.json`（`cs debug` 查路径）。
来源：https://github.com/smtg-ai/claude-squad

## 6. 支持哪些 agent、怎么接入
【已证实】默认 program 是 `claude`。`-p` 指定新 instance 跑的程序，或在 config 里配 `profiles` 数组（name + program 命令），新建 session 时用 ←/→ 选 profile。实测可接：`codex`（需 `OPENAI_API_KEY`）、`aider ...`、`gemini`。
> 本质：任意能在 tmux 里前台跑的 CLI 都能接（program 就是一条 shell 命令）。
来源：https://github.com/smtg-ai/claude-squad

## 7. 值得 agentor 借鉴的差异点 + 技术栈
【已证实】技术栈：Go + tmux + git worktree + gh CLI；TUI 库 README 未点名【推测为 tview/tcell 一类】。License AGPL-3.0。
可借鉴：
- **attach-to-reprompt 会话模型**：起会话可带 prompt，但核心是"钻进去持续追问"——这是本机 agent 的真实心智。
- **autoyes 后台无人值守**：要并行跑 N 个 agent 时，把确认弹窗自动 accept。
- **preview / diff 双 tab**：一个 tab 看实时输出，一个 tab 看改动，键盘切换。
来源：https://github.com/smtg-ai/claude-squad ；https://www.codeagentswarm.com/en/guides/claude-squad-vs-codeagentswarm

## 对 agentor 当前模型的检验
agentor 当前四要素：任务卡列表 / 一次性 prompt（claude -p 非交互）/ 只读终端输出 / diff-评审-合并。

| agentor 现状 | Claude Squad | 差距判断 |
|---|---|---|
| 任务卡列表（平铺） | session 列表（平铺，无 kanban 列） | 相近：都是平铺列表，无状态列 |
| 一次性 prompt（claude -p 非交互） | 允许起会话带 prompt，但**核心是 attach 进去持续 reprompt** | **反向证据**：本机 TUI 用户要的是可钻进对话，不是 fire-and-forget |
| 只读终端输出 | **可写 PTY**（attach 后能敲键盘追问） | agentor 只读 = 失去了 Claude Squad 最核心的交互 |
| diff-评审-合并 | diff tab + `c` checkout + `s` push，无回灌 | 相近：都没有"评审意见回灌 agent" |

**结论**：Claude Squad 证明「可交互 PTY + 持续对话追问」是本机并行 agent 的主流用法心智。agentor 当前的「一次性 prompt + 只读终端」更接近 Terragon 的云后台任务形态（见 terragon.md），而不是本机 TUI 的用法。即使 agentor 不做 TUI，"能 attach 进 agent 会话持续对话"这件事仍被 Claude Squad 当作第一交互。

## 截图清单
- `img/claude-squad-screenshot.png`（2700×1974，来自 GitHub assets/screenshot.png，已下载）：TUI 全貌——左侧 session 列表、右侧 preview/diff。
- 演示视频：README 内嵌 GitHub user-attachments mp4（https://github.com/user-attachments/assets/aef18253-e58f-4525-9032-f5a3d66c975a），未下载。
