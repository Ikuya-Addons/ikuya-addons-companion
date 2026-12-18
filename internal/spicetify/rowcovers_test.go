package spicetify

import (
	"fmt"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func (r *songRig) libraryRowReq(offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: protocol.ListCovers, Rev: r.rev(), Offset: offset}
}

// settleRows asks until nothing of the range is pending.
func (r *songRig) settleRows(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	r.t.Helper()
	var a protocol.RowCoverAnswer
	waitUntil(r.t, func() bool {
		a = r.src.RowCovers(req, held)
		return a.Status == protocol.ListOK && a.Pending == 0
	}, "the rows' pictures")
	return a
}

// idle reports whether no picture is being fetched by any route.
func (r *songRig) idle() bool {
	r.src.mu.Lock()
	defer r.src.mu.Unlock()
	return len(r.src.covers.fetching) == 0 && len(r.src.imgFetching) == 0 && len(r.src.songFetching) == 0
}

func TestRowCoversLibraryStatuses(t *testing.T) {
	r := newSongRig(t)
	if a := r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: 1}, never); a.Status != protocol.ListNone {
		t.Fatalf("no library: status %d", a.Status)
	}
	r.libraryRows(songKey(1), songKey(2))
	rev := r.rev()
	a := r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: rev + 1, Offset: 1}, never)
	if a.Status != protocol.ListStale || a.Rev != rev || a.Offset != 1 {
		t.Fatalf("stale: %+v", a)
	}
	a = r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: rev, Offset: 3}, never)
	if a.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", a)
	}
	a = r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListIndex, Rev: rev}, never)
	if a.Status != protocol.ListNone {
		t.Fatalf("another kind: %+v", a)
	}
}

func TestRowCoversRowWithoutArtOrKeyIsEmptyAndNotPending(t *testing.T) {
	r := newSongRig(t)
	r.src.PushLibrary(r.fb, []Row{
		{Kind: protocol.RowPlaylist, Name: "A", URI: "spotify:playlist:L0"},
		{Kind: protocol.RowPlaylist, Name: "B", URI: "spotify:playlist:L1", Art: true},
	})
	a := r.src.RowCovers(r.libraryRowReq(0), never)
	if a.Status != protocol.ListOK || a.Pending != 0 || len(a.Rows) != 2 {
		t.Fatalf("%+v", a)
	}
	for i, row := range a.Rows {
		if row.Key != "" || row.Cell != nil {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	if !r.idle() || r.coverAsks() != 0 {
		t.Fatal("a fetch was started for a row without a picture identity")
	}
}

func TestRowCoversHeldKeyIsNamedWithoutBytesAndNotFetched(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1))
	a := r.src.RowCovers(r.libraryRowReq(0), func(k string) bool { return k == songKey(1) })
	if a.Status != protocol.ListOK || a.Pending != 0 || a.Rows[0].Key != songKey(1) || a.Rows[0].Cell != nil {
		t.Fatalf("%+v", a)
	}
	if !r.idle() || r.coverAsks() != 0 {
		t.Fatal("a held picture was fetched")
	}
}

func TestRowCoversKnownCellIsReturnedWithItsKey(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1))
	r.settleLibrary()
	a := r.src.RowCovers(r.libraryRowReq(0), never)
	if a.Pending != 0 || a.Rows[0].Key != songKey(1) || len(a.Rows[0].Cell) != art.CellBytes {
		t.Fatalf("%+v", a)
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks", n)
	}
}

func TestRowCoversUnknownPictureIsPendingAndStartsOneFetch(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1), songKey(1))
	r.hold()
	a := r.src.RowCovers(r.libraryRowReq(0), never)
	if a.Status != protocol.ListOK || a.Pending != 2 || len(a.Rows) != 2 || a.Rows[0].Key != "" {
		t.Fatalf("%+v", a)
	}
	r.waitAsks(1)
	r.release()
	a = r.settleRows(r.libraryRowReq(0), never)
	if len(a.Rows[0].Cell) != art.CellBytes || len(a.Rows[1].Cell) != art.CellBytes {
		t.Fatalf("%+v", a)
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks for one picture", n)
	}
}

func TestRowCoversFailedPictureIsEmptyNotPending(t *testing.T) {
	r := newSongRig(t)
	r.mu.Lock()
	r.fails["spotify:playlist:L0"] = true
	r.mu.Unlock()
	r.libraryRows(songKey(1))
	a := r.settleRows(r.libraryRowReq(0), never)
	if a.Rows[0].Key != "" || a.Rows[0].Cell != nil {
		t.Fatalf("%+v", a)
	}
	// Within the pause nothing is asked again.
	a = r.src.RowCovers(r.libraryRowReq(0), never)
	if a.Pending != 0 || !r.idle() || r.coverAsks() != 1 {
		t.Fatalf("%+v, %d asks", a, r.coverAsks())
	}
}

func TestRowCoversReusesACellKeptForASong(t *testing.T) {
	r := newSongRig(t)
	r.libraryWithArt(songKey(1), []TrackRow{song(1, songKey(1))})
	r.open(0)
	r.settle(r.songReq(0, 0), never)
	a := r.src.RowCovers(r.libraryRowReq(0), never)
	if a.Pending != 0 || a.Rows[0].Key != songKey(1) || len(a.Rows[0].Cell) != art.CellBytes {
		t.Fatalf("%+v", a)
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks", n)
	}
}

func TestRowCoversSearchSetLoadingAnswersLoading(t *testing.T) {
	r := newSongRig(t)
	r.src.mu.Lock()
	r.src.search.cur = &resultSet{rev: 7, status: searchLoading}
	r.src.mu.Unlock()
	a := r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 7}, never)
	if a.Status != protocol.ListLoading || a.Rev != 7 {
		t.Fatalf("%+v", a)
	}
	a = r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 8}, never)
	if a.Status != protocol.ListStale || a.Rev != 7 {
		t.Fatalf("stale: %+v", a)
	}
	r.src.mu.Lock()
	r.src.search.cur = nil
	r.src.mu.Unlock()
	if a := r.src.RowCovers(protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 7}, never); a.Status != protocol.ListNone {
		t.Fatalf("no set: %+v", a)
	}
}

func TestRowCoversSearchCellsDoneAndFailed(t *testing.T) {
	r := newSongRig(t)
	r.mu.Lock()
	r.fails["spotify:playlist:"+sid(51)] = true
	r.mu.Unlock()
	rev := r.startSearch(songKey(1), songKey(2), "")
	req := searchCoversReq(rev, 0)
	a := r.settleRows(req, never)
	if len(a.Rows) != 3 || a.Rows[0].Key != songKey(1) || len(a.Rows[0].Cell) != art.CellBytes {
		t.Fatalf("%+v", a)
	}
	if a.Rows[1].Key != "" || a.Rows[1].Cell != nil || a.Rows[2].Key != "" {
		t.Fatalf("failed or keyless rows: %+v", a.Rows)
	}
	if a2 := r.src.RowCovers(searchCoversReq(rev, 1), never); a2.Offset != 1 || len(a2.Rows) != 2 {
		t.Fatalf("offset: %+v", a2)
	}
	if a2 := r.src.RowCovers(searchCoversReq(rev, 4), never); a2.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", a2)
	}
}

func TestRowCoversSearchRowsWaitForTheirFetchesAndTakeLibraryCells(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1))
	r.settleLibrary()
	r.hold()
	rev := r.startSearch(songKey(1), songKey(2))
	a := r.src.RowCovers(searchCoversReq(rev, 0), never)
	if a.Pending != 1 || len(a.Rows[0].Cell) != art.CellBytes || a.Rows[1].Key != "" {
		t.Fatalf("%+v", a)
	}
	r.release()
	a = r.settleRows(searchCoversReq(rev, 0), never)
	if len(a.Rows[1].Cell) != art.CellBytes {
		t.Fatalf("%+v", a)
	}
	if n := r.coverAsks(); n != 2 {
		t.Fatalf("%d asks for two pictures", n)
	}
}

func TestRowCoversHeldIsCalledWithoutTheLock(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.src.RowCovers(r.libraryRowReq(0), func(string) bool {
			r.src.State(r.clk.Now()) // takes the Source's lock
			return false
		})
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("held ran under the Source's lock")
	}
}

func TestRowCoversHeldIsCalledOncePerKey(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1), songKey(1), songKey(2))
	calls := map[string]int{}
	r.src.RowCovers(r.libraryRowReq(0), func(k string) bool { calls[k]++; return true })
	if len(calls) != 2 || calls[songKey(1)] != 1 || calls[songKey(2)] != 1 {
		t.Fatalf("%v", calls)
	}
}

func TestRowCoversDoesNotBuildSheets(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1), songKey(2))
	r.settleRows(r.libraryRowReq(0), never)
	rev := r.startSearch(songKey(3))
	r.settleRows(searchCoversReq(rev, 0), never)
	r.src.mu.Lock()
	defer r.src.mu.Unlock()
	if n := len(r.src.covers.sheets); n != 0 {
		t.Fatalf("%d library sheets built", n)
	}
	set := r.src.search.cur
	if set.asked || len(set.sheets) != 0 {
		t.Fatalf("the set's sheet building was started: asked %v, %d sheets", set.asked, len(set.sheets))
	}
}

func TestRowCoversAnswerAtMostThirtyRows(t *testing.T) {
	r := newSongRig(t)
	cks := make([]string, 40)
	for i := range cks {
		cks[i] = fmt.Sprintf("%012x", 0xb00000+i)
	}
	r.libraryRows(cks...)
	a := r.src.RowCovers(r.libraryRowReq(0), func(string) bool { return true })
	if len(a.Rows) != protocol.MaxCoverRows {
		t.Fatalf("%d rows", len(a.Rows))
	}
	a = r.src.RowCovers(r.libraryRowReq(30), func(string) bool { return true })
	if len(a.Rows) != 10 {
		t.Fatalf("%d rows from 30", len(a.Rows))
	}
}
