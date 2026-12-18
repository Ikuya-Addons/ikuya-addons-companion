package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// onRequest records a request for a slot not answered yet, for the state or
// (queue) for the queue. A repeat of the pending slot keeps its first-capture
// time; a different slot replaces it whatever its kind (the addon has moved on).
func (e *Engine) onRequest(m link.StripMessage, now time.Time, queue bool) {
	slot, err := link.ParseRequest(m.Payload)
	if err != nil {
		e.logLimited(now, "req", "engine: request: %v", err)
		return
	}
	if slot == 0 || slot <= e.highest {
		return // already answered, or older than something answered
	}
	if e.pending != nil && e.pending.slot == slot {
		return
	}
	e.pending = &pendingRequest{slot: slot, queue: queue, first: now}
	if e.d.Timing != nil {
		kind := "state"
		if queue {
			kind = "queue"
		}
		e.d.Timing.Begin("req").Word("kind", kind).Int("slot", int64(slot)).End()
	}
}

// onListRequest records a request for a page of the library, with the same
// slot rules as onRequest.
func (e *Engine) onListRequest(m link.StripMessage, now time.Time) {
	slot, req, err := protocol.ParseListRequest(m.Payload)
	if err != nil {
		e.logLimited(now, "req", "engine: request: %v", err)
		return
	}
	if slot == 0 || slot <= e.highest {
		return
	}
	if e.pending != nil && e.pending.slot == slot {
		return
	}
	e.pending = &pendingRequest{slot: slot, list: &req, first: now}
	if e.d.Timing != nil {
		e.d.Timing.Begin("req").Word("kind", listKindWord(req.Kind)).Int("slot", int64(slot)).
			Int("off", int64(req.Offset)).Int("item", int64(req.Item)).End()
	}
}

// servePending answers the pending request unless a command is still settling.
func (e *Engine) servePending(now time.Time) {
	p := e.pending
	if p == nil || !e.linked {
		return
	}
	if p.queue {
		e.serveQueue(p, now) // a queue is not a function of a command's outcome
		return
	}
	if p.list != nil {
		e.serveList(p, now) // nor is a library page
		return
	}
	if e.player != nil && e.cmdWait {
		if now.Sub(e.lastCmdAt) < CommandSettle {
			return
		}
		// The settle time ran out with no report from the player: the command
		// changed nothing we know of, so the addon's optimistic value may be
		// wrong and "no change" would leave it on screen. A seek is the
		// exception: a forced full state would snap the bar back while the app
		// catches up, and the real position arriving is its confirmation.
		// settleSeek corrects a seek the app ignored, SeekSettle later.
		e.cmdWait = false
		if e.lastCmd != protocol.CmdSeek {
			e.sender.Forget()
		}
	}
	if now.Before(p.retryAt) {
		return
	}
	// The addon dates a position by when it showed the request, so the answer
	// must carry the position as of then, not as of now: an answer held for a
	// command to settle would otherwise run the bar that much ahead.
	st := asOf(e.state(now), now, p.first)
	var t0 time.Time
	if e.d.Timing != nil {
		t0 = time.Now()
	}
	full, err := e.sender.Answer(p.slot, st, p.first)
	if err != nil {
		// Not marked answered: it stays pending and is retried every AnswerRetry.
		p.retryAt = now.Add(AnswerRetry)
		// Keyed by slot only: the error text embeds a changing temp file name.
		e.logLimited(now, fmt.Sprintf("ans:%d", p.slot), "engine: answer slot=%d failed: %v", p.slot, err)
		return
	}
	e.highest, e.pending = p.slot, nil
	kind := "nochange"
	if full {
		kind = "full"
	}
	took := e.d.Now().Sub(p.first)
	if e.d.Timing != nil {
		e.timeAnswer("state", p.slot, kind, 0, time.Since(t0), took)
	}
	if e.d.Trace != nil {
		e.d.Trace("engine: answer slot=%d kind=%s ms=%d", p.slot, kind, took.Milliseconds())
	}
	if took > LateAnswer {
		// The addon reads a slot once, 0.5 s after showing the request, so a
		// state written this late was probably never read. Send it again in
		// full next time rather than trust that it arrived.
		e.sender.Forget()
		e.logLimited(e.d.Now(), "late", "engine: answer slot=%d was late: ms=%d", p.slot, took.Milliseconds())
	}
	if err := e.w.Sweep(SweepKeep); err != nil {
		e.logSweep(err)
	}
}

// serveQueue answers a queue request with the player's current queue, or with
// an empty one at revision 0 when there is no queue source. It leaves the state
// sender alone: the queue travels beside the state, not in it.
func (e *Engine) serveQueue(p *pendingRequest, now time.Time) {
	if now.Before(p.retryAt) {
		return
	}
	var tracks []protocol.QueueTrack
	var rev uint8
	if e.player != nil {
		tracks, rev = e.player.Queue()
	}
	body := protocol.EncodeQueue(rev, tracks)
	var t0 time.Time
	if e.d.Timing != nil {
		t0 = time.Now()
	}
	if err := e.w.Send(p.slot, protocol.MsgQueue, body); err != nil {
		p.retryAt = now.Add(AnswerRetry)
		e.logLimited(now, fmt.Sprintf("ans:%d", p.slot), "engine: answer slot=%d failed: %v", p.slot, err)
		return
	}
	// A long queue takes consecutive slots; the addon cannot ask inside them.
	e.sideAnswered(p, protocol.MsgQueue, body, "queue", "ok", 0, t0)
}

// serveList answers a library request with whatever the player makes of it;
// without a player the answer is "none". An answer that would say "loading",
// or whose covers are still being fetched, is held for up to ListWait first:
// the game reads the answer at a fixed moment after asking, so the wait costs
// it nothing and saves it a second request. Like the queue it leaves the
// state sender alone. A covers request is answered the same way, with each
// returned picture turned into a pool file number.
func (e *Engine) serveList(p *pendingRequest, now time.Time) {
	if now.Before(p.retryAt) {
		return
	}
	req := *p.list
	l := protocol.List{Kind: req.Kind, Status: protocol.ListNone, Item: req.Item, Offset: req.Offset}
	switch {
	case e.player == nil:
	case req.Kind == protocol.ListCovers || req.Kind == protocol.ListSearchCovers:
		l = e.coversList(req)
		if l.Status == protocol.ListOK && l.Total > 0 && now.Sub(p.first) < ListWait {
			return // covers still being fetched may be here within a tick or two
		}
	case req.Kind == protocol.ListSongCovers || req.Kind == protocol.ListSearchSongCovers:
		var hold bool
		if l, hold = e.songCoversList(req, now); hold {
			return // pictures still being fetched, or the page loading: see songCoversList
		}
	default:
		l = e.player.List(req)
		if waitsForPage(req.Kind) && l.Status == protocol.ListLoading && now.Sub(p.first) < ListWait {
			return // the page may arrive within a tick or two: ask again then
		}
		if l.Status == protocol.ListOK && l.CoversPending > 0 && now.Sub(p.first) < ListWait {
			return // so may the rows' covers, when the game asked for them with the rows
		}
		e.placeIndexCovers(&l)
	}
	body := protocol.EncodeList(l)
	var t0 time.Time
	if e.d.Timing != nil {
		t0 = time.Now()
	}
	if err := e.w.Send(p.slot, protocol.MsgList, body); err != nil {
		p.retryAt = now.Add(AnswerRetry)
		e.logLimited(now, fmt.Sprintf("ans:%d", p.slot), "engine: answer slot=%d failed: %v", p.slot, err)
		return
	}
	e.sideAnswered(p, protocol.MsgList, body, "list", listResult(l), listPending(l), t0)
}

// timeAnswer records one answer written: how long it was held, how long the
// slot files took to write, and their number and size.
func (e *Engine) timeAnswer(kind string, slot uint32, result string, pending int, wrote, total time.Duration) {
	frames, size := e.w.LastWrite()
	ln := e.d.Timing.Begin("ans").Word("kind", kind).Int("slot", int64(slot)).Word("result", result)
	if pending > 0 {
		ln = ln.Int("pending", int64(pending))
	}
	ln.Int("frames", int64(frames)).Int("bytes", int64(size)).
		Ms("heldMs", max(total-wrote, 0)).Ms("writeMs", wrote).Ms("totalMs", total).End()
}

// listKindWord is a fixed word for a kind of list request, for the timing aid.
func listKindWord(kind byte) string {
	switch kind {
	case protocol.ListIndex:
		return "index"
	case protocol.ListTracks:
		return "tracks"
	case protocol.ListCovers:
		return "covers"
	case protocol.ListTrackID:
		return "trackid"
	case protocol.ListSearch:
		return "search"
	case protocol.ListSearchTracks:
		return "searchtracks"
	case protocol.ListSearchCovers:
		return "searchcovers"
	case protocol.ListLyrics:
		return "lyrics"
	case protocol.ListSearchTrackID:
		return "searchtrackid"
	case protocol.ListSongCovers:
		return "songcovers"
	case protocol.ListSearchSongCovers:
		return "searchsongcovers"
	}
	return "other"
}

// listForWord says whose pictures a list answer places: the library's rows or
// a search's.
func listForWord(kind byte) string {
	if kind == protocol.ListSearch || kind == protocol.ListSearchCovers {
		return "search"
	}
	return "rows"
}

// listResult is a fixed word for a list answer's status; an ok answer that
// still waits on pictures reads "pending".
func listResult(l protocol.List) string {
	switch l.Status {
	case protocol.ListOK:
		if listPending(l) > 0 {
			return "pending"
		}
		return "ok"
	case protocol.ListLoading:
		return "loading"
	case protocol.ListStale:
		return "stale"
	case protocol.ListNone:
		return "none"
	case protocol.ListFailed:
		return "failed"
	}
	return "other"
}

// listPending is how many pictures a list answer says are still to come.
func listPending(l protocol.List) int {
	switch l.Kind {
	case protocol.ListCovers, protocol.ListSearchCovers, protocol.ListSongCovers, protocol.ListSearchSongCovers:
		return int(l.Total)
	}
	return int(l.CoversPending)
}

// waitsForPage reports whether a request of this kind is held for ListWait
// while its answer is "loading": a page of songs, a song's id, the rows of a
// search, the songs of a search result and a song's lyrics may arrive within a
// tick or two.
func waitsForPage(kind byte) bool {
	switch kind {
	case protocol.ListTracks, protocol.ListTrackID, protocol.ListSearchTrackID, protocol.ListSearch, protocol.ListSearchTracks, protocol.ListLyrics,
		protocol.ListSongCovers, protocol.ListSearchSongCovers:
		return true
	}
	return false
}

// placeIndexCovers gives each index row the pool file of its prepared cover,
// under the same condition a covers request uses; a row with no cover, or with
// covers off for this game load, keeps 0.
func (e *Engine) placeIndexCovers(l *protocol.List) {
	if e.covers == nil || (l.Kind != protocol.ListIndex && l.Kind != protocol.ListSearch) {
		return
	}
	l.Index = slices.Clone(l.Index) // the player's rows are not ours to change
	files := e.placeAll(l.IndexCovers, listForWord(l.Kind))
	for i, n := range files {
		if i < len(l.Index) {
			l.Index[i].Art = n
		}
	}
	e.registerCells(l.IndexKeys, files, l.Offset)
}

// registerCells tells the store where each row's own picture ended up: row i
// of an answer that starts at row offset is cell (offset+i) mod SheetCells of
// the sheet file that row was given. A row without an identity, or without a
// file, registers nothing.
func (e *Engine) registerCells(keys []string, files []byte, offset uint16) {
	for i, key := range keys {
		if key == "" || i >= len(files) || files[i] == 0 {
			continue
		}
		e.covers.RegisterCell(key, files[i], byte((int(offset)+i)%art.SheetCells))
	}
}

// placeAll gives each picture its pool file, 0 for none. Rows next to one
// another usually share a picture (a sheet of several covers), which is then
// placed once.
func (e *Engine) placeAll(pictures [][]byte, forWord string) []byte {
	out := make([]byte, len(pictures))
	var last []byte
	var lastFile byte
	for i, c := range pictures {
		switch {
		case len(c) == 0:
		case len(last) == len(c) && &last[0] == &c[0]:
			out[i] = lastFile
		default:
			last = c
			if e.d.Timing != nil {
				t0 := time.Now()
				lastFile = e.covers.Place(c)
				e.d.Timing.Begin("sheet").Word("for", forWord).Word("stage", "write").Ms("writeMs", time.Since(t0)).
					Int("bytes", int64(len(c))).Bool("placed", lastFile != 0).End()
			} else {
				lastFile = e.covers.Place(c)
			}
			out[i] = lastFile
		}
	}
	return out
}

// coversList asks the player for a run of row covers and gives each its pool
// file. Without a cover store (or when the game cannot see the pool, which
// Place answers with 0) every byte is 0, and the pending count is still sent.
func (e *Engine) coversList(req protocol.ListRequest) protocol.List {
	a := e.player.Covers(req)
	l := protocol.List{Kind: req.Kind, Status: a.Status, Rev: a.Rev, Offset: a.Offset, Total: a.Pending}
	l.Covers = make([]byte, len(a.Covers))
	if e.covers != nil {
		l.Covers = e.placeAll(a.Covers, listForWord(req.Kind))
		e.registerCells(a.Keys, l.Covers, a.Offset)
	}
	return l
}

// songCoversList asks the player for the album picture of each song of a run
// of rows and gives each row the file and cell the picture has in the store.
// The store is asked before the player's bytes are used, so a picture that is
// held already costs no cell. A row whose picture is queued in the open sheet
// waits; once nothing else is being fetched for the request, the open sheet is
// written, once, and the rows look their place up again. A row the store
// refuses for good gets no picture; while the game must reload first the
// refusal is not final and counts as pending. Total is what the answer is
// still waiting for: the player's pending count and the rows that wait. hold
// is true while the answer should not be sent yet: Total is above 0, or the
// page is still loading, and ListWait has not passed since the request was
// first seen. serveList always has the request pending, so its first-seen
// time and its flush flag are on e.pending; a call with no pending request
// (a test) flushes on every call.
func (e *Engine) songCoversList(req protocol.ListRequest, now time.Time) (l protocol.List, hold bool) {
	l = protocol.List{Kind: req.Kind, Status: protocol.ListNone, Item: req.Item, Offset: req.Offset}
	held := func(string) bool { return false }
	if e.covers != nil {
		// A picture the store will refuse is answered like one it holds: the
		// row gets none, and the source does not fetch bytes nobody can place.
		held = func(key string) bool { return e.covers.Held(key) || e.covers.Refuses(key) }
	}
	a := media.AskSongCovers(e.player, req, held)
	l.Status, l.Rev = a.Status, a.Rev
	p, first := e.pending, now
	if p != nil && p.list != nil && *p.list == req {
		first = p.first
	} else {
		p = nil
	}
	patient := now.Sub(first) < ListWait
	if a.Status != protocol.ListOK {
		return l, a.Status == protocol.ListLoading && waitsForPage(req.Kind) && patient
	}
	rows := a.Rows[:min(len(a.Rows), protocol.MaxSongCoverRows)]
	l.SongCovers = make([]protocol.SongCover, len(rows))
	total := int(a.Pending)
	if e.covers != nil {
		var waiting []int
		stuck := false
		for i, row := range rows {
			if row.Key == "" {
				continue
			}
			if ref, ok := e.covers.Lookup(row.Key); ok {
				l.SongCovers[i] = songCover(ref)
				continue
			}
			switch {
			case len(row.Cell) > 0:
				switch e.covers.QueueCell(row.Key, row.Cell) {
				case art.CellPlaced:
					ref, _ := e.covers.Lookup(row.Key)
					l.SongCovers[i] = songCover(ref)
				case art.CellQueued:
					waiting = append(waiting, i)
				default:
					if e.covers.NeedsReload() {
						total++ // not final: the game has to reload first
					} else if e.covers.SheetStuck() {
						total++ // not final: the full sheet is waiting on a write
						stuck = true
					}
				}
			case e.covers.Held(row.Key):
				waiting = append(waiting, i) // another list queued it
			}
		}
		waiting = e.settleSongRows(l.SongCovers, rows, waiting)
		if (len(waiting) > 0 || stuck) && a.Pending == 0 && (p == nil || !p.flushed) {
			if p != nil {
				p.flushed = true
			}
			if e.d.Timing != nil {
				t0 := time.Now()
				written := e.covers.FlushOpenSheet()
				e.d.Timing.Begin("sheet").Word("for", "songs").Word("stage", "write").Int("cells", int64(len(waiting))).
					Ms("writeMs", time.Since(t0)).Int("bytes", int64(art.SheetBytes)).Bool("placed", written).End()
			} else {
				e.covers.FlushOpenSheet()
			}
			waiting = e.settleSongRows(l.SongCovers, rows, waiting)
		}
		total += len(waiting)
	}
	l.Total = protocol.ClampU16(total)
	return l, total > 0 && patient
}

// settleSongRows fills in the rows of out whose picture has a place by now and
// returns those still queued. A row neither placed nor queued was refused when
// the sheet was written: it gets no picture.
func (e *Engine) settleSongRows(out []protocol.SongCover, rows []protocol.SongPicture, waiting []int) []int {
	still := waiting[:0]
	for _, i := range waiting {
		if ref, ok := e.covers.Lookup(rows[i].Key); ok {
			out[i] = songCover(ref)
		} else if e.covers.Held(rows[i].Key) {
			still = append(still, i)
		}
	}
	return still
}

// songCover is a row of a song-covers answer for a stored place. The addon
// drops a whole answer for one pair it refuses, so a place it would refuse
// (no file, or a cell that is neither one of the sheet's nor CellWhole) is
// sent as "no picture".
func songCover(ref art.CellRef) protocol.SongCover {
	if ref.File == 0 || (ref.Cell >= art.SheetCells && ref.Cell != art.CellWhole) {
		return protocol.SongCover{}
	}
	return protocol.SongCover{File: ref.File, Cell: ref.Cell}
}

// sideAnswered closes a request answered beside the state: every slot the
// answer took counts as used, and the writer is swept.
func (e *Engine) sideAnswered(p *pendingRequest, msgType byte, body []byte, kind, result string, pending int, t0 time.Time) {
	last := p.slot + uint32(len(protocol.Encode(msgType, 0, body))) - 1
	e.highest, e.pending = last, nil
	took := e.d.Now().Sub(p.first)
	if e.d.Timing != nil {
		word := kind
		if p.list != nil {
			word = listKindWord(p.list.Kind)
		}
		e.timeAnswer(word, p.slot, result, pending, time.Since(t0), took)
	}
	if e.d.Trace != nil {
		e.d.Trace("engine: answer slot=%d kind=%s ms=%d", p.slot, kind, took.Milliseconds())
	}
	if took > LateAnswer {
		e.logLimited(e.d.Now(), "late", "engine: answer slot=%d was late: ms=%d", p.slot, took.Milliseconds())
	}
	if err := e.w.Sweep(SweepKeep); err != nil {
		e.logSweep(err)
	}
}

// onCommand runs a command once per (nonce, seq).
func (e *Engine) onCommand(m link.StripMessage, now time.Time) {
	c, err := protocol.ParseCommand(m.Payload)
	if err != nil {
		key := string(append([]byte{m.Seq}, m.Payload...))
		if key != e.badCmd {
			e.badCmd = key
			e.d.Log("engine: command: %v", err)
		}
		return
	}
	if !e.dedupe.Accept(e.nonce, m.Seq, now) {
		return
	}
	e.seekWait = false // a newer command replaces a pending seek rule
	if e.player == nil {
		e.d.Log("engine: command %#x dropped: no media player", c.ID)
		e.sender.Forget() // the addon changed its screen optimistically
		return
	}
	// Only a tick that arrives after the command may release the hold.
	select {
	case <-e.player.Changes():
	default:
	}
	start := e.d.Now()
	var t0 time.Time
	if e.d.Timing != nil {
		t0 = time.Now()
	}
	err = e.player.Do(c)
	if e.d.Timing != nil {
		e.d.Timing.Begin("cmd").Word("kind", cmdWord(c)).Ms("ms", time.Since(t0)).Bool("ok", err == nil).End()
	}
	if d := e.d.Now().Sub(start); d > slowDo {
		e.d.Log("engine: command %#x took %v", c.ID, d)
	}
	if err != nil {
		if !errors.Is(err, media.ErrUnsupported) && !errors.Is(err, media.ErrQueueChanged) {
			e.d.Log("engine: command %#x: %v", c.ID, err)
		} else if e.d.Trace != nil {
			e.d.Trace("engine: command %#x: %v", c.ID, err)
		}
		e.sender.Forget() // the app refused: put the true state back on the addon's screen
		return
	}
	e.lastCmdAt, e.cmdWait, e.lastCmd = now, true, c.ID
	e.seekWait, e.seekAt = c.ID == protocol.CmdSeek, now // any newer command replaces the seek rule
}

// cmdWord is a fixed word for a command, for the timing aid.
func cmdWord(c protocol.Command) string {
	switch c.ID {
	case protocol.CmdPlay:
		return "play"
	case protocol.CmdPause:
		return "pause"
	case protocol.CmdNext:
		return "next"
	case protocol.CmdPrev:
		return "prev"
	case protocol.CmdSeek:
		return "seek"
	case protocol.CmdShuffle:
		return "shuffle"
	case protocol.CmdRepeat:
		return "repeat"
	case protocol.CmdLike:
		return "like"
	case protocol.CmdPlayList:
		return "playlist"
	case protocol.CmdPlayTrack:
		return "playtrack"
	case protocol.CmdQueueTrack:
		return "queuetrack"
	case protocol.CmdVolume:
		return "volume"
	case protocol.CmdQueueEdit:
		return "queueedit"
	case protocol.CmdSearch:
		switch c.SearchOp {
		case protocol.SearchOpQuery:
			return "search"
		case protocol.SearchOpSuggest:
			return "suggest"
		case protocol.SearchOpArtist:
			return "artist"
		case protocol.SearchOpBack:
			return "searchback"
		}
		return "searchop"
	case protocol.CmdSearchPlay:
		return "searchplay"
	}
	return "other"
}

// asOf returns st, read at now, as it was at the earlier instant then: a
// playing track's position is moved back by the time between the two. The
// position never goes below zero, and a state that is not playing, or a then
// that is not before now, is returned unchanged.
func asOf(st protocol.State, now, then time.Time) protocol.State {
	if !st.Playing || !then.Before(now) {
		return st
	}
	back := now.Sub(then).Milliseconds()
	if back >= int64(st.PositionMs) {
		st.PositionMs = 0
	} else {
		st.PositionMs -= uint32(back)
	}
	return st
}

// logSweep logs a sweep failure by its cause, without the slot file it hit:
// each kind of failure is logged once, however many files it moves through.
func (e *Engine) logSweep(err error) {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	e.logChanged("sweep", "engine: sweep: %v", err)
}
