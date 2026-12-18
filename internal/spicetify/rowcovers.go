package spicetify

import (
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// Source answers row-covers requests.
var _ media.RowCoverSource = (*Source)(nil)

// rowRef is a row of an answer whose picture is still to be resolved: its
// place in the answer, its place among the library's or the set's rows and
// the identity of its picture.
type rowRef struct {
	row, idx int
	ck       string
}

// rowPlan is a request read under the lock: the answer so far (its status,
// and empty pictures for every row) and the rows that have a picture to
// resolve. set is the result set of a ListSearchCovers request, nil for the
// library.
type rowPlan struct {
	out  protocol.RowCoverAnswer
	set  *resultSet
	refs []rowRef
}

// rowOwn is what the row's own route (a library entry, a result's cell) knows
// of its picture.
type rowOwn struct {
	cell   []byte // the prepared cell, nil when the route has none
	failed bool   // fetching it failed and the pause is not over
	busy   bool   // the route is fetching it now
}

// RowCovers answers a covers request by the identity of each row's picture
// rather than by sheet: for each library row (ListCovers) or row of the
// current result set (ListSearchCovers) from req.Offset on, at most
// protocol.MaxCoverRows, it names the picture's identity and, unless held says
// the art store has it already or will place no picture of it (its room is
// used up), the prepared cell. A row that has no picture,
// or whose picture failed lately, is answered empty and is not pending; a
// picture that is not known yet is fetched, once however many rows and songs
// want it, and counts in Pending, and the game asks again while any is
// pending. No sheet is built. held is called only here, on the caller's
// goroutine, once per picture and while no lock of the Source is held: what it
// needs is copied out first.
func (s *Source) RowCovers(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	s.mu.Lock()
	plan := s.planRowCovers(req)
	s.mu.Unlock()
	if len(plan.refs) == 0 {
		return plan.out
	}
	heldKeys := make(map[string]bool, len(plan.refs))
	for _, ref := range plan.refs {
		if _, asked := heldKeys[ref.ck]; !asked {
			heldKeys[ref.ck] = held != nil && held(ref.ck)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// What held ran for may have changed: the request is read again, and a
	// key that was not asked about is taken as not held.
	plan = s.planRowCovers(req)
	if plan.out.Status != protocol.ListOK {
		return plan.out
	}
	now := s.now()
	fetch := false
	for _, ref := range plan.refs {
		var own rowOwn
		if plan.set != nil {
			own = resultOwn(plan.set.cells[ref.idx], now)
		} else {
			own = s.libraryOwn(s.lib.items[ref.idx].uri, ref.ck, now)
		}
		pic, pending, start := s.resolveRow(ref.ck, heldKeys[ref.ck], own, now)
		plan.out.Rows[ref.row] = pic
		if pending {
			plan.out.Pending++
		}
		fetch = fetch || start
	}
	switch {
	case !fetch:
	case plan.set != nil:
		plan.set.wantFrom = int(req.Offset)
		plan.set.wantTo = int(req.Offset) + len(plan.out.Rows)
		s.startSearchCovers(s.sess, plan.set)
	default:
		s.covers.asked = coverAsk{has: true, rev: req.Rev, offset: int(req.Offset), count: len(plan.out.Rows), rowsFirst: true}
		s.startCoverFetches()
	}
	return plan.out
}

// planRowCovers finds the rows a request names. It changes nothing. Callers
// hold mu.
func (s *Source) planRowCovers(req protocol.ListRequest) rowPlan {
	p := rowPlan{out: protocol.RowCoverAnswer{Offset: req.Offset}}
	var items []libItem
	switch req.Kind {
	case protocol.ListCovers:
		if s.sess == nil || !s.lib.has {
			p.out.Status = protocol.ListNone
			return p
		}
		p.out.Rev = s.lib.rev
		if req.Rev != s.lib.rev {
			p.out.Status = protocol.ListStale
			return p
		}
		items = s.lib.items
	case protocol.ListSearchCovers:
		set, status := s.searchSetFor(req.Rev, &p.out.Rev)
		if set == nil {
			p.out.Status = status
			return p
		}
		p.set, items = set, set.items
	default:
		p.out.Status = protocol.ListNone
		return p
	}
	if int(req.Offset) > len(items) {
		p.out.Status = protocol.ListFailed
		return p
	}
	p.out.Status = protocol.ListOK
	count := min(protocol.MaxCoverRows, len(items)-int(req.Offset))
	p.out.Rows = make([]protocol.SongPicture, count)
	for j := range count {
		it := items[int(req.Offset)+j]
		if it.art && it.ck != "" {
			p.refs = append(p.refs, rowRef{row: j, idx: int(req.Offset) + j, ck: it.ck})
		}
	}
	return p
}

// libraryOwn is what the library's cache knows of the cover of uri, whose
// picture has the identity ck. Callers hold mu.
func (s *Source) libraryOwn(uri, ck string, now time.Time) rowOwn {
	own := rowOwn{busy: s.covers.fetching[uri] || s.covers.loading[uri]}
	if e, ok := s.covers.entries[uri]; ok && e.ck == ck {
		own.cell = e.cover
		own.failed = e.failed && e.cover == nil && now.Sub(e.at) < coverRetry
	}
	return own
}

// resultOwn is what a result's cell knows of its picture.
func resultOwn(c resultCell, now time.Time) rowOwn {
	switch {
	case c.state == cellBusy:
		return rowOwn{busy: true}
	case c.state != cellDone:
		return rowOwn{}
	case c.cover != nil:
		return rowOwn{cell: c.cover}
	}
	return rowOwn{failed: !c.retryable(now)}
}

// resolveRow resolves the picture of identity ck for a row of the library or of
// a result set, in the order that spends the least: the art store already has
// it (named, no bytes), the row's own route or another place has the cell, the
// row's own fetch failed lately (empty, not pending), a fetch of the picture
// is under way (pending), it failed lately by another route (empty), and only
// then a fetch is wanted: pending, and start says the caller is to start it.
// Callers hold mu.
func (s *Source) resolveRow(ck string, held bool, own rowOwn, now time.Time) (pic protocol.SongPicture, pending, start bool) {
	if held {
		return protocol.SongPicture{Key: ck}, false, false
	}
	cell := own.cell
	if cell == nil {
		cell = s.cellForKey(ck)
	}
	if cell != nil {
		return protocol.SongPicture{Key: ck, Cell: cell}, false, false
	}
	switch {
	case own.failed:
		return protocol.SongPicture{}, false, false
	case own.busy || s.imgFetching[ck]:
		return protocol.SongPicture{}, true, false
	case s.failedLately(ck, now):
		return protocol.SongPicture{}, false, false
	}
	return protocol.SongPicture{}, true, true
}
