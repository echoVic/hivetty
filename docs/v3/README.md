# agentor v3 规格总览

> 版本：v3.0。日期：2026-10-13。状态：已定稿，待开工；本轮只写文档，未改代码。
> 本目录是 agentor 新形态的完整产品与技术规格。阅读顺序：本文 → `00-contract.md` → `01-product.md` → `02-engine-api.md`。

| 文件 | 内容 | 谁以它为准 |
|---|---|---|
| `00-contract.md` | 共享约定：已拍板决策、术语、实体、三个状态机、上下文包格式、派活编号、交接协议、跨 agent 交接（§6a）、API 命名、`agentor.yaml` 与规则文件 | 两份子规格都必须沿用；冲突时以它为准 |
| `01-product.md` | 产品规格：设计原则、信息架构与「信息只出现一次」分配表、各界面线框与状态、交互流程、跨 agent 交接面板、workflow 产品设计、快捷键、不做清单 | GUI 实现 |
| `02-engine-api.md` | 引擎与 API 规格：架构与包结构、PTY 托管与 WebSocket、模型迁移与旧 API 兼容、完整 API、交接事务、结果封存、派活编号、状态检测、workflow 执行器、CLI、测试、依赖 | daemon / engine / client / CLI 实现 |
| 本文 | 一页结论、分阶段路线图与验收标准、风险与待定问题汇总 | 排期与验收 |

背景与依据：`docs/competitive-analysis.md`（竞品分析与 §7–§9 决策推导）、`docs/competitive/drafts/`（各竞品一手资料、PTY 可行性、运行时选型）。

---

## 1. 一页结论

**agentor v3 = 本机多 agent 并行工作台：每个会话是一个 git worktree + 一个在可交互终端里运行的真实 agent；人可以把会话交接给另一个 agent（含跨 agent，如 Claude Code ⇄ Codex）；所有结果必须经过人的 diff 评审才能合并。**

和 v2（任务卡 + 一次性 `claude -p` + 只读输出）相比的根本变化：

| | v2（当前代码） | v3 |
|---|---|---|
| 核心实体 | task（一次性运行） | session（worktree + 长驻 agent 终端 + 评审状态） |
| 和 agent 的交互 | 一次性 prompt，看只读输出 | daemon 托管 PTY，GUI 嵌入可交互终端，随时追问、接管 |
| 关窗后 | — | 会话由 daemon 持有，GUI/CLI 随时重新 attach |
| 评审 | 看 diff → 通过/打回 → 合并（终点） | 封存结果 → 行内批注回传 agent → 多轮 → 通过 → 合并或开 PR（回路） |
| 交接 | 无 | 人发起的完全交接，支持跨 agent；原地接手 / 分支接手 |
| 自动化 | 无 | 仅人事先定义的 workflow（后续阶段），可配置人工评审闸 |
| 防过期 | 无 | 派活编号 epoch，过期写入一律 409 |

**已拍板的决策**（详见 `00-contract.md` §0）：
- 交接的发起权永远在人，agent 不能自主交接；唯一的自动交接是人事先定义的 workflow；交回的结果一律走 diff 评审，人批准才合并。
- 主交互：daemon 托管 PTY，agent 原生界面嵌入 GUI 可交互终端，不做聊天界面。
- MVP 一个 daemon 管一个 repo。
- 状态检测：终端输出启发式打底，hook 上报增强；herdr 只作可选状态适配器，终端托管自己做。
- 合并：本地合并回 main 为主；检测到 `gh` 时提供开 PR（开 PR 后评审状态保持 approved，PR 合并后才变 merged）。
- 交接 MVP：人发起的完全交接 + 评审回流；结构化上下文包、自动附 diff、派活编号；支持跨 agent。

---

## 2. 关键设计取舍速查

| 问题 | 结论 | 出处 |
|---|---|---|
| 跨 agent 交接传什么 | 代码状态 + 上下文包（目标 / 已完成 / 剩余 / 注意事项，自动附 diff 统计与文件清单；对话摘要可选、须人确认）。原生对话续接仅限同种 agent，作为增强 | contract §6a.1 |
| 上下文包怎么交给 agent | 两者都做：完整内容写入 `.agentor/handoff.md`（另存审计副本），再向终端注入一段短 prompt 让 agent 先读该文件；默认不自动回车 | contract §6a.2 |
| 接手方式 | 默认**原地接手**：源 agent 停止，新会话复用同一 worktree，源会话变为 `handed_off` 只读；可选**分支接手**：未提交改动先做 WIP 快照提交，再从源分支开新 worktree，源会话可继续运行 | contract §6a.3；引擎 §5、附录 B |
| 原地接手失败怎么办 | 源会话保持 `handed_off`，不自动复活旧 agent；人可选「重试交接」（复用上下文包、新建目标会话）或「恢复源会话」（删除失败的目标会话、worktree 挂回、源会话回到 active，epoch +1，不自动启动 agent） | 引擎 §5；产品 §3.8.4 |
| 合并或通过之后还能继续吗 | 能。`approved` / `merged` 都不是终态：重跑后评审状态回到 none、旧结果作废，新一轮 diff 只含新改动；已开 PR 时重跑需确认，PR 链接继续跟踪 | contract §3.3；引擎 §7 |
| 目标 agent 选择 | 列出全部已注册 agent，未安装 / 未登录置灰并写明原因；未登录可点「仍然尝试」 | 产品 §3.8.3；引擎附录 B.5 |
| 任务图 | 人工交接关系用左栏缩进树表达，不设独立视图；workflow 运行的 DAG 用独立「运行」视图（后续阶段） | 产品 §3.7 |
| workflow 定义 | 单个 YAML 文件 `.agentor/workflows/<name>.yaml`（也接受 `.yml`），节点上下文包模板用 `pack: |` 块标量内联，严格解析；编辑器 MVP 只做「文件 + 只读图 + 保存即校验」；workflow 节点会话不允许原地接手 | 产品 §5；引擎 §9；contract §10 |
| workflow 失败 | 节点按人设的次数与超时在同一会话内重试，用尽后整个运行挂起等人（重试 / 跳过 / 中止） | 产品 §5.3；引擎 §9.3 |
| 持久化 | JSON 文件 + 原子写，不引 SQLite | 引擎 §1.3 |
| daemon 重启 | PTY 进程会随 daemon 退出，不做假恢复；重启后会话标为 unknown，支持续接的 agent 用其续接命令重新拉起 | 引擎 §2.4 |
| 新增依赖 | 3 个纯 Go 库：`creack/pty`（MIT）、`coder/websocket`（ISC）、`go.yaml.in/yaml/v3`（MIT + Apache-2.0，YAML 官方组织维护；不用已停止维护的 `gopkg.in/yaml.v3`）。配置、规则、workflow 三类文件统一用它严格解析，不再引入 TOML 库 | 引擎 §12；contract §8.2 |
| 结果摘要 | 由会话里本机运行的 agent 写入 `<worktree>/.agentor/result.md`（固定四段）；超时（默认 90s，`summary.timeout` 可配）或 agent 不可用时降级为 diff 统计一行并标注「自动生成，非 agent 撰写」；**agentor 不调用任何模型 API** | contract §11；产品 §3.4 |
| blocked 通知 | 同一会话 30 秒内最多一次，离开 blocked 再进入时重新计时；可在 `notify.blocked_cooldown` 配置（`0` 不限频）；限频只作用于通知，左栏状态显示始终实时 | contract §12；产品 §2.2 |

---

## 3. 分阶段路线图与验收标准

> 工期按一名全职开发者串行估计。标注「实测」的有本机实验或已跑通代码作依据，其余为「估算」，开工前需要复核。
> 注意：引擎规格 §13 的「MVP 约 5 周」只覆盖引擎、终端嵌入和 CLI；下表补上了 GUI 主体（会话树、Diff 评审面板、交接面板等）的工作量，所以总工期更长。

| 阶段 | 内容 | 工期 | 依据 |
|---|---|---|---|
| **M0 活终端主干** | daemon 用 `creack/pty` 托管 PTY + 环形缓冲；WebSocket 终端协议；GUI 用 `terminal.Conn` 接入；`agentorctl sessions attach` | 1.5–2 周 | MyGo terminal 双向 Conn 与 Command 模式已实测；creack/pty 与 WS 联调为估算 |
| **M1 会话模型与工作台** | Task → Session 模型迁移与 JSON 存储；`/api/v1` 与旧 `/api/tasks` 兼容层；**配置解析器（`agentor.yaml` 严格解析，contract §8）**；GUI 三栏（会话树、终端区、Diff 面板骨架）、新建会话面板、设置页与脚本信任确认；demo-agent 改为 PTY 版 | 2 周 | 估算 |
| **M2 评审回路** | 结果封存与内容哈希；派活编号与 409；行内批注与回传；通过 / 打回；本地合并（复用现有冲突回滚）；开 PR；**结果摘要流程（注入固定请求、监视 `.agentor/result.md`、降级、可编辑，contract §11）** | 1.5–2 周 | 合并与三源 diff 复用已跑通代码；GUI 批注面板与摘要注入为估算 |
| **M3 状态检测** | 输出活跃度启发式 + 规则文件（`rules/<agent>.yaml`）+ hook 端点 + explain；GUI 状态悬停解释；**blocked 通知限频（contract §12）** | 1 周 | 估算（blocked 规则需对真实 agent 调试） |
| **M4 人工交接（含跨 agent）** | 交接事务（两种接手方式、WIP 快照、失败回滚）；上下文包写文件 + 注入；agent 可用性探测；原生续接；GUI 交接面板与只读源会话表达；**`agentorctl handoff`（CLI 等价交接，仅 TTY、预览后 `y` 确认，contract D6）** | 2–2.5 周 | 估算 |
| **MVP 合计（M0–M4）** | | **约 8–9.5 周** | |
| **M5 workflow（后续阶段）** | 执行器、触发条件、评审闸、重试与挂起、运行恢复；单个 YAML 文件格式与严格解析（contract §10）；GUI「运行」视图（只读 DAG）与 workflow 文件校验 | 2.5–3 周 | 估算 |

### 每阶段验收标准

**M0**
- 在 GUI 里打开一个 claude 会话，TUI 完整渲染且可交互（输入、方向键、alternate screen、bracketed paste 正常）。
- 关闭 GUI 再打开，会话仍在运行，scrollback 回放正确。
- `agentorctl sessions attach <id>` 与 GUI 同时连接同一会话，两边输出同步，任一端输入都生效；resize 按「最后一次生效」。
- PTY 集成测试（跑 `cat`，验证双向帧、resize、回放）进入 CI。

**M1**
- 新建会话：选 agent、base、分支，可选初始 prompt（预填不自动发送）；setup 脚本首次执行前弹出信任确认，脚本改动后再次确认。
- `agentor.yaml` 写错（未知字段、`setup.script`/开关字段写成 `no` 这类隐式布尔、使用锚点/别名）会被拒绝，并报出正确的「文件名:行:列」+ 字段路径；三类文件（config/rules/workflow）共用同一严格解析器。
- 旧 CLI 命令（`agentorctl list` 等）通过兼容层仍可用，响应带 `Deprecation` 头。
- demo 模式起 3 个会话，分别呈现 working / idle / blocked。
- 按 `01-product.md` §2.2 分配表逐行核查：每项信息只在规定位置出现，发现重复即视为缺陷。

**M2**
- 完整走通：提交评审（封存）→ 行内批注 → 回传 → epoch +1、旧结果变为 superseded → 新结果 → 通过 → 本地合并。
- ⌘E 后：diff 先封存，再自动向 agent 注入固定请求（自动回车）；claude 写出 `.agentor/result.md` 后结果卡显示 agent 撰写的摘要（无标注）；终端里可见注入请求与 agent 回复。
- agent 已退出、不在就绪状态、或超过 90 秒时：显示「自动生成，非 agent 撰写」的一行 diff 统计摘要；人点 [编辑摘要] 修改后标注「已人工编辑」，且不影响 epoch。
- 对旧结果发起评审或合并返回 409 `stale_epoch`；结果被作废时 SSE 推送 `result.updated`，GUI 显示过期提示并可跳到最新结果。
- 合并后重跑：评审状态回到 none，下一轮结果的 diff 只含合并之后的新改动。
- 合并冲突自动回滚，main 不受影响。
- 检测到 `gh` 时可开 PR；开 PR 后评审状态保持 approved 并显示 PR 链接，PR 合并后才变为 merged。
- 合并进行中发起重跑会被拒绝（会话级互斥）。

**M3**
- 用真实 claude 触发权限确认提示，会话被判定为 blocked；`GET /api/v1/sessions/{id}/explain` 返回来源与命中规则；GUI 悬停可见。
- 判定不了时显示 unknown，不猜。
- hook 只能上报状态和 done，调用其他动作被拒绝；epoch 过期的 hook 消息被丢弃并计入 explain。
- 连续触发 blocked 时，30 秒内只提醒一次（Toast 与系统通知都受限）；会话离开 blocked 再进入时立即重新提醒一次；左栏状态显示不受限频影响。

**M4**（对应引擎规格附录 B.6 的三步验证）
1. **假 agent 协议验证（进 CI）**：PTY 版 demo-agent 以两种身份运行，覆盖原地接手和分支接手两条路径：目标终端出现注入的短 prompt 并回显 `.agentor/handoff.md` 内容；原地接手后源会话变为只读；分支接手时未提交改动经 WIP 快照完整带过去；`.agentor/` 不出现在 `git status` 中；目标会话的结果可评审、合并。
2. **claude → claude 原生续接**：开启续接后，新会话以 `claude --resume <session-id>` 启动，能看到原对话历史，同时上下文包已写入。本机 claude 2.1.296 已确认支持 `--resume` 与 `--continue`。
3. **claude ⇄ codex**：由用户安装并登录 codex 后执行，双向各跑一次原地接手：目标 agent 读取 handoff.md 后继续工作，结果经评审合并；跨 agent 时原生续接开关为置灰状态。opencode 同理，作为可选。
- 其他：未安装 / 未登录的 agent 在面板中置灰并显示原因；对话摘要非空但未确认时，交接按钮不可用（API 返回 400 `summary_unconfirmed`）；原地接手中目标 agent 启动失败时，源会话保持只读并出现「重试交接 / 恢复源会话」，两条路径都走通。
4. **`agentorctl handoff`（CLI 等价交接）**：在普通交互式终端里能完成原地与分支两种交接，参数与 GUI 面板一一对应（`--to`、`--mode`、`--base`、`--keep-source`、`--pack`、`--native-resume`、`--summary-confirmed`）；执行前打印预览并要求输入 `y` 确认；不带 `--pack` 时打开 `$EDITOR` 生成草稿；在非 TTY 环境、或在 agent 终端（PTY 会话）里执行时被拒绝。

**M5**
- 一个三节点 workflow（含一个评审闸节点、一条 `on_completed` 边）可从其单个 YAML 文件发起运行；闸节点结果未经人批准时下游不启动。
- 校验器拒绝「评审闸 + on_completed」的组合，并对「`base: upstream` + on_completed」给出警告；模板变量未填充时拒绝发起。
- 示例 workflow 文件能通过校验；故意写错的文件（未知字段、`gate: no` 这类隐式布尔、使用锚点/别名）会被拒绝，并报出正确的「文件名:行:列」+ 字段路径；JSON Schema 能在 VS Code YAML 扩展里提供补全。
- 节点重试用尽后运行挂起，人可重试 / 跳过 / 中止；daemon 重启后运行可恢复或由人决定放弃。
- 「运行」视图中点击节点即跳到对应会话；workflow 节点产生的结果同样必须经人评审才能合并。
- 对 workflow 节点会话发起原地接手被拒绝（409 `node_session_in_place_forbidden`）；分支接手允许，新会话不属于该次运行。
- workflow 与运行的 REST 接口（列出、发起、查询、重试 / 跳过 / 中止）可用。

---

## 4. 风险与待定问题

### 4.1 风险

| 风险 | 影响 | 应对 |
|---|---|---|
| 交接 / 编排需求本身未被大规模验证（Orca 的编排需手动开启；brgr 只有 3 星） | 交接功能可能用的人少 | 完全交接基本由已有能力组合而成，成本低；用得少也不影响主干。MVP 不做 DAG |
| 人工评审成为吞吐瓶颈 | 并行越多，等人越久 | 结果卡给出结构化摘要辅助快速终审；如实定位为「需要人把关的开发流程」，全自动不是目标 |
| 状态检测误判（尤其 blocked） | 错过 agent 等人确认，或误报 | 判定从严、不确定显示 unknown；hook 优先；explain 可查依据；blocked 通知限频 30 秒（contract §12） |
| bracketed paste 注入在某些 agent TUI 下表现异常（截断、误触发） | 交接 / 回传失败 | 上下文包主体写文件，只注入短 prompt；支持 `prompt-file` 注入方式；就绪判定超时后保留会话由人手动处理 |
| daemon 重启导致 agent 进程退出 | 正在进行的工作中断 | 依赖 agent 续接命令重新拉起；不支持续接的 agent 如实提示，由人重跑 |
| 跨 agent 端到端未验证（本机未装 codex / opencode） | 交接对真实第二个 agent 的效果未知 | 先用假 agent 验证协议并进 CI；真实验证列为 M4 验收第 3 步，由用户安装 codex 后执行 |
| 登录探测依据各 agent 的本地凭据文件，属于未公开约定 | 可能误判「未登录」 | 允许「仍然尝试」；探测结果标注为估算，随 agent 版本更新维护 |
| Orca 补上 GUI 任务图与结构化交接；herdr 生态长出评审层 | 差异点被削弱 | 拼组合（Go 单二进制 + 本机无账号 + 合并闸在人）与执行速度；让进 main 的路只经过 agentor |
| GUI 工期低估（MyGo 无现成节点图、批注组件需自写） | 延期 | 路线图已单列 GUI 工作量并标为估算；workflow 编辑器 MVP 只做只读图 |
| YAML 隐式类型与缩进错误（`no`/`on` 当布尔、`012` 八进制、缩进错位、锚点别名） | workflow 文件被静默误解析或解析失败 | 严格解析 + 未知字段报错 + 解码到强类型结构体 + 禁用锚点/别名/合并键 + JSON Schema 补全 + 保存即校验报「文件名:行:列」（contract §10.4） |

### 4.2 待定问题（汇总）

产品侧（`01-product.md` §8）：
1. 向已退出的 agent 回传批注时，是否提供「仅打回、不重启」的轻选项。
2. workflow 模板变量是否开放 `repo.*`、`env.*` 等，涉及安全边界。
3. 分支接手叠在源分支上时，源会话被打回是否提示子会话。
4. 「在编辑器中打开」用系统默认应用还是内置只读查看。
5. 会话超过 50 个时左栏树是否需要分组折叠。

引擎侧：
6. 各 agent 的就绪提示符与 blocked 规则需要对真实版本逐个调试，规则文件随 agent 升级维护。
7. 开 PR 后检测 PR 是否已合并的方式（轮询 `gh pr view` 的频率与触发时机）。
8. 原生续接所需的会话 id：hook 上报之外，读取 agent 本地会话目录的约定可能随 agent 版本变化。

---

## 5. 与上一版方案的差异（决策记录）

- 「agent 发起交接、人确认」路线**作废**：没有给 agent 调用的交接入口，没有确认横幅，没有白名单（用户原话：「交接还是人来做，除非支持 workflow 编排」）。
- 新增跨 agent 交接要求（用户确认）：交接只靠代码状态 + 上下文包；新增原地 / 分支两种接手方式与 `handed_off` 只读状态。
- 上下文包正文从「目标 / 产出 / 约束 / 验收」改为「目标 / 已完成 / 剩余 / 注意事项 / 对话摘要（可选）」，更贴合「做到一半交接」的场景。
- 开 PR 后评审状态保持 approved（不新增状态，不提前置为 merged）。
- 运行时自研 PTY 托管；herdr 仅作可选状态适配器（其公开 API 拿不到终端字节流）。
- **workflow 格式由「TOML + 模板目录」改为「单个 YAML 文件」**：用户拍板；节点上下文包模板用 `pack: |` 块标量内联，文件名即标识，`schema: agentor.workflow/v1`；MVP 不支持外部模板文件引用（contract §10.5）。严格解析、禁用锚点/别名、JSON Schema 补全、报行列+字段路径。
- **配置全部统一为 YAML**（用户拍板，contract §8）：`agentor.yaml`、`rules/<agent>.yaml`、`workflows/*.yaml` 三类文件共用同一严格解析器；去掉 `BurntSushi/toml`，只保留 `go.yaml.in/yaml/v3` 一个解析库。
- **结果摘要由会话里的 agent 撰写**（用户拍板，contract §11）：写入 `.agentor/result.md`，固定四段；**agentor 不调用任何模型 API**；拿不到时（agent 退出/不在就绪/超 90s）降级为 diff 统计一行并标注「自动生成，非 agent 撰写」；人可编辑（标注「已人工编辑」，不影响 epoch）。
- **`agentorctl handoff` 进入 MVP（M4）**（用户拍板，contract D6）：CLI 与 GUI 交接面板等价；只能由人在交互式 TTY 里执行，执行前打印预览并要求 `y` 确认；在 agent 终端里执行被拒绝。
- **blocked 通知限频 30 秒**（用户拍板，contract §12）：同一会话 30 秒内最多一次，状态离开 blocked 再进入重新计时；`notify.blocked_cooldown` 可配（`0` 不限频）；限频只作用于通知，不影响左栏状态显示。
