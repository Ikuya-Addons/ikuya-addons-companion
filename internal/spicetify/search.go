package spicetify

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// searchTimeout is how long a search or an artist page may take before its
// result set counts as failed. A variable so tests can shorten it.
var searchTimeout = 6 * time.Second

// Result set statuses.
const (
	searchLoading byte = iota
	searchOK
	searchFailed
)

// Cover cell states of a result row.
const (
	cellNone byte = iota
	cellBusy
	cellDone // cover is nil when the picture could not be had
)

type resultCell struct {
	state byte
	cover []byte
	at    time.Time // when a cell was left without a picture
}

// retryable reports whether the cell was left without a picture, and long
// enough ago that it is to be tried again.
func (c resultCell) retryable(now time.Time) bool {
	return c.state == cellDone && c.cover == nil && now.Sub(c.at) >= coverRetry
}

// resultSet is the rows of one search, or of one artist's page, and what is
// known of their covers. The covers are kept here, per set, and never in the
// library's cache: a search cannot evict a library cover or disturb a library
// sheet, and a set that is dropped takes its covers with it. Source.mu guards
// every field.
//
// origin (the query text, or the artist's address) is kept only so a set can be
// told from another; it is never logged.
type resultSet struct {
	rev      uint8
	status   byte
	byArtist bool
	origin   string
	suggest  bool // a suggestion set: at most maxSuggestRows rows, best match first
	items    []libItem

	cells    []resultCell   // parallel to items
	byKey    map[string]int // picture identity to the first row that has it
	asked    bool           // the game asked for this set's covers
	wantFrom int            // the rows [wantFrom, wantTo) are fetched before the others
	wantTo   int
	fetching int          // covers under way
	cgen     uint64       // goes up whenever a cell changes
	sheets   []builtSheet // most recent first

	// began and bumped are when the command that made the set arrived and how
	// long making the set (the revision bump) took; zero unless timing is on.
	began  time.Time
	bumped time.Duration
}

// searchState holds the current result set and the one before it, which Back
// shows again. The revision counter outlives the sets (and the connection) so a
// number is never reused for a different set.
type searchState struct {
	last      uint8
	cur, prev *resultSet
}

// begin makes a new loading set current. A query forgets everything before it;
// an artist's page keeps the set it was opened from as the one Back returns to.
func (st *searchState) begin(origin string, byArtist bool) *resultSet {
	set := &resultSet{rev: st.bump(), status: searchLoading, byArtist: byArtist, origin: origin}
	if byArtist {
		// An artist opened from another artist's page goes back to the
		// results the first one was opened from, not through each page.
		if st.cur == nil || !st.cur.byArtist {
			st.prev = st.cur
		}
	} else {
		st.prev = nil
	}
	st.cur = set
	return set
}

// bump returns the next revision, skipping 0.
func (st *searchState) bump() uint8 {
	st.last = st.last%255 + 1
	return st.last
}

func (st *searchState) drop() { st.cur, st.prev = nil, nil }

// uris lists the addresses of every row of the held sets.
func (st *searchState) uris() []string {
	var out []string
	for _, set := range []*resultSet{st.cur, st.prev} {
		if set == nil {
			continue
		}
		for _, it := range set.items {
			out = append(out, it.uri)
		}
	}
	return out
}

// keepLists drops the pages and fetches of lists that are neither in the
// library items nor in a held result set. Pages are keyed by the list's
// address, so a page stays right when a row moves. Callers hold mu.
func (s *Source) keepLists(items []libItem) {
	have := make(map[string]bool, len(items))
	for _, it := range items {
		have[it.uri] = true
	}
	for _, u := range s.search.uris() {
		have[u] = true
	}
	for k := range s.lib.pages {
		if !have[k.uri] {
			delete(s.lib.pages, k)
		}
	}
	for k := range s.lib.inflight {
		if !have[k.uri] {
			delete(s.lib.inflight, k)
		}
	}
}

var (
	errNoSearch    = fmt.Errorf("%w: the extension cannot search", media.ErrUnsupported)
	errSearchStale = fmt.Errorf("%w: the search results changed", media.ErrQueueChanged)
)

// doSearch runs a CmdSearch. It answers at once: a query or an artist opens a
// new loading set (so the game can see the new revision and ask for it) and the
// extension is asked on a goroutine of the server; the set turns ok or failed
// when the answer comes or searchTimeout passes.
func (s *Source) doSearch(c protocol.Command) error {
	began := s.stamp()
	s.mu.Lock()
	sess := s.sess
	switch {
	case sess == nil:
		s.mu.Unlock()
		return errNotConnected
	case !s.hasState || !s.st.canSearch:
		s.mu.Unlock()
		return errNoSearch
	}
	var set *resultSet
	var name string
	var arg map[string]any
	switch c.SearchOp {
	case protocol.SearchOpQuery:
		q := strings.TrimSpace(c.Text)
		if q == "" {
			s.search.drop()
			s.keepLists(s.lib.items)
			s.mu.Unlock()
			s.tick()
			return nil
		}
		set = s.search.begin(q, false)
		name, arg = "search", map[string]any{"query": q}
	case protocol.SearchOpSuggest:
		q := strings.TrimSpace(c.Text)
		if q == "" {
			s.mu.Unlock()
			return fmt.Errorf("%w: a suggestion needs text", media.ErrUnsupported)
		}
		set = s.search.begin(q, false)
		set.suggest = true
		name, arg = "search", map[string]any{"query": q, "suggest": true}
	case protocol.SearchOpArtist:
		cur := s.search.cur
		if cur == nil || cur.status != searchOK || int(c.Item) >= len(cur.items) || cur.items[c.Item].kind != protocol.RowArtist {
			s.mu.Unlock()
			return fmt.Errorf("%w: row %d is not an artist of the current results", media.ErrQueueChanged, c.Item)
		}
		uri := cur.items[c.Item].uri
		set = s.search.begin(uri, true)
		name, arg = "artist", map[string]any{"uri": uri}
	case protocol.SearchOpBack:
		prev := s.search.prev
		if prev == nil {
			s.mu.Unlock()
			return fmt.Errorf("%w: no earlier results to go back to", media.ErrQueueChanged)
		}
		// The earlier set is shown again, as it was, under a new revision.
		prev.rev = s.search.bump()
		s.search.cur, s.search.prev = prev, nil
		s.keepLists(s.lib.items)
		s.mu.Unlock()
		s.tick()
		return nil
	default:
		s.mu.Unlock()
		return fmt.Errorf("spicetify: unknown search op %d", c.SearchOp)
	}
	s.keepLists(s.lib.items)
	set.began, set.bumped = began, since(began)
	if !s.spawn(func() { s.runSearch(sess, set, name, arg) }) {
		set.status = searchFailed
	}
	s.mu.Unlock()
	s.tick()
	return nil
}

// runSearch asks the extension and settles the set. A set the game has moved on
// from is still settled (nothing reads it); one from an older connection is not.
func (s *Source) runSearch(sess *session, set *resultSet, name string, arg any) {
	tf := s.stamp()
	r, err := s.exchange(sess, name, arg, searchTimeout)
	fetched := since(tf)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess != sess || set.status != searchLoading {
		return
	}
	if s.tm != nil {
		kind := "query"
		switch {
		case set.byArtist:
			kind = "artist"
		case set.suggest:
			kind = "suggest"
		}
		s.tm.Begin("search").Word("kind", kind).Ms("ms", fetched).Int("rows", int64(len(r.search))).Bool("ok", err == nil && r.err == nil).
			Ms("bumpMs", set.bumped).Ms("readyMs", since(set.began)).End()
	}
	if err != nil || r.err != nil || (set != s.search.cur && set != s.search.prev) {
		// A set the game has moved past keeps none of its answer.
		set.status = searchFailed
		return
	}
	set.items = r.search
	if set.suggest {
		if !r.ordered {
			set.items = rankSuggestions(set.items, set.origin)
		}
		set.items = set.items[:min(len(set.items), maxSuggestRows)]
	}
	set.cells = make([]resultCell, len(set.items))
	set.byKey = map[string]int{}
	for i, it := range set.items {
		if _, seen := set.byKey[it.ck]; it.ck != "" && !seen {
			set.byKey[it.ck] = i
		}
	}
	set.status = searchOK
	s.keepLists(s.lib.items)
	// The pictures are fetched ahead of the game's ask, which follows the rows
	// by a few link frames. Only memory is spent: a sheet, and with it one of
	// the game's art files, is made when the game asks.
	s.startSearchCovers(sess, set)
}

// searchPlayWire resolves a CmdSearchPlay to the extension's command, from the
// result set at the revision the game saw. A revision or row that is no longer
// there is refused with media.ErrQueueChanged, which the engine keeps out of
// the default log.
func (s *Source) searchPlayWire(c protocol.Command) (string, any, *session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.sess == nil:
		return "", nil, nil, errNotConnected
	case !s.hasState || !s.st.canSearch:
		return "", nil, nil, errNoSearch
	}
	cur := s.search.cur
	if cur == nil || cur.status != searchOK || cur.rev != c.SearchRev {
		return "", nil, nil, errSearchStale
	}
	if int(c.Item) >= len(cur.items) {
		return "", nil, nil, fmt.Errorf("%w: row %d", errSearchStale, c.Item)
	}
	it := cur.items[c.Item]
	switch it.kind {
	case protocol.RowSong:
		if c.Track != protocol.PlayFromTop {
			return "", nil, nil, fmt.Errorf("spicetify: a song row takes no song index (%d)", c.Track)
		}
		id := trackIDOf(it.uri)
		if id == "" {
			return "", nil, nil, errors.New("spicetify: bad track id")
		}
		if c.Action == protocol.SearchActQueue {
			return "queueTrack", map[string]any{"uri": it.uri}, s.sess, nil
		}
		return "playTrack", map[string]any{"uri": it.uri, "positionMs": int64(0)}, s.sess, nil
	case protocol.RowAlbum, protocol.RowPlaylist, protocol.RowSingle, protocol.RowCompilation, protocol.RowAppearsOn:
		if c.Action == protocol.SearchActQueue {
			if c.Track == protocol.PlayFromTop {
				return "", nil, nil, fmt.Errorf("%w: a list cannot be added to the queue", media.ErrUnsupported)
			}
			id, ok := s.pagedTrackID(it.uri, int(c.Track))
			if !ok {
				return "", nil, nil, fmt.Errorf("%w: song %d of a list is not known", errSearchStale, c.Track)
			}
			return "queueTrack", map[string]any{"uri": trackURIPrefix + id}, s.sess, nil
		}
		arg := map[string]any{"uri": it.uri}
		if c.Track != protocol.PlayFromTop {
			if total, known := s.knownTotal(it.uri); known && int(c.Track) >= total {
				return "", nil, nil, fmt.Errorf("%w: song %d of %d", errSearchStale, c.Track, total)
			}
			arg["index"] = int(c.Track)
		}
		return "playList", arg, s.sess, nil
	}
	return "", nil, nil, fmt.Errorf("%w: an artist cannot be played", media.ErrUnsupported)
}

// pagedTrackID is the track id of song idx of the list uri, read from the
// pages kept; ok is false when no kept page holds it or it has no address.
// Callers hold mu.
func (s *Source) pagedTrackID(uri string, idx int) (string, bool) {
	now := s.now()
	for k, e := range s.lib.pages {
		if k.uri != uri || e.failed || !e.live(now) || k.offset > idx {
			continue
		}
		if i := idx - k.offset; i < len(e.ids) && e.ids[i] != "" {
			return e.ids[i], true
		}
	}
	return "", false
}

// knownTotal is how many songs the list uri holds, when a page of it is kept.
// Callers hold mu.
func (s *Source) knownTotal(uri string) (int, bool) {
	now := s.now()
	for k, e := range s.lib.pages {
		if k.uri == uri && !e.failed && e.live(now) {
			return e.total, true
		}
	}
	return 0, false
}

// searchList answers a ListSearch, ListSearchTracks or ListSearchTrackID request from the current
// set; it never waits for the extension. Callers hold mu.
func (s *Source) searchList(req protocol.ListRequest, out protocol.List) protocol.List {
	set, status := s.searchSetFor(req.Rev, &out.Rev)
	if set == nil {
		out.Status = status
		return out
	}
	switch req.Kind {
	case protocol.ListSearch:
		out.Total = protocol.ClampU16(len(set.items))
		if req.Item == protocol.SearchWithCovers {
			set.asked = true // the game wants the covers with the rows
		}
		if int(req.Offset) > len(set.items) {
			out.Status = protocol.ListFailed
			return out
		}
		for i := int(req.Offset); i < min(len(set.items), int(req.Offset)+protocol.MaxListRows); i++ {
			it := set.items[i]
			out.Index = append(out.Index, protocol.IndexRow{Kind: it.kind, Name: it.name, Sub: it.sub, Count: it.count})
			var sheet []byte
			if set.asked {
				var pending bool
				if sheet, pending = s.searchSheetFor(set, i); pending {
					out.CoversPending++
				}
			}
			out.IndexCovers = append(out.IndexCovers, sheet)
			out.IndexKeys = append(out.IndexKeys, it.ck)
		}
		if out.CoversPending > 0 {
			s.startSearchCovers(s.sess, set)
		}
	case protocol.ListSearchTracks:
		if int(req.Item) >= len(set.items) {
			out.Status = protocol.ListFailed
			return out
		}
		if it := set.items[req.Item]; !protocol.RowIsAlbum(it.kind) && it.kind != protocol.RowPlaylist {
			out.Status = protocol.ListFailed
			return out
		}
		return s.pageList(out, set.items[req.Item].uri)
	case protocol.ListSearchTrackID:
		if int(req.Item) >= len(set.items) {
			out.Status = protocol.ListFailed
			return out
		}
		it := set.items[req.Item]
		switch {
		case it.kind == protocol.RowSong:
			// A song row is the song: its own id (none when it has no address),
			// whatever the offset.
			out.TrackID = trackIDOf(it.uri)
		case protocol.RowIsAlbum(it.kind) || it.kind == protocol.RowPlaylist:
			return s.listTrackID(out, it.uri, int(req.Offset))
		default:
			out.Status = protocol.ListFailed
		}
	default:
		out.Status = protocol.ListNone
	}
	return out
}

// searchSetFor returns the current set when it can answer a request made at
// revision rev, and otherwise nil with the status to answer. The revision it
// holds goes to *outRev, so a stale answer names the current one. Callers hold
// mu.
func (s *Source) searchSetFor(rev byte, outRev *byte) (*resultSet, byte) {
	set := s.search.cur
	if s.sess == nil || set == nil {
		return nil, protocol.ListNone
	}
	*outRev = set.rev
	switch {
	case rev != set.rev:
		return nil, protocol.ListStale
	case set.status == searchLoading:
		return nil, protocol.ListLoading
	case set.status == searchFailed:
		return nil, protocol.ListFailed
	}
	return set, protocol.ListOK
}

// searchCovers answers a ListSearchCovers request: the sheets of the current
// set's rows, in the library's form (row n is cell n%SheetCells of block
// n/SheetCells). The covers are being fetched since the set arrived; an ask
// starts whatever is not under way.
// Callers hold mu.
func (s *Source) searchCovers(req protocol.ListRequest) protocol.CoverAnswer {
	out := protocol.CoverAnswer{Offset: req.Offset}
	set, status := s.searchSetFor(req.Rev, &out.Rev)
	if set == nil {
		out.Status = status
		return out
	}
	if int(req.Offset) > len(set.items) {
		out.Status = protocol.ListFailed
		return out
	}
	set.asked = true
	for i := int(req.Offset); i < min(len(set.items), int(req.Offset)+protocol.MaxCoverRows); i++ {
		sheet, pending := s.searchSheetFor(set, i)
		if pending {
			out.Pending++
		}
		out.Covers = append(out.Covers, sheet)
		out.Keys = append(out.Keys, set.items[i].ck)
	}
	if out.Pending > 0 {
		s.startSearchCovers(s.sess, set)
	}
	return out
}

// searchSheetFor is sheetFor for a result set: the sheet that holds row idx's
// cover, nil while a cover of its block is still to come (pending) or when the
// row has none. The sheets are the set's own. Callers hold mu.
func (s *Source) searchSheetFor(set *resultSet, idx int) (sheet []byte, pending bool) {
	if idx < 0 || idx >= len(set.items) || !set.items[idx].art {
		return nil, false
	}
	now := s.now()
	block := idx / art.SheetCells
	first := block * art.SheetCells
	for n := first; n < min(len(set.items), first+art.SheetCells); n++ {
		if set.items[n].art && set.cells[n].retryable(now) {
			return nil, true // a cell left empty is tried again; the ask starts it
		}
	}
	if c := set.cells[idx]; c.state == cellDone && c.cover == nil {
		return nil, false // this row's cover failed lately: its cell is empty for now
	}
	for i, b := range set.sheets {
		if b.block != block || b.gen != set.cgen {
			continue
		}
		copy(set.sheets[1:i+1], set.sheets[:i])
		set.sheets[0] = b
		return b.data, false
	}
	var cells [art.SheetCells][]byte
	for n, it := range set.items[first:min(len(set.items), first+art.SheetCells)] {
		if !it.art {
			continue
		}
		c := set.cells[first+n]
		if c.state != cellDone {
			s.sheetPending(sheetWaitKey{search: true, rev: set.rev, block: block})
			return nil, true
		}
		cells[n] = c.cover
	}
	tb := s.stamp()
	b := builtSheet{block: block, gen: set.cgen, data: art.Sheet(cells[:])}
	if s.tm != nil {
		n := 0
		for _, it := range set.items[first:min(len(set.items), first+art.SheetCells)] {
			if it.art {
				n++
			}
		}
		s.sheetBuilt(sheetWaitKey{search: true, rev: set.rev, block: block}, n, since(tb), len(b.data))
	}
	set.sheets = slices.DeleteFunc(set.sheets, func(o builtSheet) bool { return o.block == block })
	set.sheets = append([]builtSheet{b}, set.sheets...)
	if len(set.sheets) > maxBuiltSheets {
		set.sheets = set.sheets[:maxBuiltSheets]
	}
	return b.data, false
}

// searchCoverWorkers is how many covers of a result set are fetched at once:
// a whole sheet's worth, since a sheet waits for the last of its cells and a
// set has at most a few dozen small pictures.
var searchCoverWorkers = art.SheetCells

// fetchOrder is the order in which a set's covers are fetched: the rows a
// pictures request asked for (wantFrom to wantTo) first, then every other row
// in order. A set no request has named starts at its first row.
func (set *resultSet) fetchOrder() []int {
	lo, hi := min(set.wantFrom, len(set.items)), min(set.wantTo, len(set.items))
	order := make([]int, 0, len(set.items))
	for i := lo; i < hi; i++ {
		order = append(order, i)
	}
	for i := range set.items {
		if i < lo || i >= hi {
			order = append(order, i)
		}
	}
	return order
}

// startSearchCovers starts fetching the set's covers, up to searchCoverWorkers
// at once, the rows a request asked for first, then the rows of the first block
// on. A cover held under the same
// identity (by the library, a song or another result) is taken from there,
// read only. A cell left empty by a failure is tried again once coverRetry has
// passed. A set that is no longer held fetches nothing more. Callers hold mu.
func (s *Source) startSearchCovers(sess *session, set *resultSet) {
	if set != s.search.cur && set != s.search.prev {
		return
	}
	now := s.now()
	order := set.fetchOrder()
	for set.fetching < searchCoverWorkers {
		idx := -1
		for _, i := range order {
			it := set.items[i]
			if set.cells[i].retryable(now) {
				set.cells[i] = resultCell{}
				set.cgen++
			}
			if !it.art || set.cells[i].state != cellNone {
				continue
			}
			if cell := s.cellForKey(it.ck); cell != nil {
				set.cells[i] = resultCell{state: cellDone, cover: cell}
				set.cgen++
				continue
			}
			if it.ck != "" {
				if s.imgFetching[it.ck] {
					continue // a fetch is bringing this picture; its end looks again
				}
				if at, bad := s.imgFailed[it.ck]; bad && now.Sub(at) < coverRetry {
					set.cells[i] = resultCell{state: cellDone, at: now}
					set.cgen++
					continue
				}
			}
			idx = i
			break
		}
		if idx < 0 {
			return
		}
		it := set.items[idx]
		set.cells[idx].state = cellBusy
		set.fetching++
		if !s.spawn(func() { s.fetchSearchCover(sess, set, idx) }) {
			set.cells[idx].state = cellNone
			set.fetching--
			return
		}
		s.markImage(it.ck)
	}
}

// fetchSearchCover gets the picture of result row idx, from the disk cache by
// identity when it holds one and from the extension otherwise, keeps it in the
// set, and starts the next. It holds no lock while it waits.
func (s *Source) fetchSearchCover(sess *session, set *resultSet, idx int) {
	it := set.items[idx] // the rows of an ok set never change
	s.mu.Lock()
	disk := s.disk
	s.mu.Unlock()
	var cover, raw []byte
	fromDisk := false
	if it.ck != "" {
		tl := s.stamp()
		r := disk.load(imageDiskKey, it.ck)
		loaded := since(tl)
		if r != nil {
			td := s.stamp()
			cover = art.PrepareCell(r)
			s.coverEvent("search", "disk", loaded, since(td), cover != nil, len(r))
			if cover == nil {
				disk.remove(imageDiskKey, it.ck)
			}
			fromDisk = cover != nil
		}
	}
	if cover == nil {
		tf := s.stamp()
		if r, err := s.exchange(sess, "cover", map[string]any{"uri": it.uri}, coverTimeout); err == nil && r.err == nil {
			fetched := since(tf)
			td := s.stamp()
			cover, raw = art.PrepareCell(r.image), r.image
			s.coverEvent("search", "page", fetched, since(td), cover != nil, len(raw))
		} else {
			s.coverEvent("search", "page", since(tf), 0, false, 0)
		}
	}
	s.mu.Lock()
	set.fetching--
	if s.sess != sess {
		s.mu.Unlock()
		return // a connection that ended is not the picture's fault
	}
	set.cells[idx] = resultCell{state: cellDone, cover: cover, at: s.now()}
	set.cgen++
	s.imageDone(it.ck, cover != nil, false)
	s.wakeImageWaiters(sess)
	s.startCoverFetches() // library rows of the same picture take it
	idle := set.fetching == 0
	s.mu.Unlock()
	if cover != nil && !fromDisk && it.ck != "" {
		disk.store(imageDiskKey, it.ck, raw)
	}
	if idle {
		s.trimMemory()
	}
}
