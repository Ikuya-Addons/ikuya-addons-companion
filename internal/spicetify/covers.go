package spicetify

import (
	"slices"
	"time"

	"github.com/wowify/wowify/companion/internal/art"
	"github.com/wowify/wowify/companion/internal/protocol"
)

// maxCoverEntries is how many addresses keep a cover, or a failure, at once:
// a whole library's worth. The oldest go first. A variable so a test can
// shrink it.
var maxCoverEntries = 300

const (
	// coverRetry is how long a failed cover is left alone before it is asked
	// for again.
	coverRetry = 60 * time.Second
)

// coverWorkers is how many covers are fetched at once. Each is a small
// picture; a few together fill a screen of rows in a couple of seconds.
var coverWorkers = 6

// coverTimeout is how long a cover may take. The extension allows the image
// host 8 s, so this is a little longer.
var coverTimeout = 9 * time.Second

// coverEntry is what is known about one playlist address: the cover turned
// into the game's file bytes, or that fetching it failed at time at.
type coverEntry struct {
	ck     string // the cover's identity the library named; "" when it named none
	cover  []byte
	failed bool
	at     time.Time
}

// coverCache keeps covers by address for the life of the program, not per
// library revision: a playlist keeps its picture when another row changes.
// Source.mu guards every field.
type coverCache struct {
	entries  map[string]coverEntry
	order    []string        // addresses, oldest first
	fetching map[string]bool // addresses being fetched now, at most coverWorkers
	loading  map[string]bool // addresses being read from the disk cache now
	asked    coverAsk        // the range the game asked for last
	eager    coverEager      // the library the game asked the index of
	sheets   map[int][]byte  // finished sheets of the current library, by block
}

// sheetFor returns the sheet that holds library row idx's cover: the covers of
// rows idx/SheetCells*SheetCells onward, row n in cell n%SheetCells. It is nil
// while a cover of that block is still to be fetched (pending is then true),
// and nil when the row has no cover of its own. A sheet is built once and
// kept until the library changes: the game shows a file's first content for
// the whole load, so a sheet must not be handed out before it is complete.
// Callers hold mu.
func (s *Source) sheetFor(idx int) (sheet []byte, pending bool) {
	items := s.lib.items
	if idx < 0 || idx >= len(items) || !items[idx].art {
		return nil, false
	}
	block := idx / art.SheetCells
	first := block * art.SheetCells
	now := s.now()
	if kept, ok := s.covers.sheets[block]; ok {
		e, known := s.covers.entries[items[idx].uri]
		switch {
		case known && e.cover != nil:
			return kept, false
		case known && now.Sub(e.at) < coverRetry:
			return nil, false // this row's own cover failed: its cell is empty
		}
		// The failed cover is due another try: the sheet is built again with
		// it, as a new picture in a new file.
		delete(s.covers.sheets, block)
	}
	covers := make([][]byte, art.SheetCells)
	for n, it := range items[first:min(len(items), first+art.SheetCells)] {
		if !it.art {
			continue
		}
		e, ok := s.covers.entries[it.uri]
		if !ok || s.covers.fetching[it.uri] || s.covers.loading[it.uri] || (e.failed && now.Sub(e.at) >= coverRetry) {
			return nil, true
		}
		covers[n] = e.cover
	}
	if s.covers.sheets == nil {
		s.covers.sheets = map[int][]byte{}
	}
	s.covers.sheets[block] = art.Sheet(covers)
	return s.sheetFor(idx)
}

// dropSheets forgets the finished sheets; the library they were built from is
// gone or changed. Callers hold mu.
func (s *Source) dropSheets() {
	s.covers.sheets = nil
}

// coverEager says the game has asked for the index of library revision rev:
// from then until the revision changes, the covers of its first
// maxCoverEntries art rows are fetched in library order, after any rows of the
// asked range. Nothing is fetched ahead before the game has asked.
type coverEager struct {
	has bool
	rev byte
}

// coverAsk is a range of library rows the game asked covers for, kept so the
// fetches that follow one another need no further asking.
type coverAsk struct {
	has    bool
	rev    byte
	offset int
	count  int
}

// storeCover records the result for uri, evicting the oldest address when the
// cache is full. Callers hold mu.
func (s *Source) storeCover(uri, ck string, cover []byte, failed bool) {
	c := &s.covers
	if c.entries == nil {
		c.entries = map[string]coverEntry{}
	}
	if _, had := c.entries[uri]; had {
		c.order = slices.DeleteFunc(c.order, func(u string) bool { return u == uri })
	}
	for len(c.order) >= maxCoverEntries {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, uri)
	c.entries[uri] = coverEntry{ck: ck, cover: cover, failed: failed, at: s.now()}
}

// forgetCover drops what is kept for uri, and the finished sheets, which may
// hold its picture. Callers hold mu.
func (s *Source) forgetCover(uri string) {
	c := &s.covers
	delete(c.entries, uri)
	c.order = slices.DeleteFunc(c.order, func(u string) bool { return u == uri })
	s.dropSheets()
}

// Covers answers a covers request from what is kept; it never waits for the
// extension. For each library row from req.Offset on (at most
// protocol.MaxCoverRows) it returns the prepared cover or nil, and counts the
// rows with art whose cover is not known yet. If any is missing, fetches are
// started, up to coverWorkers at once; the game asks again while rows are
// pending.
func (s *Source) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := protocol.CoverAnswer{Offset: req.Offset}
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
	if int(req.Offset) > len(items) {
		out.Status = protocol.ListFailed
		return out
	}
	end := min(len(items), int(req.Offset)+protocol.MaxCoverRows)
	s.covers.asked = coverAsk{has: true, rev: req.Rev, offset: int(req.Offset), count: end - int(req.Offset)}
	for i := int(req.Offset); i < end; i++ {
		sheet, pending := s.sheetFor(i)
		if pending {
			out.Pending++
		}
		out.Covers = append(out.Covers, sheet)
	}
	if out.Pending > 0 {
		s.startCoverFetches()
	}
	return out
}

// startCoverFetches starts fetches until coverWorkers are under way or nothing
// is wanted. Callers hold mu.
func (s *Source) startCoverFetches() {
	for len(s.covers.fetching) < coverWorkers {
		want := s.nextWanted()
		if want == "" {
			return
		}
		sess, ck := s.sess, s.coverKeyOf(want)
		if !s.spawn(func() { s.fetchCover(sess, want, ck) }) {
			return
		}
		if s.covers.fetching == nil {
			s.covers.fetching = map[string]bool{}
		}
		s.covers.fetching[want] = true
	}
}

// coverKeyOf returns the identity the library names for the cover of uri, or ""
// when it names none. Callers hold mu.
func (s *Source) coverKeyOf(uri string) string {
	for _, it := range s.lib.items {
		if it.uri == uri && it.art {
			return it.ck
		}
	}
	return ""
}

// wantsCover reports whether uri has no usable answer and no fetch under way.
// Callers hold mu.
func (s *Source) wantsCover(uri string, now time.Time) bool {
	if s.covers.fetching[uri] || s.covers.loading[uri] {
		return false
	}
	e, ok := s.covers.entries[uri]
	return !ok || (e.failed && now.Sub(e.at) >= coverRetry)
}

// nextWanted returns the address of the next cover to fetch, or "" when there
// is none. The blocks of the last asked range come first; then, once the game
// has asked for the index of this library, its first maxCoverEntries art rows
// in order, so block 0 is complete before block 1 is started. A range or an index ask for another revision counts for nothing.
// Callers hold mu.
func (s *Source) nextWanted() string {
	if !s.lib.has {
		return ""
	}
	now := s.now()
	items := s.lib.items
	if a := s.covers.asked; a.has && s.lib.rev == a.rev && a.offset <= len(items) {
		// A sheet holds a whole block, so the blocks the range touches come first,
		// each from its first row.
		first := a.offset / art.SheetCells * art.SheetCells
		last := min(len(items), a.offset+a.count)
		last = min(len(items), (last+art.SheetCells-1)/art.SheetCells*art.SheetCells)
		for _, it := range items[first:last] {
			if it.art && s.wantsCover(it.uri, now) {
				return it.uri
			}
		}
	}
	if g := s.covers.eager; g.has && g.rev == s.lib.rev {
		seen := 0
		for _, it := range items {
			if !it.art {
				continue
			}
			if seen++; seen > maxCoverEntries {
				break
			}
			if s.wantsCover(it.uri, now) {
				return it.uri
			}
		}
	}
	return ""
}

// fetchCover asks the extension for one playlist's picture and keeps the
// answer (prepared in memory, and as it came on disk when the library named its identity ck), then
// goes on to the next wanted row, until none is left or the connection ended.
// It holds no lock while it waits.
func (s *Source) fetchCover(sess *session, uri, ck string) {
	for {
		var cover, raw []byte
		r, err := s.exchange(sess, "cover", map[string]any{"uri": uri}, coverTimeout)
		if err == nil && r.err == nil {
			cover = art.Prepare(r.image)
			raw = r.image
		}
		s.mu.Lock()
		// A connection that ended is not the picture's fault: leave no entry,
		// so the next connection asks again.
		delete(s.covers.fetching, uri)
		if s.sess != sess {
			s.mu.Unlock()
			return
		}
		// A library that named another picture since is not answered by this
		// one: nothing is kept, and the row is asked for again.
		current := s.coverKeyOf(uri) == ck
		if current {
			s.storeCover(uri, ck, cover, cover == nil)
		}
		disk, doneURI, doneCK := s.disk, uri, ck
		uri = s.nextWanted()
		ck = ""
		if uri != "" {
			s.covers.fetching[uri] = true
			ck = s.coverKeyOf(uri)
		}
		s.mu.Unlock()
		if current && cover != nil {
			disk.store(doneURI, doneCK, raw)
		}
		if uri == "" {
			return
		}
	}
}
