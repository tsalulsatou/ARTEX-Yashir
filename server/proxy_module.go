package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/proxymod"
	"github.com/Autumn-27/artex/traffic"
)

// proxyModuleView is what GET /api/proxy returns: the stored topology, the
// engines' live state, and the cached subscription's shape.
type proxyModuleView struct {
	Mode        string          `json:"mode"`
	MihomoPort  int             `json:"mihomo_port"`
	TorPort     int             `json:"tor_port"`
	Chain       []string        `json:"chain"`
	Selector    string          `json:"selector"`
	ManualProxy string          `json:"manual_proxy,omitempty"`
	Failover    bool            `json:"failover"`
	Entry       string          `json:"entry"`
	Status      proxymod.Status `json:"status"`
	Subscribed  bool            `json:"subscribed"`
	// SubscriptionURL is masked when set: it usually carries a token.
	SubscriptionURL string           `json:"subscription_url"`
	SubscriptionAt  string           `json:"subscription_fetched_at,omitempty"`
	Proxies         []proxymod.Proxy `json:"proxies"`
	Groups          []proxymod.Group `json:"groups"`
	Providers       []string         `json:"providers,omitempty"`
	MaxHops         int              `json:"max_hops"`
}

// proxyModuleDir is where the module keeps configs, logs and the cached
// subscription.
func (m *Manager) proxyModuleDir() string {
	if m.proxyMod != nil {
		return m.proxyMod.Dir()
	}
	return filepath.Join(m.dir, "proxy")
}

// subscriptionCachePath is the cached subscription document.
func (m *Manager) subscriptionCachePath() string {
	return filepath.Join(m.proxyModuleDir(), "subscription.yaml")
}

// loadCachedSubscription returns the last successfully fetched subscription.
// A missing cache is an empty subscription, not an error: a manual topology
// does not need one.
func (m *Manager) loadCachedSubscription() proxymod.Subscription {
	raw, err := os.ReadFile(m.subscriptionCachePath())
	if err != nil {
		return proxymod.Subscription{}
	}
	sub, err := proxymod.ParseSubscription(raw, "cache")
	if err != nil {
		return proxymod.Subscription{}
	}
	sub.Raw = raw
	return sub
}

// saveCachedSubscription writes the subscription document atomically.
func (m *Manager) saveCachedSubscription(raw []byte) error {
	dir := m.proxyModuleDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := m.subscriptionCachePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.subscriptionCachePath())
}

// proxyModuleConfig assembles the supervisor config from the stored topology.
func (m *Manager) proxyModuleConfig(st db.ProxyModuleState) (proxymod.Config, error) {
	mode, err := proxymod.ParseMode(st.Mode)
	if err != nil {
		return proxymod.Config{}, err
	}
	cfg := proxymod.Config{
		Mode:       mode,
		Dir:        m.dir,
		MihomoPort: st.MihomoPort,
		TorPort:    st.TorPort,
		Chain:      st.Chain,
		Selector:   st.Selector,
		BindAll:    m.proxyModuleBindAll(),
	}
	return cfg.Normalize()
}

// ApplyProxyModule reconciles the engines and publishes the entry address into
// the existing global proxy path, so the MITM upstream, WebFetch, the browser
// MCP and the sandbox egress chain all follow one value.
//
// A failure leaves the previous address published: a topology that did not come
// up must not silently fall back to direct egress.
func (m *Manager) ApplyProxyModule() (proxymod.Status, error) {
	st, err := m.pg.GetProxyModule()
	if err != nil {
		return proxymod.Status{}, err
	}
	cfg, err := m.proxyModuleConfig(st)
	if err != nil {
		return proxymod.Status{}, err
	}
	m.globalProxyMu.Lock()
	defer m.globalProxyMu.Unlock()

	status, applyErr := m.proxyMod.Apply(cfg, m.loadCachedSubscription())
	if !cfg.Mode.UsesMihomo() && !cfg.Mode.UsesTor() {
		// No engine: manual publishes the operator's own address, off clears
		// only an address this module published.
		switch {
		case cfg.Mode == proxymod.ModeManual:
			want := strings.TrimSpace(st.ManualProxy)
			if want != "" {
				if _, err := traffic.ValidateProxyURL(want); err != nil {
					return status, err
				}
			}
			if err := m.pg.SetManualGlobalProxy(want); err != nil {
				return status, err
			}
			m.applyGlobalProxy(want)
		case isModuleEntry(m.GlobalProxy(), cfg):
			if err := m.pg.SetManualGlobalProxy(""); err == nil {
				m.applyGlobalProxy("")
			}
		}
		return status, applyErr
	}
	if applyErr != nil {
		return status, applyErr
	}
	entry := cfg.EntryURL()
	if err := m.pg.SetManualGlobalProxy(entry); err != nil {
		return status, err
	}
	if applied := m.applyGlobalProxy(entry); applied.Recorder == applyFailed {
		return status, errors.New("the proxy engines are up but the recording proxy did not take the new upstream")
	}
	return status, nil
}

// proxyModuleBindAllSetting selects the entry listener's bind scope.
// "any" is required when the panel runs in a container: a task container
// reaches it through the host gateway and a published port.
const proxyModuleBindAllSetting = "proxy_module_bind"

// proxyModuleBindAll reports whether the engines bind every interface. The
// stored setting wins; ARTEX_PROXY_MODULE_BIND=any is the deployment default
// (docker-compose sets it).
func (m *Manager) proxyModuleBindAll() bool {
	if v, ok, err := m.pg.GetSetting(proxyModuleBindAllSetting); err == nil && ok {
		return strings.EqualFold(strings.TrimSpace(v), "any")
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("ARTEX_PROXY_MODULE_BIND")), "any")
}

// isModuleEntry reports whether addr is one of the addresses this module
// publishes, i.e. a loopback address on one of its own ports.
func isModuleEntry(addr string, cfg proxymod.Config) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	for _, port := range []int{cfg.MihomoPort, cfg.TorPort} {
		if strings.HasSuffix(addr, fmt.Sprintf("127.0.0.1:%d", port)) {
			return true
		}
	}
	return false
}

// StopProxyModule stops both engines (used at shutdown and by the panel).
func (m *Manager) StopProxyModule() error {
	if m.proxyMod == nil {
		return nil
	}
	return m.proxyMod.Stop()
}

// --- HTTP ---

func (m *Manager) proxyModuleView(st db.ProxyModuleState, status proxymod.Status, sub proxymod.Subscription) proxyModuleView {
	mode := st.Mode
	if mode == "" {
		mode = string(proxymod.ModeOff)
	}
	v := proxyModuleView{
		Mode:        mode,
		MihomoPort:  st.MihomoPort,
		TorPort:     st.TorPort,
		Chain:       st.Chain,
		Selector:    st.Selector,
		ManualProxy: st.ManualProxy,
		Failover:    st.Failover,
		Entry:       status.Entry,
		Status:      status,
		Proxies:     sub.Proxies,
		Groups:      sub.Groups,
		Providers:   sub.Providers,
		MaxHops:     proxymod.MaxHops,
	}
	if v.MihomoPort == 0 {
		v.MihomoPort = proxymod.DefaultMihomoPort
	}
	if v.TorPort == 0 {
		v.TorPort = proxymod.DefaultTorPort
	}
	if v.Chain == nil {
		// A never-configured topology serialises as null; the panel indexes it.
		v.Chain = []string{}
	}
	if v.Proxies == nil {
		v.Proxies = []proxymod.Proxy{}
	}
	if v.Groups == nil {
		v.Groups = []proxymod.Group{}
	}
	if m.pg != nil {
		if url, err := m.pg.GetProxySubscription(); err == nil && url != "" {
			v.Subscribed = true
			v.SubscriptionURL = maskedSecret(url)
		}
	}
	if fi, err := os.Stat(m.subscriptionCachePath()); err == nil {
		v.SubscriptionAt = fi.ModTime().UTC().Format(time.RFC3339)
	}
	return v
}

// GET /api/proxy
func (s *Server) proxyGet(w http.ResponseWriter, r *http.Request) {
	m := s.m
	st, err := m.pg.GetProxyModule()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cfg, cfgErr := m.proxyModuleConfig(st)
	if cfgErr != nil {
		cfg = proxymod.Config{Mode: proxymod.ModeOff}
	}
	status := m.proxyMod.Status(cfg)
	writeJSON(w, 200, m.proxyModuleView(st, status, m.loadCachedSubscription()))
}

// PUT /api/proxy saves the topology and applies it.
func (s *Server) proxyPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode            *string  `json:"mode"`
		MihomoPort      *int     `json:"mihomo_port"`
		TorPort         *int     `json:"tor_port"`
		Chain           []string `json:"chain"`
		Selector        *string  `json:"selector"`
		ManualProxy     *string  `json:"manual_proxy"`
		Failover        *bool    `json:"failover"`
		SubscriptionURL *string  `json:"subscription_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	m := s.m
	st, err := m.pg.GetProxyModule()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if req.Mode != nil {
		if _, err := proxymod.ParseMode(*req.Mode); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		st.Mode = *req.Mode
	}
	if req.MihomoPort != nil {
		st.MihomoPort = *req.MihomoPort
	}
	if req.TorPort != nil {
		st.TorPort = *req.TorPort
	}
	if req.Chain != nil {
		st.Chain = req.Chain
	}
	if req.Selector != nil {
		st.Selector = *req.Selector
	}
	if req.ManualProxy != nil {
		st.ManualProxy = strings.TrimSpace(*req.ManualProxy)
	}
	if req.Failover != nil {
		st.Failover = *req.Failover
	}
	// Validated before anything is written, so a bad topology changes nothing.
	if _, err := m.proxyModuleConfig(st); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := m.pg.SetProxyModule(st); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if req.SubscriptionURL != nil {
		url := strings.TrimSpace(*req.SubscriptionURL)
		if isMaskedSecret(url) {
			url = ""
		} else if url != "" {
			if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
				writeErr(w, 400, "subscription_url must be http:// or https://")
				return
			}
		}
		if !isMaskedSecret(*req.SubscriptionURL) {
			if err := m.pg.SetProxySubscription(url); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
		}
	}
	status, applyErr := m.ApplyProxyModule()
	view := m.proxyModuleView(st, status, m.loadCachedSubscription())
	if applyErr != nil {
		view.Status.Mihomo.LastError = joinErr(view.Status.Mihomo.LastError, applyErr)
	}
	writeJSON(w, 200, view)
}

// POST /api/proxy/apply reconciles without changing the stored topology.
func (s *Server) proxyApply(w http.ResponseWriter, r *http.Request) {
	status, err := s.m.ApplyProxyModule()
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error(), "status": status})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "status": status})
}

// POST /api/proxy/stop stops both engines and leaves global_proxy as it is, so
// a manual address keeps working.
func (s *Server) proxyStop(w http.ResponseWriter, r *http.Request) {
	if err := s.m.StopProxyModule(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// maxSubscriptionBytes bounds a fetched subscription: the largest real ones
// are a few hundred KB of YAML.
const maxSubscriptionBytes = 8 << 20

// POST /api/proxy/subscription/fetch pulls and parses the stored (or supplied)
// subscription URL, caches it, and returns the nodes it found.
func (s *Server) proxySubscriptionFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	url := strings.TrimSpace(req.URL)
	if isMaskedSecret(url) || url == "" {
		stored, err := s.m.pg.GetProxySubscription()
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		url = stored
	}
	if url == "" {
		writeErr(w, 400, "no subscription URL configured")
		return
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		writeErr(w, 400, "subscription URL must be http:// or https://")
		return
	}

	client := &http.Client{Timeout: 45 * time.Second}
	// The subscription is fetched directly: routing it through the proxy this
	// module is about to start would make the first fetch depend on the thing
	// it is fetching for.
	resp, err := client.Get(url)
	if err != nil {
		writeErr(w, 502, "fetch subscription: "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		writeErr(w, 502, "subscription returned HTTP "+strconv.Itoa(resp.StatusCode))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubscriptionBytes))
	if err != nil {
		writeErr(w, 502, "read subscription: "+err.Error())
		return
	}
	sub, err := proxymod.ParseSubscription(raw, url)
	if err != nil {
		writeErr(w, 422, err.Error())
		return
	}
	if err := s.m.saveCachedSubscription(raw); err != nil {
		writeErr(w, 500, "cache subscription: "+err.Error())
		return
	}
	if err := s.m.pg.SetProxySubscription(url); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"proxies":    sub.Proxies,
		"groups":     sub.Groups,
		"providers":  sub.Providers,
		"fetched_at": sub.FetchedAt,
	})
}

func joinErr(existing string, err error) string {
	if err == nil {
		return existing
	}
	if existing == "" {
		return err.Error()
	}
	return existing + "; " + err.Error()
}

// --- node latency and per-engine manual control ---

// POST /api/proxy/nodes/test probes every subscription node through mihomo and
// returns its round trip. A node that cannot be reached comes back with an
// error instead of a delay.
func (s *Server) proxyNodesTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Nodes []string `json:"nodes"`
		URL   string   `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	m := s.m
	sub := m.loadCachedSubscription()
	names := req.Nodes
	if len(names) == 0 {
		names = sub.Names()
	}
	if len(names) == 0 {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "no subscription nodes to test", "results": []proxymod.NodeLatency{}})
		return
	}
	st, err := m.pg.GetProxyModule()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cfg, err := m.proxyModuleConfig(st)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// The probe runs through the live tunnel, so mihomo has to be up.
	if status := m.proxyMod.Status(cfg); !status.Mihomo.Running {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "mihomo is not running; start it first", "results": []proxymod.NodeLatency{}})
		return
	}
	results := m.proxyMod.TestNodes(names, req.URL, 12*time.Second)
	writeJSON(w, 200, map[string]any{"ok": true, "results": results})
}

// POST /api/proxy/engines/{name}/start brings one engine up without changing
// the topology, so its listener can be used for something else.
func (s *Server) proxyEngineStart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	m := s.m
	st, err := m.pg.GetProxyModule()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cfg, err := m.proxyModuleConfig(st)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	switch name {
	case "mihomo":
		err = m.proxyMod.StartMihomo(cfg, m.loadCachedSubscription())
	case "tor":
		err = m.proxyMod.StartTor(cfg)
	default:
		writeErr(w, 400, "engine must be mihomo or tor")
		return
	}
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/proxy/engines/{name}/stop stops one engine, leaving the topology
// and the published address alone.
func (s *Server) proxyEngineStop(w http.ResponseWriter, r *http.Request) {
	switch r.PathValue("name") {
	case "mihomo":
		s.m.proxyMod.StopMihomo()
	case "tor":
		s.m.proxyMod.StopTor()
	default:
		writeErr(w, 400, "engine must be mihomo or tor")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
