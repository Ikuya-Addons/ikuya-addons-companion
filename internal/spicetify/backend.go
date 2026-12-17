package spicetify

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// Backend answers the commands a Source sends, in the extension's vocabulary:
// "play", "pause", "next", "prev", "seek", "shuffle", "repeat", "like",
// "setVolume", "playTrack", "queueTrack", "queueEdit", "tracks", "cover",
// "search", "artist", "lyrics" and the commands that start a library list or a
// search result. Ask waits for the answer, at most timeout.
//
// A backend that cannot do something returns a Reply whose Err wraps
// media.ErrUnsupported (or media.ErrQueueChanged, media.ErrNoLyrics where they
// apply); an error return means the exchange itself failed. A backend value
// must be comparable (a pointer, usually): the Source tells backends apart by
// identity.
type Backend interface {
	Ask(name string, arg any, timeout time.Duration) (Reply, error)
}

// Reply is a backend's answer to one command.
type Reply struct {
	Err    error      // a refusal; wrap media.ErrUnsupported or media.ErrQueueChanged where they apply
	Tracks *TrackPage // for "tracks"
	Rows   []Row      // for "search" and "artist"
	// Ordered says Rows are already in Spotify's best-match order; false (the
	// default) leaves the ranking of a suggestion to the Source.
	Ordered bool
	Image   []byte      // for "cover"
	Lyrics  *LyricsData // for "lyrics"
}

// TrackPage is one page of the songs of a library row.
type TrackPage struct {
	Total  int // songs in the whole list
	Offset int // index of the first row; informational, the Source keeps the page it asked for
	Rows   []TrackRow
}

// TrackRow is one song of a TrackPage.
type TrackRow struct {
	Title, Artist string
	DurationMs    int64
	TrackID       string // the 22-character track id, "" for a row with none (a local file, an episode)
	CoverKey      string // the album picture's identity, 12 lowercase hex digits; "" when there is none
}

// Row is one library row or search result.
type Row struct {
	Kind      byte // protocol.Row*
	Name, Sub string
	Count     int
	URI       string // the Spotify address; never leaves the companion
	Art       bool   // a cover can be fetched for it
	CoverKey  string // the cover's identity, 12 lowercase hex digits; "" when there is none
}

// QueueRow is one upcoming song.
type QueueRow struct {
	Title, Artist string
	DurationMs    int64
	URI           string // the song's Spotify address, "" when unknown
}

// LyricsData is the lines of a lyrics reply.
type LyricsData struct {
	Lines []protocol.LyricLine
}

// PlayState is what the player reports, the exported twin of the extension's
// state message.
type PlayState struct {
	Playing                      bool
	Title, Artist, Album         string
	CoArtists                    string // the other artists, "" when there are none
	DurationMs, PositionMs       int64
	Shuffle                      bool
	Repeat                       byte // 0 off, 1 all, 2 one
	Liked                        bool
	CanSeek, CanLike, CanShuffle bool
	CanRepeat, CanQueue          bool
	CanPlayTrack                 bool
	CanVolume, CanQueueEdit      bool
	CanSearch, CanLyrics         bool
	HasVolume                    bool   // Volume is meaningful
	Volume                       byte   // Spotify's level, 0..100
	TrackID                      string // the playing track's 22-character id, "" when it has none
}

// asker is what a session talks to. The extension's websocket is one; any
// other Backend is wrapped in an extBackend.
type asker interface {
	ask(name string, arg any, timeout time.Duration) (ackResult, error)
}

// extBackend adapts a Backend to asker, once per Attach.
type extBackend struct{ b Backend }

func (e *extBackend) ask(name string, arg any, timeout time.Duration) (ackResult, error) {
	r, err := e.b.Ask(name, arg, timeout)
	if err != nil {
		return ackResult{}, err
	}
	return resultOf(r), nil
}

// wsBackend is the extension's websocket session.
type wsBackend struct {
	src  *Source
	sess *session
}

// ask sends one command on the session and waits for its answer, an ack or for
// a tracks command the page itself, within timeout end to end.
func (w *wsBackend) ask(name string, arg any, timeout time.Duration) (ackResult, error) {
	s, sess := w.src, w.sess
	id := s.nextID.Add(1)
	ch, err := sess.register(id)
	if err != nil {
		return ackResult{}, err
	}
	defer sess.forget(id)
	msg, err := json.Marshal(cmdMsg{Type: "cmd", ID: id, Name: name, Arg: arg})
	if err != nil {
		return ackResult{}, err
	}
	// The write has its own, longer deadline in the transport; running it
	// aside keeps this call within timeout whatever the peer does.
	wrote := make(chan error, 1)
	if !s.spawn(func() { wrote <- sess.conn.WriteText(string(msg)) }) {
		return ackResult{}, errClosed
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case err := <-wrote:
			if err != nil {
				return ackResult{}, fmt.Errorf("spicetify: send: %w", err)
			}
			wrote = nil
		case r := <-ch:
			return r, nil
		case <-timer.C:
			if wrote != nil {
				_ = sess.conn.Close() // the peer has stopped reading
				return ackResult{}, errors.New("spicetify: command not sent in time")
			}
			return ackResult{}, errors.New("spicetify: no answer from the extension in time")
		}
	}
}

// exchange sends one command on sess and waits for its answer, an ack or for
// a tracks command the page itself, within timeout end to end.
func (s *Source) exchange(sess *session, name string, arg any, timeout time.Duration) (ackResult, error) {
	return sess.backend.ask(name, arg, timeout)
}

// KeepCovers makes a Source made by NewSource keep the pictures it fetches in
// dir between runs, within the folder's limits, and clears out what is over
// them or too old once, in the background. "" keeps nothing. on, if not nil, is
// asked at each use whether pictures are kept right now. Call it before the
// first Attach.
func (s *Source) KeepCovers(dir string, on func() bool) {
	d := newDiskCovers(dir, s.now, s.logf)
	if d == nil {
		return
	}
	d.on = on
	s.mu.Lock()
	s.disk = d
	s.mu.Unlock()
	s.spawn(d.Prune)
}

// NewSource returns a Source that is fed by Attach and the Push methods rather
// than by a Server. It runs its background work on goroutines of its own; Close
// stops accepting new work and waits for what is running, which can take as
// long as the longest Ask timeout. logf, if not nil, gets
// the rare events (a library that changed).
func NewSource(now func() time.Time, logf func(string, ...any)) *Source {
	var (
		mu     sync.Mutex
		closed bool
		wg     sync.WaitGroup
	)
	s := newSource(now, func(f func()) bool {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return false
		}
		wg.Go(f)
		return true
	})
	s.logf = logf
	s.closer = func() {
		mu.Lock()
		closed = true
		mu.Unlock()
		wg.Wait()
	}
	return s
}

// sameBackend reports whether a and b are the same backend. A backend of a
// type that cannot be compared is never the same as anything.
func sameBackend(a, b Backend) bool {
	if a == nil || b == nil {
		return false
	}
	// Value.Comparable looks inside interface fields; Type.Comparable does not.
	if !reflect.ValueOf(a).Comparable() || !reflect.ValueOf(b).Comparable() {
		return false
	}
	return a == b
}

// Attach makes b the Source's player, replacing any other, and returns a
// function that detaches it again (a no-op once b was replaced). Until b pushes
// a state the Source reports nothing. Detaching does not interrupt an Ask
// already in progress; its answer is simply not acted on. A nil b attaches
// nothing and returns a no-op detach.
func (s *Source) Attach(b Backend) (detach func()) {
	if b == nil {
		return func() {}
	}
	sess := newSession(nil, hello{})
	sess.backend = &extBackend{b: b}
	if old := s.attach(sess); old != nil && old.conn != nil {
		_ = old.conn.Close()
	}
	return func() {
		s.detach(sess)
		sess.failAll(errDisconnected)
	}
}

// pushed returns the session b is attached as, nil when b is not the current
// backend: a push from one that was replaced is ignored.
func (s *Source) pushed(b Backend) *session {
	sess := s.current()
	if sess == nil {
		return nil
	}
	if e, ok := sess.backend.(*extBackend); !ok || !sameBackend(e.b, b) {
		return nil
	}
	return sess
}

// PushState stores the player's state, as a state message from the extension
// would be, if b is the attached backend.
func (s *Source) PushState(b Backend, st PlayState) {
	if sess := s.pushed(b); sess != nil {
		s.applyState(sess, st.data())
	}
}

// PushQueue stores the upcoming songs if b is the attached backend. At most
// the first maxQueueTracks rows are kept.
func (s *Source) PushQueue(b Backend, rows []QueueRow) {
	sess := s.pushed(b)
	if sess == nil {
		return
	}
	var tracks []protocol.QueueTrack
	var uris []string
	for _, r := range rows[:min(len(rows), maxQueueTracks)] {
		uris = append(uris, queueURI(r.URI))
		tracks = append(tracks, protocol.QueueTrack{
			Title:      cleanClip(r.Title, protocol.MaxTextBytes),
			Artist:     cleanClip(r.Artist, protocol.MaxTextBytes),
			DurationMs: uint32(clampMs(r.DurationMs)),
		})
	}
	s.applyQueue(sess, tracks, uris)
}

// PushLibrary stores the library's rows if b is the attached backend. At most
// maxLibraryItems rows are kept, and a row the extension's own parser would
// refuse (an unknown kind, no Spotify address) is left out.
func (s *Source) PushLibrary(b Backend, rows []Row) {
	sess := s.pushed(b)
	if sess == nil {
		return
	}
	items := make([]libItem, 0, min(len(rows), maxLibraryItems))
	for _, r := range rows {
		if len(items) == maxLibraryItems {
			break
		}
		switch r.Kind {
		case protocol.RowRecent, protocol.RowLiked, protocol.RowPlaylist, protocol.RowAlbum:
		default:
			continue
		}
		if it, ok := newLibItem(r.Kind, r.Name, r.Sub, int64(clampInt(r.Count)), r.URI, r.Art, r.CoverKey); ok {
			items = append(items, it)
		}
	}
	s.applyLibrary(sess, items)
}

// data validates st the way parseState validates a state message.
func (st PlayState) data() stateData {
	d := stateData{
		playing:      st.Playing,
		title:        cleanClip(st.Title, protocol.MaxTextBytes),
		artist:       cleanClip(st.Artist, protocol.MaxTextBytes),
		album:        cleanClip(st.Album, protocol.MaxTextBytes),
		coArtists:    cleanClip(st.CoArtists, protocol.MaxCoArtistBytes),
		durationMs:   clampMs(st.DurationMs),
		positionMs:   clampMs(st.PositionMs),
		shuffle:      st.Shuffle,
		liked:        st.Liked,
		canSeek:      st.CanSeek,
		canLike:      st.CanLike,
		canShuffle:   st.CanShuffle,
		canRepeat:    st.CanRepeat,
		canQueue:     st.CanQueue,
		canPlayTrack: st.CanPlayTrack,
		canVolume:    st.CanVolume,
		canQueueEdit: st.CanQueueEdit,
		canSearch:    st.CanSearch,
		canLyrics:    st.CanLyrics,
	}
	if protocol.ValidTrackID(st.TrackID) {
		d.trackID = st.TrackID
	}
	if st.Repeat == 1 || st.Repeat == 2 {
		d.repeat = st.Repeat
	}
	if st.HasVolume {
		d.hasVolume = true
		d.volume = min(st.Volume, protocol.MaxVolume)
	}
	return d
}

// cleanClip makes s valid UTF-8, drops control characters and clips it to
// limit bytes, as the message parsers do.
func cleanClip(s string, limit int) string {
	return clipText(cleanText(strings.ToValidUTF8(s, "�")), limit)
}

// clampMs bounds a millisecond count to 0..maxMs, like optMs.
func clampMs(v int64) int64 { return min(max(v, 0), maxMs) }

// clampInt bounds a count to 0..maxMs, like optMs.
func clampInt(v int) int { return int(clampMs(int64(v))) }

// resultOf turns a backend's reply into the form the Source works with,
// applying the limits the message parsers apply.
func resultOf(r Reply) ackResult {
	out := ackResult{err: r.Err}
	if r.Tracks != nil {
		d := tracksData{total: clampInt(r.Tracks.Total)}
		for _, t := range r.Tracks.Rows[:min(len(r.Tracks.Rows), protocol.MaxListRows)] {
			d.tracks = append(d.tracks, protocol.QueueTrack{
				Title:      cleanClip(t.Title, protocol.MaxTextBytes),
				Artist:     cleanClip(t.Artist, protocol.MaxTextBytes),
				DurationMs: uint32(clampMs(t.DurationMs)),
			})
			id := ""
			if protocol.ValidTrackID(t.TrackID) {
				id = t.TrackID
			}
			d.ids = append(d.ids, id)
			d.cks = append(d.cks, songCoverKey(id, t.CoverKey))
		}
		out.tracks = &d
	}
	if r.Rows != nil {
		out.search = searchItems(r.Rows)
		out.ordered = r.Ordered
	}
	if len(r.Image) <= maxCoverBytes {
		out.image = r.Image
	}
	if r.Lyrics != nil {
		d := lyricsData{}
		for _, l := range r.Lyrics.Lines[:min(len(r.Lyrics.Lines), protocol.MaxLyricLines)] {
			l.Text = cleanClip(l.Text, maxLyricTextBytes)
			l.TimeMs = min(l.TimeMs, uint32(maxMs))
			d.lines = append(d.lines, l)
		}
		out.lyrics = &d
	}
	return out
}

// searchItems validates result rows like parseSearch: a known kind, a name and
// an address that fits the kind; others are left out.
func searchItems(rows []Row) []libItem {
	items := make([]libItem, 0, min(len(rows), maxSearchItems))
	for _, r := range rows[:min(len(rows), maxSearchItems)] {
		for _, k := range searchURIKinds {
			if k.kind != r.Kind {
				continue
			}
			if it, ok := newSearchItem(k.kind, k.typ, r.Name, r.Sub, int64(clampInt(r.Count)), r.URI, r.Art, r.CoverKey); ok {
				items = append(items, it)
			}
			break
		}
	}
	return items
}
