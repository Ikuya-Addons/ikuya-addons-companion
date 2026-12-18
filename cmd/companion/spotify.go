package main

import (
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media/smtc"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
)

// spotifyPorts is the range the extension is told to look in.
var spotifyPorts = []int{47611, 47612, 47613, 47614, 47615}

// spotifyLink owns the Spicetify server for app.SpotifyLink. The server exists
// only between Start and Stop, so the port is free whenever the feature is off.
type spotifyLink struct {
	store *config.Store
	logf  func(string, ...any)
	ports []int
	start func(spicetify.Options) (*spicetify.Server, error)
	trim  func() // see spicetify.Options.Trim; set before Start
	// tm is the -timing recorder; nil for none. Set before the engine opens.
	tm *timing.Recorder
	// direct is the direct Spotify connection; nil for none. The player chooser
	// uses it while its switch is on.
	direct *directLink

	mu  sync.Mutex
	srv *spicetify.Server
}

func newSpotifyLink(store *config.Store, logf func(string, ...any)) *spotifyLink {
	return &spotifyLink{store: store, logf: logf, ports: spotifyPorts, start: spicetify.Start}
}

func (l *spotifyLink) server() *spicetify.Server {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.srv
}

// Start opens the listener; a running link stays as it is.
func (l *spotifyLink) Start() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil {
		return nil
	}
	srv, err := l.start(spicetify.Options{
		Ports:     l.ports,
		TokenHash: func() string { return l.store.Get().SpicetifyTokenHash },
		SaveTokenHash: func(h string) error {
			_, err := l.store.Update(func(c *config.Config) { c.SpicetifyTokenHash = h })
			return err
		},
		Log:        l.serverLog,
		Now:        time.Now,
		CoverDir:   coverDir(),
		KeepCovers: func() bool { return !l.store.Get().NoPictureCache },
		Trim:       l.trim,
	})
	if err != nil {
		return err
	}
	l.srv = srv
	return nil
}

// serverLog passes on the server's rare events, except the two the app's own
// "link on" line and start error already say.
func (l *spotifyLink) serverLog(format string, args ...any) {
	if strings.HasPrefix(format, "spicetify: listening") || strings.HasPrefix(format, "spicetify: could not listen") {
		return
	}
	l.logf(format, args...)
}

// Stop closes the listener. The engine may still hold the extension's player
// for a moment; with its connection gone it reports nothing and the system
// session answers.
func (l *spotifyLink) Stop() {
	l.mu.Lock()
	srv := l.srv
	l.srv = nil
	l.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

func (l *spotifyLink) Running() bool { return l.server() != nil }

func (l *spotifyLink) Status() spicetify.Status {
	if srv := l.server(); srv != nil {
		return srv.Status()
	}
	return spicetify.Status{}
}

// Forget ends the pairing, running or not.
func (l *spotifyLink) Forget() error {
	if srv := l.server(); srv != nil {
		return srv.Forget()
	}
	_, err := l.store.Update(func(c *config.Config) { c.SpicetifyTokenHash = "" })
	return err
}

func (l *spotifyLink) Install() error                 { return spicetify.Install() }
func (l *spotifyLink) Remove() error                  { return spicetify.Remove() }
func (l *spotifyLink) Installed() (present, cur bool) { return spicetify.Installed() }
func (l *spotifyLink) Found() bool                    { _, ok := spicetify.ExtensionDir(); return ok }

// wrapPlayer is the player the engine reads: the Windows session alone, or
// with what the picked Spotify mode adds: the direct connection or the extension
// (while its link is running) in front of it, or the Spotify account connection
// behind it once there is one. acct may be nil.
func (l *spotifyLink) wrapPlayer(system media.Player, acct *spotifyAccount) media.Player {
	cfg := l.store.Get()
	var srv *spicetify.Server
	if cfg.SpicetifyOn() {
		srv = l.server()
	}
	var web *spicetify.Source
	if cfg.AccountOn() {
		web = acct.Source()
	}
	direct := l.direct != nil && cfg.DirectOn()
	if srv == nil && web == nil && !direct {
		return system
	}
	s := media.Sources{System: system}
	if direct {
		s.Direct, s.DirectConnected = l.direct.Player(), l.direct.Connected
	}
	if srv != nil {
		ext := srv.Player()
		s.Ext, s.ExtConnected = ext, ext.Connected
	}
	if web != nil {
		s.Web = web
		s.WebUsable = web.Connected
		s.WebFollowsAny = func() bool { return config.NormalFollow(l.store.Get().SpotifyFollow) == "any" }
		s.WebCover = acct.Cover
		s.OnLocalChange = acct.Nudge
	}
	p := media.NewChooserOf(s)
	media.LogSwitches(p, l.logf)
	return p
}

// newSystemPlayer opens the Windows media session. A variable so a test can
// stand in for it.
var newSystemPlayer = func(preferred string) (media.Player, error) {
	return smtc.New(preferred, art.Prepare)
}

// openPlayer is the engine's player: the Windows media session, with the
// extension in front of it while the link runs and the Spotify account
// connection behind it once there is one.
func openPlayer(preferred string, spot *spotifyLink, acct *spotifyAccount) (media.Player, error) {
	var p media.Player
	var err error
	if spot.tm != nil {
		p, err = smtc.NewTimed(preferred, art.Prepare, spot.tm)
	} else {
		p, err = newSystemPlayer(preferred)
	}
	if err != nil {
		return nil, err
	}
	return spot.wrapPlayer(p, acct), nil
}

// coverDir is the folder prepared playlist covers are kept in between runs,
// inside the companion's own folder; "" when there is no per-user folder.
func coverDir() string {
	p := config.DefaultPath()
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), "covers")
}

// migrateSpotifyMode gives a settings file from before the Spotify mode existed
// its mode, once: it works only while the mode is empty and saves the result. A
// stored login is looked for only when a Client ID is saved. If the save fails
// nothing else is done: an empty mode reads as Native and the next start tries
// again.
func migrateSpotifyMode(store *config.Store, signedIn func(clientID string) bool, logf func(string, ...any)) {
	c := store.Get()
	if c.SpotifyMode != "" {
		return
	}
	login := c.SpotifyClientID != "" && signedIn(c.SpotifyClientID)
	mode := config.MigrateMode(c, login)
	if _, err := store.Update(func(c *config.Config) {
		if c.SpotifyMode == "" {
			c.SpotifyMode = mode
		}
	}); err != nil {
		logf("main: could not save the Spotify mode: %v", err)
	}
}
