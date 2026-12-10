package sandbox

import (
	"context"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The upstream must be a proxy endpoint, not an arbitrary address: the runner
// dials it from inside the task network.
func TestValidateExecRequestUpstream(t *testing.T) {
	cases := map[string]bool{
		"":                                    true,
		"socks5://127.0.0.1:7890":             true,
		"socks5h://host.docker.internal:7890": true,
		"http://127.0.0.1:3128":               true,
		"ftp://127.0.0.1:3128":                false,
		"socks5://127.0.0.1":                  false,
		"127.0.0.1:7890":                      false,
		"://bad":                              false,
	}
	for up, ok := range cases {
		req := ExecRequest{Argv: []string{"true"}, UpstreamProxy: up}
		err := ValidateExecRequest(&req)
		if ok && err != nil {
			t.Fatalf("%q rejected: %v", up, err)
		}
		if !ok && err == nil {
			t.Fatalf("%q accepted", up)
		}
	}
}

// A proxy that accepts the socket and then says nothing must not hang the call
// when the caller supplied no deadline.
func TestUpstreamHandshakeTimeout(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			// Accept and stay silent.
			_ = c
		}
	}()
	u, _ := url.Parse("socks5://" + l.Addr().String())
	dial, err := UpstreamDialer(u.String())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	// No deadline on the context: the dialer must impose its own.
	_, err = dial(context.Background(), "tcp", "192.0.2.1:80")
	if err == nil {
		t.Fatal("silent proxy accepted")
	}
	if elapsed := time.Since(start); elapsed > handshakeTimeout+5*time.Second {
		t.Fatalf("handshake waited %s, want <= %s", elapsed, handshakeTimeout)
	}
	if !strings.Contains(err.Error(), "EOF") && !strings.Contains(err.Error(), "timeout") && !strings.Contains(err.Error(), "deadline") {
		t.Logf("dial error: %v", err)
	}
}
