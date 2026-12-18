package spicetify

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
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
	cks    []string // each row's album picture identity, "" for a row with none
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
	totals   map[string]int     // the song count each list's pages were last read under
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
	l.totals = nil
}

// maxKnownTotals bounds the lists whose song count is remembered.
const maxKnownTotals = 512

// noteTotal records that a page of the list uri was read under total songs. It
// reports true when the list had another count when it was last read: a song
// was added or taken out while the game held rows of it, so every row after
// that point sits one place off in the pages kept. Those pages go, and for a
// library row the revision moves on, as for a changed library, so the game
// rebuilds the list and asks again; pictures are kept by identity, none is
// fetched again. Callers hold mu.
func (l *library) noteTotal(uri string, total int) (moved bool) {
	if old, known := l.totals[uri]; known && old != total {
		for k := range l.pages {
			if k.uri == uri {
				delete(l.pages, k)
			}
		}
		moved = true
	}
	if l.totals == nil || len(l.totals) >= maxKnownTotals {
		l.totals = map[string]int{}
	}
	l.totals[uri] = total
	return moved
}

// sameRows reports whether a and b list the same rows in the same order,
// ignoring counts, which move on their own. The extension holds the recent
// rows still for as long as the rest of the library is unchanged, so they
// never differ on their own within one extension run.
func sameRows(a, b []libItem) bool {
	return slices.EqualFunc(a, b, func(x, y libItem) bool {
		return x.kind == y.kind && x.uri == y.uri && x.name == y.name && x.sub == y.sub
	})
}

// describeChange says in a few words how next differs from prev, for the log.
func describeChange(prev, next []libItem) string {
	type id struct {
		kind byte
		uri  string
	}
	old := make(map[id]libItem, len(prev))
	for _, it := range prev {
		old[id{it.kind, it.uri}] = it
	}
	cur := make(map[id]libItem, len(next))
	var added, removed, renamed int
	var after []id // the rows both have, in next's order
	for _, it := range next {
		k := id{it.kind, it.uri}
		cur[k] = it
		o, ok := old[k]
		switch {
		case !ok:
			added++
		case o.name != it.name || o.sub != it.sub:
			renamed++
			after = append(after, k)
		default:
			after = append(after, k)
		}
	}
	var before []id // the rows both have, in prev's order
	for _, it := range prev {
		k := id{it.kind, it.uri}
		if _, ok := cur[k]; ok {
			before = append(before, k)
		} else {
			removed++
		}
	}
	order := "kept"
	if !slices.Equal(before, after) {
		order = "changed"
	}
	return fmt.Sprintf("%d added, %d removed, %d renamed, order %s", added, removed, renamed, order)
}

// applyLibrary stores items when sess is still the current connection. The
// revision goes up when the rows differ from the last library seen (or none
// was seen), with one line in the log saying how. Pages of lists that are
// still there stay; the cover sheets are rebuilt.
func (s *Source) applyLibrary(sess *session, items []libItem) {
	s.mu.Lock()
	if s.sess != sess {
		s.mu.Unlock()
		return
	}
	var line string
	if s.lib.rev == 0 || !sameRows(s.lib.items, items) {
		s.lib.rev = s.lib.rev%255 + 1
		s.keepLists(items)
		s.covers.eager = coverEager{} // loading ahead waits for the game to ask again
		s.dropSheets()
		line = fmt.Sprintf("spicetify: library changed (rev %d): %s", s.lib.rev, describeChange(s.lib.items, items))
	}
	s.lib.items = items
	s.lib.has = true
	logf := s.logf
	s.mu.Unlock()
	if line != "" && logf != nil {
		logf("%s", line)
	}
	s.loadDiskCovers(sess)
	s.tick()
}

// diskWorkers is how many cached pictures are prepared at once.
var diskWorkers = min(runtime.NumCPU(), 8)

// loadDiskCovers starts putting the covers the library names (by identity) and
// the disk holds into the cover cache, so they are neither fetched nor waited
// for; a cover whose identity changed is forgotten and fetched again. Rows
// without an identity (an older extension) are left to the fetches. Reading and
// preparing happen on workers without the lock, first row first, so the first
// sheet is ready long before the whole library is; the rows not yet done count
// as pending and are not fetched meanwhile.
func (s *Source) loadDiskCovers(sess *session) {
	var wants []diskWant
	var stale []diskWant // identities replaced, whose files are no longer needed
	s.mu.Lock()
	if s.sess != sess || s.disk == nil {
		s.mu.Unlock()
		return
	}
	seen := 0
	for _, it := range s.lib.items {
		if !it.art {
			continue
		}
		if seen++; seen > maxCoverEntries {
			break
		}
		if it.ck == "" {
			continue
		}
		if e, ok := s.covers.entries[it.uri]; ok {
			if e.ck == it.ck {
				continue
			}
			stale = append(stale, diskWant{it.uri, e.ck})
			s.forgetCover(it.uri)
		}
		if s.covers.fetching[it.uri] || s.covers.loading[it.uri] || s.imgFetching[it.ck] {
			continue // a row of the same picture is read or fetched; this one takes it after
		}
		if s.covers.loading == nil {
			s.covers.loading = map[string]bool{}
		}
		s.covers.loading[it.uri] = true
		s.markImage(it.ck)
		wants = append(wants, diskWant{it.uri, it.ck})
	}
	disk := s.disk
	started := len(wants) > 0 && s.spawn(func() { s.runDiskLoad(sess, disk, wants) })
	if !started {
		for _, w := range wants {
			delete(s.covers.loading, w.uri)
			delete(s.imgFetching, w.ck)
		}
	}
	s.mu.Unlock()
	for _, w := range stale {
		disk.remove(imageDiskKey, w.ck)
	}
}

type diskWant struct{ uri, ck string }

// runDiskLoad reads and prepares the wanted covers on diskWorkers goroutines,
// in the order given, and keeps each as it is done. A picture that does not
// decode is deleted and left to the fetches.
func (s *Source) runDiskLoad(sess *session, disk *diskCovers, wants []diskWant) {
	jobs := make(chan diskWant)
	var wg sync.WaitGroup
	for range max(1, min(diskWorkers, len(wants))) {
		wg.Go(func() {
			for w := range jobs {
				var cover []byte
				tl := s.stamp()
				raw := disk.load(imageDiskKey, w.ck)
				loaded := since(tl)
				if raw != nil {
					td := s.stamp()
					cover = art.PrepareCell(raw)
					s.coverEvent("rows", "disk", loaded, since(td), cover != nil, len(raw))
					if cover == nil {
						disk.remove(imageDiskKey, w.ck)
					}
				}
				s.mu.Lock()
				if s.sess == sess {
					delete(s.covers.loading, w.uri)
					delete(s.imgFetching, w.ck) // a read is not a failure, whatever it found
				}
				if _, has := s.covers.entries[w.uri]; cover != nil && !has && s.sess == sess && s.coverKeyOf(w.uri) == w.ck {
					s.storeCover(w.uri, w.ck, cover, false)
				}
				if s.sess == sess {
					s.wakeImageWaiters(sess)
					s.startCoverFetches() // rows of the same picture take it, others are fetched
				}
				s.mu.Unlock()
			}
		})
	}
	for _, w := range wants {
		jobs <- w
	}
	close(jobs)
	wg.Wait()
	s.trimMemory() // the covers of a whole library were just decoded
}

// List answers a library request from what is kept; it never waits for the
// extension. A page of songs that is not kept yet starts a fetch and answers
// "loading".
func (s *Source) List(req protocol.ListRequest) protocol.List {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := protocol.List{Kind: req.Kind, Item: req.Item, Offset: req.Offset}
	if req.Kind >= protocol.ListSearch {
		return s.searchList(req, out)
	}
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
			out.IndexKeys = append(out.IndexKeys, it.ck)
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
	return s.pageList(out, items[req.Item].uri)
}

// pageList answers the page of songs of the list uri that begins at out.Offset
// from the pages kept; a page not kept starts a fetch and answers "loading".
// The list's address is all it needs, so library rows and search results share
// it. Callers hold mu.
func (s *Source) pageList(out protocol.List, uri string) protocol.List {
	key := pageKey{uri, int(out.Offset)}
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
		s.tm.Begin("page").Int("off", int64(key.offset)).Int("rows", int64(len(e.tracks))).Ms("ms", 0).Word("cache", "hit").Bool("ok", true).End()
		s.readAhead(uri, key.offset+protocol.MaxListRows, e.total)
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
	s.startFetchFor(key, "readahead")
}

// startFetch begins fetching the page unless that is already under way. It
// reports false when the server is closing. Callers hold mu.
func (s *Source) startFetch(key pageKey) bool { return s.startFetchFor(key, "miss") }

// startFetchFor is startFetch for a page wanted now ("miss") or read ahead of
// the game's ask ("readahead"), which the timing aid tells apart.
func (s *Source) startFetchFor(key pageKey, cache string) bool {
	if _, busy := s.lib.inflight[key]; busy {
		return true
	}
	sess, gen := s.sess, s.lib.gen
	if !s.spawn(func() { s.fetchPage(sess, key, gen, cache) }) {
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
func (s *Source) fetchPage(sess *session, key pageKey, gen uint64, cache string) {
	e := pageEntry{failed: true}
	tf := s.stamp()
	arg := map[string]any{"uri": key.uri, "offset": key.offset, "limit": protocol.MaxListRows}
	if r, err := s.exchange(sess, "tracks", arg, pageTimeout); err == nil && r.err == nil && r.tracks != nil {
		e = pageEntry{total: r.tracks.total, tracks: r.tracks.tracks, ids: r.tracks.ids, cks: r.tracks.cks}
	}
	s.tm.Begin("page").Int("off", int64(key.offset)).Int("rows", int64(len(e.tracks))).Ms("ms", since(tf)).Word("cache", cache).Bool("ok", !e.failed).End()
	moved := false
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
		if !e.failed && s.lib.noteTotal(key.uri, e.total) && slices.ContainsFunc(s.lib.items, func(it libItem) bool { return it.uri == key.uri }) {
			s.lib.rev = s.lib.rev%255 + 1
			s.covers.eager = coverEager{}
			s.dropSheets()
			moved = true
		}
		if s.lib.pages == nil {
			s.lib.pages = map[pageKey]pageEntry{}
		}
		s.lib.pages[key] = e
	}
	s.mu.Unlock()
	if moved {
		s.tick()
	}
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
