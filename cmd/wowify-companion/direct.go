package main

import (
	"context"
	"sync"
	"time"

	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/spicetify"
	"github.com/wowify/wowify/companion/internal/spotifydirect"
)

// directLink is the direct Spotify connection for the app and the player
// chooser: the link that starts Spotify, the source its extension feeds, and
// the means to tell whether any music is playing.
type directLink struct {
	link *spotifydirect.Link
	src  *spicetify.Source

	mu     sync.Mutex
	probe  media.Player // the Windows session, opened on first use
	closed bool
}

func newDirectLink(logf func(string, ...any)) *directLink {
	src := spicetify.NewSource(time.Now, logf)
	return &directLink{
		src: src,
		link: spotifydirect.NewLink(spotifydirect.LinkOptions{
			Launcher: spotifydirect.SystemLauncher(),
			Exe:      spotifydirect.SpotifyExe,
			Source:   src,
			Scripts:  spotifydirect.Scripts(),
			Logf:     logf,
			Now:      time.Now,
		}),
	}
}

func (d *directLink) Open(ctx context.Context) error { return d.link.Open(ctx) }
func (d *directLink) State() (string, string)        { return d.link.State() }
func (d *directLink) Stray() bool                    { return d.link.Stray() }

// Close closes Spotify and releases what the link held.
func (d *directLink) Close() error { return d.link.Close() }

// Shutdown ends the link and then the source's own work. The link may be opened
// again until this is called.
func (d *directLink) Shutdown() {
	_ = d.link.Close()
	_ = d.src.Close()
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

// Playing reports whether the direct connection or the Windows media session's
// Spotify is playing. It may open the media session on first use, so it is
// called from workers only.
func (d *directLink) Playing() bool {
	now := time.Now()
	if d.src.State(now).Playing {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false
	}
	if d.probe == nil {
		p, err := newSystemPlayer("")
		if err != nil {
			return false
		}
		d.probe = p
	}
	return d.probe.State(now).Playing
}
