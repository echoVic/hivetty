# 手机推送通知 设计

- 日期：2026-12-05
- 状态：待评审
- 依赖：远程控制台（[2026-11-30-remote-console-design.md](2026-11-30-remote-console-design.md)，尤其是第 11 节中继）

## 1. 目标

agent 等你确认或做完时，手机即使没开着远程控制台也能收到系统通知；点通知直接打开对应 Mac 的那个工作区。

### 不在范围内

- 直连（`http://IP`）时推送：浏览器只在安全上下文（HTTPS 或 localhost）里提供 Service Worker 和 Web Push。
- 第三方推送服务（Bark、ntfy 等）。
- 在通知上直接「允许 / 拒绝」（通知按钮操作）。
- Mac 睡眠或离线时的推送：发送方是 Mac 上的 daemon。

## 2. 已确认的决策

| 问题 | 决策 |
|---|---|
| 发送方 | Mac 上的 daemon 直接发标准 Web Push 给推送服务（Apple / Google / Mozilla），内容端到端加密；中继不参与 |
| 推哪些事件 | 等你处理 + 做完，与桌面通知一致；子 agent 做完、Claude 闲置 60 秒的提醒不推 |
| 什么时候不推 | 这部手机正开着控制台且在前台 |
| 通知内容 | 「工作区名 · agent」+ 原因或最后一句回复的首行（80 字） |
| 多台 Mac | 签名密钥由手机生成，经端到端加密通道交给每台配对的 Mac，共用一份订阅 |
| 同一工作区的连续变化 | 1.5 秒内合并成一条；手机上新通知替换同一工作区的旧通知 |

## 3. 背景与约束

- **推送只在 HTTPS 页面可用。** 经中继访问时页面由中继以 HTTPS 提供，可以推送；直连不行。
- **iPhone 必须「添加到主屏幕」**（iOS 16.4+），并从主屏幕打开，才能申请通知权限；权限申请必须由用户点按触发（WebKit：Web Push for Web Apps on iOS and iPadOS）。Android Chrome 和桌面浏览器在普通标签页里即可。
- **iOS 主屏幕应用与 Safari 是否共享 `localStorage` 没有官方说明。** 不共享时主屏幕应用里没有配对信息，而扫配对二维码打开的是 Safari，所以主屏幕应用需要另一条配对途径（第 7.3 节）。
- **一个网页来源只能有一份推送订阅**，绑定一把签名公钥（VAPID）。经同一个中继访问的几台 Mac 共用一个网页来源（远程控制台 §11.5、`macs.js`），所以不能每台 Mac 各用自己的签名密钥。
- **推送服务要求每条推送都显示通知**（iOS 不允许静默推送），所以「不推」只能在 daemon 这一侧决定，不能在手机上收到后丢掉。

## 4. 架构

```
agent hook ─▶ engine：工作区通知（带「是否推送」）─▶ EventNotification
                                                      │
                              remote.Notifier（合并 1.5 s、跳过前台设备、限速）
                                                      │
                        webpush：RFC 8291 加密 + RFC 8292 签名，HTTPS POST
                                                      ▼
                         推送服务（*.push.apple.com / fcm.googleapis.com / …）
                                                      ▼
                    手机 sw.js：显示通知；点通知 → 打开那台 Mac 的那个工作区
```

订阅的建立走已有的端到端加密通道：

```
手机页面 ──开启通知──▶ 生成签名密钥（只一次）＋ pushManager.subscribe
        ──push.register（端点、p256dh、auth、签名密钥对）──▶ 每台配对的 Mac
```

### 4.1 新增与改动的文件

| 文件 | 职责 |
|---|---|
| `engine/hooks.go`、`engine/workspace.go` | 通知带「是否推送」；`EventNotification` 的 `Data` 增加 `push` |
| `server/workspaces.go`、`client/workspaces.go` | `POST /workspaces/{wid}/notify` 可带 `"push": false`；Mac 界面转述通知时带上它 |
| `remote/webpush.go` | Web Push 消息加密（RFC 8291 `aes128gcm`）与 VAPID 签名（RFC 8292，ES256），发送一条推送；只用标准库 |
| `remote/notifier.go` | 订阅通知事件，合并、筛设备、限速，组装内容，调用 `webpush` 发送并处理结果 |
| `remote/config.go` | `Device` 增加 `Push *PushSubscription` |
| `remote/handlers.go`、`remote/protocol.go`、`remote/session.go` | 新方法 `push.register`、`push.unregister`、`push.test`、`client.visibility`；握手后把这条连接的会话（设备、前台状态、最近请求时间）放进 `ctx`；能力 `push` |
| `remote/gateway.go` | 连接登记表按会话判断一台设备是否在前台 |
| `remote/local_api.go` | 设备列表增加 `push` 字段 |
| `remote_settings.go` | 已配对设备旁标「通知」 |
| `remote/web/sw.js` | Service Worker：显示通知、点通知打开工作区 |
| `remote/web/push.js` | 页面侧：签名密钥、订阅、向各台 Mac 注册、开关状态 |
| `remote/web/app.js`、`app.css`、`i18n.js` | 新增设置页（`#/settings`）：「通知」区块、iOS 引导、「粘贴配对链接」；打开指定工作区 |
| `remote/web/manifest.webmanifest`、`index.html`、图标 | 加 `id`、图标（192、512），`apple-touch-icon`（180） |

## 5. daemon

### 5.1 哪些通知推送

engine 里工作区通知的来源不变，`HookEvent` 增加 `NoPush bool`，`EventNotification` 的 `Data` 增加 `"push": true/false`：

| 来源 | 桌面通知 | 推送 |
|---|---|---|
| Claude `PermissionRequest` | 是 | 是（等你处理） |
| Claude `Notification`：`permission_prompt`、`elicitation_dialog` | 是 | 是（等你处理） |
| Claude `Notification`：`idle_prompt`（做完后闲置 60 秒的提醒） | 是 | **否** |
| Claude `Notification`：其他类型 | 是 | 是 |
| Claude `Stop` | 是 | 是（做完） |
| Claude `SubagentStop` | 是 | **否** |
| Codex `agent-turn-complete` | 是 | 是（做完） |
| Codex 审批类 | 是 | 是（等你处理） |
| Codex 其他带消息的通知 | 是 | 是 |
| `hivetty notify` / `hivettyctl workspaces notify`（`WorkspaceManager.Notify`） | 是 | 是 |
| Worktree setup 失败、`.hivetty.json` 解析失败 | 是 | 是 |
| Mac 界面转述它自己显示过的通知（工作区转为等待确认、终端提醒；`client.NotifyWorkspace`） | 是 | **否** |

最后一行：Mac 上的界面发现工作区转为「等待确认」或终端响铃时，会调 `POST /workspaces/{wid}/notify` 给工作区记一条未读。这些通知的源头要么是 agent 的 hook（已经推过），要么只和 Mac 上的界面有关，所以界面调用时带 `"push": false`（`WorkspaceManager.NotifyWithoutPush`）。命令行的 `hivetty notify` 不带，照常推。

桌面通知的行为不变。

### 5.2 Notifier

- 随网关启动，经 `Backend.Notifications()` 收到 `EventNotification` 里 `push` 为真的通知。发送时远程访问没开（`Config.Enabled`）或没配中继就不发。
- **合并**：每个工作区一个 1.5 秒的计时器，计时器到期时发这个工作区最新的一条。Claude 对同一次权限请求先后发 `PermissionRequest` 与 `Notification(permission_prompt)`，合并后只推一次。
- **组装内容**（JSON，加密前不超过 3 KB）：

  ```json
  {"v":1,"mac":"<房间号>","wid":"ws-80ed7d39","name":"feat-login","agent":"Claude Code",
   "kind":"waiting","text":"等待权限确认: Bash","at":"2026-12-05T10:00:00Z"}
  ```

  - `mac` 是这台 Mac 的中继房间号，页面据此找到 `macs.js` 里的那台 Mac。
  - `kind`：工作区状态为 `blocked` 时 `waiting`，`done` 时 `done`，其余 `notify`。
  - `name` 取前 40 字，`text` 取通知正文单行前 80 字，`agent` 是 `agent_label`。
- **筛设备**：有 `Push` 订阅的设备，去掉「在前台」的设备。一台设备在前台 = 它至少有一条连接最近一次报告 `visible: true`，并且这条连接 15 秒内发过请求（页面在前台时每 3～6 秒轮询一次，见远程控制台 §4.3）。后一条防止 iOS 把页面挂起时没来得及报告「转到后台」而一直被当成在前台。
- **限速**：每台设备每分钟最多 30 条，超出的丢弃并记一条日志。
- **发送**：每台设备一个 goroutine 发送，HTTP 超时 10 秒。

### 5.3 webpush

- 加密：RFC 8291（`Content-Encoding: aes128gcm`），一条记录，记录大小 4096，填充分隔符 `0x02`。每条推送用新的临时 P-256 密钥和 16 字节随机盐；测试可注入二者。用 `crypto/ecdh`、`crypto/hkdf`、`crypto/aes`、`crypto/cipher`。
- 签名：RFC 8292。JWT 头 `{"typ":"JWT","alg":"ES256"}`，声明 `aud` = 推送端点的 `scheme://host`，`exp` = 现在 + 12 小时，`sub` = 中继地址（`https://…`；Apple 要求 `sub`）。`Authorization: vapid t=<JWT>, k=<公钥 base64url>`。用 `crypto/ecdsa`，签名转成 64 字节 `r||s`。
- 其他请求头：`TTL: 3600`（一小时内没送达的就不送了）；`Urgency: high`（`waiting`）或 `normal`；`Topic` = base64url(SHA-256(房间号 + 工作区 ID)) 的前 32 个字符，推送服务对同一 `Topic` 未送达的旧消息只保留最新一条。
- 结果处理：

  | 推送服务的回应 | 处理 |
  |---|---|
  | 201 | 成功 |
  | 404、410 | 订阅已失效：删除这台设备的 `Push` |
  | 413 | 内容过大（不应出现）：记日志 |
  | 429、5xx、网络错误 | 丢弃这一条，记日志，不重试 |
  | 其他 4xx | 记日志 |

### 5.4 端点白名单

`push.register` 的端点必须是 `https://`，主机属于已知的推送服务：`*.push.apple.com`、`fcm.googleapis.com`、`updates.push.services.mozilla.com`、`*.notify.windows.com`。daemon 不向其他地址发请求。

### 5.5 协议

握手通过后，`Serve` 把这条连接的会话（`Session`：设备、前台状态、最近请求时间）放进传给 `Dispatch` 的 `ctx`；设备取自它，不取自参数。

| 方法 | 参数 | 结果 |
|---|---|---|
| `push.register` | `endpoint`、`p256dh`、`auth`（base64url）、`vapid_public`（base64url，未压缩点 65 字节）、`vapid_private`（base64url，32 字节标量） | 空。同一设备重复注册覆盖旧的（幂等） |
| `push.unregister` | 无 | 空。删除这台设备的订阅 |
| `push.test` | 无 | 空。立即给这台设备发一条测试通知，不看前台状态与合并；这台设备没有订阅、没配中继或推送服务拒绝时返回错误 |
| `client.visibility` | `visible`（布尔） | 空。记在这条连接上 |

校验：`p256dh` 必须是合法的 P-256 点，`auth` 16 字节，`vapid_private` 与 `vapid_public` 必须是一对，端点符合第 5.4 节。不合法返回 `bad_params`。

能力：`Handlers.Features()` 增加 `push`。daemon 没配置中继地址时也声明（页面自己判断能否推送），但 Notifier 只给有订阅的设备发。

### 5.6 存储

`Device` 增加：

```go
type PushSubscription struct {
    Endpoint     string    `json:"endpoint"`
    P256dh       string    `json:"p256dh"`
    Auth         string    `json:"auth"`
    VAPIDPublic  string    `json:"vapid_public"`
    VAPIDPrivate string    `json:"vapid_private"`
    UpdatedAt    time.Time `json:"updated_at"`
}
```

存在远程访问配置文件里（已有，权限 `0600`）。移除设备时整条记录删除，订阅随之消失。`GET /api/v1/remote` 的设备列表增加 `push: bool`，不返回订阅内容。

## 6. 手机：Service Worker（`sw.js`）

- 页面加载时 `navigator.serviceWorker.register('sw.js')`（作用域为页面根目录）；只在 `isSecureContext` 时注册。
- `push`：解析内容，`importScripts('daemon_texts.js', 'i18n.js')` 后按手机语言组装：
  - 标题：`<name> · <agent>`。
  - 正文：`text` 经 `HVI18n.td` 翻译（daemon 给的固定句子有英文，agent 的原话原样显示）；`text` 为空时按 `kind` 用「等你确认」「已完成」。
  - `tag` = `<mac>:<wid>`（同一工作区的新通知替换旧的），`data` = `{mac, wid}`，图标用 manifest 的 192 图标。
  - 内容解析失败时仍显示一条「Hivetty 有新动态」，满足「每条推送都显示通知」。
- `notificationclick`：关闭通知；已有打开的页面就聚焦它并 `postMessage({open: {mac, wid}})`；没有就打开 `./#open=<mac>:<wid>`。
- `pushsubscriptionchange` 不处理：Service Worker 里没有到 Mac 的加密通道，换不了 Mac 上存的订阅。页面每次连上 Mac 都会核对订阅、没有就重新订一份再注册（第 7.2 节），浏览器换掉订阅后下次打开页面即恢复。

## 7. 手机：页面

### 7.1 设置里的「通知」区块

页面此前没有设置界面。新增设置页 `#/settings`（列表页标题栏的「⚙」进入），里面是「通知」区块和「添加 Mac」（第 7.3 节）。「通知」区块按情况显示：

| 情况 | 显示 |
|---|---|
| 不是 HTTPS，或当前这台 Mac 是直连的（包括 `localhost`） | 「经中继访问时才能开启通知」 |
| 浏览器不支持 Web Push，或 daemon 没有 `push` 能力 | 「这个浏览器或 Mac 上的 Hivetty 不支持通知」 |
| iPhone/iPad，不是从主屏幕打开 | 「先把这个页面添加到主屏幕：点分享按钮 → 添加到主屏幕，然后从主屏幕打开」 |
| 通知权限被拒绝 | 「通知被关掉了，到系统设置里允许 Hivetty 的通知」 |
| 可以开启 | 开关「通知」；开启后显示「发送测试通知」按钮 |

### 7.2 开启、注册、关闭（`push.js`）

- **开启**（用户点开关）：`Notification.requestPermission()` → 没有签名密钥时用 WebCrypto 生成 ECDSA P-256 密钥对，导出为 JWK 存 `localStorage` → `pushManager.subscribe({userVisibleOnly: true, applicationServerKey: 公钥})` → 向当前 Mac 发 `push.register` → 依次临时连一下列表里的其他 Mac，各发一次 `push.register` 后断开（连不上的跳过，下次连上时补）。
- **每次连上一台 Mac**：开关是开着的并且有订阅时，重新发一次 `push.register`（幂等）。这同时处理了后来配对的 Mac、浏览器更换了订阅、Mac 上被删掉的订阅。
- **关闭**：`subscription.unsubscribe()`，向当前 Mac 发 `push.unregister`。其他 Mac 下次推送时会收到 404/410，自己删除。
- **前台状态**：连上后和每次 `visibilitychange` 时发 `client.visibility`。列表页和详情页本来就在轮询；其他页面（新建任务、设置等）不拉数据，在前台时每 6 秒发一次 `client.visibility`，免得 Mac 以为页面被挂起了。
- 开关状态存 `localStorage`（按网页来源，所有 Mac 共用一个开关）。

### 7.3 主屏幕应用里配对：「粘贴配对链接」

未配对页和设置页的「添加 Mac」里增加输入框「粘贴配对链接」：用户在 Mac 的「添加设备」里复制链接（同一 Apple ID 的通用剪贴板，或任何方式传到手机），粘贴后按扫码打开链接的同一流程配对。只解析片段里的 `pair`、`pk`、`room`；链接的 `scheme://host` 必须与当前页面相同，不同时提示「这条链接属于另一个中继，请用手机直接打开它」。

### 7.4 打开指定工作区

页面启动时读 `#open=<mac>:<wid>`（读后立即从地址栏清除），或收到 Service Worker 的 `open` 消息时：切到 `mac` 对应的那台 Mac（不在列表里则忽略），进入 `wid` 的详情页。

### 7.5 manifest 与图标

- `manifest.webmanifest` 增加 `"id": "./"` 与 `icons`（192、512，从 `resources/icon.png` 缩出，PNG）。
- `index.html` 增加 `<link rel="apple-touch-icon" href="icon-180.png">`。
- 这些文件都在 `remote/web/` 下，一键部署的中继会随自动更新带上；手动部署的中继需要重新部署。

## 8. Mac 设置

已配对设备列表里，开了通知的设备名旁边显示「通知」标签。文字走 `tr()`，英文加进 `i18n_en.go`。

## 9. 错误处理与已知限制

- **直连不能推送。** 页面明确提示。
- **Mac 睡眠或离线时不推送。** 此时 agent 也没在运行，影响有限。
- **中国大陆的 Android 手机收不到。** Android Chrome 的推送走 Google 的 FCM，在大陆不可达；iPhone 走 Apple 的推送服务，不受影响。
- **推送服务不可达时**（daemon 的网络问题）丢弃，不排队重试：过时的「等你确认」没有价值。
- **签名密钥交给了每台配对的 Mac。** 拿到它的人能向这部手机的这个订阅推送通知，但这些 Mac 本来就能推；不能用它读取任何东西。
- **锁屏上能看到工作区名和 agent 回复的首行。** 推送内容在推送服务那里是加密的，但会显示在锁屏上。
- **后来配对的 Mac** 要等手机连上它一次（第 7.2 节）才开始推送。

## 10. 测试

- `remote/webpush_test.go`
  - 加密：RFC 8291 附录 A 的示例（固定的接收方密钥、`auth`、发送方临时密钥与盐），输出必须逐字节相同。
  - 签名：用公钥验证 JWT 签名；`aud`、`exp`、`sub` 正确。
  - 发送：对本地 `httptest` 推送服务，检查请求头（`Content-Encoding`、`TTL`、`Urgency`、`Topic`、`Authorization`）；201、404、410、429、500 的处理。
- `remote/notifier_test.go`（假时钟、假发送）
  - `push: false` 的通知不推。
  - 1.5 秒内同一工作区的两条合并成一条，内容是后一条。
  - 前台设备跳过；连接 15 秒没有请求时视为不在前台。
  - 每分钟 30 条的限速。
  - 410 后订阅被删除并写回配置。
- `engine/hooks_test.go`：第 5.1 节每一行的 `NoPush`。
- `handlers_test.go`：四个新方法的参数校验（非法点、`auth` 长度、密钥不成对、端点不在白名单）、设备 ID 来自 `ctx`、`Features()` 含 `push`。
- `web_test.go`：新文件里的 `t('…')` 都有英文；`sw.js`、图标在内嵌文件系统里。
- **本机端到端（不需要手机）**：桌面 Chrome 把 `localhost` 视为安全上下文。用 `wrangler dev` 在本机起中继，起一个隔离的测试 daemon（独立 HOME 与端口）连它，在 Chrome 里配对、开启通知（真实订阅，走 Google 的推送服务），触发一条 `hivetty notify`，确认 Mac 上弹出 Chrome 的通知、点开进入对应工作区。会在屏幕上弹窗，运行前征得同意。
- **iPhone 实测**：添加到主屏幕后是否保留 Safari 里的配对；开启通知、收到通知、点通知打开工作区；页面在前台时不推。需要用户的手机和一个部署了新页面的中继。

## 11. 交付顺序

1. engine：`NoPush` 与 `EventNotification` 的 `push` 字段。
2. `webpush.go` 与测试。
3. 配置、协议方法、连接登记表的前台状态、`Notifier`，与测试。
4. 页面：图标与 manifest、`sw.js`、`push.js`、设置区块、粘贴配对链接、打开指定工作区。
5. Mac 设置里的「通知」标签。
6. 本机端到端；iPhone 实测。
7. 文档：远程控制台设计 §9 的「Web Push 通知」指向本文；README「远程访问」一节；CHANGELOG。
