package proxymod

import (
	"context"
	"log"
	"time"
)

// Watchdog intervals. The check is cheap (in-memory state); the restart backoff
// keeps a permanently broken engine from filling the log.
const (
	watchdogInterval = 15 * time.Second
	backoffFloor     = 10 * time.Second
	backoffCeiling   = 5 * time.Minute
)

// Run watches the engines and restarts any that the current topology needs but
// that is no longer running.
//
// Apply reconciles on demand, so a crash after startup left the published
// address pointing at a dead port until someone pressed Apply. This closes that
// gap: the desired topology is remembered, and an engine that dies is brought
// back without an operator.
//
// onRecovered fires after a successful restart so the caller can re-publish the
// entry address; it runs without the supervisor lock held.
func (s *Supervisor) Run(ctx context.Context, onRecovered func(Status)) {
	t := time.NewTicker(watchdogInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if st, ok := s.recoverOnce(); ok && onRecovered != nil {
			onRecovered(st)
		}
	}
}

// recoverOnce restarts what is missing, honouring the backoff. It reports
// whether anything came back up.
func (s *Supervisor) recoverOnce() (Status, bool) {
	s.mu.Lock()
	cfg, sub := s.desired, s.desiredSub
	now := time.Now()
	s.mu.Unlock()
	if cfg == nil {
		return Status{}, false
	}
	c, err := cfg.Normalize()
	if err != nil {
		return Status{}, false
	}

	st := s.Status(c)
	needMihomo := c.Mode.UsesMihomo() && !st.Mihomo.Running
	needTor := c.Mode.UsesTor() && !st.Tor.Running
	if !needMihomo && !needTor {
		s.resetBackoff()
		return st, false
	}
	if !s.backoffReady("mihomo", needMihomo, now) || !s.backoffReady("tor", needTor, now) {
		return st, false
	}

	log.Printf("[proxy-mod] watchdog: restarting %s", missingEngines(needMihomo, needTor))
	recovered, err := s.Apply(*cfg, sub)
	if err != nil {
		log.Printf("[proxy-mod] watchdog restart failed: %v", err)
		s.noteFailure(needMihomo, needTor, now)
		return recovered, false
	}
	s.resetBackoff()
	return recovered, true
}

func missingEngines(mihomo, tor bool) string {
	switch {
	case mihomo && tor:
		return "mihomo and tor"
	case mihomo:
		return "mihomo"
	default:
		return "tor"
	}
}

// backoffReady reports whether a restart attempt for this engine is allowed yet.
func (s *Supervisor) backoffReady(name string, needed bool, now time.Time) bool {
	if !needed {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, ok := s.nextAttempt[name]
	return !ok || now.After(next)
}

// noteFailure schedules the next attempt, doubling from the floor to the ceiling.
func (s *Supervisor) noteFailure(mihomo, tor bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nextAttempt == nil {
		s.nextAttempt = map[string]time.Time{}
	}
	for name, needed := range map[string]bool{"mihomo": mihomo, "tor": tor} {
		if !needed {
			continue
		}
		wait := backoffFloor
		if cur, ok := s.nextAttempt[name]; ok {
			// Double the previous gap, capped.
			if prev := cur.Sub(now); prev > 0 {
				wait = prev * 2
			}
		}
		if wait > backoffCeiling {
			wait = backoffCeiling
		}
		s.nextAttempt[name] = now.Add(wait)
	}
}

func (s *Supervisor) resetBackoff() {
	s.mu.Lock()
	s.nextAttempt = nil
	s.mu.Unlock()
}
