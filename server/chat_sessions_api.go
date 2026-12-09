package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Autumn-27/artex/db"
)

// Deleting a main-agent conversation segment.
//
// A task's main agent can hold several conversations (segments): "new session" starts
// one, and each keeps its own transcript, noa archive and activity rows. An operator
// who started one by mistake, or who is done with it, needs to remove it — including
// its stored history, or the next turn in that segment would reload what was deleted.
//
// The activity rows and the segment row go first (one transaction), then the files.
// A segment with a turn in flight is refused: the run would write into the rows that
// are being removed.
func (s *Server) deleteMainSession(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	seg, err := strconv.Atoi(r.PathValue("seg"))
	if err != nil || seg < 0 {
		writeErr(w, http.StatusBadRequest, "bad segment")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, "Task is being deleted; cannot delete a conversation")
		return
	}
	key := taskChatBusyKey(t.ID, seg)
	// Hold the admission lock across the check AND the row deletion: releasing it
	// between the two would let a turn start and write rows into the segment that is
	// being removed (its output would vanish, or the delete would race the insert).
	s.chatMu.Lock()
	if s.chatBusy[key] {
		s.chatMu.Unlock()
		writeErr(w, http.StatusConflict, "this conversation is running a turn; stop it first")
		return
	}
	deleted, err := t.Store.DeleteMainSession(seg)
	s.chatMu.Unlock()
	if err != nil {
		if errors.Is(err, db.ErrMainSessionNotFound) {
			writeErr(w, http.StatusNotFound, "conversation not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The stored conversation lives outside the database too: the raw transcript (one
	// file per segment, plus a subagent directory) and the noa archive. Leaving them
	// would make a fresh conversation in this segment resume the deleted one.
	session := fmt.Sprintf("exp%d-main", t.ExpID)
	if seg > 0 {
		session = fmt.Sprintf("exp%d-main-s%d", t.ExpID, seg)
	}
	for _, p := range []string{
		filepath.Join(s.m.dir, "transcripts", session+".jsonl"),
		filepath.Join(s.m.dir, "transcripts", session),
		filepath.Join(s.m.dir, "noa", session),
	} {
		if err := os.RemoveAll(p); err != nil {
			// The rows are gone, so the conversation is gone from the UI; report the
			// leftover path instead of pretending it was cleaned.
			writeJSON(w, http.StatusOK, map[string]any{
				"deleted": true, "seg": seg, "activities": deleted,
				"warning": "stored transcript left behind: " + err.Error(),
			})
			return
		}
	}
	s.clearMainSteer(key)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "seg": seg, "activities": deleted})
}