# agentor v3 · 引擎与 API 技术规格（02-engine-api.md）

> 状态：技术草案。术语/实体/状态机/字段名/路径**全部沿用 `00-contract.md`**；偏离处在 §附录 A 标注。
> 依据：`00-contract.md`、`competitive/drafts/pty-feasibility.md`、`competitive/drafts/runtime-and-engine.md`、现有 `engine/`、`cmd/agentord/`、`client/`、`cmd/agentorctl/`、`main.go`。
> 日期：2026-10-13。

---

## 1. 架构总览

### 1.1 进程模型

```
┌─────────────┐   WS (PTY 字节+控制帧) + REST + SSE    ┌──────────────┐
│ MyGo GUI    │ ◀──────────────────────────────────────▶ │ agentord     │
│ (main.go)   │                                          │ (headless)   │
└─────────────┘                                          │  ┌─────────┐ │
                                                         │  │ pty 托管│ │
┌─────────────┐   REST + SSE (CLI 一等公民)              │  │ handoff │ │
│ agentorctl  │ ◀──────────────────────────────────────▶ │  │ workflow│ │
│ (attach 直连)                                          │  │ store   │ │
└─────────────┘                                          │  └─────────┘ │
                                                         └──────┬───────┘
                                                                │ 持有
                                          ┌─────────────────────▼──────────────┐
                                          │ 本机 git repo + N 个 worktree       │
                                          │ N 个 agent PTY 进程（claude/codex…）│
                                          └─────────────────────────────────────┘
```

- daemon 单进程持有所有 PTY、状态机、workflow 调度、store。
- GUI 与 CLI 都是薄客户端，谁都能 attach 同一个会话（多客户端并发）。
- **发起权在人**：交接入口只在 GUI/CLI 给人用；agent 只能通过 hook 上报状态，不能触发交接（D6）。

### 1.2 包结构（engine 拆分）

```
engine/
├── engine.go        # 保留：Orchestrator、repo/worktree git 操作
├── agent.go          # 保留：agent 注册表
├── ringbuf.go       # 保留：环形缓冲（PTY 输出 scrollback）
├── diff.go          # 保留：三源 diff 采集 / 评审 / 合并
├── demo.go demo_agent.go scripts/   # 保留：demo 适配 PTY（见 §3.4）
├── pty/             # 新：creack/pty 会话封装（Spawn/Read/Write/Resize/Wait）
├── session/         # 新：Session 聚合根（生命周期 + epoch + review_state）
├── handoff/         # 新：交接事务、上下文包渲染与注入
├── review/          # 新：Result 封存、Comment、send back
├── state/           # 新：agent_state 判定（启发式 + hook + 规则 manifest + explain）
├── workflow/        # 新：workflow 图、Run 执行器、gate（后续阶段）
└── store/           # 新：持久化层（见 §1.3）
```

`cmd/agentord/` 只做 HTTP/WS/SSE 路由 + 把请求翻译成 engine 调用；`client/` 加 WS attach 与 v1 API；`cmd/agentorctl/` 加 attach/handoff/result。

### 1.3 持久化：选 JSON 文件，不上 SQLite

**结论：MVP 用 JSON 文件 + 原子写（rename），不用 SQLite。**

理由：
- **依赖最少、纯 Go、无 cgo**：现代码零外部依赖。SQLite 即使用纯 Go 端口 `modernc.org/sqlite`（BSD-3，cgo-free，已核实 pkg.go.dev v1.60.1），也会拖入 ~20 个 transitive 包、二进制体积 +10MB 量级，违背「~7MB 单二进制」叙事。
- 数据规模小：单 repo、几十个会话、几百条 result/comment，JSON 完全够。
- 崩溃恢复：原子写（写临时文件 + rename）+ 启动时重放 PTY 进程表即可。
- **何时升级**：当出现「跨 repo 多 daemon 汇总」或「历史搜索」需求，再引入 `modernc.org/sqlite`（已预留 store 接口，可换实现）。

布局：
```
<repo>/.agentor/
├── store.json              # sessions / epochs / results / reviews / handoffs / runs
├── sessions/<sid>/scrollback.bin   # 每个 agent 终端的最近 1MB 输出（追加写）
├── handoffs/<h-id>.md      # 上下文包（contract §4）
├── results/<rid>.diff      # 封存 Result 的完整 diff 文本（store.json 里只存元数据+哈希）
├── rules/<agent>.yaml     # 状态检测规则 manifest（blocked/ready 正则）
├── workflows/<name>.yaml  # workflow 定义（单文件自包含，contract §10）
└── runs/<run-id>/          # workflow 运行记录（后续阶段）
```

---

## 2. PTY 托管

### 2.1 会话管理（`engine/pty`）

基于 `creack/pty`（MIT，纯 Go syscall 封装，v1.1.24，https://github.com/creack/pty）：

```go
type Session struct {
    PTY     *pty.PTY
    Cmd     *exec.Cmd
    cols, rows int
    attachMu sync.Mutex
    viewers  map[*viewer]struct{}   // 多客户端
    ring     *ringbuf.Buffer        // 最近 1MB，attach 时回放
}

func Spawn(dir string, env []string, cols, rows int, argv []string) (*Session, error) {
    cmd := exec.Command(argv[0], argv[1:]...)
    cmd.Dir = dir
    cmd.Env = append(os.Environ(), env...)
    pt, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
    ...
}
```

- daemon goroutine：从 PTY master 读到字节 → 写 ringbuf + 广播给所有 viewer（二进制帧）。
- 写路径：viewer 收到 WS 文本输入帧 → 写到 PTY master。
- 退出：Cmd.Wait 返回 → 更新 session.agent_state=exited(exitCode)，发 SSE `session.agent_state`。

### 2.2 WebSocket 帧协议

端点：`GET /api/v1/sessions/{sid}/terminals/{tid}/ws`（contract §7）。

**客户端→服务端（文本帧 = JSON 控制）**：
```json
{"type":"input","data":"ls -la\r"}
{"type":"resize","cols":120,"rows":40}
{"type":"ping"}
```
**服务端→客户端**：
- **二进制帧**：PTY 原始字节（含 ANSI/alternate screen），MyGo terminal 直接喂给 VT 模拟器。
- **文本帧**：
```json
{"type":"ready","scrollback_bytes":1048576,"cols":120,"rows":40}
{"type":"pong"}
{"type":"exit","code":0}
```
**attach 握手**：WS 升级成功后，服务端先发 `ready` 文本帧，随后把 ringbuf 里最近 N KB 作为**二进制帧**顺序回放，再切换到实时广播。客户端用 `terminal.Conn` 接到这条 WS（§2.5）。

### 2.3 resize 多客户端策略

- 单个 PTY 只有一个真实 winsize。多客户端（GUI + CLI）尺寸不同时：**最后到达的 resize 生效**（last-write-wins），并广播 `{"type":"resize_echo","cols","rows"}` 让其他客户端重新布局自己的视图。
- 不做「每客户端独立虚拟视口」——那是 tmux 的 pane 模型，MVP 不引入。

### 2.4 daemon 重启恢复（诚实结论）

问题：daemon 进程退出时，它 spawn 的 PTY 子进程**默认跟着死**（同一进程组）。三个方案：

| 方案 | 做法 | 优点 | 缺点 |
|---|---|---|---|
| A. 进程组脱离（setsid） | PTY 子进程 `Setpgid=true`，daemon 死后 agent 进程仍活，但 PTY master fd 已关，agent 实际收到 SIGHUP | 简单 | agent 仍是死的，伪恢复 |
| B. agent resume 重拉（学 herdr） | daemon 重启后读 store.json，对 `active` 会话调 agent 自己的 resume 命令（`claude --resume <id>` / `codex resume <id>` / `opencode --session <id>`）重新拉起 | 真·会话续接 | 需要 agent 支持 resume + daemon 知道 session id；herdr 已证实 18 家 agent 支持 |
| C. 不恢复 | daemon 重启后会话标记 `unknown`，终端空着，人手动重跑 | 最简单 | 关窗丢活，违背「关 GUI 不丢」 |

**结论：MVP 选 C+B 混合**——daemon 重启后**全部会话先标为 `unknown`**；对配置里声明了 resume 命令的 agent（`agentor.yaml` 里的 `agents.claude.resume: claude --resume {{.SessionRef}}`），daemon 自动在后台尝试一次续接（B 方案），成功则会话回到 `active`，失败则转为人工处理（GUI 提示人手动重跑或归档）。PTY 进程本身**不尝试跨重启存活**（A 是假恢复）。

### 2.5 GUI 侧 terminal.Conn 实现（代码草图）

```go
// client/wsconn.go —— 把 WS 包成 terminal 需要的 io.ReadWriteCloser + Resize
type WSConn struct {
    conn   *websocket.Conn
    inbox  chan []byte   // 收服务端帧
    cols, rows int
}

func (w *WSConn) Read(p []byte) (int, error) {
    b, ok := <-w.inbox
    if !ok { return 0, io.EOF }
    return copy(p, b), nil
}
func (w *WSConn) Write(p []byte) (int, error) { // 人敲的键 → input 帧
    return len(p), w.conn.WriteText(context.Background(),
        `{"type":"input","data":`+jsonQuote(p)+`}`)
}
func (w *WSConn) Resize(cols, rows int) error {
    w.cols, w.rows = cols, rows
    return w.conn.WriteText(context.Background(),
        fmt.Sprintf(`{"type":"resize","cols":%d,"rows":%d}`, cols, rows))
}
func (w *WSConn) Close() error { return w.conn.Close(...) }

// main.go 里：
term, _ := terminal.New(terminal.Options{ Conn: wsConn, Font: terminal.Font{Size: 13} })
```
MyGo terminal 检测到 Conn 实现了 `Resize(cols,rows)` 会自动回调（上轮 pty-feasibility 已核实源码）。

---

## 3. 模型迁移

### 3.1 Go struct（新）

```go
// engine/session/session.go
type Session struct {
    ID          string            // s-<hash>
    Name        string
    Branch      string
    Dir         string            // worktree 路径
    Agent       string            // 注册表名
    Lifecycle   string            // creating|setting_up|active|archived|setup_failed|handed_off
    Epoch       int               // 派活编号，从 1
    AgentState  string            // working|idle|blocked|exited|unknown
    StateReason StateReason       // {source,rule,detail,at}
    ReviewState string            // none|pending_review|approved|rejected|merged
    ParentHandoff string         // 由哪次交接创建，可空
    CreatedAt, UpdatedAt time.Time
}

type Terminal struct {
    ID       string   // t-<hash>
    SessionID string
    Role     string   // agent | shell
    Cols, Rows int
    Alive    bool
}

type Dispatch struct {        // = 一次 epoch
    Epoch     int
    Command   []string
    StartedAt, EndedAt time.Time
    ExitCode  int
}

type Result struct {
    ID         string   // r-<hash>
    SessionID  string
    Epoch      int
    Base, Head string     // commit
    DiffStat   string
    Files      []string
    Summary    string
    SummaryStatus string  // pending|agent|fallback|edited（§6.1）
    SummaryIncomplete bool // agent 写了但四段格式不完整（仍按 agent 撰写展示，标注「格式不完整」）
    ContentHash string    // 内容哈希（§6）
    Status     string   // sealed|superseded|approved|rejected|merged
    CreatedAt  time.Time
}

type Review struct {
    ResultID string
    Verdict  string   // approve|reject
    Note     string
    Epoch    int      // 必须等于当前 epoch，否则 409
    At       time.Time
}

type Comment struct {
    ID       string
    ResultID string
    File     string
    Line     int
    Body     string
    SentBack bool     // 是否已 send back
}

type Handoff struct {           // contract §6
    ID           string
    Initiator    map[string]string  // {"kind":"human"} | {"kind":"workflow","run_id":"...","edge_id":"..."}
    SourceSessionID, SourceEpoch, SourceResultID string
    TargetAgent, Base, ContextPackPath string
    TargetSessionID string
    SourceAction    string   // keep|stop
    RetryOf         string   // 「重试交接」时指回失败的旧 handoff id，可空
    Status          string   // draft|committed|delivered|failed
    CreatedAt, CommittedAt, DeliveredAt time.Time
}
```

### 3.2 旧字段去向（Task → Session）

| 旧 `client.Task` | 新 |
|---|---|
| ID | Session.ID |
| Name | Session.Name |
| Branch | Session.Branch |
| Dir | Session.Dir |
| Status(pending/running/done/failed) | Lifecycle=active 时由 AgentState 表达；exited(0)≈done、exited(≠0)≈failed |
| ExitCode | 落到当前 Dispatch.ExitCode |
| Review{Verdict,Note} | ReviewState + Review{Verdict,Note}（挂在最新 Result 上） |
| Agent | Session.Agent |
| Env | 保留在 session 配置，注入 PTY |

### 3.3 旧 `/api/tasks` 兼容层

- v3 daemon 同时挂 `/api/tasks/*` 与 `/api/v1/*`；tasks handler 内部把 Session 映射回旧 Task JSON 形状，响应加 `Deprecation: /api/tasks, use /api/v1/sessions` 头。
- task id 直接复用 session id（都是 `s-…` 短 hash；旧 `task-1` 这种 demo id 在新 store 里不再生成）。
- **移除时机**：GUI 与 CLI 全部迁到 v1 后，发一个 minor 版本，删 tasks handler；中间至少一个版本周期保留。

### 3.4 demo 模式适配

`engine/scripts/demo-agent.sh` 要在真 PTY 里跑（不再是管道），并能模拟 idle/blocked：
- 输出节奏不变（已降噪：无 unbound、无「go vet 不可用」）。
- 环境变量统一用一套：`AGENTOR_DEMO_MODE=working|idle|blocked|exit`（运行状态）+ `AGENTOR_DEMO_IDENTITY=A|B`（双身份徽标颜色，跨 agent 交接验证用）。working 跑完正常输出；idle 跑完停在提示符；blocked 打印「需要权限：是否继续？(y/n)」并等输入；**exit 以退出码 0 结束，对应 `agent_state=exited` + 自动封存 Result**（exit 不是独立的 agent_state 值，只是 demo 脚本的一种行为模式）。
- daemon demo 启动时分别起 demo 会话，覆盖三种 agent_state（working/idle/blocked），方便 GUI 截图与状态检测联调；跨 agent 交接验证时用 `AGENTOR_DEMO_IDENTITY=A` / `=B` 起两个。

---

## 4. 完整 API 清单（基础 `/api/v1`）

错误体统一：`{"error":"<code>","message":"...", ...}`。

### 4.1 sessions

```
GET    /api/v1/sessions                       → [Session]
POST   /api/v1/sessions                       body {name, agent, branch?, prompt?}
                                                → Session（lifecycle=creating→setting_up→active）
GET    /api/v1/sessions/{sid}                 → Session
DELETE /api/v1/sessions/{sid}                 → archive：preflight 检查未提交改动（有则 409 `dirty_worktree` 并列出文件）→ 执行 `agentor.yaml` 的 `archive.script` → 关终端 → 删 worktree（handed_off 源会话只关只读回放、不删 worktree；本地合并的删分支，开 PR 的保留分支）。界面语义见 01-product.md §3.5
POST   /api/v1/sessions/{sid}/start           body {epoch?} 重跑
POST   /api/v1/sessions/{sid}/stop            body {signal?}
POST   /api/v1/sessions/{sid}/seal            body {epoch} 人点「提交评审」→ 封存 Result
GET    /api/v1/sessions/{sid}/explain         → StateReason + 命中规则（对标 herdr agent.explain）
```

```bash
# 示例：建会话
curl -X POST :18080/api/v1/sessions -d '{"name":"修复登录","agent":"claude","branch":"feat/login"}'
# → {"id":"s-91c2","lifecycle":"active","epoch":1,"agent_state":"working",...}
```

### 4.2 terminals

```
GET  /api/v1/sessions/{sid}/terminals                    → [Terminal]
POST /api/v1/sessions/{sid}/terminals                   body {role:"shell"} 开 shell 终端
GET  /api/v1/sessions/{sid}/terminals/{tid}/ws          WebSocket（§2.2）
```

### 4.3 results / reviews / comments

```
GET   /api/v1/sessions/{sid}/results                     → [Result]
POST  /api/v1/sessions/{sid}/results/{rid}/review        body {verdict, note, epoch}
                                                         → Review；epoch≠当前 → 409 stale_epoch
GET   /api/v1/sessions/{sid}/results/{rid}/comments     → [Comment]
POST  /api/v1/sessions/{sid}/results/{rid}/comments     body {file, line, body}
POST  /api/v1/sessions/{sid}/results/{rid}/send-back     body {comment_ids[], note, epoch}
                                                         → 把批注+理由 bracketed paste 进 agent 终端；epoch+1
```

### 4.4 merge / PR

```
POST /api/v1/sessions/{sid}/merge     body {epoch}          → {merged:"feat/...", output}
POST /api/v1/sessions/{sid}/pr        body {epoch, draft?}   → {url:"https://github/..."}  (gh 存在时)
```

**PR 后的 review_state（引擎侧建议）**：开 PR ≠ 合并（PR 还在远端 review）。建议**不新增 `pr_opened` 状态**，而是保持 `approved`，并在 Result 上加一个字段 `pr_url string`：
- `approved`：人已通过本地 diff；
- `pr_url != ""`：人选择了开 PR 路径；
- `merged`：本地 merge 完成（或 PR 被合并后，daemon 通过 `gh pr view` 检测到并自动把 review_state 推进到 merged）。

这样状态机不变（contract §3.3），PR 只是「approved 的一种落地方式」，GUI 在 approved 卡片上显示「PR #123 已开，等待合并」即可。
merge 沿用现有三源 diff + 冲突自动回滚逻辑（`engine/diff.go`），不重写。

### 4.5 handoffs

```
POST /api/v1/handoffs
  body: {
    source_session_id,
    target_agent,
    base: "main" | "source",
    mode: "in_place" | "branch",           # 新增
    native_resume: bool,                    # 新增，仅同种 agent 可选
    source_action: "keep" | "stop",         # 新增；branch 可选 keep；in_place 强制 stop
    summary_confirmed: bool,                 # 新增；对话摘要非空但未确认 → 400 summary_unconfirmed
    attachments: {diff_stat, files, diff_patch, result_summary}
  }
  → {handoff_id, context_pack_path, status:"draft"}
GET  /api/v1/handoffs/{hid}           → Handoff + 上下文包原文
PUT  /api/v1/handoffs/{hid}/pack     body {markdown}  人编辑上下文包
POST /api/v1/handoffs/{hid}/commit
  body: {source_epoch, mode, native_resume, source_action?, summary_confirmed}
  → 事务：写包 → 建目标会话（按 mode 分两路）→ 起 agent → 注入
  → {target_session_id, status:"delivered"}
  错误：409 stale_epoch / 400 summary_unconfirmed / 422 handoff_failed {reason}
```

### 4.6 events（SSE）

```
GET /api/v1/events
```
事件清单：

| event | payload |
|---|---|
| `session.updated` | Session 全量 |
| `session.agent_state` | `{sid, state, reason}` |
| `result.sealed` | Result |
| `result.updated` | Result（置 superseded / approved / merged、`pr_url` 变化、或 `summary_status` 变化时发送） |
| `review.updated` | Review |
| `handoff.updated` | Handoff |
| `run.updated` | Run（workflow，后续） |

### 4.7 agents / config / rules

```
GET  /api/v1/agents                    → 注册表（含 available/logged_in/supports_native_resume，见 B.5）
GET  /api/v1/config                     → {file, raw_yaml, parsed, errors[], warnings[], trusted, script_hashes}
POST /api/v1/config/validate           body {yaml: "<文本>"} → {valid, errors[]}  （GUI 保存即校验）
POST /api/v1/config/trust              body {script_hash, trust:true}  首次跑 setup 脚本前要人确认
GET  /api/v1/rules                      → [{agent, file, valid, errors[], warnings[]}]
POST /api/v1/rules/{agent}/validate      body {yaml: "<文本>"} → {valid, errors[]}
```
三类文件（config / rules / workflow）共用同一严格解析器（§9.3），顶层错误码 `config_invalid` / `rules_invalid` / `workflow_invalid`，kind 共用；同名的 `.yaml` 与 `.yml` 并存时按文件类型报错：配置报 `duplicate_config`，规则报 `duplicate_rules`，workflow 报 `duplicate_workflow_name`。三份 JSON Schema（`agentor.config.v1/rules.v1/workflow.v1.schema.json`）随仓库发布。

### 4.8 workflow / runs（后续阶段）

```
GET  /api/v1/workflows                    → [{name, title, valid, errors[], warnings[]}]
GET  /api/v1/workflows/{name}             → {name, title, raw_yaml, parsed, errors[], warnings[]}
POST /api/v1/workflows/validate           body {name, yaml: "<文本>"} → {valid, errors[], warnings[]}
                                            # GUI 保存即校验。每条 error/warning 为
                                            #  {kind, file, line, column, path, message}（contract §10.4）
POST /api/v1/runs                         body {workflow_name}  → Run；文件无效时 422
                                            #  {error:"workflow_invalid", errors[]}，不启动
GET  /api/v1/runs                          → [Run]
GET  /api/v1/runs/{id}                     → Run + NodeRuns
POST /api/v1/runs/{id}/nodes/{node}/retry  → 重试该节点（耗 retry 预算）
POST /api/v1/runs/{id}/nodes/{node}/skip   → 跳过该节点，下游按边条件重新评估
POST /api/v1/runs/{id}/cancel              → 取消整个 Run
```

凡是接收或返回 workflow 定义的接口都以 **YAML 文本**为载体（`raw_yaml` 字段），不用 JSON 作为一等表示。


---

## 5. 交接协议实现（人工与 workflow 共用一个函数）

```go
// engine/handoff/commit.go
func (h *Handoffer) Commit(ctx context.Context, hid string, req CommitRequest) (*Session, error) {
    // req: {source_epoch, mode: in_place|branch, source_action, native_resume, summary_confirmed}

    // 0. 校验：源会话存在；source_epoch == src.Epoch（否则 409 stale_epoch）；
    //    对话摘要非空但 summary_confirmed=false → 400 summary_unconfirmed

    // 1. 写上下文包：目标 worktree 的 .agentor/handoff.md + 审计副本 .agentor/handoffs/<hid>.md
    //    （见 B.2）

    // 2. 按 mode 分两路建目标会话：
    switch req.Mode {
    case "branch":
        // 2a1. 若有未提交改动 → git add -A && commit "agentor: WIP snapshot <hid>"（B.1）
        // 2a2. 从源分支 HEAD 拉新 worktree（Orchestrator.AddWorktree）
        // 2a3. setup：跑 agentor.yaml 的 setup.script（需已信任）
    case "in_place":
        // 2b1. 先停源 agent：Ctrl-C ×2 → SIGTERM（同 worktree 不允许两个 agent 同时写）
        // 2b2. 源会话 lifecycle → handed_off（只读，冻结评审/合并）
        // 2b3. 新建目标 Session，Dir/Branch 直接复用源 worktree 物理路径（所有权转移）
        //      —— 不再跑 setup（worktree 已存在且已配置好）
    }

    // 3. 启动目标 agent 终端：pty.Spawn(...)
    //    —— 若 req.NativeResume 且目标==源 agent，用 --resume <id> 拉起（B.4）
    // 4. 等终端就绪（§5.2 就绪规则）
    // 5. 注入上下文包：短 prompt + （paste 或 prompt-file）
    // 6. handoff.status=delivered，发 SSE handoff.updated
}
```

**失败回滚表（按 mode 分）**：

| 步骤失败 | branch mode | in_place mode |
|---|---|---|
| WIP 提交失败（pre-commit 拦截 / 缺 git 身份） | handoff=failed，源不动 | 不涉及（不做 WIP） |
| 新 worktree 创建失败 | 删半成品 worktree，handoff=failed，源不动 | 不涉及（复用源 worktree） |
| setup 脚本失败 | 删刚建的 worktree，handoff=failed，源不动 | 不涉及 |
| 源 agent 停止失败 | 不涉及（in_place 才停） | 已停源 agent 但目标起不来 → **决定：源会话保持 handed_off 只读，不自动恢复为 active**。理由：原地接手意味着人已经决定换 agent；自动恢复会让「卡住的旧 agent」复活，与意图相悖。GUI 提示「目标 agent 启动失败，源会话已置为只读，请在新面板里重试或手动归档」。人在 GUI 点「恢复源会话」才回 active。 |
| 目标 agent 启动失败 | 删新 worktree，handoff=failed，源不动 | 见上（handed_off 等人） |
| 注入失败 | 目标会话保留（人可手动粘贴），handoff=delivered 带 warning | 同 |

**in_place 失败后的人工恢复（两张动作表）**：

| 动作 | 引擎行为 |
|---|---|
| **恢复源会话** | 删已建的目标会话记录；handoff 置 `failed`；worktree 所有权挂回源会话；源会话 `handed_off → active`，**epoch +1**（重新启动 agent 属新派活）；源 agent **不自动启动**，由人决定是否重跑。 |
| **重试交接** | 复用同一份 failed handoff 的上下文包（`.agentor/handoffs/<hid>.md`）；先删除失败的目标会话，再新建目标会话；**生成新 handoff id**，并在新 handoff 记录里写 `retry_of: <旧 hid>`。 |

### 5.1 上下文包注入（bracketed paste）

渲染：把 YAML front matter 里勾选的附件（diff_stat / files / result_summary / diff_patch）+ Markdown 正文拼成一段纯文本。

注入序列（标准 bracketed paste）：
```
\x1b[200~<渲染后的文本>\x1b[201~
```
写进目标 PTY master。**人工交接不发回车**（人看一眼再发）；workflow 自动交接时在末尾补 `\r`（contract §4）。

**等终端就绪判定**：轮询目标 PTY 输出最后 N 字节，匹配该 agent 的「就绪提示符」规则（如 claude 的 `>` 输入框出现），超时 30s 则放弃注入但保留会话。就绪规则写在 `state/rules/<agent>.yaml`，与 blocked 规则同文件。

**各 agent 注入方式配置**（agentor.yaml）：
```yaml
agents:
  claude:
    inject: paste          # 默认 bracketed paste
  codex:
    inject: prompt-file    # 写成临时文件，作为 --prompt-file 参数传入（不粘终端）
```

---

## 6. 结果封存（Result sealing）

**触发条件**（contract §3.3 / §11.2）：
1. 人点「提交评审」→ `POST /sessions/{sid}/seal`；
2. agent 进程退出（exited(0)）→ daemon 自动封存；
3. hook 上报 `done` → daemon 自动封存。

**封存内容**：worktree 三源 diff（复用现有 `engine/diff.go`）+ 文件清单 + base/head commit + 内容哈希。**先封存 diff，摘要后补**（见下）。

**内容哈希**：`sha256(diff_text + files + base + head)`，存 `Result.ContentHash`，用于「diff 没变就不重复封存」。

**存储位置**：`<repo>/.agentor/store.json` 里 Result 记录；完整 diff 文本落 `<repo>/.agentor/results/<rid>.diff`。

**superseded 规则**：新 epoch 产生新 Result 封存时，同会话旧的 `pending_review` Result 自动 `status=superseded`（contract §5）。

**与现有 merge 复用**：merge 直接读 Result.Head 对应的分支，跑现有 `engine/diff.go` 的 Merge（冲突自动回滚）；不重写。

### 6.1 结果摘要：由会话里的 agent 撰写（contract §11）

**硬约束：agentor 自己不调用任何模型 API。** 摘要只能由该会话里本机真实运行的 agent 来写；agentor 只负责发请求、读文件、拿不到时降级。

`Result.SummaryStatus`：`pending | agent | fallback | edited`。

流程：
1. **先封存 diff**（diff、文件清单、base/head、内容哈希立即确定，不等摘要），Result 的 `summary_status = pending`。
2. 若 agent 终端在就绪状态（`agent_state=idle` 且就绪规则命中）：删除旧的 `.agentor/result.md`，向终端注入固定请求（bracketed paste + 回车；这是 agentor 发出的固定文本，自动回车）：

   > 请把本次工作的结果摘要写入 `.agentor/result.md`，严格使用以下四个二级标题：「## 做了什么」「## 改了哪些文件」「## 怎么验证」「## 遗留问题」。只写这个文件，不要修改其他文件，不要提交。写完后回复「摘要已写好」。

3. daemon 监视该文件：四段齐全且连续 2 秒不再变化 → 读入 `Result.summary`，`summary_status = agent`。文件存在、连续 2 秒不再变化，但缺段、多段或无法按四个标题切分时，按「agent 撰写但格式不完整」处理：原文照样读入，`summary_status = agent`，并置 `summary_incomplete = true`（结果卡标注「格式不完整」），**不降级**（contract §11.1）。
4. **降级**：超时（默认 90 秒，`agentor.yaml` 的 `summary.timeout` 可配）、agent 已退出、或 agent 不在就绪状态时，不发请求或停止等待，用 diff 统计生成一行（如「改动 3 个文件，+12 −3：auth/login.go、auth/session.go、auth/session_test.go」），`summary_status = fallback`。
5. 注入请求后 agent 若改了 `.agentor/` 以外的文件：这些改动不进入本次 Result（diff 已在第 1 步封存）；GUI 照常显示为「有未提交评审的改动」。

**编辑与降级接口**：
```
PUT  /api/v1/sessions/{sid}/results/{rid}/summary    body {markdown}
                                                     # 人编辑；summary_status=edited；不改 epoch
POST /api/v1/sessions/{sid}/results/{rid}/summary/fallback
                                                     # 不等了，立即用 diff 统计降级
```

**hook done 携带摘要**：hook 上报 `done` 时可带 `summary` 字段；有则直接采用（`summary_status=agent`），不再注入请求。

**SSE**：`result.updated` 在 `summary_status` 变化时也要推送。

**workflow 节点完成**：同样走这套流程（hook done 或 exited(0) 触发）。

---

## 7. 派活编号（epoch）与竞态

**带 epoch 的请求**：`review`、`send-back`、`merge`、`pr`、`handoff.commit`。服务端校验 `body.epoch == session.Epoch`，不等则：
```json
409 {"error":"stale_epoch","message":"该结果已过期（已重新派活）","current":3}
```

**竞态分析**：
- 合并请求进行中又重跑：merge 在 server 端加 session 级互斥锁（merge 开始时标记 `merging=true`，拒绝同时 start）。重跑必须等 merge 完成或失败回滚。
- send-back 与 agent 同时输出：send-back 写 PTY 是顺序写，不会冲突；但 epoch 必须对得上，否则旧批注打回了新派活。
- 两个客户端同时 review 同一 Result：第二个拿到 stale_epoch（因为第一个 review 后 review_state 变了），提示刷新。

**review_state 转换规则（approved/merged 不是终态）**：
- `merged` 或 `approved` 状态下重跑：review_state 回到 `none`，旧 Result 自动置 `superseded`；worktree/分支**到归档时才删除**（不是 merged 就删）。合并后重跑产生的新 diff 照常相对 main 计算，只包含新改动。
- `approved` 且已开 PR（`pr_url != ""`）时重跑：**允许**，但 GUI 需内联确认；`pr_url` 保留在会话上继续跟踪；review_state 回到 `none`。
- 远端 PR 被人合并（`gh pr view` 检测到 merged）：daemon 把会话 review_state 推进到 `merged`——在 GitHub 上合并也是人的决定，不是自动落地。

---

## 8. 状态检测（`engine/state`）

### 8.1 启发式算法

- **输出活跃度窗口**：daemon 从 PTY 环形缓冲读最近 3s 输出，字节数 > 阈值 → `working`；连续 10s 无输出 → `idle`（需屏幕规则二次确认不是 blocked）。
- **屏幕快照来源**：**daemon 端不跑完整 vt 模拟器**——MyGo 自带 ghostty-vt 在 GUI 侧，daemon 拿不到。daemon 端只做「原始字节流尾部 + OSC 序列提取」：
  - 从 ringbuf 尾部取最后 2KB 原始字节；
  - 用极简 OSC 解析器（~50 行 Go，提取 `\x1b]0;...` title 与 `\x1b]9;...` progress）；
  - **不**尝试还原整屏 grid（那是终端模拟器的活，~万行代码，MVP 不引）。
- **纯 Go vt 库可选**：若后续要精确屏幕匹配，可评估 `golang.org/x/term`（太弱）或手写 OSC/CSI 提取。**不引入完整 vt 库**——成本与收益不匹配。

### 8.2 规则文件（借鉴 herdr manifest，YAML 格式，contract §8.1）

`<repo>/.agentor/rules/claude.yaml`：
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
正则一律单引号或块标量（YAML 单引号内反斜杠无转义含义，正则原样书写）。规则从严：匹配不上 fallback 成 `idle`（对标 herdr），并在 explain 里标 `default_idle_fallback`。

### 8.3 hook 协议

daemon 开本地 HTTP 端点 `POST /api/v1/hook`，给 agent 子进程注入环境变量：
```
AGENTOR_HOOK_URL=http://127.0.0.1:<port>/api/v1/hook
AGENTOR_SESSION_ID=s-91c2
AGENTOR_EPOCH=3
```
agent 侧（通过 agentor.yaml 配置的 wrapper，或 agent 自己的 hook 机制）POST：
```json
{"session_id":"s-91c2","epoch":3,"state":"blocked","detail":"需要写权限"}
{"session_id":"s-91c2","epoch":3,"event":"done","summary":"..."}
```
**hook 只能上报 state 与 done，不能触发交接/merge/review**（D6：发起权永远在人）。

**epoch 校验**：hook 消息里的 `epoch` 与会话当前 epoch 不一致时**整条丢弃**（防止旧派活的 hook 覆盖新派活状态）；丢弃次数记入会话的 `state_reason` 历史，explain 接口可查到（`dropped_hook_count`）。

### 8.4 explain 接口

`GET /api/v1/sessions/{sid}/explain` 返回：
```json
{"state":"blocked","source":"hook","rule":null,"detail":"需要写权限","at":"..."}
```
启发式来源则返回命中的 manifest 规则名与尾部快照片段。

### 8.5 herdr 适配器边界

herdr 只作为**可选的 state 增强源**：若检测到本机 herdr server 在跑，daemon 可以 `agent.explain` 借它的成熟 manifest 结果，覆盖自己的启发式。**终端托管、worktree、交接全不经过 herdr**（已查实 herdr socket 不暴露 PTY 字节流）。

### 8.6 blocked 通知限频（contract §12）

- 同一会话 **30 秒内最多提醒一次**（Toast 与系统通知都受限）；`agentor.yaml` 的 `notify.blocked_cooldown` 可配，`0` 表示不限频。
- 计时按「进入 blocked」的**边沿**计算：会话从 blocked 变为其他状态后，再次进入 blocked 时**重新计时**——状态真的变化过就会立即再提醒一次。
- 限频只作用于通知；左栏状态显示始终实时，不受影响。
- 限频在 daemon 侧实现：SSE `session.agent_state` 事件带 `notify: true|false`，所有客户端行为一致。
- 单测要点：mock 状态序列 working→blocked（notify=true）→working→blocked（冷却期内 notify=false）→working→blocked（冷却已过 notify=true）。

---

## 9. workflow（后续阶段，单独一章）

### 9.1 数据模型（对齐 contract §10.2）

一个 workflow = 一个自包含 YAML 文件 `<repo>/.agentor/workflows/<name>.yaml`（也接受 `.yml`）；`<name>` 取文件名，文件内不再写 `name`。

```go
type Workflow struct {        // 从 <name>.yaml 解析
    Schema       string         // "agentor.workflow/v1"（必填）
    Name         string         // 文件名推导，不在文件里
    Title        string         // 可选，仅显示
    Description  string         // 可选
    Defaults     Defaults      // base / retry 默认值，节点未写时继承
    Nodes        map[string]Node
    Edges        []Edge
}
type Defaults struct {
    Base  string
    Retry RetryConfig
}
type Node struct {
    Agent string            // 必填，已注册 agent 名
    Base  string            // main | upstream
    Gate  bool              // 默认 false
    Retry *RetryConfig
    Pack  string            // 必填，内联上下文包模板（Markdown 五段）
}
type RetryConfig struct { Max int; Timeout time.Duration }
type Edge struct {
    From, To string
    Trigger string          // on_approved | on_completed | manual
}
type Run struct {            // 一次执行实例
    ID string                // run-<hash>
    WorkflowName string
    NodeRuns []NodeRun
    Status string           // running|done|suspended|failed|cancelled
}
type NodeRun struct {
    NodeID string
    SessionID string
    Status string            // pending|ready|running|waiting_gate|done|suspended|failed|cancelled
    HandoffID string
    RetriesUsed int
}
```

**校验器规则（启动 Run 前跑）**：
- 节点 `gate=true` 时，其所有出边 `trigger` 强制等价于 `on_approved`；`gate=true` + 出边 `on_completed` → 拒绝加载。
- `base="upstream"` + 出边 `trigger="on_completed"` → 警告（语义可能误导）。
- 模板变量未填充 → 拒绝启动（§9.4）。

**边上交接一律分支接手**：workflow 边触发的 handoff 强制 `mode=branch`（不做 in_place——workflow 是自动编排，原地接手会让源会话 handed_off，破坏图的继续流转）。若调用方显式传 `mode=in_place`，commit 返回 `409 node_session_in_place_forbidden`。

**节点会话归属**：分支接手产生的新会话**不属于这次 Run**（它是独立 worktree/分支）；NodeRun 仍然盯它启动时那个源会话，Result/评审完成后推进到下游。

### 9.2 完整 YAML 示例

文件 `<repo>/.agentor/workflows/login-flow.yaml`：

```yaml
schema: agentor.workflow/v1
title: 登录模块修复流水线
description: |
  修复登录超时问题。先由 claude 做方案，人评审后交 codex 实现，
  实现再经人评审，最后由 claude 跑测试。
defaults:
  base: main
  retry:
    max: 1
    timeout: 30m
nodes:
  plan:
    agent: claude
    base: main
    gate: false
    pack: |
      ## 目标
      修复登录接口在高并发下超时的问题。
      ## 已完成
      已复现，定位到连接池耗尽。
      ## 剩余
      给出修复方案。
      ## 注意事项
      不要动用户表结构。
      ## 对话摘要（可选）
      无。
  impl:
    agent: codex
    base: upstream
    gate: true
    retry:
      max: 2
      timeout: 45m
    pack: |
      ## 目标
      按上游方案实现修复。
      上游方案摘要：{{ upstream.plan.result.summary }}
      上游分支：{{ upstream.plan.branch }}
      ## 已完成
      {{ upstream.plan.result.summary }}
      ## 剩余
      写代码 + 补单测。
      ## 注意事项
      遵循仓库现有错误处理风格。
      ## 对话摘要（可选）
      无。
  review-code:
    agent: claude
    base: upstream
    gate: false
    pack: |
      ## 目标
      审一遍 codex 的改动并跑测试。
      改动文件：{{ upstream.impl.result.files }}
      ## 已完成
      无。
      ## 剩余
      跑测试，必要时打回。
      ## 注意事项
      测试在 tests/login/ 下。
      ## 对话摘要（可选）
      无。
  ship:
    agent: claude
    base: upstream
    gate: false
    pack: |
      ## 目标
      收尾合并。
      ## 已完成
      {{ upstream.review-code.result.summary }}
      ## 剩余
      确认 CI 绿。
      ## 注意事项
      无。
      ## 对话摘要（可选）
      无。
edges:
  - from: plan
    to: impl
    trigger: on_completed
  - from: impl
    to: review-code
    trigger: on_approved
  - from: review-code
    to: ship
    trigger: manual
```

覆盖要求自查：4 节点；跨 agent（claude→codex→claude）；三种触发 `on_completed`/`on_approved`/`manual` 各一；`impl` 节点 `gate: true`；`defaults` 与 per-node `retry`；内联 `pack` 用 `|` 块标量写五段；模板变量 `upstream.plan.result.summary`/`upstream.plan.branch`/`upstream.impl.result.files`。已用 PyYAML 解析通过（合法 YAML），且无锚点/别名/合并键。注意：`plan → impl` 是 `on_completed` 边而 `impl` 是 `base: upstream`，校验时会给出 `upstream_on_completed` **警告**（不阻断）——这是有意保留的，用来演示警告；对应 README M5 验收。

### 9.3 解析与校验（三类文件共用，contract §8.2 / §10.4）

**config / rules / workflow 三类 YAML 文件共用同一解析器与规则**：强类型解码、未知字段报错、布尔只接受 true/false、字符串字段必须是字符串、禁用锚点/别名/合并键、单文档、重复键报错、256 KB 上限、报「文件名:行:列」+ 字段路径。顶层错误码分别为 `config_invalid` / `rules_invalid` / `workflow_invalid`，`kind` 共用；同名的 `.yaml` 与 `.yml` 并存时按文件类型报错：配置报 `duplicate_config`，规则报 `duplicate_rules`，workflow 报 `duplicate_workflow_name`。三份 JSON Schema 随仓库发布。

**库**：`go.yaml.in/yaml/v3`（见 §12 依赖表）。workflow 解析流程：

1. 用 `dec := yaml.NewDecoder(r); dec.KnownFields(true)` 开启严格模式后解码到结构体——未知字段直接报错。
2. 同时拿一份 `yaml.Node` 树遍历：
   - 拒绝锚点：遍历中若 `n.Anchor != ""` → 报 `yaml_alias_forbidden`；
   - 拒绝别名：`n.Kind == yaml.AliasNode` → 报错（`yaml_alias_forbidden`）；
   - 拒绝合并键：mapping 的 key 文本是 `<<` → 报 `yaml_alias_forbidden`；
   - 重复键：yaml.v3 默认对重复键报错；
   - 多文档：Decoder 读完第一个后 `Decode` 返回 io.EOF 即合法，读到第二个文档报错；
   - 大小上限：读前检查 `len(bytes) > 256*1024` → 报 `file_too_large`。
   - schema：顶层 `schema` 必须是 daemon 认识的值（目前只有 `agentor.workflow/v1`），否则报 `unsupported_schema`，不再继续解析其余字段。
   - 同名冲突：daemon 扫描 `.agentor/workflows/` 时按文件名（去掉扩展名）去重，同时存在 `<name>.yaml` 与 `<name>.yml` 时两者都标为无效并报 `duplicate_workflow_name`；`GET /api/v1/workflows` 的列表里返回这条错误，不挑其中一个。
   - 以上错误码都是 contract §10.4 定义的错误 `kind`，顶层 `error` 统一为 `workflow_invalid`。
3. **强类型解码到结构体**，不解到 `map[string]any`；但**不能只靠解码本身拦截隐式类型**，必须在解码前对 `yaml.Node` 做显式类型检查（组织者复核修正）：
   - 已核实 `go.yaml.in/yaml/v3` 的行为：YAML 1.1 风格的 `yes`/`no`/`on`/`off` 在解码到 Go `bool` 字段时会**成功**转成布尔（库 README「Compatibility」一节明确说明），不会报错；任意标量（如 `123`、`true`）解码到 `string` 字段也会被直接转成字符串。
   - 因此布尔字段（`gate`）：要求 `n.Kind == ScalarNode` 且 `n.Value` 严格等于 `true` 或 `false`，否则报 kind `invalid_bool`（「只接受 true/false」）；`gate: no`、`gate: yes`、`gate: on` 一律拒绝。
   - 字符串字段（`agent`、`base`、`trigger`、节点 id、`pack` 等）：要求 `n.ShortTag() == "!!str"`，否则报 kind `expected_string`。这样 `agent: no`（被解析为 `!!bool`）、`agent: 123`（`!!int`）都会报错，而不是静默变成字符串。`pack` 额外要求是块标量（`n.Style` 含 `LiteralStyle` 或 `FoldedStyle`）或普通字符串。
   - 整数字段（`retry.max`）：要求 `!!int` 且非负；时长字段（`timeout`）：要求 `!!str` 并能被 `time.ParseDuration` 解析。
   - 这些检查在一次 Node 树遍历里完成，与第 2 步合并，错误统一带行列号。
4. **行列号**：所有校验错误从 `yaml.Node.Line` / `Column` 取位置，错误体带 `文件:行:列` + 字段路径（如 `nodes.impl.retry.max`）。
5. **JSON Schema**：发布 `agentor.workflow.v1.schema.json`，随仓库分发；文件首行可写 `# yaml-language-server: $schema=...` 供编辑器补全。

**保存即校验**：daemon 提供 `POST /api/v1/workflows/validate`（body 为 YAML 文本），返回错误列表；GUI 保存时先调它再落盘。

**P2 受控表单回写 YAML**：基于 `yaml.Node` API 做局部改写——只替换目标节点的子树，保留其他节点的 `HeadComment`/`LineComment`/`FootComment` 与键顺序。已知限制：重新序列化后空行和部分注释位置可能漂移；块标量 `|` 的风格需显式保持（解码时记下 `Style: LiteralStyle`，编码时还原）。

### 9.4 执行器

- 调度循环：2s tick，扫描 Run 里 `pending` 的 NodeRun；其所有上游 Edge 的 From 节点状态满足边的 trigger → 本节点 `ready` → 触发 handoff（`Initiator={kind:"workflow",run_id,edge_id}`，`mode=branch`，复用 §5）。
- 边触发条件求值：
  - `on_completed`：上游 NodeRun `done`（无需人评审）；
  - `on_approved`：上游 Result `approved`（gate=true 节点出边的强制形式）；
  - `manual`：人在 GUI 点「放行」才继续。
- gate：`gate=true` 的节点 done 后，NodeRun 停在 `waiting_gate`，人在 GUI 批准结果才放行下游。
- 失败重试：节点失败时按 `retry={max,timeout}` 在**同一 session 内**重试（epoch+1，复用同一 worktree）；超时未结束算一次失败。
- 重试用尽 → NodeRun 置 `failed`，**整个 Run 置 `suspended` 挂起等人**（不级联中止，也不自动绕过）。GUI 给人三个选项：重试该节点 / 跳过该节点（下游按边条件重新评估）/ 中止整个 Run。
- 取消：Run 带 `cancel()`，取消时逐个 stop 活跃会话，Run 置 `cancelled`。
- 并发上限：默认 3 个并行 NodeRun，可配。
- 持久化：Run/NodeRun 落 store.json；daemon 重启后 Run 标 `unknown`，人决定续跑或放弃。

### 9.5 模板变量（MVP 集）

语法 `{{ upstream.<node_id>.<field> }}`，MVP 字段：`result.summary`、`result.stat`、`result.files`、`branch`、`session_id`。只能引用**直接上游**节点；引用不存在的节点、非直接上游或未知字段，在发起运行前校验报错。变量只做文本替换，不支持表达式/函数/条件。

---

## 10. CLI（agentorctl）改动

```
agentorctl sessions list                       # 等价旧 list，新字段
agentorctl sessions attach <sid>                # 终端里直连 WS，成为一等客户端
agentorctl results <sid>                        # 列结果
agentorctl review <rid> approve -n "LGTM"
agentorctl merge <sid>
agentorctl handoff create <sid> --to codex     # 人用的交接（M4，见下）
agentorctl handoff commit <h-id>
agentorctl workflow run <name>                 # 触发 workflow
```

**`agentorctl handoff`（M4，D6：与 GUI 交接面板等价，参数一一对应）**：

```
agentorctl handoff create <sid> \
  --to <agent> \
  --mode in_place|branch \
  [--base main|source]                # 仅 branch 模式
  [--keep-source]                       # 仅 branch 模式（源会话继续跑）
  [--pack <file>]                       # 不带则打开 $EDITOR 编辑草稿
  [--native-resume]                     # 同种 agent 原生续接
  [--summary-confirmed]                 # 确认对话摘要
  [--no-diff-stat] [--no-files]         # 取消附件勾选
```

两道防线（**不是安全边界，是 UX 防线**）：
- **必须 TTY**：stdin 不是交互式终端时拒绝并提示「请在自己的终端里运行」。
- **commit 前预览 + y 确认**：打印上下文包全文与目标配置，要求输入 `y` 才提交；**不提供 `--yes`**。
- **不在 agent 终端里执行**：检测到环境变量 `AGENTOR_SESSION_ID` 已注入（即人正坐在 agent PTY 里）时拒绝，提示「交接只能由人在自己的终端里发起」。这是可接受的代价（人在 agent 终端里手动敲也会被拒），不是安全边界。

`attach` 用同样的 WSConn 包到一个标准输入/输出循环里，在终端里就是个真终端。

---

## 11. 测试策略

| 层 | 内容 | CI 可跑 |
|---|---|---|
| 单测 | handoff 事务回滚、epoch 校验、superseded 规则、状态机迁移、diff 复用 | ✅ |
| PTY 集成测 | 起一个真 PTY 跑 `cat`，验证 WS 双向帧、resize、attach 回放 | ✅（darwin/linux CI） |
| hook 测试 | 起 mock HTTP server，POST 状态，验证 state 更新 | ✅ |
| E2E | demo agent（blocked/idle/exit 三态）→ seal → review → merge 全链路 | ✅ |
| GUI 截图测 | 不进 CI，本地手动 | ❌ |

---

## 12. 新增依赖清单

| 依赖 | 许可证 | 用途 | 纯 Go | 链接 |
|---|---|---|---|---|
| `github.com/creack/pty` | MIT | PTY 会话（Spawn/Resize/Wait） | ✅（syscall 封装） | https://github.com/creack/pty |
| `github.com/coder/websocket`（原 nhooyr.io） | ISC | GUI↔daemon PTY 双向流 | ✅ | https://pkg.go.dev/github.com/coder/websocket |
| `go.yaml.in/yaml/v3`（yaml 官方组织，原 go-yaml/yaml 继任） | MIT + Apache-2.0 | 解析 config / rules / workflow 三类 YAML（严格模式 KnownFields、Node API 行列号、锚点/别名检测、注释保留回写） | ✅ | https://github.com/yaml/go-yaml |
| （不引）SQLite | — | 持久化选 JSON 文件 | — | 见 §1.3 |
| （不引）完整 vt 库 | — | daemon 状态检测只做 OSC 提取 | — | 见 §8.1 |

**YAML 库选型证据**：
- `gopkg.in/yaml.v3`（go-yaml/yaml）2025-04 已被作者归档、unmaintained，**不用**。
- 继任者 `go.yaml.in/yaml/v3`（v3.0.5，2026-07-26）API 与 yaml.v3 完全一致，Node API 完整（`Node.Line/Column/Anchor/Kind/HeadComment/LineComment/FootComment`、`AliasNode` 常量、`Decoder.KnownFields(true)`），满足三类文件的严格解析需求；v4（v4.0.0-rc.6）还在 RC，等正式发布再评估升级。
- 备选 `github.com/goccy/go-yaml`（MIT，2.2k star）AST 能力更强，但 API 与旧 yaml.v3 不兼容、学习成本高；MVP 阶段不引入。

**总计新增 3 个纯 Go 依赖**（creack/pty、coder/websocket、go.yaml.in/yaml/v3），均为宽松许可证，不影响 MIT 分发。

---

## 13. 工作量估计

| 模块 | 工作量 | 依据 |
|---|---|---|
| pty 托管 + WS + ringbuf | 1 周 | creack/pty + coder/websocket 都成熟；attach 回放细节需联调【估算】 |
| session 状态机 + store JSON | 3 天 | 现有 engine 已 worktree/评审/合并，主要是重命名与拆分【估算】 |
| handoff 事务 + bracketed paste 注入 | 1 周 | 事务回滚与就绪判定是难点【估算】 |
| Result/Review/Comment/send-back | 3 天 | 复用现有 diff/review【有实测依据】 |
| 状态检测（启发式 + hook + rules） | 1 周 | OSC 提取是新代码，blocked 规则要对着 claude/codex 实测调【估算】 |
| GUI 终端嵌入（terminal.Conn 接 WS） | 3 天 | MyGo terminal API 已实测【有实测依据】 |
| CLI attach | 2 天 | 复用 WSConn【估算】 |
| CLI handoff（M4） | 2 天 | 参数与 GUI 面板对齐 + TTY/预览/环境变量防线【估算】 |
| workflow（后续阶段） | 1.5 周 | 复用 handoff，主要是调度循环【估算】 |
| **MVP 合计（不含 workflow）** | **~5 周** | |

---

## 附录 A：偏离 contract 记录

无遗留偏离。术语、实体、状态机、API 路径、epoch 语义、上下文包格式全部沿用 `00-contract.md`。

> 历史：`handed_off` 原本在 B.3 标注为「contract §3.1 生命周期枚举外的新值」，现已被 contract §3.1 更新采纳，不再算偏离。

## 附录 C：待定问题

无遗留待定。

> 已拍板（contract §8）：`agentor.yaml`、`rules/*.yaml`、`workflows/*.yaml` 统一 YAML，共用严格解析器；依赖表不再保留 BurntSushi/toml。

---

## 附录 B：跨 agent 交接（contract §6a 落地）

> 本章对应 contract §6a：交接必须支持任意已注册 agent 之间（Claude Code ⇄ Codex、OpenCode ⇄ 任意、同种 agent）。

### B.1 交接传递的内容：代码状态 + 上下文包

**必需两样**（contract §6a.1）：代码状态 + 上下文包；原生对话续接仅同种 agent 可选。

**未提交改动的处理（分支接手 mode=branch）**：
1. daemon 在源 worktree 跑 `git status --porcelain`；
2. 有未提交改动 → `git add -A && git commit -m "agentor: WIP snapshot before handoff <h-id>"`，作为**交接快照提交**挂在源分支上；
3. 新 worktree 从「源分支 HEAD」拉（即快照提交之上），未提交改动由此完整带过去；
4. 失败处理：
   - `git commit` 失败（如 pre-commit hook 拦截、git user.name/email 未配置）→ 事务中止，handoff=failed，源会话不动，GUI 提示「WIP 提交失败，请手动提交后重试」；
   - 无改动 → 跳过快照，直接从源分支 HEAD 拉新 worktree。

**原地接手 mode=in_place**（默认）：不做 WIP 提交，工作区原样保留给新 agent——这正是 contract §6a.3 选它做默认的原因（避免 WIP 提交污染分支历史）。

### B.2 上下文包交付（文件 + 短 prompt 双写）

按 contract §6a.2 推荐「两者都做」：
1. daemon 把上下文包（§6a.4 的五段：目标/已完成/剩余/注意事项/对话摘要可选）写入**目标 worktree 的 `.agentor/handoff.md`**；
2. 同时保留**审计副本**在 `<repo>/.agentor/handoffs/<h-id>.md`（不随 worktree 删）；
3. 目标 worktree 的 `.git/info/exclude` 追加一行 `.agentor/`（daemon 创建 worktree 时自动加），防止 `.agentor/` 被误 `git add` 进提交、误合并到 main；
4. 向目标 agent 终端注入一段**短 prompt**（≤200 字）：
   ```
   这是一次交接。核心目标：<一句话>。
   请先阅读 .agentor/handoff.md 了解完整背景与验收标准，然后开始。
   ```
5. 注入方式（agentor.yaml per-agent 配置）：
   - `inject = "paste"`（默认）：bracketed paste（§5.1），所有 agent 通用；
   - `inject = "prompt-file"`：把短 prompt 写成临时文件，作为 agent 的 `--prompt-file` 参数传入（不粘终端输入框，适合长 prompt 或对粘贴敏感的 TUI）。

### B.3 原地接手的数据模型裁决

**采纳 contract 推荐：新建会话复用 worktree，源会话标记 `handed_off` 只读。**

理由：
- 保持「交接 = 源会话节点 → 目标会话节点」的统一图模型（contract §2），树结构不变；
- 源会话可审计（回看旧 agent 干了什么、旧评审记录），只是只读、不能再起 agent；
- 评审/合并职责**转移给目标会话**：源会话尚未裁决的 `pending_review` 结果置为 `superseded`，已裁决的历史结果保留只读（与 01-product.md §3.8.4 一致）；
- epoch 从目标会话重新计数为 1，但 handoff 记录里保留 `source_epoch` 用于审计。

裁决要点：
| 问题 | 决定 |
|---|---|
| worktree 所有权 | 从源 Session.Dir 改挂到新 Session.Dir（同一物理目录，store 里 Session.WorktreePath 转移） |
| 评审跟谁 | 新会话（源会话冻结只读） |
| 合并跟谁 | 新会话 |
| epoch | 新会话 epoch=1；源会话 epoch 冻结；handoff 记录 source_epoch |
| 源会话状态 | `lifecycle=archived` 之外的新值 `handed_off`（contract §3.1 扩展：active→handed_off，只读、可回放终端、不可 start） |

> `handed_off` 已被 contract §3.1 更新采纳，作为 active 之外的只读终态（区别于「人主动归档」archived）。

### B.4 原生续接（仅同种 agent，可选增强）

需要源 agent 的 session id。获取优先级：
1. **hook 上报**：agent 通过 `AGENTOR_HOOK_URL` POST `{"type":"session_id","value":"..."}` 上报；
2. **读 agent 本地会话目录**（配置声明）：
   - **claude**（用户本机实测 2.1.296）：`~/.claude/projects/<路径编码>/` 下的 `.jsonl` 文件，文件名即 session id；续接命令 `claude --resume <session-id>` 或 `claude --continue`（继续最近一个）。
     来源：用户实测；官方文档 https://docs.anthropic.com/en/docs/claude-code （resume/continue 子命令）。
   - **codex**：`codex resume`（交互式 picker）、`codex --resume <id>`、非交互 `codex exec resume <id>`；transcripts 存为 `.jsonl`。
     来源：https://developers.openai.com/codex/cli/features （resume 一节）。
   - **opencode**：`opencode --continue`（最近一个）、`opencode --session <id>`、`--fork` 分叉。
     来源：https://opencode.ai/docs/cli/ 。
3. 都拿不到 → GUI「原生续接」开关置灰（contract §6a.5）。

**配置示例**（agentor.yaml）：
```yaml
agents:
  claude:
    resume: claude --resume {{.SessionRef}}
    session_dir: ~/.claude/projects/{{.ProjectSlug}}
    session_glob: "*.jsonl"
```

### B.5 agent 可用性探测（`GET /api/v1/agents` 扩展）

返回字段：
```json
{
  "name": "claude",
  "available": true,
  "reason": "",
  "installed": true,
  "logged_in": true,
  "version": "2.1.296",
  "supports_native_resume": true
}
```

探测逻辑：
| 维度 | 方法 | 依据 |
|---|---|---|
| installed | `exec.LookPath(name)` + 跑 `--version` | 通用 |
| version | `--version` 输出解析 | 通用 |
| logged_in | per-agent 约定：claude 查 `~/.claude/.credentials.json` 存在；codex 查 `~/.codex/auth.json`；opencode 查 `~/.config/opencode/auth.json`。拿不准的标「估算」，失败时退化为 `logged_in: unknown`，GUI 允许「仍然尝试」 | contract §6a.5 |
| supports_native_resume | agent 配置里声明了 `resume` 模板 | 配置驱动 |

### B.6 验证方案（三步）

**第一步：假 agent 协议验证（可进 CI）**
- 把 `engine/scripts/demo-agent.sh` 升级为 PTY 版，环境变量与 §3.4 统一：
  - `AGENTOR_DEMO_IDENTITY=A|B`（两种身份徽标颜色）
  - `AGENTOR_DEMO_MODE=working|idle|blocked|exit`
  - 启动后读 `.agentor/handoff.md` 并回显前 5 行（模拟「目标 agent 读上下文包」）
- 步骤：起两个 demo 会话（A、B）→ A 完成改动 → GUI 发起交接 A→B（原地 + 分支两种 mode）→ 验证：B 终端里出现注入的短 prompt + 回显 handoff.md、A 会话变 handed_off 只读、B 产生 Result → 评审 → 合并。
- 验收：交接事务七步无报错；未提交改动在 branch mode 下被 WIP 提交带走；.agentor/ 不出现在 `git status`。

**第二步：claude → claude 原生续接**
- 步骤：claude 会话 A 聊几轮 → 交接面板选 target_agent=claude、开「原生续接」→ daemon 从 `~/.claude/projects/` 找到 A 的 session id → 新会话用 `claude --resume <id>` 起。
- 验收：新会话里能看到旧对话历史（claude TUI 顶部显示历史消息）；上下文包也已注入。

**第三步：claude ⇄ codex（用户装并登录 codex 后）**
- 前置：用户 `npm i -g @openai/codex` 并登录。
- 步骤：claude 会话 → 交接给 codex（mode=in_place）→ codex 在同一 worktree 接上，读 handoff.md，继续改 → 封存 Result → 人评审 → 合并；反向 codex→claude 再跑一次。
- 验收：跨 agent 无「原生续接」开关（不同 agent 不兼容），只靠代码状态 + 上下文包；codex TUI 在 PTY 里可交互。

opencode 同理，作为可选验证。

**CLI handoff（M4）验证**：在真终端里跑 `agentorctl handoff create <sid> --to <agent> --mode branch` → 确认打开 `$EDITOR` 编辑上下文包 → 退出编辑器后打印预览、要求 y 确认 → commit 成功；在 agent PTY 里（有 `AGENTOR_SESSION_ID`）跑同一命令 → 确认被拒。验收：非 TTY 输入（管道）也被拒。

