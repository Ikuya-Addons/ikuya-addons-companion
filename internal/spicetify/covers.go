package spicetify

import (
	"slices"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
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
// into a sheet cell (art.PrepareCell), or that fetching it failed at time at.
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
	order    []string          // addresses, oldest first
	fetching map[string]bool   // addresses being fetched now, at most coverWorkers
	loading  map[string]bool   // addresses being read from the disk cache now
	asked    coverAsk          // the range the game asked for last
	eager    coverEager        // the library the game asked the index of
	sheets   []builtSheet      // the sheets made last, most recent first
	byKey    map[string]string // picture identity to the address whose entry holds its cell
	gen      uint64            // goes up whenever a cell changes, so a built sheet may be stale
}

// builtSheet is a sheet kept for a short while. The covers are kept as cells
// of art.CellBytes each, about a sixteenth of a sheet, and a sheet is a copy
// of them that takes tens of microseconds: only the few a game is looking at
// stay built, so that the same bytes (and the same pool file) answer the
// game's repeated asks without a new copy each time.
type builtSheet struct {
	block int
	gen   uint64
	// retryAt is when a failed cell of the sheet is due another try, or zero.
	retryAt time.Time
	data    []byte
}

// maxBuiltSheets is how many built sheets are kept: a covers answer spans at
// most three blocks and a library page at most four, and the two alternate.
const maxBuiltSheets = 6

// sheetFor returns the sheet that holds library row idx's cover: the covers of
// rows idx/SheetCells*SheetCells onward, row n in cell n%SheetCells. It is nil
// while a cover of that block is still to be fetched (pending is then true),
// and nil when the row has no cover of its own. The game shows a file's first
// content for the whole load, so a sheet is never handed out before all of its
// covers are known; what is handed out for the same covers is the same bytes,
// which the art store then finds again as the same file. A failed cover that
// is due another try makes the block pending, and the sheet is then made again
// with it. Callers hold mu.
func (s *Source) sheetFor(idx int) (sheet []byte, pending bool) {
	items := s.lib.items
	if idx < 0 || idx >= len(items) || !items[idx].art {
		return nil, false
	}
	block := idx / art.SheetCells
	first := block * art.SheetCells
	now := s.now()
	if e, known := s.covers.entries[items[idx].uri]; known && e.cover == nil && now.Sub(e.at) < coverRetry {
		return nil, false // this row's own cover failed: its cell is empty
	}
	for i, b := range s.covers.sheets {
		if b.block != block || b.gen != s.covers.gen || (!b.retryAt.IsZero() && !now.Before(b.retryAt)) {
			continue
		}
		copy(s.covers.sheets[1:i+1], s.covers.sheets[:i]) // most recent first
		s.covers.sheets[0] = b
		return b.data, false
	}
	var cells [art.SheetCells][]byte
	var retryAt time.Time
	for n, it := range items[first:min(len(items), first+art.SheetCells)] {
		if !it.art {
			continue
		}
		e, ok := s.covers.entries[it.uri]
		if !ok || s.covers.fetching[it.uri] || s.covers.loading[it.uri] || (e.failed && now.Sub(e.at) >= coverRetry) {
			s.sheetPending(sheetWaitKey{block: block})
			return nil, true
		}
		if e.failed {
			if at := e.at.Add(coverRetry); retryAt.IsZero() || at.Before(retryAt) {
				retryAt = at
			}
		}
		cells[n] = e.cover
	}
	tb := s.stamp()
	b := builtSheet{block: block, gen: s.covers.gen, retryAt: retryAt, data: art.Sheet(cells[:])}
	if s.tm != nil {
		n := 0
		for _, it := range items[first:min(len(items), first+art.SheetCells)] {
			if it.art {
				n++
			}
		}
		s.sheetBuilt(sheetWaitKey{block: block}, n, since(tb), len(b.data))
	}
	s.covers.sheets = slices.DeleteFunc(s.covers.sheets, func(o builtSheet) bool { return o.block == block })
	s.covers.sheets = append([]builtSheet{b}, s.covers.sheets...)
	if len(s.covers.sheets) > maxBuiltSheets {
		s.covers.sheets = s.covers.sheets[:maxBuiltSheets]
	}
	return b.data, false
}

// dropSheets forgets the built sheets; the library they were built from is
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
	// rowsFirst says the ask was for rows' pictures, which are fetched in the
	// asked order, not for sheets, which are fetched from their first row.
	rowsFirst bool
}

// storeCover records the result for uri, evicting the oldest address when the
// cache is full. Callers hold mu.
func (s *Source) storeCover(uri, ck string, cover []byte, failed bool) {
	c := &s.covers
	if c.entries == nil {
		c.entries = map[string]coverEntry{}
	}
	if _, had := c.entries[uri]; had {
		c.unindex(uri)
		c.order = slices.DeleteFunc(c.order, func(u string) bool { return u == uri })
	}
	for len(c.order) >= maxCoverEntries {
		c.unindex(c.order[0])
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, uri)
	c.gen++ // a sheet built before this may hold the cell it replaces
	c.entries[uri] = coverEntry{ck: ck, cover: cover, failed: failed, at: s.now()}
	if cover != nil && ck != "" {
		if c.byKey == nil {
			c.byKey = map[string]string{}
		}
		c.byKey[ck] = uri
	}
}

// unindex forgets that uri's entry holds the cell of its identity. Callers
// hold mu.
func (c *coverCache) unindex(uri string) {
	e, ok := c.entries[uri]
	if !ok || e.ck == "" || c.byKey[e.ck] != uri {
		return
	}
	delete(c.byKey, e.ck)
	// Another address may hold the same picture still: it takes the place.
	for other, o := range c.entries {
		if other != uri && o.ck == e.ck && o.cover != nil {
			c.byKey[e.ck] = other
			return
		}
	}
}

// forgetCover drops what is kept for uri, and the built sheets, which may
// hold its picture. Callers hold mu.
func (s *Source) forgetCover(uri string) {
	c := &s.covers
	c.unindex(uri)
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
	if req.Kind == protocol.ListSearchCovers {
		return s.searchCovers(req)
	}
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
		out.Keys = append(out.Keys, items[i].ck)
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
		s.markImage(ck)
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

// wantsCover reports whether uri, whose cover has the identity ck ("" when
// the library named none), has no usable answer and no fetch under way. A cover
// whose picture is already held under the same identity (as a cell of a song,
// of another row or of a search result) is taken from there; one whose picture
// any fetch is bringing is waited for; one whose picture failed lately fails
// with it until the pause is over. None of these is asked for again. Callers
// hold mu.
func (s *Source) wantsCover(uri, ck string, now time.Time) bool {
	if s.covers.fetching[uri] || s.covers.loading[uri] {
		return false
	}
	e, ok := s.covers.entries[uri]
	if ok && (!e.failed || now.Sub(e.at) < coverRetry) {
		return false
	}
	if ck == "" {
		return true
	}
	if cell := s.cellForKey(ck); cell != nil {
		s.storeCover(uri, ck, cell, false)
		return false
	}
	if s.imgFetching[ck] {
		return false
	}
	if at, bad := s.imgFailed[ck]; bad && now.Sub(at) < coverRetry {
		s.storeCover(uri, ck, nil, true)
		return false
	}
	return true
}

// nextWanted returns the address of the next cover to fetch, or "" when there
// is none. The blocks of the last asked range come first; then, once the game
// has asked for the index of this library, its first maxCoverEntries art rows
// in order, so block 0 is complete before block 1 is started. A range or an
// index ask for another revision counts for nothing. Callers hold mu.
func (s *Source) nextWanted() string {
	if !s.lib.has {
		return ""
	}
	now := s.now()
	items := s.lib.items
	if a := s.covers.asked; a.has && s.lib.rev == a.rev && a.offset <= len(items) {
		if a.rowsFirst {
			// A row-pictures ask names rows, not sheets: they come before the
			// others of their blocks.
			for _, it := range items[a.offset:min(len(items), a.offset+a.count)] {
				if it.art && s.wantsCover(it.uri, it.ck, now) {
					return it.uri
				}
			}
		}
		// A sheet holds a whole block, so the blocks the range touches come first,
		// each from its first row.
		first := a.offset / art.SheetCells * art.SheetCells
		last := min(len(items), a.offset+a.count)
		last = min(len(items), (last+art.SheetCells-1)/art.SheetCells*art.SheetCells)
		for _, it := range items[first:last] {
			if it.art && s.wantsCover(it.uri, it.ck, now) {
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
			if s.wantsCover(it.uri, it.ck, now) {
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
		var decoded time.Duration
		tf := s.stamp()
		r, err := s.exchange(sess, "cover", map[string]any{"uri": uri}, coverTimeout)
		fetched := since(tf)
		if err == nil && r.err == nil {
			td := s.stamp()
			cover = art.PrepareCell(r.image)
			decoded = since(td)
			raw = r.image
		}
		s.coverEvent("rows", "page", fetched, decoded, cover != nil, len(raw))
		s.mu.Lock()
		// A connection that ended is not the picture's fault: leave no entry,
		// so the next connection asks again.
		if s.sess != sess {
			s.mu.Unlock()
			return
		}
		delete(s.covers.fetching, uri)
		// A library that named another picture since is not answered by this
		// one: nothing is kept, and the row is asked for again.
		current := s.coverKeyOf(uri) == ck
		if current {
			s.storeCover(uri, ck, cover, cover == nil)
		}
		s.imageDone(ck, cover != nil && current, !current)
		disk, doneCK := s.disk, ck
		s.wakeImageWaiters(sess)
		uri = s.nextWanted()
		ck = ""
		if uri != "" {
			s.covers.fetching[uri] = true
			ck = s.coverKeyOf(uri)
			s.markImage(ck)
		}
		idle := uri == "" && len(s.covers.fetching) == 0
		s.mu.Unlock()
		if cover != nil && doneCK != "" {
			disk.store(imageDiskKey, doneCK, raw)
		}
		if uri == "" {
			if idle {
				s.trimMemory() // the last fetch of a burst is done
			}
			return
		}
	}
}

// markImage records that a fetch of the picture of identity ck is under way.
// Callers hold mu.
func (s *Source) markImage(ck string) {
	if ck == "" {
		return
	}
	if s.imgFetching == nil {
		s.imgFetching = map[string]bool{}
	}
	s.imgFetching[ck] = true
}

// imageDone records that the fetch of the picture of identity ck ended: it
// is no longer under way, and a failure is remembered for coverRetry so that
// every row that waited for it leaves it alone for as long. ok clears an
// earlier failure; skip (the fetch no longer answers anything the library
// asks) leaves the failures alone. Callers hold mu.
func (s *Source) imageDone(ck string, ok, skip bool) {
	if ck == "" {
		return
	}
	delete(s.imgFetching, ck)
	switch {
	case ok:
		delete(s.imgFailed, ck)
	case !skip:
		s.noteImageFailure(ck, s.now())
	}
}

// wakeImageWaiters starts what waited for a fetch that ended: queued song
// fetches and the rows of the result sets. Callers hold mu.
func (s *Source) wakeImageWaiters(sess *session) {
	s.startSongFetches()
	for _, set := range []*resultSet{s.search.cur, s.search.prev} {
		if set != nil {
			s.startSearchCovers(sess, set)
		}
	}
}
