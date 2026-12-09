package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Operator edits of the exploration graph. The agents write facts and hints through
// their tools; these methods let the human do the same from the UI, keeping the node
// in place so the reasoning trail (edges, anchors, activity) stays intact.

// FactDeletedByHuman reports whether a fact node's payload marks it as deleted by the
// operator. Such a fact keeps its node (the chain that produced it must stay
// readable) but carries no content: every reader that turns facts into model text
// skips it, and the graph view renders it as deleted.
func FactDeletedByHuman(payload json.RawMessage) bool {
	if len(payload) == 0 {
		return false
	}
	var p struct {
		DeletedByHuman bool `json:"deleted_by_human"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return false
	}
	return p.DeletedByHuman
}

// UpdateNodePayloadScoped rewrites one node's payload (kind-scoped, so an id from
// another kind can never be edited by mistake) and bumps content_version, which
// invalidates any cold digest the node was folded into.
func (s *ExplorationStore) UpdateNodePayloadScoped(id int64, kind string, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET payload=$1, content_version=content_version+1
WHERE id=$2 AND exploration_id=$3 AND kind=$4`, string(raw), id, s.expID, kind)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%s does not exist", kind)
	}
	return nil
}

// MarkFactDeletedByHuman clears a fact's content and records that the operator
// deleted it. The node, its edges and its anchors stay: the exploration chain that
// produced the fact must remain readable, and the graph shows the deletion instead of
// a hole. The state is left as it was, so a human deletion is not confused with a
// dismissed (unreliable) fact in the coverage/quality counters.
func (s *ExplorationStore) MarkFactDeletedByHuman(id int64, reason string) error {
	payload := map[string]any{
		"summary":          "[deleted by the operator]",
		"deleted_by_human": true,
		"deleted_at":       time.Now().UTC().Format(time.RFC3339),
	}
	if r := strings.TrimSpace(reason); r != "" {
		payload["delete_reason"] = r
	}
	return s.UpdateNodePayloadScoped(id, KindFact, payload)
}

// NodeHasEdges reports whether any exploration edge touches the node. A fact with
// none is not part of the reasoning chain: nothing derives from it and it derives
// from nothing, so deleting it outright cannot break lineage.
func (s *ExplorationStore) NodeHasEdges(id int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM exploration_edges
		WHERE exploration_id=$1 AND (src_id=$2 OR dst_id=$2))`, s.expID, id).Scan(&exists)
	return exists, err
}

// DeleteFact hard-deletes a fact node (kind-scoped). Only for a fact with no edges —
// callers check NodeHasEdges first, because a fact that carries lineage must keep its
// node. Anchors and activity references follow their own ON DELETE rules.
func (s *ExplorationStore) DeleteFact(id int64) error {
	res, err := s.db.Exec(`DELETE FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='fact' AND state <> 'origin'`, id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("fact does not exist")
	}
	return nil
}

// DeleteHint hard-deletes a hint node (kind-scoped). Nothing references a hint — the
// planner reads them as a list — so a real delete cannot break a chain; the edges and
// anchors that referenced it go with it (ON DELETE CASCADE).
func (s *ExplorationStore) DeleteHint(id int64) error {
	res, err := s.db.Exec(`DELETE FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='hint'`, id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("hint does not exist")
	}
	return nil
}