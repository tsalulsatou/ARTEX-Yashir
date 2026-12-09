package server

import (
	"strings"
	"testing"
)

// Operator messages for the planner: FIFO, bounded, drained once. The delivery says
// which of the two worker-like behaviours happened: steer a round in flight, or wake
// an idle planner.
func TestPlannerMessageQueue(t *testing.T) {
	e := NewEngine(nil)
	if _, err := e.QueuePlannerMessage("1", "   "); err == nil {
		t.Fatal("an empty message was accepted")
	}
	// Idle planner: the message wakes it.
	delivery, err := e.QueuePlannerMessage("1", "stop testing the login form")
	if err != nil {
		t.Fatalf("queue planner message: %v", err)
	}
	if delivery != plannerDeliveryWake {
		t.Fatalf("delivery to an idle planner = %q, want %q", delivery, plannerDeliveryWake)
	}
	// A round in flight: the same message steers it instead.
	e.SetPlannerBusy("1", true)
	delivery, err = e.QueuePlannerMessage("1", "focus on the admin API")
	e.SetPlannerBusy("1", false)
	if err != nil {
		t.Fatalf("queue planner message: %v", err)
	}
	if delivery != plannerDeliverySteer {
		t.Fatalf("delivery with a round in flight = %q, want %q", delivery, plannerDeliverySteer)
	}
	// Another task's queue is independent.
	if _, err := e.QueuePlannerMessage("2", "other task"); err != nil {
		t.Fatalf("queue planner message (task 2): %v", err)
	}
	got := e.drainPlannerMessages("1")
	if len(got) != 2 || got[0] != "stop testing the login form" || got[1] != "focus on the admin API" {
		t.Fatalf("drained %q, want both messages in order", got)
	}
	if again := e.drainPlannerMessages("1"); len(again) != 0 {
		t.Fatalf("the queue was not cleared: %q", again)
	}
	if other := e.drainPlannerMessages("2"); len(other) != 1 {
		t.Fatalf("task 2's queue = %q", other)
	}
	// The queue is bounded so a planner that never runs again cannot grow it forever.
	for i := 0; i < maxPlannerMessages; i++ {
		if _, err := e.QueuePlannerMessage("3", "message"); err != nil {
			t.Fatalf("queue %d: %v", i, err)
		}
	}
	if _, err := e.QueuePlannerMessage("3", "one too many"); err == nil {
		t.Fatal("the queue accepted more than its cap")
	}
}

// Steering the main agent only applies to a turn that is actually running: an idle
// conversation takes a normal message.
func TestSteerMainAgentRequiresRunningTurn(t *testing.T) {
	s := &Server{chatBusy: map[string]bool{}, mainSteerBox: map[string][]string{}}
	if err := s.SteerMainAgent("7", 0, "look at the upload form"); err != errNoMainTurn {
		t.Fatalf("steering an idle conversation returned %v, want errNoMainTurn", err)
	}
	s.chatBusy[taskChatBusyKey("7", 0)] = true
	if err := s.SteerMainAgent("7", 0, "look at the upload form"); err != nil {
		t.Fatalf("steer running turn: %v", err)
	}
	// Segment 1 of the same task is a different conversation and stays idle.
	if err := s.SteerMainAgent("7", 1, "other segment"); err != errNoMainTurn {
		t.Fatalf("segment 1 reports a running turn: %v", err)
	}
	key := taskChatBusyKey("7", 0)
	if got := s.drainMainSteer(key); len(got) != 1 || !strings.Contains(got[0], "upload form") {
		t.Fatalf("drained %q", got)
	}
	if again := s.drainMainSteer(key); len(again) != 0 {
		t.Fatalf("steering queue not cleared: %q", again)
	}
	s.SteerMainAgent("7", 0, "another")
	s.clearMainSteer(key)
	if got := s.drainMainSteer(key); len(got) != 0 {
		t.Fatalf("clearMainSteer left %q", got)
	}
}