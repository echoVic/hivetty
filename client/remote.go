package client

import (
	"net/http"
	"net/url"
	"time"
)

// RemoteDevice 是一台已配对的远程设备。
type RemoteDevice struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	// Push 表示这台设备开了推送通知。
	Push bool `json:"push"`
}

// RemoteAddress 是一个可选的绑定地址，Kind 取值 tailscale / lan / other。
type RemoteAddress struct {
	IP   string `json:"ip"`
	Kind string `json:"kind"`
}

// RemoteStatus 是 daemon 远程访问的当前状态。
type RemoteStatus struct {
	Enabled     bool            `json:"enabled"`
	BindAddr    string          `json:"bind_addr"`
	Port        int             `json:"port"`
	Hostnames   []string        `json:"hostnames"`
	Listening   bool            `json:"listening"`
	ListenAddr  string          `json:"listen_addr"`
	Error       string          `json:"error"`
	ConfigError string          `json:"config_error"`
	Devices     []RemoteDevice  `json:"devices"`
	Addresses   []RemoteAddress `json:"addresses"`
	// 中继：RelayURL 为空表示没有配置。访问密钥不回传，只说明有没有设置。
	RelayURL       string `json:"relay_url"`
	RelayKeySet    bool   `json:"relay_key_set"`
	RelayConnected bool   `json:"relay_connected"`
	RelayError     string `json:"relay_error"`
	// 一键部署中继：RelayManaged 为 nil 表示中继不是一键部署的；RelayDeploy 是最近一次部署的进度。
	RelayDeploySupported bool                `json:"relay_deploy_supported"`
	RelayManaged         *RemoteRelayManaged `json:"relay_managed"`
	RelayDeploy          *RemoteRelayDeploy  `json:"relay_deploy"`
}

// RemoteUpdate 是修改远程访问设置的请求体。
type RemoteUpdate struct {
	Enabled   bool     `json:"enabled"`
	BindAddr  string   `json:"bind_addr"`
	Port      int      `json:"port"`
	Hostnames []string `json:"hostnames"`
	// RelayURL、RelayKey 为 nil 表示保持不变。
	RelayURL *string `json:"relay_url,omitempty"`
	RelayKey *string `json:"relay_key,omitempty"`
}

// 配对链接走哪条路，传给 CreateRemotePairing。
const (
	RemoteViaDirect = "direct"
	RemoteViaRelay  = "relay"
)

// RemotePairing 是一次配对的二维码内容与过期时间。
type RemotePairing struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// RemoteStatus 读取远程访问状态。
func (c *Client) RemoteStatus() (RemoteStatus, error) {
	var st RemoteStatus
	err := c.getJSON("/api/v1/remote", &st)
	return st, err
}

// UpdateRemote 修改远程访问设置并返回新状态。
func (c *Client) UpdateRemote(req RemoteUpdate) (RemoteStatus, error) {
	var st RemoteStatus
	err := c.doJSON(http.MethodPut, "/api/v1/remote", req, &st)
	return st, err
}

// CreateRemotePairing 生成一次性配对码。via 指定配对链接走直连还是中继；为空由 daemon 决定。
func (c *Client) CreateRemotePairing(via string) (RemotePairing, error) {
	var p RemotePairing
	var body any
	if via != "" {
		body = map[string]string{"via": via}
	}
	err := c.postJSON("/api/v1/remote/pairing", body, &p)
	return p, err
}

// RevokeRemoteDevice 吊销一台设备。
func (c *Client) RevokeRemoteDevice(id string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/remote/devices/"+url.PathEscape(id), nil, nil)
}

// RemoteRelayManaged 是一键部署的中继的自动更新状态。
type RemoteRelayManaged struct {
	Version     string `json:"version"`
	Updating    bool   `json:"updating"`
	UpdateError string `json:"update_error"`
}

// RemoteRelayAccount 是一个可以部署到的 Cloudflare 账号。
type RemoteRelayAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// RemoteRelayDeploy 是最近一次一键部署的进度。State 取 running / choose_account / confirm_reset / failed / done；
// Step 取 verify / assets / script / route / wait；Pending 表示部署成功但还没访问到中继。
type RemoteRelayDeploy struct {
	State    string               `json:"state"`
	Step     string               `json:"step"`
	Error    string               `json:"error"`
	Accounts []RemoteRelayAccount `json:"accounts"`
	Pending  bool                 `json:"pending"`
}

// RemoteRelayDeployRequest 是一次一键部署。AccountID 在 Token 能访问多个账号时填；ResetKey 表示用户已确认换访问密钥。
type RemoteRelayDeployRequest struct {
	Token     string `json:"token"`
	Domain    string `json:"domain,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	ResetKey  bool   `json:"reset_key,omitempty"`
}

// DeployRelay 开始一次一键部署，返回最新状态；进度从 RemoteStatus 轮询。
func (c *Client) DeployRelay(req RemoteRelayDeployRequest) (RemoteStatus, error) {
	var st RemoteStatus
	err := c.postJSON("/api/v1/remote/relay/deploy", req, &st)
	return st, err
}

// RetryRelayUpdate 让 daemon 立即检查并更新一键部署的中继。
func (c *Client) RetryRelayUpdate() (RemoteStatus, error) {
	var st RemoteStatus
	err := c.postJSON("/api/v1/remote/relay/update", nil, &st)
	return st, err
}
