//go:build cgo

package proxymod

/*
#cgo LDFLAGS: -L${SRCDIR}/artishim/target/release -lartex_arti -Wl,-rpath,$$ORIGIN -Wl,-rpath,${SRCDIR}/artishim/target/release
#include <stdlib.h>

int artex_arti_start(int port, const char* state_dir, const char* outbound_proxy, const char* listen_host);
int artex_arti_ready(void);
const char* artex_arti_last_error(void);
*/
import "C"

import (
	"fmt"
	"sync"
	"time"
	"unsafe"
)

// artiEngine runs Tor in-process through the arti shim (Rust, cgo).
//
// The shim bootstraps a Tor client and serves SOCKS5 on a loopback port, so the
// rest of the module treats it exactly like the old tor subprocess — but there
// is no binary to install and no process to babysit.
type artiEngine struct {
	mu       sync.Mutex
	starting bool
	running  bool
	port     int
	outbound string
	bindAll  bool
	lastErr  string
	logs     *logRing
}

func newArtiEngine() *artiEngine {
	return &artiEngine{logs: newLogRing(40)}
}

// start bootstraps arti on port. Bootstrap is slow (tens of seconds) and the
// shim's call blocks until it finishes, so it runs on a goroutine; callers poll
// status.
func (e *artiEngine) start(port int, stateDir, outbound string, bindAll bool) error {
	e.mu.Lock()
	if e.running && e.port == port && e.outbound == outbound && e.bindAll == bindAll {
		e.mu.Unlock()
		return nil
	}
	if e.starting {
		e.mu.Unlock()
		return nil
	}
	e.starting = true
	e.lastErr = ""
	e.mu.Unlock()

	cs := C.CString(stateDir)
	defer C.free(unsafe.Pointer(cs))
	// Empty means Tor dials the network itself; a socks5 URL sends every Tor
	// channel through that proxy (the patched arti-client setter).
	co := C.CString(outbound)
	defer C.free(unsafe.Pointer(co))
	host := "127.0.0.1"
	if bindAll {
		host = "0.0.0.0"
	}
	ch := C.CString(host)
	defer C.free(unsafe.Pointer(ch))

	rc := C.artex_arti_start(C.int(port), cs, co, ch)

	e.mu.Lock()
	e.starting = false
	if rc != 0 {
		reason := C.GoString(C.artex_arti_last_error())
		if reason == "" {
			reason = "bootstrap failed (see the panel log)"
		}
		e.running = false
		e.lastErr = reason
		e.logs.add("error: " + reason)
		e.mu.Unlock()
		return fmt.Errorf("arti: %s", reason)
	}
	e.running, e.port, e.outbound, e.bindAll = true, port, outbound, bindAll
	e.mu.Unlock()
	if outbound != "" {
		e.logs.add(fmt.Sprintf("bootstrapped: socks5 127.0.0.1:%d, channels via %s", port, outbound))
	} else {
		e.logs.add(fmt.Sprintf("bootstrapped: socks5 127.0.0.1:%d", port))
	}
	return nil
}

func (e *artiEngine) stop() {
	e.mu.Lock()
	was := e.running
	e.running = false
	e.mu.Unlock()
	if was {
		// arti has no shutdown entry point in the shim; the process exit closes
		// the listener. Marking it stopped is enough for the topology, and a
		// later start reuses the already-bootstrapped client.
		e.logs.add("stopped (listener kept for the next topology)")
	}
}

func (e *artiEngine) status(port int) ProcStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := ProcStatus{Name: "tor", Port: port, LogTail: e.logs.tail()}
	if e.running {
		st.Running = true
		st.StartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	st.LastError = e.lastErr
	if e.starting {
		st.LastError = "bootstrapping"
	}
	return st
}
