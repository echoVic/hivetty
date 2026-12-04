# Hivetty 中继

让手机在任何网络下都能连到自己 Mac 上的 Hivetty。可选组件：手机和 Mac 在同一个网络，或者两边都装了 Tailscale 时，不需要它。

Mac 上的 Hivetty 主动连到中继，手机打开中继上的页面，中继在两者之间转发。手机和 Mac 之间是端到端加密的，中继只看得到密文，也不保存任何东西。它是一个 Cloudflare Worker 加一个 Durable Object，免费额度足够个人使用。

手机上的页面由中继提供，所以请把它部署在你自己的 Cloudflare 账号下，不要用别人部署的中继。

## 部署

### 一键部署（推荐）

1. 在 Hivetty 的「设置 → 远程访问」点「一键部署中继…」，再用「创建 Token」链接创建 Cloudflare API Token，复制到部署表单。
2. 可选填一个托管在同一 Cloudflare 账号下、还没有 DNS 记录的域名，例如 `relay.example.com`。在中国大陆使用时建议填写自己的域名，因为 `workers.dev` 地址通常打不开。
3. 点「部署」。Hivetty 会填好中继地址和访问密钥，等待连接后就可以用「添加设备（中继）」扫码配对。

Hivetty 升级后会自动更新中继。部署用的 Token 保存在 macOS 钥匙串里，清空中继地址时会一并删除。

### 手动部署

需要 Node.js 和一个 Cloudflare 账号。在这个目录下执行：

```sh
npm install
npx wrangler login
npx wrangler deploy
```

部署完成后会打印一个地址，形如 `https://hivetty-relay.<你的子域>.workers.dev`。

`workers.dev` 在中国大陆通常打不开。手机要在国内网络下直接用，就绑一个托管在同一个 Cloudflare 账号下的域名：

```sh
npx wrangler deploy --domain relay.example.com
```

这个子域名不能已经有 DNS 记录（在不能交互的终端里执行时，wrangler 会直接覆盖已有记录）。绑定后 `workers.dev` 地址会关闭，中继地址改用 `https://relay.example.com`。以后更新时照样带上 `--domain`，不带也不会解绑，但会重新打开 `workers.dev` 地址。

建议再设置一个访问密钥，这样只有知道密钥的 Hivetty 能使用这个中继：

```sh
npx wrangler secret put ACCESS_KEY
```

然后在 Hivetty 的「设置 → 远程访问」里填入中继地址和访问密钥，点「保存中继设置」，看到「已连接中继」后，用「添加设备（中继）」配对手机。

Hivetty 升级后，重新执行一次 `npx wrangler deploy`（绑了域名就带上 `--domain`），手机上的页面才会更新到新版本。

## 本地调试

```sh
npx wrangler dev
```

会在 `http://127.0.0.1:8787` 启动一个本地中继，不需要登录。Hivetty 的中继地址允许填本机的 `http://` 地址。

仓库里有一个对着真实中继跑的测试，改了 `src/index.js` 之后用它确认行为没变：

```sh
HIVETTY_TEST_RELAY=http://127.0.0.1:8787 go test -run TestRelayAgainstRealWorker ./remote/
```

## 接口

| 路径 | 说明 |
|---|---|
| `GET /` 等 | 手机页面（`../remote/web/`） |
| `GET /v1/daemon/<房间号>` | Hivetty 连进来的 WebSocket，需要 `Authorization: Bearer <房间密钥>`；设置了 `ACCESS_KEY` 时还要 `X-Relay-Key` |
| `GET /v1/client/<房间号>` | 手机连进来的 WebSocket |

帧格式、关闭码和加密方式见 `docs/superpowers/specs/2026-11-30-remote-console-design.md` 第 11 节。
