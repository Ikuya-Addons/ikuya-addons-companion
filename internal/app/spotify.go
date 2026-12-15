package app

import (
	"encoding/json"
	"errors"

	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/spicetify"
)

// SpotifyLink is the optional connection to Spotify through its Spicetify
// extension. The App only reads and steers it; the owner of the listener
// implements it.
type SpotifyLink interface {
	// Start listens for the extension; starting a running link is not an error.
	Start() error
	// Stop closes the listener and every connection.
	Stop()
	Running() bool
	// Status is cheap and reads memory only.
	Status() spicetify.Status
	// Forget ends the pairing.
	Forget() error
	Install() error
	Remove() error
	// Installed reports whether the extension file is there and whether it is
	// the copy this program ships. It reads the disk.
	Installed() (present, current bool)
	// Found reports whether Spicetify's folder exists. It reads the disk.
	Found() bool
}

// The page only renders these; they are the commands Spicetify needs to
// register or unregister the extension.
var (
	spotifyCommands       = []string{"spicetify config extensions wowify.js", "spicetify apply"}
	spotifyRemoveCommands = []string{"spicetify config extensions wowify.js-", "spicetify apply"}
)

// SpotifyView is what the page shows about the Spotify link. State is one of
// off, portsBusy, mismatch, connected, notFound, notInstalled, pairing and
// waiting, decided in that order.
type SpotifyView struct {
	Enabled        bool     `json:"enabled"`
	State          string   `json:"state"`
	Code           string   `json:"code"`     // only while pairing
	Mismatch       string   `json:"mismatch"` // the side to update, only in state mismatch
	Port           int      `json:"port"`
	Installed      bool     `json:"installed"`
	Current        bool     `json:"current"`
	Found          bool     `json:"found"`
	Commands       []string `json:"commands"`
	RemoveCommands []string `json:"removeCommands"`
	// CLI is Spicetify itself: whether it is installed, its version and its jobs.
	CLI CLIView `json:"cli"`
}

// spotifyView builds the view from cached disk flags and a status read
// beforehand. It does no I/O.
func (a *App) spotifyView(enabled bool, st spicetify.Status, running bool) SpotifyView {
	enabled = enabled && a.d.Spotify != nil
	v := SpotifyView{
		Enabled:        enabled,
		Found:          a.spotFound,
		Installed:      a.spotInstalled,
		Current:        a.spotCurrent,
		Commands:       spotifyCommands,
		RemoveCommands: spotifyRemoveCommands,
	}
	if !enabled {
		v.State = "off"
		return v
	}
	if !running {
		v.State = "portsBusy"
		return v
	}
	v.Port = st.Port
	switch {
	case st.ProtoMismatch != "":
		v.State, v.Mismatch = "mismatch", st.ProtoMismatch
	case st.Connected:
		v.State = "connected"
	case !v.Found:
		v.State = "notFound"
	case !v.Installed:
		v.State = "notInstalled"
	case !st.Paired:
		v.State, v.Code = "pairing", st.Code
	default:
		v.State = "waiting"
	}
	return v
}

// startSpotify starts the link at launch when the saved switch is on. The
// failure is logged once; the page shows portsBusy.
func (a *App) startSpotify() {
	if a.d.Spotify == nil || !a.d.Store.Get().Spicetify {
		return
	}
	if err := a.d.Spotify.Start(); err != nil {
		a.d.Log("spotify link: %v", err)
		return
	}
	a.d.Log("spotify link on, port %d", a.d.Spotify.Status().Port)
}

var errNoSpotify = errors.New("the Spotify link is not available in this build")

// doSpotify runs the Spotify actions. They are serialised so a quick second
// click waits for the first; none of them holds the state mutex.
func (a *App) doSpotify(action string, arg json.RawMessage) error {
	l := a.d.Spotify
	if l == nil {
		return errNoSpotify
	}
	var on bool
	if action == "setSpicetify" {
		if err := json.Unmarshal(arg, &on); err != nil {
			return errors.New("setSpicetify needs true or false")
		}
	}
	a.spotMu.Lock()
	defer a.spotMu.Unlock()
	switch action {
	case "setSpicetify":
		return a.setSpicetify(l, on)
	case "installExtension":
		err := l.Install()
		a.refresh()
		return err
	case "removeExtension":
		err := l.Remove()
		a.refresh()
		return err
	default: // forgetExtension
		return l.Forget()
	}
}

func (a *App) setSpicetify(l SpotifyLink, on bool) error {
	if _, err := a.d.Store.Update(func(c *config.Config) { c.Spicetify = on }); err != nil {
		return err
	}
	if !on {
		l.Stop()
		a.d.Log("spotify link off")
		a.d.Restart() // the engine reopens its player without the extension
		return nil
	}
	if err := l.Start(); err != nil {
		a.d.Log("spotify link: %v", err)
		return err
	}
	a.d.Log("spotify link on, port %d", l.Status().Port)
	a.refresh()
	a.d.Restart() // the engine reopens its player with the extension
	return nil
}
