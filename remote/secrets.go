package remote

import (
	"errors"
	"regexp"
)

// secretStore 保存一键部署用的 Cloudflare API Token，按 Cloudflare 账号 ID 存取。
type secretStore interface {
	Get(account string) (string, error)
	Set(account, secret string) error
	Delete(account string) error
}

var (
	// errNoSecret 表示存储里没有这个账号的 Token。
	errNoSecret          = errors.New("找不到部署用的 Token，请重新一键部署")
	errDeployUnsupported = errors.New("这个系统上不支持一键部署中继")

	// cfTokenPattern 是 Cloudflare API Token 的样子。存进钥匙串时要拼进命令，只放行这些字符。
	cfTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{20,200}$`)
	// cfAccountPattern 是 Cloudflare 账号 ID 的样子：32 位十六进制。
	cfAccountPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)
