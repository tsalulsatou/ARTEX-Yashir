package server

import (
	"strings"
	"testing"
)

// Main agents are admitted per (task, segment): two conversations of one task run
// at the same time, while two turns in the SAME conversation stay serialized.
func TestTaskChatBusyKeyIsPerSegment(t *testing.T) {
	a := taskChatBusyKey("42", 0)
	b := taskChatBusyKey("42", 1)
	if a == b {
		t.Fatalf("segments 0 and 1 share the admission key %q", a)
	}
	prefix := taskChatBusyPrefix("42")
	for _, key := range []string{a, b} {
		if !strings.HasPrefix(key, prefix) {
			t.Fatalf("key %q does not start with the task prefix %q", key, prefix)
		}
	}
	// A different task's keys never match this task's prefix (no "42" vs "420" trap).
	if strings.HasPrefix(taskChatBusyKey("420", 0), prefix) {
		t.Fatal("task 420 collides with task 42's prefix")
	}
}