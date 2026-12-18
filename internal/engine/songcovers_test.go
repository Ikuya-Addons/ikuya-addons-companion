package engine

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// ---- fakes ----

type registration struct {
	key        string
	file, cell byte
}

// songTable is the song-cell part of fakeCovers: an in-memory table and one
// open sheet that mimic art.Store's contract. Cells are placed 0, 1, 2 ... of
// a new file when the sheet fills or is flushed.
type songTable struct {
	cells         map[string]art.CellRef
	open          []string
	refuse        map[string]bool // keys the store refuses for good
	queueCalls    map[string]int
	rowQueueCalls int             // QueueRowCell calls, see rowcovers_test.go
	refuseRow     map[string]bool // keys RefusesRow says no place will ever be had for
	flushes       int
	registered    []registration
	nextFile      byte
	failWrites    int // the next sheet writes that fail, leaving the sheet open
}

func (t *songTable) init() {
	if t.cells == nil {
		t.cells, t.refuse, t.queueCalls, t.nextFile = map[string]art.CellRef{}, map[string]bool{}, map[string]int{}, 20
	}
}

func (t *songTable) write() bool {
	if t.failWrites > 0 {
		t.failWrites--
		return false
	}
	t.nextFile++
	for i, k := range t.open {
		t.cells[k] = art.CellRef{File: t.nextFile, Cell: byte(i)}
	}
	t.open = nil
	return true
}

func (c *fakeCovers) Held(key string) bool {
	c.songs.init()
	if _, ok := c.songs.cells[key]; ok {
		return true
	}
	return slices.Contains(c.songs.open, key)
}

// Refuses is false: the fake's refusals are decided when the bytes arrive.
func (c *fakeCovers) Refuses(string) bool { return false }

func (c *fakeCovers) Lookup(key string) (art.CellRef, bool) {
	c.songs.init()
	ref, ok := c.songs.cells[key]
	return ref, ok
}

func (c *fakeCovers) QueueCell(key string, cell []byte) art.CellState {
	t := &c.songs
	t.init()
	t.queueCalls[key]++
	if _, ok := t.cells[key]; ok {
		return art.CellPlaced
	}
	if slices.Contains(t.open, key) {
		return art.CellQueued
	}
	if c.reload || t.refuse[key] || len(cell) != art.CellBytes || len(t.open) >= art.SheetCells {
		return art.CellRefused
	}
	t.open = append(t.open, key)
	if len(t.open) == art.SheetCells && t.write() {
		return art.CellPlaced
	}
	return art.CellQueued
}

func (c *fakeCovers) SheetStuck() bool { return len(c.songs.open) >= art.SheetCells }

func (c *fakeCovers) FlushOpenSheet() bool {
	t := &c.songs
	t.init()
	t.flushes++
	if len(t.open) == 0 {
		return false
	}
	return t.write()
}

func (c *fakeCovers) RegisterCell(key string, file, cell byte) {
	c.songs.init()
	c.songs.registered = append(c.songs.registered, registration{key, file, cell})
	if _, ok := c.songs.cells[key]; !ok {
		c.songs.cells[key] = art.CellRef{File: file, Cell: cell}
	}
}

// fakeSongPlayer is a fakePlayer that also names song pictures.
type fakeSongPlayer struct {
	*fakePlayer
	reply func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer
	asks  []protocol.ListRequest
}

func (p *fakeSongPlayer) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	p.asks = append(p.asks, req)
	return p.reply(req, held)
}

// songPlayer makes the rig follow a player that answers song-covers requests
// with reply.
func (r *rig) songPlayer(reply func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer) *fakeSongPlayer {
	sp := &fakeSongPlayer{fakePlayer: r.player, reply: reply}
	r.e.d.Player = func() (media.Player, error) { return sp, nil }
	return sp
}

func picOf(key string) []byte { return bytes.Repeat([]byte(key[:1]), art.CellBytes) }

// pics names the rows' pictures the way a source does: the bytes are given
// only for a key the store does not hold. A key starting with "-" has no
// bytes yet (it is still being fetched), "" has no picture at all.
func pics(held func(string) bool, keys ...string) []protocol.SongPicture {
	rows := make([]protocol.SongPicture, len(keys))
	for i, k := range keys {
		rows[i].Key = k
		if k != "" && k[0] != '-' && !held(k) {
			rows[i].Cell = picOf(k)
		}
	}
	return rows
}

// scripted answers with the given status, pending count and rows.
func scripted(status byte, pending uint16, keys ...string) func(protocol.ListRequest, func(string) bool) protocol.SongCoverAnswer {
	return func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
		a := protocol.SongCoverAnswer{Status: status, Rev: req.Rev, Item: req.Item, Offset: req.Offset, Pending: pending}
		if status == protocol.ListOK {
			a.Rows = pics(held, keys...)
		}
		return a
	}
}

func songFiles(file byte, cells ...byte) []protocol.SongCover {
	out := make([]protocol.SongCover, len(cells))
	for i, c := range cells {
		out[i] = protocol.SongCover{File: file, Cell: c}
	}
	return out
}

func songAnswer(kind, status, rev byte, item, offset, total uint16, rows []protocol.SongCover) protocol.List {
	return protocol.List{Kind: kind, Status: status, Rev: rev, Item: item, Offset: offset, Total: total, SongCovers: rows}
}

// wantSong checks that slot holds exactly the answer l, sent as message seq.
func (r *rig) wantSong(slot uint32, seq byte, l protocol.List) {
	r.t.Helper()
	want := listFonts(slot, nonceA, seq, l)
	if len(want) != 1 || !bytes.Equal(r.slotBytes(slot), want[0]) {
		r.t.Fatalf("slot %d does not hold %+v", slot, l)
	}
}

func songReq(kind byte, item, offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: kind, Rev: 4, Item: item, Offset: offset}
}

// ---- tests ----

func TestSongCoversAnswerNamesFileAndCellPerRow(t *testing.T) {
	r := newRig(t)
	sp := r.songPlayer(scripted(protocol.ListOK, 0, "a", "b", "a"))
	r.link(nonceA)
	req := songReq(protocol.ListSongCovers, 3, 12)
	r.see(win1, listRequestPx(1, req))
	// Nothing else is coming, so the half-full sheet is written for this answer.
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 3, 12, 0, songFiles(21, 0, 1, 0)))
	if len(sp.asks) != 1 || sp.asks[0] != req {
		t.Fatalf("player asked %+v", sp.asks)
	}
	if got := r.covers.songs.queueCalls["a"]; got != 2 {
		t.Fatalf("the repeated key was queued %d times, want 2 (one cell)", got)
	}
	if len(r.covers.songs.cells) != 2 {
		t.Fatalf("%d cells for two pictures", len(r.covers.songs.cells))
	}
}

func TestSongCoversNeedNoFlushWhenTheSheetFills(t *testing.T) {
	r := newRig(t)
	for i := range 14 {
		r.covers.QueueCell(string(rune('A'+i)), picOf("e"))
	}
	r.songPlayer(scripted(protocol.ListOK, 0, "a", "b", "a"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 3, 0)))
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 3, 0, 0,
		[]protocol.SongCover{{File: 21, Cell: 14}, {File: 21, Cell: 15}, {File: 21, Cell: 14}}))
	if r.covers.songs.flushes != 0 {
		t.Fatalf("the full sheet was flushed %d times", r.covers.songs.flushes)
	}
}

func TestSongCoversAskTheStoreBeforeTheBytes(t *testing.T) {
	r := newRig(t)
	r.covers.RegisterCell("h", 9, 6)
	var heldSeen []bool
	r.songPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
		heldSeen = append(heldSeen, held("h"), held("new"))
		return protocol.SongCoverAnswer{Status: protocol.ListOK, Rev: req.Rev, Item: req.Item, Offset: req.Offset,
			Rows: pics(held, "h", "new")}
	})
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSearchSongCovers, 1, 0)))
	if len(heldSeen) < 2 || !heldSeen[0] || heldSeen[1] {
		t.Fatalf("held answers %v, want true for the stored picture and false for the new one", heldSeen)
	}
	r.wantSong(1, 0, songAnswer(protocol.ListSearchSongCovers, protocol.ListOK, 4, 1, 0, 0,
		[]protocol.SongCover{{File: 9, Cell: 6}, {File: 21, Cell: 0}}))
	if n := r.covers.songs.queueCalls["h"]; n != 0 {
		t.Fatalf("the held picture was queued %d times", n)
	}
}

func TestPartFullSheetIsWrittenOnlyWhenTheRequestWouldOtherwiseWait(t *testing.T) {
	t.Run("nothing else coming flushes once", func(t *testing.T) {
		r := newRig(t)
		r.songPlayer(scripted(protocol.ListOK, 0, "a", "b", "c"))
		r.link(nonceA)
		r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
		r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 0, songFiles(21, 0, 1, 2)))
		if r.covers.songs.flushes != 1 {
			t.Fatalf("%d flushes, want 1", r.covers.songs.flushes)
		}
	})
	t.Run("pictures still being fetched keep the sheet open", func(t *testing.T) {
		r := newRig(t)
		pending := uint16(2)
		r.songPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
			return scripted(protocol.ListOK, pending, "a", "b", "c", "-d", "-e")(req, held)
		})
		r.link(nonceA)
		r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
		if r.written(1) || r.e.pending == nil {
			t.Fatal("answered while pictures were still being fetched")
		}
		r.advance(ListWait)
		r.e.Tick()
		// Pending 2 and three rows waiting on the open sheet.
		r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 5, songFiles(0, 0, 0, 0, 0, 0)))
		if r.covers.songs.flushes != 0 {
			t.Fatalf("flushed %d times while more pictures were coming", r.covers.songs.flushes)
		}
		// The next ask finds nothing left to fetch, and the sheet goes out then.
		pending = 0
		r.see(win1, listRequestPx(2, songReq(protocol.ListSongCovers, 0, 0)))
		r.wantSong(2, 1, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 0, append(songFiles(21, 0, 1, 2), songFiles(0, 0, 0)...)))
		if r.covers.songs.flushes != 1 {
			t.Fatalf("%d flushes, want 1", r.covers.songs.flushes)
		}
	})
	t.Run("rows already held need no flush", func(t *testing.T) {
		r := newRig(t)
		r.covers.RegisterCell("a", 5, 1)
		r.covers.RegisterCell("b", 5, 2)
		r.songPlayer(scripted(protocol.ListOK, 0, "a", "b"))
		r.link(nonceA)
		r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
		r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 0,
			[]protocol.SongCover{{File: 5, Cell: 1}, {File: 5, Cell: 2}}))
		if r.covers.songs.flushes != 0 {
			t.Fatalf("%d flushes with nothing to write", r.covers.songs.flushes)
		}
	})
	t.Run("a held request flushes once, not at every tick", func(t *testing.T) {
		r := newRig(t)
		// The store has a queued key the player no longer sends bytes for, and
		// the write does not happen (the fake keeps the sheet open).
		r.covers.songs.init()
		r.covers.songs.open = []string{"q"}
		r.covers.songs.nextFile = 20
		r.songPlayer(scripted(protocol.ListOK, 0, "q"))
		r.link(nonceA)
		stuck := &stuckFlush{fakeCovers: r.covers}
		r.e.covers = stuck
		r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
		for range 5 {
			r.advance(50 * time.Millisecond)
			r.e.Tick()
		}
		if stuck.flushes != 1 {
			t.Fatalf("%d flushes during one request, want 1", stuck.flushes)
		}
		r.advance(ListWait)
		r.e.Tick()
		r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 1, songFiles(0, 0)[:1]))
		if stuck.flushes != 1 {
			t.Fatalf("%d flushes for one request, want 1", stuck.flushes)
		}
	})
}

// stuckFlush is a store whose open sheet cannot be written: the key stays
// queued however often it is flushed.
type stuckFlush struct {
	*fakeCovers
	flushes int
}

func (s *stuckFlush) FlushOpenSheet() bool { s.flushes++; return false }

func TestTwoListsShareTheOpenSheet(t *testing.T) {
	r := newRig(t)
	pending := uint16(1)
	reply := map[uint16][]string{1: {"a", "b"}, 2: {"b", "c"}}
	r.songPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
		p := uint16(0)
		if req.Item == 1 {
			p = pending
		}
		return scripted(protocol.ListOK, p, reply[req.Item]...)(req, held)
	})
	r.link(nonceA)
	// The first list still waits for a picture: it takes no flush.
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 1, 0)))
	r.advance(ListWait)
	r.e.Tick()
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 1, 0, 3, songFiles(0, 0, 0)[:2]))
	if r.covers.songs.flushes != 0 {
		t.Fatalf("%d flushes with a picture still coming", r.covers.songs.flushes)
	}
	// The second list finds b queued, adds c and completes the sheet.
	r.see(win1, listRequestPx(2, songReq(protocol.ListSongCovers, 2, 0)))
	r.wantSong(2, 1, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 2, 0, 0, songFiles(21, 1, 2)))
	if r.covers.songs.flushes != 1 {
		t.Fatalf("%d flushes, want 1", r.covers.songs.flushes)
	}
	if n := r.covers.songs.queueCalls["b"]; n != 1 {
		t.Fatalf("b was queued %d times, want once", n)
	}
	// The first list asks again: its pictures are placed, nothing is written.
	pending = 0
	r.see(win1, listRequestPx(3, songReq(protocol.ListSongCovers, 1, 0)))
	r.wantSong(3, 2, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 1, 0, 0, songFiles(21, 0, 1)))
	if r.covers.songs.flushes != 1 {
		t.Fatalf("%d flushes after the sheet was out", r.covers.songs.flushes)
	}
}

func TestRefusedRowsAreFinalNoPicture(t *testing.T) {
	r := newRig(t)
	r.covers.songs.init()
	r.covers.songs.refuse["x"] = true
	r.songPlayer(scripted(protocol.ListOK, 0, "a", "x", "b"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
	// The refused row is final (total 0, no wait); the others still get cells.
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 0,
		[]protocol.SongCover{{File: 21, Cell: 0}, {}, {File: 21, Cell: 1}}))
}

func TestRefusedRowsAreNotFinalWhileTheGameNeedsAReload(t *testing.T) {
	r := newRig(t)
	r.covers.reload = true
	r.songPlayer(scripted(protocol.ListOK, 0, "a", "b"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
	r.advance(ListWait)
	r.e.Tick()
	// No picture for now, and the count says the answer is not final.
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 2, songFiles(0, 0, 0)[:2]))
}

func TestNoStoreAnswersNoPictures(t *testing.T) {
	r := newRig(t)
	r.covers.poolErr = errors.New("disk full") // covers are off for this link
	var heldSeen []bool
	r.songPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
		heldSeen = append(heldSeen, held("a"))
		return protocol.SongCoverAnswer{Status: protocol.ListOK, Rev: req.Rev, Item: req.Item, Offset: req.Offset,
			Pending: 1, Rows: pics(held, "a", "b")}
	})
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
	r.advance(ListWait)
	r.e.Tick()
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 1, songFiles(0, 0, 0)[:2]))
	for _, h := range heldSeen {
		if h {
			t.Fatal("a key counted as held without a store")
		}
	}
	if len(r.covers.songs.queueCalls) != 0 {
		t.Fatal("a picture was queued with covers off")
	}
}

func TestPlayerWithoutTheInterfaceAnswersNone(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 3, 12)))
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListNone, 0, 3, 12, 0, nil))
}

func TestNoPlayerAnswersSongCoversNone(t *testing.T) {
	r := newRig(t)
	r.e.d.Player = nil
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSearchSongCovers, 3, 12)))
	r.wantSong(1, 0, songAnswer(protocol.ListSearchSongCovers, protocol.ListNone, 0, 3, 12, 0, nil))
}

func TestStaleAndLoadingAreForwarded(t *testing.T) {
	r := newRig(t)
	r.songPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
		a := protocol.SongCoverAnswer{Status: protocol.ListStale, Rev: 9, Item: req.Item, Offset: req.Offset,
			Rows: []protocol.SongPicture{{Key: "a", Cell: picOf("a")}}}
		if req.Item == 2 {
			a.Status, a.Rev = protocol.ListLoading, 4
		}
		return a
	})
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 1, 6)))
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListStale, 9, 1, 6, 0, nil))
	if len(r.covers.songs.queueCalls) != 0 {
		t.Fatal("rows of a stale answer were queued")
	}
	// Loading is held for the wait, then sent.
	r.see(win1, listRequestPx(2, songReq(protocol.ListSongCovers, 2, 0)))
	if r.written(2) || r.e.pending == nil {
		t.Fatal("a loading answer was sent at once")
	}
	r.advance(ListWait)
	r.e.Tick()
	r.wantSong(2, 1, songAnswer(protocol.ListSongCovers, protocol.ListLoading, 4, 2, 0, 0, nil))
}

func TestEveryRowStateEmitsAPairTheAddonAccepts(t *testing.T) {
	r := newRig(t)
	r.covers.songs.init()
	r.covers.songs.cells["whole"] = art.CellRef{File: 7, Cell: art.CellWhole}
	r.covers.songs.cells["sheet"] = art.CellRef{File: 8, Cell: 15}
	r.covers.songs.cells["badcell"] = art.CellRef{File: 9, Cell: 16}
	r.covers.songs.cells["nofile"] = art.CellRef{File: 0, Cell: 5}
	r.covers.songs.cells["nofilewhole"] = art.CellRef{File: 0, Cell: art.CellWhole}
	r.covers.songs.refuse["refused"] = true
	r.covers.songs.open = []string{"queued"}
	r.songPlayer(scripted(protocol.ListOK, 3,
		"", "whole", "sheet", "badcell", "nofile", "nofilewhole", "refused", "queued", "fresh", "-pending", "-"))
	r.link(nonceA)
	l, hold := r.e.songCoversList(songReq(protocol.ListSongCovers, 0, 0), r.now)
	if len(l.SongCovers) != 11 {
		t.Fatalf("%d rows", len(l.SongCovers))
	}
	for i, c := range l.SongCovers {
		okFile := c.File == 0 && c.Cell == 0
		okSheet := c.File != 0 && (c.Cell < art.SheetCells || c.Cell == protocol.CellWhole)
		if !okFile && !okSheet {
			t.Errorf("row %d emits file %d cell %d, which the addon refuses", i, c.File, c.Cell)
		}
	}
	if l.SongCovers[1] != (protocol.SongCover{File: 7, Cell: protocol.CellWhole}) || l.SongCovers[2] != (protocol.SongCover{File: 8, Cell: 15}) {
		t.Errorf("valid stored cells were not passed on: %+v", l.SongCovers[:3])
	}
	if !hold {
		t.Error("pictures are still being fetched but the answer is not held")
	}
}

func TestListSheetCellsAreRegisteredForSongs(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 9}
	// Four covers, the third has no picture of its own, the fourth no identity.
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListOK, Rev: 4,
		Covers: [][]byte{[]byte("sheet"), []byte("sheet"), nil, []byte("sheet")},
		Keys:   []string{"k0", "k1", "k2", ""}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4, Offset: 36}))
	want := []registration{{"k0", 9, 4}, {"k1", 9, 5}}
	if got := r.covers.songs.registered; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("registered %+v, want %+v", got, want)
	}
}

func TestIndexRowCoversAreRegisteredToo(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 9, "other": 0}
	rows := []protocol.IndexRow{{Kind: protocol.RowAlbum, Name: "A"}, {Kind: protocol.RowAlbum, Name: "B"},
		{Kind: protocol.RowAlbum, Name: "C"}, {Kind: protocol.RowAlbum, Name: "D"}}
	r.player.list = protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 40, Index: rows,
		IndexCovers: [][]byte{[]byte("sheet"), []byte("other"), []byte("sheet"), []byte("sheet")},
		IndexKeys:   []string{"i0", "i1", "", "i3"}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListIndex, Rev: 4, Offset: 17}))
	// i1's sheet could not be placed (file 0) and the third row has no identity.
	want := []registration{{"i0", 9, 1}, {"i3", 9, 4}}
	if got := r.covers.songs.registered; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("registered %+v, want %+v", got, want)
	}
}

func TestListCoversWithoutKeysRegisterNothing(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 9}
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListOK, Rev: 4, Covers: [][]byte{[]byte("sheet")}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 4, Offset: 2}))
	if len(r.covers.songs.registered) != 0 {
		t.Fatalf("registered %+v", r.covers.songs.registered)
	}
}

func TestCellWholeMatchesProtocol(t *testing.T) {
	if art.CellWhole != protocol.CellWhole {
		t.Fatalf("art.CellWhole %d, protocol.CellWhole %d", art.CellWhole, protocol.CellWhole)
	}
}

func TestAFailedSheetWriteDoesNotMakeLaterRowsFinal(t *testing.T) {
	r := newRig(t)
	for i := range 15 {
		r.covers.QueueCell(string(rune('A'+i)), picOf("e"))
	}
	r.covers.songs.failWrites = 2
	r.songPlayer(scripted(protocol.ListOK, 0, "x", "y", "z"))
	r.link(nonceA)
	// x is the 16th cell and its write fails; y and z find the sheet full. The
	// flush of this request fails too. Nothing is final yet: the answer says
	// three rows are still wanted.
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 0, 0)))
	r.advance(ListWait)
	r.e.Tick()
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 3, songFiles(0, 0, 0, 0)[:3]))
	if got := r.covers.songs.flushes; got != 1 {
		t.Fatalf("%d flushes in one request, want 1", got)
	}
	// The next request retries the write at once; x gets its cell, and y and z,
	// refused while the sheet was stuck, are still wanted, not final.
	r.see(win1, listRequestPx(2, songReq(protocol.ListSongCovers, 0, 0)))
	r.advance(ListWait)
	r.e.Tick()
	r.wantSong(2, 1, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 2,
		[]protocol.SongCover{{File: 21, Cell: 15}, {}, {}}))
	// The sheet is out: y and z get cells and the answer is final.
	r.see(win1, listRequestPx(3, songReq(protocol.ListSongCovers, 0, 0)))
	r.wantSong(3, 2, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 0, 0, 0,
		[]protocol.SongCover{{File: 21, Cell: 15}, {File: 22, Cell: 0}, {File: 22, Cell: 1}}))
}
