package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// The operator's fact/hint endpoints: write with origin "human", edit, and delete
// with the two different semantics (a fact keeps its node, a hint disappears).
func TestOperatorFactAndHintAPI(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	defer m.Close()

	td := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, td, td, td)
	defer stopTestServer(t, s, cancel)
	h := s.Handler()
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	task, err := m.CreateTask("operator fact test", "prove the operator can edit the graph", nil, 0, 0)
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer func() { _ = m.pg.DeleteTask(id) }()

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Add a fact.
	rec := do(http.MethodPost, "/api/tasks/"+task.ID+"/facts",
		`{"summary":"the operator confirms the staging host is 10.0.0.5","detail":"stated during triage"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("add fact: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var fact factDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &fact); err != nil {
		t.Fatalf("decode fact: %v", err)
	}
	if fact.Origin != "human" || fact.Summary == "" || fact.State != "confirmed" {
		t.Fatalf("fact = %+v, want origin human / confirmed", fact)
	}
	if fact.Provenance != "unverified" {
		// A task-level fact names no intent, so no recorded operator turn can back it:
		// that is the pre-existing provenance rule applied, not a new restriction.
		t.Fatalf("task-level fact provenance = %q, want unverified", fact.Provenance)
	}

	// It is listed.
	rec = do(http.MethodGet, "/api/tasks/"+task.ID+"/facts", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "10.0.0.5") {
		t.Fatalf("list facts: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Edit it.
	rec = do(http.MethodPatch, "/api/tasks/"+task.ID+"/facts/"+strconv.FormatInt(fact.ID, 10),
		`{"summary":"the operator confirms the staging host is 10.0.0.6"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "10.0.0.6") {
		t.Fatalf("edit fact: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Delete it: this fact carries no lineage, so it is deleted outright.
	rec = do(http.MethodDelete, "/api/tasks/"+task.ID+"/facts/"+strconv.FormatInt(fact.ID, 10), `{"reason":"wrong host"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":"hard"`) {
		t.Fatalf("delete unattached fact: status=%d body=%s, want a hard delete", rec.Code, rec.Body.String())
	}
	if gone, _ := task.Store.GetNode(fact.ID); gone != nil {
		t.Fatal("an unattached fact was kept as a tombstone")
	}
	rec = do(http.MethodGet, "/api/tasks/"+task.ID+"/facts", "")
	if strings.Contains(rec.Body.String(), "10.0.0.6") {
		t.Fatalf("deleted fact still listed: %s", rec.Body.String())
	}

	// A fact that hangs off an intent is part of the chain: deleting it keeps the node
	// (cleared, marked) so the path that produced it stays readable.
	intentID, err := task.Store.AddIntent(map[string]any{"summary": "check the staging host"}, 5, nil, "planner")
	if err != nil {
		t.Fatalf("add intent: %v", err)
	}
	rec = do(http.MethodPost, "/api/tasks/"+task.ID+"/facts",
		`{"summary":"the staging host answers on 10.0.0.7","intent_id":`+strconv.FormatInt(intentID, 10)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("add fact with intent: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var linked factDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &linked); err != nil {
		t.Fatalf("decode linked fact: %v", err)
	}
	if linked.IntentID != intentID {
		t.Fatalf("fact intent_id = %d, want %d", linked.IntentID, intentID)
	}
	rec = do(http.MethodDelete, "/api/tasks/"+task.ID+"/facts/"+strconv.FormatInt(linked.ID, 10), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":"soft"`) {
		t.Fatalf("delete linked fact: status=%d body=%s, want a soft delete", rec.Code, rec.Body.String())
	}
	node, err := task.Store.GetNode(linked.ID)
	if err != nil || node == nil {
		t.Fatalf("a linked fact must keep its node: %v", err)
	}
	if !db.FactDeletedByHuman(node.Payload) {
		t.Fatalf("payload not marked deleted: %s", node.Payload)
	}
	// Editing a soft-deleted fact is refused: its payload is hidden by the marker, so
	// the write would be invisible.
	rec = do(http.MethodPatch, "/api/tasks/"+task.ID+"/facts/"+strconv.FormatInt(linked.ID, 10),
		`{"summary":"resurrected"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("editing a deleted fact: status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}

	// Hints: add, edit, delete (hard).
	rec = do(http.MethodPost, "/api/tasks/"+task.ID+"/hints", `{"text":"focus on the login flow"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("add hint: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var hint hintDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &hint); err != nil {
		t.Fatalf("decode hint: %v", err)
	}
	if hint.Origin != "human" {
		t.Fatalf("hint origin = %q, want human (operator hints stay trusted)", hint.Origin)
	}
	rec = do(http.MethodPatch, "/api/tasks/"+task.ID+"/hints/"+strconv.FormatInt(hint.ID, 10), `{"text":"focus on the admin flow"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "admin flow") {
		t.Fatalf("edit hint: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodDelete, "/api/tasks/"+task.ID+"/hints/"+strconv.FormatInt(hint.ID, 10), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete hint: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gone, _ := task.Store.GetNode(hint.ID); gone != nil {
		t.Fatal("deleted hint node still exists")
	}

	// A fact cannot be deleted through the hint route (kind-scoped).
	rec = do(http.MethodDelete, "/api/tasks/"+task.ID+"/hints/"+strconv.FormatInt(fact.ID, 10), "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hint delete accepted a fact id: status=%d", rec.Code)
	}
}