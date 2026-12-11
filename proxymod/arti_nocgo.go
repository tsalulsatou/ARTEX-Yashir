//go:build !cgo

package proxymod

import (
	"errors"
	"time"
)

// artiEngine is unavailable without cgo: the arti shim is a Rust library.
type artiEngine struct {
	port    int
	lastErr string
	logs    *logRing
}

func newArtiEngine() *artiEngine { return &artiEngine{logs: newLogRing(10)} }

func (e *artiEngine) start(port int, stateDir, outbound string, bindAll bool) error {
	e.port = port
	e.lastErr = "built without cgo: the arti engine is unavailable"
	e.logs.add(e.lastErr)
	return errors.New(e.lastErr)
}

func (e *artiEngine) stop() {}

func (e *artiEngine) status(port int) ProcStatus {
	return ProcStatus{Name: "tor", Port: port, LastError: e.lastErr, LogTail: e.logs.tail()}
}
