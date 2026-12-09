package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

// Human editing of the exploration graph's facts and hints.
//
// The agents write these nodes through their tools; an operator watching a task
// often needs the same power — record something the agents missed, correct a wrong
// fact, drop a stale hint. The entry point is the UI, so the operators' writes land
// with origin "human" (the same origin the goal/constraint editors use), which is
// what the planner reads as "this came from the human".
//
// Deletion differs by kind on purpose:
//   - A fact keeps its node (edges, anchors and the activity trail that produced it
//     must stay readable). The payload is cleared and marked deleted_by_human, so
//     every reader that turns facts into model text skips it, and the graph renders
//     it as deleted.
//   - A hint is hard-deleted: nothing references a hint, the planner reads them as a
//     list, so a real delete cannot break a chain.

const (
	maxFactSummaryRunes  = 2000
	maxFactDetailRunes   = 20000
	maxFactEvidenceRunes = 4000
	maxHintRunes         = 4000
)

// factDTO is one fact as the UI edits it: the payload fields split out, plus the
// node metadata the card needs.
type factDTO struct {
	ID             int64   `json:"id"`
	State          string  `json:"state"`
	Origin         string  `json:"origin"`
	Summary        string  `json:"summary"`
	Detail         string  `json:"detail,omitempty"`
	Evidence       string  `json:"evidence,omitempty"`
	Confidence     string  `json:"confidence,omitempty"`
	Source         string  `json:"source,omitempty"`
	Provenance     string  `json:"provenance,omitempty"`
	IntentID       int64   `json:"intent_id,omitempty"`
	DeletedByHuman bool    `json:"deleted_by_human,omitempty"`
	CreatedAt      string  `json:"created_at"`
	AnchorIDs      []int64 `json:"asset_ids,omitempty"`
}

type hintDTO struct {
	ID        int64  `json:"id"`
	State     string `json:"state"`
	Origin    string `json:"origin"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

func factPayload(n *db.Node) map[string]any {
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	if p == nil {
		p = map[string]any{}
	}
	return p
}

func strField(p map[string]any, key string) string {
	s, _ := p[key].(string)
	return strings.TrimSpace(s)
}

func factDTOOf(n *db.Node) factDTO {
	p := factPayload(n)
	dto := factDTO{
		ID: n.ID, State: n.State, Origin: n.Origin,
		Summary: strField(p, "summary"), Detail: strField(p, "detail"),
		Evidence: strField(p, "evidence"), Confidence: strField(p, "confidence"),
		Source: strField(p, "source"), Provenance: strField(p, "provenance"),
		DeletedByHuman: db.FactDeletedByHuman(n.Payload),
		CreatedAt:      n.CreatedAt.Format(time.RFC3339),
	}
	if id, ok := p["intent_id"].(float64); ok {
		dto.IntentID = int64(id)
	}
	return dto
}

func hintDTOOf(n *db.Node) hintDTO {
	p := factPayload(n)
	return hintDTO{ID: n.ID, State: n.State, Origin: n.Origin, Text: strField(p, "text"),
		CreatedAt: n.CreatedAt.Format(time.RFC3339)}
}

// taskForWrite resolves the task and takes the deletion barrier, so a human edit can
// never race a task delete. The caller must call the returned release exactly once.
func (s *Server) taskForWrite(w http.ResponseWriter, r *http.Request, what string) (*Task, func(), bool) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return nil, nil, false
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, http.StatusConflict, "Task is being deleted; cannot "+what)
		return nil, nil, false
	}
	return t, func() { s.engine.decInflight(t.ID) }, true
}

// listFacts returns this task's live facts (newest first, paged).
func (s *Server) listFacts(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	limit := 100
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 500 {
		limit = v
	}
	var before int64
	if v, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64); err == nil {
		before = v
	}
	nodes, hasMore, err := t.Store.ListByKindPage(db.KindFact, before, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]factDTO, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, factDTOOf(n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"facts": out, "has_more": hasMore})
}

// addFact records an operator-written fact. When it names an intent, the operator's
// statement is also written to that intent's transcript as a user turn: that is what
// the existing operator_input provenance check quotes, so a human fact can prove a
// goal exactly like one an agent recorded from an operator message — no special case,
// no bypass. Without an intent the fact is task-level context and carries unverified
// provenance, like any fact the server cannot tie to recorded work.
func (s *Server) addFact(w http.ResponseWriter, r *http.Request) {
	t, release, ok := s.taskForWrite(w, r, "add a fact")
	if !ok {
		return
	}
	defer release()

	var body struct {
		Summary    string  `json:"summary"`
		Detail     string  `json:"detail"`
		Evidence   string  `json:"evidence"`
		Confidence string  `json:"confidence"`
		IntentID   int64   `json:"intent_id"`
		AssetIDs   []int64 `json:"asset_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	summary := strings.TrimSpace(body.Summary)
	if summary == "" {
		writeErr(w, http.StatusBadRequest, "Fact summary cannot be empty")
		return
	}
	if len([]rune(summary)) > maxFactSummaryRunes {
		writeErr(w, http.StatusBadRequest, "Fact summary is too long")
		return
	}
	if len([]rune(body.Detail)) > maxFactDetailRunes {
		writeErr(w, http.StatusBadRequest, "Fact detail is too long")
		return
	}
	evidence := strings.TrimSpace(body.Evidence)
	if evidence == "" {
		evidence = summary
	}
	if len([]rune(evidence)) > maxFactEvidenceRunes {
		writeErr(w, http.StatusBadRequest, "Fact evidence is too long")
		return
	}
	confidence := strings.ToLower(strings.TrimSpace(body.Confidence))
	if confidence == "" {
		confidence = "observed"
	}
	if confidence != "observed" && confidence != "inferred" {
		writeErr(w, http.StatusBadRequest, `confidence must be "observed" or "inferred"`)
		return
	}
	if body.IntentID > 0 {
		node, err := t.Store.GetNode(body.IntentID)
		if err != nil || node == nil || node.Kind != db.KindIntent {
			writeErr(w, http.StatusBadRequest, "intent_id must be an intent of this task")
			return
		}
	}

	payload := map[string]any{
		"summary": summary, "evidence": evidence, "confidence": confidence,
		"source": "operator_input", "provenance": "unverified",
	}
	if body.IntentID > 0 {
		// The edge (intent -yields-> fact) is the chain; the payload copy is what the
		// facts list shows without a second query.
		payload["intent_id"] = body.IntentID
	}
	if body.Detail != "" {
		payload["detail"] = strings.TrimSpace(body.Detail)
	}
	if body.IntentID > 0 {
		// The operator's own statement, recorded on the intent, is the evidence the
		// existing operator_input check quotes (db.OperatorActivityContainingQuote).
		uid := body.IntentID
		_, _ = t.Store.AppendActivity(db.Activity{
			NodeID: &uid, Worker: "user", Kind: "user",
			Summary: summary, Detail: evidence,
		})
		if id, err := t.Store.OperatorActivityContainingQuote(body.IntentID, evidence); err == nil && id > 0 {
			payload["provenance"] = "operator_input"
			payload["provenance_activity_id"] = id
		}
	}

	id, err := t.Store.AddNode(db.KindFact, payload, 5, "confirmed", "human", body.AssetIDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if body.IntentID > 0 {
		_ = t.Store.Link(body.IntentID, db.RelYields, id) // the same chain an agent's fact gets
	}
	t.Notify() // the planner reads the new fact in its next round
	node, _ := t.Store.GetNode(id)
	if node == nil {
		writeErr(w, http.StatusInternalServerError, "failed to read the fact back after writing")
		return
	}
	writeJSON(w, http.StatusOK, factDTOOf(node))
}

// editFact rewrites an operator-visible fact's text. It is kind-scoped and bumps
// content_version, so a cold digest that folded the fact is rebuilt.
func (s *Server) editFact(w http.ResponseWriter, r *http.Request) {
	t, release, ok := s.taskForWrite(w, r, "edit a fact")
	if !ok {
		return
	}
	defer release()

	fid, err := strconv.ParseInt(r.PathValue("fid"), 10, 64)
	if err != nil || fid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad fact id")
		return
	}
	var body struct {
		Summary    string `json:"summary"`
		Detail     string `json:"detail"`
		Evidence   string `json:"evidence"`
		Confidence string `json:"confidence"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	summary := strings.TrimSpace(body.Summary)
	if summary == "" {
		writeErr(w, http.StatusBadRequest, "Fact summary cannot be empty")
		return
	}
	if len([]rune(summary)) > maxFactSummaryRunes || len([]rune(body.Detail)) > maxFactDetailRunes {
		writeErr(w, http.StatusBadRequest, "Fact text is too long")
		return
	}
	node, err := t.Store.GetNode(fid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if node == nil || node.Kind != db.KindFact {
		writeErr(w, http.StatusNotFound, "fact not found")
		return
	}
	if db.FactDeletedByHuman(node.Payload) {
		// Its content is gone and the graph shows it as deleted; editing would write a
		// payload nobody reads while the marker still hides it.
		writeErr(w, http.StatusConflict, "this fact was deleted by the operator; add a new fact instead")
		return
	}
	payload := factPayload(node)
	payload["summary"] = summary
	if d := strings.TrimSpace(body.Detail); d != "" {
		payload["detail"] = d
	} else {
		delete(payload, "detail")
	}
	if e := strings.TrimSpace(body.Evidence); e != "" {
		payload["evidence"] = e
	}
	if c := strings.ToLower(strings.TrimSpace(body.Confidence)); c == "observed" || c == "inferred" {
		payload["confidence"] = c
	}
	if err := t.Store.UpdateNodePayloadScoped(fid, db.KindFact, payload); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	t.Notify()
	updated, _ := t.Store.GetNode(fid)
	writeJSON(w, http.StatusOK, factDTOOf(updated))
}

// deleteFact clears the fact and marks it deleted by the operator, keeping the node
// (and with it the chain that produced it) in place.
func (s *Server) deleteFact(w http.ResponseWriter, r *http.Request) {
	t, release, ok := s.taskForWrite(w, r, "delete a fact")
	if !ok {
		return
	}
	defer release()

	fid, err := strconv.ParseInt(r.PathValue("fid"), 10, 64)
	if err != nil || fid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad fact id")
		return
	}
	node, err := t.Store.GetNode(fid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if node == nil || node.Kind != db.KindFact {
		writeErr(w, http.StatusNotFound, "fact not found")
		return
	}
	if node.State == db.StateOrigin {
		writeErr(w, http.StatusConflict, "The task's root fact cannot be deleted")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // an empty body is fine
	// A fact nobody links to is not part of the chain (nothing derives from it and it
	// derives from nothing), so it is deleted outright instead of leaving a tombstone
	// node in the graph. A linked fact keeps its node and loses its content, so the
	// path that produced it stays readable.
	linked, err := t.Store.NodeHasEdges(fid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !linked {
		if err := t.Store.DeleteFact(fid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		t.Notify()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": fid, "deleted": "hard"})
		return
	}
	if err := t.Store.MarkFactDeletedByHuman(fid, body.Reason); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	t.Notify()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": fid, "deleted": "soft", "deleted_by_human": true})
}

// listHints returns this task's hints (newest first).
func (s *Server) listHints(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	nodes, err := t.Store.ListByKind(db.KindHint, 200)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]hintDTO, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, hintDTOOf(n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"hints": out})
}

// addHint writes an operator hint. Its origin is "human", the same trusted origin the
// main-agent chat uses: the planner reads both as the operator's direction.
func (s *Server) addHint(w http.ResponseWriter, r *http.Request) {
	t, release, ok := s.taskForWrite(w, r, "add a hint")
	if !ok {
		return
	}
	defer release()

	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeErr(w, http.StatusBadRequest, "Hint text cannot be empty")
		return
	}
	if len([]rune(text)) > maxHintRunes {
		writeErr(w, http.StatusBadRequest, "Hint text is too long")
		return
	}
	id, err := t.Store.AddNode(db.KindHint, map[string]any{"text": text}, 0, "active", "human", nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	t.NotifyHint("human", []string{text})
	node, _ := t.Store.GetNode(id)
	if node == nil {
		writeErr(w, http.StatusInternalServerError, "failed to read the hint back after writing")
		return
	}
	writeJSON(w, http.StatusOK, hintDTOOf(node))
}

// editHint rewrites one hint's text.
func (s *Server) editHint(w http.ResponseWriter, r *http.Request) {
	t, release, ok := s.taskForWrite(w, r, "edit a hint")
	if !ok {
		return
	}
	defer release()

	hid, err := strconv.ParseInt(r.PathValue("hid"), 10, 64)
	if err != nil || hid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad hint id")
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeErr(w, http.StatusBadRequest, "Hint text cannot be empty")
		return
	}
	if len([]rune(text)) > maxHintRunes {
		writeErr(w, http.StatusBadRequest, "Hint text is too long")
		return
	}
	node, err := t.Store.GetNode(hid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if node == nil || node.Kind != db.KindHint {
		writeErr(w, http.StatusNotFound, "hint not found")
		return
	}
	if err := t.Store.UpdateNodePayloadScoped(hid, db.KindHint, map[string]any{"text": text}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	t.Notify()
	updated, _ := t.Store.GetNode(hid)
	writeJSON(w, http.StatusOK, hintDTOOf(updated))
}

// deleteHint hard-deletes a hint.
func (s *Server) deleteHint(w http.ResponseWriter, r *http.Request) {
	t, release, ok := s.taskForWrite(w, r, "delete a hint")
	if !ok {
		return
	}
	defer release()

	hid, err := strconv.ParseInt(r.PathValue("hid"), 10, 64)
	if err != nil || hid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad hint id")
		return
	}
	if err := t.Store.DeleteHint(hid); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	t.Notify()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": hid})
}
