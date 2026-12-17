package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
)

// The sentences a refused action gives, and the question a switch asks.
const (
	msgSpotifyWillRestart = "Spotify will restart."
	msgPickSpicetify      = "Pick Spicetify first."
	msgPickDevApp         = "Pick Spotify Dev App first."
	msgPickNative         = "Pick Native first."
)

var (
	errPickSpicetify = errors.New(msgPickSpicetify)
	errPickDevApp    = errors.New(msgPickDevApp)
	errPickNative    = errors.New(msgPickNative)
)

// setSpotifyMode switches the one Spotify connection that is on. The argument
// is {"mode": "native"|"spicetify"|"account", "confirm": bool}. It removes
// nothing: Spicetify stays installed and the account stays signed in.
//
// The whole call holds the mode mutex and the direct switch, in that order, so
// two switches, or a switch and a gated action, never interleave.
func (a *App) setSpotifyMode(arg json.RawMessage) error {
	var p struct {
		Mode    string `json:"mode"`
		Confirm bool   `json:"confirm"`
	}
	t := bytes.TrimSpace(arg)
	if len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &p) != nil {
		return errors.New("setSpotifyMode needs {\"mode\": \"native\", \"spicetify\" or \"account\"}")
	}
	switch p.Mode {
	case config.ModeNative, config.ModeSpicetify, config.ModeAccount:
	default:
		return errors.New("unknown Spotify mode")
	}

	changed, entered, err := a.switchMode(p.Mode, p.Confirm)
	if err != nil || !changed {
		return err
	}
	// Refresh, on a worker: entering Spicetify reads what is installed, which runs
	// a program, and looks up the latest release, as showing the Spotify tab does.
	a.spawn(func() {
		a.refresh()
		if entered {
			a.cliCheckLatest(true)
		}
	})
	return nil
}

// switchMode does the work of setSpotifyMode under its locks. changed is false
// when the mode was the one asked for; entered is true when it became Spicetify.
func (a *App) switchMode(to string, confirm bool) (changed, entered bool, err error) {
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	a.directSwitch.Lock()
	defer a.directSwitch.Unlock()

	cfg := a.d.Store.Get()
	from := cfg.Mode()
	if from == to {
		return false, false, nil
	}
	a.mu.Lock()
	busy := a.cli.job
	a.mu.Unlock()
	if busy {
		return false, false, errors.New(msgCLIBusy)
	}

	// What leaving Native would do to a Spotify this program started, decided
	// here, with the locks held, and not when the queued job runs.
	directWas := cfg.DirectOn() && a.d.Direct != nil
	// "Starting" includes an Open that is queued or running: the link's own state
	// is still off until that Open has begun.
	a.mu.Lock()
	opening := a.directOpening > 0
	a.mu.Unlock()
	attached := directWas && (opening || directAttached(a.directLinkState(cfg)))
	armedIn := to == config.ModeNative && cfg.SpotifyDirect && a.d.Direct != nil
	if (attached || armedIn) && !confirm {
		return false, false, errors.New(msgSpotifyWillRestart)
	}

	// 1. Save the new mode. Nothing else has changed if this fails.
	if _, err := a.d.Store.Update(func(c *config.Config) { c.SpotifyMode = to }); err != nil {
		return false, false, err
	}

	// 2. Leaving Native: nothing queued may start Spotify again, and the Spotify
	// this program started is closed, then started the ordinary way.
	if from == config.ModeNative && directWas {
		l := a.d.Direct
		l.Disable() // at once: an Open still queued must not start Spotify
		a.directJob(func() {
			_ = l.Close()
			if attached {
				if err := l.StartPlain(); err != nil {
					a.d.Log("spotify: the plain start did not work") // the error carries the path, which is not logged
				}
			}
		})
	}
	// 3. Leaving Spicetify: close the listener.
	// 4. Entering Spicetify: open it. A busy port shows as portsBusy; the mode
	// still changes.
	if l := a.d.Spotify; l != nil && (from == config.ModeSpicetify || to == config.ModeSpicetify) {
		a.spotMu.Lock()
		if from == config.ModeSpicetify {
			l.Stop()
			a.d.Log("spotify link off")
		} else if err := l.Start(); err != nil {
			a.d.Log("spotify link: %v", err)
		} else {
			a.d.Log("spotify link on, port %d", l.Status().Port)
		}
		a.spotMu.Unlock()
	}
	// Leaving Dev App: a sign-in that is still waiting must not complete outside
	// the mode. Cancel tells the window's state to refresh, which in Spicetify mode
	// runs Spicetify, so it is called on a worker, outside the locks.
	if from == config.ModeAccount && a.d.Account != nil {
		acc := a.d.Account
		a.spawn(acc.Cancel)
	}
	// 5. Entering Native with the connection armed: open Spotify, as StartDirect.
	if armedIn {
		a.d.Direct.Enable()
		a.openDirect()
	}
	a.mu.Lock()
	if to == config.ModeSpicetify {
		// Read Spicetify afresh, and start the extension's clock afresh.
		a.cli.forceRead = a.d.CLI != nil
		a.cli.lostAt, a.cli.wasNeeds = time.Time{}, false
	} else {
		a.cli.forceRead = false
	}
	a.mu.Unlock()
	// 6. The engine rebuilds its player for the new mode, once.
	a.d.Restart()
	return true, to == config.ModeSpicetify, nil
}

// inMode reports whether the saved mode is mode, under the mode mutex, which is
// held for the look only.
func (a *App) inMode(mode string) bool {
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	return a.d.Store.Get().Mode() == mode
}
