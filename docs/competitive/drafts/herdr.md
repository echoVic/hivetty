# herdr（herdrdev/herdr，herdr.dev）深度调研

> 调研日期：2026-10-13。证据标记：【已证实】= 官方文档/GitHub API/源码一手；【推测】= 推断；【查不到】= 未见来源。
> 定位：「the runtime your coding agents live on」——给 coding agent 用的终端工作区，**tmux for agents**。一个后台 server 持有真终端，每个窗格跑一个 agent，并行。
> 仓库：https://github.com/herdrdev/herdr （早期 ogulcancelik/herdr 现已重定向到此）；文档：https://herdr.dev/docs

## ⚠️ 用户预设事实的核实与纠正（先讲）

| 用户说法 | 一手来源核实结果 |
|---|---|
| Rust 写 | ✅【已证实】GitHub API `language: Rust`；README「one rust binary, no electron」 |
| 2026-03-27 建仓 | ✅【已证实】GitHub API `created_at: 2026-03-27T17:54:33Z` |
| 基本一人维护 | ✅【基本符合】核心提交者为 **Can Celik**（ogulcancelik，近两天提交几乎全是他）；GitHub API 列出约 91 个 contributor 条目，但含机器人（kangal-bot 文档）与零散外部贡献者 |
| AGPL-3.0 + 商业双许可 | ❌【**与一手来源不符**】LICENSE 文件、README badge、herdr.dev 页脚**全部为 Apache-2.0**。仓库内**无** AGPL、无商业双许可条款。公司确实融了 $6M（https://herdr.dev/blog/herdr-joins-y-combinator）并设 enterprise 邮箱 hey@herdr.dev，但开源部分是单一 Apache-2.0 |
| 8 月底 33k+ star，统计站记 42.7k | 【已证实，取最新值】GitHub API 实时 **43,727 stars**（2026-10-13）；herdr.dev 首页自报 **43,005**。42.7k 统计站与当前吻合，33k 应为 8 月历史值 |
| 后台持终端、关客户端/SSH 断照跑、重启恢复布局、支持的 agent 续接会话 | ✅【已证实】见 §2 |
| agent 状态检测 + 查看判断依据命令、直连 agent 终端、worktree list/create/open、socket API 订阅 worktree.created/opened/removed、下发 prompt 等待完成、Raycast/Vercel Sandbox 集成 | ✅【已证实】见 §1/§3/§4 |

---

## 1. 状态检测：怎么判断 working / idle / blocked，以及查看依据的命令

【已证实】herdr 把每个 pane 的 agent 状态分五级：`blocked`（需要输入/批准/决策）、`working`（ actively running）、`done`（已完成但你没看过）、`idle`（已完成或等待、且已看过）、`unknown`。来源：https://herdr.dev/docs/concepts/

**判断机制（两套权威源，二选一，避免双真源）：**
1. **生命周期 hook 权威**：装了完整生命周期 hook/plugin 的 agent（Pi、OMP、Kimi Code CLI、OpenCode、Kilo Code CLI、MastraCode）由 hook 主动上报 `idle/working/blocked` + 会话身份；此时**不再跑屏幕匹配**。
2. **屏幕快照匹配（默认 fallback）**：对其余 agent（Claude Code、Codex、Cursor、Copilot、Grok、Devin、Droid、Qwen、Qoder、Letta、Hermes、Amp、Kiro、Maki、Muse 等），herdr 先识别 pane 前台进程，再读取**该 pane 实时底部缓冲（bottom-buffer）的屏幕快照**，用 **TOML manifest 规则**去匹配，分类出 idle/working/blocked；能匹配终端 title 和 OSC progress 序列时一并作为证据。
   - 关键点：读的是**底部实时缓冲**，不是你 scrollback 的视口——你往回翻页，检测仍跟住底部活的 agent UI。
   - `blocked` **刻意从严**：只有底部快照匹配已知的「批准/提问/权限」UI 时才标 blocked；匹配不上就 fallback 成 `idle`，并在 explain 输出里标 `default_known_agent_idle_fallback`。
   - manifest：二进制内置 TOML + **远程自动更新**（herdr.dev 拉规则，免重启热加载）+ 本地覆盖 `~/.config/herdr/agent-detection/<agent>.toml`。

**查看判断依据的命令（用户点名要的）：**
```
herdr agent explain <target>                 # 用运行中 server 的活跃 manifest 缓存实时解释
herdr agent explain --file screen.txt --agent codex --json
```
输出包含：agent、最终状态、是否被完整生命周期权威跳过了屏幕检测、manifest 来源与版本、缓存的远程版本、本地覆盖遮蔽、远程更新状态、**命中的规则**、可见证据标志、被评估规则的 matcher/region 证据、idle fallback 原因。socket 对应方法 `agent.explain`。
来源：https://herdr.dev/docs/agents/

---

## 2. 会话持久与重启恢复

【已证实】herdr 明确区分四条状态路径（session-state 文档表格）：

| 场景 | 进程存活 | 布局恢复 | 屏幕内容恢复 | agent 对话恢复 |
|---|---|---|---|---|
| detach/reattach | ✅ 进程不停 | ✅ | ✅ 来自活终端 | ✅ 进程没停 |
| server 重启 | ❌ | ✅ | 需开 pane history 重放 | 需 native agent resume |
| 普通 update | 兼容 server 续跑/需重启 | ✅ 重启后 | 同上 | 同上 |
| update --handoff | 尽力续跑 | ✅ | 成功则来自活终端 | ✅ |

**机制：**
- **Live persistence**：`ctrl+b q` detach，server 继续跑，pane/shell/agent/dev server/测试进程都活在 server 里；`herdr` 再 attach。这是最强路径。
- **Snapshot restore**：server 进程没了→从 `session.json` 恢复 workspace/tab/pane/cwd/layout/focus；但**不恢复运行中的 shell/进程**，无法强恢复的 pane 在原目录起新 shell。有 48 份布局快照在 `session-snapshots/`，崩溃保护 `session-backups/`。
- **Pane screen history 重放**：默认**关**（因为终端输出可能含 secrets/token）；`[experimental] pane_history = true` 后存 `session-history.json`，且只在布局完全匹配时重放。
- **Native agent session restore（核心，默认开）**：server 重启后，用集成上报的会话引用，**调 agent 自己的 resume 命令**把对话续上。最小集成版本对应表：
  - Claude Code（集成 v6+）→ `claude --resume <id>`
  - Codex（v5+）→ `codex resume <id>`
  - OpenCode（v5+）→ `opencode --session <id>`
  - 另有 Pi `pi --session`、Grok `grok --resume`、Copilot `copilot --resume=`、Droid `droid --resume`、Kimi `kimi --session`、Qwen `qwen --resume`、Cursor `cursor-agent --resume`、Devin `devin --resume` 等 18 家。
  - 用 `herdr integration status` 查版本，`herdr integration install <agent>` 装。
  - 【关键纠正用户说法】「进程不跨重启存活」——原文：**"after a server or machine restart, herdr restores the saved layout and can resume supported agent sessions; the original processes do not survive."** 即重启后是用 resume 命令**重新拉起** agent 进程并续接会话，不是老进程原地不死。
- **Live handoff**：`herdr update --handoff` / `herdr --remote workbox --handoff`，把活 pane 从旧 server 转移给新 server，进程尽量不停；实验性 opt-in。
来源：https://herdr.dev/docs/session-state/

---

## 3. worktree 生命周期

【已证实】socket 方法：`worktree.list / worktree.create / worktree.open / worktree.remove`。
- **`worktree.create`**：建 checkout，返回新 `workspace`/`tab`/`root_pane`/`worktree` 记录。若请求的 branch 本地已存在→直接 checkout 该 branch；否则从指定 base 或 HEAD 新建 branch。
- **`worktree.open`**：打开已有 checkout，或返回已打开的 workspace。
- **`worktree.remove`**：对已链接的子 workspace 跑 `git worktree remove`，**永不删除 branch**。带 `force` 参数。
- **删除前检查**：【查不到 herdr 像 Orca 那样跑 `git status --porcelain` preflight 的明文】——remove 只暴露 `force` 布尔，文档未描述脏工作区拦截逻辑。
- **与 pane/agent 绑定**：worktree 作为一组 workspace 的 provenance；`workspace.close` 若有 linked worktree workspace 还开着会拒绝，除非 `close_group:true`。
- **生命周期事件**：create 发 `workspace.created`/`tab.created`/`pane.created`/`worktree.created`；open 发 `worktree.opened`；remove 发 `worktree.removed`（若 workspace 还开着再发 `workspace.closed`）。
来源：https://herdr.dev/docs/socket-api/

---

## 4. 扩展模型：插件、socket API 协议、方法清单、事件、等待完成、第三方集成

### 4.1 传输与协议
【已证实】**newline-delimited JSON over 本地 socket**（Unix 域套接字；Windows 命名管道）。**不是严格 JSON-RPC**，但请求/响应带 `id`、方法用点号命名，每行一个请求。
- socket 路径：`~/.config/herdr/herdr.sock`；命名会话 `~/.config/herdr/sessions/<name>/herdr.sock`。
- 协议 schema 可导出：`herdr api schema --output herdr-api.schema.json`（覆盖 raw 请求/成功/错误响应/发出事件/订阅事件）。
- 协议稳定性：local/SSH 用 endpoint generation，client/server 版本不必严格对齐，启动时协商 codec、server 公告支持的方法。

### 4.2 方法清单（点号命名，摘）
Server(`ping`/`server.stop`/`server.reload_config`)、Workspace、**Worktree**、Tab、Pane（`pane.split/read/send_text/send_keys/send_input/report_agent/wait_for_output/process_info`…）、Agent（`agent.list/get/read/explain/send_keys/prompt/wait/start/attach/focus`）、Events、Integrations、Plugins、Notification、Layout。
- **下发 prompt 并等待完成**：`agent.prompt` 接受可选 `wait: {until, timeout_ms}`——一次请求内提交 prompt 并开始等待，避免两次调用竞态；被等待的 agent 若已 `blocked`，直接返回 `agent_blocked` 不发输入。CLI：`herdr agent wait w1:p1 --until done|blocked`。
- `agent.wait` 是 server 拥有、事件驱动的，会钉住解析到的 pane 占用者，防止被替换者误满足等待。

### 4.3 事件订阅
【已证实】`events.subscribe` 传过滤器长连订阅。工作区事件 `worktree.created/opened/removed` 确认存在（用户点名要的三个）；另有 `workspace.*`/`tab.*`/`pane.agent_status_changed`/`pane.output_matched`/`layout.updated` 等。订阅落后会收到 `events_lost` 并断连，需重连 + `session.snapshot` 对账。

### 4.4 插件机制
【已证实】插件 = 带 `herdr-plugin.toml` manifest 的可执行包，声明 `[[actions]]`、`[[events]]`（如 `on = "worktree.created"`）、`[[panes]]`（overlay/popup/split/tab/zoomed）、`[[link_handlers]]`、`[[startup]]` hook。v1 无托管存储 API，插件自己管文件。市场 1,548 个社区插件（herdr.dev 首页数据）。

### 4.5 第三方集成
- **Raycast**：社区扩展「Herdr for Raycast」（作者 vlades，非官方）——在 Raycast 里浏览/控制 workspace/tab/pane/agent，start/prompt/inspect/rename/interrupt/focus agent，Start Agent 配置存 Quicklinks。https://www.raycast.com/vlades/herdr
- **Vercel Sandbox**：**Vercel 官方插件**（changelog 2026-08-06）——每个 agent 一个独立 Vercel Sandbox（Firecracker microVM，从你的 git worktree 拷贝建）；pane 变成进 VM 的活终端；agent 的改动以 **git patch** 形式回传，你本地 review/apply。https://vercel.com/changelog/give-every-agent-in-herdr-its-own-vercel-sandbox
来源：https://herdr.dev/docs/socket-api/ ；https://herdr.dev/docs/integrations/

---

## 5. 按 7 维度重述 + 状态/技术栈/许可证

1. **组织单位**：Workspace（每 repo/任务/调查一个）→ Tab（布局，如 agents/logs/server/review）→ Pane（真终端）。Agent = pane 里被识别的进程。另有 named session（独立 server 命名空间）。
2. **交互方式**：attach 进**真 PTY** 持续对话；鼠标原生（点 pane/拖分隔线/右键菜单）+ tmux 风格前缀键（`ctrl+b`）。`herdr agent attach <name>` 直接连某个 agent 终端。
3. **是否 PTY**：✅ **是，server 持有真 PTY**，可 split、可 resize、detach 后进程不停。
4. **布局**：鼠标原生三栏式；侧栏把 agent 状态向上 rollup（一个 blocked agent → 它的 pane/tab/workspace 都显 blocked）。
5. **diff/评审/合并**：❌【已证实无内置】herdr 是终端 runtime，**没有 diff viewer、没有 PR、没有评审流**。唯一沾边的是 Vercel Sandbox 插件把改动以 git patch 回本地 review。
6. **运行/预览/worktree 生命周期**：dev server/测试就跑在普通 pane 里（未见端口管理）；worktree create/open/remove（§3）；多机：`herdr machine add <host>` 走 SSH，本地+远程 workspace 合并列表、独立重连；Herdr Cloud 在建。
7. **支持的 agent 与接入**：开箱自动探测 22 个 agent（Claude Code/Codex/Cursor/opencode/Grok/Copilot/Hermes/Pi/Amp/Kiro…）。自动探测前台进程；`herdr integration install <agent>` 装 hook/plugin 获得会话续接。未识别的 agent 仍能当普通终端进程跑，只是状态富不起来。
- **状态**：【已证实】极活跃——GitHub API pushed_at 2026-10-13（今天）；最新稳定 v0.9.3（2026-09-29），另有高频 preview build。
- **技术栈**：Rust 单二进制，无 Electron；无窗口终端 UI + 后台 server + 本地 socket API。
- **许可证**：【已证实】**Apache-2.0**（见 §6）。

---

## 6. 许可证细节：演变时间线、衍生作品判定、作为运行时的风险

### 6.1 许可证演变时间线（LICENSE 文件提交历史，GitHub API 实测）

| 日期 | commit | 许可证状态 |
|---|---|---|
| 2026-03-22 | `a57b9728` "initial release" | 初始发布 |
| 2026-05-26 | `cfffe659` "docs: clarify dual licensing" | **AGPL-3.0 + 商业双许可**（此阶段 herdr 确实是强 copyleft + 商业选项） |
| 2026-07-22 | `cd5ea1be` "chore: relicense herdr under apache-2.0" | **重许可为 Apache-2.0**（当前状态，LICENSE 全文 + README badge + 页脚三处一致） |

来源：https://api.github.com/repos/herdrdev/herdr/commits?path=LICENSE ；提交页 https://github.com/herdrdev/herdr/commits/HEAD/LICENSE 。

> **这解释了开头更正表为何标注「与一手来源不符」**：那是按 2026-07-22 之后的当前状态判断的。用户此前的印象（AGPL + 商业双许可）是 **2026-05~07 期间的真实状态**——两者都对，只是时间不同。herdr 在公开后约 4 个月内，从 AGPL+双许可切换到了 Apache-2.0。

### 6.2 现在是 Apache-2.0：agentor（MIT）调用独立 herdr 进程算不算衍生作品？

【已证实】当前 LICENSE 是标准 Apache License 2.0 全文。其 Definitions 节明确写道：
> "Derivative Works shall not include works that remain separable from, or merely link (or bind by name) to the interfaces of, the Work and Derivative Works thereof."

【已证实/推断】Apache-2.0 的明文：**仅通过接口（按名链接/绑定）调用、保持可分离的作品，不构成衍生作品。** agentor（MIT）作为独立进程，通过本地 socket（unix domain socket / 命名管道）发 newline-delimited JSON 控制一个独立运行的 `herdr` server，两者进程分离、仅靠本地 socket 接口通信——**落在 Apache-2.0 该定义的豁免范围内，不构成 herdr 的衍生作品**，agentor 可继续以 MIT 发布。
- 【查不到】herdr 官方**没有**针对「外部进程调用其 socket API 是否衍生」的专门 FAQ/声明——以上结论基于 Apache-2.0 条文本身的措辞，非 herdr 官方口径。
- 对照：若停留在 2026-05~07 的 AGPL-3.0，进程/网络交互的传染分析会完全不同；切到 Apache-2.0 后传染风险显著更低。

### 6.3 许可证可能再变，以及「依赖 herdr 作运行时」的风险

- **它已经换过一次许可，将来可能再换。** herdr 融了 $6M（https://herdr.dev/blog/herdr-joins-y-combinator），商业化路径下（企业版/Cloud/托管 runtime），新版本完全可能再转向更宽松的商业条款或收回开源——历史上它从 AGPL+双许可主动切到 Apache-2.0，说明作者团队在许可证上是**主动、可调整**的。
- **Apache-2.0 不可撤回（关键缓冲）**：已以 Apache-2.0 发布的版本（即 2026-07-22 之后的所有 release）**永远**可以被任何人按 Apache-2.0 使用，作者日后换许可**不能追溯**收回这些已发布版本的权利。
- **对 agentor 依赖 herdr 作运行时的含义**：
  1. ✅ 可安全**锁定一个具体的 Apache-2.0 版本**（pin 到某个 release/commit），该版本永久可用、无传染顾虑。
  2. ⚠️ 但**不能假设「永远能升到最新版」**——未来新版本可能换许可，agentor 若需要 herdr 后续协议/功能更新，会被动接受新许可条款。
  3. ⚠️ 且许可证演变与 API 快速演进（见 §9）叠加：agentor 若深绑 herdr socket API，既受协议版本节奏约束，也受许可证未来走向约束。
- **策略含义**：要么 pin 死一个 Apache-2.0 版本、把 herdr 当固定外部依赖；要么保持自己的 PTY 托管能力作为兜底，不把运行时命脉交给一个许可证/路线图都在变动的上游。

---

## 7. 维护与社区（GitHub API 实测）

- **提交频率**：极活跃。近 5 条提交：2026-10-13（Can Celik, refactor cli/api command contracts #5212）、2026-10-12（kangal-bot 文档 / Can Celik 修 codex 启动选择器）、2026-10-11（Can Celik / akbash 修 SGR 鼠标像素）。
- **贡献者**：API 列出约 91 个 contributor 条目；核心为 Can Celik（仓库作者），机器人 kangal-bot 管文档，外部零散贡献（akbash 等）。
- **Issue**：open issues 345。
- **Release 节奏**：v0.9.3 / v0.9.2（2026-09-29）+ 几乎每日 preview build（preview-2026-10-12-…）。
- **采用量**：herdr.dev 首页自报 43,005 stars、1,379,949 installs、1,548 社区插件、22 agents detected。
来源：GitHub API `repos/herdrdev/herdr`（2026-10-13 实测）

---

## 8. 对 agentor 当前模型的检验

agentor 当前四要素：任务卡列表 / 一次性 prompt（`claude -p` 非交互）/ 只读终端输出 / diff-评审-合并。

| agentor 现状 | herdr 怎么做 | 判断 |
|---|---|---|
| 任务卡列表 | Workspace→Tab→Pane 层级，侧栏把 agent 状态 rollup 上来（blocked/working/idle/done） | herdr 的「任务」就是 workspace/pane，状态自报向上聚合，比平铺任务卡更可观测 |
| 一次性 prompt（claude -p 非交互） | attach 进活 PTY 持续对话；`agent.prompt` 可下发并 `--until done/blocked` 等待 | herdr 把 agent 当长驻可对话同事；agentor 的 `claude -p` 是 fire-and-forget，再次相反 |
| 只读终端输出 | **server 持有真 PTY，可写、可 split、detach 不死、重启 resume 续接** | herdr 是 agentor「只读终端」的终极反面——它把 PTY 托管做成核心卖点 |
| diff-评审-合并 | **没有**。herdr 不做 diff/PR/评审 | herdr 主动不做评审层，专注「终端 runtime」。这给 agentor 留了差异化空间：评审闭环是 herdr 不碰的地方 |

**总判断**：herdr 是 agentor 最直接、最强的对手——同为「后台 server 持有终端 + 多 agent 并行 + worktree + 本地 API」，且它 43k star、YC、Rust 单二进制无 Electron。它的边界很清楚：**只做 runtime（终端/会话/状态/编排），不做 diff 评审、不做代码 review**。agentor 若正面硬刚「终端 runtime」几乎必输；差异点应放在 herdr 不做的评审闭环 + 规划层 + Go/MyGo 原生轻量分发。

---

## 9. 作为 agentor 运行时的可行性要点

若 agentor 考虑**直接复用 herdr 作为底层 runtime**（通过 socket API 驱动，而非自己重写 PTY 托管）：

- **API 覆盖面**：✅ 很全。workspace/tab/pane/worktree 增删改查、`pane.read`、`pane.send_text/send_keys`、`agent.prompt+wait`、`agent.explain`、事件订阅（worktree.created/opened/removed、agent_status_changed）、`session.snapshot` 对账——agentor 需要的「建任务→起 agent→读输出→下发→等完成→看状态」几乎都有现成方法，且 schema 可导出 JSON Schema。
- **稳定性**：⚠️ 协议仍在快速演进。herdr 自述 protocol stability 用 endpoint generation、方法会增删（外部 pane-graphics API 已移除）；v0.9.x 未到 1.0。`agent.explain`、live handoff 等新方法要求 server 版本够新。agentor 若依赖，需锁版本、对未知方法/字段做容错（官方建议 JSON 客户端忽略未知字段）。
- **许可**：✅ 友好。Apache-2.0 + 「仅按名链接接口不算衍生作品」的明文，agentor（MIT）作为独立进程通过本地 socket 调用 herdr server，**传染风险低**；但这是基于条文的推断，非 herdr 官方声明。
- **取舍提示**：复用 herdr = 把「终端 runtime」外包，agentor 专注上层（评审闭环/规划/GUI），代价是绑死 herdr 的协议与版本节奏，且丧失对 PTY 行为的完全控制。

---

## 截图清单
- herdr 官网 hero 为**视频**（https://github.com/user-attachments/assets/043ec09f-4bdd-41d5-aee0-8fda6b83e267，2.1MB MP4），无静态截图可下载，故未存图。
- 画面描述（来自 herdr.dev 首页 mock）：左侧 spaces 侧栏（herdr master / web-dashboard feat-usage-charts / data-pipeline backfill-events-v2），agents 分组列状态点（● working·claude / ○ idle·opencode / ◉ blocked·claude / ● done·codex），主区三个 pane 分别是活的 Claude Code TUI（含版本号 v2.1.198、rate-limit 行）、`bun run dev` 终端、codex 测试输出。
