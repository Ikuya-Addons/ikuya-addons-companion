package media

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

var errLikeOtherTrack = fmt.Errorf("%w: the connection names another track than the app is playing", ErrUnsupported)

// merge shows the system session's playback with the extras of a Spotify
// connection.
type merge struct {
	system, web   Player
	onLocalChange func()

	changes chan struct{} // capacity 1
	quit    chan struct{}
	done    chan struct{}
	once    sync.Once
}

// NewMerge returns a player that shows the Spotify playback of system (what is
// playing, where, for how long) together with the extras of web (the track id,
// like, shuffle, repeat, volume, the library and the queue), for the "this PC"
// way of following. The extras are used only while web names the same title
// and artist as system; otherwise liked is false and CanLike is false.
// onLocalChange, when not nil, is called each time the system side changes; it
// must not block. Close stops the player's goroutine and closes neither side:
// their owners do.
func NewMerge(system, web Player, onLocalChange func()) Player {
	m := &merge{
		system: system, web: web, onLocalChange: onLocalChange,
		changes: make(chan struct{}, 1),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go m.forward()
	return m
}

func (m *merge) forward() {
	defer close(m.done)
	sys, web := m.system.Changes(), m.web.Changes()
	for {
		select {
		case <-m.quit:
			return
		case <-sys:
			if m.onLocalChange != nil {
				m.onLocalChange()
			}
		case <-web:
		}
		select {
		case m.changes <- struct{}{}:
		default:
		}
	}
}

// sameSong reports whether both sides name the same song, by the rule the
// chooser uses (sameTrack) on trimmed, case-folded text: the system session
// names every artist and never clips the title, the connection names the first
// artist and clips long titles with an ellipsis. An empty system title is never
// the same song, and an empty artist matches only another empty one.
func sameSong(sys, web protocol.State) bool {
	title := strings.ToLower(strings.TrimSpace(sys.Title))
	if title == "" {
		return false
	}
	sa := strings.ToLower(strings.TrimSpace(sys.Artist))
	wa := strings.ToLower(strings.TrimSpace(web.Artist))
	if (sa == "") != (wa == "") {
		return false
	}
	return sameTrack(
		protocol.State{Title: title, Artist: sa},
		protocol.State{Title: strings.ToLower(strings.TrimSpace(web.Title)), Artist: wa},
	)
}

// mergeState is the system session's state with the connection's extras added.
// While the two name the same song, the track id, liked, shuffle, repeat,
// volume, the other artists and every capability the connection reports come
// from web. While they differ the track-bound extras are dropped (no track id,
// not liked, no like) and the capabilities that do not depend on the current
// track (search, start a track, volume, queue) are kept. The revisions of the
// queue, the library and the search results always come from web, which
// answers for them.
func mergeState(sys, web protocol.State) protocol.State {
	out := sys
	out.QueueRev, out.LibraryRev, out.SearchRev = web.QueueRev, web.LibraryRev, web.SearchRev
	out.CanPlayTrack, out.CanVolume, out.CanQueueEdit = web.CanPlayTrack, web.CanVolume, web.CanQueueEdit
	out.CanSearch = web.CanSearch
	out.TrackID, out.Liked, out.CanLike, out.CoArtists = "", false, false, ""
	out.Volume = web.Volume
	if !sameSong(sys, web) {
		return out
	}
	out.TrackID, out.Liked, out.CanLike = web.TrackID, web.Liked, web.CanLike
	out.CoArtists = web.CoArtists
	out.Shuffle, out.Repeat = web.Shuffle, web.Repeat
	out.CanShuffle, out.CanRepeat = web.CanShuffle, web.CanRepeat
	return out
}

func (m *merge) State(now time.Time) protocol.State {
	return mergeState(m.system.State(now), m.web.State(now))
}

func (m *merge) Cover() ([]byte, uint64)                     { return m.system.Cover() }
func (m *merge) Queue() ([]protocol.QueueTrack, uint8)       { return m.web.Queue() }
func (m *merge) List(req protocol.ListRequest) protocol.List { return m.web.List(req) }
func (m *merge) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	return m.web.Covers(req)
}

// SongCovers is the connection's answer: the system session has no library.
func (m *merge) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	return AskSongCovers(m.web, req, held)
}

// RowCovers is the connection's answer: the system session has no library.
func (m *merge) RowCovers(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	return AskRowCovers(m.web, req, held)
}
func (m *merge) AppID() string            { return m.system.AppID() }
func (m *merge) Changes() <-chan struct{} { return m.changes }

// CanLyrics is false: the connection reads no lyrics.
func (m *merge) CanLyrics() bool { return false }

// Lyrics is refused: the connection reads no lyrics.
func (m *merge) Lyrics(string) ([]protocol.LyricLine, error) { return nil, errLyricsUnsupported }

// Do sends play, pause, next, previous and seek to the system session, which
// is local and instant, and everything else to web. A like is refused, without
// web seeing it, while the two name different tracks.
func (m *merge) Do(c protocol.Command) error {
	switch c.ID {
	case protocol.CmdPlay, protocol.CmdPause, protocol.CmdNext, protocol.CmdPrev, protocol.CmdSeek:
		return m.system.Do(c)
	case protocol.CmdLike:
		now := time.Now()
		if !sameSong(m.system.State(now), m.web.State(now)) {
			return errLikeOtherTrack
		}
	}
	return m.web.Do(c)
}

// Close stops the goroutine. It closes neither side. Safe twice.
func (m *merge) Close() error {
	m.once.Do(func() { close(m.quit) })
	<-m.done
	return nil
}
