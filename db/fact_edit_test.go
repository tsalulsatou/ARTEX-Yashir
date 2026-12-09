package db

import (
	"errors"
	"testing"
)

// Operator edits: a deleted fact keeps its node but disappears from every list a
// reader uses, while a hint is really deleted. Both are kind-scoped.
func TestOperatorFactAndHintEdits(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	defer d.Close()

	expID, err := d.CreateExploration("edit", "human edits the graph")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	s := d.Exploration(expID)

	factID, err := s.AddNode(KindFact, map[string]any{"summary": "old summary"}, 5, "confirmed", "human", nil)
	if err != nil {
		t.Fatal(err)
	}
	hintID, err := s.AddNode(KindHint, map[string]any{"text": "hint text"}, 0, "active", "human", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Content edits are kind-scoped: a fact id cannot be rewritten as a hint.
	if err := s.UpdateNodePayloadScoped(factID, KindHint, map[string]any{"text": "x"}); err == nil {
		t.Fatal("UpdateNodePayloadScoped accepted a fact id for the hint kind")
	}
	if err := s.UpdateNodePayloadScoped(factID, KindFact, map[string]any{"summary": "new summary"}); err != nil {
		t.Fatalf("edit fact: %v", err)
	}
	if got := s.getPayloadString(t, factID, "summary"); got != "new summary" {
		t.Fatalf("summary after edit = %q", got)
	}

	// content_version must move on every payload edit: it is the cold-digest cache key.
	var version int
	if err := d.QueryRow(`SELECT content_version FROM exploration_nodes WHERE id=$1`, factID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version == 0 {
		t.Fatal("content_version was not bumped by the payload edit")
	}

	// Deleting a fact clears it but keeps the node.
	if err := s.MarkFactDeletedByHuman(factID, "wrong reading"); err != nil {
		t.Fatalf("delete fact: %v", err)
	}
	node, err := s.GetNode(factID)
	if err != nil || node == nil {
		t.Fatalf("deleted fact node is gone: %v", err)
	}
	if !FactDeletedByHuman(node.Payload) {
		t.Fatalf("payload is not marked deleted: %s", node.Payload)
	}
	if got := s.getPayloadString(t, factID, "delete_reason"); got != "wrong reading" {
		t.Fatalf("delete_reason = %q", got)
	}
	facts, err := s.ListByKind(KindFact, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range facts {
		if n.ID == factID {
			t.Fatal("a fact deleted by the operator is still listed by ListByKind")
		}
	}
	// The graph still shows it: Nodes()/GetNode are the reader the UI's graph uses.
	all, err := s.Nodes(1000)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range all {
		if n.ID == factID {
			found = true
		}
	}
	if !found {
		t.Fatal("Nodes() dropped the deleted fact; the reasoning chain must stay visible")
	}

	// A fact with no edges is not part of the chain: it can be deleted outright, and
	// DeleteFact refuses the task root.
	lonely, err := s.AddNode(KindFact, map[string]any{"summary": "stray"}, 5, "confirmed", "human", nil)
	if err != nil {
		t.Fatal(err)
	}
	if has, err := s.NodeHasEdges(lonely); err != nil || has {
		t.Fatalf("a fresh fact reports edges: has=%v err=%v", has, err)
	}
	intentID, err := s.AddIntent(map[string]any{"summary": "check the host"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := s.AddNode(KindFact, map[string]any{"summary": "linked"}, 5, "confirmed", "human", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intentID, RelYields, linked); err != nil {
		t.Fatal(err)
	}
	if has, err := s.NodeHasEdges(linked); err != nil || !has {
		t.Fatalf("a linked fact reports no edges: has=%v err=%v", has, err)
	}
	if err := s.DeleteFact(lonely); err != nil {
		t.Fatalf("delete unattached fact: %v", err)
	}
	if gone, _ := s.GetNode(lonely); gone != nil {
		t.Fatal("deleted fact still exists")
	}
	if origin, _ := s.OriginFactID(); origin > 0 {
		if err := s.DeleteFact(origin); err == nil {
			t.Fatal("DeleteFact removed the task root fact")
		}
	}

	// A hint is hard-deleted, and the delete is kind-scoped.
	if err := s.DeleteHint(factID); err == nil {
		t.Fatal("DeleteHint accepted a fact id")
	}
	if err := s.DeleteHint(hintID); err != nil {
		t.Fatalf("delete hint: %v", err)
	}
	hints, err := s.ListByKind(KindHint, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range hints {
		if n.ID == hintID {
			t.Fatal("deleted hint is still listed")
		}
	}
	if gone, _ := s.GetNode(hintID); gone != nil {
		t.Fatal("deleted hint node still exists")
	}
}

// getPayloadString reads one payload key straight from the row.
func (s *ExplorationStore) getPayloadString(t *testing.T, id int64, key string) string {
	t.Helper()
	var v string
	if err := s.db.QueryRow(`SELECT COALESCE(payload->>$2,'') FROM exploration_nodes WHERE id=$1`, id, key).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Deleting a main-agent conversation removes that segment's activity (and, for a
// created segment, its main_sessions row) and nothing else. Terminal intents can be
// soft-deleted now: an operator may want to drop one that will never run again.
func TestDeleteMainSessionAndTerminalIntent(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("sessions", "delete conversations")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	s := d.Exploration(expID)

	zero := 0
	one := 1
	if _, err := s.AppendActivity(Activity{Worker: "mainagent", Kind: "text", Summary: "original", MainSeg: &zero}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NewMainSession(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendActivity(Activity{Worker: "mainagent", Kind: "text", Summary: "second", MainSeg: &one}); err != nil {
		t.Fatal(err)
	}
	// A worker row must survive: only main-agent rows belong to a conversation.
	if _, err := s.AppendActivity(Activity{Worker: "planner", Kind: "text", Summary: "planning"}); err != nil {
		t.Fatal(err)
	}

	n, err := s.DeleteMainSession(1)
	if err != nil || n != 1 {
		t.Fatalf("delete segment 1: n=%d err=%v", n, err)
	}
	if seg, _ := s.CurrentMainSeg(); seg != 0 {
		t.Fatalf("current segment = %d after deleting the newest, want 0", seg)
	}
	if n, err := s.DeleteMainSession(0); err != nil || n != 1 {
		t.Fatalf("delete segment 0: n=%d err=%v", n, err)
	}
	var left int
	if err := d.QueryRow(`SELECT COUNT(*) FROM activity WHERE exploration_id=$1`, expID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Fatalf("activity rows left = %d, want only the planner row", left)
	}

	// Deleting a segment that does not exist is an error, not a silent success.
	if _, err := s.DeleteMainSession(7); !errors.Is(err, ErrMainSessionNotFound) {
		t.Fatalf("delete a missing segment: err=%v, want ErrMainSessionNotFound", err)
	}

	// A done intent can be deleted too, and the delete is physical.
	done, err := s.AddIntent(map[string]any{"summary": "finished work"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetIntentState(done, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelIntent(done); err != nil {
		t.Fatalf("delete a done intent: %v", err)
	}
	if node, _ := s.GetNode(done); node != nil {
		t.Fatalf("done intent still exists after deletion: %+v", node)
	}
}
