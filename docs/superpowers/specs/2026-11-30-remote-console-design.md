# 远程控制台（手机 Web）设计

- 日期：2026-11-30
- 状态：待评审
- 目标版本：0.4.0

## 1. 目标

Hivetty 在 Mac 上运行时，用户能在手机浏览器里：

1. 给工作区里的 agent 派任务（新建任务、给已有 agent 发话）。
2. 看任务状态（进行中、等确认、做完、出错）和 agent 的最新回复。
3. 做评审（看 diff，通过或打回，打回意见用自然语言发回 agent）。

### 不在第一版范围内

- 中继服务与端到端加密（第二版）。
- 推送通知。
- 完整的交互终端、原始终端流。
- 行级批注。
- 在手机上合并、提交、创建 PR、归档工作区。
- 手输仓库路径。
- 一部手机管理多台 Mac。

## 2. 已确认的决策

| 问题 | 决策 |
|---|---|
| 远程入口 | 手机浏览器 Web 控制台 |
| 网络通路 | 第一版直连（Tailscale、局域网、VPN 任选），协议预留中继 |
| 终端形态 | 只看文字摘要，不渲染终端 |
| 评审范围 | 看 diff，通过或打回，打回意见为自然语言 |
| 通知 | 第一版不推送 |
| 网关位置 | 内置在 daemon 中，独立监听端口 |

## 3. 架构

```
手机浏览器 ──(Tailscale / 局域网)──▶ hivetty -daemon
                                     ├─ 127.0.0.1:18080   现有 API，供 GUI 使用，不变
                                     └─ <绑定 IP>:18090   远程网关（新增）
                                          ├─ GET /        内嵌手机网页
                                          ├─ POST /pair   用配对码换设备 token
                                          └─ GET /ws      WebSocket：握手、请求/响应、事件推送
                                                  └─ 进程内调用 WorkspaceManager
```

选择内置网关而不是给现有 `/api/v1` 加 token 对外开放，原因是现有 API 包含原始终端 WebSocket、执行命令、git 写操作等，暴露面过大；内置网关只开放清单内的方法。选择内置而不是独立进程，原因是少一个需要拉起、保活和升级的常驻进程，GUI 关闭后仍可用。

### 3.1 新增 `remote/` 包

| 文件 | 职责 | 依赖 |
|---|---|---|
| `config.go` | 读写远程访问配置（开关、绑定地址、端口、主机名白名单、daemon 密钥对） | 文件系统 |
| `devices.go` | 配对码的生成、校验与过期；设备 token 的签发、哈希校验、吊销 | `config.go` |
| `protocol.go` | 消息类型、握手、方法分发；只依赖 `Conn` 接口 | 无 |
| `handlers.go` | `Backend` 接口、每个协议方法的参数校验与映射 | `protocol.go` |
| `engine_backend.go` | 用 `engine.WorkspaceManager` 实现 `Backend`：大小上限、权限按键表与核对 | `handlers.go`、`engine` |
| `gateway.go` | HTTP 监听的启停与重试、Host/Origin 校验、限速、WebSocket 升级后适配成 `Conn` | 以上全部 |
| `local_api.go` | 状态汇总、配置校验、配对 URL、本机管理路由 | `gateway.go` |
| `web/` | 手机网页静态文件，`go:embed` 打包 | 无 |

两个关键接口：

```go
// Conn 是一条已建立的双向消息通道。直连时由 WebSocket 实现；
// 第二版中继由「中继连接 + 端到端解密」实现，协议与业务代码不变。
type Conn interface {
    ReadJSON(ctx context.Context, v any) error
    WriteJSON(ctx context.Context, v any) error
    Close(reason string) error
}

// Backend 是网关对 daemon 的全部依赖，由 *engine.WorkspaceManager 的薄适配实现，
// 测试中用假实现替换。
type Backend interface {
    List() []WorkspaceSummary
    Detail(wid string) (WorkspaceDetail, error)
    Create(req CreateRequest) (WorkspaceSummary, error)
    SendText(wid, text string) error
    SendKey(wid, key string, permissionSeq uint64) error
    Diff(wid string) (DiffView, error)
    Review(wid, verdict, note string) error
    Options() Options // 新建任务页的可选 agent 与仓库
    Subscribe() (<-chan Event, func())
}
```

### 3.2 接入 daemon

- `daemon_bootstrap.go` 的 `runDaemonMode` 与 `startEmbeddedDaemon`、`cmd/hivettyd/main.go` 在创建 `WorkspaceManager` 后调用 `remote.Start(ctx, backend, cfgPath)`。配置为开启时启动监听。
- 配置文件路径：`~/Library/Application Support/hivetty/remote-<listenAddr>.json`，与现有 `daemon-<listenAddr>.json` 同目录，权限 `0600`。
- 本地 API 新增管理接口，仅接受来自回环地址的请求：

| 方法与路径 | 作用 |
|---|---|
| `GET /api/v1/remote` | 当前状态：是否开启、绑定地址、是否监听成功及失败原因、设备列表、可选的本机 IP |
| `PUT /api/v1/remote` | 修改开关、绑定地址、端口、主机名白名单 |
| `POST /api/v1/remote/pairing` | 生成一次性配对码，返回配对 URL |
| `DELETE /api/v1/remote/devices/{id}` | 吊销设备 |

### 3.3 daemon 侧的四处配套改动

**屏幕文字。** 现有 `WorkspaceManager.Output` 是对原始字节流去 ANSI，全屏 TUI 会得到乱码。给 `pty.ScreenEmulator` 接口增加 `Text() string`，`engine/vtscreen` 转调 MyGo `Terminal.Text()`（返回屏幕与回滚区的渲染后文字）。`pty.Session` 新增 `ScreenText()`：有无头镜像时用 `Text()`，否则回退到现有去 ANSI 路径。

**保留 hooks 全文。** `engine/hooks.go` 目前把 `last_assistant_message` 和通知内容截成 80 个字符用于桌面通知。改为：

- `HookEvent` 增加 `FullMessage`（最后一条回复全文，上限 32 KB）与 `PermissionTool`、`PermissionInput`（权限请求的工具名与参数摘要，摘要上限 2 KB）。
- 工作区状态增加 `LastAgentMessage` 与 `Permission{Seq, Tool, Input, At}`。每收到一次 `PermissionRequest`，`Seq` 加一；状态离开 `blocked` 时清空。
- 这两个字段不写入持久化状态文件，只在内存中保留。
- 现有 80 字符截断的通知行为不变。

**新建工作区时自动提交任务描述。** 现有 `WorkspaceManager.Create` 只把 `Prompt` 预填进终端、不按回车，留给 Mac 上的用户确认。远程派任务没有人在终端前，所以 `CreateWorkspaceRequest` 增加 `SubmitPrompt bool`，为真时预填后自动回车；默认行为不变。

**启动确认对话框出现时暂不投递任务描述。** Claude Code 在新目录里（每个新 worktree 都是）会先问「是否信任此目录」，默认选中「No, exit」。此时投递任务描述会被对话框吃掉，自动提交的回车还会直接选中「退出」。`Create` 在投递前检查当前屏幕：有这类对话框时一直等到它消失（最长 30 分钟），终端重新就绪后再投递。等待期间工作区状态为 `blocked`，用户在 Mac 或手机上（按 ↓ 再按回车）回答即可。没有屏幕仿真器时读不到当前屏幕，保持原有行为。

### 3.4 GUI 设置

设置弹窗（`font.go` 的 `fontSettingsModal`）的分段控件增加第三项「远程访问」，新文件 `remote_settings.go`：

- 开关。
- 绑定地址下拉：列出本机非回环 IPv4 地址，标注类型（`100.64.0.0/10` 标为 Tailscale，私有网段标为局域网）。选择局域网地址时显示警告：「同一网络内的其他人可能嗅探到访问凭据和代码，建议使用 Tailscale」。
- 监听状态与失败原因。
- 「添加设备」：调用配对接口，显示二维码与可复制的链接，倒计时 5 分钟。二维码用 `rsc.io/qr` 生成位图。
- 已配对设备列表：设备名、配对时间、最近使用时间、吊销按钮。

## 4. 协议与安全

### 4.1 配对

1. 用户在 Mac 上点「添加设备」。daemon 生成 128 位随机配对码，内存中保存，5 分钟过期，单次有效。同一时间只保留最新的一个配对码。
2. 二维码内容：`http://<绑定地址>:<端口>/#pair=<配对码>&pk=<daemon 公钥>`。参数在 URL 片段中，不会发送给服务器，也不进日志。
3. 手机打开页面，页面读取片段后立即从地址栏清除，向 `POST /pair` 提交 `{code, device_name}`。
4. daemon 校验配对码，签发 256 位随机设备 token，返回 `{device_id, token}`。daemon 只保存 token 的 SHA-256、设备名、配对时间。
5. 页面把 token 与 daemon 公钥存入 `localStorage`。

daemon 公钥：首次启用远程访问时生成 X25519 密钥对，私钥存配置文件。第一版不使用，仅随配对下发，使第二版启用中继时无需重新配对。

`POST /pair` 的限速：每个来源 IP 每分钟最多 5 次；配对码校验失败 5 次后该配对码作废。

### 4.2 握手

WebSocket 建立后，客户端的第一条消息必须是：

```json
{"type":"hello","v":1,"token":"<设备 token>","features":[]}
```

- 5 秒内未收到合法 `hello`，关闭连接。握手通过之前 daemon 不发送任何数据。
- 通过后回复 `{"type":"ready","v":1,"features":[...],"server":{"version":"0.4.0"}}`。`features` 列出 daemon 支持的可选能力，目前只有 `images`（能收图片附件，见第 12 节）；页面按它决定显示哪些功能，旧 daemon 不带这一项时页面不显示附图按钮。
- token 不匹配：回复 `{"type":"error","code":"unauthorized"}` 并关闭。每个来源 IP 连续失败 10 次后，拒绝该 IP 的新连接 1 分钟。
- 协议版本不支持：回复 `{"type":"error","code":"version_unsupported","min":1,"max":1}` 并关闭。
- token 比较使用常数时间比较。

### 4.3 消息

```json
// 请求
{"id":7,"method":"workspace.detail","params":{"wid":"ws-80ed7d39"}}
// 响应
{"id":7,"result":{...}}
{"id":7,"error":{"code":"not_found","message":"工作区不存在"}}
// 推送
{"event":"workspace.changed","data":{"wid":"ws-80ed7d39"}}
```

方法清单（不在清单内的方法返回 `unknown_method`）：

| 方法 | 参数 | 结果 |
|---|---|---|
| `workspaces.list` | 无 | 工作区摘要数组 |
| `workspace.detail` | `wid` | 详情：摘要 + `last_message` + `permission` + `screen_text` |
| `workspace.create` | `repo_id`、`agent`、`worktree`、`prompt`、可选 `images` | 新工作区摘要 |
| `workspace.send` | `wid`、`text`、可选 `images`（带图时 `text` 可以为空） | 空 |
| `workspace.key` | `wid`、`key`、可选 `permission_seq` | 空 |
| `workspace.diff` | `wid` | 文件列表，每项含路径、增删行数、diff 文本、是否截断 |
| `workspace.review` | `wid`、`verdict`（`approved`/`rejected`）、`note` | 空 |
| `options.get` | 无 | 可选的 agent 列表与仓库列表 |
| `image.upload` | `upload`、`offset`、`total`、`data`（base64） | `received`；收齐时加上图片 `id` |

工作区摘要字段：`wid`、`name`、`repo`、`branch`、`agent`（正在干活的 agent：优先取 hook 或进程探测到的，其次才是创建工作区时选的，所以在 shell 工作区里手动启动的 Claude Code 也是 `claude`）、`agent_label`（给人看的名字，如 `Claude Code`；纯终端是「终端」）、`state`（`working`/`blocked`/`done`/`idle`/`error`/`exited`）、`state_detail`、`state_at`、`last_line`（最后一句话，单行，120 字符以内）、`diff_add`、`diff_del`、`review_state`、`alive`。

事件：

| 事件 | 触发 | 数据 |
|---|---|---|
| `workspace.changed` | 状态、通知、评审状态、diff 统计变化 | 完整的工作区摘要 |
| `workspace.added` | 新建 | 完整的工作区摘要 |
| `workspace.removed` | 归档 | `wid` |

由现有 `WorkspaceManager.SubscribeEvents` 的事件映射而来。屏幕文字不随事件推送，页面在详情页打开时、收到该工作区的 `workspace.changed` 时拉取，并做 1 秒节流。

daemon 只在状态变化时发事件：agent 持续输出时状态一直是 `working`，不会有事件；靠输出推断的状态也只在被读取时才计算。所以页面可见且已连接时还要定时拉取：详情页每 3 秒一次 `workspace.detail`，列表页每 6 秒一次 `workspaces.list`。返回内容与上次相同时不更新 DOM。

方法到现有能力的映射：

- `workspace.send` → `WorkspaceManager.Input`，`Paste: true, Submit: true`，目标为工作区的 agent 终端。
- `workspace.key` → `Input` 写入对应的按键序列。`key` 只接受 `enter`、`esc`、`up`、`down`、`ctrl-c`、`backspace`（DEL，0x7f）、`ctrl-u`（清掉当前输入行，用来一次删掉用 ↑ 调出来的历史）、`1` 至 `9`、`allow`、`deny`。
- `workspace.review` → `approved` 调用 `SetReview`；`rejected` 调用 `SetReview` 后再调用 `SendBack(wid, nil, note, true)`。`rejected` 时 `note` 不能为空。
- `workspace.create` → `WorkspaceManager.Create`。`repo_id` 是 `options.get` 返回的仓库条目标识，由 daemon 解析为路径。也可以改传 `dir`：家目录下、不隐藏的文件夹（来自 `fs.list`），规则见 [手机新建任务时选 Mac 上的目录](2026-12-05-phone-folder-picker-design.md)。
- `image.upload` 与 `images` 参数见第 12 节。
- `options.get` 的仓库列表：daemon 的默认仓库加上现有工作区的 `RepoRoot`，按解析符号链接后的真实路径去重（macOS 上 `/tmp` 与 `/private/tmp` 是同一个目录）。

### 4.4 权限确认按钮

`workspace.key` 的 `allow` 与 `deny`：

1. 必须带 `permission_seq`。`Backend.SendKey` 在工作区锁内核对它等于当前的 `Permission.Seq` 且状态仍为 `blocked`，核对与写入按键是同一个临界区；不满足时返回 `ErrStale`，不发任何按键，handler 映射为 `stale`。
2. 按 agent 查按键表得到要发送的序列。按键表只包含实现时逐一验证过的 agent。
3. 工作区详情里的 `permission` 对象带 `can_decide` 字段：agent 在按键表中时为 `true`，页面才显示「允许 / 拒绝」；否则只显示权限内容，由用户用按键栏自行操作。

实测结果（2026-11-30，Claude Code 2.1.332）：确认提示是带编号的选项列表，按 `1` 选中「Yes」并执行，按 `Esc` 取消且不执行；按键表收录 `claude`（允许 `1`，拒绝 `Esc`）。Codex 的通知里不带工具名，daemon 不为它生成权限请求，未收录。用户开着 Claude Code 的 auto mode 时，安全的操作不会弹确认，这两个按钮很少出现。

验证方式上的约束：不能用真实 HOME 另起一个 daemon 来测，因为 hooks 包装脚本写在按用户共享的 `~/Library/Caches/hivetty/shims`，会影响正在使用的 Hivetty。实测是在伪终端里直接运行真实的 `claude` 完成的。

### 4.5 防护

- 默认关闭。只监听用户选定的单个 IP，不监听 `0.0.0.0`。
- Host 校验：HTTP 请求与 WebSocket 升级的 `Host` 必须是 `<绑定 IP>:<端口>` 或配置的主机名白名单之一，否则 403。白名单默认为空，为以后接 `tailscale serve` 预留。
- Origin 校验：WebSocket 升级与 `POST /pair` 的 `Origin` 必须与 `Host` 同源。
- 响应头：`Content-Security-Policy: default-src 'self'; connect-src 'self'`，`X-Content-Type-Options: nosniff`，`Referrer-Policy: no-referrer`，`Cache-Control: no-store`（`/pair` 与 `/ws`）。
- 入站消息上限 64 KB。每个连接每秒最多 20 个请求。
- 吊销设备时，关闭该设备的全部现有连接。

### 4.6 已知限制

- **配对设备等于完全控制。** 能给 agent 发话就能让它以用户身份在 Mac 上执行任意操作。设备 token 的分量等同于 Mac 的登录权限。设置页在「添加设备」处写明这一点。
- **直连是明文 HTTP。** 经 Tailscale 时由 WireGuard 加密；经普通局域网时，同网络的人可以嗅探 token 与代码。第一版以设置页警告的方式处理，应用层加密随第二版中继一起做。
- **`http://IP` 不是安全上下文。** 浏览器不提供 Service Worker、Web Push 与 `crypto.subtle`。因此第一版没有离线能力和推送；第二版中继的网页由 HTTPS 提供，不受此限。

## 5. 手机页面

单页应用，原生 JS 与 CSS，无构建步骤，中文界面，跟随系统深浅色。提供 `manifest.webmanifest`，可添加到主屏幕。

### 5.1 页面

**列表（首页）**
- 分组排序：等你处理（`blocked`、`error`）→ 做完待评审（`done` 且有改动、未评审）→ 进行中（`working`）→ 其余。组内按 `state_at` 倒序。
- 卡片：名称、agent 标签（`agent_label`，与状态并排，一眼看出是谁在干活）、状态、仓库与分支、最后一句话、增删行数。
- 顶部：连接状态；右上角「新建任务」。

**详情**
- 状态条：状态、持续时间、原因。
- 权限卡片（仅 `blocked` 且有 `permission` 时）：工具名、参数摘要；`can_decide` 为真时显示「允许 / 拒绝」。
- 最新回复：`last_message` 全文，纯文本，保留换行。为空时不显示该区块。
- 屏幕文字：默认折叠；没有 `last_message` 时默认展开。等宽字体，横向滚动，只取最后 200 行。
- 按键栏：回车、退格、上、下、Esc、清行、Ctrl+C。
- 按键、发消息、允许 / 拒绝之后，页面显示「等待终端…」并密集地取屏幕文字（约 120 ms 起，逐步放慢），内容一变就停，约 3 秒没变化则放弃；不必等下一次定时刷新。按键时自动展开「屏幕文字」，因为按键的结果只能在那里看到。
- 输入框与发送按钮。
- 「查看改动」按钮，带增删行数。

**改动与评审**
- 文件列表，带增删行数；点开显示带颜色的统一格式 diff。
- 单个文件 diff 超过 200 KB 时只返回前 200 KB，并标记截断，页面提示到 Mac 上查看。
- 底部：「通过」「打回」。打回弹出输入框，内容必填。

**新建任务**
- 仓库（下拉，来自 `options.get`）、agent（下拉）、是否开独立 worktree（git 仓库默认开）、任务描述（必填）。
- 分支名由 daemon 按现有规则自动生成。

### 5.2 客户端行为

- 启动：有配对片段则走配对；有 token 则连接；都没有则显示「请在 Mac 上的 Hivetty 设置中添加设备并扫码」。
- 断线重连：间隔 1、2、4、8 秒，之后固定 15 秒。重连成功后重新拉取列表与当前页数据。
- 请求超时 15 秒，显示可重试的错误。
- 收到 `unauthorized`：清除本地 token，显示「此设备已被移除，请重新配对」。
- 收到 `version_unsupported`：提示刷新页面。
- 所有来自 daemon 的文本用 `textContent` 写入，不拼 HTML。
- 页面可见且已连接时定时刷新当前页面的数据（见 4.3）；重绘同一页面时保留滚动位置。
- `index.html` 声明空图标（`<link rel="icon" href="data:,">`），避免浏览器请求 `/favicon.ico` 得到 404。

## 6. 错误处理

| 情况 | 处理 |
|---|---|
| 端口被占用，或绑定的 IP 不存在 | 网关启动失败不影响 daemon。每 10 秒重试一次，成功后自动恢复。失败原因通过 `GET /api/v1/remote` 给到 GUI |
| 配置文件损坏 | 按「远程访问关闭」处理，记日志，不删除也不覆盖原文件，直到用户在 GUI 中重新保存 |
| 连接的发送队列积压 | 每连接队列上限 256 条，满则关闭连接，客户端重连后整体刷新 |
| 工作区不存在或已归档 | 返回 `not_found` |
| agent 终端已退出 | `workspace.send` 与 `workspace.key` 返回 `terminal_exited` |
| 权限请求已变化 | 返回 `stale`，页面刷新详情 |
| daemon 关闭 | 网关随 `ctx` 取消而关闭，连接收到正常关闭帧 |

错误码：`unauthorized`、`version_unsupported`、`unknown_method`、`bad_params`、`not_found`、`terminal_exited`、`stale`、`rate_limited`、`too_large`、`internal`。

## 7. 测试

**`remote` 包单测**
- 配对码：单次有效；过期失效；失败 5 次作废；新配对码使旧的失效。
- 设备：配置文件中只有 token 哈希；吊销后 token 失效且现有连接被关闭。
- 握手：通过前不写任何数据；5 秒超时关闭；token 错误返回 `unauthorized`；版本不支持返回 `version_unsupported`；连续失败后限速。
- 分发：未知方法、参数缺失、消息过大。
- 每个 handler 对假 `Backend` 的调用与结果映射。
- `workspace.key`：`allow`/`deny` 缺少 `permission_seq` 返回 `bad_params`；`Backend.SendKey` 返回 `ErrStale` 时映射为 `stale`；不在允许列表里的 `key` 返回 `bad_params`。
- `workspace.review`：`rejected` 且 `note` 为空返回 `bad_params`；非空时先设评审状态再发回。
- 协议层全部用内存 `Conn` 测试。

**网关集成测试**
- 用 `httptest` 启动网关，用真实 WebSocket 客户端走完整流程：配对、握手、列表、发消息、收到事件。
- Host 不在允许范围返回 403；Origin 不同源时拒绝升级。
- 绑定失败后重试成功。

**daemon 侧**
- `vtscreen`：喂入含光标移动、清屏、备用屏幕的序列，断言 `Text()` 结果。
- `pty.Session.ScreenText`：无镜像时回退到去 ANSI 路径。
- hooks：`Stop` 保留回复全文且通知仍截成 80 字符；`PermissionRequest` 递增 `Seq`；离开 `blocked` 后清空 `Permission`。
- `Backend` 适配层的 `SendKey`：`permission_seq` 不匹配或状态非 `blocked` 时返回 `ErrStale`，且终端没有收到任何字节。
- 本地管理接口：非回环来源被拒绝。

**GUI**
- 用现有 MyGo 测试方式测「远程访问」分页：开关、局域网地址的警告、配对码显示、设备列表与吊销。

**网页**
- 在手机尺寸的浏览器里按验收清单逐页走查。
- 发版前由用户用真手机扫码实测一次。

## 8. 交付顺序

1. `remote` 包：配置、设备、协议、handler、网关；本地管理接口；接入两条 daemon 启动路径。
2. daemon 配套：`ScreenText`、hooks 全文与权限信息；权限按键表的验证。
3. 手机网页四个页面。
4. GUI「远程访问」设置分页与二维码。
5. README、CHANGELOG，按 0.4.0 发版。

升级说明：远程网关在 daemon 进程内，用户升级后需要重启 daemon 才生效。

## 9. 第二版方向（不属于本设计的实现范围）

- 中继：已实现，见第 11 节。
- Web Push 通知：已实现，见 [手机推送通知](2026-12-05-phone-push-design.md)。
- 通过 hook 等待手机决定的权限确认方式，替代发按键。

## 10. 参考

- Paseo（`getpaseo/paseo`）：daemon 加 WebSocket，直连与中继共用协议，配对链接片段携带 daemon 公钥，握手完成前不处理应用消息，Host 白名单防 DNS 重绑定。
- VibeTunnel（`amantus-ai/vibetunnel`）：直连为主，可由 `tailscale serve` 代理出 HTTPS，daemon 只监听回环地址。
- Happy（`slopus/happy`）：仅中继，服务器存客户端加密后的数据。

## 11. 中继（第二版，已实现）

目标：手机和 Mac 不在同一个网络、也没有 Tailscale 时仍然能用，并且不依赖任何第三方账号体系。

### 11.1 组成

- **中继**（`relay/`）：一个 Cloudflare Worker 加一个 Durable Object 类 `Room`，由用户部署在自己的账号下。每台 Mac 一个房间。中继不保存任何状态，空闲时休眠。它同时提供手机页面（就是 `remote/web/` 那一份），因此页面是 HTTPS，可以使用 `crypto.subtle`。
- **daemon**（`remote/relay.go`）：配置了中继地址后主动连到 `wss://<中继>/v1/daemon/<房间号>`，断开后按 1、2、4、8、15、30 秒退避重连，每 25 秒发一次 WebSocket ping。Mac 不开入站端口。
- **手机页面**（`remote/web/relay.js`）：连到 `wss://<中继>/v1/client/<房间号>`，握手后把原来的 JSON 消息放进加密通道，协议层与业务代码不变。

### 11.2 房间与鉴权

- daemon 首次保存中继地址时生成 256 位的房间密钥，存配置文件。**房间号 = base64url(SHA-256(房间密钥))**。
- daemon 连接时出示 `Authorization: Bearer <房间密钥>`，Worker 重算哈希核对。手机只知道房间号，冒充不了 daemon；Worker 不需要存任何东西。
- 部署中继时可以设置 `ACCESS_KEY`。设置后 daemon 还要带 `X-Relay-Key`，避免别人把这个中继拿去给自己的 Hivetty 用。
- 手机一侧的连接不做鉴权（浏览器的 WebSocket 加不了请求头），只校验 `Origin` 必须是中继自己。它的身份由隧道里的握手和 token 来认。
- 同一个房间来了新的 daemon 连接时，旧连接被顶替（关闭码 4000），房间里的手机全部断开重连。

### 11.3 中继上的帧

daemon 与中继之间一条 WebSocket，承载多台手机的虚连接。每个二进制帧：`[1 字节类型][4 字节连接号，大端][载荷]`。

| 类型 | 方向 | 含义 |
|---|---|---|
| 1 open | 中继 → daemon | 有手机连进来，连接号由中继随机分配 |
| 2 data | 双向 | 载荷是手机那条连接上的一个二进制消息，原样转发 |
| 3 close | 双向 | 这条虚连接结束 |

手机一侧看到的关闭码：4001 = 这台 Mac 现在没连着中继（页面显示「Mac 不在线」并继续重试），4002 = daemon 断开了它（握手失败、设备被移除等），4003 = 房间已满（每个房间最多 16 台手机）。

### 11.4 端到端加密

- `Noise_NK_25519_AESGCM_SHA256`。手机是发起方，在配对链接里拿到 daemon 的静态公钥；daemon 是应答方。握手的 prologue 是 `hivetty-relay-v1:<房间号>`，握手包换个房间重放不会成功。
- 选 AES-GCM 而不是 ChaCha20-Poly1305，是因为浏览器的 WebCrypto 只有前者。daemon 端用 `flynn/noise`，页面端手写在 `relay.js` 里（X25519、HKDF、AES-GCM 都调用 WebCrypto），两边的互通由 `TestRelayWebClientInteroperatesWithDaemon` 用 Node 实际握手来保证。
- 握手只证明「对面是 daemon」。手机是谁，仍由隧道里的 `hello`（设备 token）来认。握手包解不开时 daemon 直接断开，不回任何内容。
- Noise 单条消息上限 65535 字节，而一份 Diff 可能更大，所以明文分块：每个密文包解开后的第一个字节是标志（0 = 这条消息结束，1 = 后面还有），每块最多 60000 字节。daemon 入站仍按直连的上限处理（拼起来超过 128 KB 断开，参数超过 64 KB 返回 `too_large`）。

### 11.5 经中继配对

- 配对链接：`https://<中继>/#pair=<配对码>&pk=<daemon 公钥>&room=<房间号>`。和直连一样，参数在 URL 片段里，不会发给中继。
- 页面来自中继，所以配对码不走 HTTP：页面先建立加密通道，在通道里发 `{type:"pair", code, device_name}`，daemon 回 `{type:"paired", device_id, token}`，然后照常 `hello`。配对码无效时回 `{type:"error", code:"pairing_invalid"}`。
- 中继上看不到来源 IP，隧道里的配对请求共用每分钟 5 次的限额。
- 直连与中继的设备共用同一份设备列表；但两者是不同的网页来源，`localStorage` 不通，所以同一部手机要分别配对。

### 11.6 设置与本机接口

- 配置新增 `relay_url`、`relay_secret`、`relay_key`。`PUT /api/v1/remote` 新增可选的 `relay_url`、`relay_key`，不带表示不改，旧版 GUI 保存时不会清掉中继设置。状态新增 `relay_url`、`relay_key_set`、`relay_connected`、`relay_error`。
- `POST /api/v1/remote/pairing` 接受 `{"via":"direct"|"relay"}`；不带时优先直连。
- 中继地址必须是 `https://`，只填到域名；只有回环地址允许 `http://`，供 `wrangler dev` 调试。
- 开启远程访问不再要求绑定地址：有中继地址即可，此时不监听任何端口。

### 11.7 已知限制

- **页面由中继提供。** 端到端加密防的是中继窥探流量，但中继可以下发被改过的页面，所以中继必须部署在用户自己信任的账号下。这是所有网页端到端加密的共同限制。
- **知道房间号的人可以占满房间。** 房间号出现在配对链接里。每个房间最多 16 条连接，握手 10 秒内不完成会被断开，但持续占位仍可能让正常的手机连不进来。
- **页面版本跟着中继走。** daemon 升级后，中继上的页面要重新部署才会更新；协议版本不匹配时页面会提示。
- 需要较新的浏览器：WebCrypto 的 X25519 在 Chrome 133、Safari 17、Firefox 130 之后可用。不支持时页面会提示升级。
- **`workers.dev` 在中国大陆通常打不开。** 国内使用要给 Worker 绑一个托管在同一个 Cloudflare 账号下的域名（`wrangler deploy --domain`）。Cloudflare 在国内的线路质量一般，延迟较高，但文字控制台够用。

## 12. 图片附件（已实现）

目标：在手机上给 agent 发截图、照片，和在 Mac 上把图片拖进 Claude Code 一样。详情页的输入框和新建任务页都能附图，一条消息最多 4 张，可以只发图不写字。

### 12.1 上传

- 手机先压缩：长边缩到 2048 像素以内，转成 JPEG（质量 0.85）。重新编码顺带去掉 EXIF（拍摄位置等）；浏览器按 EXIF 摆正方向后再画，竖拍的照片不会躺倒。透明部分填白色。页面的 CSP 不允许 `blob:` 图片地址，所以文件读成 `data:` 地址再交给 `<img>` 解码。
- 再分块上传：每块 44 KiB，base64 后参数约 60 KB，在 64 KB 的参数上限以内，直连和中继（明文按 60000 字节分包）都不用改。一次只传一块，相邻两块至少隔 60 ms；被限速（`rate_limited`）时等 1 秒重传这一块，最多 3 次。多张图排队，一张失败不影响下一张。
- `image.upload` 的参数：`upload` 是页面为这张图随机生成的编号（8 到 64 位字母、数字、`-`、`_`），`offset` 是这一块在整张图里的位置，`total` 是整张图的字节数，`data` 是这一块的 base64。`offset` 为 0 时重新开始这张图；其它块的 `offset` 必须正好等于已收到的字节数，否则返回 `bad_params`（「上传中断了，请重新添加图片」）。
- 收齐后 daemon 按内容识别格式，只接受 JPEG、PNG、GIF、WebP，存为 `$TMPDIR/hivetty-paste/phone-<时间>-<8 位随机>.<扩展名>`（目录 0700，文件 0600，不覆盖已有文件），返回的 `id` 就是这个文件名。
- 上限：单张 8 MB（超过返回 `too_large`），同时进行中的上传 4 个，5 分钟没有新数据的上传作废。存下的图片 24 小时后删除（每次保存时顺带清理）。

### 12.2 发给 agent

- `workspace.send` 与 `workspace.create` 的 `images` 是图片 `id` 数组。daemon 只认自己生成的文件名，并检查文件仍在、是普通文件，客户端不能借此指定任意路径；过期或不存在时返回 `bad_params`（「图片已过期，请重新添加」），这时不会往终端写任何东西。
- 写进终端的顺序：每张图片的路径单独作为一次括号粘贴（bracketed paste），每次之后等 100 ms，再粘贴文字，30 ms 后按回车。实测 Claude Code 只有在一次粘贴里只有一个图片路径时才会把它变成 `[Image #N]` 附件，路径和文字粘在一起则原样当文字；处理一次粘贴约 20 到 40 ms。Codex 按其源码也是整段粘贴只有一个路径时才当图片（尚未实测）。
- 新建任务时，图片和任务描述在 agent 就绪后按同样的顺序写入。

### 12.3 页面

- 选图后立即压缩、上传，缩略图显示在输入框上方：上传中盖一层深色并显示进度百分比，失败时红色并显示 ↻，点它重传；右上角 × 移除。
- 按发送或开始时，先等图片传完；有图片没传上去就不发，提示「有图片没传上去：点它重传，或者删掉」。发送成功后清空附图。
- 纯终端（`shell`）工作区的详情页不显示附图按钮。切换到另一台 Mac 时附图清空。
- 中继提供的是 `remote/web/` 那一份页面，自己部署了中继的需要重新部署，手机上才有附图按钮。
