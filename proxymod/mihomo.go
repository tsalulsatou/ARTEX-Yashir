package proxymod

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Proxy is one node of a subscription.
type Proxy struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Server string         `json:"server,omitempty"`
	Port   int            `json:"port,omitempty"`
	Raw    map[string]any `json:"-"`
}

// Group is one proxy-group of a subscription, kept so the panel can offer a
// group as a single selector instead of its members.
type Group struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Members []string `json:"members"`
}

// Subscription is a parsed Clash configuration.
type Subscription struct {
	Proxies   []Proxy   `json:"proxies"`
	Groups    []Group   `json:"groups"`
	Providers []string  `json:"providers,omitempty"`
	Source    string    `json:"source,omitempty"`
	FetchedAt time.Time `json:"fetched_at,omitempty"`
	// Raw is the YAML the subscription served. The generated config keeps each
	// proxy object verbatim: rewriting them would drop protocol fields
	// (ws-opts, reality-opts, …) this package does not model.
	Raw []byte `json:"-"`
}

// ParseSubscription reads a Clash YAML document. It accepts the three shapes
// subscriptions actually serve: a full config, a bare `proxies:` list, and a
// config whose nodes live behind `proxy-providers` (the provider URLs are
// reported, not fetched here).
func ParseSubscription(raw []byte, source string) (Subscription, error) {
	sub := Subscription{Source: source, FetchedAt: time.Now().UTC()}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return sub, fmt.Errorf("empty subscription")
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return sub, fmt.Errorf("subscription is not YAML: %w", err)
	}
	sub.Raw = raw
	for _, item := range asSlice(doc["proxies"]) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := asString(m["name"])
		if name == "" {
			continue
		}
		sub.Proxies = append(sub.Proxies, Proxy{
			Name:   name,
			Type:   asString(m["type"]),
			Server: asString(m["server"]),
			Port:   asInt(m["port"]),
			Raw:    m,
		})
	}
	for _, item := range asSlice(doc["proxy-groups"]) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		g := Group{Name: asString(m["name"]), Type: asString(m["type"])}
		for _, member := range asSlice(m["proxies"]) {
			if s := asString(member); s != "" {
				g.Members = append(g.Members, s)
			}
		}
		if g.Name != "" {
			sub.Groups = append(sub.Groups, g)
		}
	}
	if providers, ok := doc["proxy-providers"].(map[string]any); ok {
		for name := range providers {
			sub.Providers = append(sub.Providers, name)
		}
	}
	if len(sub.Proxies) == 0 && len(sub.Providers) == 0 {
		return sub, fmt.Errorf("subscription has no proxies")
	}
	return sub, nil
}

// Names returns every proxy name, in subscription order.
func (s Subscription) Names() []string {
	out := make([]string, 0, len(s.Proxies))
	for _, p := range s.Proxies {
		out = append(out, p.Name)
	}
	return out
}

// Has reports whether the subscription defines name.
func (s Subscription) Has(name string) bool {
	for _, p := range s.Proxies {
		if p.Name == name {
			return true
		}
	}
	for _, g := range s.Groups {
		if g.Name == name {
			return true
		}
	}
	return false
}

// mihomoDoc is the config this module generates. Everything the subscription
// said about a proxy is preserved; only the rules are ours, so a
// subscription's own `DIRECT` rules cannot route around the proxy.
type mihomoDoc struct {
	MixedPort   int              `yaml:"mixed-port"`
	AllowLan    bool             `yaml:"allow-lan"`
	Mode        string           `yaml:"mode"`
	LogLevel    string           `yaml:"log-level"`
	IPv6        bool             `yaml:"ipv6"`
	Proxies     []map[string]any `yaml:"proxies,omitempty"`
	ProxyGroups []mihomoGroup    `yaml:"proxy-groups,omitempty"`
	Rules       []string         `yaml:"rules"`
}

// mihomoGroup is one proxy-group. "select" pins a choice, "fallback" walks the
// list until one answers.
type mihomoGroup struct {
	Name     string   `yaml:"name"`
	Type     string   `yaml:"type"`
	Proxies  []string `yaml:"proxies"`
	URL      string   `yaml:"url,omitempty"`
	Interval int      `yaml:"interval,omitempty"`
	// Tolerance keeps two near-equal nodes from flapping back and forth.
	Tolerance uint16 `yaml:"tolerance,omitempty"`
	// MaxFailedTimes is how many failures (timeouts; a refused connection
	// switches immediately) trip a re-test. mihomo defaults to 5.
	MaxFailedTimes int `yaml:"max-failed-times,omitempty"`
}

// torProxyName is the synthetic node a mihomo_tor topology dials last.
const torProxyName = "ARTEX-TOR"

// outGroupName names the group the failover topology routes into.
const outGroupName = "ARTEX-OUT"

// spareGroupName is the latency-ranked pool the fallback lands on.
const spareGroupName = "ARTEX-SPARES"

// hopName is the clone a multi-hop chain uses for hop i (0-based). Cloning
// instead of rewriting the subscription's own proxy keeps the original usable
// on its own.
func hopName(i int) string { return fmt.Sprintf("ARTEX-HOP-%d", i) }

// GenerateMihomoConfig builds config.yaml for the topology.
//
// Multi-hop uses `dialer-proxy`: mihomo removed the `relay` group, and a proxy
// whose `dialer-proxy` names another proxy dials its server *through* it. A
// chain A -> B -> C is therefore: clone of B with dialer-proxy=A, clone of C
// with dialer-proxy=that clone, and the outbound is the last clone.
func GenerateMihomoConfig(c Config, sub Subscription) []byte {
	doc := mihomoDoc{
		MixedPort: c.MihomoPort,
		AllowLan:  c.BindAll,
		Mode:      "rule",
		LogLevel:  "warning",
		IPv6:      false,
	}
	byName := make(map[string]map[string]any, len(sub.Proxies))
	for _, p := range sub.Proxies {
		if p.Raw != nil {
			doc.Proxies = append(doc.Proxies, p.Raw)
			byName[p.Name] = p.Raw
		}
	}

	// Tor as a hop inside mihomo. Both chained topologies put it first, because
	// it is the only engine reachable from here: a later hop dials through it
	// (dialer-proxy), which Tor can do because it is a SOCKS server.
	//   mihomo_tor: hops = [tor]                  -> exits through Tor
	//   tor_mihomo: hops = [tor, node A, node B]  -> enters Tor, exits node B
	// A chain *before* Tor would need a remote hop to reach 127.0.0.1:9051,
	// which is why mihomo_tor ignores it.
	hops := make([]string, 0, len(c.Chain)+1)
	// tor_mihomo only: mihomo dials Tor as its first hop. In mihomo_tor the
	// order is reversed — arti sits above mihomo and sends its Tor channels
	// through it — so naming Tor as a hop here would loop.
	if c.Mode == ModeTorMihomo {
		tor := map[string]any{
			"name":   torProxyName,
			"type":   "socks5",
			"server": "127.0.0.1",
			"port":   c.TorPort,
		}
		doc.Proxies = append(doc.Proxies, tor)
		byName[torProxyName] = tor
		hops = append(hops, torProxyName)
	}
	{
		for _, hop := range c.Chain {
			if _, ok := byName[hop]; ok {
				hops = append(hops, hop)
			}
		}
	}

	var out string
	// One hop (or none) means a single exit: the only case failover applies to.
	single := len(hops) <= 1
	switch {
	case len(hops) == 0:
		// Single hop: the chosen node, else the first one, else DIRECT.
		switch {
		case c.Selector != "" && byName[c.Selector] != nil:
			out = c.Selector
		case len(sub.Proxies) > 0:
			out = sub.Proxies[0].Name
		default:
			out = "DIRECT"
		}
	case len(hops) == 1:
		out = hops[0]
	default:
		prev := hops[0]
		for i := 1; i < len(hops); i++ {
			clone := cloneProxy(byName[hops[i]], hopName(i), prev)
			doc.Proxies = append(doc.Proxies, clone)
			byName[hopName(i)] = clone
			prev = hopName(i)
		}
		out = prev
	}
	// Auto-selection only makes sense for a single exit: a multi-hop chain pins
	// every hop, so there is nothing to choose between.
	if single && c.Failover && out != "DIRECT" {
		// The operator's choice is the exit while it works. Only when it stops
		// answering does the group move on — so this is `fallback`, not
		// `url-test` (which would quietly ignore the pick and always take the
		// fastest node).
		//
		// The spares are themselves a url-test group, so the fallback lands on
		// the lowest-latency survivor instead of the next one in file order.
		// Every other subscription node is a candidate, so "fastest available"
		// means the whole subscription rather than its first few entries.
		spares := make([]string, 0, len(sub.Proxies))
		for _, p := range sub.Proxies {
			if p.Name == out {
				continue
			}
			spares = append(spares, p.Name)
		}
		switch {
		case len(spares) == 0:
			// Nothing to fall back to: keep the pinned node as the exit.
		case len(spares) == 1:
			doc.ProxyGroups = append(doc.ProxyGroups, mihomoGroup{
				Name:    outGroupName,
				Type:    "fallback",
				Proxies: []string{out, spares[0]},
			})
			out = outGroupName
		default:
			doc.ProxyGroups = append(doc.ProxyGroups, mihomoGroup{
				Name:           spareGroupName,
				Type:           "url-test",
				Proxies:        spares,
				URL:            DefaultTestURL,
				Interval:       120,
				Tolerance:      50,
				MaxFailedTimes: 2,
			})
			doc.ProxyGroups = append(doc.ProxyGroups, mihomoGroup{
				Name:    outGroupName,
				Type:    "fallback",
				Proxies: []string{out, spareGroupName},
			})
			out = outGroupName
		}
	}
	doc.Rules = []string{"MATCH," + out}

	raw, err := yaml.Marshal(doc)
	if err != nil {
		// Marshalling a document built from parsed YAML cannot fail on types we
		// produced; a broken document would still start mihomo in DIRECT mode.
		return []byte(fmt.Sprintf("mixed-port: %d\nrules:\n  - MATCH,DIRECT\n", c.MihomoPort))
	}
	return raw
}

// cloneProxy copies a proxy definition and renames it, adding the upstream it
// must dial through. Only the top-level keys change, so nested protocol options
// stay shared and untouched.
func cloneProxy(raw map[string]any, name, dialer string) map[string]any {
	out := make(map[string]any, len(raw)+2)
	for k, v := range raw {
		out[k] = v
	}
	out["name"] = name
	if dialer != "" {
		out["dialer-proxy"] = dialer
	}
	return out
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}
