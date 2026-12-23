package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	// Push 表示这台设备开了推送通知。
	Push bool `json:"push"`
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
	// RelayURL 为空表示没有配置中继。访问密钥不回传，只说明有没有设置。
	RelayURL       string `json:"relay_url,omitempty"`
	RelayKeySet    bool   `json:"relay_key_set,omitempty"`
	RelayConnected bool   `json:"relay_connected,omitempty"`
	RelayError     string `json:"relay_error,omitempty"`
	// 一键部署中继：这个系统支不支持、托管中继的自动更新状态、最近一次部署的进度。
	RelayDeploySupported bool           `json:"relay_deploy_supported"`
	RelayManaged         *ManagedStatus `json:"relay_managed,omitempty"`
	RelayDeploy          *DeployStatus  `json:"relay_deploy,omitempty"`
}

// Settings 是一次设置修改。RelayURL、RelayKey 为 nil 表示保持不变，
// 这样不认识中继的旧版 GUI 保存设置时不会把中继配置清掉。
type Settings struct {
	Enabled   bool
	BindAddr  string
	Port      int
	Hostnames []string
	RelayURL  *string
	RelayKey  *string
}

// 配对链接走哪条路。
const (
	ViaDirect = "direct"
	ViaRelay  = "relay"
)

// Pairing 是一次配对的二维码内容与过期时间。
type Pairing struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

var (
	errNotEnabled   = errors.New("请先开启远程访问，并选择绑定地址或填写中继地址")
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
	g.mu.Lock()
	cfg := g.store.Snapshot()
	managed, deploy := g.deployView(cfg)
	g.mu.Unlock()
	st := Status{
		Enabled: cfg.Enabled, BindAddr: cfg.BindAddr, Port: cfg.Port,
		Hostnames:            append([]string{}, cfg.Hostnames...),
		Devices:              make([]DeviceView, 0, len(cfg.Devices)),
		Addresses:            LocalAddresses(),
		RelayDeploySupported: relayDeploySupported, RelayManaged: managed, RelayDeploy: deploy,
	}
	if st.Port == 0 {
		st.Port = DefaultPort
	}
	st.ListenAddr = g.Addr()
	st.Listening = st.ListenAddr != ""
	st.Error = g.ListenError()
	st.RelayURL, st.RelayKeySet = cfg.RelayURL, cfg.RelayKey != ""
	st.RelayConnected, st.RelayError = g.RelayState()
	if err := g.store.LoadError(); err != nil {
		st.ConfigError = "配置文件无法读取，已按关闭处理：" + err.Error()
	}
	for _, d := range cfg.Devices {
		st.Devices = append(st.Devices, DeviceView{ID: d.ID, Name: d.Name, CreatedAt: d.CreatedAt, LastUsedAt: d.LastUsedAt, Push: d.Push != nil})
	}
	return st
}

// Configure 校验并保存远程访问设置，然后让网关立即生效。
func (g *Gateway) Configure(s Settings) error {
	g.relayConfigMu.Lock()
	defer g.relayConfigMu.Unlock()
	enabled, port, hostnames := s.Enabled, s.Port, s.Hostnames
	bindAddr := strings.TrimSpace(s.BindAddr)
	cur := g.store.Snapshot()
	relayURL, relayKey := cur.RelayURL, cur.RelayKey
	if s.RelayURL != nil {
		normalized, err := normalizeRelayURL(*s.RelayURL)
		if err != nil {
			return err
		}
		relayURL = normalized
	}
	if s.RelayKey != nil {
		relayKey = strings.TrimSpace(*s.RelayKey)
		if len(relayKey) > 256 {
			return fmt.Errorf("访问密钥太长")
		}
	}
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
	} else if enabled && relayURL == "" {
		return fmt.Errorf("开启前请先选择绑定地址，或填写中继地址")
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
	if relayURL != cur.RelayURL || relayKey != cur.RelayKey {
		g.mu.Lock()
		busy := g.deployBusy || g.updating
		g.mu.Unlock()
		if busy {
			return errDeployBusy
		}
	}
	var dropped *RelayManaged
	if err := g.store.Update(func(c *Config) error {
		c.Enabled, c.BindAddr, c.Port, c.Hostnames = enabled, bindAddr, port, cleaned
		if relayURL != c.RelayURL {
			// 换了中继或者不用中继了：原来那个不再由 Hivetty 管理。
			dropped, c.RelayManaged = c.RelayManaged, nil
		}
		c.RelayURL, c.RelayKey = relayURL, relayKey
		return nil
	}); err != nil {
		return err
	}
	g.Apply()
	if dropped != nil {
		// 设置已经保存并生效；删钥匙串里的 Token 尽力而为，失败不能让界面以为保存失败。
		_ = g.secrets.Delete(dropped.AccountID)
	}
	return nil
}

// NewPairing 生成一次性配对码并拼出二维码 URL。参数放在 # 之后，不会发给服务器，也不进日志。
// via 指定走直连还是中继；为空时优先直连（旧版 GUI 不传这个参数）。
func (g *Gateway) NewPairing(via string) (Pairing, error) {
	cfg := g.store.Snapshot()
	if via == "" {
		via = ViaDirect
		if cfg.BindAddr == "" {
			via = ViaRelay
		}
	}
	switch {
	case via != ViaDirect && via != ViaRelay:
		return Pairing{}, fmt.Errorf("不认识的配对方式 %q", via)
	case !cfg.Enabled, via == ViaDirect && cfg.BindAddr == "", via == ViaRelay && cfg.RelayURL == "":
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
	if via == ViaRelay {
		link := cfg.RelayURL + "/#pair=" + code + "&pk=" + pk + "&room=" + relayRoom(cfg.RelaySecret)
		return Pairing{URL: link, ExpiresAt: expires}, nil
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
	mux.HandleFunc("POST /api/v1/remote/relay/update", localOnly(func(w http.ResponseWriter, r *http.Request) {
		if err := g.RetryRelayUpdate(); err != nil {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("POST /api/v1/remote/relay/deploy", localOnly(func(w http.ResponseWriter, r *http.Request) {
		var body DeployRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "body 必须为 JSON"})
			return
		}
		if err := g.StartDeploy(body); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errDeployBusy) {
				status = http.StatusConflict
			}
			writeJSONStatus(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("GET /api/v1/remote", localOnly(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("PUT /api/v1/remote", localOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled   bool     `json:"enabled"`
			BindAddr  string   `json:"bind_addr"`
			Port      int      `json:"port"`
			Hostnames []string `json:"hostnames"`
			RelayURL  *string  `json:"relay_url"`
			RelayKey  *string  `json:"relay_key"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "body 必须为 JSON"})
			return
		}
		err := g.Configure(Settings{
			Enabled: body.Enabled, BindAddr: body.BindAddr, Port: body.Port, Hostnames: body.Hostnames,
			RelayURL: body.RelayURL, RelayKey: body.RelayKey,
		})
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errDeployBusy) {
				status = http.StatusConflict
			}
			writeJSONStatus(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONStatus(w, http.StatusOK, g.Status())
	}))
	mux.HandleFunc("POST /api/v1/remote/pairing", localOnly(func(w http.ResponseWriter, r *http.Request) {
		// 请求体可以为空（旧版 GUI），也可以是 {"via":"relay"}。
		var body struct {
			Via string `json:"via"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "body 必须为 JSON"})
			return
		}
		p, err := g.NewPairing(body.Via)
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

// phoneLinger 是 Agent 停下后，还要让电脑醒着多久等手机上的回复。
const phoneLinger = 30 * time.Minute

// KeepAwakeLinger 在开着远程访问、配对过手机时返回 phoneLinger：收到「等你确认」的通知再回复时，电脑得还醒着。
func (g *Gateway) KeepAwakeLinger() time.Duration {
	if g == nil {
		return 0
	}
	if cfg := g.store.Snapshot(); cfg.Enabled && len(cfg.Devices) > 0 {
		return phoneLinger
	}
	return 0
}
