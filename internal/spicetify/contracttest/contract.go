// Package contracttest holds the cases every source of "what is playing on
// Spotify" must pass, whether it is fed by the browser extension or by the Web
// API poller, so players on either route can share a session.
//
// It is a test helper: only _test.go files import it. A backend's test hands Run
// a constructor; Run then puts songs "on air" through the backend and holds the
// resulting media.Player to the same expectations.
package contracttest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// Track is what the backend under test reports as playing.
type Track struct {
	ID         string // the 22-character Spotify id, "" for a song without one
	Title      string
	Artist     string
	DurationMs int64
	PositionMs int64
	Playing    bool
}

// Reported says whether st is how the player must show tr: same song, same
// play state, and a position at or after the one given while it plays (time
// has passed), exactly the one given (within the duration) while paused.
func (tr Track) Reported(st protocol.State) bool {
	if st.Title != tr.Title || st.Artist != tr.Artist || st.TrackID != tr.ID || st.Playing != tr.Playing {
		return false
	}
	want := uint32(min(tr.PositionMs, tr.DurationMs))
	if tr.Playing {
		return st.PositionMs >= want
	}
	return st.PositionMs == want
}

const (
	idA = "4uLU6hMCjMI75M1A2tKUQC"
	idB = "11dFghVXANMlKmJXsNCbNl"
)

func song(id string) Track {
	return Track{ID: id, Title: "Contract Song", Artist: "Contract Band", DurationMs: 200000, PositionMs: 12000, Playing: true}
}

// Run holds the player newSource makes to the contract. newSource returns the
// player and a function that puts a Track on air through the backend; that
// function returns only once the player reports it, and fails the test if that
// takes more than two seconds. The player must be fed by the backend alone and
// read the real clock.
func Run(t *testing.T, newSource func(t *testing.T) (src media.Player, play func(Track))) {
	t.Helper()
	cases := []struct {
		name string
		run  func(t *testing.T, p media.Player, play func(Track))
	}{
		{"reports the track id, title, artist and duration", reportsTrack},
		{"position is milliseconds and extrapolates while playing", positionExtrapolates},
		{"position past the duration is clamped", positionClamped},
		{"playing a track by id", playTrack},
		{"queueing a track by id", queueTrack},
		{"a track without an id", trackWithoutID},
		{"can play a track", canPlayTrack},
		{"pause then paused", pauseThenPaused},
		{"seek", seek},
		{"like then liked", likeThenLiked},
		{"an unsupported command wraps ErrUnsupported", unsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, play := newSource(t)
			c.run(t, p, play)
		})
	}
}

func reportsTrack(t *testing.T, p media.Player, play func(Track)) {
	tr := song(idA)
	play(tr)
	st := p.State(time.Now())
	if st.TrackID != idA {
		t.Errorf("TrackID = %q, want %q", st.TrackID, idA)
	}
	if st.Title != tr.Title || st.Artist != tr.Artist {
		t.Errorf("title/artist = %q/%q, want %q/%q", st.Title, st.Artist, tr.Title, tr.Artist)
	}
	if int64(st.DurationMs) != tr.DurationMs {
		t.Errorf("DurationMs = %d, want %d", st.DurationMs, tr.DurationMs)
	}
	if !st.Playing {
		t.Error("Playing = false for a playing track")
	}
}

func positionExtrapolates(t *testing.T, p media.Player, play func(Track)) {
	tr := song(idA)
	tr.PositionMs = 30000
	play(tr)
	now := time.Now()
	st := p.State(now)
	if st.PositionMs < 30000 || st.PositionMs > 40000 {
		t.Fatalf("PositionMs = %d just after a report of 30000", st.PositionMs)
	}
	later := p.State(now.Add(5 * time.Second))
	if got := later.PositionMs - st.PositionMs; got != 5000 {
		t.Errorf("position advanced %d ms in five seconds, want 5000 (%d then %d)", got, st.PositionMs, later.PositionMs)
	}
}

func positionClamped(t *testing.T, p media.Player, play func(Track)) {
	tr := song(idA)
	tr.DurationMs, tr.PositionMs = 100000, 150000
	play(tr)
	for _, ahead := range []time.Duration{0, 10 * time.Second} {
		if got := p.State(time.Now().Add(ahead)).PositionMs; got != 100000 {
			t.Errorf("PositionMs = %d (%v ahead), want the duration 100000", got, ahead)
		}
	}
}

func playTrack(t *testing.T, p media.Player, play func(Track)) {
	play(song(idA))
	if err := p.Do(protocol.Command{ID: protocol.CmdPlayTrack, TrackID: idB, PositionMs: 61000}); err != nil {
		t.Errorf("play a valid id: %v", err)
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdPlayTrack, TrackID: idB[:21], PositionMs: 0}); err == nil {
		t.Error("a 21-character id was accepted")
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdPlayTrack, TrackID: idB[:21] + "!"}); err == nil {
		t.Error("a 22-character id with a bad character was accepted")
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdPlayTrack, TrackID: idB + "x"}); err == nil {
		t.Error("a 23-character id was accepted")
	}
}

func queueTrack(t *testing.T, p media.Player, play func(Track)) {
	play(song(idA))
	if err := p.Do(protocol.Command{ID: protocol.CmdQueueTrack, TrackID: idB}); err != nil {
		t.Errorf("queue a valid id: %v", err)
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdQueueTrack, TrackID: strings.Repeat("a", 21)}); err == nil {
		t.Error("a 21-character id was queued")
	}
}

func trackWithoutID(t *testing.T, p media.Player, play func(Track)) {
	play(song(idA))
	before := p.State(time.Now()).CanPlayTrack
	play(song(""))
	st := p.State(time.Now())
	if st.TrackID != "" {
		t.Errorf("TrackID = %q for a song without an id", st.TrackID)
	}
	if st.CanPlayTrack != before {
		t.Errorf("CanPlayTrack went from %v to %v when the song had no id", before, st.CanPlayTrack)
	}
}

func canPlayTrack(t *testing.T, p media.Player, play func(Track)) {
	play(song(idA))
	if !p.State(time.Now()).CanPlayTrack {
		t.Error("CanPlayTrack = false")
	}
}

func pauseThenPaused(t *testing.T, p media.Player, play func(Track)) {
	tr := song(idA)
	play(tr)
	if err := p.Do(protocol.Command{ID: protocol.CmdPause}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	tr.Playing, tr.PositionMs = false, 15000
	play(tr)
	now := time.Now()
	st := p.State(now)
	if st.Playing {
		t.Error("Playing = true after the backend reported a pause")
	}
	if st.PositionMs != 15000 {
		t.Errorf("PositionMs = %d, want 15000", st.PositionMs)
	}
	if later := p.State(now.Add(5 * time.Second)).PositionMs; later != st.PositionMs {
		t.Errorf("a paused position advanced from %d to %d", st.PositionMs, later)
	}
}

func seek(t *testing.T, p media.Player, play func(Track)) {
	play(song(idA))
	if err := p.Do(protocol.Command{ID: protocol.CmdSeek, Arg: 30000}); err != nil {
		t.Errorf("seek to 30000 ms: %v", err)
	}
}

func likeThenLiked(t *testing.T, p media.Player, play func(Track)) {
	tr := song(idA)
	play(tr)
	if p.State(time.Now()).Liked {
		t.Fatal("a fresh song is already liked")
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}); err != nil {
		t.Fatalf("like: %v", err)
	}
	// The backend reports the same song again, as it does on its next
	// poll; the like must not be undone by that report.
	play(tr)
	if !p.State(time.Now()).Liked {
		t.Error("the state does not report the song as liked")
	}
}

func unsupported(t *testing.T, p media.Player, play func(Track)) {
	play(song(idA))
	err := p.Do(protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpClear, QueueRev: 1})
	if !errors.Is(err, media.ErrUnsupported) {
		t.Errorf("editing the queue: %v, want a wrapped media.ErrUnsupported", err)
	}
}
