package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
)

// Steering a main-agent turn without stopping it. A chat turn can run for minutes
// (a multi-tool loop); the operator's "no, look at X instead" currently has to wait
// for it to finish, or has to stop it and lose the turn. A steer is delivered before
// the agent's next tool call: that call is blocked, the message goes back to the
// model, and the conversation continues from there.

// maxMainSteer bounds the queued steering messages per conversation segment.
const maxMainSteer = 20

// SteerMainAgent queues a course-correction for a running main-agent turn. It
// reports whether a turn was in flight: with no turn the operator should just send a
// message instead.
func (s *Server) SteerMainAgent(taskID string, seg int, msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return errEmptySteer
	}
	key := taskChatBusyKey(taskID, seg)
	s.chatMu.Lock()
	running := s.chatBusy[key]
	s.chatMu.Unlock()
	if !running {
		return errNoMainTurn
	}
	s.mainSteerMu.Lock()
	defer s.mainSteerMu.Unlock()
	if s.mainSteerBox == nil {
		s.mainSteerBox = map[string][]string{}
	}
	if q := s.mainSteerBox[key]; len(q) >= maxMainSteer {
		return errSteerQueueFull
	}
	s.mainSteerBox[key] = append(s.mainSteerBox[key], msg)
	// The turn may have ended between the busy check above and this enqueue: its
	// finishTaskChat already cleared the queue, so nobody would ever drain what we
	// just appended. Re-check under the queue lock and roll back instead of leaving
	// a message to be delivered to a turn that no longer exists.
	s.chatMu.Lock()
	stillRunning := s.chatBusy[key]
	s.chatMu.Unlock()
	if !stillRunning {
		if q := s.mainSteerBox[key]; len(q) > 0 {
			s.mainSteerBox[key] = q[:len(q)-1]
			if len(s.mainSteerBox[key]) == 0 {
				delete(s.mainSteerBox, key)
			}
		}
		return errNoMainTurn
	}
	return nil
}

// drainMainSteer returns and clears the queued steering for one turn.
func (s *Server) drainMainSteer(key string) []string {
	s.mainSteerMu.Lock()
	defer s.mainSteerMu.Unlock()
	q := s.mainSteerBox[key]
	if len(q) == 0 {
		return nil
	}
	delete(s.mainSteerBox, key)
	return q
}

// clearMainSteer drops whatever was queued for a finished turn.
func (s *Server) clearMainSteer(key string) {
	s.mainSteerMu.Lock()
	delete(s.mainSteerBox, key)
	s.mainSteerMu.Unlock()
}

// mainSteerHooks delivers queued operator steering to a running main-agent turn.
type mainSteerHooks struct {
	inner harness.HookRunner
	drain func() []string
}

func (h mainSteerHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if notes := h.drain(); len(notes) > 0 {
		return true, "[Operator instruction, sent while you were working] " + strings.Join(notes, "\n---\n") +
			"\n(Act on this before continuing — adjust the direction of this turn. The tool call was not executed.)", nil
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h mainSteerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
}

func (h mainSteerHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	if h.inner != nil {
		return h.inner.Stop(ctx, messages)
	}
	return false, nil, ""
}

// steerMainChat is the HTTP entry point: POST /api/tasks/{id}/chat/steer
// {message, seg}. A running turn is steered; an idle one is refused, because an idle
// conversation just takes a normal message.
func (s *Server) steerMainChat(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	var body struct {
		Message string `json:"message"`
		Seg     *int   `json:"seg"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	message := strings.TrimSpace(body.Message)
	if message == "" {
		writeErr(w, http.StatusBadRequest, "Message cannot be empty")
		return
	}
	if len([]rune(message)) > 4000 {
		writeErr(w, http.StatusBadRequest, "Message must not exceed 4000 characters")
		return
	}
	seg := 0
	if body.Seg != nil && *body.Seg >= 0 {
		seg = *body.Seg
	} else if t.Store != nil {
		seg, _ = t.Store.CurrentMainSeg()
	}
	if err := s.SteerMainAgent(t.ID, seg, message); err != nil {
		switch {
		case err == errNoMainTurn:
			writeErr(w, http.StatusConflict, "the main agent is not running a turn in this conversation; send a normal message instead")
		case err == errSteerQueueFull:
			writeErr(w, http.StatusTooManyRequests, "too many steering messages queued for this conversation; wait for the next step")
		default:
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	// Record the operator's instruction in the conversation so it is visible after a
	// reload; delivery itself shows up in the agent's next step.
	segPtr := seg
	// emitActivity, not AppendActivity: the operator sees the instruction arrive live
	// over SSE instead of only after a page reload.
	s.engine.emitActivity(t, db.Activity{
		Worker: "user", Kind: "text", MainSeg: &segPtr,
		Summary: "Operator steer (no interruption; delivered before the next tool call): " + message,
		Detail:  message,
	})
	writeJSON(w, http.StatusOK, map[string]any{"steered": true, "seg": seg, "delivered": "before_next_tool_call"})
}

// messagePlanner is the HTTP entry point: POST /api/tasks/{id}/planner/message
// {message}. A message WAKES the planner the way a message wakes a paused worker or
// an idle main agent: the planner runs a round with this text as input, and a round
// already in flight receives it before its next tool call.
func (s *Server) messagePlanner(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	message := strings.TrimSpace(body.Message)
	if message == "" {
		writeErr(w, http.StatusBadRequest, "Message cannot be empty")
		return
	}
	if len([]rune(message)) > 4000 {
		writeErr(w, http.StatusBadRequest, "Message must not exceed 4000 characters")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, "Task is being deleted; cannot message the planner")
		return
	}
	// The message takes the same route as a message to a worker: with a round in
	// flight it steers that round; with none it wakes the planner and starts one.
	// Every case where a wake could NOT happen is refused here with the reason,
	// instead of accepting a message that nothing would ever read.
	if status := t.lifecycleSnapshot().Status; isTerminalStatus(status) {
		writeErr(w, http.StatusConflict, "the task is finished ("+status+"); add a goal to revive it, then message the planner")
		return
	}
	lifecycle := t.lifecycleSnapshot()
	if lifecycle.Paused || s.engine.IsPaused(t.ID) {
		writeErr(w, http.StatusConflict, "the task is paused; resume the task before messaging the planner")
		return
	}
	if s.engine.IsPlannerHeld(t.ID) {
		writeErr(w, http.StatusConflict, "planner dispatch is paused; resume the planner before messaging it")
		return
	}
	if open, err := t.Store.HasOpenGoal(); err == nil && !open {
		writeErr(w, http.StatusConflict, "the task has no open goals, so the planner does not run; add a goal to start planning")
		return
	}
	if planner, _ := s.engine.snapshotFor(t); planner == nil {
		writeErr(w, http.StatusConflict, "no planner is configured for this task; set an LLM provider first")
		return
	}
	// No planner loop is running for this task, so a queued message would never be
	// read: the task has to be resumed first.
	if !s.engine.Started(t.ID) {
		writeErr(w, http.StatusConflict, "the task is not running (its planner loop is stopped); resume the task first")
		return
	}
	delivery, err := s.engine.QueuePlannerMessage(t.ID, message)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	// The message is a user turn of the planner session: visible now, replayed after a
	// page reload. Delivery shows up in the planner's next step.
	s.engine.emitActivity(t, db.Activity{Worker: "planner", Kind: "user", Summary: message, Detail: message})
	writeJSON(w, http.StatusOK, map[string]any{
		"accepted":  true,
		"delivered": delivery, // before_next_tool_call (steered a running round) | next_round (woke the planner)
	})
}

// Errors of the main-agent steering path, compared by identity in the handler.
var (
	errEmptySteer     = steerError("steering message must not be empty")
	errNoMainTurn     = steerError("no main-agent turn is running")
	errSteerQueueFull = steerError("steering queue is full")
)

type steerError string

func (e steerError) Error() string { return string(e) }
