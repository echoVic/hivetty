# Orca 任务交接（Handoff）与编排（Orchestration）能力深挖

> 目的：为 agentor 的新差异点「在 herdr（tmux for agents）会话托管模型之上，再实现 Orca 的任务交接」提供机制级证据。
> 调研日期：2026-10-13。仓库 `stablyai/orca` main 分支。
> 证据标记：**【已核实】**= 直接读到源码/skill 指南原文；**【推测】**= 多文件交叉推断；**【查不到】**= 未见。
>
> 一手来源（均已读原文）：
> - `skills/orchestration/SKILL.md`、`skills/orca-cli/SKILL.md`（发现桩）
> - `skill-guides/orchestration.md`（202 行主指南）
> - `skill-guides/orchestration/references/messaging-and-gates.md`、`worker-contract.md`、`coordinator-loop.md`
> - `skill-guides/orca-cli.md`（23.6 KB，含 Full Handoffs / Worktree Comments）
> - 实现源码目录 `src/main/runtime/orchestration/**`、`src/main/rpc/methods/orchestration/**`、`src/cli/handlers/orchestration/**`

---

## 0. 最关键的认知：Orca 有两种「交活」，必须分开

**【已核实】** Orca 文档把「交活」明确分成两条互斥的路径，这是理解一切的前提：

| | **Full Handoff（完全交接）** | **Supervised Orchestration（受监管编排）** |
|---|---|---|
| 用户措辞 | "hand off" / "handoff" / "give this to another agent/worktree" | "supervise / monitor / wait for results / coordinate a DAG / decision gate / ask-reply" |
| 用哪套 CLI | `orca-cli` skill | `orchestration` skill（`orca orchestration ...`） |
| 建不建 Run/Task/Dispatch | **不建**（明确禁止 `task-create`/`dispatch --inject`/`check --wait`） | **建**（Run→Task→Dispatch 三层） |
| 原 agent 是否被停止 | **是，交接后原 agent 停下** | 否，worker 由 coordinator 复用/保留/release |
| 发起方等不等结果 | **不等**：「Do not wait for the receiving agent to finish」 | 等：coordinator 循环直到每个 Dispatch settled |
| 交接完成的判据 | 新 worktree id + agent handle 已回报、prompt 已投递（`prompt.outcome` = `journaled`/`handed-to-terminal`，或 send 回执 `accepted: true`） | 每个 worker 发回 `worker_done` 且被 coordinator 验收 |

来源：`skill-guides/orca-cli.md`「## Full Handoffs」；`skill-guides/orchestration.md`「## Classify the role」表（Handoff owner vs Coordinator 两行）。

> **对 agentor 的含义**：用户说的「实现 Orca 的任务交接」，指的是左列的 **Full Handoff**——即「把活连同所有权甩给另一个 agent/worktree，原 agent 就此停手，且不盯结果」。右列的 DAG/ask/coordinator 是另一套更重的受监管机制，可作为二期。

---

## 1. 完全交接（Full Handoff）

**【已核实】命令与语义（来自 `skill-guides/orca-cli.md` L25-65）：**

三种形态，按接收方是否已有 worktree/终端选：

```bash
# (a) 新建 worktree + 新 agent，一次性交接（最常用）
orca worktree create --name <task-name> --no-parent \
     --agent codex --prompt "<task brief>" \
     [--model gpt-6-astra --effort high] --json

# (b) worktree 已存在，在里面拉起新 agent
orca agent launch --agent codex \
     --worktree id:<repoId>::<worktreePath> --prompt "<task brief>" --json

# (c) 接收方 agent 已经在跑，直接把 brief 打进它的终端
orca terminal send --terminal <handle> --text "<task brief>" --enter --json
```

- **把所有权交给谁**：交给「另一个 agent 或另一个 worktree」（原话 "transfers ownership to another agent or worktree"）。常用 `--no-parent` 建一个**独立顶层** worktree（不叠在原分支上）；若用户明确要 stacked/branch-from-current 才用 `--parent-worktree active`。
- **原 agent 怎么被停止**：交接完成（brief 已投递）后**原 agent 停止**。【已核实】停止方式的具体实现（是否发 Ctrl+C、是否关 pane）在 skill 指南里未写明；源码里有 `worker-terminal-release`、`worker-stop`、`worker-abandon`、`worker-terminal-user-takeover.ts` 等模块，但那属于受监管编排路径。**handoff 路径下「原 agent 停手」更像是它自己跑完交接这一轮后 idle/收尾**，而不是被 Orca 强杀——这点【推测】，未在指南中确认强杀语义。
- **交接时传了什么上下文**：**只有一段自由文本 `--prompt` brief**。【已核实】指南明确：「Put any current-branch context in the prompt.」即当前分支/背景/要做什么，全部由发起 agent **自己写进这段文本**。
  - **没有**自动携带 diff、自动生成对话摘要、自动附带文件列表——这些都要发起 agent 自己在 brief 里写清楚。【已核实】命令只有 `--prompt` / `--model` / `--effort`，无 `--diff` / `--summary` / `--files` 参数。
  - 分支上下文也不自动带：`--no-parent` 且不带 `--base-branch`，新建 worktree 从默认 base ref 拉干净分支，原分支的改动**不会自动过去**（除非用户要 stacked）。
- **由谁发起**：**人或 agent 都可以**。【已核实】这是 CLI，agent 在自己的一轮里调用它（当用户对 agent 说「把这个交给另一个 agent」时触发）；人也可以直接敲同样的命令。
- **完成回执**：`result.launch.outcome.kind` = `structured`(chat) / `terminal`，`outcome.handle` = 新 agent handle，`prompt.outcome` 表示 brief 是否送达；旧版 host 用 `result.agentTerminalHandle`。launch 失败可用返回的 `operationId` + `--retry-launch <operationId>` 幂等重放，避免重复起 agent / 重复投 brief。

来源：`skill-guides/orca-cli.md` L25-65；实现入口 `src/cli/handlers/orchestration/worker-launch-handler.ts`、`src/main/rpc/methods/orchestration/worker/worker-worktree-creation.ts`、`worker-start-prompt-budget.ts`。

---

## 2. 编排能力（Supervised Orchestration）逐项

**【已核实】**核心数据模型三层：**Run（持久命名空间 + coordinator 收件箱）→ Task（一件活）→ Dispatch（一次权威的 Task 尝试）**。持久化在 SQLite `orchestration.db`（`src/main/runtime/orchestration/db/`）。

### 2.1 终端之间互发消息
```bash
orca orchestration send --to <handle|dispatch:<id>|@group> \
     [--from <handle>] --subject "..." --body "..." --type <type> --json
orca orchestration check --terminal <handle> [--wait] [--types "worker_done,escalation,question"] [--ack <delivery_id>] [--json]
orca orchestration reply --id <message_id> --body "..." --json
```
- 消息类型 `type`：`status / dispatch / worker_done / merge_ready / escalation / handoff / decision_gate / heartbeat`。
- 地址：点到点 `--to <handle>`；**按尝试精确寻址 `--to dispatch:<dispatch_id>`**（不要用远程 terminal handle）；组播 `@all / @idle / @claude / @codex / @opencode / @gemini / @droid / @grok / @cursor / @worktree:<id>`。除 `@worktree:<id>` 外，组播范围是**当前 Run 内的 live Dispatch**。`worker_done`/heartbeat **永不**发往组。
- 语义：`send` 成功只证明**已持久入队**，唤醒/提示是 best-effort，不证明对方读到。`check` 是唯一消费动作，返回 Run 里最老的 FIFO 一批（≤50 条），**重放同批直到 `--ack`**；`--peek`/`--all` 是只读偷看，不推进收件箱。

来源：`skill-guides/orchestration.md` L120-130；`references/messaging-and-gates.md`；`src/main/runtime/orchestration/db/messages/**`。

### 2.2 拆成带依赖的并行子任务（DAG）
```bash
# 一次调用同时建 Task 和它的尝试（worker-start）
orca orchestration run-create --objective "<objective>" --json
orca orchestration worker-start --spec "<worker A 任务>" --worktree current --agent codex --json
orca orchestration worker-start --spec "<worker B 任务>" --worktree current --agent claude --json

# 或先建带依赖的 Task，再派活
orca orchestration task-create --spec "<text>" [--deps '["task_a","task_b"]'] [--parent <task_id>] --json
orca orchestration worker-start --task <task_id> --agent <x> --json
```
- **数据结构**：`tasks` 表有 JSON `deps` 数组；状态机 `pending → ready → dispatched → completed / failed`（外加被 gate 阻塞的 `blocked`）。
- **前置完成后自动变可执行**：无 deps 的任务直接 `ready`；有 deps 的起手 `pending`，**每个依赖 `completed` 后在 `updateTaskStatus` 里同步提升为 `ready`**（源码 `db/tasks/task-status-transition.ts`）。coordinator 后台循环（默认每 2s poll、默认最多 4 个并发 dispatched）扫描 ready 任务自动 dispatch。
- **Task spec 契约必须自包含**：Target（范围）、Change（要产出什么）、Constraints（不变量/别动边界）、Ownership（能改哪些文件/协调边界）、Observable acceptance（证明完成的测试/输出）。

来源：`skill-guides/orchestration.md` L98-162；`coordinator-loop.md`；`src/main/runtime/orchestration/coordinator.ts`、`coordinator-task-dispatch.ts`、`db/tasks/task-status-transition.ts`。

### 2.3 派活并等待完成信号（完成信号具体是什么）
- 派活：`worker-start`（推荐，组合了 placement + 终端就绪 + prompt 注入 + 受监管资源所有权）；旧的 `dispatch --inject` 只在表达力不够时用。
- **完成信号 = worker 恰好发一次的 `worker_done` 消息**（不是「进程退出」，不是「终端空闲」）：
```bash
orca orchestration send --from <worker_handle> \
     --type worker_done --subject "<短状态>" \
     --body "<三句话：改了什么/发现了什么/还剩什么>" \
     --task-id <task_id> --dispatch-id <dispatch_id> \
     --outcome succeeded   # 或 failed，禁止只在 prose 里藏失败
     [--files-modified <路径>] [--report-path <路径>] --json
```
- **心跳 ≠ 完成**：worker 按 preamble 指定的节奏发 `heartbeat`（`--phase investigating|implementing|reviewing|waiting`），只证明活着。
- coordinator 侧收到 `worker_done` 后要**对照「当前 active Dispatch」逐条验收**，验收通过 Task/Dispatch 自动 settled（**不要再 `task-update --status completed`**）。
- **验收后三选一**：① 复用同一终端立刻派下一个；② `worker-retain` 保留；③ `worker-release` 释放（release 是结算后的清理，不是取消；只有被验收的结算才能 release）。

来源：`references/worker-contract.md`「## Completion」「## Heartbeat」；`skill-guides/orchestration.md` L164-179；`src/main/runtime/orchestration/db/dispatch-context/dispatch-completion.ts`、`worker-report-settlement.ts`。

### 2.4 ask / reply（阻塞式提问）
```bash
# worker 问 coordinator（阻塞，默认等 600000ms）
orca orchestration ask --from <worker_handle> --question "<问题>" \
     --options "choice-a,choice-b" --timeout-ms 600000 --json
# 超时/断线后用原 message id 续问，不重复建问题
orca orchestration ask --from <worker_handle> --resume <message_id> --json
# coordinator 答
orca orchestration reply --id <message_id> --body "<答案>" --json
```
- worker 遇到必须 coordinator 拍板的事才 `ask`；**禁止**开一个 coordinator 答不了的本地提问 TUI。超时会留一个 durable pending question，worker 用 `--resume <id>` 续。

来源：`references/worker-contract.md`「## Ask and resume」；`messaging-and-gates.md`「## Questions and gates」。

### 2.5 worktree 评论（card 上的状态行）
```bash
orca worktree set --worktree active --comment "fix implemented; running integration tests" --json
```
- 这是工作区卡片上的**短状态行**，在关键 checkpoint 更新（复现到了、修完了、验完了、交接了、被卡住了）。失败的 comment 更新不算要上报的错误。

来源：`skill-guides/orca-cli.md`「## Worktree Comments」L161-169。

### 2.6 cardStatus（卡片状态）
```bash
orca worktree set --worktree active --workspace-status in-review --json   # todo|in-progress|in-review|completed
orca worktree set --worktree active --unread --json    # 侧栏亮未读点，叫人来看
orca worktree set --worktree active --read --json      # 清掉未读点
```
- `--workspace-status` 用预设看板状态（最多 12 个，默认 4 个）；`--unread`/`--read` 控制侧栏 attention 红点。

来源：`skill-guides/orca-cli.md` L171；`pages/04` workspaceStatuses。

---

## 3. 防止跨 worktree 过期完成信号干扰无关协调者

**【已核实】这是 Orca 编排设计里着墨最重的安全问题，核心是「权威归属校验」而不是时间戳过期。** 机制如下：

1. **生命周期权威只认 active Dispatch，不认任何表象**。原话：「Lifecycle authority comes from the active Dispatch, not a terminal title, copied ID, old database row, provider transcript, or visible pane.」（`orchestration.md` L53）。worker 必须用 preamble 里给的**精确** executable / handle / Task ID / Dispatch ID，禁止自己重造、翻译、扩大参数。
   - 源码：`src/main/runtime/orchestration/orchestration-caller-identity.ts`、`orchestration-party.ts`、`db/messages/pane-key-match.ts`。
2. **`consumer_fenced`（围栏）= 替换/结算的唯一通知**。worker 若 `check`/`send`/`ask` 返回 `consumer_fenced`，说明「这个进程不再拥有它的 Dispatch——该尝试已被 re-attach 给另一个 worker，或已被结算」。此时 worker 必须**停手、不发 `worker_done`、不重试**。指南强调：「一个空的 check 绝不代表你被替换了；`consumer_fenced` 是你得知被替换的唯一途径。」
   - 源码：`src/main/rpc/methods/orchestration/messaging/lifecycle-caller-fence.ts`、`messaging/dispatch-mailbox-fence.ts`、`db/dispatch-context/dispatch-context-store.ts`。
3. **按 Dispatch 精确寻址 + 投递回执**：消息进 `dispatch:<id>` 邮箱，不是进「某个 worktree 里随便一个终端」。worker 发 `worker_done` 必须带 `--task-id --dispatch-id`，coordinator 验收时**对照当前 active Dispatch**——一个过期/旧 attempt 的 worker_done 因 Dispatch id 对不上而被拒。
4. **断路器（circuit breaker）**：同一 Task 连续 dispatch 失败 3 次，context 变 `circuit_broken`，Task 转 `failed`，不再乱重试。源码 `db/dispatch-context/dispatch-circuit-breaker.ts`。
5. **只认「正面证据」才动手**：停止/放弃/重试/release 都需要正面证据（进程 `exited`、worker 自报退出、或最终那轮没发 worker_done）。「缺席/超时/空等待」一律只是 checkpoint，**不授权任何破坏性动作**。`unverifiable` 当作「不知道」处理。
   - 源码：`db/worker-report-admission`、`worker-report-observation.ts`、`orchestration-fleet-outcome-resolution.ts`。

> **小结**：Orca 不是靠「token/epoch 过期时间」防串，而是靠 **(a) Dispatch id 作为唯一权威地址 + (b) 邮箱围栏 consumer_fenced + (c) 验收时对照 active Dispatch + (d) 断路器 + (e) 缺席不动作原则**。对 agentor 最可借鉴的是 `consumer_fenced` 这个语义：让「旧 worker 发现自己不再拥有任务」有一个明确的、唯一的通知通道，而不是靠猜。

---

## 4. 结果怎么回流给发起方

**【已核实】分两种路径：**

- **Full Handoff 路径**：**不回流**。发起 agent 交完 brief、确认投递（`prompt.outcome`/`accepted`）即结束，不等接收方干完。发起方（人或 agent）要看结果，得自己去看那个新 worktree 的终端/卡片，或靠卡片状态行、未读红点被动获知。
- **Supervised 路径**：结果通过 `worker_done`（带三句 executive summary + `--outcome` + `--files-modified` + `--report-path`）回流到 **Run 的 coordinator 收件箱**；coordinator 用 `check --wait` 收到、验收，最后**向发起 supervision 的用户汇报**——每个 Task 的 outcome、背后证据、未解决 blocker（`## Outcome` 段要求）。worker 中途的 blocker 用 `escalation` 消息回流，需要人/coordinator 拍板的用 `ask`。

来源：`skill-guides/orca-cli.md` L29（不等结果）；`orchestration.md` L18-27、L164-179。

---

## 5. 在 Orca GUI 里怎么呈现

**【部分已核实 / 部分查不到】**

- **存在 GUI 编排面**（源码证实有对应组件）：
  - `src/renderer/src/components/settings/OrchestrationPane.tsx`、`OrchestrationSetupCard.tsx`（设置里的编排开关 + skill 覆盖）
  - `src/renderer/src/components/feature-wall/agents-orchestration/OrchestrationPage.tsx`、`StatusesPage.tsx`、`orchestration-cards.tsx`
  - `src/renderer/src/components/floating-terminal/FloatingTerminalOrchestrationCard.tsx` / `Dialog.tsx`
  - 侧栏 worktree 行有编排状态：`src/renderer/src/components/sidebar/worktree-agent-orchestration-*.ts`
- **卡片状态、通知、未读点**：`--workspace-status`（todo/in-progress/in-review/completed）画在 WORKTREES 卡上；`--unread` 亮侧栏红点；agent hook 上报的 working/blocked/waiting/done 画成卡上状态点。【已核实】
- **任务图（DAG）有没有可视化**：**【查不到】**源码里有 `orchestration-cards.tsx`、`OrchestrationPage.tsx`，但本次未读 JSX 实现，无法确认是否有图形化 DAG/任务图视图，还是只是卡片列表。从文件命名看更像「卡片+状态页」而非图形 DAG 画布。
- **人在哪里做裁判**：decision gate（`gate-create --question --options`）是「coordinator-owned 的 DAG 决策点」，人（或 coordinator agent）通过 `gate-resolve --resolution` 拍板；GUI 侧有通知/未读点把人拉来。但**人具体在哪个弹窗/卡片里点选项，本次【查不到】**。

---

## 6. 这套能力是给 agent 用的，还是也给人用？

**【已核实】两者都有，但重心明显偏 agent：**

- **给 agent 用的（主）**：整套 `orca orchestration ...` + skill 是**喂给 agent 的 CLI 契约**。`skills/orchestration/SKILL.md` 和 `skills/orca-cli/SKILL.md` 是挂给 agent 的能力卡（SKILL.md 形式），agent 在自己的终端里调 `orca` 命令完成发消息/ask/派活/汇报。worker 的 preamble、heartbeat、worker_done 全是 agent 间的协议。
- **给人用的（辅）**：
  - 人可以直接敲同样的 CLI；
  - GUI 有设置开关（`OrchestrationPane`，需在 Settings 里开启实验性 Orchestration）、编排卡片页、未读红点通知；
  - 人通过 **decision gate** 做裁判（`gate-resolve`），或直接看/接管任意活终端（Orca 终端本来就是可交互的，人随时能钻进去）。
- **裁判角色**：【已核实】gate 是「coordinator-owned」——既可以是 coordinator agent 自动 resolve，也可以拉人来 resolve。文档没有强制「裁判必须是人」。

来源：两个 SKILL.md 的 frontmatter（面向 agent 的 description）；`messaging-and-gates.md`「Use a gate only for a coordinator-owned Task-DAG decision」。

---

## 7. 对 agentor 的启示

**值得直接借鉴：**

1. **【高价值】把「handoff」和「supervised orchestration」明确拆成两个产品动作**。agentor 的「任务交接」应该先做轻量版：`worktree create --agent --prompt <brief>` + 原 agent 停手、**不等结果**。这比 herdr 多的就是「所有权转移 + 新 worktree + brief 投递回执」三件事。
2. **【高价值】交接上下文就是一段结构化 brief**：Orca 证明了**不必**自动搬 diff/对话摘要——让发起 agent 自己按 Target/Change/Constraints/Acceptance 把 brief 写清楚即可。agentor 可约定一个 handoff 模板（甚至强制字段），降低工程复杂度。
3. **【高价值】`consumer_fenced` 语义**：当一个旧 worker/旧终端不再拥有任务时，给它一个**唯一、显式**的「你被替换/已结算」信号，让它干净停手，而不是靠它猜。这是防「过期完成信号乱投」最实用的一招。
4. **【中价值】完成信号 = 结构化 `worker_done`（outcome + 三句摘要 + 文件清单 + 报告路径），而不是「进程退出/终端空闲」**。心跳只证活、不证完。agentor 若做受监管编排，必须用这个语义，不能靠 PTY 退出事件当完成。
5. **【中价值】卡片状态机（todo/in-progress/in-review/completed）+ 未读红点**：便宜但有效，把「什么时候该叫人来看」产品化。

**对人不可见 / 有局限（要注意）：**

- Full handoff **不等结果、不回流**——交接后人/原 agent 若不主动看，接收方干得怎么样是黑盒。这对「甩手掌柜」是优点，对「想闭环验收」是缺点；agentor 可在 handoff 之上加一个可选的「完成后通知发起方/写卡片状态」钩子。
- 整套 orchestration 是**实验性、需手动开启**（Settings 里开 Orchestration），且**面向 agent 的 CLI 契约很重**（Run/Task/Dispatch 三层、preamble、fence、断路器、心跳）。agentor 若起步就上这套会过重，建议先只做 handoff + 卡片状态，DAG/coordinator 二期再说。
- 自动搬 diff/文件/分支上下文**没有**（新建 worktree 从干净 base ref 拉，原分支改动不自动跟过去）——多步衔接、跨 worktree 接力时，发起 agent 必须在 brief 里讲清分支/文件位置，否则接手方不知道从哪找。这是 Orca 的一个真实摩擦点。
- 人在 GUI 里怎么做 DAG 裁判、有没有任务图可视化，Orca 现状【查不到/很弱】——这块反而是 agentor 可以做出差异的地方（给人一个能看懂的任务图 + 卡点）。

---

## 8. 主要来源链接

- 发现桩：https://github.com/stablyai/orca/blob/main/skills/orchestration/SKILL.md 、https://github.com/stablyai/orca/blob/main/skills/orca-cli/SKILL.md
- 编排主指南：https://github.com/stablyai/orca/blob/main/skill-guides/orchestration.md
- 消息与 gate：https://github.com/stablyai/orca/blob/main/skill-guides/orchestration/references/messaging-and-gates.md
- worker 契约：https://github.com/stablyai/orca/blob/main/skill-guides/orchestration/references/worker-contract.md
- orca-cli（含 Full Handoffs / Worktree Comments）：https://github.com/stablyai/orca/blob/main/skill-guides/orca-cli.md
- 实现：https://github.com/stablyai/orca/tree/main/src/main/runtime/orchestration （db/、coordinator.ts、worker-report-*）、https://github.com/stablyai/orca/tree/main/src/main/rpc/methods/orchestration （messaging/lifecycle-caller-fence.ts）
- 早期文档镜像（背景）：https://grok-wiki.com/public/docs/stablyai-orca-2036d532bf1c/llms-full.txt （pages/09 Agent orchestration）
