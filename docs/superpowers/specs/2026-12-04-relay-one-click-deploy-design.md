# 一键部署中继 设计

日期：2026-12-04
状态：设计已确认，待实现

## 1. 目标

现在部署中继（`relay/`）要装 Node、`npm install`、`wrangler login`、`wrangler deploy`、`wrangler secret put ACCESS_KEY`，再把地址和密钥填回 Hivetty；Hivetty 升级后还要记得重新部署一次，否则手机上的页面停在旧版本。

改成：在「设置 → 远程访问」里填一个 Cloudflare API Token（可选再填一个域名），点「部署」，Hivetty 自己把中继部署好、填好设置、连上。之后 Hivetty 升级时自动更新中继。

### 已确认的决策

| 问题 | 决策 |
|---|---|
| 入口 | Hivetty 设置里，不做命令行、不做 Deploy to Cloudflare 按钮 |
| 部署方式 | daemon 直接调 Cloudflare REST API，不依赖 Node 和 wrangler |
| Token | 部署成功后存进 macOS 钥匙串，用于自动更新 |
| 升级 | daemon 发现中继版本比自己旧时自动重新部署，只升不降 |

### 不在范围内

- 从 Cloudflare 删除中继（到 Cloudflare 控制台删）。
- 注册 workers.dev 子域（账号没开通时提示去控制台开通，或者填自己的域名）。
- 改绑或解绑域名（再部署一次、填新域名即可绑定新域名；旧域名到控制台解绑）。
- 非 macOS 平台的 Token 存储。

## 2. 用户流程

「远程访问」分页的中继区域加一个按钮「一键部署中继…」，点开后在原地展开表单：

- **Cloudflare API Token**（密码框）。旁边是「创建 Token」链接，打开 Cloudflare 控制台的创建页面，名字和权限已预填（见 4.5），用户点创建、把 Token 复制回来。
- **域名（可选）**，如 `relay.example.com`。说明文字：在中国大陆，workers.dev 地址通常打不开，建议填一个托管在这个 Cloudflare 账号下的域名；这个域名不能已经有 DNS 记录。
- 「部署」「取消」按钮。

点「部署」后表单下方逐步显示进度：验证 Token → 上传手机页面 → 上传中继 → 绑定域名 / 开启 workers.dev 地址 → 等待中继可访问。之后表单收起，连接情况看中继区域原有的状态行。

中途可能要用户再做一次选择，表单原地显示，Token 不用重填：

- Token 能访问多个 Cloudflare 账号：列出账号（单选），选好后点「部署」继续。
- 账号里已经有 `hivetty-relay`，但它不是这台 Mac 正在用的中继（见 3.3）：显示「这个账号里已经有一个 Hivetty 中继。继续会换一个新的访问密钥，其它用这个中继的 Mac 需要重新填写」，「继续部署」后才部署。

成功后：中继地址和访问密钥已保存（远程访问没开的话一并打开），表单收起，中继状态显示「已连接中继」，用户点「添加设备（中继）」扫码。失败时在表单下方显示原因（Cloudflare 的错误信息原样附上），Token 仍在输入框里，可以改了再点「部署」。

部署成功后，中继区域多一行说明：「由 Hivetty 管理，升级后自动更新（当前 0.4.5）」。自动更新失败时这一行变成警告色：「中继自动更新失败：<原因>」，旁边「重试」；原因是 Token 失效时提示「请重新一键部署」。

清空中继地址并保存时，一并删掉钥匙串里的 Token 和「由 Hivetty 管理」的记录。

## 3. 部署过程（daemon）

### 3.1 打包

- `relay/embed.go`（`package relay`）用 `go:embed` 打包 `src/index.js`。
- 手机页面用 `remote` 包已有的 `webFS`（`go:embed web`）。
- 部署参数写成 Go 常量：脚本名 `hivetty-relay`、兼容日期、Durable Object 绑定 `ROOMS` → 类 `Room`、迁移 `v1`（`new_sqlite_classes: ["Room"]`）、静态资源绑定 `ASSETS` 且 `run_worker_first: true`、开启 observability。测试解析 `relay/wrangler.jsonc`（去掉注释后按 JSON 读），确认两边一致。

### 3.2 Cloudflare API 调用顺序

全部走 `https://api.cloudflare.com/client/v4`，`Authorization: Bearer <Token>`。请求和 wrangler 4.170 的部署流程一致（见 `relay/node_modules/wrangler/wrangler-dist/cli.js` 的 `getMigrationsToUpload`、`syncAssets`、`createWorkerUploadForm`、`subdomainDeploy`、`publishCustomDomains`）。

1. **选账号**：`GET /accounts`。这一步就被拒（4xx）说明 Token 本身不对；没有账号报错；多个且请求里没指定时，返回账号列表让用户选。没填域名时，接着读账号的 workers.dev 子域（见第 5 步），没开通就在上传任何东西之前报错。
2. **查现有脚本**：`GET /accounts/{account}/workers/services/hivetty-relay`。404（错误码 10007）表示第一次部署；否则取 `default_environment.script.migration_tag`。
3. **上传静态资源**：
   - 清单：`remote/web` 里每个文件，路径以 `/` 开头，`hash` = SHA-256(文件内容的 base64 + 扩展名，不含点) 的前 32 个十六进制字符，`size` 为字节数。
   - `POST /accounts/{account}/workers/scripts/hivetty-relay/assets-upload-session`，body `{"manifest": {...}}`，得到 `jwt` 和 `buckets`。
   - `buckets` 非空时，每个桶一次 `POST /accounts/{account}/workers/assets/upload?base64=true`，`Authorization: Bearer <上一步的 jwt>`，multipart：每个文件一个部分，字段名和文件名都是 hash，内容是 base64，`Content-Type` 是文件的 MIME 类型。最后一个桶的响应里有完成用的 `jwt`。
   - `buckets` 为空时，第一步的 `jwt` 就是完成用的 `jwt`。
4. **上传脚本**：`PUT /accounts/{account}/workers/scripts/hivetty-relay`，multipart：
   - `index.js` 部分，`Content-Type: application/javascript+module`。
   - `metadata` 部分（JSON）：`main_module: "index.js"`、`compatibility_date`、`bindings`、`assets: {jwt, config: {run_worker_first: true}}`、`observability: {enabled: true}`，以及按需的 `migrations`、`keep_bindings`。
   - `bindings`：`{type: "durable_object_namespace", name: "ROOMS", class_name: "Room"}`、`{type: "assets", name: "ASSETS"}`、`{type: "plain_text", name: "HIVETTY_VERSION", text: <daemon 版本>}`；需要设置访问密钥时再加 `{type: "secret_text", name: "ACCESS_KEY", text: <密钥>}`，否则带 `keep_bindings: ["secret_text"]` 保留已有的密钥。
   - `migrations`：现有 `migration_tag` 为空时 `{new_tag: "v1", steps: [{new_sqlite_classes: ["Room"]}]}`；已是 `v1` 时不带。
5. **对外地址**（只在用户发起的部署里做，自动更新不动）：
   - 没填域名：`GET /accounts/{account}/workers/subdomain` 得到账号子域（错误码 10007 表示没开通，报错并提示去控制台开通或改填域名），再 `POST /accounts/{account}/workers/scripts/hivetty-relay/subdomain`，body `{"enabled": true, "previews_enabled": false}`，请求头 `Cloudflare-Workers-Script-Api-Date: 2025-08-01`。地址为 `https://hivetty-relay.<子域>.workers.dev`。
   - 填了域名：`PUT /accounts/{account}/workers/scripts/hivetty-relay/domains/records`，body `{"override_scope": false, "override_existing_origin": false, "override_existing_dns_record": false, "origins": [{"hostname": <域名>}]}`。wrangler 用 `true`，是因为它按配置文件发布全部域名、会解绑列表外的；这里只加一个域名，用 `false` 保留这个 Worker 已绑的其它域名（以真实部署验证为准）。已经绑在这个 Worker 上的域名跳过这一步。域名已有 DNS 记录或已绑到别的 Worker 时，Cloudflare 拒绝，把它的错误信息给用户看，不覆盖。地址为 `https://<域名>`。
6. **等中继可访问**：自定义域名先每 2 秒直查权威 DNS，查到地址后才发 HTTP 请求，以免过早访问得到「域名不存在」，被本机和代理的 DNS 缓存长达 30 分钟。取不到权威服务器、列表为空或查询出错时，先等 20 秒再发 HTTP 请求。随后每 2 秒 `GET <地址>/v1/version`，直到拿到 200 且 `version` 与刚部署的一致。workers.dev 直接轮询版本。

   DNS 查询和 HTTP 轮询共用 90 秒，新绑的域名还要等证书签发。DNS 阶段超时就跳过 HTTP 轮询。超时后照常保存设置，提示「中继已部署，域名证书可能还在签发，稍后会自动连上」。
7. **保存**：中继地址、访问密钥写进远程访问配置（同「保存中继设置」，经过 `normalizeRelayURL`），打开远程访问开关，再写入 3.4 的「托管」记录，Token 存进钥匙串，然后 `Apply()` 让中继连接用新设置。

每一步失败都停在那一步，状态里带上是哪一步和原因。第 4 步成功之前失败的，已经部署的中继不受影响（传上去的静态资源不会生效）；第 4 步之后失败的（比如域名绑定被拒），中继代码已经更新，再部署一次即可。

单个 HTTP 请求超时 60 秒；Cloudflare 返回 429 或 5xx，或者网络出错（真实部署测试里遇到过 `read: can't assign requested address`）时，同一请求最多重试 3 次，间隔 1、2、4 秒。这些请求重发一次都没有副作用；请求被取消时不重试。成功但没有返回体（比如解绑域名回 204）算成功。

### 3.3 访问密钥

- **第一次部署**（账号里没有 `hivetty-relay`）：生成 32 字节随机数、base64url 编码作为 `ACCESS_KEY`。
- **账号里已有，且就是这台 Mac 在用的中继**：判断方法：这台 Mac 已配置的中继地址的主机名，等于 `hivetty-relay.<账号子域>.workers.dev`，或在 `GET /accounts/{account}/workers/domains/records?service=hivetty-relay` 返回的域名里。这时不动密钥（`keep_bindings`），沿用本机已保存的访问密钥。
- **账号里已有，但不是这台 Mac 在用的**：需要用户确认（见第 2 节），确认后生成新密钥并覆盖。

### 3.4 托管记录

远程访问配置（`remote.Config`）新增：

```go
// RelayManaged 记录这个中继是一键部署的，daemon 负责在升级后更新它。为 nil 表示手动部署或没配中继。
RelayManaged *RelayManaged `json:"relay_managed,omitempty"`

type RelayManaged struct {
	AccountID string `json:"account_id"`
	// Version 是最近一次部署成功的 Hivetty 版本。
	Version string `json:"version"`
	// UpdateError 是最近一次自动更新失败的原因，成功后清空。
	UpdateError string `json:"update_error,omitempty"`
}
```

中继地址被改成别的值或清空时，`RelayManaged` 一并清掉，钥匙串里的 Token 也删掉。

### 3.5 钥匙串

- 通用密码条目：服务名 `Hivetty Relay Deploy`，账户名是 Cloudflare 账号 ID。
- 通过 `/usr/bin/security -i` 读写：命令从标准输入送进去（`add-generic-password -U -s … -a … -w …`、`find-generic-password -s … -a … -w`、`delete-generic-password -s … -a …`），Token 不出现在任何进程的命令行参数里。
- 写入前校验 Token 只含 `A-Z a-z 0-9 _ -`，长度 20 到 200，避免拼进命令时出问题；Cloudflare 的 Token 都符合。
- 抽象成接口 `secretStore{ Get, Set, Delete }`，测试用内存实现；非 darwin 平台返回「不支持」，一键部署按钮不显示。

## 4. 中继与自动更新

### 4.1 中继新增版本接口

`relay/src/index.js`：`GET /v1/version` 返回 `{"version": env.HIVETTY_VERSION || ""}`，`Cache-Control: no-store`，不需要鉴权。手动部署的中继没有这个变量，返回空字符串；更早的中继没有这个接口，返回 404。

### 4.2 什么时候更新

daemon 的中继连接每次建立成功后（`relaySession` 里 `setRelayState(true, "")` 之后），在后台检查一次；同一进程里对同一个中继地址最多检查一次，失败后由用户点「重试」再触发。条件全部满足才更新：

- 配置里有 `RelayManaged`；
- daemon 版本是正式版本号（形如 `0.4.5`；独立运行的 `hivettyd` 版本号是 `hivettyd`，不自动更新）；
- `GET <中继>/v1/version` 的版本比 daemon 旧：404 或空字符串算最旧，否则按语义化版本比较；相等或更新都不动，所以多台 Mac 共用一个中继时不会被旧版本降级；
- 钥匙串里能取到 Token。取不到时记 `UpdateError`「找不到部署用的 Token，请重新一键部署」。

更新执行 3.2 的第 2 至 4 步（`keep_bindings` 保留访问密钥，不动地址和域名），成功后写 `RelayManaged.Version`、清空 `UpdateError`；失败写 `UpdateError`。

更新会让 Cloudflare 重启这个 Worker，中继上现有的连接会断开，daemon 和手机都会自动重连。

### 4.3 本机接口

- `GET /api/v1/remote` 的 `Status` 增加：
  - `relay_deploy_supported`（bool，darwin 为真）；
  - `relay_managed`：`{version, updating, update_error}`，没托管时省略；
  - `relay_deploy`：最近一次部署任务的状态 `{state, step, error, accounts, pending}`。`state` 取 `running` / `choose_account` / `confirm_reset` / `failed` / `done`；`step` 是当前步骤的标识（`verify`、`assets`、`script`、`route`、`wait`）；`accounts` 只在 `choose_account` 时给出 `[{id, name}]`；`pending` 为真表示部署成功、但在等待时间内还没访问到中继。
- `POST /api/v1/remote/relay/deploy`，body `{token, domain, account_id, reset_key}`：开始一次部署，立即返回 200 和最新 `Status`（GUI 的客户端只认 200）。已有部署或自动更新在跑时返回 409，参数不合法返回 400。Token 只在内存里用到部署结束，部署成功才写进钥匙串。
- `POST /api/v1/remote/relay/update`：「重试」用，按 4.2 立即检查并更新一次（跳过「同一进程只检查一次」），返回 200 和最新 `Status`；不满足 4.2 的条件或正在部署时返回 409。

### 4.4 GUI

- `client` 包对应增加 `RelayDeploy`、`RetryRelayUpdate` 和状态字段。
- `remote_settings.go` 的中继区域按第 2 节加按钮、表单和说明行。Token 输入框用 `Password()`。部署或自动更新进行中每 2 秒拉一次状态（沿用 `remoteNextPoll` 的机制，远程访问关着时也拉）。
- 新增界面文字都要有英文（`i18n_en.go`），daemon 新增的错误文字进 `daemontext`。

### 4.5 「创建 Token」链接

```
https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=<URL 编码的 JSON>&accountId=*&zoneId=all&name=Hivetty%20Relay
```

权限：`workers_scripts` edit、`account_settings` read（读 workers.dev 子域）、`zone` read、`workers_routes` edit、`dns` edit（后三项用于绑定域名）。这些短键会被 Cloudflare 静默丢掉不认识的，实现时在真实控制台打开一次，确认每一项都预填上了；如果某项实际不需要（比如 `dns`），去掉。

## 5. 错误处理

| 情况 | 提示 |
|---|---|
| Token 无效或过期（读账号列表被拒，或 401） | Token 无效，请检查是否复制完整 |
| 自动更新时 Token 被拒（401 / 403） | 部署用的 Token 已失效或权限不够，请重新一键部署 |
| 权限不够（403） | Token 缺少权限：<Cloudflare 的说明>。请用「创建 Token」链接重新创建 |
| 账号没开通 workers.dev 子域 | 这个 Cloudflare 账号还没开通 workers.dev 子域。请在 Cloudflare 控制台的 Workers 页面开通，或者填写自己的域名 |
| 域名不在这个账号下 / 已有 DNS 记录 / 已绑定别的 Worker | 原样附上 Cloudflare 的错误信息 |
| 网络不通 | 连不上 Cloudflare：<原因> |
| 等待中继超时 | 见 3.2 第 6 步，不算失败 |

## 6. 测试

- **假 Cloudflare API**（`httptest`，按路径记录请求）：
  - 第一次部署：请求顺序、清单的 hash 与 size、只上传 `buckets` 里的文件、脚本 metadata（绑定、迁移、`run_worker_first`、`ACCESS_KEY`、`HIVETTY_VERSION`）、workers.dev 开启、最终保存的地址与密钥。
  - 已有脚本且是本机的中继：不带迁移、带 `keep_bindings`、密钥不变。
  - 已有脚本但不是本机的中继：先停在 `confirm_reset`，`reset_key` 后才部署并换密钥。
  - 多账号：停在 `choose_account`。
  - 自定义域名：调用 `domains/records`，地址为 `https://<域名>`。
  - 各类错误映射成第 5 节的提示；429 重试。
- **自动更新**：版本比较（旧 / 相等 / 更新 / 404 / 空）；开发版不更新；Token 取不到记 `UpdateError`；成功后 `Version` 更新。
- **配置一致性**：Go 常量与 `relay/wrangler.jsonc` 一致。
- **中继**：`/v1/version` 的行为，加进现有对着 `wrangler dev` 跑的 `TestRelayAgainstRealWorker`。
- **钥匙串**：`security -i` 的读写删，用测试专用的服务名在本机真实跑一次（默认跳过，设环境变量才跑）。
- **真实部署**：在用户的 Cloudflare 账号上用测试专用的脚本名（比如 `hivetty-relay-e2e`）走一遍部署、手机配对、自动更新，验证后删除。脚本名因此要能在测试里替换。执行前单独征得用户同意。

## 7. 文档

- `relay/README.md`：一键部署作为首选方式写在最前，手动部署保留为备选。
- 根目录 `README.md` 的中继一节：改成指向「一键部署中继」。
- `CHANGELOG.md` 的 `[Unreleased]`。
