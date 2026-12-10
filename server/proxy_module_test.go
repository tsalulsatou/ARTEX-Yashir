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
