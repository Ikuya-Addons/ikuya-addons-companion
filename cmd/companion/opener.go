package main

import (
	"errors"
	"sync/atomic"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/ui"
)

// opener opens the settings window, or explains what is missing when the
// WebView2 runtime is not installed. Every dependency is injected so the
// decisions can be tested.
type opener struct {
	model     ui.Model
	installed func() bool
	open      func(m ui.Model, page string) error
	box       func() // blocks until the user has answered the runtime message
	logf      func(string, ...any)

	boxUp  atomic.Bool
	closed atomic.Bool
}

// Open shows the window on page ("" keeps the current page). It blocks until
// the window is up or the message box is answered, so callers on a UI thread
// run it on a goroutine. After Close it does nothing.
func (o *opener) Open(page string) {
	if o.closed.Load() {
		return
	}
	if !o.installed() {
		o.showBox()
		return
	}
	if err := o.open(o.model, page); err != nil {
		if errors.Is(err, ui.ErrRuntimeMissing) {
			o.showBox()
			return
		}
		o.logf("main: window: %v", err)
	}
}

// showBox shows the runtime message unless one is already up.
func (o *opener) showBox() {
	if !o.boxUp.CompareAndSwap(false, true) {
		return
	}
	defer o.boxUp.Store(false)
	o.box()
}

// Close stops any later Open from doing anything. Called at shutdown.
func (o *opener) Close() { o.closed.Store(true) }
