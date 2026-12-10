package server

import "testing"

// denyByDefaultEgress restores the operator allowlist for a test that checks
// exactly which scope entries reach the egress proxy. The shipped default is
// allow-all: taskSandboxRunInfo appends "*" to every scope.
func denyByDefaultEgress(t *testing.T) {
	t.Helper()
	t.Setenv("ARTEX_EGRESS_ALLOW_ALL", "0")
}

// enableBuiltinRules turns the named built-in rules back on for a test that
// exercises their patterns. Under the default-pass posture every rule except
// the host-guard set ships disabled.
func enableBuiltinRules(t *testing.T, m *Manager, names ...string) {
	t.Helper()
	if _, err := m.pg.Exec(`UPDATE intercept_rules SET enabled = true WHERE name = ANY($1)`, names); err != nil {
		t.Fatalf("enable built-in rules: %v", err)
	}
	m.interceptor.Invalidate()
}

// enableAssetBlockRules turns the built-in asset blocklist back on: the
// .gov/.edu entries ship disabled.
func enableAssetBlockRules(t *testing.T, m *Manager) {
	t.Helper()
	if _, err := m.pg.Exec(`UPDATE asset_intercept_rules SET enabled = true WHERE builtin = true`); err != nil {
		t.Fatalf("enable asset block rules: %v", err)
	}
	m.interceptor.Invalidate()
}
