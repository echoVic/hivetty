# 发版：macOS 签名、公证与自动更新

GitHub Releases 中发布的 macOS `.dmg` 与更新包由维护者本地使用 Developer ID 签名，并经过 Apple 公证（Notarization）。更新签名私钥（Ed25519）保存在本地钥匙串之外的安全路径中，**绝不提交进仓库或放进 CI**；CI 仅执行格式检查、静态检查、测试与无签名冒烟构建。

## 1. 本地开发快速构建（跳过公证与 DMG）

日常开发或仅在本机运行验证时，可跳过公证并覆盖为 ad-hoc 签名：

```sh
go tool mygo build -skip-dmg -skip-notarize -sign - .
```

## 2. 发布机前置条件

- 钥匙串中存在有效证书：`Developer ID Application: Zijie Hu (8LH7PFQJ89)`（`security find-identity -v -p codesigning` 可见）
- `notarytool` 钥匙串凭据 profile：`clipnest-notary`（与 `mygo.json` 一致，可通过 `xcrun notarytool history --keychain-profile clipnest-notary` 验证）
- 更新签名私钥文件：`~/Library/Application Support/mygo/update-keys/mygo-update.key`（与 `mygo.json` 中的 `updates.publicKey` 配对；丢失后已安装应用将无法校验后续更新）

## 3. 正式发版流程

1. 更新 `mygo.json` 中的 `version`、`macos.dmgTitle`，并在 `CHANGELOG.md` 添加对应版本的 `## [<version>] - YYYY-MM-DD` 章节（`mygo build` 会自动将对应章节写入 `update-darwin-arm64.json`）。
2. 运行完整检查与测试：

```sh
# 用 go.mod 指定的工具链自带的 gofmt，和 CI 一致；PATH 里的 gofmt 可能是别的 Go 版本，排版结果不同
test -z "$("$(go env GOROOT)/bin/gofmt" -l .)"
go vet ./...
go tool mygo vet .
go test -v -count=1 ./...
```

3. 提交改动，创建带附注标签并推送：

```sh
git commit -m "chore: release v<version>"
git tag -a "v<version>" -m "Hivetty v<version>"
git push origin main
git push origin "v<version>"
```

4. 在本地加载更新私钥构建签名、公证并装订票据的 `darwin/arm64` 产物（公证通常耗时 1–5 分钟）：

```sh
MYGO_UPDATER_PRIVATE_KEY="$(cat "$HOME/Library/Application Support/mygo/update-keys/mygo-update.key")" \
  go tool mygo build -platform darwin/arm64 -o "build/release-<version>" .
```

5. 对打包好的应用跑一遍真实应用冒烟测试（独立的 HOME 和端口，不影响本机正在使用的 Hivetty，约一分钟）。它检查单元测试覆盖不到的事：daemon 是否交给了 launchd、终端能否跑命令、daemon 原地升级后终端进程是否保留且输出不断、应用被替换后界面是否自动升级 daemon、退出界面后 daemon 是否存活。失败时现场目录会保留：

```sh
python3 scripts/smoke.py "build/release-<version>/darwin-arm64/Hivetty.app"
```

6. 验证全部产出物（签名、装订票据、Gatekeeper、DMG 校验、Ed25519 更新 manifest 校验）：

```sh
codesign --verify --deep --strict "build/release-<version>/darwin-arm64/Hivetty.app"
xcrun stapler validate "build/release-<version>/darwin-arm64/Hivetty.app"
spctl -a -vvv -t exec "build/release-<version>/darwin-arm64/Hivetty.app"
xcrun stapler validate "build/release-<version>/darwin-arm64/hivetty-<version>-arm64.dmg"
hdiutil verify "build/release-<version>/darwin-arm64/hivetty-<version>-arm64.dmg"
go run scripts/verify_update.go mygo.json \
  "build/release-<version>/darwin-arm64/update-darwin-arm64.json" \
  "build/release-<version>/darwin-arm64/hivetty-<version>-darwin-arm64.tar.gz"
```

7. 生成校验文件并发布到 GitHub Release（保持原始文件名，不改名）：

```sh
(cd "build/release-<version>/darwin-arm64" && shasum -a 256 \
  "hivetty-<version>-arm64.dmg" \
  "hivetty-<version>-darwin-arm64.tar.gz" \
  "update-darwin-arm64.json" > SHA256SUMS)

gh release create "v<version>" \
  --repo echoVic/hivetty \
  --title "Hivetty v<version>" \
  --notes-file <release-notes.md> \
  "build/release-<version>/darwin-arm64/hivetty-<version>-arm64.dmg" \
  "build/release-<version>/darwin-arm64/hivetty-<version>-darwin-arm64.tar.gz" \
  "build/release-<version>/darwin-arm64/update-darwin-arm64.json" \
  "build/release-<version>/darwin-arm64/SHA256SUMS"
```

8. 发布后再次验证线上 manifest 可访问：

```sh
curl -fsSL https://github.com/echoVic/hivetty/releases/latest/download/update-darwin-arm64.json
```
