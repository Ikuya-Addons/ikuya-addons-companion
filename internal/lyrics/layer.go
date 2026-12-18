package lyrics

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

const (
	// keepTracks is how many tracks' results are kept: the current one and the
	// eight before it, so skipping back does not fetch again.
	keepTracks = 9
	// retryAfter is how long after a failed attempt (as opposed to an answer of
	// "no lyrics") an ask starts a new one.
	retryAfter = 10 * time.Second
)

// Options are the layer's collaborators.
type Options struct {
	// Online reports whether the user allows looking lyrics up on the internet.
	// It is read whenever it matters, so a change needs no restart. Nil is off.
	Online func() bool
	// Web looks lyrics up on the internet. Nil uses a Client for DefaultBaseURL,
	// which the layer closes with itself.
	Web Web
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Trace, when set, gets one line per attempt: the source, how it ended and
	// how long it took. Never the words.
	Trace func(string, ...any)
}

// fetch status of one track's lyrics.
const (
	idle byte = iota
	fetching
	done
)

// entry is what is known of one track's lyrics.
type entry struct {
	key      string
	status   byte
	lines    []protocol.LyricLine // stored once, never modified; empty with done = no lyrics
	final    bool                 // done and not worth asking again
	failedAt time.Time            // when a non-final attempt ended
}

// who is the track the lyrics are for, as the lookups need it.
type who struct {
	trackID              string
	title, artist, album string
	durationMs           uint32
	spotify, online      bool // the sources to use
}

// Layer wraps a media.Player: its state carries the lyrics revision and its
// list answers ListLyrics. Everything else is the wrapped player's.
type Layer struct {
	inner media.Player
	spot  media.LyricsSource // nil when the wrapped player cannot read lyrics
	o     Options
	web   Web
	own   interface{ Close() } // the web client the layer made, if it did

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	curKey string   // key of the current track while a source is available
	seen   seen     // what curKey was made from, to tell a change without making a key
	curRev uint8    // 0 while none is
	cur    *entry   // nil while none is
	cache  []*entry // most recently used first
	who    who      // the current track, for a fetch
}

// Wrap returns inner with lyrics. Close closes inner.
func Wrap(inner media.Player, o Options) *Layer {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Online == nil {
		o.Online = func() bool { return false }
	}
	l := &Layer{inner: inner, o: o, web: o.Web}
	l.spot, _ = inner.(media.LyricsSource)
	if l.web == nil {
		c := NewClient(DefaultBaseURL)
		l.web, l.own = c, c
	}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	return l
}

// lastRev is the last revision handed out by any layer. It outlives a layer, so
// a player that is opened again never reuses a number for another track.
var (
	revMu   sync.Mutex
	lastRev uint8
)

// nextRev returns the next revision, 1..255, never 0.
func nextRev() uint8 {
	revMu.Lock()
	defer revMu.Unlock()
	lastRev = lastRev%255 + 1
	return lastRev
}

// seen is what the current track's key was made from.
type seen struct {
	spot, online                  bool
	trackID, title, artist, album string
}

// identity names the track a state describes: its Spotify id, else its text.
func identity(st protocol.State) string {
	if st.TrackID != "" {
		return "id:" + st.TrackID
	}
	return "tx:" + st.Title + "\x00" + st.Artist + "\x00" + st.Album
}

// refresh reads the wrapped player's state and brings the current track up to
// date. It returns the state and the lyrics revision (0 for no source).
func (l *Layer) refresh(now time.Time) (protocol.State, uint8) {
	st := l.inner.State(now)
	named := st.Title != ""
	spot := named && l.spot != nil && l.spot.CanLyrics()
	online := named && l.o.Online()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !spot && !online {
		l.cur, l.curKey, l.curRev = nil, "", 0
		return st, 0
	}
	// This runs on every state read: the usual case, nothing changed, is told
	// from the parts and makes no key.
	got := seen{spot: spot, online: online, trackID: st.TrackID}
	if st.TrackID == "" {
		got.title, got.artist, got.album = st.Title, st.Artist, st.Album
	}
	if l.cur != nil && got == l.seen {
		return st, l.curRev
	}
	// The sources in use are part of the key: a track whose lyrics were looked
	// for with one set of sources is looked for again when the set changes.
	key := strconv.FormatBool(spot) + strconv.FormatBool(online) + identity(st)
	l.seen = got
	l.curKey, l.curRev = key, nextRev()
	l.cur = l.lookup(key)
	l.who = who{
		trackID: st.TrackID, title: st.Title, artist: st.Artist, album: st.Album,
		durationMs: st.DurationMs, spotify: spot && st.TrackID != "", online: online,
	}
	return st, l.curRev
}

// lookup returns the entry for key, making it (and dropping the oldest) when
// there is none, and moves it to the front. Callers hold mu.
func (l *Layer) lookup(key string) *entry {
	for i, e := range l.cache {
		if e.key == key {
			copy(l.cache[1:i+1], l.cache[:i])
			l.cache[0] = e
			return e
		}
	}
	e := &entry{key: key}
	l.cache = append([]*entry{e}, l.cache...)
	if len(l.cache) > keepTracks {
		clear(l.cache[keepTracks:])
		l.cache = l.cache[:keepTracks]
	}
	return e
}

// State is the wrapped player's state with LyricsRev filled in.
func (l *Layer) State(now time.Time) protocol.State {
	st, rev := l.refresh(now)
	st.LyricsRev = rev
	return st
}

// List answers a ListLyrics request at once, from memory; any other kind goes
// to the wrapped player.
func (l *Layer) List(req protocol.ListRequest) protocol.List {
	if req.Kind != protocol.ListLyrics {
		return l.inner.List(req)
	}
	_, rev := l.refresh(l.o.Now())
	ans := protocol.List{Kind: protocol.ListLyrics, Rev: rev, Item: req.Item, Offset: req.Offset}
	switch {
	case rev == 0:
		ans.Status = protocol.ListNone
		return ans
	case req.Rev != rev:
		ans.Status = protocol.ListStale
		return ans
	}
	now := l.o.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.cur
	if e == nil || l.curRev != rev {
		// The track changed between the refresh above and here.
		ans.Status = protocol.ListStale
		return ans
	}
	if e.status == idle || (e.status == done && !e.final && now.Sub(e.failedAt) >= retryAfter) {
		l.startLocked(e)
	}
	switch {
	case e.status != done:
		ans.Status = protocol.ListLoading
		return ans
	case len(e.lines) == 0:
		ans.Status = protocol.ListOK
		return ans
	case int(req.Offset) >= len(e.lines):
		ans.Status, ans.Total = protocol.ListFailed, uint16(len(e.lines))
		return ans
	}
	ans.Status, ans.Total = protocol.ListOK, uint16(len(e.lines))
	ans.Lines = e.lines[req.Offset:min(int(req.Offset)+protocol.MaxLyricRows, len(e.lines))]
	return ans
}

// startLocked begins the fetch for e, the current track, unless the layer is
// closed. Callers hold mu.
func (l *Layer) startLocked(e *entry) {
	if l.closed {
		return
	}
	e.status = fetching
	w := l.who
	l.wg.Add(1)
	go l.run(e, w)
}

// errFailed reports whether err says an attempt went wrong, as opposed to
// ending in an answer (lyrics, or "this song has none").
func errFailed(err error) bool { return err != nil && !errors.Is(err, media.ErrNoLyrics) }

// run fetches the lyrics of one track and stores the outcome.
func (l *Layer) run(e *entry, w who) {
	defer l.wg.Done()
	var lines []protocol.LyricLine
	failed := false
	if w.spotify {
		var err error
		lines, err = l.attempt("spotify", func() ([]protocol.LyricLine, error) { return l.askSpotify(w.trackID) })
		failed = failed || (lines == nil && errFailed(err))
	}
	// The setting is read again here: it may have been turned off while the
	// extension was being asked, and nothing goes to the site once it is off.
	if lines == nil && w.online && l.o.Online() && l.ctx.Err() == nil {
		var err error
		lines, err = l.attempt("lrclib", func() ([]protocol.LyricLine, error) {
			return l.web.Lookup(l.ctx, Query{
				Artist: w.artist, Title: w.title, Album: w.album,
				DurationSec: int((w.durationMs + 500) / 1000),
			})
		})
		failed = failed || (lines == nil && errFailed(err))
	}
	now := l.o.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	e.status = done
	e.lines = lines
	e.final = lines != nil || !failed
	if !e.final {
		e.failedAt = now
	}
	if l.ctx.Err() != nil {
		// Closed part way: nothing was learnt about the song.
		e.status, e.lines, e.final = idle, nil, false
	}
}

// attempt runs one source and returns its cleaned lines (nil for none) and
// its error, reporting the outcome to Trace.
func (l *Layer) attempt(source string, ask func() ([]protocol.LyricLine, error)) ([]protocol.LyricLine, error) {
	start := time.Now()
	raw, err := ask()
	lines := Clean(raw)
	if l.o.Trace != nil {
		outcome := "ok"
		switch {
		case lines != nil:
		case err == nil || errors.Is(err, media.ErrNoLyrics):
			outcome = "none"
		default:
			outcome = "failed"
		}
		l.o.Trace("lyrics: %s %s in %d ms", source, outcome, time.Since(start).Milliseconds())
	}
	return lines, err
}

// askSpotify asks the extension on a goroutine of its own, so that closing
// the layer does not wait for an extension that is slow to answer; that
// goroutine ends when the extension answers or gives up.
func (l *Layer) askSpotify(trackID string) ([]protocol.LyricLine, error) {
	type result struct {
		lines []protocol.LyricLine
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		lines, err := l.spot.Lyrics(trackID)
		ch <- result{lines, err}
	}()
	select {
	case r := <-ch:
		return r.lines, r.err
	case <-l.ctx.Done():
		return nil, l.ctx.Err()
	}
}

func (l *Layer) Cover() ([]byte, uint64)                            { return l.inner.Cover() }
func (l *Layer) Queue() ([]protocol.QueueTrack, uint8)              { return l.inner.Queue() }
func (l *Layer) Covers(r protocol.ListRequest) protocol.CoverAnswer { return l.inner.Covers(r) }
func (l *Layer) AppID() string                                      { return l.inner.AppID() }
func (l *Layer) Changes() <-chan struct{}                           { return l.inner.Changes() }
func (l *Layer) Do(c protocol.Command) error                        { return l.inner.Do(c) }

// SongCovers is the wrapped player's answer, or ListNone when it has none.
func (l *Layer) SongCovers(r protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	return media.AskSongCovers(l.inner, r, held)
}

// RowCovers is the wrapped player's answer, or ListNone when it has none.
func (l *Layer) RowCovers(r protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	return media.AskRowCovers(l.inner, r, held)
}

// Close stops the fetches in flight and closes the wrapped player. Safe twice.
func (l *Layer) Close() error {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	l.wg.Wait()
	if l.own != nil {
		l.own.Close()
	}
	return l.inner.Close()
}

var _ media.Player = (*Layer)(nil)
