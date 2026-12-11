package proxymod

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/hub/executor"
	mihomolog "github.com/metacubex/mihomo/log"
)

// mihomoEngine runs mihomo inside the panel process.
//
// The upstream project is a Go program with a usable library surface:
// `config.UnmarshalRawConfig` + `config.ParseRawConfig` + `executor.ApplyConfig`
// builds the tunnel and starts the inbound listeners, and `executor.Shutdown`
// closes them. Running it here instead of spawning a binary means no embedded
// blob, no extraction step, and no port to babysit — a topology change is a
// re-apply, not a restart.
type mihomoEngine struct {
	mu      sync.Mutex
	running bool
	port    int
	hash    string
	lastErr string
	logs    *logRing
}

const mihomoLogLines = 40

func newMihomoEngine() *mihomoEngine {
	e := &mihomoEngine{logs: newLogRing(mihomoLogLines)}
	// mihomo logs through its own logger; mirror it into the panel's ring so
	// the page shows the same tail a subprocess log would.
	if sub := mihomolog.Subscribe(); sub != nil {
		go func() {
			for ev := range sub {
				e.logs.add(ev.Payload)
			}
		}()
	}
	return e
}

// apply builds the config and (re)applies it. It is idempotent: an unchanged
// config on a running engine is a no-op.
func (e *mihomoEngine) apply(c Config, sub Subscription) error {
	raw := GenerateMihomoConfig(c, sub)
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])[:16] + fmt.Sprintf("|%d", c.MihomoPort)

	e.mu.Lock()
	if e.running && e.hash == hash {
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()

	rc, err := config.UnmarshalRawConfig(raw)
	if err != nil {
		e.fail(fmt.Errorf("parse generated config: %w", err))
		return fmt.Errorf("mihomo: %w", err)
	}
	parsed, err := config.ParseRawConfig(rc)
	if err != nil {
		e.fail(fmt.Errorf("build config: %w", err))
		return fmt.Errorf("mihomo: %w", err)
	}
	if parsed.General.MixedPort != c.MihomoPort {
		parsed.General.MixedPort = c.MihomoPort
	}
	if parsed.General.AllowLan != c.BindAll {
		parsed.General.AllowLan = c.BindAll
	}
	// ApplyConfig reports listener failures only through its log, so a bind
	// conflict would look like success. Probe the port instead.
	executor.ApplyConfig(parsed, true)
	if err := waitListening(c.MihomoPort, 5*time.Second); err != nil {
		e.fail(fmt.Errorf("listener did not come up: %w", err))
		return fmt.Errorf("mihomo: %w", err)
	}

	e.mu.Lock()
	e.running, e.port, e.hash, e.lastErr = true, c.MihomoPort, hash, ""
	e.mu.Unlock()
	e.logs.add("applied: mixed-port " + fmt.Sprint(c.MihomoPort))
	return nil
}

func (e *mihomoEngine) fail(err error) {
	e.mu.Lock()
	e.running, e.lastErr = false, err.Error()
	e.mu.Unlock()
	e.logs.add("error: " + err.Error())
}

// stop closes every inbound listener mihomo owns.
func (e *mihomoEngine) stop() {
	e.mu.Lock()
	was := e.running
	e.running, e.hash = false, ""
	e.mu.Unlock()
	if !was {
		return
	}
	executor.Shutdown()
	e.logs.add("stopped")
}

func (e *mihomoEngine) status(port int) ProcStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := ProcStatus{Name: "mihomo", Port: port, LogTail: e.logs.tail()}
	if e.running {
		st.Running = true
		if e.port != 0 {
			st.Port = e.port
		}
	}
	st.LastError = e.lastErr
	return st
}

// waitListening polls a loopback port until something accepts, or the deadline
// passes. mihomo binds synchronously, so this normally returns on the first try.
func waitListening(port int, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for {
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("nothing listening on %s", addr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// logRing keeps the last n lines an engine emitted.
type logRing struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func newLogRing(max int) *logRing { return &logRing{max: max} }

func (r *logRing) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	if len(r.lines) > r.max {
		r.lines = r.lines[len(r.lines)-r.max:]
	}
}

func (r *logRing) tail() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.lines))
	copy(out, r.lines)
	return out
}
