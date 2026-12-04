package remote

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// 一键部署的中继在 Hivetty 升级后自动更新：daemon 每次连上中继时看一眼它的版本，
// 比自己旧就用钥匙串里的 Token 重新部署（保留访问密钥，不动地址和域名）。只升不降。

var (
	releaseVersion       = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)
	deployedVersion      = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
	errUpdateUnavailable = errors.New("现在不能更新中继，请稍后再试")
	errUpdateToken       = errors.New("部署用的 Token 已失效或权限不够，请重新一键部署")
)

// updateErrorText 是自动更新失败的原因。Token 被拒多半是 Token 删了或过期了，让用户重新一键部署。
func updateErrorText(err error) string {
	var ce *cfError
	if errors.As(err, &ce) && (ce.Status == http.StatusUnauthorized || ce.Status == http.StatusForbidden) {
		return errUpdateToken.Error()
	}
	return deployErrorText(err)
}

// versionOlder 判断中继上的版本 deployed 是否比 current 旧。current 不是正式版本号时一律不算旧（不更新）；
// deployed 为空（手动部署或更早的中继）或不是正式版本号时算最旧。
func versionOlder(deployed, current string) bool {
	c := releaseVersion.FindStringSubmatch(current)
	if c == nil {
		return false
	}
	d := deployedVersion.FindStringSubmatch(deployed)
	if d == nil {
		return true
	}
	for i := 1; i <= 3; i++ {
		if len(d[i]) != len(c[i]) {
			return len(d[i]) < len(c[i])
		}
		if d[i] != c[i] {
			return strings.Compare(d[i], c[i]) < 0
		}
	}
	return d[4] != ""
}

// beginRelayUpdate 判断现在要不要检查这个中继，要的话占住「正在更新」。force 为真时，本进程检查过的地址也再查一次。
func (g *Gateway) beginRelayUpdate(relayURL string, force bool) bool {
	g.relayConfigMu.Lock()
	defer g.relayConfigMu.Unlock()
	cfg := g.store.Snapshot()
	if cfg.RelayManaged == nil || cfg.RelayURL != relayURL || !releaseVersion.MatchString(g.version) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.updating || g.deployBusy || (!force && g.updateChecked[relayURL]) {
		return false
	}
	g.updating, g.updateChecked[relayURL] = true, true
	return true
}

// runRelayUpdate 检查中继的版本，比自己旧就重新部署。调用前要先 beginRelayUpdate 成功。
func (g *Gateway) runRelayUpdate(relayURL string) {
	defer func() {
		g.mu.Lock()
		g.updating = false
		g.mu.Unlock()
	}()
	m := g.store.Snapshot().RelayManaged
	if m == nil {
		return
	}
	d := g.newDeployer("")
	deployed, err := fetchRelayVersion(g.ctx, d.http, relayURL)
	if err != nil {
		g.noteRelayUpdate(relayURL, "", fmt.Sprintf("读不到中继的版本：%s", err))
		return
	}
	if !versionOlder(deployed, g.version) {
		// 已经不旧了（可能是另一台 Mac 更新的）：清掉以前的失败记录。
		g.noteRelayUpdate(relayURL, deployed, "")
		return
	}
	token, err := g.secrets.Get(m.AccountID)
	if err != nil {
		g.noteRelayUpdate(relayURL, "", err.Error())
		return
	}
	d.cf.token = token
	if err := d.update(g.ctx, m.AccountID); err != nil {
		g.noteRelayUpdate(relayURL, "", updateErrorText(err))
		return
	}
	g.noteRelayUpdate(relayURL, g.version, "")
}

// noteRelayUpdate 记下一次自动更新的结果；version 非空表示更新到了这个版本。中继地址已经换了就不记。
func (g *Gateway) noteRelayUpdate(relayURL, version, errText string) {
	_ = g.store.Update(func(c *Config) error {
		if c.RelayManaged == nil || c.RelayURL != relayURL {
			return nil
		}
		if version != "" {
			c.RelayManaged.Version = version
		}
		c.RelayManaged.UpdateError = errText
		return nil
	})
}

// RetryRelayUpdate 立即检查并更新一键部署的中继（设置里的「重试」）。
func (g *Gateway) RetryRelayUpdate() error {
	relayURL := g.store.Snapshot().RelayURL
	if !g.beginRelayUpdate(relayURL, true) {
		return errUpdateUnavailable
	}
	go g.runRelayUpdate(relayURL)
	return nil
}
