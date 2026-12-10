package sandbox

import (
	"context"
	"strings"
	"testing"
)

// allowAllPolicy builds the policy the panel now ships by default: one "*" entry
// in place of the operator allowlist.
func allowAllPolicy(t *testing.T, answers map[string][]string) *EgressPolicy {
	t.Helper()
	p, err := NewEgressPolicy("allow-all", []string{"*"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AllowAll {
		t.Fatal(`"*" did not set AllowAll`)
	}
	if len(p.Domains) != 0 {
		t.Fatalf("the marker leaked into Domains: %v", p.Domains)
	}
	p.Resolver = tableResolver(answers)
	return p
}

// Anything reachable is in scope, including private ranges and literal IPs: that
// is the point of the posture.
func TestAllowAllReachesPublicAndPrivate(t *testing.T) {
	p := allowAllPolicy(t, map[string][]string{
		"internal.lab": {"10.1.2.3"},
		"example.com":  {"93.184.216.34"},
	})
	for _, host := range []string{"internal.lab", "example.com", "192.168.1.10", "172.16.0.9", "8.8.8.8"} {
		addr, err := p.ResolveAndCheck(context.Background(), host)
		if err != nil {
			t.Fatalf("ResolveAndCheck(%s) = %v, want an address", host, err)
		}
		if !addr.IsValid() {
			t.Fatalf("ResolveAndCheck(%s) returned no address", host)
		}
	}
	for _, u := range []string{"http://internal.lab/x", "https://192.168.1.10:8443/"} {
		if err := p.CheckURL(context.Background(), u); err != nil {
			t.Fatalf("CheckURL(%s) = %v, want allowed", u, err)
		}
	}
}

// The self-protection floor survives: loopback, link-local and cloud metadata
// stay denied even with "*".
func TestAllowAllKeepsHardDenies(t *testing.T) {
	p := allowAllPolicy(t, map[string][]string{
		"metadata.example": {"169.254.169.254"},
		"loopback.example": {"127.0.0.1"},
	})
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "100.100.100.200", "168.63.129.16", "::1"} {
		if _, err := p.ResolveAndCheck(context.Background(), host); err == nil {
			t.Fatalf("ResolveAndCheck(%s) allowed a never-allowed address", host)
		}
	}
	for _, u := range []string{"http://metadata.example/latest/meta-data/", "http://loopback.example/"} {
		err := p.CheckURL(context.Background(), u)
		if err == nil || !strings.Contains(err.Error(), "egress denied") {
			t.Fatalf("CheckURL(%s) = %v, want a denial", u, err)
		}
	}
	if p.HostInScope("127.0.0.1") {
		t.Fatal("HostInScope allowed loopback")
	}
	if !p.HostInScope("10.0.0.5") {
		t.Fatal("HostInScope refused a private address under allow-all")
	}
}

// ValidateExecRequest must not drop the marker: filterScope would otherwise
// silently restore deny-by-default.
func TestAllowAllMarkerSurvivesValidation(t *testing.T) {
	req := ExecRequest{Argv: []string{"true"}, ScopeDomains: []string{"*"}}
	if err := ValidateExecRequest(&req); err != nil {
		t.Fatal(err)
	}
	if len(req.ScopeDomains) != 1 || req.ScopeDomains[0] != "*" {
		t.Fatalf("scope after validation = %v, want [*]", req.ScopeDomains)
	}
	p, err := NewEgressPolicy("t", req.ScopeDomains, req.ScopeCIDRs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AllowAll {
		t.Fatal("validated scope did not carry the allow-all marker")
	}
	if !p.AllowsDomain("anything.example") {
		t.Fatal("allow-all policy refused a domain")
	}
}
