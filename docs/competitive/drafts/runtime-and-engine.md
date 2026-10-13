# 运行时选型（herdr vs 自研 PTY）与 Orca 式交接引擎能力评估

> 2026-10-13。仅文档评估，未改项目代码。
> 依据：`drafts/herdr.md`、`drafts/orca-handoff.md`（一手调研）、现有 `engine/` 源码、上一轮 `pty-feasibility.md`。

---

# 第一部分：agentor 直接用 herdr 当运行时 vs 自研 PTY 托管

## 1. herdr socket API 对 GUI 所需能力的覆盖逐项判定

| GUI 需要的能力 | herdr 对应方法 | 判定 | 依据/链接 |
|---|---|---|---|
| **PTY 原始字节流 attach（终端模拟器要吃 ANSI 字节）** | `pane.read`（按行返回文本，source=visible/recent/recent-unwrapped/detection，参数是行数）；事件只有 `pane.output_matched` / `pane.wait_for_output` | ❌ **不能**（已查实） | https://herdr.dev/docs/socket-api/ ：原始方法清单里**没有**订阅原始输出字节流的方法，事件也不推送原始字节。`pane.resize` 调的是分屏比例、不是终端行列数。pane-graphics socket API 已移除且无替代。MyGo terminal 的 Conn 模式接不上活终端，GUI 最多显示文本快照 + 转发按键，做不到「可交互 TUI 为主操作台」。 |
| 键盘输入 | `pane.send_text / send_keys / send_input` | ✅ 能 | 同上 |
| resize | `pane.resize` 存在，但调的是**分屏比例**，不是终端行列数 | ⚠️ 部分 | 行列级 resize 在公开 socket API 里没有对应方法。 |
| agent 状态订阅（working/blocked/idle/done） | `pane.agent_status_changed` 事件、`agent.list/get` | ✅ 能 | §1；https://herdr.dev/docs/concepts/ |
| 状态判定依据 explain | `agent.explain` | ✅ 能 | §1 |
| worktree 管理 | `worktree.list/create/open/remove` + 生命周期事件 | ✅ 能 | §3 |
| 下发 prompt 并等完成 | `agent.prompt{wait:{until,timeout_ms}}` | ✅ 能 | §4.2；被 blocked 时返回 `agent_blocked` 不发输入 |
| 会话持久（关 GUI 不丢、CLI attach） | server 持有 PTY，detach/reattach 进程不停；server 重启靠 agent resume 命令续对话 | ✅ 能（这是 herdr 核心卖点） | §2 |

**结论：终端字节流这一最关键点已查实「不能」。** herdr 通过公开 socket API 不暴露原始 PTY 字节，pane-graphics 已移除且无替代。GUI 的终端渲染必须走自研 PTY；herdr 作为后端只能承担「会话托管 + 状态 + worktree 编排」，终端嵌入做不到。

## 2. MyGo terminal 的 Conn 模式能不能接到 herdr 终端流

**结论：不能（已查实）。**

`terminal.Conn` 模式要求 Read 返回原始 ANSI/VT 字节流交给终端模拟器解析。而 herdr 公开 API：
- `pane.read` 按**行**返回已渲染文本（source 可选 visible/recent/recent-unwrapped/detection），不是字节流；
- 事件侧只有 `pane.output_matched`（匹配通知）和 `pane.wait_for_output`，不推送原始输出；
- pane-graphics 的 socket API 已被移除，无替代。

所以写不出一个合法的 `herdrConn` 喂给 `terminal.View`。GUI 能做的最多是：定时拉 `pane.read` 的文本行画成 `ui.Text` 快照视图 + 用 `pane.send_text/send_keys` 转发按键——但没有 alternate screen、鼠标、Kitty keyboard、bracketed paste，本质是「远程 tail + 发按键」，不是可交互 TUI 操作台。输入侧 `pane.send_text/send_keys/send_input`（组合键字符串）是齐全的，缺的只是输出字节流。

## 3. 依赖风险（绑死 herdr 的代价）

| 风险 | 说明 |
|---|---|
| 一人维护 | 核心 Can Celik，其余多为机器人/零散贡献；43k star 但 bus factor ≈ 1。 |
| v0.x 协议快速演进 | v0.9.3，每日 preview build；**外部 pane-graphics API 已被移除过一次**。agentor 若依赖其 socket 方法，要锁版本 + 对未知字段容错 + 跟它的 breaking change 走。 |
| 许可证再变 | 现在 Apache-2.0，但公司已融 $6M、有 enterprise 邮箱；核心协议未来可能转向「开源核心 + 企业增值」。目前无迹象，但押注的是「永远 Apache」。 |
| 用户要额外装 herdr | agentor 从「go run . 即跑」变成「先装 Rust 二进制 + 起 herdr server + 配集成 hook」。上手门槛陡增。 |
| Windows | herdr 走命名管道，能用但是二等公民；agentor 想跨平台时受限。 |
| 「Go 单二进制」叙事被削弱 | README 主打「~7MB 无 Electron」；依赖 herdr 后变成「依赖一个 Rust 后台进程」。 |
| PTY 行为不完全可控 | TUI 渲染细节、resize、scrollback、鼠标协议全在 herdr 手里，agentor 想调要提 PR 等它发版。 |

## 4. 许可证影响

**现状（Apache-2.0）**：Apache-2.0 Definitions 明文「Derivative Works 不包括 remain separable from, or merely link (or bind by name) to the interfaces of 的作品」。agentor（MIT）作为独立进程，通过本地 unix socket 发 newline-JSON 控制独立运行的 herdr server，**落在该豁免内，不构成衍生作品**，agentor 可继续 MIT 发布。低风险。

**对照（假如还是 AGPL-3.0）**：AGPL §13 的网络交互条款针对「通过网络与软件交互的用户」要求提供源码。本地 socket 调用一个独立进程，是否触发 §13 在法律界本身就有争议（你不是在网络上提供 herdr 服务，只是在本地 spawn 一个子进程式的客户端关系）。但即便不传染，AGPL 对「链接/聚合」的解释空间远大于 Apache，商业/分发会谨慎得多——这也是 2026-07-22 它从 AGPL 转 Apache 对 agentor 是**实质性利好**的原因。herdr.md §6 已核实。

## 5. 推荐：三选一

**选 ③：自研 PTY 托管为主，同时把 herdr 做成可选后端（Runtime 接口抽象）——但 herdr 适配器的定位是「可选的状态与编排后端，终端不能嵌入」。**

理由：
1. agentor 的差异化在**评审闭环 + 人在评审位 + 原生 GUI**，不是终端 runtime 本身（herdr.md §8 自己也下了这个判断：正面硬刚 runtime 必输）。
2. **终端渲染必须自研 PTY**：已查实 herdr 公开 socket 不暴露原始 PTY 字节流（pane.read 按行返回文本、pane-graphics 已移除），MyGo terminal 的 Conn 模式接不上 herdr 活终端。所以 GUI 的终端体验无论选谁做后端，都得自己拿 PTY 字节。
3. 绑死一人维护的 v0.x Rust 协议 = 把产品命脉放在别人的 breaking-change 节奏上，风险过高。
4. herdr 仍然有价值：它的**会话持久（detach 不死、重启 resume）+ 状态检测（hook + manifest）+ worktree 编排**是成熟的。工程上把 engine 抽象成 `Runtime` 接口：默认 `localRuntime`（creack/pty 自研 PTY，终端字节流自己拿）；`herdrRuntime` 适配器只桥接**会话生命周期 + agent 状态 + worktree 管理**，终端侧仍用 localRuntime 的 PTY 渲染 herdr 外 launch 的进程（或干脆提示用户在 herdr TUI 里交互）。
5. 这样 agentor 的叙事保住「单 Go 二进制能跑」，同时不拒 herdr 用户。

工作量：Runtime 接口抽象 ~2 天；localRuntime（creack/pty + WS 端点）~1 周（见 pty-feasibility.md）；herdrRuntime 适配器（仅状态/worktree/生命周期，不做终端嵌入）~2-3 天。

---

# 第二部分：Orca 式任务交接 + 人在评审位，engine 要新增什么

现有 engine：`Task{ID,Name,Branch,Dir,Command,Agent,Env}` + `Runner` 状态机 `pending→running→done/failed` + `Review{Verdict,Note}` + `Diff` 采集 + `Merge`。以下逐项扩展，全部是**在现有结构上加字段/加表，不改语义**。

## 1. 交接协议（handoff：发起/传递/接收/完成）

**数据模型**：
```go
type Handoff struct {
    ID         string
    FromTaskID string   // 发起方任务（交完即停手）
    ToTaskID   string   // 接收方新任务（由交接自动创建）
    Brief      string   // 结构化 brief（见 §3）
    Status     string   // journaled → transferred → completed/failed
    CreatedAt, TransferredAt time.Time
}
```

**API 草案**：
- `POST /api/tasks/{id}/handoff` body `{to_agent, branch?, brief}` → 创建接收方 Task（Runner.Add）、投递 brief（start 时拼进 prompt）、原任务 Stop。
- `GET /api/handoffs` 列表。
- 回执：`prompt.outcome`（journaled/transferred）——对应 Orca 的「brief 已投递即算交接完成，不等结果」。

**与现有 engine 关系**：Runner 已有 Add/Start/Stop，缺的是「交接事务」这层编排（从任务 A 建任务 B + 写 brief + 停 A）。新文件 `engine/handoff.go`。
**工作量**：2-3 天（含 daemon handler + client + GUI 一个「交接」按钮）。

## 2. 任务间依赖（DAG）

**数据模型**：`Task.Deps []string`（指向别的 Task.ID）。状态机扩展：
```
pending（有未完成依赖）→ ready（依赖全 done）→ running → done/failed
```
依赖全部 `done` 时在 `finalize` 里同步把自己提为 ready；runner tick 扫描 ready 自动 start（或等用户点）。

**API 草案**：`POST /api/tasks` 时带 `deps: ["task-a","task-b"]`；`GET /api/tasks` 返回每个任务的 deps 与 derived ready 状态。

**与现有 engine 关系**：Status 常量加 `StatusReady`；`Runner.Start` 前加依赖校验。
**工作量**：2 天。建议二期（handoff 先跑通再上 DAG）。

## 3. 上下文打包（prompt / diff / 对话摘要 / 文件，且可编辑）

**关键认知（来自 orca-handoff §1/§7）**：Orca 证明了**不必自动搬 diff/对话**——交接上下文就是一段结构化 brief。agentor 可约定模板，而非做全量快照。

**数据模型**：`Handoff.Context`：
```go
type HandoffContext struct {
    Target    string   // 范围
    Change    string   // 要产出什么
    Constraints string // 不变量/别动边界
    Acceptance string // 怎么算完成（测试/输出）
    DiffRef   string   // 可选：指向某分支的 diff（只读引用，不拷贝）
    Files     []string // 可选：相关文件路径
    Summary   string   // 可选：人/agent 写的三句摘要
}
```
落盘：worktree 下 `.agentor/handoff-<id>.md`，**可编辑**（GUI 打开一个 Markdown 编辑框，保存写回）。

**API 草案**：`GET/PUT /api/handoffs/{id}/context`。
**工作量**：2 天（Markdown 文件落盘 + GUI 编辑框）。

## 4. 结果回流：封存报告 → diff 评审 → 合并/打回

现有 `Review` + `Merge` 已覆盖「diff 评审闭环」，缺的是**任务终态的结构化报告**。

**数据模型**（扩展 `TaskState`）：
```go
type Report struct {
    Outcome       string   // succeeded / failed（Orca: 禁止只在 prose 里藏失败）
    Summary       string   // 三句：改了什么/发现了什么/还剩什么
    FilesModified []string
    ReportPath    string   // 封存报告文件路径（worktree 内）
}
```
流程：worker（或人）把报告写到 `.agentor/report.md` → daemon 采集 → GUI 卡片显示「待评审」→ 现有 Review(approve/reject) → Merge 或打回。

**与现有 engine 关系**：复用现有 Review/Merge 闭环，只加 Report 采集。
**工作量**：1-2 天。

## 5. 防过期完成信号（consumer_fenced 语义）

Orca 的精髓（orca-handoff §3）：**不靠时间戳，靠 Dispatch id 权威 + 邮箱围栏**。旧 attempt 的 worker_done 因 Dispatch id 对不上被拒，且收到显式 `consumer_fenced` 后停手。

**engine 侧最小实现**：
- `TaskState` 加 `DispatchEpoch int`（每次重跑/交接自动 +1）。
- 评审/结算 API 要求带 epoch；epoch 对不上 → 返回 `409 fenced`。
- GUI 对 fenced 的 toast 提示：「该任务已被重新派发，旧结果作废」。

**工作量**：2 天（含 daemon 409 语义与 GUI 提示）。这是最该抄的一条，便宜且防真实坑。

## 6. agent 状态检测（working/blocked/idle/done）

现有 engine 只有 exit-code（done/failed），没有运行中的「卡没卡、等人没」。

两条路（对应 herdr.md §1 的双权威源）：
1. **hook 权威（优先）**：约定 agent 在 worktree 里写 `.agentor/state.json`（`{"status":"blocked","prompt":"需要权限"}`），daemon 轮询读。claude/codex 可通过它们的 hook/通知机制接。
2. **屏幕缓冲启发式（fallback）**：读输出环形缓冲尾部 N 行，用 TOML manifest 规则匹配「批准/提问/权限」关键词 → blocked。对应 herdr 的 bottom-buffer + manifest。

**数据模型**：`TaskState.AgentStatus ∈ {unknown, working, blocked, done, idle}` + `AgentStatusReason string`。
**API 草案**：`GET /api/tasks/{id}/status` 已含；`agent.explain` 对应 `GET /api/tasks/{id}/explain`（返回命中的规则/证据）。
**工作量**：3-5 天（manifest + 匹配器 + hook 约定）。二期。

---

# 总工作量与优先级建议

| 优先级 | 项 | 工作量 |
|---|---|---|
| P0（先做） | handoff 协议（§1）+ 上下文 brief 模板（§3）+ consumer_fenced epoch（§5） | ~1 周 |
| P1 | 结构化报告回流（§4） | ~2 天 |
| P2 | DAG deps（§2）+ agent 状态检测（§6） | ~1.5 周 |

P0 做完即具备「herdr 会话托管模型 + Orca 交接 + 人回评审位」的最小闭环，且全部在现有 engine 上加字段、不改现有语义（diff 评审/合并已现成）。
