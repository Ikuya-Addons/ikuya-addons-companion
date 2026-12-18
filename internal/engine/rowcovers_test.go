package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
)

// ---- fakes ----

// QueueRowCell, RefusesRow and OpenCells make fakeCovers the row side of the
// store: rows share the song table and its one open sheet.
func (c *fakeCovers) QueueRowCell(key string, cell []byte) art.CellState {
	c.songs.init()
	c.songs.rowQueueCalls++
	return c.QueueCell(key, cell)
}

// RefusesRow is false unless the test names the key: the fake's other refusals
// are decided when the bytes arrive.
func (c *fakeCovers) RefusesRow(key string) bool { return c.songs.refuseRow[key] }

func (c *fakeCovers) OpenCells() int { return len(c.songs.open) }

// picPlayer is a fakePlayer that names both song pictures and row pictures.
type picPlayer struct {
	*fakePlayer
	song    func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer
	row     func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer
	rowAsks []protocol.ListRequest
}

func (p *picPlayer) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	return p.song(req, held)
}

func (p *picPlayer) RowCovers(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	p.rowAsks = append(p.rowAsks, req)
	return p.row(req, held)
}

// rowPlayer makes the rig follow a player that answers row-pictures requests
// with reply (and song-pictures requests with song, when given).
func (r *rig) rowPlayer(reply func(protocol.ListRequest, func(string) bool) protocol.RowCoverAnswer) *picPlayer {
	p := &picPlayer{fakePlayer: r.player, row: reply, song: scripted(protocol.ListNone, 0)}
	r.e.d.Player = func() (media.Player, error) { return p, nil }
	return p
}

// rowScripted answers with the given status, pending count and rows.
func rowScripted(status byte, pending uint16, keys ...string) func(protocol.ListRequest, func(string) bool) protocol.RowCoverAnswer {
	return func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
		a := protocol.RowCoverAnswer{Status: status, Rev: req.Rev, Offset: req.Offset, Pending: pending}
		if status == protocol.ListOK {
			a.Rows = pics(held, keys...)
		}
		return a
	}
}

func rowReq(kind byte, offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: kind, Rev: 4, Item: protocol.RowPlaces, Offset: offset}
}

func rowAnswer(kind, status byte, offset, total uint16, rows []protocol.SongCover) protocol.List {
	return songAnswer(kind, status, 4, protocol.RowPlaces, offset, total, rows)
}

// realStore makes the rig use an art.Store over a temporary folder, linked by
// a game load that can see the pool.
func (r *rig) realStore(t *testing.T) *art.Store {
	t.Helper()
	store := art.Open(filepath.Join(filepath.Dir(r.dir), art.DirName))
	if _, err := store.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	store.OnHello(1, true)
	r.e.d.NewCovers = func(string) Covers { return store }
	return store
}

// ---- tests ----

func TestRowCoversAnswerCarriesFileAndCell(t *testing.T) {
	r := newRig(t)
	p := r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b", "c"))
	r.link(nonceA)
	req := rowReq(protocol.ListCovers, 6)
	r.see(win1, listRequestPx(1, req))
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 6, 0, songFiles(21, 0, 1, 2)))
	if len(p.rowAsks) != 1 || p.rowAsks[0] != req {
		t.Fatalf("player asked %+v", p.rowAsks)
	}
	if r.covers.songs.nextFile != 21 {
		t.Fatalf("files used up to %d, want exactly one new file (21)", r.covers.songs.nextFile)
	}
	if len(r.player.coverReq) != 0 || len(r.covers.placed) != 0 {
		t.Fatal("the old one-byte path was used")
	}
}

func TestRowCoversSearchKindIsAnsweredTheSameWay(t *testing.T) {
	r := newRig(t)
	r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListSearchCovers, 0)))
	r.wantSong(1, 0, rowAnswer(protocol.ListSearchCovers, protocol.ListOK, 0, 0, songFiles(21, 0, 1)))
}

func TestRowCoversSamePictureTwiceCostsOneCell(t *testing.T) {
	r := newRig(t)
	r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b", "a"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0, songFiles(21, 0, 1, 0)))
	if len(r.covers.songs.cells) != 2 {
		t.Fatalf("%d cells for two pictures", len(r.covers.songs.cells))
	}
}

func TestRowCoversReuseWhatSongsPlaced(t *testing.T) {
	r := newRig(t)
	var heldA, heldC bool
	p := r.rowPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
		heldA, heldC = held("a"), held("c")
		return protocol.RowCoverAnswer{Status: protocol.ListOK, Rev: req.Rev, Offset: req.Offset, Rows: pics(held, "a", "c")}
	})
	p.song = scripted(protocol.ListOK, 0, "a", "b")
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 2, 0)))
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 2, 0, 0, songFiles(21, 0, 1)))
	r.see(win1, listRequestPx(10, rowReq(protocol.ListCovers, 0)))
	if !heldA || heldC {
		t.Fatalf("held(a)=%v held(c)=%v, want true and false", heldA, heldC)
	}
	// "a" keeps its song place, no bytes were asked for it, "c" takes a new file.
	r.wantSong(10, 1, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0,
		[]protocol.SongCover{{File: 21, Cell: 0}, {File: 22, Cell: 0}}))
	if n := r.covers.songs.queueCalls["a"]; n != 1 {
		t.Fatalf("a was queued %d times, want once (by the song)", n)
	}
}

func TestSongCoversReuseWhatRowsPlaced(t *testing.T) {
	r := newRig(t)
	var heldA bool
	p := r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b"))
	p.song = func(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
		heldA = held("a")
		return protocol.SongCoverAnswer{Status: protocol.ListOK, Rev: req.Rev, Item: req.Item, Offset: req.Offset, Rows: pics(held, "a", "c")}
	}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListSearchCovers, 0)))
	r.wantSong(1, 0, rowAnswer(protocol.ListSearchCovers, protocol.ListOK, 0, 0, songFiles(21, 0, 1)))
	r.see(win1, listRequestPx(10, songReq(protocol.ListSongCovers, 3, 0)))
	if !heldA {
		t.Fatal("the store did not say it held the row's picture")
	}
	r.wantSong(10, 1, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 3, 0, 0,
		[]protocol.SongCover{{File: 21, Cell: 0}, {File: 22, Cell: 0}}))
	if n := r.covers.songs.queueCalls["a"]; n != 1 {
		t.Fatalf("a was queued %d times, want once (by the row)", n)
	}
}

func TestRowCoversFlushWhenNothingIsStillFetching(t *testing.T) {
	r := newRig(t)
	r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	if !r.written(1) {
		t.Fatal("not answered at once")
	}
	if r.covers.songs.flushes != 1 || len(r.covers.songs.open) != 0 {
		t.Fatalf("%d flushes, %d cells still open", r.covers.songs.flushes, len(r.covers.songs.open))
	}
	if !r.e.openedAt.IsZero() {
		t.Fatal("the sheet is written but its opening time is kept")
	}
}

func TestRowCoversNoFlushWhileFetchingBeforeTheWait(t *testing.T) {
	r := newRig(t)
	r.rowPlayer(rowScripted(protocol.ListOK, 1, "a", "b", "-c"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	if r.written(1) {
		t.Fatal("answered while pictures were still being fetched")
	}
	r.advance(RowSheetWait - time.Millisecond)
	r.e.Tick()
	// The pictures were queued less than RowSheetWait ago: nothing is written.
	if r.written(1) || r.covers.songs.flushes != 0 || r.covers.songs.nextFile != 20 || len(r.covers.songs.cells) != 0 {
		t.Fatalf("written %v, flushes %d, last file %d, %d cells placed", r.written(1), r.covers.songs.flushes, r.covers.songs.nextFile, len(r.covers.songs.cells))
	}
}

// The wait is shorter than the hold by at least one tick, so a part-full sheet
// is written inside the first answer.
func TestRowSheetWaitEndsOneTickBeforeTheHold(t *testing.T) {
	if RowSheetWait+CaptureInterval > ListWait {
		t.Fatalf("RowSheetWait %v + a tick %v is past the covers hold %v", RowSheetWait, CaptureInterval, ListWait)
	}
}

// Twelve new pictures, eleven fetched at once and one that never arrives: the
// first answer carries the eleven, and the slow one gets a place when a later
// ask finds it.
func TestRowCoversSlowPictureDoesNotHoldTheOthers(t *testing.T) {
	r := newRig(t)
	keys := make([]string, 12)
	for i := range 11 {
		keys[i] = string(rune('a' + i))
	}
	keys[11] = "-z"
	pending := uint16(1)
	r.rowPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
		return rowScripted(protocol.ListOK, pending, keys...)(req, held)
	})
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	start := r.now
	for !r.written(1) && r.now.Sub(start) <= ListWait+CaptureInterval {
		r.advance(CaptureInterval)
		r.e.Tick()
	}
	if r.now.Sub(start) > ListWait {
		t.Fatalf("answered %v after the request, past the hold", r.now.Sub(start))
	}
	want := make([]protocol.SongCover, 12)
	for i := range 11 {
		want[i] = protocol.SongCover{File: 21, Cell: byte(i)}
	}
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 1, want))
	if r.covers.songs.flushes != 1 {
		t.Fatalf("%d flushes, want 1", r.covers.songs.flushes)
	}
	// The slow picture arrives: a later ask places it in a new sheet.
	keys[11], pending = "z", 0
	r.see(win1, listRequestPx(10, rowReq(protocol.ListCovers, 0)))
	want[11] = protocol.SongCover{File: 22, Cell: 0}
	r.wantSong(10, 1, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0, want))
}

func TestRowCoversRowAndSongCellsShareTheOpenSheet(t *testing.T) {
	r := newRig(t)
	p := r.rowPlayer(rowScripted(protocol.ListOK, 0, "r1"))
	p.song = scripted(protocol.ListOK, 1, "s1")
	r.link(nonceA)
	r.see(win1, listRequestPx(1, songReq(protocol.ListSongCovers, 1, 0)))
	r.advance(ListWait)
	r.e.Tick()
	// The song waits in the open sheet: another picture is coming.
	r.wantSong(1, 0, songAnswer(protocol.ListSongCovers, protocol.ListOK, 4, 1, 0, 2, make([]protocol.SongCover, 1)))
	if len(r.covers.songs.open) != 1 {
		t.Fatalf("%d cells open after the song answer", len(r.covers.songs.open))
	}
	r.see(win1, listRequestPx(10, rowReq(protocol.ListCovers, 0)))
	r.wantSong(10, 1, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0, songFiles(21, 1)))
	if r.covers.songs.nextFile != 21 || r.covers.songs.cells["s1"] != (art.CellRef{File: 21, Cell: 0}) {
		t.Fatalf("one file expected for both, got last file %d, s1 at %+v", r.covers.songs.nextFile, r.covers.songs.cells["s1"])
	}
	if r.covers.songs.rowQueueCalls != 1 {
		t.Fatalf("%d row queue calls, want 1", r.covers.songs.rowQueueCalls)
	}
}

func TestRowCoversUsedUpPoolAnswersNoPictureNotPending(t *testing.T) {
	r := newRig(t)
	r.covers.songs.init()
	r.covers.songs.refuse["x"] = true
	r.rowPlayer(rowScripted(protocol.ListOK, 0, "x", "a", ""))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0,
		[]protocol.SongCover{{}, {File: 21, Cell: 0}, {}}))
}

func TestRowCoversNeedsReloadIsPending(t *testing.T) {
	r := newRig(t)
	r.covers.reload = true
	r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	if r.written(1) {
		t.Fatal("answered at once although the rows are not final")
	}
	r.advance(ListWait)
	r.e.Tick()
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 2, make([]protocol.SongCover, 2)))
	if r.covers.songs.nextFile != 20 {
		t.Fatal("a file was spent while the game must reload")
	}
}

func TestRowCoversStuckSheetIsPendingAndRetried(t *testing.T) {
	r := newRig(t)
	keys := make([]string, art.SheetCells+1)
	for i := range keys {
		keys[i] = string(rune('A' + i))
	}
	r.covers.songs.init()
	r.covers.songs.failWrites = 2 // the sheet's filling write and the flush
	r.rowPlayer(rowScripted(protocol.ListOK, 0, keys...))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	r.advance(ListWait)
	r.e.Tick()
	// Sixteen rows wait on the write, the seventeenth was turned away for it.
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, art.SheetCells+1, make([]protocol.SongCover, art.SheetCells+1)))
	if r.covers.songs.nextFile != 20 {
		t.Fatal("a file was spent by a failed write")
	}
	// The next ask writes the sheet; the turned-away row still counts as pending.
	r.see(win1, listRequestPx(10, rowReq(protocol.ListCovers, 0)))
	r.advance(ListWait)
	r.e.Tick()
	want := make([]protocol.SongCover, art.SheetCells+1)
	for i := range art.SheetCells {
		want[i] = protocol.SongCover{File: 21, Cell: byte(i)}
	}
	r.wantSong(10, 1, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 1, want))
}

func TestRowCoversStaleAndNoneAnswerWithItemEchoed(t *testing.T) {
	r := newRig(t)
	r.rowPlayer(rowScripted(protocol.ListStale, 0))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 2)))
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListStale, 2, 0, nil))

}

func TestRowCoversFromAPlayerWithoutThemAnswerNoneWithItemEchoed(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListSearchCovers, 3)))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListSearchCovers, Status: protocol.ListNone, Item: protocol.RowPlaces, Offset: 3})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the none answer does not echo the form")
	}
}

func TestCoversWithoutTheFlagAreTheOldOneBytePerRowForm(t *testing.T) {
	for _, kind := range []byte{protocol.ListCovers, protocol.ListSearchCovers} {
		for _, item := range []uint16{0, 7} {
			t.Run(fmt.Sprint("kind ", kind, " item ", item), func(t *testing.T) {
				testOldCoversForm(t, kind, item)
			})
		}
	}
}

func testOldCoversForm(t *testing.T, kind byte, item uint16) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 5, "other": 6}
	p := r.rowPlayer(rowScripted(protocol.ListOK, 0, "a"))
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListOK, Rev: 4, Pending: 0,
		Covers: [][]byte{[]byte("sheet"), nil, []byte("other")}, Keys: []string{"k1", "", "k2"}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: kind, Rev: 4, Item: item, Offset: 16}))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: kind, Status: protocol.ListOK, Rev: 4, Offset: 16,
		Covers: []byte{5, 0, 6}})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatalf("item %d: the old answer changed", item)
	}
	if len(p.rowAsks) != 0 {
		t.Fatalf("item %d: the row source was asked", item)
	}
	// The old form registers cell (offset+i) mod 16 of the file placed.
	if len(r.covers.songs.registered) != 2 || r.covers.songs.registered[0] != (registration{"k1", 5, 0}) ||
		r.covers.songs.registered[1] != (registration{"k2", 6, 2}) {
		t.Fatalf("item %d: registered %+v", item, r.covers.songs.registered)
	}
}

func indexRows() []protocol.IndexRow {
	return []protocol.IndexRow{{Kind: protocol.RowSong, Name: "A", Sub: "B", Count: 60}, {Kind: protocol.RowAlbum, Name: "C"}}
}

func TestIndexWithNoRowArtSpendsNoFileAndCarriesNoArt(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 5}
	r.player.list = protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 2, Index: indexRows(),
		IndexCovers: [][]byte{[]byte("sheet"), []byte("sheet")}, IndexKeys: []string{"k1", "k2"}, CoversPending: 1}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListIndex, Rev: 4, Item: protocol.NoRowArt}))
	if !r.written(1) {
		t.Fatal("the rows were held for pictures the game does not want")
	}
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Item: protocol.NoRowArt,
		Total: 2, Index: indexRows()})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the rows carry art")
	}
	if len(r.covers.placed) != 0 || len(r.covers.songs.registered) != 0 {
		t.Fatalf("a file was spent: placed %d, registered %d", len(r.covers.placed), len(r.covers.songs.registered))
	}
}

func TestSearchRowsWithNoRowArtSpendNoFile(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 5}
	r.player.list = protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4, Total: 2, Index: indexRows(),
		IndexCovers: [][]byte{[]byte("sheet"), nil}, IndexKeys: []string{"k1", ""}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearch, Rev: 4, Item: protocol.NoRowArt}))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4, Item: protocol.NoRowArt,
		Total: 2, Index: indexRows()})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the search rows carry art")
	}
	if len(r.covers.placed) != 0 {
		t.Fatal("a file was spent")
	}
}

func TestIndexWithoutTheFlagStillPlacesSheets(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 5}
	r.player.list = protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 2, Index: indexRows(),
		IndexCovers: [][]byte{[]byte("sheet"), nil}, IndexKeys: []string{"k1", ""}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListIndex, Rev: 4}))
	withArt := indexRows()
	withArt[0].Art = 5
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 2, Index: withArt})
	if !bytes.Equal(r.slotBytes(1), want[0]) || len(r.covers.placed) != 1 {
		t.Fatal("the rows lost their art")
	}
}

func TestTracksRequestWithItemTwoIsNotTakenForTheFlag(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Total: 1,
		Tracks: []protocol.QueueTrack{{Title: "T"}}, CoversPending: 1}
	r.link(nonceA)
	// Item 2 is row number 2 of the list here: the wait for covers applies as before.
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListTracks, Rev: 4, Item: protocol.NoRowArt}))
	if r.written(1) || r.e.pending == nil {
		t.Fatal("a tracks request with item 2 was answered at once")
	}
}

func TestNewUILoadForgetsRowPlaces(t *testing.T) {
	r := newRig(t)
	store := r.realStore(t)
	pending := uint16(1)
	r.rowPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
		return rowScripted(protocol.ListOK, pending, "a")(req, held)
	})
	r.link(nonceA)
	// "a" waits in the open sheet while another picture is still coming.
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	if store.OpenCells() != 1 || r.e.openedAt.IsZero() {
		t.Fatalf("%d open cells, opened at %v", store.OpenCells(), r.e.openedAt)
	}
	r.advance(time.Second)
	r.see(win1, helloPx(nonceB, 0))
	if store.OpenCells() != 0 || !r.e.openedAt.IsZero() {
		t.Fatalf("a new UI load kept %d open cells, opened at %v", store.OpenCells(), r.e.openedAt)
	}
	// The same key is queued again in the new load and, nothing else coming, placed.
	pending = 0
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	ref, ok := store.Lookup("a")
	if !ok || ref.File == 0 {
		t.Fatal("the picture was not placed again in the new load")
	}
	want := listFonts(1, nonceB, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0, []protocol.SongCover{{File: ref.File, Cell: ref.Cell}}))
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the new load was not answered with the new place")
	}
}

func TestRowCoversRealStoreShareOneCellAcrossRowsAndSongs(t *testing.T) {
	r := newRig(t)
	store := r.realStore(t)
	p := r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b"))
	p.song = scripted(protocol.ListOK, 0, "b", "c")
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	r.see(win1, listRequestPx(10, songReq(protocol.ListSongCovers, 1, 0)))
	a, _ := store.Lookup("a")
	b, _ := store.Lookup("b")
	c, _ := store.Lookup("c")
	// The row's sheet holds a and b; the song's b is the same cell, c is new.
	if a.File == 0 || a.File != b.File || a.Cell != 0 || b.Cell != 1 || c.File == 0 || c.File == a.File {
		t.Fatalf("places a=%+v b=%+v c=%+v", a, b, c)
	}
}

func TestRowCoversRecordTheSheetWriteWithPlainFields(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	rec, err := timing.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.e.d.Timing = rec
	r.rowPlayer(rowScripted(protocol.ListOK, 0, "a", "b"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListSearchCovers, 0)))
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, timing.FileName))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{" sheet for=search stage=write cells=2 ", " ans kind=searchcovers slot=1 result=ok "} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in %q", want, text)
		}
	}
}

func TestRowCoversNewSheetStartedByOverflowGetsItsOwnWait(t *testing.T) {
	r := newRig(t)
	first := make([]string, 10)
	both := make([]string, 20)
	for i := range both {
		both[i] = string(rune('A'+i/10)) + string(rune('0'+i%10))
	}
	copy(first, both)
	keys := first
	r.rowPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
		return rowScripted(protocol.ListOK, 1, keys...)(req, held)
	})
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	r.advance(RowSheetWait / 2)
	r.e.Tick()
	if r.covers.songs.nextFile != 20 {
		t.Fatal("a file was spent by the first ask")
	}
	// Ten more pictures: six fill and write the first sheet, four start a new one now.
	keys = both
	r.see(win1, listRequestPx(10, rowReq(protocol.ListCovers, 0)))
	r.advance(RowSheetWait / 2)
	r.e.Tick()
	// The new sheet has waited half RowSheetWait only, the first sheet's time
	// would have run out: it is not written part full.
	if r.covers.songs.nextFile != 21 || r.covers.songs.flushes != 0 || r.written(10) {
		t.Fatalf("last file %d, %d flushes, written %v: the new sheet was written before its own wait",
			r.covers.songs.nextFile, r.covers.songs.flushes, r.written(10))
	}
	r.advance(RowSheetWait)
	r.e.Tick()
	if r.covers.songs.nextFile != 22 || r.covers.songs.flushes != 1 {
		t.Fatalf("last file %d, %d flushes: the new sheet was not written after its own wait", r.covers.songs.nextFile, r.covers.songs.flushes)
	}
}

func TestRowCoversWithoutAStoreAnswerNoPicturesAndNothingPending(t *testing.T) {
	r := newRig(t)
	r.covers.poolErr = os.ErrPermission // the cover files cannot be made: covers are off
	r.rowPlayer(rowScripted(protocol.ListOK, 2, "a", "-b", "c"))
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListSearchCovers, 0)))
	if !r.written(1) {
		t.Fatal("held although nothing can be placed")
	}
	r.wantSong(1, 0, rowAnswer(protocol.ListSearchCovers, protocol.ListOK, 0, 0, make([]protocol.SongCover, 3)))
}

func TestRowCoversRefusedRowIsNotFetchedAndNotPending(t *testing.T) {
	r := newRig(t)
	r.covers.songs.init()
	r.covers.songs.refuseRow = map[string]bool{"x": true}
	var heldX bool
	r.rowPlayer(func(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
		heldX = held("x")
		return protocol.RowCoverAnswer{Status: protocol.ListOK, Rev: req.Rev, Offset: req.Offset, Rows: pics(held, "x", "a")}
	})
	r.link(nonceA)
	r.see(win1, listRequestPx(1, rowReq(protocol.ListCovers, 0)))
	if !heldX {
		t.Fatal("the source was not told the refused picture is not wanted")
	}
	r.wantSong(1, 0, rowAnswer(protocol.ListCovers, protocol.ListOK, 0, 0, []protocol.SongCover{{}, {File: 21, Cell: 0}}))
	if n := r.covers.songs.queueCalls["x"]; n != 0 {
		t.Fatalf("the refused picture was queued %d times", n)
	}
}

// A game that asks for art with its rows is answered as before: the rows carry
// pool files and wait briefly for pictures still being fetched.
func TestRowsAskedWithCoversCarryArtAndWaitForThem(t *testing.T) {
	for _, kind := range []byte{protocol.ListIndex, protocol.ListSearch} {
		t.Run(fmt.Sprint("kind ", kind), func(t *testing.T) {
			r := newRig(t)
			r.covers.placeMap = map[string]byte{"sheet": 5}
			r.player.list = protocol.List{Kind: kind, Status: protocol.ListOK, Rev: 4, Total: 2, Index: indexRows(),
				IndexCovers: [][]byte{nil, nil}, IndexKeys: []string{"k1", ""}, CoversPending: 1}
			r.link(nonceA)
			r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: kind, Rev: 4, Item: protocol.SearchWithCovers}))
			if r.written(1) || r.e.pending == nil {
				t.Fatal("answered while the covers asked with the rows were still coming")
			}
			r.advance(100 * time.Millisecond)
			r.player.list.IndexCovers, r.player.list.CoversPending = [][]byte{[]byte("sheet"), nil}, 0
			r.e.Tick()
			withArt := indexRows()
			withArt[0].Art = 5
			want := listFonts(1, nonceA, 0, protocol.List{Kind: kind, Status: protocol.ListOK, Rev: 4, Item: protocol.SearchWithCovers,
				Total: 2, Index: withArt})
			if !bytes.Equal(r.slotBytes(1), want[0]) {
				t.Fatal("the rows did not go out with their art")
			}
		})
	}
}
