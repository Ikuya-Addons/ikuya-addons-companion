package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
)

// DirectLink is the optional direct Spotify connection: the companion starts
// the Spotify app itself and runs its extension in it. The App only steers it;
// its owner implements it. Open, Close and Stray may block, so the App calls
// them on workers only.
type DirectLink interface {
	// Enable lets Open start Spotify; Disable ends an Open that is running and
	// makes later ones do nothing, until Enable. Both return at once.
	Enable()
	Disable()
	// Open closes a running Spotify, starts it and connects to it.
	Open(ctx context.Context) error
	// Close closes the connection, which closes Spotify.
	Close() error
	// State is cheap. It is one of off, unsupported, needsReopen, starting,
	// connected and failed; the reason is a sentence for the last two of
	// failed and unsupported and empty otherwise.
	State() (state, reason string)
	// Stray reports whether a Spotify is running that the link did not start.
	Stray() bool
	// StartPlain starts the player's Spotify the ordinary way: no arguments, no
	// pipes, attached to nothing. It may block, so the App calls it on workers
	// only, and only when the player leaves Native with Spotify running.
	StartPlain() error
}

const (
	msgSpotifyWillClose = "Spotify will close."
	// directCheckEvery is how often the App looks for a Spotify it could reopen.
	directCheckEvery = 10 * time.Second
	// directRetryAfter is how long automatic reopening rests after a failed
	// attempt.
	directRetryAfter = 2 * time.Minute

	directStarting  = "starting"
	directConnected = "connected"
	directFailed    = "failed"
	directOff       = "off"
)

// DirectView is what the page shows about the direct connection. State is off
// whenever the switch is off, and never off while it is on.
type DirectView struct {
	State      string `json:"state"`
	Error      string `json:"error"`
	AutoReopen bool   `json:"autoReopen"`
	// Armed is whether the player has connected Native and not disconnected it.
	// It stays as it was while another mode is picked, so the page knows that
	// entering Native opens Spotify.
	Armed bool `json:"armed"`
}

// directView is the state the page sees for a link state and the switch.
func directView(cfg config.Config, link DirectLink) DirectView {
	v := DirectView{State: directOff, AutoReopen: cfg.DirectAutoReopen(), Armed: cfg.SpotifyDirect}
	if link == nil || !cfg.DirectOn() {
		return v
	}
	state, reason := link.State()
	switch state {
	case directOff, "":
		// The switch is on and the link has not started yet.
		v.State = directStarting
	case directFailed, "unsupported":
		v.State, v.Error = state, reason
	case directStarting:
		// A reason is given while the player has to sign in to Spotify.
		v.State, v.Error = state, reason
	default:
		v.State = state
	}
	return v
}

// directLinkState is the link's own state while the direct connection is in
// use, else "".
func (a *App) directLinkState(cfg config.Config) string {
	if a.d.Direct == nil || !cfg.DirectOn() {
		return ""
	}
	state, _ := a.d.Direct.State()
	return state
}

// closesSpotify reports whether the companion's own update would close a
// Spotify this program started.
func (a *App) closesSpotify(cfg config.Config) bool { return directAttached(a.directLinkState(cfg)) }

func directAttached(state string) bool { return state == directStarting || state == directConnected }

// StartDirect opens the direct connection when the switch was left on. It
// returns at once; the main program calls it once the window and the tray exist.
func (a *App) StartDirect() {
	if a.d.Direct == nil {
		return
	}
	a.directSwitch.Lock()
	defer a.directSwitch.Unlock()
	if !a.d.Store.Get().DirectOn() {
		return
	}
	a.d.Direct.Enable()
	a.openDirect()
}

// openDirect runs Open on a worker.
func (a *App) openDirect() {
	a.mu.Lock()
	a.directOpening++
	a.mu.Unlock()
	a.directJob(a.openNow)
}

// directJob runs fn on a worker after every earlier direct job has finished,
// so that turning the switch off and on again is carried out in that order.
func (a *App) directJob(fn func()) {
	a.mu.Lock()
	prev := a.directTail
	done := make(chan struct{})
	a.directTail = done
	a.mu.Unlock()
	a.spawn(func() {
		if prev != nil {
			<-prev
		}
		defer close(done)
		fn()
	})
}

// openNow runs Open and waits for it; the caller has counted it in
// directOpening. A failed attempt rests automatic reopening for a while.
func (a *App) openNow() {
	l := a.d.Direct
	_ = l.Open(context.Background())
	state, _ := l.State()
	a.mu.Lock()
	a.directOpening--
	// Only an attempt that really failed rests automatic reopening; one that
	// was refused or cancelled, because the switch went off, did not fail.
	if state == directFailed || state == "unsupported" {
		a.directRetryAt = a.d.Now().Add(directRetryAfter)
	}
	a.mu.Unlock()
}

// doDirect runs the direct connection's actions.
func (a *App) doDirect(action string, arg json.RawMessage) error {
	l := a.d.Direct
	if l == nil {
		return errNoDirect
	}
	// Native's own actions. The mode is held for the check and the change, so a
	// switch cannot slip in between; the engine restart, which waits for the
	// engine to stop, happens after the locks are released.
	restart, err := a.directAction(l, action, arg)
	if restart {
		a.d.Restart() // the engine reopens its player to match
	}
	return err
}

func (a *App) directAction(l DirectLink, action string, arg json.RawMessage) (restart bool, err error) {
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	if a.d.Store.Get().Mode() != config.ModeNative {
		return false, errPickNative
	}
	switch action {
	case "setSpotifyDirect":
		on, confirm, err := parseSetDirect(arg)
		if err != nil {
			return false, err
		}
		a.directSwitch.Lock()
		defer a.directSwitch.Unlock()
		if on {
			return a.turnDirectOn(l)
		}
		return a.turnDirectOff(l, confirm)
	case "directReopen":
		// The switch is read and the link enabled under the lock that turning
		// it off takes, so a reopen cannot undo a turn-off.
		a.directSwitch.Lock()
		defer a.directSwitch.Unlock()
		if !a.d.Store.Get().DirectOn() {
			return false, errors.New("the direct Spotify connection is off")
		}
		l.Enable()
		a.openDirect()
		return false, nil
	default: // setSpotifyDirectAutoReopen
		var on bool
		if err := json.Unmarshal(arg, &on); err != nil || bytes.Equal(bytes.TrimSpace(arg), []byte("null")) {
			return false, errors.New("setSpotifyDirectAutoReopen needs true or false")
		}
		_, err := a.d.Store.Update(func(c *config.Config) { c.SpotifyDirectNoAutoReopen = !on })
		return false, err
	}
}

var errNoDirect = errors.New("the direct Spotify connection is not available in this build")

// parseSetDirect reads true, false, or {"on": bool, "confirm": bool}.
func parseSetDirect(arg json.RawMessage) (on, confirm bool, err error) {
	bad := errors.New("setSpotifyDirect needs true, false or {\"on\": false, \"confirm\": true}")
	t := bytes.TrimSpace(arg)
	if bytes.Equal(t, []byte("true")) {
		return true, false, nil
	}
	if bytes.Equal(t, []byte("false")) {
		return false, false, nil
	}
	var o struct {
		On      *bool `json:"on"`
		Confirm bool  `json:"confirm"`
	}
	if len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &o) != nil || o.On == nil {
		return false, false, bad
	}
	return *o.On, o.Confirm, nil
}

// turnDirectOn and turnDirectOff say whether the engine has to be restarted.
func (a *App) turnDirectOn(l DirectLink) (restart bool, err error) {
	if state, _ := l.State(); a.d.Store.Get().DirectOn() && directAttached(state) {
		return false, nil
	}
	if _, err := a.d.Store.Update(func(c *config.Config) { c.SpotifyDirect = true }); err != nil {
		return false, err
	}
	l.Enable()
	a.openDirect()
	return true, nil // the engine reopens its player with the direct connection
}

// turnDirectOff refuses while a Spotify is attached or starting unless the
// player confirmed, because turning it off closes Spotify.
func (a *App) turnDirectOff(l DirectLink, confirm bool) (restart bool, err error) {
	state, _ := l.State()
	if directAttached(state) && !confirm {
		return false, errors.New(msgSpotifyWillClose)
	}
	if _, err := a.d.Store.Update(func(c *config.Config) { c.SpotifyDirect = false }); err != nil {
		return false, err
	}
	l.Disable() // at once: an Open still queued must not start Spotify
	a.directJob(func() { _ = l.Close() })
	return true, nil // the engine reopens its player without it
}

// directTickLocked decides, for Tick, whether to look for a Spotify to reopen and
// whether the automatic update must wait for the music. mu is held; the
// returned functions run on workers.
func (a *App) directTickLocked(now time.Time, cfg config.Config, state string) (check, waitPlaying bool) {
	if a.d.Direct == nil || !cfg.DirectOn() {
		return false, false
	}
	// While Spicetify is being changed, and for a while after, it restarts Spotify
	// by itself: the reopening waits.
	if cfg.DirectAutoReopen() && a.directOpening == 0 && !a.directChecking && !a.cliQuietLocked(now) &&
		!now.Before(a.directCheckAt) && !now.Before(a.directRetryAt) {
		a.directChecking = true
		a.directCheckAt = now.Add(directCheckEvery)
		check = true
	}
	return check, directAttached(state) && a.d.Playing != nil
}

// checkDirect reopens Spotify when one the link did not start is running and
// nothing is playing. It runs on a worker.
func (a *App) checkDirect() {
	defer func() {
		a.mu.Lock()
		a.directChecking = false
		a.mu.Unlock()
	}()
	l := a.d.Direct
	a.mu.Lock()
	quiet := a.cliQuietLocked(a.d.Now())
	a.mu.Unlock()
	if quiet || !l.Stray() {
		return
	}
	if a.d.Playing != nil && a.d.Playing() {
		return
	}
	if cfg := a.d.Store.Get(); !cfg.DirectOn() || !cfg.DirectAutoReopen() {
		return
	}
	a.mu.Lock()
	a.directOpening++
	a.mu.Unlock()
	a.openNow()
}

// cliQuietLocked reports whether a Spicetify job runs or has just ended; the
// direct connection does not act on Spotify then. mu is held.
func (a *App) cliQuietLocked(now time.Time) bool {
	return a.cli.job || now.Before(a.cli.quietUntil)
}
