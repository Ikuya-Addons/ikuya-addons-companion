package main

import (
	"sync"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
)

// linkHost owns the running link engine. Restart replaces it with one built
// from the current configuration. All methods are safe from any goroutine.
type linkHost struct {
	build func() (*engine.Engine, func(), error) // the engine and a release function for what it uses
	logf  func(string, ...any)

	restartMu sync.Mutex // serialises Restart and Stop
	stopped   bool

	mu     sync.Mutex // guards cur and failed; never held while waiting for a runner
	cur    *linkRun
	failed bool
}

type linkRun struct {
	eng     *engine.Engine
	release func()
	quit    chan struct{}
	done    chan struct{}
}

func newLinkHost(build func() (*engine.Engine, func(), error), logf func(string, ...any)) *linkHost {
	return &linkHost{build: build, logf: logf}
}

// Restart stops the current runner, waits for it to end, then builds and starts
// a new one. A failed build is logged and leaves the host without an engine
// (Unavailable reports it) until the next Restart. After Stop it does nothing.
func (h *linkHost) Restart() {
	h.restartMu.Lock()
	defer h.restartMu.Unlock()
	if h.stopped {
		return
	}
	h.stopCurrent()
	eng, release, err := h.build()
	if err != nil {
		h.logf("main: link engine: %v", err)
		h.mu.Lock()
		h.failed = true
		h.mu.Unlock()
		return
	}
	if release == nil {
		release = func() {}
	}
	r := &linkRun{eng: eng, release: release, quit: make(chan struct{}), done: make(chan struct{})}
	go runner(eng, h.logf, r.quit, r.done)
	h.mu.Lock()
	h.cur, h.failed = r, false
	h.mu.Unlock()
}

// Stop ends whatever is running and keeps Restart from starting anything else.
func (h *linkHost) Stop() {
	h.restartMu.Lock()
	defer h.restartMu.Unlock()
	h.stopped = true
	h.stopCurrent()
}

func (h *linkHost) stopCurrent() {
	h.mu.Lock()
	r := h.cur
	h.cur = nil
	h.mu.Unlock()
	if r == nil {
		return
	}
	close(r.quit)
	<-r.done
	r.release()
}

// Status is the current engine's status. ok is false when there is no engine
// (a failed rebuild, or a restart in progress).
func (h *linkHost) Status() (st engine.Status, ok bool) {
	h.mu.Lock()
	r := h.cur
	h.mu.Unlock()
	if r == nil {
		return engine.Status{}, false
	}
	return r.eng.Status(), true
}

// Unavailable reports that the last rebuild failed.
func (h *linkHost) Unavailable() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.failed
}
