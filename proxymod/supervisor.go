package proxymod

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"
)

// ProcStatus is one engine's state, as the panel shows it.
type ProcStatus struct {
	Name      string   `json:"name"`
	Running   bool     `json:"running"`
	Port      int      `json:"port"`
	StartedAt string   `json:"started_at,omitempty"`
	LastError string   `json:"last_error,omitempty"`
	LogTail   []string `json:"log_tail,omitempty"`
}

// Status is the whole module's state.
type Status struct {
	Mode      Mode       `json:"mode"`
	Entry     string     `json:"entry"`
	Mihomo    ProcStatus `json:"mihomo"`
	Tor       ProcStatus `json:"tor"`
	MihomoVer string     `json:"mihomo_version,omitempty"`
	TorVer    string     `json:"tor_version,omitempty"`
}

// Supervisor owns the two engines. Both are libraries compiled into the panel:
// mihomo is a Go module, Tor is arti through a small Rust shim. Nothing is
// spawned, nothing is installed, and a topology change is a re-apply.
type Supervisor struct {
	mu     sync.Mutex
	dir    string
	mihomo *mihomoEngine
	tor    *artiEngine

	// desired is the topology last applied, so the watchdog knows what should be
	// running. nextAttempt holds the per-engine restart backoff.
	desired     *Config
	desiredSub  Subscription
	nextAttempt map[string]time.Time
}

// New returns a supervisor rooted at the panel data directory.
func New(dataDir string) *Supervisor {
	return &Supervisor{
		dir:    filepath.Join(dataDir, "proxy"),
		mihomo: newMihomoEngine(),
		tor:    newArtiEngine(),
	}
}

// Dir is the module's directory (engine state).
func (s *Supervisor) Dir() string { return s.dir }

// Apply reconciles the engines with cfg.
func (s *Supervisor) Apply(cfg Config, sub Subscription) (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, err := cfg.Normalize()
	if err != nil {
		return s.statusLocked(cfg), err
	}
	// Remember the target so the watchdog can restore it after a crash.
	s.desired, s.desiredSub = &c, sub

	var errs []error
	// Start order follows the data path. mihomo_tor: Tor's channels go through
	// mihomo, so mihomo comes up first. tor_mihomo: mihomo dials Tor first, so
	// Tor comes up first.
	if c.Mode == ModeMihomoTor {
		if err := s.mihomo.apply(c, sub); err != nil {
			errs = append(errs, err)
		}
		if err := s.tor.start(c.TorPort, filepath.Join(s.dir, "arti"), fmt.Sprintf("socks5://127.0.0.1:%d", c.MihomoPort), c.BindAll); err != nil {
			errs = append(errs, err)
		}
		return s.statusLocked(c), errors.Join(errs...)
	}
	if c.Mode.UsesTor() {
		if err := s.tor.start(c.TorPort, filepath.Join(s.dir, "arti"), "", c.BindAll); err != nil {
			errs = append(errs, err)
		}
	} else {
		s.tor.stop()
	}
	if c.Mode.UsesMihomo() {
		if err := s.mihomo.apply(c, sub); err != nil {
			errs = append(errs, err)
		}
	} else {
		s.mihomo.stop()
	}
	return s.statusLocked(c), errors.Join(errs...)
}

// Stop tears both engines down. Safe to call at shutdown.
func (s *Supervisor) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mihomo.stop()
	s.tor.stop()
	return nil
}

// Status reports the current state without changing it.
func (s *Supervisor) Status(c Config) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked(c)
}

func (s *Supervisor) statusLocked(c Config) Status {
	return Status{
		Mode:      c.Mode,
		Entry:     c.EntryURL(),
		Mihomo:    s.mihomo.status(c.MihomoPort),
		Tor:       s.tor.status(c.TorPort),
		MihomoVer: MihomoVersion,
		TorVer:    TorVersion,
	}
}
