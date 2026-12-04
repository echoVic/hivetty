// Package relay 把中继的 Worker 代码带进 daemon，一键部署时上传到用户的 Cloudflare 账号。
// 中继本身是 src/index.js（Cloudflare Worker），手动部署见 README.md。
package relay

import _ "embed"

// Script 是中继 Worker 的代码（ES 模块），即 src/index.js。
//
//go:embed src/index.js
var Script []byte
