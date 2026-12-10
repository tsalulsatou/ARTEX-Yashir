// Package proxymod supervises the panel's built-in proxy engines (mihomo and
// Tor) and composes them into one local entry point.
//
// The rest of the panel knows nothing about this package: it publishes a single
// proxy address (the entry port) into the existing global_proxy setting, and
// every consumer — the recording proxy's upstream, WebFetch, the browser MCP,
// custom HTTP tools, and the per-task sandbox egress proxy — keeps using that
// one string. Changing the topology changes the value, not the plumbing.
package proxymod

import (
	"fmt"
	"net"
	"strings"
)

// Mode is the composed egress topology.
type Mode string

const (
	// ModeOff means no proxy at all: global_proxy is cleared.
	ModeOff Mode = "off"
	// ModeManual is the pre-module behaviour: the operator types an address.
	ModeManual Mode = "manual"
	// ModeMihomo exits through a mihomo instance (subscription nodes, optional
	// multi-hop relay).
	ModeMihomo Mode = "mihomo"
	// ModeTor exits through Tor.
	ModeTor Mode = "tor"
	// ModeMihomoTor enters mihomo, which dials its final hop through Tor.
	ModeMihomoTor Mode = "mihomo_tor"
	// ModeTorMihomo enters Tor, whose own outbound goes through mihomo
	// (torrc Socks5Proxy).
	ModeTorMihomo Mode = "tor_mihomo"
)

// Modes lists every accepted value, in the order the panel offers them.
var Modes = []Mode{ModeOff, ModeManual, ModeMihomo, ModeTor, ModeMihomoTor, ModeTorMihomo}

// ParseMode validates a stored mode. An empty value is ModeOff.
func ParseMode(s string) (Mode, error) {
	m := Mode(strings.ToLower(strings.TrimSpace(s)))
	if m == "" {
		return ModeOff, nil
	}
	for _, known := range Modes {
		if m == known {
			return m, nil
		}
	}
	return "", fmt.Errorf("unknown proxy mode %q", s)
}

// UsesMihomo reports whether the mode runs a mihomo process.
func (m Mode) UsesMihomo() bool {
	return m == ModeMihomo || m == ModeMihomoTor || m == ModeTorMihomo
}

// UsesTor reports whether the mode runs a Tor process.
func (m Mode) UsesTor() bool {
	return m == ModeTor || m == ModeMihomoTor || m == ModeTorMihomo
}

// EntryPort is the port the composed proxy listens on, i.e. the port the
// published global_proxy points at. It is the port of whichever engine the
// client meets first.
func (m Mode) EntryPort(c Config) int {
	// The entry is whichever engine the client meets first. With arti patched
	// both compositions are real: mihomo_tor enters Tor and Tor's own channels
	// ride the node chain; tor_mihomo enters mihomo with Tor as its first hop.
	switch m {
	case ModeTor, ModeMihomoTor:
		return c.TorPort
	default:
		return c.MihomoPort
	}
}

// Config is everything the supervisor needs to build the topology.
type Config struct {
	Mode Mode
	// Dir is the panel data directory; the supervisor owns <Dir>/proxy.
	Dir string

	MihomoPort int
	TorPort    int

	// Chain is the relay order for multi-hop: 0 or 1 entries means a single
	// hop, 2+ makes mihomo dial them in sequence. Names must exist in the
	// subscription.
	Chain []string
	// Selector is the node (or subscription group) a single-hop mode exits
	// through. Empty means the first node.
	Selector string

	// Failover turns a single-node exit into a mihomo `url-test` pool: every
	// subscription node is measured on an interval and the fastest one carries
	// the traffic. A dead node is skipped and a slow one stops dragging requests
	// down — both happen constantly with a pinned node.
	Failover bool

	// BindAll makes the entry listener bind every interface instead of
	// loopback. A task container reaches the panel through the host gateway,
	// which needs a published port, which in turn needs a non-loopback
	// listener inside the panel container. Off by default: on a bare host,
	// loopback keeps the engines from becoming a LAN-wide open proxy.
	BindAll bool
}

// Defaults for the ports. They are ordinary Clash/Tor defaults so an operator
// who already knows those tools is not surprised.
const (
	DefaultMihomoPort = 7890
	DefaultTorPort    = 9050
)

// Normalize fills in defaults and validates the topology.
func (c Config) Normalize() (Config, error) {
	m, err := ParseMode(string(c.Mode))
	if err != nil {
		return c, err
	}
	c.Mode = m
	if c.MihomoPort == 0 {
		c.MihomoPort = DefaultMihomoPort
	}
	if c.TorPort == 0 {
		c.TorPort = DefaultTorPort
	}
	if c.MihomoPort == c.TorPort {
		return c, fmt.Errorf("mihomo and tor cannot share port %d", c.MihomoPort)
	}
	for _, p := range []int{c.MihomoPort, c.TorPort} {
		if p < 1 || p > 65535 {
			return c, fmt.Errorf("port %d out of range", p)
		}
	}
	// A chain is only consulted when mihomo runs. In a two-engine topology it
	// means the hops *before* the other engine (mihomo_tor: node A -> node B ->
	// tor), which dialer-proxy expresses; in tor/off it is simply unused. So
	// neither case is an error — an operator switching modes keeps the chain.
	c.Chain = cleanChain(c.Chain)
	return c, nil
}

func cleanChain(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, n := range in {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// MaxHops bounds a relay chain: every extra hop multiplies the latency and the
// chance that one dead node stalls the whole task.
const MaxHops = 4

// ValidateChain checks the relay length and that every hop is a known proxy.
func ValidateChain(chain []string, known map[string]bool) error {
	if len(chain) > MaxHops {
		return fmt.Errorf("a chain of %d hops exceeds the limit of %d", len(chain), MaxHops)
	}
	for _, n := range chain {
		if !known[n] {
			return fmt.Errorf("chain hop %q is not a proxy in the subscription", n)
		}
	}
	return nil
}

// EntryURL is the proxy address published to global_proxy. SOCKS5 is the
// common denominator: both engines speak it, and every consumer in the panel
// (MITM upstream, WebFetch, the browser, the sandbox egress proxy) accepts it.
func (c Config) EntryURL() string {
	if !c.Mode.UsesMihomo() && !c.Mode.UsesTor() {
		return ""
	}
	return fmt.Sprintf("socks5://127.0.0.1:%d", c.Mode.EntryPort(c))
}

// portFree reports whether nothing is listening on the loopback port.
func portFree(port int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}
