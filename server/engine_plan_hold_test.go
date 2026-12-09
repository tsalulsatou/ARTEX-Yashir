package server

import "testing"

// The operator's planner hold is engine-local state: holding stops planning
// rounds without touching the pause flag, and releasing nudges exactly one
// planning round so the triggers accumulated while held are considered at once.
func TestPlannerHold(t *testing.T) {
	e := &Engine{}
	task := &Task{ID: "42", notify: make(chan struct{}, 1)}

	if e.IsPlannerHeld(task.ID) {
		t.Fatal("a fresh engine reports the planner as held")
	}

	e.HoldPlanner(task.ID)
	if !e.IsPlannerHeld(task.ID) {
		t.Fatal("HoldPlanner did not hold the planner")
	}
	// A planner hold must not look like a task pause: pausing also stops workers
	// and the main agent, which is exactly what this control avoids.
	if e.IsPaused(task.ID) {
		t.Fatal("HoldPlanner set the task pause flag")
	}

	e.ReleasePlanner(task)
	if e.IsPlannerHeld(task.ID) {
		t.Fatal("ReleasePlanner did not lift the hold")
	}
	select {
	case <-task.notify:
	default:
		t.Fatal("ReleasePlanner did not nudge a planning round")
	}
	// A second release (or a release of a task that was never held) is a no-op
	// rather than a second nudge.
	e.ReleasePlanner(task)
	select {
	case <-task.notify:
		t.Fatal("ReleasePlanner nudged a round while nothing was held")
	default:
	}
	// Releasing a paused task must not nudge: the planner loop would immediately
	// re-return, and a queued notification would only be drained later by hand.
	e.HoldPlanner(task.ID)
	e.paused.Store(task.ID, true)
	e.ReleasePlanner(task)
	select {
	case <-task.notify:
		t.Fatal("ReleasePlanner nudged a paused task")
	default:
	}
	// Releasing during deletion must not nudge either.
	e.paused.Delete(task.ID)
	e.HoldPlanner(task.ID)
	e.deleting.Store(task.ID, true)
	e.ReleasePlanner(task)
	select {
	case <-task.notify:
		t.Fatal("ReleasePlanner nudged a task being deleted")
	default:
	}
}