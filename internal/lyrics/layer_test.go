package lyrics

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// fakePlayer is a media.Player with a settable state. It reads lyrics too
// when spot is set.
type fakePlayer struct {
	mu     sync.Mutex
	st     protocol.State
	did    []protocol.Command
	closed int
	ch     chan struct{}
}

func newPlayer() *fakePlayer { return &fakePlayer{ch: make(chan struct{}, 1)} }

func (p *fakePlayer) set(f func(*protocol.State)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(&p.st)
}
func (p *fakePlayer) State(time.Time) protocol.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st
}
func (p *fakePlayer) Cover() ([]byte, uint64)               { return []byte{1}, 7 }
func (p *fakePlayer) Queue() ([]protocol.QueueTrack, uint8) { return nil, 3 }
func (p *fakePlayer) List(r protocol.ListRequest) protocol.List {
	return protocol.List{Kind: r.Kind, Status: protocol.ListNone, Rev: 99}
}
func (p *fakePlayer) Covers(r protocol.ListRequest) protocol.CoverAnswer {
	return protocol.CoverAnswer{Rev: 5, Offset: r.Offset}
}
func (p *fakePlayer) AppID() string            { return "fake" }
func (p *fakePlayer) Changes() <-chan struct{} { return p.ch }
func (p *fakePlayer) Do(c protocol.Command) error {
	p.did = append(p.did, c)
	return nil
}
func (p *fakePlayer) Close() error { p.closed++; return nil }

// spotPlayer adds the extension's lyrics to fakePlayer.
type spotPlayer struct {
	*fakePlayer
	mu    sync.Mutex
	can   bool
	reply func(id string) ([]protocol.LyricLine, error)
	asked []string
}

func (s *spotPlayer) CanLyrics() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.can
}
func (s *spotPlayer) Lyrics(id string) ([]protocol.LyricLine, error) {
	s.mu.Lock()
	s.asked = append(s.asked, id)
	f := s.reply
	s.mu.Unlock()
	return f(id)
}
func (s *spotPlayer) askedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// fakeWeb answers lookups with reply, and records them.
type fakeWeb struct {
	mu      sync.Mutex
	reply   func(ctx context.Context, q Query) ([]protocol.LyricLine, error)
	queries []Query
}

func (w *fakeWeb) Lookup(ctx context.Context, q Query) ([]protocol.LyricLine, error) {
	w.mu.Lock()
	w.queries = append(w.queries, q)
	f := w.reply
	w.mu.Unlock()
	return f(ctx, q)
}
func (w *fakeWeb) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.queries)
}

func found(lines ...string) func(context.Context, Query) ([]protocol.LyricLine, error) {
	return func(context.Context, Query) ([]protocol.LyricLine, error) {
		var out []protocol.LyricLine
		for i, s := range lines {
			out = append(out, L(uint32(i*1000), s))
		}
		return out, nil
	}
}

func failing(err error) func(context.Context, Query) ([]protocol.LyricLine, error) {
	return func(context.Context, Query) ([]protocol.LyricLine, error) { return nil, err }
}

var errNet = errors.New("connection lost")

type rig struct {
	t      *testing.T
	p      *fakePlayer
	web    *fakeWeb
	l      *Layer
	online bool
	now    time.Time
	traced []string
	mu     sync.Mutex
}

func newRig(t *testing.T, inner func(*fakePlayer) media.Player) *rig {
	t.Helper()
	// Revisions are numbered across layers; each test starts the count afresh.
	revMu.Lock()
	lastRev = 0
	revMu.Unlock()
	r := &rig{t: t, p: newPlayer(), web: &fakeWeb{reply: found("la")}, now: time.Unix(1000, 0)}
	r.p.set(func(s *protocol.State) { s.Title, s.Artist, s.Album, s.DurationMs = "Song", "Band", "LP", 215400 })
	r.l = Wrap(inner(r.p), Options{
		Online: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.online },
		Web:    r.web,
		Now:    func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		Trace: func(f string, a ...any) {
			r.mu.Lock()
			r.traced = append(r.traced, fmt.Sprintf(f, a...))
			r.mu.Unlock()
		},
	})
	t.Cleanup(func() { _ = r.l.Close() })
	return r
}

func plainRig(t *testing.T) *rig {
	return newRig(t, func(p *fakePlayer) media.Player { return p })
}

func (r *rig) setOnline(on bool) { r.mu.Lock(); r.online = on; r.mu.Unlock() }
func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}
func (r *rig) rev() uint8 { return r.l.State(r.now).LyricsRev }
func (r *rig) ask(rev byte, offset uint16) protocol.List {
	return r.l.List(protocol.ListRequest{Kind: protocol.ListLyrics, Rev: rev, Offset: offset})
}

// answer asks until the answer is no longer "loading".
func (r *rig) answer(rev byte, offset uint16) protocol.List {
	r.t.Helper()
	for range 2000 {
		if a := r.ask(rev, offset); a.Status != protocol.ListLoading {
			return a
		}
		time.Sleep(time.Millisecond)
	}
	r.t.Fatal("still loading")
	return protocol.List{}
}

func TestNoSourceNoRevision(t *testing.T) {
	r := plainRig(t)
	if rev := r.rev(); rev != 0 {
		t.Fatalf("rev %d with online lyrics off", rev)
	}
	a := r.ask(1, 0)
	if a.Status != protocol.ListNone || a.Kind != protocol.ListLyrics || a.Rev != 0 {
		t.Fatalf("answer %+v", a)
	}
	if r.web.count() != 0 {
		t.Fatal("the lyrics site was asked while online lyrics is off")
	}
}

func TestRevisionRules(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	rev := r.rev()
	if rev != 1 || r.rev() != 1 {
		t.Fatalf("rev %d, then %d: want 1 and unchanged", rev, r.rev())
	}
	r.p.set(func(s *protocol.State) { s.PositionMs = 5000; s.Playing = true; s.Volume = 9 })
	if r.rev() != 1 {
		t.Fatal("playing along changed the revision")
	}
	r.p.set(func(s *protocol.State) { s.Title = "Other" })
	if r.rev() != 2 {
		t.Fatal("a new track kept the revision")
	}
	// Another track with the same title but another id is another track.
	r.p.set(func(s *protocol.State) { s.TrackID = "aaaaaaaaaaaaaaaaaaaaaa" })
	if r.rev() != 3 {
		t.Fatal("the id did not change the revision")
	}
	// With an id, a changed title (a clipped or localised one) is the same track.
	r.p.set(func(s *protocol.State) { s.Title = "Autre" })
	if r.rev() != 3 {
		t.Fatal("the same id changed the revision")
	}
	// No title, no revision, and the next track starts a new one.
	r.p.set(func(s *protocol.State) { s.Title = ""; s.TrackID = "" })
	if r.rev() != 0 {
		t.Fatal("an empty title has a revision")
	}
	r.p.set(func(s *protocol.State) { s.Title = "Other" })
	if got := r.rev(); got != 4 {
		t.Fatalf("after a gap: %d", got)
	}
	// Turning the setting off and on again is a new set of lyrics.
	r.setOnline(false)
	if r.rev() != 0 {
		t.Fatal("online off still has a revision")
	}
	r.setOnline(true)
	if got := r.rev(); got != 5 {
		t.Fatalf("back on: %d", got)
	}
}

func TestOnlineTurnedOffWhileSpotifyIsAskedSendsNothingToTheSite(t *testing.T) {
	r, sp := spotRig(t)
	r.setOnline(true)
	release := make(chan struct{})
	sp.reply = func(string) ([]protocol.LyricLine, error) {
		<-release
		return nil, media.ErrNoLyrics
	}
	rev := r.rev()
	r.ask(rev, 0)
	r.setOnline(false)
	close(release)
	r.l.wg.Wait()
	r.web.mu.Lock()
	asked := len(r.web.queries)
	r.web.mu.Unlock()
	if asked != 0 {
		t.Fatalf("the site was asked %d times after online lyrics was turned off", asked)
	}
}

func TestALayerOpenedAgainDoesNotReuseARevision(t *testing.T) {
	a := plainRig(t)
	a.setOnline(true)
	first := a.rev()
	b := Wrap(newPlayer(), Options{Online: func() bool { return true }, Web: &fakeWeb{}})
	t.Cleanup(func() { _ = b.Close() })
	p := b.inner.(*fakePlayer)
	p.set(func(s *protocol.State) { s.Title = "Other" })
	if got := b.State(time.Unix(1000, 0)).LyricsRev; got == 0 || got == first {
		t.Fatalf("second layer's revision %d, first layer's %d", got, first)
	}
}

func TestRevisionWrapsPastZero(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	seen := map[uint8]bool{}
	for i := range 600 {
		r.p.set(func(s *protocol.State) { s.Title = fmt.Sprint("t", i) })
		rev := r.rev()
		if rev == 0 {
			t.Fatalf("revision 0 at %d", i)
		}
		if i == 254 && rev != 255 || i == 255 && rev != 1 {
			t.Fatalf("track %d has revision %d", i, rev)
		}
		seen[rev] = true
	}
	if len(seen) != 255 {
		t.Fatalf("%d distinct revisions", len(seen))
	}
}

func TestNothingIsFetchedUntilAsked(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	for range 5 {
		r.rev()
	}
	time.Sleep(20 * time.Millisecond)
	if r.web.count() != 0 {
		t.Fatal("fetched without being asked")
	}
	rev := r.rev()
	if a := r.ask(rev, 0); a.Status != protocol.ListLoading && a.Status != protocol.ListOK {
		t.Fatalf("first ask %+v", a)
	}
	a := r.answer(rev, 0)
	if a.Status != protocol.ListOK || a.Total != 1 || len(a.Lines) != 1 || a.Lines[0].Text != "la" {
		t.Fatalf("answer %+v", a)
	}
	for range 5 {
		r.ask(rev, 0)
	}
	if r.web.count() != 1 {
		t.Fatalf("%d lookups for one track", r.web.count())
	}
	q := r.web.queries[0]
	if q.Artist != "Band" || q.Title != "Song" || q.Album != "LP" || q.DurationSec != 215 {
		t.Fatalf("query %+v", q)
	}
}

func TestListNeverBlocksOnTheNetwork(t *testing.T) {
	r := plainRig(t)
	release := make(chan struct{})
	r.web.reply = func(ctx context.Context, _ Query) ([]protocol.LyricLine, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, errNet
	}
	r.setOnline(true)
	rev := r.rev()
	done := make(chan protocol.List, 1)
	go func() { done <- r.ask(rev, 0) }()
	select {
	case a := <-done:
		if a.Status != protocol.ListLoading {
			t.Fatalf("answer %+v", a)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("List blocked")
	}
	for range 3 {
		if a := r.ask(rev, 0); a.Status != protocol.ListLoading {
			t.Fatalf("while fetching: %+v", a)
		}
	}
	close(release)
	if a := r.answer(rev, 0); a.Status != protocol.ListOK || a.Total != 0 {
		t.Fatalf("after a failure: %+v", a)
	}
}

func TestStaleAndPaging(t *testing.T) {
	r := plainRig(t)
	var texts []string
	for i := range 60 {
		texts = append(texts, fmt.Sprint("line ", i))
	}
	r.web.reply = found(texts...)
	r.setOnline(true)
	rev := r.rev()
	if a := r.ask(rev+1, 0); a.Status != protocol.ListStale || a.Rev != rev || len(a.Lines) != 0 {
		t.Fatalf("stale: %+v", a)
	}
	if a := r.ask(0, 0); a.Status != protocol.ListStale || a.Rev != rev {
		t.Fatalf("rev 0: %+v", a)
	}
	if r.web.count() != 0 {
		t.Fatal("a stale ask fetched")
	}
	a := r.answer(rev, 0)
	if a.Status != protocol.ListOK || a.Total != 60 || len(a.Lines) != protocol.MaxLyricRows || a.Lines[0].Text != "line 0" {
		t.Fatalf("first page %+v", a)
	}
	b := r.ask(rev, 48)
	if b.Status != protocol.ListOK || b.Offset != 48 || len(b.Lines) != 12 || b.Lines[11].Text != "line 59" {
		t.Fatalf("last page %+v", b)
	}
	if c := r.ask(rev, 60); c.Status != protocol.ListFailed || c.Total != 60 || c.Offset != 60 {
		t.Fatalf("beyond the lines: %+v", c)
	}
	if c := r.ask(rev, 1000); c.Status != protocol.ListFailed {
		t.Fatalf("far beyond: %+v", c)
	}
	// The kind, item and offset the game asked are echoed.
	if d := r.l.List(protocol.ListRequest{Kind: protocol.ListLyrics, Rev: rev, Item: 4, Offset: 24}); d.Item != 4 || d.Offset != 24 || d.Kind != protocol.ListLyrics {
		t.Fatalf("echo: %+v", d)
	}
}

func TestOtherListKindsAndCallsPassThrough(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	if a := r.l.List(protocol.ListRequest{Kind: protocol.ListIndex}); a.Rev != 99 {
		t.Fatalf("index list %+v", a)
	}
	if a := r.l.Covers(protocol.ListRequest{Offset: 4}); a.Rev != 5 || a.Offset != 4 {
		t.Fatalf("covers %+v", a)
	}
	if img, gen := r.l.Cover(); len(img) != 1 || gen != 7 {
		t.Fatal("cover")
	}
	if _, rev := r.l.Queue(); rev != 3 {
		t.Fatal("queue")
	}
	if r.l.AppID() != "fake" || r.l.Changes() != (<-chan struct{})(r.p.ch) {
		t.Fatal("app id or changes")
	}
	if err := r.l.Do(protocol.Command{ID: protocol.CmdNext}); err != nil || len(r.p.did) != 1 {
		t.Fatal("do")
	}
	if r.web.count() != 0 {
		t.Fatal("pass-through calls fetched")
	}
}

func TestOnlineLyricsFailuresAndNone(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	r.web.reply = failing(errNet)
	rev := r.rev()
	if a := r.answer(rev, 0); a.Status != protocol.ListOK || a.Total != 0 {
		t.Fatalf("failure: %+v", a)
	}
	// A failure is not final: asks within 10 s are answered from memory...
	r.advance(9 * time.Second)
	for range 3 {
		if a := r.ask(rev, 0); a.Status != protocol.ListOK || a.Total != 0 {
			t.Fatalf("within 10 s: %+v", a)
		}
	}
	if r.web.count() != 1 {
		t.Fatalf("%d lookups within 10 s", r.web.count())
	}
	// ...and an ask 10 s after it starts a new attempt.
	r.advance(time.Second)
	r.web.reply = found("now there are lyrics")
	if a := r.ask(rev, 0); a.Status != protocol.ListLoading {
		t.Fatalf("retry: %+v", a)
	}
	if a := r.answer(rev, 0); a.Status != protocol.ListOK || a.Total != 1 {
		t.Fatalf("after the retry: %+v", a)
	}
	if r.web.count() != 2 {
		t.Fatalf("%d lookups", r.web.count())
	}

	// "No lyrics" is final.
	r.p.set(func(s *protocol.State) { s.Title = "Silence" })
	r.web.reply = failing(fmt.Errorf("site: %w", media.ErrNoLyrics))
	rev = r.rev()
	if a := r.answer(rev, 0); a.Status != protocol.ListOK || a.Total != 0 {
		t.Fatalf("none: %+v", a)
	}
	r.advance(time.Hour)
	r.web.reply = found("late")
	if a := r.ask(rev, 0); a.Status != protocol.ListOK || a.Total != 0 {
		t.Fatalf("none is final: %+v", a)
	}
	if r.web.count() != 3 {
		t.Fatalf("%d lookups", r.web.count())
	}
}

func TestWebAnswerWithoutTextIsNone(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	r.web.reply = found("♪", "  ")
	if a := r.answer(r.rev(), 0); a.Status != protocol.ListOK || a.Total != 0 {
		t.Fatalf("%+v", a)
	}
	r.advance(time.Hour)
	r.ask(r.rev(), 0)
	if r.web.count() != 1 {
		t.Fatal("an answer with no text was asked again")
	}
}

func spotRig(t *testing.T) (*rig, *spotPlayer) {
	var sp *spotPlayer
	r := newRig(t, func(p *fakePlayer) media.Player {
		sp = &spotPlayer{fakePlayer: p, can: true, reply: func(string) ([]protocol.LyricLine, error) {
			return []protocol.LyricLine{L(1000, "from spotify")}, nil
		}}
		return sp
	})
	r.p.set(func(s *protocol.State) { s.TrackID = "aaaaaaaaaaaaaaaaaaaaaa" })
	return r, sp
}

func TestSpotifyFirst(t *testing.T) {
	r, sp := spotRig(t)
	r.setOnline(true)
	rev := r.rev()
	if rev == 0 {
		t.Fatal("no revision with the extension able to read lyrics")
	}
	a := r.answer(rev, 0)
	if a.Total != 1 || a.Lines[0].Text != "from spotify" || a.Lines[0].TimeMs != 1000 {
		t.Fatalf("%+v", a)
	}
	if !slices.Equal(sp.askedIDs(), []string{"aaaaaaaaaaaaaaaaaaaaaa"}) || r.web.count() != 0 {
		t.Fatalf("asked %v, web %d", sp.askedIDs(), r.web.count())
	}
}

func TestSpotifyAloneNeedsNoSetting(t *testing.T) {
	r, sp := spotRig(t) // online lyrics off
	rev := r.rev()
	if a := r.answer(rev, 0); a.Total != 1 {
		t.Fatalf("%+v", a)
	}
	if len(sp.askedIDs()) != 1 || r.web.count() != 0 {
		t.Fatal("sources")
	}
	// Without an extension that can read lyrics there is nothing to offer.
	sp.mu.Lock()
	sp.can = false
	sp.mu.Unlock()
	if r.rev() != 0 {
		t.Fatal("revision without a source")
	}
}

func TestSpotifyFallsBackToTheWebOnlyWhenAllowed(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
	}{{"no lyrics", media.ErrNoLyrics}, {"failed", errNet}, {"empty", nil}} {
		t.Run(c.name, func(t *testing.T) {
			r, sp := spotRig(t)
			sp.reply = func(string) ([]protocol.LyricLine, error) { return nil, c.err }
			rev := r.rev()
			if a := r.answer(rev, 0); a.Total != 0 || a.Status != protocol.ListOK {
				t.Fatalf("online off: %+v", a)
			}
			if r.web.count() != 0 {
				t.Fatal("the web was asked with online lyrics off")
			}
			// With the setting on the track is looked for again, on the web.
			r.setOnline(true)
			rev2 := r.rev()
			if rev2 == rev {
				t.Fatal("turning the setting on kept the revision")
			}
			if a := r.answer(rev2, 0); a.Total != 1 || a.Lines[0].Text != "la" {
				t.Fatalf("online on: %+v", a)
			}
			if r.web.count() != 1 {
				t.Fatalf("%d lookups", r.web.count())
			}
		})
	}
}

func TestSpotifyFailureThenWebNoneIsNotFinal(t *testing.T) {
	r, sp := spotRig(t)
	sp.reply = func(string) ([]protocol.LyricLine, error) { return nil, errNet }
	r.setOnline(true)
	r.web.reply = failing(media.ErrNoLyrics)
	rev := r.rev()
	if a := r.answer(rev, 0); a.Total != 0 {
		t.Fatalf("%+v", a)
	}
	r.advance(10 * time.Second)
	r.ask(rev, 0)
	r.answer(rev, 0)
	if len(sp.askedIDs()) != 2 {
		t.Fatalf("the extension was asked %d times, want 2", len(sp.askedIDs()))
	}
}

func TestWithoutATrackIdTheWebIsUsed(t *testing.T) {
	r, sp := spotRig(t)
	r.p.set(func(s *protocol.State) { s.TrackID = "" })
	r.setOnline(true)
	if a := r.answer(r.rev(), 0); a.Total != 1 || a.Lines[0].Text != "la" {
		t.Fatalf("%+v", a)
	}
	if len(sp.askedIDs()) != 0 {
		t.Fatal("the extension was asked without a track id")
	}
	// With the setting off and no id there is nothing to ask: final, no lyrics.
	r2, sp2 := spotRig(t)
	r2.p.set(func(s *protocol.State) { s.TrackID = "" })
	if a := r2.answer(r2.rev(), 0); a.Total != 0 || a.Status != protocol.ListOK {
		t.Fatalf("%+v", a)
	}
	if len(sp2.askedIDs()) != 0 || r2.web.count() != 0 {
		t.Fatal("asked")
	}
}

func TestResultsOfTheLastNineTracksAreKept(t *testing.T) {
	r := plainRig(t)
	r.setOnline(true)
	play := func(i int) {
		r.p.set(func(s *protocol.State) { s.Title = fmt.Sprint("t", i) })
		r.answer(r.rev(), 0)
	}
	for i := range 9 {
		play(i)
	}
	if r.web.count() != 9 {
		t.Fatalf("%d lookups", r.web.count())
	}
	// Back to the previous eight: no new lookups, though the revision moves on.
	prev := r.rev()
	for i := 7; i >= 0; i-- {
		r.p.set(func(s *protocol.State) { s.Title = fmt.Sprint("t", i) })
		rev := r.rev()
		if rev == prev {
			t.Fatal("going back kept the revision")
		}
		prev = rev
		if a := r.ask(rev, 0); a.Status != protocol.ListOK || a.Total != 1 {
			t.Fatalf("track %d: %+v", i, a)
		}
	}
	if r.web.count() != 9 {
		t.Fatalf("%d lookups after going back", r.web.count())
	}
	// Ten other tracks push the first one out.
	for i := 100; i < 109; i++ {
		play(i)
	}
	before := r.web.count()
	r.p.set(func(s *protocol.State) { s.Title = "t0" })
	r.answer(r.rev(), 0)
	if r.web.count() != before+1 {
		t.Fatal("an evicted track was not fetched again")
	}
	r.l.mu.Lock()
	n := len(r.l.cache)
	r.l.mu.Unlock()
	if n != 9 {
		t.Fatalf("%d entries kept", n)
	}
}

func TestCloseStopsAFetchAndClosesThePlayer(t *testing.T) {
	r := plainRig(t)
	started := make(chan struct{})
	r.web.reply = func(ctx context.Context, _ Query) ([]protocol.LyricLine, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r.setOnline(true)
	before := runtime.NumGoroutine()
	r.ask(r.rev(), 0)
	<-started
	done := make(chan struct{})
	go func() { _ = r.l.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for the fetch")
	}
	if r.p.closed != 1 {
		t.Fatalf("player closed %d times", r.p.closed)
	}
	_ = r.l.Close() // twice is safe
	if a := r.ask(1, 0); a.Status != protocol.ListLoading {
		t.Fatalf("after Close: %+v", a)
	}
	for range 200 {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("goroutines: %d before, %d now", before, runtime.NumGoroutine())
}

func TestCloseDoesNotWaitForASlowExtension(t *testing.T) {
	r, sp := spotRig(t)
	release := make(chan struct{})
	started := make(chan struct{})
	sp.reply = func(string) ([]protocol.LyricLine, error) {
		close(started)
		<-release
		return nil, errNet
	}
	r.ask(r.rev(), 0)
	<-started
	done := make(chan struct{})
	go func() { _ = r.l.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for the extension")
	}
	close(release)
}

func TestTraceNamesTheSourceAndNeverTheWords(t *testing.T) {
	r, sp := spotRig(t)
	sp.reply = func(string) ([]protocol.LyricLine, error) { return nil, media.ErrNoLyrics }
	r.web.reply = found("secret words")
	r.setOnline(true)
	r.answer(r.rev(), 0)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.traced) != 2 || !strings.HasPrefix(r.traced[0], "lyrics: spotify none in ") || !strings.HasPrefix(r.traced[1], "lyrics: lrclib ok in ") {
		t.Fatalf("trace %q", r.traced)
	}
	if strings.Contains(strings.Join(r.traced, " "), "secret") {
		t.Fatal("the words were traced")
	}
}

// coverPlayer adds song covers to fakePlayer.
type coverPlayer struct {
	*fakePlayer
	asked []protocol.ListRequest
}

func (c *coverPlayer) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	c.asked = append(c.asked, req)
	return protocol.SongCoverAnswer{Status: protocol.ListOK, Item: req.Item, Offset: req.Offset,
		Rows: []protocol.SongPicture{{Key: "k"}}}
}

func TestLayerForwardsSongCoversToThePlayerItWraps(t *testing.T) {
	req := protocol.ListRequest{Kind: protocol.ListSongCovers, Item: 4, Offset: 12}
	inner := &coverPlayer{fakePlayer: newPlayer()}
	l := Wrap(inner, Options{Web: &fakeWeb{}})
	t.Cleanup(func() { _ = l.Close() })
	if a := l.SongCovers(req, func(string) bool { return false }); a.Status != protocol.ListOK || len(a.Rows) != 1 || len(inner.asked) != 1 {
		t.Fatalf("answer %+v, asked %+v", a, inner.asked)
	}
	var _ media.SongCoverSource = l
}

func TestLayerAnswersNoneForAPlayerWithoutSongCovers(t *testing.T) {
	req := protocol.ListRequest{Kind: protocol.ListSearchSongCovers, Item: 4, Offset: 12}
	l := Wrap(newPlayer(), Options{Web: &fakeWeb{}})
	t.Cleanup(func() { _ = l.Close() })
	a := l.SongCovers(req, func(string) bool { return false })
	if a.Status != protocol.ListNone || a.Item != 4 || a.Offset != 12 || len(a.Rows) != 0 {
		t.Fatalf("answer %+v", a)
	}
}
