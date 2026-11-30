package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// DeviceView 是给 GUI 看的设备信息，不含 token 哈希。
type DeviceView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
}

// AddressOption 是一个可选的绑定地址。Kind 取值 tailscale / lan / other。
type AddressOption struct {
	IP   string `json:"ip"`
	Kind string `json:"kind"`
}

// Status 是远程访问的当前状态。
type Status struct {
	Enabled     bool            `json:"enabled"`
	BindAddr    string          `json:"bind_addr"`
	Port        int             `json:"port"`
	Hostnames   []string        `json:"hostnames"`
	Listening   bool            `json:"listening"`
	ListenAddr  string          `json:"listen_addr,omitempty"`
	Error       string          `json:"error,omitempty"`
	ConfigError string          `json:"config_error,omitempty"`
	Devices     []DeviceView    `json:"devices"`
	Addresses   []AddressOption `json:"addresses"`
}

// Pairing 是一次配对的二维码内容与过期时间。
type Pairing struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

var (
	errNotEnabled   = errors.New("请先开启远程访问并选择绑定地址")
	tailscaleCGNAT  = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
	hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
)

func classifyIP(ip net.IP) string {
	switch {
	case tailscaleCGNAT.Contains(ip):
		return "tailscale"
	case ip.IsPrivate():
		return "lan"
	default:
		return "other"
	}
}

// LocalAddresses 列出本机可用于绑定的 IPv4 地址，Tailscale 地址排在最前。
func LocalAddresses() []AddressOption {
	out := []AddressOption{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		out = append(out, AddressOption{IP: ip.String(), Kind: classifyIP(ip)})
	}
	rank := map[string]int{"tailscale": 0, "lan": 1, "other": 2}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Kind] < rank[out[j].Kind] })
	return out
}

// Status 汇总配置、监听状态、设备与可选地址。
func (g *Gateway) Status() Status {
	cfg := g.store.Snapshot()
	st := Status{
		Enabled: cfg.Enabled, BindAddr: cfg.BindAddr, Port: cfg.Port,
		Hostnames: append([]string{}, cfg.Hostnames...),
		Devices:   make([]DeviceView, 0, len(cfg.Devices)),
		Addresses: LocalAddresses(),
	}
	if st.Port == 0 {
		st.Port = DefaultPort
	}
	st.ListenAddr = g.Addr()
	st.Listening = st.ListenAddr != ""
	st.Error = g.ListenError()
	if err := g.store.LoadError(); err != nil {
		st.ConfigError = "配置文件无法读取，已按关闭处理：" + err.Error()
	}
	for _, d := range cfg.Devices {
		st.Devices = append(st.Devices, DeviceView{ID: d.ID, Name: d.Name, CreatedAt: d.CreatedAt, LastUsedAt: d.LastUsedAt})
	}
	return st
}

// Configure 校验并保存远程访问设置，然后让网关立即生效。
func (g *Gateway) Configure(enabled bool, bindAddr string, port int, hostnames []string) error {
	bindAddr = strings.TrimSpace(bindAddr)
	if port == 0 {
		port = DefaultPort
	}
	if port < 1024 || port > 65535 {
		return fmt.Errorf("端口必须在 1024 到 65535 之间")
	}
	if bindAddr != "" {
		ip := net.ParseIP(bindAddr)
		if ip == nil {
			return fmt.Errorf("绑定地址必须是 IP")
		}
		if ip.IsUnspecified() {
			return fmt.Errorf("不能监听所有网卡，请选择一个具体地址")
		}
	} else if enabled {
		return fmt.Errorf("开启前请先选择绑定地址")
	}
	if len(hostnames) > 8 {
		return fmt.Errorf("主机名最多 8 个")
	}
	cleaned := make([]string, 0, len(hostnames))
	for _, h := range hostnames {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if len(h) > 253 || !hostnamePattern.MatchString(h) {
			return fmt.Errorf("主机名 %q 不合法", h)
		}
		cleaned = append(cleaned, h)
	}
	if err := g.store.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port, c.Hostnames = enabled, bindAddr, port, cleaned
		return nil
	}); err != nil {
		return err
	}
	g.Apply()
	return nil
}

// NewPairing 生成一次性配对码并拼出二维码 URL。参数放在 # 之后，不会发给服务器，也不进日志。
func (g *Gateway) NewPairing() (Pairing, error) {
	cfg := g.store.Snapshot()
	if !cfg.Enabled || cfg.BindAddr == "" {
		return Pairing{}, errNotEnabled
	}
	pk, err := g.store.PublicKey()
	if err != nil {
		return Pairing{}, err
	}
	code, expires, err := g.store.NewPairingCode()
	if err != nil {
		return Pairing{}, err
	}
	host := g.Addr()
	if host == "" {
		host = net.JoinHostPort(cfg.BindAddr, strconv.Itoa(cfg.Port))
	}
	return Pairing{URL: "http://" + host + "/#pair=" + code + "&pk=" + pk, ExpiresAt: expires}, nil
}

// localOnly 只放行来自本机回环地址、且不是网页发起的请求。
// 浏览器的跨站请求一定带 Origin；GUI 用的是 Go 的 HTTP 客户端，不带。
func localOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() || r.Header.Get("Origin") != "" {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "仅限本机访问"})
			return
		}
		next(w, r)
	}
}

// RegisterLocalRoutes 在 daemon 的本地 API 上注册远程访问的管理接口。
func (g *Gateway) RegisterLocalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/remote", localOnly(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("PUT /api/v1/remote", localOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled   bool     `json:"enabled"`
			BindAddr  string   `json:"bind_addr"`
			Port      int      `json:"port"`
			Hostnames []string `json:"hostnames"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "body 必须为 JSON"})
			return
		}
		if err := g.Configure(body.Enabled, body.BindAddr, body.Port, body.Hostnames); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("POST /api/v1/remote/pairing", localOnly(func(w http.ResponseWriter, r *http.Request) {
		p, err := g.NewPairing()
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errNotEnabled) {
				status = http.StatusConflict
			}
			writeJSONStatus(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, p)
	}))
	mux.HandleFunc("DELETE /api/v1/remote/devices/{id}", localOnly(func(w http.ResponseWriter, r *http.Request) {
		err := g.store.Revoke(r.PathValue("id"))
		switch {
		case errors.Is(err, ErrDeviceNotFound):
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		case err != nil:
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		default:
			writeJSONStatus(w, http.StatusOK, g.Status())
		}
	}))
}

// StartForDaemon 按 daemon 的监听地址定位配置文件并启动网关；拿不到配置目录时返回 nil。
func StartForDaemon(ctx context.Context, wm *engine.WorkspaceManager, listenAddr, version string) *Gateway {
	path := DefaultConfigPath(listenAddr)
	if path == "" {
		return nil
	}
	return Start(ctx, OpenStore(path), NewEngineBackend(wm), version)
}
