package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/proxymod"
)

// A topology that was never configured must serialise chain as [], not null:
// the page indexes it (chain.indexOf) and a null blanks the whole view.
func TestProxyModuleViewNeverEmitsNullLists(t *testing.T) {
	m := &Manager{dir: t.TempDir()}
	v := m.proxyModuleView(db.ProxyModuleState{}, proxymod.Status{}, proxymod.Subscription{})
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"chain", "proxies", "groups"} {
		if strings.Contains(string(raw), `"`+field+`":null`) {
			t.Fatalf("%s serialised as null: %s", field, raw)
		}
	}
	if v.Chain == nil || v.Proxies == nil || v.Groups == nil {
		t.Fatalf("nil slice in view: %+v", v)
	}
}

// An operator message must not be swallowed by quiet mode: it waited for the
// next heartbeat, which reads as "the planner never answered".
func TestHasPlannerMessages(t *testing.T) {
	e := &Engine{plannerMsgBox: map[string][]string{}}
	if e.hasPlannerMessages("t1") {
		t.Fatal("empty box reported a message")
	}
	e.plannerMsgBox["t1"] = []string{"test"}
	if !e.hasPlannerMessages("t1") {
		t.Fatal("queued message not seen")
	}
	if e.hasPlannerMessages("t2") {
		t.Fatal("message leaked to another task")
	}
}

// A task container cannot use the panel's loopback: 127.0.0.1 there is the
// container itself. The deployment names the address it can reach, and the
// stored setting still wins over it.
func TestSandboxUpstreamProxyAdvertise(t *testing.T) {
	t.Setenv("ARTEX_PROXY_MODULE_ADVERTISE", "artex")
	if got := sandboxUpstreamProxy(nil); got != "" {
		t.Fatalf("no database should mean no upstream, got %q", got)
	}
	// Without a database the setting read is skipped, so exercise the pure
	// formatting through the helper the module uses.
	if got := proxyModuleEntry("artex", "socks5", 9050); got != "socks5://artex:9050" {
		t.Fatalf("entry = %q", got)
	}
}
