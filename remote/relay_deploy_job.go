package remote

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// 部署任务的状态，见 DeployStatus.State。
const (
	deployRunning       = "running"
	deployChooseAccount = "choose_account"
	deployConfirmReset  = "confirm_reset"
	deployFailed        = "failed"
	deployDone          = "done"
)

// DeployRequest 是一次一键部署的请求。
type DeployRequest struct {
	Token     string `json:"token"`
	Domain    string `json:"domain"`
	AccountID string `json:"account_id"`
	ResetKey  bool   `json:"reset_key"`
}

// DeployStatus 是最近一次一键部署的进度。Step 是正在做（或失败在）哪一步：verify、assets、script、route、wait。
type DeployStatus struct {
	State    string          `json:"state"`
	Step     string          `json:"step,omitempty"`
	Error    string          `json:"error,omitempty"`
	Accounts []DeployAccount `json:"accounts,omitempty"`
	// Pending 为真表示部署成功了，但在等待时间内还没访问到中继（新域名的证书可能还在签发）。
	Pending bool `json:"pending,omitempty"`
}

// ManagedStatus 是一键部署的中继的自动更新状态。
type ManagedStatus struct {
	Version     string `json:"version"`
	Updating    bool   `json:"updating,omitempty"`
	UpdateError string `json:"update_error,omitempty"`
}

var errDeployBusy = errors.New("中继正在部署或更新，请稍后再试")

// StartDeploy 校验参数后在后台开始一次一键部署，进度见 Status().RelayDeploy。
func (g *Gateway) StartDeploy(req DeployRequest) error {
	if !relayDeploySupported {
		return errDeployUnsupported
	}
	token := strings.TrimSpace(req.Token)
	if !cfTokenPattern.MatchString(token) {
		return errors.New("Token 格式不对，请检查是否复制完整")
	}
	if req.AccountID != "" && !cfAccountPattern.MatchString(req.AccountID) {
		return errors.New("Cloudflare 账号 ID 不合法")
	}
	domain, err := normalizeRelayDomain(req.Domain)
	if err != nil {
		return err
	}
	g.relayConfigMu.Lock()
	defer g.relayConfigMu.Unlock()
	g.mu.Lock()
	if g.deployBusy || g.updating {
		g.mu.Unlock()
		return errDeployBusy
	}
	g.deployBusy = true
	g.deploy = &DeployStatus{State: deployRunning, Step: "verify"}
	g.mu.Unlock()
	cfg := g.store.Snapshot()
	go g.runDeploy(token, relayDeployInput{
		AccountID: req.AccountID, Domain: domain, ResetKey: req.ResetKey,
		CurrentURL: cfg.RelayURL, CurrentKey: cfg.RelayKey,
	})
	return nil
}

func (g *Gateway) runDeploy(token string, in relayDeployInput) {
	d := g.newDeployer(token)
	d.step = func(step string) {
		g.mu.Lock()
		g.deploy.Step = step
		g.mu.Unlock()
	}
	res, err := d.deploy(g.ctx, in)
	if err == nil {
		err = g.saveDeployed(res, token)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deployBusy = false
	st := g.deploy
	var choose *errChooseAccount
	switch {
	case errors.As(err, &choose):
		st.State, st.Accounts = deployChooseAccount, choose.accounts
	case errors.Is(err, errConfirmReset):
		st.State = deployConfirmReset
	case err != nil:
		st.State, st.Error = deployFailed, deployErrorText(err)
	default:
		st.State, st.Pending = deployDone, !res.Ready
	}
}

// saveDeployed 保存部署好的中继：地址、访问密钥、托管记录，打开远程访问，Token 存进钥匙串，然后按新设置连接。
func (g *Gateway) saveDeployed(res relayDeployResult, token string) error {
	g.relayConfigMu.Lock()
	defer g.relayConfigMu.Unlock()
	relayURL, err := normalizeRelayURL(res.URL)
	if err != nil {
		return err
	}
	var old *RelayManaged
	if err := g.store.Update(func(c *Config) error {
		old = c.RelayManaged
		c.Enabled = true
		c.RelayURL, c.RelayKey = relayURL, res.Key
		c.RelayManaged = &RelayManaged{AccountID: res.AccountID, Version: g.version}
		return nil
	}); err != nil {
		return err
	}
	g.mu.Lock()
	g.updateChecked[relayURL] = true // 刚部署的就是这个版本，连上后不用再检查；要在 Apply 触发重连之前记下
	g.mu.Unlock()
	g.Apply()
	if saveErr := g.secrets.Set(res.AccountID, token); saveErr != nil {
		if err := g.store.Update(func(c *Config) error {
			c.RelayManaged.UpdateError = fmt.Sprintf("Token 没能存进钥匙串，升级后要重新一键部署：%s", saveErr)
			return nil
		}); err != nil {
			return err
		}
	}
	if old != nil && old.AccountID != res.AccountID {
		_ = g.secrets.Delete(old.AccountID)
	}
	return nil
}

func (g *Gateway) newDeployer(token string) *relayDeployer {
	d := &relayDeployer{
		cf:         newCFClient(cloudflareAPI, token),
		bundle:     defaultRelayBundle(g.version),
		script:     relayScriptName,
		http:       &http.Client{Timeout: 10 * time.Second},
		waitEvery:  2 * time.Second,
		waitFor:    90 * time.Second,
		lookupAuth: lookupAuthoritative,
		dnsGrace:   20 * time.Second,
	}
	if g.tuneDeploy != nil {
		g.tuneDeploy(d)
	}
	return d
}

// deployView 复制托管和部署状态。调用方持有 g.mu。
func (g *Gateway) deployView(cfg Config) (*ManagedStatus, *DeployStatus) {
	var m *ManagedStatus
	if cfg.RelayManaged != nil {
		m = &ManagedStatus{Version: cfg.RelayManaged.Version, UpdateError: cfg.RelayManaged.UpdateError, Updating: g.updating}
	}
	var d *DeployStatus
	if g.deploy != nil {
		c := *g.deploy
		c.Accounts = slices.Clone(c.Accounts)
		d = &c
	}
	return m, d
}
