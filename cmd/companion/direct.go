package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spotifydirect"
)

// directLink is the direct Spotify connection for the app and the player
// chooser: the link that starts Spotify, the source its extension feeds, and
// the means to tell whether any music is playing.
type directLink struct {
	link *spotifydirect.Link
	src  *spicetify.Source

	// launcher and exe start Spotify plainly (StartPlain); tests replace them.
	launcher spotifydirect.Launcher
	exe      func() (string, bool)

	mu        sync.Mutex
	probe     media.Player // the Windows session, opened on first use
	probeNext time.Time    // not opened again before this
	closed    bool
}

func newDirectLink(logf func(string, ...any)) *directLink {
	src := spicetify.NewSource(time.Now, logf)
	launcher := spotifydirect.SystemLauncher()
	return &directLink{
		src:      src,
		launcher: launcher,
		exe:      spotifydirect.SpotifyExe,
		link: spotifydirect.NewLink(spotifydirect.LinkOptions{
			Launcher: launcher,
			Exe:      spotifydirect.SpotifyExe,
			Source:   src,
			Scripts:  spotifydirect.Scripts(),
			Logf:     logf,
			Now:      time.Now,
		}),
	}
}

func (d *directLink) Enable()                        { d.link.Enable() }
func (d *directLink) Disable()                       { d.link.Disable() }
func (d *directLink) Open(ctx context.Context) error { return d.link.Open(ctx) }
func (d *directLink) State() (string, string)        { return d.link.State() }
func (d *directLink) Stray() bool                    { return d.link.Stray() }

// Close closes Spotify. Open works again after Enable.
func (d *directLink) Close() error { return d.link.Close() }

// shutdownWait bounds how long Shutdown waits for the source's own work.
const shutdownWait = 2 * time.Second

// Shutdown ends the link for good, which closes Spotify, and then the source's
// own work, for at most a moment. Nothing can start Spotify afterwards.
func (d *directLink) Shutdown() {
	_ = d.link.Shutdown()
	done := make(chan struct{})
	go func() { _ = d.src.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(shutdownWait):
	}
	d.mu.Lock()
	d.closed = true
	p := d.probe
	d.probe = nil
	d.mu.Unlock()
	if p != nil {
		_ = p.Close()
	}
}

// Connected says the extension in Spotify is talking.
func (d *directLink) Connected() bool {
	state, _ := d.link.State()
	return state == "connected"
}

// Player is the source the chooser tries first.
func (d *directLink) Player() media.Player { return d.src }

// probeRetry is how long a failed open of the media session rests.
const probeRetry = time.Minute

// session is the Windows media session used to see whether anything plays, or
// nil. It is opened on first use; a failure is not retried for a minute.
func (d *directLink) session() media.Player {
	now := time.Now()
	d.mu.Lock()
	if d.closed || now.Before(d.probeNext) {
		d.mu.Unlock()
		return nil
	}
	if d.probe != nil {
		p := d.probe
		d.mu.Unlock()
		return p
	}
	d.probeNext = now.Add(probeRetry)
	d.mu.Unlock()
	p, err := newSystemPlayer("")
	if err != nil {
		return nil
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		_ = p.Close()
		return nil
	}
	d.probe = p
	d.probeNext = time.Time{}
	d.mu.Unlock()
	return p
}

// Playing reports whether music is playing: the direct connection's Spotify, or
// the Windows media session, which is Spotify's own while it has one and
// otherwise whichever app is playing. It may open the media session on first
// use, so it is called from workers only.
func (d *directLink) Playing() bool {
	now := time.Now()
	if d.src.State(now).Playing {
		return true
	}
	p := d.session()
	return p != nil && p.State(now).Playing
}

// plainStartWait bounds how long StartPlain waits for the closed Spotify to exit.
const plainStartWait = 5 * time.Second

// errNoSpotify is what StartPlain returns when the Spotify app is not found.
var errNoSpotify = errors.New("the Spotify app was not found")

// StartPlain starts the player's Spotify app the ordinary way: its full path,
// no arguments, no pipes, attached to nothing and not waited for. It may block,
// so it is called from a worker.
func (d *directLink) StartPlain() error {
	exe, ok := d.exe()
	if !ok {
		return errNoSpotify
	}
	// Close does not wait for the Spotify it closed to exit; started too early, the
	// new one could hand over to the dying one and show no window. Wait, for a few
	// seconds at most, for that one process, which the link itself started.
	d.link.WaitGone(plainStartWait)
	return d.launcher.StartPlain(exe)
}
