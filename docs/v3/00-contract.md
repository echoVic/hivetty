# agentor v3 规格 · 共享约定（Contract）

> 状态：定稿，作为 v3 产品规格（`01-product.md`）与引擎规格（`02-engine-api.md`）的共同基础。两份子规格**必须**沿用本文的术语、实体、状态机、字段名、API 路径；如需偏离，在子规格里显式标注「偏离 contract：原因」，并在总规格里裁决。
> 日期：2026-10-13。依据：`docs/competitive-analysis.md`（§7–§9）、`docs/competitive/drafts/*.md`、现有 engine/daemon 源码。

## 0. 已拍板的决策（不可再议）

| 编号 | 决策 |
|---|---|
| D1 | 主交互：daemon 托管 PTY，agent 原生 TUI 嵌入 GUI 可交互终端。**不做**结构化聊天 / 自绘 transcript。 |
| D2 | MVP 一个 daemon 管一个 repo。 |
| D3 | 状态检测：终端输出启发式打底，hook 上报增强；判定依据可解释。herdr 只作**可选**状态检测适配器，终端托管自己做。 |
| D4 | 合并：本地合并回 main 为主（保留冲突自动回滚）；检测到 `gh` 时额外提供「开 PR」。 |
| D5 | 交接 MVP：**人发起的完全交接（full handoff）+ 评审回流**；结构化上下文包、自动附 diff、派活编号防过期。 |
| D6 | **发起权永远在人。** agent 不能自主决定交接；上一版「agent 发起、人确认」路线**作废**。没有给 agent 调用的交接入口（hook 也不能触发交接）。给**人**在终端里用的 `agentorctl handoff` 不在此限，它与 GUI 交接面板等价，进入 MVP（M4）：参数与交接面板一一对应（目标 agent、接手方式、上下文包可从文件读取或打开 `$EDITOR` 编辑），且只能在交互式终端（TTY）里由人执行。 |
| D6a | 唯一的自动交接 = **人事先定义的 workflow** 按边执行。自动的是执行，决策在人写下的 workflow 里。 |
| D6b | 交回的结果**一律**走 diff 评审，人批准才合并；workflow 可配置哪些节点必须人工评审才放行下游。 |
| D7 | 运行时：自研 PTY 托管（`creack/pty` + WebSocket）为主；herdr 仅为可选状态适配器。 |

硬约束：只编排本机真实 agent CLI，不做自研 agent 循环；MyGo 原生 GUI，不做 TUI；开源（MIT）；中文为主。

## 1. 术语表（UI 文案与代码命名一一对应）

| 中文（UI） | 英文（代码/API） | 定义 |
|---|---|---|
| 仓库 | `repo` | daemon 管理的单个 git 仓库（MVP 一个 daemon 一个）。 |
| 会话 | `session` | **核心实体**。一个 git worktree + 分支 + 一个 agent + 若干终端 + 评审状态。替代旧的 task。 |
| 终端 | `terminal` | 会话内由 daemon 持有的一个 PTY。每个会话有且只有一个 `role=agent` 的终端，可另开若干 `role=shell` 终端。 |
| 派活 | `dispatch` | 会话里 agent 的**一次运行尝试**，有递增编号 `epoch`。重跑、交接、workflow 重试都会产生新派活。 |
| 派活编号 | `epoch` | 会话内单调递增整数，从 1 开始。用于防过期（§5）。 |
| 交接 | `handoff` | 把一项工作从源会话交给一个**新建**会话（目标 agent），附上下文包。 |
| 上下文包 | `context pack` | 交接时传递给目标 agent 的结构化内容（§4），可编辑，落盘可审计。 |
| 结果 / 封存报告 | `result` | 一次派活结束时 daemon 封存的快照：摘要 + diff 快照 + 文件清单 + base/head commit + 内容哈希。 |
| 评审 | `review` | 人对一份结果的裁决：通过 / 打回。 |
| 批注 | `comment` | 人在 diff 某行上的评论，可批量回传给 agent。 |
| 回传 | `send back` | 把批注 / 打回理由格式化后粘贴进会话 agent 终端（bracketed paste）。 |
| 合并 | `merge` | 把会话分支合并回 main（或开 PR）。 |
| 归档 | `archive` | 结束会话：关终端、删除 worktree（删除前检查未提交改动），保留记录。 |
| 运行状态 | `agent_state` | agent 当前在干什么：working / idle / blocked / exited / unknown（§3.2）。 |
| 工作流 | `workflow` | 人定义的图：节点 = 要开的会话（agent + 内联上下文包模板），边 = 交接，带触发条件。一个 workflow 是一个 YAML 文件（§10）。后续阶段。 |
| 工作流运行 | `run` | 一个 workflow 的一次执行实例。 |
| 评审闸 | `gate` | workflow 节点上的设置：该节点结果必须人工评审通过才放行下游。 |

**禁用词**：UI 和文档里不再出现「任务卡」「task」作为主实体（仅在兼容 API 中保留）；不出现「agent 发起交接」。

## 2. 实体与关系

```
Repo 1 ── * Session ── * Terminal          (role: agent ×1, shell ×N)
               │
               ├── * Dispatch (epoch 1,2,3…) ── 0..1 Result ── 0..1 Review
               │                                     └── * Comment
               ├── 0..1 parent_handoff  ← 本会话由哪次交接创建
               └── * Handoff (作为源)    → 目标会话
Workflow 1 ── * Node ── * Edge ;  Workflow 1 ── * Run ── * NodeRun → Session
```

- 会话之间的交接关系是**树**（一个会话最多由一次交接创建；一个会话可交接出多个）。workflow 运行里是 **DAG**。
- 会话 ID 形如 `s-<短 hash>`；交接 `h-<…>`；结果 `r-<…>`；workflow `wf-<…>`，运行 `run-<…>`。

## 3. 状态机

会话有**三个正交维度**，UI 上每个维度只在一个位置表达（见产品规格的「信息只出现一次」表）。

### 3.1 生命周期 `lifecycle`

```
creating → setting_up → active → archived
                │            ↑ (重跑/打回回到 active，产生新 epoch)
                │            └→ handed_off (原地交接后只读) → archived
                └→ setup_failed → (重试 setup | 归档)
```
- `handed_off`：原地接手（§6a.3）后源会话进入只读：终端只读回放，不能再启动 agent，worktree 所有权、评审与合并转给目标会话。（采纳自引擎规格的偏离建议。）
- `creating`：建 worktree + 分支。
- `setting_up`：执行 `agentor.yaml` 的 setup 脚本（可选）。
- `active`：agent 终端已启动（无论 agent 当前在干活还是退出）。
- `archived`：终端已关，worktree 已删（或因有未提交改动被拒绝删除，保持 active 并提示）。`handed_off` 的源会话归档时只关闭只读回放，**不删 worktree**（worktree 已归目标会话所有）。

### 3.2 运行状态 `agent_state`（仅 `active` 时有意义）

| 值 | 含义 | 来源（优先级从高到低） |
|---|---|---|
| `working` | agent 在输出/执行 | hook 上报 > 输出活跃度（最近 N 秒有输出） |
| `blocked` | agent 在等人（权限确认、提问） | hook 上报 > 屏幕规则匹配（从严） |
| `idle` | agent 停在输入框，无输出 | hook 上报 > 无输出超时 + 屏幕规则 |
| `exited` | agent 进程已退出（带 exit code） | PTY 进程状态（权威） |
| `unknown` | 无法判断 | 兜底 |

每次判定附 `state_reason`：`{source: "hook"|"heuristic"|"process", rule?: string, detail: string, at}`，供 GUI 悬停解释（对标 herdr `agent explain`）。

### 3.3 评审状态 `review_state`

```
none → pending_review → approved → merged
            │      ↑
            └→ rejected ──(回传后 agent 继续改，新 epoch 产生新结果)──┘
```
- 进入 `pending_review` 的条件：**人点「提交评审」**（封存当前 diff 为结果），或 agent `exited`(0) / hook 上报 `done` 时 daemon **自动封存**。两者都生成一份 Result。结果摘要的来源见 §11。
- 只有 `approved` 才能 `merged`；`merged` 后会话可归档。
- **`approved` 和 `merged` 都不是终态**：在这两个状态下重跑（或任何使 epoch +1 的动作），review_state 回到 `none`，旧结果置 `superseded`；分支到归档时才删除。合并后重跑，新 diff 照常相对 main 计算，只含新改动。
- 已开 PR（结果带 `pr_url`）时 review_state 保持 `approved`；daemon 检测到远端 PR 已被合并后置为 `merged`。在已开 PR 时重跑需内联确认，`pr_url` 保留在会话上继续跟踪。
- 新 epoch 产生的新结果会使旧结果失效（§5）。

## 4. 上下文包（context pack）格式

> 正文分段已被 §6a.4 更新为「目标 / 已完成 / 剩余 / 注意事项 / 对话摘要（可选）」，front matter 增加 `mode`、`source_agent`、`native_resume`；交付方式见 §6a.2。下方示例保留结构参考。

落盘：`<repo>/.agentor/handoffs/<handoff_id>.md`（YAML front matter + Markdown 正文）。GUI 编辑的就是这份内容；workflow 节点的模板正文内联在 workflow YAML 的 `pack` 字段里（§10），可含变量。

```markdown
---
schema: agentor.context/v1
handoff_id: h-7f3a
source_session: s-91c2        # 人工交接时为源会话；workflow 运行时为上游节点会话
source_branch: feat/login
source_head: 3e1b9c0          # 交接时源分支 HEAD
target_agent: codex
base: main                    # 目标会话从哪个 ref 拉分支：main | source（叠在源分支上）
attachments:                  # daemon 自动生成，只读，人可勾选是否包含
  diff_stat: true             # 源会话三源 diff 统计
  files: [auth/login.go, auth/session.go]
  diff_patch: false           # 完整 patch 默认不附（太长），可勾选
  result_summary: r-22d0      # 若源会话有封存结果，附其摘要
---
## 目标（Target）
……人填写：范围
## 产出（Change）
……人填写：要交付什么
## 约束（Constraints）
……人填写：不许动什么
## 验收（Acceptance）
……人填写：怎么证明完成（测试命令/预期输出）
## 背景（可选）
……自由文本
```

注入方式：daemon 把正文 + 已勾选附件渲染成一段纯文本，在目标 agent 终端就绪后用 **bracketed paste 预填进输入框**，**默认不自动回车**（人看一眼再发；workflow 自动执行时自动回车）。agent 配置可声明更好的注入方式（如支持 `--prompt-file` 的 CLI）。

## 5. 派活编号（epoch）防过期

- 每个会话维护 `epoch`。以下动作使 `epoch += 1` 并开启新派活：启动 agent、重跑、打回后继续（回传批注时）、workflow 重试。
- Result、Review、Merge、workflow 完成信号都**携带 epoch**。服务端校验：请求的 epoch ≠ 会话当前 epoch → `409 {"error":"stale_epoch","current":N}`。
- 新结果封存时，同会话旧的 `pending_review` 结果自动标记 `superseded`。
- GUI 收到 `stale_epoch`：提示「该结果已过期（已重新派活），请查看最新结果」，并刷新。
- 对标 Orca 的「只认当前有效 dispatch id + consumer_fenced」：agentor 不需要通知旧 worker（同会话同终端），只需拒绝过期写入。

## 6. 交接协议（人工交接与 workflow 共用）

一次交接 = **一个事务**，人工和 workflow 走同一个引擎函数，差别只在 `initiator`：

```
Handoff {
  id, initiator: {kind: "human"} | {kind: "workflow", run_id, edge_id},
  source_session_id?, source_epoch?, source_result_id?,
  target_agent, base, context_pack_path,
  target_session_id,             // 事务内创建
  source_action: "keep" | "stop", // 人工交接时人选；默认 stop（完全交接）
  status: draft → committed → delivered | failed,
  created_at, committed_at, delivered_at
}
```
步骤：`draft`（生成上下文包草稿，自动填附件）→ 人编辑 → `commit`（校验 source_epoch 未过期 → 建目标会话 → setup → 启动 agent 终端 → 等终端就绪 → 注入上下文包）→ `delivered`。`source_action=stop` 时向源 agent 终端发送中断（Ctrl-C ×2 → SIGTERM），源会话保留，评审状态不变。

结果回流：目标会话产生结果 → 走正常评审（§3.3）→ 通过/合并后，若源会话仍 active，向源会话**写一条通知**（GUI 卡片状态行 + 可选向源终端注入一行说明，默认关）。**不**自动把结果灌回源 agent。

## 6a. 跨 agent 交接（用户确认的硬要求）

交接必须支持任意两个已注册 agent 之间互相交接：Claude Code ⇄ Codex、OpenCode ⇄ 任意，以及同种 agent 之间。

### 6a.1 交接传递的是什么

不同 agent 的原生会话格式互不兼容（Codex 无法接上 Claude 的对话历史），因此**跨 agent 交接只靠两样东西**：

| 载体 | 内容 | 是否必需 |
|---|---|---|
| **代码状态** | worktree 里的提交 + 未提交改动（工作区、暂存区、未跟踪文件） | 必需 |
| **上下文包** | 目标 / 已完成 / 剩余 / 注意事项（§6a.4 新字段）+ 自动附 diff stat 与文件清单；可选附**人确认过的对话摘要** | 必需 |
| 原生对话续接 | 用 agent 自带续接命令接上原对话（如 `claude --resume <session-id>`） | **仅同种 agent，可选增强** |

- 对话摘要：只能由人提供或确认。agentor 不自研摘要模型；可以提供「从源终端最近输出中选取片段」的辅助（纯文本截取），最终内容由人编辑确认后才进入上下文包。
- 原生续接需要知道源 agent 的会话 id：来源依次为 hook 上报、agent 配置里声明的探测方式（如读取该 agent 的本地会话目录），都拿不到时该选项置灰。

### 6a.2 上下文包怎么交给目标 agent

**推荐：两者都做。** 先把完整上下文包写成 worktree 里的文件 `.agentor/handoff.md`（同时保留 `.agentor/handoffs/<id>.md` 审计副本），再向目标 agent 终端注入一段**简短**的初始 prompt：说明这是交接、核心目标一两句，并要求先阅读 `.agentor/handoff.md`。

| 方式 | 优点 | 缺点 |
|---|---|---|
| 仅注入 prompt | 所有 agent 都支持；立即生效 | 长文本粘贴进 TUI 输入框可能被截断或误触发；不留在工作区，agent 后续回看不便 |
| 仅写文件 | 不受输入框长度限制；agent 可反复查阅；可提交到分支便于审计 | agent 不会自动去读，必须有人或 prompt 提示 |
| **两者都做（推荐）** | 短 prompt 保证启动，文件承载完整内容 | 多一个文件；需确保 `.agentor/` 不被误合并（默认加入 `.git/info/exclude`） |

### 6a.3 两种接手方式

| 方式 | 适用场景 | 原会话处理 |
|---|---|---|
| **原地接手（in-place）** | 「换个 agent 接着做同一件事」：改动还没提交、不想拆分支；Claude 卡住换 Codex 试试 | 源 agent 必须先停止（同一 worktree 不允许两个 agent 同时写）；源会话转为**只读**（终端只读回放，不能再启动 agent），评审与合并职责转移给新会话；工作区原样保留 |
| **分支接手（branch）** | 「在已有成果上开一条新支线」：源会话还要继续，或想并行比较两个 agent | 从源分支（含未提交改动先由 daemon 做一个 WIP 提交到交接快照分支）开新 worktree；源会话可选择继续运行或停止 |

- **默认：原地接手**——它最贴合「做到一半交给另一个 agent」的心智，且不需要处理未提交改动。分支接手作为面板里的第二选项。
- 原地接手的实现：同一个 worktree、同一个分支，换 agent 终端，会话 epoch +1；从数据模型上看是**同一个会话**内的 agent 更换（session 记录 agent 变更历史），还是**新建会话复用 worktree**，由引擎规格裁决并说明（推荐后者以保持「交接 = 源会话 → 目标会话」的统一模型，源会话标记 `handed_off` 只读）。
- 「交接的源头」与 §6 一致：交接树里仍然是两个会话节点。

### 6a.4 上下文包字段更新（替代 §4 正文的四段）

```
## 目标        —— 这件事最终要达成什么
## 已完成      —— 源 agent 做到了哪一步（人可参考自动附的 diff 填写）
## 剩余        —— 还要做什么
## 注意事项    —— 约束、不许动的地方、已知坑、验收方式
## 对话摘要（可选，需人确认）
```
front matter 增加：`mode: in_place | branch`、`source_agent`、`target_agent`、`native_resume: false | {agent, session_id}`。

### 6a.5 目标 agent 的选择

交接面板列出所有已注册 agent，每项显示可用性：

| 状态 | 判定 | 显示 |
|---|---|---|
| 可用 | 可执行文件在 PATH 且版本探测成功 | 正常可选 |
| 未安装 | PATH 找不到 | 置灰，原因「未安装」，附安装提示链接 |
| 未登录 / 未配置 | agent 配置声明的登录探测失败（例如约定的认证文件不存在、或配置了 `-agentenv` 以外无凭据） | 置灰，原因「未登录」，可点「仍然尝试」 |
| 不支持原生续接 | 同种 agent 但无会话 id | 可选，但「原生续接」开关置灰 |

### 6a.6 验证方案

本机实测：`claude` 2.1.296 已安装（支持 `--resume <session-id>`、`--continue`），`codex`、`opencode` **未安装**。因此：
1. **协议验证（不依赖第二个真实 agent）**：使用一个**假 agent**（demo-agent 的 PTY 版，可配置成「agent A」「agent B」两种身份、可模拟 working/idle/blocked、能读取 `.agentor/handoff.md` 并回显），验证跨 agent 交接的全部协议：两种接手方式、上下文包写文件 + 注入、源会话停止与只读、epoch、结果封存与评审。可进 CI。
2. **真实单 agent 验证**：claude → claude，验证原生续接增强项（`--resume`）与真实 TUI 注入。
3. **真实跨 agent 验证**：需要安装 codex（`npm i -g @openai/codex` 或官方方式）并登录后执行 claude → codex、codex → claude；安装与登录由用户完成，规格只列验证步骤与验收标准。opencode 同理，作为可选。

## 7. API 命名约定

- 基础路径 `/api/v1`。资源：`/sessions`、`/sessions/{id}/terminals`、`/sessions/{id}/results`、`/handoffs`、`/workflows`、`/runs`。
- 终端双向流：`GET /api/v1/sessions/{id}/terminals/{tid}/ws`（WebSocket，二进制帧 = PTY 字节；文本帧 = JSON 控制消息，如 `{"type":"resize","cols":120,"rows":40}`）。
- 事件流：`GET /api/v1/events`（SSE），事件名用 `session.updated`、`session.agent_state`、`result.sealed`、`result.updated`（结果被置为 superseded / approved / merged，`pr_url` 变化，或 `summary_status` 变化）、`review.updated`、`handoff.updated`、`run.updated`。
- 兼容期：旧 `/api/tasks*` 保留，内部映射到 sessions（task id = session id），响应字段保持旧形状，标记 `Deprecation` 头；在一个明确的版本后移除。
- 错误体统一：`{"error": "<code>", "message": "...", ...extra}`。

## 8. 仓库配置 `agentor.yaml`

> 2026-10-13 修订（用户拍板）：配置格式全部统一为 YAML，替代此前的 `agentor.toml`。严格解析规则与 workflow 相同（§10.4）。

位置：`<repo>/agentor.yaml`（也接受 `agentor.yml`，两者同时存在报 `duplicate_config`）。顶层必填 `schema: agentor.config/v1`。

```yaml
schema: agentor.config/v1
setup:                     # 新会话 worktree 创建后执行（可选）
  script: npm ci
run:                       # 「运行」预设：名称 → 命令，在会话里开 shell 终端执行
  dev: npm run dev
  test: npm test
archive:                   # 归档前执行（可选）
  script: ""
agents:                    # 覆盖或补充 agent 配置
  claude:
    args: [--permission-mode, acceptEdits]
    inject: paste          # paste | prompt-file
    resume: claude --resume {{.SessionRef}}
notify:
  blocked_cooldown: 30s    # blocked 通知限频，见 §12
summary:
  timeout: 90s             # 等待 agent 写结果摘要的上限，见 §11
```

首次执行仓库内脚本前，要求人确认信任（记录脚本内容哈希，内容变化后重新确认）。

### 8.1 状态检测规则文件

位置：`<repo>/.agentor/rules/<agent>.yaml`（也接受 `.yml`），顶层必填 `schema: agentor.rules/v1`。正则一律写成**单引号字符串**或**块标量**，不用双引号：YAML 单引号内反斜杠没有转义含义，正则可以原样书写，不需要双重转义。

```yaml
schema: agentor.rules/v1
agent: claude
blocked:
  - match: 'Do you want to proceed\?'
    reason: 等待权限确认
  - match: '\(y/n\)\s*$'
    reason: 等待是否确认
  - match: |-
      ^\s*❯\s+1\.\s+Yes
    reason: 等待在选项中确认
ready:
  - match: '^> '
    reason: 输入框就绪
```

（以上就是文件里的原样内容，反斜杠只写一个。）

### 8.2 严格解析（三类文件通用）

`agentor.yaml`、`rules/*.yaml`、`workflows/*.yaml` 共用同一套解析器与规则（§10.4）：强类型解码、未知字段报错、开关字段只接受 `true`/`false`、字符串字段必须是字符串、禁用锚点/别名/合并键、单文档、重复键报错、报「文件名:行:列」与字段路径；每类文件各提供一份 JSON Schema（`agentor.config.v1.schema.json`、`agentor.rules.v1.schema.json`、`agentor.workflow.v1.schema.json`）。错误体同 §10.4，顶层 `error` 分别为 `config_invalid`、`rules_invalid`、`workflow_invalid`，`kind` 取值共用。同名的 `.yaml` 与 `.yml` 并存时，`kind` 分别为 `duplicate_config`、`duplicate_rules`、`duplicate_workflow_name`。

## 9. 信息只出现一次（v2「太乱」的教训）

两份子规格都要遵守：会话的每个维度在全界面只有**一个**主表达位置；重复出现即视为缺陷。具体分配表由产品规格给出，引擎侧不涉及。

## 10. workflow 文件格式（用户拍板：单个 YAML 文件）

> 2026-10-13 修订。替代此前的「一个 workflow 一个目录：`workflow.toml` + 每节点一个 `<node>.md.tmpl`」。两份子规格的 workflow 章节必须以本节为准。

### 10.1 位置、命名与版本

- 一个 workflow = **一个自包含的 YAML 文件**：`<repo>/.agentor/workflows/<name>.yaml`；也接受 `.yml`。同名的 `.yaml` 与 `.yml` 同时存在时报错（`duplicate_workflow_name`），不做优先级猜测。
- `<name>` 取文件名（不含扩展名），只允许 `[a-z0-9][a-z0-9-]*`，是 workflow 的稳定标识；文件内**不再另写** `name` 字段，避免文件名与字段不一致。可选的 `title` 字段只用于显示。
- 顶层必填 `schema: agentor.workflow/v1`（字符串常量，沿用原版本思路）。daemon 只接受它认识的 schema 值；遇到未知版本报 `unsupported_schema`，不尝试兼容解析。
- 文件可直接进 git、单文件即可分享。

### 10.2 结构（字段名为定稿）

```yaml
schema: agentor.workflow/v1          # 必填
title: 登录模块修复流水线              # 可选，仅显示
description: |                        # 可选
  ……
defaults:                             # 可选，节点未写时继承
  base: main                          # main | upstream
  retry: { max: 0, timeout: 30m }
nodes:                                # 必填，映射：节点 id → 节点定义；id 规则同 <name>
  <node_id>:
    agent: claude                     # 必填，已注册 agent 名
    base: main                        # main | upstream（从上游节点分支拉；仅有唯一上游时允许）
    gate: true                        # 可选，默认 false；true = 结果须人工评审通过才放行下游
    retry: { max: 2, timeout: 45m }   # 可选；max 为重试次数（不含首次），timeout 为单次派活上限
    pack: |                           # 必填，内联上下文包模板（Markdown 正文，五段，见 §6a.4）
      ## 目标
      ……
edges:                                # 可选（单节点 workflow 可省略），序列
  - from: <node_id>
    to: <node_id>
    trigger: on_approved              # on_approved | on_completed | manual
```

- 节点之间的交接一律是**分支接手**（contract §6a.3）；`base: upstream` 即「从上游节点会话的分支拉」，`base: main` 即「从 main 拉」。
- 用词说明：workflow 用 `upstream`（上游**节点**的分支），人工交接上下文包的 front matter 用 `source`（**源会话**的分支，§4）。两者语义同类但主体不同，有意保留两个词，不混用。
- `pack` 只写正文；front matter（`handoff_id`、`source_session`、附件等）由 daemon 在交接时生成，不在 workflow 里写。
- 触发条件与评审闸的语义不变：`gate: true` 的节点，所有出边强制等价于 `on_approved`，写 `on_completed` 视为错误；`base: upstream` + `on_completed` 给出警告。

### 10.3 模板变量

语法 `{{ upstream.<node_id>.<field> }}`，MVP 字段：`result.summary`、`result.stat`、`result.files`、`branch`、`session_id`。只能引用**直接上游**节点；引用不存在的节点、非直接上游或未知字段，在发起运行前校验报错。变量只做文本替换，不支持表达式、函数或条件。

### 10.4 解析与校验规则（应对 YAML 的坑）

| YAML 的坑 | 规则 |
|---|---|
| 缩进敏感、易写错 | 解析失败与校验错误都报 `文件名:行:列` + 字段路径（如 `nodes.fix.retry.max`）；GUI 保存即校验 |
| 隐式类型（`no`/`on`/`yes`/`off` 被当布尔、`012` 被当八进制、`1e3` 被当数字） | 解码到**强类型结构体**，不解码到 `map[string]any`；布尔字段只接受 `true`/`false`，其他写法报错；`agent`、节点 id、`pack` 等字符串字段遇到非字符串标量直接报错（例如 `agent: no` 会报「期望字符串」，而不是静默变成 false） |
| 未知字段静默忽略导致拼写错误不被发现 | 开启严格模式，**未知字段一律报错** |
| 锚点 `&`、别名 `*`、合并键 `<<` 带来的复杂度与「别名炸弹」 | **v1 禁用**：文件中出现锚点、别名或合并键直接报错（`yaml_alias_forbidden`）；公共配置用 `defaults` 表达 |
| 多文档（`---` 分隔） | 只允许单文档 |
| 重复键 | 报错 |
| 文件过大 | 上限 256 KB |

- 提供 JSON Schema（`agentor.workflow.v1.schema.json`），随仓库发布，供编辑器（如 VS Code YAML 扩展）补全与即时校验；文件首行可写 `# yaml-language-server: $schema=<url>`。
- 校验错误体：`{"error":"workflow_invalid","errors":[{"kind":"invalid_value","file":".agentor/workflows/x.yaml","line":12,"column":7,"path":"nodes.fix.retry.max","message":"期望非负整数"}]}`；多条错误一次返回列表。顶层 `error` 恒为 `workflow_invalid`，具体原因放在每条错误的 `kind` 里。`kind` 取值（定稿）：`yaml_syntax`（解析失败）、`unsupported_schema`、`duplicate_workflow_name`、`unknown_field`、`duplicate_key`、`multi_document`、`file_too_large`、`yaml_alias_forbidden`（锚点、别名、合并键三者共用）、`invalid_bool`、`expected_string`、`invalid_value`（取值越界或格式不对，如负数重试次数、无法解析的时长）、`unknown_node`（边或变量引用了不存在的节点）、`invalid_reference`（变量引用了非直接上游或未知字段）、`gate_trigger_conflict`（评审闸节点的出边不是 on_approved）、`ambiguous_upstream`（`base: upstream` 但上游不唯一）、`unknown_agent`。警告（不阻断）放在同级 `warnings` 列表，`kind` 如 `upstream_on_completed`（`base: upstream` + `on_completed`）。

### 10.5 外部文件引用

**MVP 不支持**（如 `pack_file: ./fix.md`）。理由：单文件自包含是用户拍板的核心（进 git、分享都只需一个文件）；外部引用会带来路径解析、相对路径基准、分享时漏文件、以及读取仓库外文件的安全边界问题。如后续确有长模板需求，再以 `pack_file` 字段、仅允许 `.agentor/workflows/` 目录内相对路径的方式加入，并保持向后兼容。

## 11. 结果摘要：由会话里的 agent 撰写（用户拍板）

> 2026-10-13 修订。硬约束：**agentor 自己不调用任何模型 API**。摘要只能由该会话里本机真实运行的 agent 来写；agentor 只负责发出请求、读取文件、在拿不到时降级。

### 11.1 文件与格式

摘要文件：`<worktree>/.agentor/result.md`（`.agentor/` 已在 `.git/info/exclude`，不会进入提交）。格式固定为四段，段标题不可改：

```markdown
## 做了什么
……
## 改了哪些文件
- path/to/file.go：说明
## 怎么验证
……（运行了哪些命令、结果如何）
## 遗留问题
……（没有就写「无」）
```

daemon 只认这四个二级标题；缺段、多段或无法解析时，按「agent 撰写但格式不完整」处理：原文照样展示，结果卡上标注「格式不完整」，不降级。

### 11.2 触发与流程

触发点：人点「提交评审」（⌘E）；workflow 节点完成（hook 上报 `done` 或 agent 以 0 退出后需要封存时）。

1. daemon 先封存 diff 快照（Result 的 diff、文件清单、base/head、内容哈希立即确定，不等摘要），Result 的 `summary_status = pending`。
2. 若 agent 终端**在就绪状态**（agent_state 为 `idle`，且就绪规则命中）：删除旧的 `.agentor/result.md`，向终端注入一段**固定请求**（bracketed paste + 回车；这是 agentor 发出的固定文本，不是人的输入，因此自动回车）：

   > 请把本次工作的结果摘要写入 `.agentor/result.md`，严格使用以下四个二级标题：「## 做了什么」「## 改了哪些文件」「## 怎么验证」「## 遗留问题」。只写这个文件，不要修改其他文件，不要提交。写完后回复「摘要已写好」。

3. daemon 监视该文件，满足以下条件视为完成：文件存在、四段齐全、且连续 2 秒没有再变化。完成后读入 Result.summary，`summary_status = agent`。
4. 超时（默认 **90 秒**，`agentor.yaml` 的 `summary.timeout` 可配）、agent 已退出、或 agent 不在就绪状态（working / blocked / unknown）时，**不发请求**或**停止等待**，降级：用 diff 统计生成一行，例如「改动 3 个文件，+12 −3：auth/login.go、auth/session.go、auth/session_test.go」，`summary_status = fallback`。
5. 注入请求后 agent 若修改了 `.agentor/` 以外的文件：这些改动不进入本次 Result（diff 已在第 1 步封存）；会话的工作区出现新改动，GUI 照常显示为「有未提交评审的改动」。

### 11.3 呈现与编辑

- 结果卡显示摘要来源：`agent`（不加标注）、`fallback`（明确标注「自动生成，非 agent 撰写」）、`pending`（「正在等待 agent 撰写摘要…」，可点「不等了，用自动摘要」立即降级）。
- 人可以编辑摘要；编辑后 `summary_status = edited`，标注「已人工编辑」。编辑只改 Result.summary，不改 diff，不改变 epoch。
- 摘要只是展示与交接的辅助信息，不影响评审和合并的判定。

### 11.4 与其他功能的关系

- 交接面板的附件「源结果摘要」引用的就是这份 Result.summary。
- workflow 模板变量 `{{ upstream.<node>.result.summary }}` 取的也是它；若为 `fallback`，变量值即那一行自动摘要。
- hook 上报 `done` 时可以附带 `summary` 字段；有则直接采用（`summary_status = agent`），不再注入请求。

## 12. blocked 通知限频（用户拍板）

- 同一会话 **30 秒内最多提醒一次**（Toast 与系统通知都受限）；`agentor.yaml` 的 `notify.blocked_cooldown` 可配，`0` 表示不限频。
- 计时按「进入 blocked」的边沿计算：会话从 blocked 变为其他状态后，再次进入 blocked 时**重新计时**，即只要状态真的变化过，就会立即再提醒一次。
- 限频只作用于通知；左栏的状态显示始终实时，不受影响。
- 限频在 daemon 侧实现（SSE 事件带 `notify: true|false`），所有客户端行为一致。
