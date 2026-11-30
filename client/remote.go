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
}

// RemoteUpdate 是修改远程访问设置的请求体。
type RemoteUpdate struct {
	Enabled   bool     `json:"enabled"`
	BindAddr  string   `json:"bind_addr"`
	Port      int      `json:"port"`
	Hostnames []string `json:"hostnames"`
}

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

// CreateRemotePairing 生成一次性配对码。
func (c *Client) CreateRemotePairing() (RemotePairing, error) {
	var p RemotePairing
	err := c.postJSON("/api/v1/remote/pairing", nil, &p)
	return p, err
}

// RevokeRemoteDevice 吊销一台设备。
func (c *Client) RevokeRemoteDevice(id string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/remote/devices/"+url.PathEscape(id), nil, nil)
}
