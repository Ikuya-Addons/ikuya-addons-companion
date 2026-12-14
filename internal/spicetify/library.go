package spicetify

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
)

const (
	// pageTTL is how long a fetched page of songs is kept.
	pageTTL = 60 * time.Second
	// pageFailTTL is how long a failed fetch is remembered, so a list the
	// extension cannot read is not asked for again at once.
	pageFailTTL = 5 * time.Second
)

var (
	errNoLibrary    = errors.New("spicetify: no library")
	errStaleLibrary = errors.New("spicetify: the library changed")
	errUnknownList  = errors.New("spicetify: no such library row")
)

// pageKey names one page of songs: the list's address and the first row.
type pageKey struct {
	uri    string
	offset int
}

type pageEntry struct {
	at     time.Time
	total  int
	tracks []protocol.QueueTrack
	ids    []string // each row's track id, "" for a row with none
	failed bool
}

// live reports whether e is still within its keep time at now.
func (e pageEntry) live(now time.Time) bool {
	ttl := pageTTL
	if e.failed {
		ttl = pageFailTTL
	}
	return now.Sub(e.at) < ttl
}

// library is the browsable library and what was fetched for it. Source.mu
// guards every field.
type library struct {
	items []libItem // kept across connections so an unchanged one keeps its revision
	rev   uint8     // starts at 1 on the first library, skips 0 when it wraps
	has   bool      // a library message arrived on this connection

	gen      uint64 // grows whenever pages and fetches are dropped
	pages    map[pageKey]pageEntry
	inflight map[pageKey]uint64 // fetches under way, with the gen they started in
}

// drop forgets everything tied to a connection. The items and the revision
// stay, so reconnecting to an unchanged library keeps its number.
func (l *library) drop() {
	l.has = false
	l.clear()
}

func (l *library) clear() {
	l.gen++
	l.pages = nil
	l.inflight = nil
}

// sameRows reports whether a and b list the same rows in the same order,
// ignoring counts, which move on their own.
func sameRows(a, b []libItem) bool {
	return slices.EqualFunc(a, b, func(x, y libItem) bool {
		return x.kind == y.kind && x.uri == y.uri && x.name == y.name && x.sub == y.sub
	})
}

// applyLibrary stores items when sess is still the current connection. The
// revision goes up when the rows differ from the last library seen (or none
// was seen), and cached pages are dropped with it.
func (s *Source) applyLibrary(sess *session, items []libItem) {
	s.mu.Lock()
	if s.sess != sess {
		s.mu.Unlock()
		return
	}
	if s.lib.rev == 0 || !sameRows(s.lib.items, items) {
		s.lib.rev = s.lib.rev%255 + 1
		s.lib.clear()
		s.covers.eager = coverEager{} // loading ahead waits for the game to ask again
		s.dropSheets()
	}
	s.lib.items = items
	s.lib.has = true
	s.mu.Unlock()
	s.tick()
}

// List answers a library request from what is kept; it never waits for the
// extension. A page of songs that is not kept yet starts a fetch and answers
// "loading".
func (s *Source) List(req protocol.ListRequest) protocol.List {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := protocol.List{Kind: req.Kind, Item: req.Item, Offset: req.Offset}
	if s.sess == nil || !s.lib.has {
		out.Status = protocol.ListNone
		return out
	}
	out.Rev = s.lib.rev
	if req.Rev != s.lib.rev {
		out.Status = protocol.ListStale
		return out
	}
	items := s.lib.items
	if req.Kind == protocol.ListIndex {
		out.Total = protocol.ClampU16(len(items))
		if int(req.Offset) > len(items) {
			out.Status = protocol.ListFailed
			return out
		}
		for i := int(req.Offset); i < min(len(items), int(req.Offset)+protocol.MaxListRows); i++ {
			it := items[i]
			out.Index = append(out.Index, protocol.IndexRow{Kind: it.kind, Name: it.name, Sub: it.sub, Count: it.count})
			sheet, _ := s.sheetFor(i)
			out.IndexCovers = append(out.IndexCovers, sheet)
		}
		// Asking for the index is what starts loading every cover ahead.
		s.covers.eager = coverEager{has: true, rev: s.lib.rev}
		s.startCoverFetches()
		return out
	}
	if int(req.Item) >= len(items) {
		out.Status = protocol.ListFailed
		return out
	}
	if req.Kind == protocol.ListTrackID {
		return s.listTrackID(out, items[req.Item].uri, int(req.Offset))
	}
	key := pageKey{items[req.Item].uri, int(req.Offset)}
	e, ok := s.lib.pages[key]
	if ok {
		ttl := pageTTL
		if e.failed {
			ttl = pageFailTTL
		}
		if s.now().Sub(e.at) >= ttl {
			delete(s.lib.pages, key)
			ok = false
		}
	}
	switch {
	case !ok:
		out.Status = protocol.ListLoading
		if !s.startFetch(key) {
			out.Status = protocol.ListFailed
		}
	case e.failed || key.offset > e.total:
		out.Status = protocol.ListFailed
	default:
		out.Total = protocol.ClampU16(e.total)
		out.Tracks = e.tracks
		s.readAhead(items[req.Item].uri, key.offset+protocol.MaxListRows, e.total)
	}
	return out
}

// listTrackID answers the id of the song at index idx of the list uri from
// the pages kept. A song whose page is not kept starts a fetch of the page
// beginning at idx and answers "loading". A song with no track address (a
// local file, an episode) is answered ok with no id. Callers hold mu.
func (s *Source) listTrackID(out protocol.List, uri string, idx int) protocol.List {
	now := s.now()
	for k, e := range s.lib.pages {
		if k.uri != uri || e.failed || !e.live(now) || k.offset > idx {
			continue
		}
		if idx >= e.total {
			out.Status = protocol.ListFailed
			return out
		}
		if i := idx - k.offset; i < len(e.tracks) && i < len(e.ids) {
			out.Total = protocol.ClampU16(e.total)
			out.TrackID = e.ids[i]
			return out
		}
	}
	key := pageKey{uri, idx}
	// A kept page at idx that did not hold the song (or a failed one) ends it.
	if e, ok := s.lib.pages[key]; ok && e.live(now) {
		out.Status = protocol.ListFailed
		return out
	}
	out.Status = protocol.ListLoading
	if !s.startFetch(key) {
		out.Status = protocol.ListFailed
	}
	return out
}

// readAhead starts fetching the page of songs at offset, the one after a page
// just answered, unless it lies beyond total or is already kept or under way,
// so scrolling on finds it ready. Callers hold mu.
func (s *Source) readAhead(uri string, offset, total int) {
	if offset >= total {
		return
	}
	key := pageKey{uri, offset}
	if e, ok := s.lib.pages[key]; ok {
		ttl := pageTTL
		if e.failed {
			ttl = pageFailTTL
		}
		if s.now().Sub(e.at) < ttl {
			return
		}
	}
	s.startFetch(key)
}

// startFetch begins fetching the page unless that is already under way. It
// reports false when the server is closing. Callers hold mu.
func (s *Source) startFetch(key pageKey) bool {
	if _, busy := s.lib.inflight[key]; busy {
		return true
	}
	sess, gen := s.sess, s.lib.gen
	if !s.spawn(func() { s.fetchPage(sess, key, gen) }) {
		return false
	}
	if s.lib.inflight == nil {
		s.lib.inflight = map[pageKey]uint64{}
	}
	s.lib.inflight[key] = gen
	return true
}

// fetchPage asks the extension for one page of songs and keeps the answer,
// unless the connection or the library changed meanwhile.
func (s *Source) fetchPage(sess *session, key pageKey, gen uint64) {
	e := pageEntry{failed: true}
	arg := map[string]any{"uri": key.uri, "offset": key.offset, "limit": protocol.MaxListRows}
	if r, err := s.exchange(sess, "tracks", arg, pageTimeout); err == nil && r.err == nil && r.tracks != nil {
		e = pageEntry{total: r.tracks.total, tracks: r.tracks.tracks, ids: r.tracks.ids}
	}
	s.mu.Lock()
	if s.lib.inflight[key] == gen {
		delete(s.lib.inflight, key)
	}
	if s.lib.gen == gen && s.sess == sess {
		now := s.now()
		e.at = now
		for k, old := range s.lib.pages {
			if now.Sub(old.at) >= pageTTL {
				delete(s.lib.pages, k)
			}
		}
		if s.lib.pages == nil {
			s.lib.pages = map[pageKey]pageEntry{}
		}
		s.lib.pages[key] = e
	}
	s.mu.Unlock()
	// No change is signalled: the game asks again by itself, and the engine
	// reads a change as "the last command took effect".
}

// playListWire resolves a CmdPlayList to the extension's playList command,
// from the library at the revision the addon saw.
func (s *Source) playListWire(c protocol.Command) (string, any, *session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.sess == nil:
		return "", nil, nil, errNotConnected
	case !s.lib.has:
		return "", nil, nil, errNoLibrary
	case c.Rev != s.lib.rev:
		return "", nil, nil, errStaleLibrary
	case int(c.Item) >= len(s.lib.items):
		return "", nil, nil, fmt.Errorf("%w: %d", errUnknownList, c.Item)
	}
	arg := map[string]any{"uri": s.lib.items[c.Item].uri}
	if c.Track != protocol.PlayFromTop {
		arg["index"] = int(c.Track)
	}
	return "playList", arg, s.sess, nil
}
