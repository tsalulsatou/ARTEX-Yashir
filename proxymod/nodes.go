package proxymod

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/tunnel"
)

// NodeLatency is one node's probe result.
type NodeLatency struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	DelayMS int    `json:"delay_ms,omitempty"`
	Error   string `json:"error,omitempty"`
}

// DefaultTestURL is what mihomo's own URLTest uses: a small, widely reachable
// 204 endpoint that measures the round trip through the node.
const DefaultTestURL = "http://www.gstatic.com/generate_204"

// TestNodes probes every named node through the running tunnel.
//
// mihomo's C.Proxy carries URLTest, which dials the test URL through that one
// adapter and returns the round trip in milliseconds — the same measurement the
// Clash dashboard shows. Probes run concurrently; each is bounded by timeout.
func (e *mihomoEngine) TestNodes(names []string, testURL string, timeout time.Duration) []NodeLatency {
	if testURL == "" {
		testURL = DefaultTestURL
	}
	proxies := tunnel.Proxies()

	out := make([]NodeLatency, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		out[i] = NodeLatency{Name: name, Error: "not found in the tunnel"}
		p, ok := proxies[name]
		if !ok {
			continue
		}
		wg.Add(1)
		go func(i int, name string, p constant.Proxy) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			delay, err := p.URLTest(ctx, testURL, nil)
			if err != nil {
				out[i] = NodeLatency{Name: name, Error: err.Error()}
				return
			}
			out[i] = NodeLatency{Name: name, OK: true, DelayMS: int(delay)}
		}(i, name, p)
	}
	wg.Wait()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// TestNodes probes nodes through the running mihomo tunnel.
func (s *Supervisor) TestNodes(names []string, testURL string, timeout time.Duration) []NodeLatency {
	return s.mihomo.TestNodes(names, testURL, timeout)
}

// StartMihomo brings the engine up with the given topology without publishing
// it: the operator may want the listener for something else than task egress.
func (s *Supervisor) StartMihomo(c Config, sub Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cn, err := c.Normalize()
	if err != nil {
		return err
	}
	return s.mihomo.apply(cn, sub)
}

// StopMihomo closes mihomo's listeners.
func (s *Supervisor) StopMihomo() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mihomo.stop()
}

// StartTor bootstraps arti without publishing it.
func (s *Supervisor) StartTor(c Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cn, err := c.Normalize()
	if err != nil {
		return err
	}
	return s.tor.start(cn.TorPort, cn.Dir+"/proxy/arti", "", cn.BindAll)
}

// StopTor marks arti stopped.
func (s *Supervisor) StopTor() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tor.stop()
}
