# brgr（github.com/justn-hyeok/brgr）竞品调研草稿

> 调研日期：2026-10-13。作者：justn-hyeok（单人维护，代码由 AI 写）。
> 定位：**「把 Orca 的编排部分带进 Herdr」**——不是独立 GUI，而是跑在 Herdr（终端工作区 TUI）里的一个 Rust CLI + Herdr 插件，让你已有的 Codex / Claude Code 会话当 owner，在旁边 pane 里并行开出一堆子 agent（worker）干活，自动点掉所有信任/继续提示，结果由 owner agent 决定接受或拒绝后才落 diff。
> 主源：https://docs.rs/crate/brgr-cli 、https://github.com/justn-hyeok/brgr 、https://raw.githubusercontent.com/justn-hyeok/brgr/main/docs/guides/reference.md 、https://raw.githubusercontent.com/justn-hyeok/brgr/main/CONTRIBUTING.md

---

## 0. 一句话定性

brgr = **一层「TUI 自动化 + 结果封存 + owner agent 裁决」的编排壳**，架在 Herdr 的 pane 系统上。它**不自己做 agent、不做 GUI、不做人评审界面**；所有「人在不在 loop 里」的问题，答案是：人只对 owner agent 说一句话，裁决由 owner agent 做。

---

## 1. 架构：怎么调 Herdr、依赖什么、语言、许可证

**已核实：**
- **Rust 写的**，cargo workspace 分成 6 个 crate：`brgr-cli / brgr-core / brgr-protocol / brgr-registry / brgr-runner / brgr-store`。依赖 tokio、clap、serde_json、sha2、tempfile、libc、toml、uuid。(https://docs.rs/crate/brgr-cli)
- **MIT 许可证**。(https://github.com/justn-hyeok/brgr → Resources: MIT license)
- **和 Herdr 的关系：不是 socket API 调用，而是「屏幕文本识别 + 按键注入」驱动 Herdr pane。** 证据：
  - 「Each worker is the harness's own TUI in a Herdr pane. The first one splits your pane.」(docs.rs README)
  - 「brgr accepts workspace trust, 'press Enter to continue' notices… A screen it does not recognise is reported with its text and fails the run after three minutes.」——即它**读 pane 屏幕文字**来判断当前是什么界面。
  - 「Other native input uses `brgr input TASK --key KEY` or `--text TEXT`」——人工/脚本往 pane 里送键。
  - 「a momentarily idle TUI can continue the conversation」「conversation messages stay queued while the TUI is busy or displaying a native dialog」。(reference.md)
- **Herdr 插件形态**：`herdr plugin install justn-hyeok/brgr --ref v2.13.9`，插件 manifest 是 `herdr-plugin.toml`，构建 pinned Cargo lockfile。插件在 Herdr server 里跑一个「private bridge tied to that pane」，执行 brgr CLI；owner Codex 会话只拿到一个 ephemeral bridge 目录的访问权，保持自己的命令沙箱。(reference.md)
- **依赖 Herdr 的能力**：pane 的 split/stack/close、tab 管理、workspace actions、plugin 生命周期、pane 屏幕读取与按键投递、pane idle 回调（completion loop 靠「exact recorded pane and session become idle」触发）。
- **安装链**：`cargo install --locked brgr-cli` → `brgr integrate claude install`（装 skill 到 `~/.claude`）/ `brgr integrate codex install`（装 skill + session hooks）→ `brgr harness add "$(command -v claude)" --workspace ~/brgr-scratch --prompt "Reply with OK"` 注册 worker → `brgr doctor`。(docs.rs README)

**推测：** Herdr 本身是一个终端 multiplexer / TUI 工作区工具（有 pane、tab、plugin、workspace 概念），brgr 把它当「可被脚本驱动的终端窗口管理器」用。brgr 没有自己的进程/终端层，全部寄生在 Herdr 上。

## 2. 交接协议：怎么派活、封存报告格式、accept/reject 怎么执行

**派活（已核实）：**
- owner agent 在自己的 pane 里跑 brgr CLI（skill 教会它怎么跑）：
  ```
  brgr run "Review this change" --harness local.claude-code --criterion "findings cite changed lines"
  brgr result TASK
  brgr accept TASK --reason "criteria verified"
  brgr land TASK --workspace . --reason "criteria verified"   # check, accept, apply
  ```
- 上下文传递：task 可带 `--criterion`（可观测的验收标准）、`--scope`、`--role` 指令；`--snapshot-path RELATIVE_FILE` 把选定的未提交文件/tracked deletion 捕获进 worker index（不改源 index）；`--requires-write / --requires-browser / --requires-mcp NAME / --require-capability NAME` 在 worker 准入前拒掉不支持的路由。(reference.md)
- 派活时人说人话（「用 brgr 开两个 Claude worker review 这个 diff，一个找 bug 一个找漏测，站得住的接受」），owner agent 翻译成 brgr 命令。

**封存报告（已核实）：**
- 每个 worker 写一份 report，brgr **seal**（封存）成 v1 result JSON + decision digest（sha2）；源文件/源 index 不动。
- 封存的产物：`--capture-diff`（worker 改动的 diff，含它新建但没 stage 的文件，排除 ignored 和 `--evidence-file`）、`--capture-logs`、`--evidence-file RELATIVE_FILE`（指定证据文件）。
- 读取：`brgr result TASK` 看报告；`brgr diff TASK` 打印封存 diff；`brgr diff TASK --stat` 列文件；`brgr artifact export TASK 0 --output PATH` 导出二进制证据。
- brgr 把结果以 `FROM BRGR` 通知的形式**打进 owner 的 pane**，owner agent 读到后决定 accept/reject。

**accept/reject/apply/land（已核实）：**
- `brgr accept TASK --reason "..."` / `brgr reject TASK --reason "..."` / `brgr revise TASK "Corrected request" --criterion "..."`（旧结果和决定保留）。
- **diff 只在显式 accept 后才应用**：`brgr apply TASK --workspace PATH --execute` 校验封存 diff 后才落盘；`brgr land TASK` = 先校验 diff 能干净 apply，再记 accept（自动 ack），再 apply。
- 集成目标必须是「任务起始 commit 的 repo root，或同一历史上更晚的 commit」；apply 不干净时用 `git apply --3way`，真冲突就写标准 conflict marker、留 unmerged、在 receipt 里记 `applied_with_conflicts`、**以非零退出**（脚本不会误判成功）。
- 失败/lost 的 run 不需要 revise 决定；ack 不等于 accept。
- **裁决权在 owner agent，不在 brgr，更不在人**：「Codex owns the task criteria and the accept/reject decision; brgr owns the bounded execution, sealed bytes, and durable inbox.」(reference.md)

## 3. 子 agent 接入、自动点提示、权限模型

**支持的 worker CLI（已核实，docs.rs README + reference.md）：**
Claude Code、Codex CLI、Gemini CLI、GitHub Copilot CLI、Pi、OpenCode、Cursor CLI、Devin CLI、Cline、OMP、Command Code；GJC 是 experimental。brgr 把每个注册的 worker CLI 叫一个 **harness**；owner 只能是 Codex 或 Claude Code。
- 注册流程：`brgr harness draft EXECUTABLE` → `brgr harness test` → 授权 scratch run（`harness activate --workspace DIR --prompt PROMPT`）→ `harness status`。新 CLI 要过 manifest contract test + 授权 scratch activation 才算 certified。
- 特殊路由：`local.devin` 用 prompt-file print mode；`local.opencode` 加 `--standalone`（否则跑在 OpenCode 共享后台服务里，brgr 停了它还继续）；`local.omp-herdr` 是 legacy presentation adapter。

**自动点掉信任/继续提示（已核实）：**
- 它**读 pane 屏幕文字做模式匹配**，命中已知提示就自动应答：workspace trust、「press Enter to continue」、Claude Code 的 bypass warning、new-MCP-server prompt；跳过 update offer。
- 不认识的屏幕 → 把屏幕文字报出来，**3 分钟后 fail**，不干等。人可以用 `brgr input TASK --key KEY` / `--text TEXT` 手动应答，并提 issue 让它加规则。
- 即：**不是 hook/API 拦截权限，而是 TUI 层的文本识别 + 按键回放**。脆弱（CLI 一改版屏幕文字就变，`probe_evidence_changed` 就是干这个的——CLI 自更新后要重新 `harness add`）。

**权限模型（已核实）：**
- **所有 worker 一律最高权限**：`--yolo` / `--dangerously-skip-permissions` 及等价物；`--permission` 被忽略。
- 作者原话：「Workers always run with full permissions. That is the point of unattended orchestration, so only point brgr at code you trust.」(docs.rs README)
- CONTRIBUTING.md 进一步定性：「Workers run with full permissions (`--yolo`, `--dangerously-skip-permissions` and equivalents) by design. That is not a vulnerability.」
- 为什么：因为无人值守编排要求 worker 不能被任何权限提示卡住；brgr 把「卡住」当成失败而不是停下来等人。代价是 worker 对 worktree 内完全自由，作者明确说「只把 brgr 指向你信任的代码」。

## 4. 主子问答、递归开子 agent、worktree 清理

**双向问答（已核实）：**
- `message` 子命令（`send / list / wait / ack`）让 owner 和 worker 在当前 attempt 上互相提问；**未回答的问题会阻塞成功候选**（unanswered questions block a successful candidate）。
- owner↔worker 问答、worker 之间（siblings）可在你要求时 debate。

**递归开子 agent（已核实）：**
- worker 启动时拿到 `$BRGR_BIN`、自己的 task/attempt identity、一个 scoped owner session；它可以再跑 `brgr run OBJECTIVE` 开 child。
- brgr 记录 parent edge，child 结果投递到该 worker 的 inbox。
- **父必须先读并 accept/reject child（或 ack 别的结果），自己的成功结果才能成为候选**。`brgr wait TASK` 等 child 结果但不批准。
- 独立 standalone run 要 `--enable-delegation` 才开递归；插件 worker 默认开。
- `brgr status TASK --tree` 看时间和 question/approval 等待；`brgr cancel TASK --tree` 先在子树记取消再停进程。

**worktree 生命周期与清理（已核实）：**
- **干净的 Git 源**才给每个 task 开独立 worktree；dirty changes 被拒，除非 `--allow-clean-head-snapshot` 显式排除。非 Git workspace 可不依赖 Git。
- `task.evidence.base_commit` = 任务起始 commit；`workspace_present` = worktree 是否还在。
- 清理判定：「its worktree is removed once **nothing in it would be lost**」；`--keep-worktree` 保留。（具体「nothing would be lost」的判定算法未在文档展开，标推测：大概是 diff 已 apply 且无未封存产物。）
- lost run 如果 worker 可能还在跑会被拒绝（否则第二个 run 共享 pid 记录、把第一个 worker 从 prune 里藏掉）。

## 5. 人在流程里的位置

**已核实——人几乎不在主链路里：**
- 人做的事只有两件：(a) 对 owner agent 说一句人话派活；(b) 看一个**只读 board**。
- Herdr 插件暴露三个 workspace actions：**「Open brgr status」= 最新 20 个 task 的实时只读 board**（显示 task status、route、decision state，**不显示 prompt 和产物内容**）；「Open Codex for brgr」；「Check brgr」。
- 还有 CLI escape hatch：`brgr status` / `brgr result TASK` / `brgr diff TASK`；`--observe` 允许**另一个 session（或人）读别人 owner 的 task**（「an orchestrator's task, reviewed by a person or another agent」），但只能读，不能 `result --ack`，更不能 accept/reject/land/apply——那些仍需 owner session。
- **没有任何给人看的 diff viewer、inline comment、合并按钮、PR/CI 面板**。人想评审，只能 `brgr diff TASK` 把封存 diff 打到终端里自己看，或让 owner agent 代为裁决。
- 失败通知会「每次 brgr 命令都重复，直到你 `brgr result TASK --ack` 确认」——这是人唯一被强制交互的点。

## 6. 成熟度

**已核实：**
- **GitHub：3 star，0 fork，244 commits**，MIT。(https://github.com/justn-hyeok/brgr)
- **版本**：crates.io 最新 `brgr-cli 2.13.9`（2026-10-13），且 2.13.4→2.13.9 一周内连发多个版本（2026-10-06 到 10-13），迭代极快。
- **平台**：仅 Apple Silicon Mac + macOS 15+；需 Herdr 0.9+；release archive 未签名未 notarized。
- **作者关于 AI 写代码的原话**（CONTRIBUTING.md）：
  - 「brgr is developed by AI coding agents. One person…sets the goals…The agents write the code, the tests, the docs and the release notes. They are mostly Claude Code and Codex…**No line of brgr is guaranteed to have been read by a human.**」
  - 「Code quality is not guaranteed. Expect uneven style, modules that grew too long, and problems solved in a roundabout way.」
  - 「Reviews are model reviews…They are not a human review, and the readiness checklist does not count them as one.」
- **两个 readiness 检查仍 open**：(1) 多进程并发跑；(2) 由作者以外的人完整 review 一遍代码。作者自己说「最缺的是有人读它的代码」。
- **Issue 数**：0 open。
- **明确 deferred**：resume（恢复中断 task）、in-flight steering（运行中纠偏）、provider-side undo——「unsupported requests must fail rather than silently fall back」。
- 质量门：PR 必须过 `rustfmt`、`clippy -D warnings`（含 pedantic）、全测试；v2.12 起每个 bugfix 带一个「没有修复就会失败」的测试。

## 7. 按竞品 7 维度整理 + 状态 + 技术栈

| 维度 | brgr |
|---|---|
| **组织单位** | task（=1 个 brgr run）挂在 owner session 下；每个 task 一个 worktree + 一个 Herdr pane。递归时 task 形成父子树。没有 project/repo 树、没有 kanban。board 只列最近 20 个 task。 |
| **交互方式** | 人对 owner agent 说人话；owner agent 跑 brgr CLI；worker 在 pane 里全自动跑。**多轮**：owner↔worker 可问答（message 子命令），未答问题阻塞候选。 |
| **是否 PTY** | **是 PTY/TUI 自动化，但方向相反**：不是把 agent TUI 嵌进 GUI，而是 brgr **读 Herdr pane 的屏幕文字、往 pane 里注按键**来驱动 worker 的原生 TUI。worker 跑的是各 CLI 自己的 TUI。 |
| **布局** | 纯终端无 GUI。Herdr pane 分屏：owner pane 占一半，worker pane 在旁边 stack；「Open brgr status」是终端里的只读 board。 |
| **diff/评审/合并** | worker 产出封存 diff（sha2 digest）；**评审=owner agent accept/reject**（人不直接评）；`apply/land` 用 `git apply` / `git apply --3way` 落盘，冲突写 marker 并报错。无 PR、无 CI、无 inline 评论。 |
| **运行/预览/worktree 生命周期** | 干净 Git 源 → 每 task 独立 worktree；accept/reject 后关 pane；worktree 在「不会丢东西」时自动删（`--keep-worktree` 保留）。无 dev server 管理、无预览窗口。 |
| **支持的 agent / 接入** | owner：Codex / Claude Code。worker：Claude Code、Codex、Gemini CLI、GitHub Copilot CLI、Pi、OpenCode、Cursor CLI、Devin CLI、Cline、OMP、Command Code（GJC experimental）。接入=`harness add` + 授权 scratch run + manifest contract test。 |
| **状态** | 极早期：3 star、单人、AI 写码、仅 Apple Silicon macOS 15、未签名、两个 readiness 检查 open、resume/steer/undo deferred。但作者每日自用、迭代极快。 |
| **技术栈** | Rust（tokio/clap/serde/sha2/tempfile），寄生在 Herdr pane 系统上；Herdr 插件 + CLI 双形态；skill 装进 `~/.claude` / Codex hooks；封存产物用 sha2 digest。 |

---

## 对 agentor 差异点定位的意义

**brgr 验证了什么（对 agentor 是强信号）：**
1. **「owner agent 当裁判」这条路线被真有人每日在用**：人不再自己逐条 review diff，而是让一个强 agent（Codex/Claude）根据 criterion 决定 accept/reject，brgr 只负责「把活儿安全派出去 + 把结果封存回来」。这验证了 agentor 往「agent 编排 + agent 评审」走的方向。
2. **「封存 diff + 显式 accept 才 apply」是一个干净的最小闭环**：`run → result → accept/reject → apply/land`，加 `--3way` 冲突兜底。比「一次性 prompt 跑完直接落盘」安全，又比 Conductor 的 PR 闭环轻。agentor 的 diff-评审-合并可以参考这个「先封存、后显式 accept、再 apply」的状态机。
3. **「自动点掉所有无人值守提示」是并行编排的刚需**：brgr 用屏幕文本匹配硬扛 trust/continue/MCP 提示，说明只要并行开 agent，权限提示就是拦路虎。agentor 若走 headless daemon，这一层绕不开。
4. **递归 worker + 主子问答**证明「子 agent 还能再开子 agent、互相问答」不是空想，已有最小实现（message send/list/wait/ack + parent edge）。
5. **纯 PTY/TUI 自动化（读屏+注键）是可行但脆弱的**：brgr 靠屏幕文字匹配，CLI 改版就 `probe_evidence_changed` 要重新注册。这反过来说明 agentor 若能拿到 agent 的**结构化 stream-json**（像 Crystal 那样）而不是读屏，会稳得多。

**brgr 缺什么（= agentor 的机会位）：**
1. **没有人的评审位**——这是 brgr 最大的空洞。它把评审完全交给 owner agent，人只能看一个不显示产物内容的只读 board，或自己 `brgr diff` 打终端里看。**没有 diff viewer、没有 inline comment、没有「人看一眼再决定」的界面**。agentor 如果做 GUI，「人在 agent 裁决之上/旁边还有一个可视化评审位」就是直接差异点。
2. **没有可视化**——纯终端 pane，状态不可总览、不可排序、不可一眼看出哪个 worker 卡了。Conductor/Sculptor 的三栏 GUI（左 agent 列表、中聊天、右 Changes）和 brgr 的终端 pane 是两个极端。
3. **权限一刀切最高**——worker 全 `--dangerously-skip-permissions`，作者自己都说「只指向你信任的代码」。agentor 若能做**分级/逐命令审批**（至少在 GUI 里给人一个「允许/拒绝这条命令」的位），是对 brgr 的明显补全。
4. **resume / in-flight steering / undo 全 deferred**——中断了就 lost，不能中途纠偏。agentor 的 headless daemon + SSE 长连接天然适合做运行中 steer 和恢复。
5. **平台和成熟度**——仅 Apple Silicon、3 star、AI 写码无人 review。agentor 作为 Go 本机 daemon + 原生 GUI，在工程成熟度和跨平台上是更高一档的形态。

**一句话**：brgr 证明了「owner agent 编排 + 自动无人值守 + 封存 diff 显式 accept」这个内核可以跑通，但它把**人从评审位上完全拿掉了，也没有任何界面**。agentor 的差异点不该是再做一个 brgr，而该是：**保留 brgr 那套「派活-封存-accept-apply」状态机，但把评审位和可视化做回来——人在 owner agent 之上有一个能看 diff、能留意见、能把意见退回给 agent 的 GUI。**
