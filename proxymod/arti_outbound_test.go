package proxymod

import (
	"net"
	"os"
	"testing"
	"time"
)

// The point of the mihomo_tor topology is that Tor's own connections —
// directory fetches and relay circuits alike — leave through the node chain.
// If arti bootstrapped while its outbound proxy was unusable, the proxy would
// not really be carrying the traffic and the topology would be a lie in exactly
// the case it exists for: a network where Tor is blocked but a proxy works.
func TestArtiRequiresItsOutboundProxy(t *testing.T) {
	if testing.Short() || os.Getenv("ARTEX_TEST_ARTI") == "" {
		t.Skip("bootstraps arti against the Tor network; set ARTEX_TEST_ARTI=1")
	}
	dir := t.TempDir()

	// Port 9 (discard) refuses instantly, so this fails fast instead of
	// retrying forever like a black-holed proxy would.
	e := newArtiEngine()
	done := make(chan error, 1)
	go func() { done <- e.start(freeTCPPort(t), dir, "socks5://127.0.0.1:9", false) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("arti bootstrapped with an unusable outbound proxy; the proxy is not carrying its traffic")
		}
		t.Logf("refused as expected: %v", err)
	case <-time.After(90 * time.Second):
		// A proxy that never answers makes arti retry indefinitely. That also
		// proves the proxy sits in the path, so it is not a failure.
		t.Log("still retrying after 90s with a dead proxy (proxy is in the path)")
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
