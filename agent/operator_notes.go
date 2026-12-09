package agent

import "context"

// Operator notes travel on the context: the server drains its per-task steering queue
// into the next planning round (and into a running one through a hook wrapper), and
// planOnce splices what it finds here into that round's user input. They are kept off
// the planner struct because a round is a single call: no state outlives it.
type operatorNotesKey struct{}

// WithOperatorNotes attaches operator instructions to a planning round's context.
func WithOperatorNotes(ctx context.Context, notes []string) context.Context {
	if len(notes) == 0 {
		return ctx
	}
	return context.WithValue(ctx, operatorNotesKey{}, notes)
}

// operatorNotesFrom returns the operator instructions attached to ctx.
func operatorNotesFrom(ctx context.Context) []string {
	notes, _ := ctx.Value(operatorNotesKey{}).([]string)
	return notes
}
