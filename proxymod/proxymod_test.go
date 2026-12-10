package proxymod

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

const sampleSub = `
proxies:
  - {name: hk-1, type: ss, server: hk1.example, port: 443, cipher: aes-128-gcm, password: x}
  - {name: jp-1, type: trojan, server: jp1.example, port: 443, password: y, sni: jp1.example}
  - {name: us-1, type: vmess, server: us1.example, port: 443, uuid: z, alterId: 0}
proxy-groups:
  - {name: auto, type: url-test, proxies: [hk-1, jp-1]}
rules:
  - DOMAIN-SUFFIX,example.com,DIRECT
  - MATCH,auto
`

func TestParseSubscription(t *testing.T) {
	sub, err := ParseSubscription([]byte(sampleSub), "test")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(sub.Proxies); got != 3 {
		t.Fatalf("proxies = %d, want 3", got)
	}
	if sub.Proxies[1].Name != "jp-1" || sub.Proxies[1].Type != "trojan" {
		t.Fatalf("second proxy = %+v", sub.Proxies[1])
	}
	if len(sub.Groups) != 1 || sub.Groups[0].Name != "auto" || len(sub.Groups[0].Members) != 2 {
		t.Fatalf("groups = %+v", sub.Groups)
	}
	if !sub.Has("hk-1") || sub.Has("nope") {
		t.Fatal("Has() disagrees with the subscription")
	}
}

func TestParseSubscriptionRejectsEmpty(t *testing.T) {
	for _, raw := range []string{"", "   ", "proxies: []", "just a string"} {
		if _, err := ParseSubscription([]byte(raw), "t"); err == nil {
			t.Fatalf("ParseSubscription(%q) accepted it", raw)
		}
	}
}

// The subscription's own rules must not route around the proxy: our MATCH rule
// is the only one.
func TestGenerateMihomoConfigOverridesRules(t *testing.T) {
	sub, err := ParseSubscription([]byte(sampleSub), "t")
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Mode: ModeMihomo, MihomoPort: 7891}
	doc := string(GenerateMihomoConfig(c, sub))
	if strings.Contains(doc, "DOMAIN-SUFFIX,example.com,DIRECT") {
		t.Fatalf("subscription rule survived:\n%s", doc)
	}
	if !strings.Contains(doc, "MATCH,hk-1") {
		t.Fatalf("missing our MATCH rule:\n%s", doc)
	}
	if !strings.Contains(doc, "mixed-port: 7891") {
		t.Fatalf("port missing:\n%s", doc)
	}
	// Protocol fields the parser does not model must survive verbatim.
	for _, want := range []string{"cipher: aes-128-gcm", "sni: jp1.example", "alterId: 0"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("proxy field %q dropped:\n%s", want, doc)
		}
	}
}

func TestGenerateMihomoConfigMultiHop(t *testing.T) {
	sub, _ := ParseSubscription([]byte(sampleSub), "t")
	c := Config{Mode: ModeMihomo, MihomoPort: 7891, Chain: []string{"hk-1", "jp-1", "us-1"}}
	doc := string(GenerateMihomoConfig(c, sub))
	// mihomo removed the relay group; hops chain through dialer-proxy clones.
	if !strings.Contains(doc, "dialer-proxy: hk-1") {
		t.Fatalf("second hop does not dial through the first:\n%s", doc)
	}
	if !strings.Contains(doc, "dialer-proxy: ARTEX-HOP-1") {
		t.Fatalf("third hop does not dial through the second:\n%s", doc)
	}
	if !strings.Contains(doc, "MATCH,ARTEX-HOP-2") {
		t.Fatalf("the last clone is not the outbound:\n%s", doc)
	}
	if strings.Contains(doc, "type: relay") {
		t.Fatalf("relay group is gone from mihomo:\n%s", doc)
	}
}

// mihomo_tor: the last hop is the local Tor listener, and it is not in the
// subscription.
func TestGenerateMihomoConfigTorHop(t *testing.T) {
	sub, _ := ParseSubscription([]byte(sampleSub), "t")
	c := Config{Mode: ModeTorMihomo, MihomoPort: 7891, TorPort: 9051}
	doc := string(GenerateMihomoConfig(c, sub))
	if !strings.Contains(doc, "name: "+torProxyName) || !strings.Contains(doc, "port: 9051") {
		t.Fatalf("tor hop missing:\n%s", doc)
	}
	if !strings.Contains(doc, "MATCH,"+torProxyName) {
		t.Fatalf("tor hop not used as the outbound:\n%s", doc)
	}
}

// No subscription (or one with nothing usable) must still produce a startable
// config: mihomo as a plain local front.
func TestGenerateMihomoConfigWithoutProxies(t *testing.T) {
	c := Config{Mode: ModeMihomo, MihomoPort: 7891}
	doc := string(GenerateMihomoConfig(c, Subscription{}))
	if !strings.Contains(doc, "DIRECT") {
		t.Fatalf("empty subscription did not fall back to DIRECT:\n%s", doc)
	}
}

func TestModeEntryPort(t *testing.T) {
	c := Config{MihomoPort: 7891, TorPort: 9051}
	cases := map[Mode]int{
		ModeMihomo: 7891,
		ModeTor:    9051,
		// mihomo_tor enters Tor (Tor sits above mihomo); tor_mihomo enters
		// mihomo, which dials Tor as its first hop.
		ModeMihomoTor: 9051,
		ModeTorMihomo: 7891,
	}
	for mode, want := range cases {
		if got := mode.EntryPort(c); got != want {
			t.Fatalf("%s entry port = %d, want %d", mode, got, want)
		}
	}
}

func TestConfigNormalize(t *testing.T) {
	if _, err := (Config{Mode: "bogus"}).Normalize(); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if _, err := (Config{Mode: ModeMihomo, MihomoPort: 7000, TorPort: 7000}).Normalize(); err == nil {
		t.Fatal("shared port accepted")
	}
	c, err := (Config{Mode: ModeTor}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if c.MihomoPort != DefaultMihomoPort || c.TorPort != DefaultTorPort {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if c.EntryURL() != "socks5://127.0.0.1:9050" {
		t.Fatalf("entry = %q", c.EntryURL())
	}
	if (Config{Mode: ModeOff}).EntryURL() != "" {
		t.Fatal("off mode published an address")
	}
}

func TestValidateChain(t *testing.T) {
	known := map[string]bool{"a": true, "b": true}
	if err := ValidateChain([]string{"a", "b"}, known); err != nil {
		t.Fatal(err)
	}
	if err := ValidateChain([]string{"a", "zz"}, known); err == nil {
		t.Fatal("unknown hop accepted")
	}
	if err := ValidateChain([]string{"a", "a", "a", "a", "a"}, known); err == nil {
		t.Fatal("chain over the hop limit accepted")
	}
}

// A containerised panel must listen on every interface, or the published port
// never reaches the engine; on a bare host loopback is the safe default.

// The operator's pick is the exit while it works; a spare pool takes over only
// when it stops answering. That is fallback, not url-test: url-test would ignore
// the pick and always take the fastest node.
func TestGenerateMihomoConfigAutoSelect(t *testing.T) {
	sub, _ := ParseSubscription([]byte(sampleSub), "t")
	c := Config{Mode: ModeMihomo, MihomoPort: 7891, Chain: []string{"jp-1"}, Failover: true}
	doc := string(GenerateMihomoConfig(c, sub))

	if !strings.Contains(doc, "type: fallback") {
		t.Fatalf("no fallback group: %s", doc)
	}
	// The picked node must be the first member, i.e. the normal exit.
	fb := doc[strings.Index(doc, "type: fallback"):]
	if !strings.Contains(fb, "- jp-1") {
		t.Fatalf("picked node is not the first fallback member: %s", doc)
	}
	// Spares are latency-ranked, not file-ordered.
	if !strings.Contains(doc, "type: url-test") || !strings.Contains(doc, "url: "+DefaultTestURL) {
		t.Fatalf("spare pool is not latency-ranked: %s", doc)
	}
	if !strings.Contains(doc, "max-failed-times: 2") || !strings.Contains(doc, "interval: 120") {
		t.Fatalf("spare pool is not tuned to switch quickly: %s", doc)
	}
	if !strings.Contains(doc, "MATCH,ARTEX-OUT") {
		t.Fatalf("rule does not point at the group: %s", doc)
	}
	// The picked node must not also appear in the spare pool.
	sp := doc[strings.Index(doc, "name: "+spareGroupName):]
	if strings.Contains(sp[:strings.Index(sp, "name: "+outGroupName)], "- jp-1") {
		t.Fatalf("picked node duplicated in the spare pool: %s", doc)
	}

	// Off by default: the pinned node, unchanged behaviour.
	plain := string(GenerateMihomoConfig(Config{Mode: ModeMihomo, MihomoPort: 7891, Chain: []string{"jp-1"}}, sub))
	if strings.Contains(plain, "proxy-groups") {
		t.Fatalf("auto-selection applied without being asked: %s", plain)
	}
}

// A crash after startup used to leave the published address pointing at a dead
// port until someone pressed Apply. The watchdog must notice and bring the
// engine back on its own.
func TestWatchdogRestartsMihomo(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("starts a real engine")
	}
	s := New(t.TempDir())
	t.Cleanup(func() { _ = s.Stop() })

	port := freeTCPPort(t)
	cfg := Config{Mode: ModeMihomo, MihomoPort: port, TorPort: freeTCPPort(t)}
	if _, err := s.Apply(cfg, Subscription{}); err != nil {
		t.Fatal(err)
	}
	if err := waitListening(port, 10*time.Second); err != nil {
		t.Fatal(err)
	}

	// Simulate a crash: the listeners go away but the topology still wants them.
	s.mihomo.stop()
	if st := s.Status(cfg); st.Mihomo.Running {
		t.Fatal("engine still reported running after stop")
	}

	st, recovered := s.recoverOnce()
	if !recovered {
		t.Fatalf("watchdog did not recover: %+v", st.Mihomo)
	}
	if !st.Mihomo.Running {
		t.Fatalf("engine not running after recovery: %+v", st.Mihomo)
	}
	if err := waitListening(port, 10*time.Second); err != nil {
		t.Fatalf("port not listening after recovery: %v", err)
	}
}

// Nothing to do when everything is healthy, and no spurious "recovered" event.
func TestWatchdogQuietWhenHealthy(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("starts a real engine")
	}
	s := New(t.TempDir())
	t.Cleanup(func() { _ = s.Stop() })
	cfg := Config{Mode: ModeMihomo, MihomoPort: freeTCPPort(t), TorPort: freeTCPPort(t)}
	if _, err := s.Apply(cfg, Subscription{}); err != nil {
		t.Fatal(err)
	}
	if _, recovered := s.recoverOnce(); recovered {
		t.Fatal("watchdog reported a recovery while healthy")
	}
}
