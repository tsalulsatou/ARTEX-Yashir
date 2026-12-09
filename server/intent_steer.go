package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// maxSteerBytes bounds the operator's course-correction, matching the worker
// message endpoint so the two controls behave alike.
const maxSteerMessageBytes = 16 << 10

// steerIntent delivers an operator course-correction to a RUNNING worker without
// interrupting it. The worker's next tool call is blocked and the message is handed
// to the model, which re-plans — no progress is lost and nothing is killed.
//
// This is deliberately NOT the same control as POST .../intents/{iid}/messages:
// that one interrupts first (the intent must be paused) and then starts a fresh run
// from the reloaded transcript. Steering is for "keep going, but adjust course";
// messages are for "stop, here is new input, continue from there".
//
// The planner's own steer_work tool calls the same engine queue, so the humans and
// the agent share one delivery path.
func (s *Server) steerIntent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil || iid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad intent id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSteerMessageBytes)
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "Request body too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	message := strings.TrimSpace(req.Message)
	if message == "" {
		writeErr(w, http.StatusBadRequest, "Message cannot be empty")
		return
	}
	if len([]rune(message)) > 4000 {
		writeErr(w, http.StatusBadRequest, "Message must not exceed 4000 characters")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, "Task is being deleted; cannot steer the Worker")
		return
	}

	// The intent must exist in this task and be an intent; inherited intents are
	// read-only views of another task's node and have no worker here to steer.
	node, err := t.Store.GetNode(iid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if node == nil {
		if inherited, sourceErr := t.Store.GetNodeWithSources(iid); sourceErr == nil && inherited != nil && inherited.Inherited {
			writeErr(w, http.StatusConflict, "Inherited intents are read-only and cannot be steered")
			return
		}
		writeErr(w, http.StatusNotFound, "intent not found")
		return
	}
	if node.Kind != db.KindIntent {
		writeErr(w, http.StatusConflict, "node is not an intent")
		return
	}

	if err := s.engine.SteerWork(iid, message); err != nil {
		// No running work for this intent: the caller should use the message
		// endpoint (pause, then send) instead.
		writeErr(w, http.StatusConflict, err.Error()+
			"; steer only applies to an intent with a work in flight — to hand a paused Worker new input use POST /api/tasks/{id}/intents/{iid}/messages")
		return
	}

	// Record the operator action on the intent's transcript. Delivery itself is
	// observable in the worker's next step, where the steering text is injected.
	uid := iid
	s.engine.emitActivity(t, db.Activity{
		NodeID:  &uid,
		Worker:  "user",
		Kind:    "text",
		Summary: "Operator steer (no interruption; delivered before the worker's next tool call): " + message,
		Detail:  message,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"id":        iid,
		"steered":   true,
		"delivered": "before_next_tool_call",
	})
}