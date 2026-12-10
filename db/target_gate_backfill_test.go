package db

import (
	"database/sql"
	"testing"
	"testing/fstest"
)

// migrationsThrough returns the embedded migrations up to and including
// version, so a test can re-run one migration without the later ones that would
// mask its effect.
func migrationsThrough(t *testing.T, version int) fstest.MapFS {
	t.Helper()
	all, err := loadMigrations(migrationsFS())
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, m := range all {
		if m.version <= version {
			out[m.name] = &fstest.MapFile{Data: []byte(m.sql)}
		}
	}
	return out
}

// TestTargetGateBackfillMigration0022 proves that migration 0022 backfills
// target_gate=true on existing active scoped tasks (company, intercept rules,
// or task_scope) while leaving finished/unscoped tasks and explicitly opted-out
// tasks with target_gate=false.
func TestTargetGateBackfillMigration0022(t *testing.T) {
	dsn := scratchDSN(t, "tg_backfill_0022")

	d, err := Open(dsn)
	if err != nil {
		t.Fatalf("initial Open: %v", err)
	}
	coID, _, _, _, _, err := d.Companies().CreateCompanyWithScope("Backfill Target Corp", "", []ScopeInput{{Kind: "domain", Value: "backfill.example.com"}}, "test", true)
	if err != nil {
		t.Fatalf("create company: %v", err)
	}

	off := false
	// 1) Active company-scoped task
	tCompany, err := d.CreateTaskWithOptions("active-company", "goal", TaskCreateOptions{CompanyIDs: []int64{coID}})
	if err != nil {
		t.Fatalf("create company task: %v", err)
	}
	// 2) Active intercept-rule-scoped task
	tRule, err := d.CreateTaskWithOptions("active-rule", "goal", TaskCreateOptions{
		InterceptRules: []TaskInterceptRuleInput{{Kind: "exact_domain", Pattern: "target.example.com", Action: "allow", Enabled: true}},
	})
	if err != nil {
		t.Fatalf("create rule task: %v", err)
	}
	// 3) Active task_scope-scoped task
	tScope, err := d.CreateTaskWithOptions("active-task-scope", "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatalf("create scope task: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO task_scope(task_id, kind, domain, source) VALUES ($1, 'root_domain', 'scoped.example.com', 'manual')`, tScope.ID); err != nil {
		t.Fatalf("insert task_scope: %v", err)
	}
	// 4) Finished scoped task -> must stay false
	tDone, err := d.CreateTaskWithOptions("done-company", "goal", TaskCreateOptions{CompanyIDs: []int64{coID}})
	if err != nil {
		t.Fatalf("create done task: %v", err)
	}
	// 5) Unscoped active task -> must stay false
	tUnscoped, err := d.CreateTaskWithOptions("active-unscoped", "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatalf("create unscoped task: %v", err)
	}
	// 6) Explicitly opted-out active scoped task -> must stay false
	tOptOut, err := d.CreateTaskWithOptions("explicit-opt-out", "goal", TaskCreateOptions{
		CompanyIDs: []int64{coID},
		TargetGate: &off,
	})
	if err != nil {
		t.Fatalf("create opt-out task: %v", err)
	}
	// 7) Active scoped task later explicitly turned off via UpdateTask -> must stay false
	tUpdatedOff, err := d.CreateTaskWithOptions("updated-opt-out", "goal", TaskCreateOptions{CompanyIDs: []int64{coID}})
	if err != nil {
		t.Fatalf("create updated-opt-out task: %v", err)
	}
	if _, err := d.UpdateTask(tUpdatedOff.ID, TaskPatch{TargetGate: &off}); err != nil {
		t.Fatalf("UpdateTask opt-out: %v", err)
	}

	// Simulate legacy pre-0022 state for tasks 1..5 (target_gate=false, opt_out=false, done on #4).
	for _, id := range []int64{tCompany.ID, tRule.ID, tScope.ID, tDone.ID, tUnscoped.ID} {
		if _, err := d.Exec(`UPDATE tasks SET target_gate=FALSE, target_gate_opt_out=FALSE WHERE id=$1`, id); err != nil {
			t.Fatalf("reset legacy task %d: %v", id, err)
		}
	}
	if _, err := d.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, tDone.ID); err != nil {
		t.Fatalf("mark done: %v", err)
	}
	// Remove every marker from 0022 on so the truncated migration set re-runs
	// 0022_target_gate_backfill.sql. 0030 is the later default-pass flip and
	// would mask what 0022 alone does, so the set stops at 22.
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE version >= 22`); err != nil {
		t.Fatalf("delete migration 22 marker: %v", err)
	}
	d.Close()

	// Re-open with the migration set truncated at 0022: 0030 is the later
	// default-pass flip and would mask what 0022 alone does.
	d2, err := openWithMigrations(dsn, migrationsThrough(t, 22))
	if err != nil {
		t.Fatalf("re-Open with migration 0022: %v", err)
	}
	defer d2.Close()

	check := func(name string, id int64, wantGate, wantOptOut bool) {
		t.Helper()
		var gate, optOut bool
		if err := d2.QueryRow(`SELECT target_gate, target_gate_opt_out FROM tasks WHERE id=$1`, id).Scan(&gate, &optOut); err != nil {
			if err == sql.ErrNoRows {
				t.Fatalf("%s: missing row", name)
			}
			t.Fatalf("%s: query: %v", name, err)
		}
		if gate != wantGate || optOut != wantOptOut {
			t.Errorf("%s (id=%d): got target_gate=%v opt_out=%v, want %v %v", name, id, gate, optOut, wantGate, wantOptOut)
		}
	}

	check("active-company", tCompany.ID, true, false)
	check("active-rule", tRule.ID, true, false)
	check("active-task-scope", tScope.ID, true, false)
	check("done-company", tDone.ID, false, false)
	check("active-unscoped", tUnscoped.ID, false, false)
	check("explicit-opt-out", tOptOut.ID, false, true)
	check("updated-opt-out", tUpdatedOff.ID, false, true)
}
