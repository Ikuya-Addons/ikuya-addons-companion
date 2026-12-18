package spicetify

import (
	"errors"
	"slices"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// Source answers song-covers requests.
var _ media.SongCoverSource = (*Source)(nil)

const (
	// maxSongCells is how many prepared cells of song pictures are kept at
	// once, about 3 MB; the oldest go first. A picture dropped here is read
	// from the disk cache the next time it is wanted.
	maxSongCells = 48

	// maxImageFailures bounds the remembered failures of every route.
	maxImageFailures = 256

	// imageDiskKey stands in for the address of the disk cache's files, so
	// that a picture shares one file whichever route fetched it, named by
	// the picture's identity alone.
	imageDiskKey = "image"
)

// ErrUnknownSong is what a player's answer to a cover request wraps when it
// no longer remembers the song: it forgot the page the song came from, which
// is not the same as the song having no picture.
var ErrUnknownSong = errors.New("spicetify: the player no longer knows this song")

// songWant is a song picture to fetch: its identity and the track to ask it
// by.
type songWant struct{ ck, id string }

// pageState says what the kept pages hold for one song of a list.
type pageState int

const (
	pageNone   pageState = iota // no page holds the song
	pageFailed                  // a page that failed holds its place, still remembered
	pageStale                   // a page holds it, but is older than pageTTL
	pageLive                    // a page holds it
)

// pageHolding returns the page of the list uri that holds song idx and the
// first row of that page, or how the song stands when none does. A live page
// is preferred to an expired one. Callers hold mu.
func (s *Source) pageHolding(uri string, idx int, now time.Time) (e pageEntry, first int, state pageState) {
	for k, p := range s.lib.pages {
		if k.uri != uri || k.offset > idx {
			continue
		}
		if p.failed {
			if p.live(now) && idx < k.offset+protocol.MaxListRows && state == pageNone {
				state = pageFailed
			}
			continue
		}
		if idx >= k.offset+len(p.ids) {
			continue
		}
		if p.live(now) {
			return p, k.offset, pageLive
		}
		if state < pageStale {
			e, first, state = p, k.offset, pageStale
		}
	}
	return e, first, state
}

// alignedPage is the key of the page a read of song idx starts: pages are read
// in blocks of protocol.MaxListRows.
func alignedPage(uri string, idx int) pageKey {
	return pageKey{uri, idx / protocol.MaxListRows * protocol.MaxListRows}
}

// SongCovers answers a song-covers request from what is kept; it never waits
// for the extension. For each song row from req.Offset on (at most
// protocol.MaxSongCoverRows) it names the album picture's identity and, unless
// held says the art store has it already, the prepared cell. A picture that is
// not known yet is fetched, once however many songs and lists want it, and
// counts in Pending; the game asks again while any is pending. held is called
// only here, on the caller's goroutine, once per picture and while no lock of
// the Source is held: what it needs is copied out first.
func (s *Source) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	s.mu.Lock()
	out, wants := s.planSongCovers(req)
	s.mu.Unlock()
	if len(wants) == 0 {
		return out
	}
	heldKeys := make(map[string]bool, len(wants))
	for _, w := range wants {
		if _, asked := heldKeys[w.ck]; !asked {
			heldKeys[w.ck] = held != nil && held(w.ck)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess == nil {
		// The connection ended while held ran: nothing is known yet, not "none".
		return protocol.SongCoverAnswer{Item: req.Item, Offset: req.Offset, Status: protocol.ListNone}
	}
	s.songQueue = nil // what is wanted is what this ask names
	now := s.now()
	for _, w := range wants {
		pic, pending := s.songPicture(w.ck, w.id, heldKeys[w.ck], now)
		out.Rows[w.row] = pic
		if pending {
			out.Pending++
		}
	}
	return out
}

// rowWant is a song row of an answer whose picture is still to be resolved.
type rowWant struct {
	row int
	songWant
}

// planSongCovers finds the list and the rows a request names and starts the
// page reads it needs; the rows whose pictures are known by identity come back
// as wants. Callers hold mu.
func (s *Source) planSongCovers(req protocol.ListRequest) (protocol.SongCoverAnswer, []rowWant) {
	out := protocol.SongCoverAnswer{Item: req.Item, Offset: req.Offset}
	var uri string
	var kind byte
	switch req.Kind {
	case protocol.ListSongCovers:
		if s.sess == nil || !s.lib.has {
			out.Status = protocol.ListNone
			return out, nil
		}
		out.Rev = s.lib.rev
		if req.Rev != s.lib.rev {
			out.Status = protocol.ListStale
			return out, nil
		}
		if int(req.Item) >= len(s.lib.items) {
			out.Status = protocol.ListFailed
			return out, nil
		}
		uri, kind = s.lib.items[req.Item].uri, s.lib.items[req.Item].kind
	case protocol.ListSearchSongCovers:
		set, status := s.searchSetFor(req.Rev, &out.Rev)
		if set == nil {
			out.Status = status
			return out, nil
		}
		if int(req.Item) >= len(set.items) {
			out.Status = protocol.ListFailed
			return out, nil
		}
		uri, kind = set.items[req.Item].uri, set.items[req.Item].kind
		if !protocol.RowIsAlbum(kind) && kind != protocol.RowPlaylist {
			out.Status = protocol.ListFailed
			return out, nil
		}
	default:
		out.Status = protocol.ListNone
		return out, nil
	}
	return s.songCoversOf(out, uri, protocol.RowIsAlbum(kind), int(req.Offset))
}

// songCoversOf answers for the songs of the list uri from song offset on, but
// for the pictures of rows that have an identity, which it returns as wants.
// Callers hold mu.
func (s *Source) songCoversOf(out protocol.SongCoverAnswer, uri string, album bool, offset int) (protocol.SongCoverAnswer, []rowWant) {
	now := s.now()
	var wants []rowWant
	e, first, state := s.pageHolding(uri, offset, now)
	if state == pageNone {
		// The end of a list is held by no page, but the last one says so.
		if p, ok := s.lib.pages[alignedPage(uri, offset)]; ok && !p.failed && p.live(now) && offset >= p.total {
			e, state = p, pageLive
		}
	}
	switch state {
	case pageNone:
		out.Status = protocol.ListLoading
		if !s.startFetch(alignedPage(uri, offset)) {
			out.Status = protocol.ListFailed
		}
		return out, nil
	case pageFailed:
		out.Status = protocol.ListFailed
		return out, nil
	}
	if offset > e.total {
		out.Status = protocol.ListFailed
		return out, nil
	}
	out.Status = protocol.ListOK
	count := min(protocol.MaxSongCoverRows, e.total-offset)
	out.Rows = make([]protocol.SongPicture, count)
	if album {
		return out, nil // the game does not ask for albums; an answer of none keeps it sure
	}
	for j := range count {
		i := offset + j
		if i < first || i >= first+len(e.ids) {
			e, first, state = s.pageHolding(uri, i, now)
		}
		switch state {
		case pageLive:
			ck, id := "", ""
			if k := i - first; k < len(e.ids) {
				id = e.ids[k]
				if k < len(e.cks) {
					ck = e.cks[k]
				}
			}
			if ck == "" || id == "" {
				continue
			}
			wants = append(wants, rowWant{j, songWant{ck, id}})
		case pageStale:
			out.Pending++
			s.startFetch(alignedPage(uri, i))
		default:
			// A page read that does not hold the song says it is not there; a
			// page that was forgotten or never read is read now.
			if p, ok := s.lib.pages[alignedPage(uri, i)]; ok && p.live(now) {
				continue
			}
			out.Pending++
			s.startFetch(alignedPage(uri, i))
		}
	}
	return out, wants
}

// songPicture resolves the picture of identity ck, which the song id has, in
// the order that spends the least: the art store already has it (nothing to
// send), a cell is kept for it, another route holds the same picture, a fetch
// is under way, one failed lately; only then is one started. pending is true
// while the answer is still to come. Callers hold mu.
func (s *Source) songPicture(ck, id string, held bool, now time.Time) (pic protocol.SongPicture, pending bool) {
	if held {
		// The bytes stay in the cache, bounded by maxSongCells: a new game
		// load starts with an empty store, and a list cover of the same
		// picture needs them for its own sheet, and neither should cost a
		// second download.
		return protocol.SongPicture{Key: ck}, false
	}
	if cell := s.cellForKey(ck); cell != nil {
		if _, kept := s.songCells[ck]; !kept {
			s.storeSongCell(ck, cell)
		}
		return protocol.SongPicture{Key: ck, Cell: cell}, false
	}
	if s.imgFetching[ck] {
		return protocol.SongPicture{}, true
	}
	if s.failedLately(ck, now) {
		return protocol.SongPicture{}, false
	}
	w := songWant{ck, id}
	if len(s.songFetching) < coverWorkers {
		return protocol.SongPicture{}, s.launchSong(w)
	}
	if !slices.Contains(s.songQueue, w) {
		s.songQueue = append(s.songQueue, w)
	}
	return protocol.SongPicture{}, true
}

// cellForKey returns the prepared cell of the picture of identity ck from any
// place that holds it: a song's cell, a library cover or a result's cover; nil
// when none does. The bytes are shared, never changed. Callers hold mu.
func (s *Source) cellForKey(ck string) []byte {
	if ck == "" {
		return nil
	}
	if c, ok := s.songCells[ck]; ok {
		return c
	}
	if uri, ok := s.covers.byKey[ck]; ok {
		if e, ok := s.covers.entries[uri]; ok && e.ck == ck && e.cover != nil {
			return e.cover
		}
	}
	for _, set := range []*resultSet{s.search.cur, s.search.prev} {
		if set == nil {
			continue
		}
		if i, ok := set.byKey[ck]; ok && i < len(set.cells) && set.cells[i].state == cellDone && set.cells[i].cover != nil {
			return set.cells[i].cover
		}
	}
	return nil
}

// storeSongCell keeps the cell of identity ck, dropping the oldest when the
// cache is full. Callers hold mu.
func (s *Source) storeSongCell(ck string, cell []byte) {
	if _, kept := s.songCells[ck]; kept {
		return
	}
	for len(s.songOrder) >= maxSongCells {
		delete(s.songCells, s.songOrder[0])
		s.songOrder = s.songOrder[1:]
	}
	if s.songCells == nil {
		s.songCells = map[string][]byte{}
	}
	s.songCells[ck] = cell
	s.songOrder = append(s.songOrder, ck)
}

// failedLately reports whether fetching the picture of identity ck failed less
// than coverRetry ago; an older failure is forgotten. Callers hold mu.
func (s *Source) failedLately(ck string, now time.Time) bool {
	at, failed := s.imgFailed[ck]
	if failed && now.Sub(at) >= coverRetry {
		delete(s.imgFailed, ck)
		return false
	}
	return failed
}

// noteImageFailure remembers that fetching the picture of identity ck failed
// at now, by whatever route. Callers hold mu.
func (s *Source) noteImageFailure(ck string, now time.Time) {
	if s.imgFailed == nil {
		s.imgFailed = map[string]time.Time{}
	}
	if len(s.imgFailed) >= maxImageFailures {
		for k, at := range s.imgFailed {
			if now.Sub(at) >= coverRetry {
				delete(s.imgFailed, k)
			}
		}
		if len(s.imgFailed) >= maxImageFailures {
			clear(s.imgFailed)
		}
	}
	s.imgFailed[ck] = now
}

// dropSongFetches forgets every fetch under way of a connection that ended or
// was replaced (library covers, results' covers' marks and songs): their ends
// find another session and leave everything alone. Cells
// and failures stay; they belong to no connection. Callers hold mu.
func (s *Source) dropSongFetches() {
	s.covers.fetching, s.covers.loading = nil, nil
	s.songFetching = nil
	s.imgFetching = nil
	s.songQueue = nil
}

// launchSong starts fetching the picture w on a goroutine of the server. It
// reports false when the server is closing. Callers hold mu.
func (s *Source) launchSong(w songWant) bool {
	sess, disk := s.sess, s.disk
	if sess == nil || !s.spawn(func() { s.fetchSong(sess, disk, w) }) {
		return false
	}
	if s.songFetching == nil {
		s.songFetching = map[string]bool{}
	}
	s.songFetching[w.ck] = true
	s.markImage(w.ck)
	return true
}

// startSongFetches starts queued fetches until coverWorkers are under way or
// the queue is empty, skipping any a cell or another fetch has answered since.
// Callers hold mu.
func (s *Source) startSongFetches() {
	for len(s.songFetching) < coverWorkers && len(s.songQueue) > 0 {
		w := s.songQueue[0]
		s.songQueue = s.songQueue[1:]
		if s.imgFetching[w.ck] || s.failedLately(w.ck, s.now()) || s.cellForKey(w.ck) != nil {
			continue
		}
		if !s.launchSong(w) {
			return
		}
	}
}

// forgetSong handles the player saying it no longer knows song w: it read the
// page the song came from long enough ago to have dropped it. The kept pages
// that hold the song go, so the next request reads one again, which teaches
// the player the song, and the picture is asked for after that. It reports
// true when no failure is to be recorded. A song the player does not know
// right after such a read is an ordinary failure, which ends the loop. Callers
// hold mu.
func (s *Source) forgetSong(w songWant) bool {
	if s.songForgotten[w.ck] {
		delete(s.songForgotten, w.ck)
		return false
	}
	if s.songForgotten == nil || len(s.songForgotten) >= maxImageFailures {
		s.songForgotten = map[string]bool{}
	}
	s.songForgotten[w.ck] = true
	for k, p := range s.lib.pages {
		if slices.Contains(p.ids, w.id) {
			delete(s.lib.pages, k)
		}
	}
	return true
}

// fetchSong gets the picture of w.ck: from the disk cache when it holds one,
// from the player otherwise by asking for the cover of one song of the album.
// It keeps the prepared cell (or the failure), writes a fetched picture to the
// disk cache, and starts what waits. It holds no lock while it waits.
func (s *Source) fetchSong(sess *session, disk *diskCovers, w songWant) {
	var cover, raw []byte
	tl := s.stamp()
	r := disk.load(imageDiskKey, w.ck)
	loaded := since(tl)
	if r != nil {
		td := s.stamp()
		cover = art.PrepareCell(r)
		s.coverEvent("songs", "disk", loaded, since(td), cover != nil, len(r))
		if cover == nil {
			disk.remove(imageDiskKey, w.ck)
		}
	}
	fromDisk := cover != nil
	forgotten := false
	if cover == nil {
		tf := s.stamp()
		if r, err := s.exchange(sess, "cover", map[string]any{"uri": trackURIPrefix + w.id}, coverTimeout); err == nil && r.err == nil {
			fetched := since(tf)
			td := s.stamp()
			cover, raw = art.PrepareCell(r.image), r.image
			s.coverEvent("songs", "page", fetched, since(td), cover != nil, len(raw))
		} else {
			s.coverEvent("songs", "page", since(tf), 0, false, 0)
			if err == nil && errors.Is(r.err, ErrUnknownSong) {
				forgotten = true
			}
		}
	}
	s.mu.Lock()
	if s.sess != sess {
		// A connection that ended is not the picture's fault: keep nothing,
		// so the next connection asks again.
		s.mu.Unlock()
		return
	}
	delete(s.songFetching, w.ck)
	if cover != nil {
		s.storeSongCell(w.ck, cover)
		delete(s.songForgotten, w.ck)
	}
	s.imageDone(w.ck, cover != nil, forgotten && s.forgetSong(w))
	s.wakeImageWaiters(sess)
	s.startCoverFetches()
	idle := len(s.songFetching) == 0 && len(s.covers.fetching) == 0
	s.mu.Unlock()
	if cover != nil && !fromDisk {
		disk.store(imageDiskKey, w.ck, raw)
	}
	if idle {
		s.trimMemory() // the last fetch of a burst is done
	}
}
