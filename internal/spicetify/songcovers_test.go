package spicetify

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/art"
	"github.com/wowify/wowify/companion/internal/protocol"
)

// songClock is a clock a test moves by hand.
type songClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *songClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *songClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// songRig is a Source fed by a fake backend that serves canned lists of songs
// and pictures, and counts what it was asked.
type songRig struct {
	t   *testing.T
	src *Source
	fb  *fakeBackend
	clk *songClock

	mu     sync.Mutex
	lists  map[string][]TrackRow // list address to its songs
	asks   map[string]int        // "cover" asks by address
	fails  map[string]bool       // addresses whose cover ask is refused
	gate   chan struct{}         // when not nil, a cover ask waits for it to close
	pages  int                   // "tracks" asks
	search []Row                 // what a search answers
	shade  uint8
}

func newSongRig(t *testing.T) *songRig {
	t.Helper()
	r := &songRig{
		t:     t,
		clk:   &songClock{t: time.Unix(1_700_000_000, 0)},
		lists: map[string][]TrackRow{},
		asks:  map[string]int{},
		fails: map[string]bool{},
		shade: 30,
	}
	r.src = NewSource(r.clk.Now, nil)
	t.Cleanup(func() {
		r.release()
		_ = r.src.Close()
	})
	r.fb = &fakeBackend{reply: r.reply}
	r.src.Attach(r.fb)
	r.src.PushState(r.fb, PlayState{Title: "S", Artist: "A", CanSearch: true})
	return r
}

func (r *songRig) reply(name string, arg any) (Reply, error) {
	m, _ := arg.(map[string]any)
	switch name {
	case "tracks":
		r.mu.Lock()
		defer r.mu.Unlock()
		r.pages++
		rows := r.lists[fmt.Sprint(m["uri"])]
		off, _ := m["offset"].(int)
		off = min(off, len(rows))
		return Reply{Tracks: &TrackPage{Total: len(rows), Offset: off, Rows: rows[off:min(len(rows), off+protocol.MaxListRows)]}}, nil
	case "search":
		r.mu.Lock()
		defer r.mu.Unlock()
		return Reply{Rows: r.search}, nil
	case "cover":
		uri := fmt.Sprint(m["uri"])
		r.mu.Lock()
		r.asks[uri]++
		gate, fail := r.gate, r.fails[uri]
		r.shade++
		shade := r.shade
		r.mu.Unlock()
		if gate != nil {
			<-gate
		}
		if fail {
			return Reply{Err: errors.New("no picture")}, nil
		}
		return Reply{Image: decodeB64(r.t, jpegB64(r.t, shade))}, nil
	}
	return Reply{}, nil
}

// hold makes cover asks wait until release.
func (r *songRig) hold() {
	r.mu.Lock()
	r.gate = make(chan struct{})
	r.mu.Unlock()
}

func (r *songRig) release() {
	r.mu.Lock()
	if r.gate != nil {
		close(r.gate)
		r.gate = nil
	}
	r.mu.Unlock()
}

func (r *songRig) coverAsks() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.asks {
		n += c
	}
	return n
}

func (r *songRig) asksFor(uri string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.asks[uri]
}

func (r *songRig) pageAsks() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pages
}

func songID(n int) string { return fmt.Sprintf("%022d", n) }

func songKey(n int) string { return fmt.Sprintf("%012x", 0xa00000+n) }

// song is a row of a list with the album picture identity ck ("" for none).
func song(n int, ck string) TrackRow {
	return TrackRow{Title: fmt.Sprint("T", n), Artist: "A", DurationMs: 1000, TrackID: songID(n), CoverKey: ck}
}

// library sets the library and the songs of each list; list i has address
// "spotify:playlist:L<i>".
func (r *songRig) library(kinds []byte, lists ...[]TrackRow) {
	r.t.Helper()
	var rows []Row
	r.mu.Lock()
	for i, l := range lists {
		uri := fmt.Sprintf("spotify:playlist:L%d", i)
		r.lists[uri] = l
		kind := protocol.RowPlaylist
		if i < len(kinds) {
			kind = kinds[i]
		}
		rows = append(rows, Row{Kind: kind, Name: fmt.Sprint("List", i), URI: uri})
	}
	r.mu.Unlock()
	r.src.PushLibrary(r.fb, rows)
}

// open reads the first page of library row item, as the game does when it
// opens the list.
func (r *songRig) open(item uint16) {
	r.t.Helper()
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: r.rev(), Item: item}
	waitUntil(r.t, func() bool { return r.src.List(req).Status == protocol.ListOK }, "the page")
}

func (r *songRig) rev() byte { return r.src.State(r.clk.Now()).LibraryRev }

func (r *songRig) songReq(item, offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: protocol.ListSongCovers, Rev: r.rev(), Item: item, Offset: offset}
}

func never(string) bool { return false }

// settle asks until nothing of the range is pending.
func (r *songRig) settle(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	r.t.Helper()
	var a protocol.SongCoverAnswer
	waitUntil(r.t, func() bool {
		a = r.src.SongCovers(req, held)
		return a.Status == protocol.ListOK && a.Pending == 0
	}, "the songs' pictures")
	return a
}

func TestTracksMessageReadsCk(t *testing.T) {
	rowMsg := func(ck string, uri string) string {
		return fmt.Sprintf(`{"id":1,"total":1,"tracks":[{"title":"t","artist":"a","durationMs":1,"uri":%q,"ck":%q}]}`, uri, ck)
	}
	track := "spotify:track:" + songID(1)
	cases := []struct {
		name, ck, uri, want string
	}{
		{"valid", "0123456789ab", track, "0123456789ab"},
		{"too long", "0123456789abc", track, ""},
		{"too short", "0123456789a", track, ""},
		{"upper case", "0123456789AB", track, ""},
		{"not hex", "0123456789xy", track, ""},
		{"no address", "0123456789ab", "", ""},
		{"not a track", "0123456789ab", "spotify:episode:" + songID(1), ""},
		{"none sent", "", track, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d, err := parseTracks(rowMsg(tc.ck, tc.uri))
			if err != nil || len(d.cks) != 1 || d.cks[0] != tc.want {
				t.Fatalf("cks %v, err %v; want %q", d.cks, err, tc.want)
			}
		})
	}
	_, d, err := parseTracks(`{"id":1,"total":2,"tracks":[{"title":"a","uri":"spotify:track:` + songID(1) + `"},{"title":"b"}]}`)
	if err != nil || len(d.cks) != 2 || d.cks[0] != "" || d.cks[1] != "" {
		t.Fatalf("a reply with no ck: %v %v", d.cks, err)
	}
}

func TestSongCoversKeepTheCoverKeyWithThePage(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1)), song(2, ""), song(3, songKey(3)), {Title: "local", CoverKey: songKey(4)}})
	r.open(0)
	r.src.mu.Lock()
	defer r.src.mu.Unlock()
	e, ok := r.src.lib.pages[pageKey{"spotify:playlist:L0", 0}]
	if !ok {
		t.Fatal("no page kept")
	}
	want := []string{songKey(1), "", songKey(3), ""}
	if fmt.Sprint(e.cks) != fmt.Sprint(want) || len(e.ids) != len(want) {
		t.Fatalf("cks %q, ids %q", e.cks, e.ids)
	}
}

func TestTwoSongsOfOneAlbumAreOneAsk(t *testing.T) {
	r := newSongRig(t)
	var rows []TrackRow
	for i := range 10 {
		ck := songKey(1)
		if i >= 8 {
			ck = songKey(2 + i)
		}
		rows = append(rows, song(i, ck))
	}
	r.library(nil, rows)
	r.open(0)
	a := r.settle(r.songReq(0, 0), never)
	if len(a.Rows) != 10 {
		t.Fatalf("%d rows", len(a.Rows))
	}
	if n := r.coverAsks(); n != 3 {
		t.Fatalf("%d cover asks for three pictures", n)
	}
	first := a.Rows[0]
	if first.Key != songKey(1) || len(first.Cell) != art.CellBytes {
		t.Fatalf("first row %q with %d bytes", first.Key, len(first.Cell))
	}
	for i := range 8 {
		if a.Rows[i].Key != songKey(1) || !bytes.Equal(a.Rows[i].Cell, first.Cell) {
			t.Fatalf("row %d does not carry the shared picture", i)
		}
	}
	if a.Rows[8].Key != songKey(10) || bytes.Equal(a.Rows[8].Cell, first.Cell) {
		t.Fatal("another album shares the first picture")
	}
	// Asking again asks nothing more.
	r.settle(r.songReq(0, 0), never)
	if n := r.coverAsks(); n != 3 {
		t.Fatalf("a repeated request asked again: %d", n)
	}
}

func TestHeldKeyIsNeitherFetchedNorCopied(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1)), song(2, songKey(1))})
	r.open(0)
	// First the picture is fetched and kept, then the store holds it.
	r.settle(r.songReq(0, 0), never)
	if _, ok := r.src.songCells[songKey(1)]; !ok {
		t.Fatal("the cell was not kept")
	}
	held := func(k string) bool { return k == songKey(1) }
	a := r.src.SongCovers(r.songReq(0, 0), held)
	for i, row := range a.Rows {
		if row.Key != songKey(1) || row.Cell != nil {
			t.Fatalf("row %d: %q with %d bytes", i, row.Key, len(row.Cell))
		}
	}
	if _, ok := r.src.songCells[songKey(1)]; ok {
		t.Fatal("a held picture stayed in the cell cache")
	}
	// A key held from the start is never asked for.
	r2 := newSongRig(t)
	r2.library(nil, []TrackRow{song(1, songKey(5)), song(2, songKey(5))})
	r2.open(0)
	a = r2.src.SongCovers(r2.songReq(0, 0), func(string) bool { return true })
	if a.Status != protocol.ListOK || a.Pending != 0 || a.Rows[0].Key != songKey(5) || a.Rows[0].Cell != nil {
		t.Fatalf("held from the start: %+v", a)
	}
	if n := r2.coverAsks(); n != 0 {
		t.Fatalf("%d asks for a held picture", n)
	}
}

func TestInFlightFetchIsJoined(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))}, []TrackRow{song(2, songKey(1))})
	r.open(0)
	r.open(1)
	r.hold()
	a := r.src.SongCovers(r.songReq(0, 0), never)
	if a.Status != protocol.ListOK || a.Pending != 1 {
		t.Fatalf("first list: %+v", a)
	}
	b := r.src.SongCovers(r.songReq(1, 0), never)
	if b.Status != protocol.ListOK || b.Pending != 1 || b.Rows[0].Cell != nil {
		t.Fatalf("second list: %+v", b)
	}
	r.release()
	got := r.settle(r.songReq(1, 0), never)
	if len(got.Rows[0].Cell) != art.CellBytes {
		t.Fatal("the joined fetch gave no picture")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks, want 1 for a picture two lists share", n)
	}
}

// libraryWithArt makes a library whose first row has a cover of identity ck.
func (r *songRig) libraryWithArt(ck string, songs []TrackRow) {
	r.mu.Lock()
	r.lists["spotify:playlist:L0"] = songs
	r.mu.Unlock()
	r.src.PushLibrary(r.fb, []Row{{Kind: protocol.RowPlaylist, Name: "Mix", URI: "spotify:playlist:L0", Art: true, CoverKey: ck}})
}

func TestALibraryCoverWithTheSameIdentityIsNotFetchedAgain(t *testing.T) {
	r := newSongRig(t)
	r.libraryWithArt(songKey(1), []TrackRow{song(1, songKey(1))})
	r.open(0)
	waitUntil(t, func() bool {
		a := r.src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: r.rev()})
		return a.Status == protocol.ListOK && a.Pending == 0 && a.Covers[0] != nil
	}, "the library cover")
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks for the library cover", n)
	}
	a := r.settle(r.songReq(0, 0), never)
	if a.Rows[0].Key != songKey(1) || len(a.Rows[0].Cell) != art.CellBytes {
		t.Fatalf("the song did not take the library's picture: %+v", a.Rows[0].Key)
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("a song of the same picture asked again: %d asks", n)
	}
}

func TestASongCoverIsTakenByALibraryRow(t *testing.T) {
	r := newSongRig(t)
	r.libraryWithArt(songKey(1), []TrackRow{song(1, songKey(1))})
	r.open(0)
	r.settle(r.songReq(0, 0), never)
	if n := r.asksFor("spotify:track:" + songID(1)); n != 1 {
		t.Fatalf("%d asks for the song", n)
	}
	var a protocol.CoverAnswer
	waitUntil(t, func() bool {
		a = r.src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: r.rev()})
		return a.Status == protocol.ListOK && a.Pending == 0 && len(a.Covers) == 1 && a.Covers[0] != nil
	}, "the library cover from the song's picture")
	if n := r.asksFor("spotify:playlist:L0"); n != 0 {
		t.Fatalf("the library cover was asked for: %d", n)
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks in all", n)
	}
	if len(a.Keys) != 1 || a.Keys[0] != songKey(1) {
		t.Fatalf("keys %q", a.Keys)
	}
}

func TestASearchCoverIsSharedWithSongs(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(7))})
	r.open(0)
	r.mu.Lock()
	r.search = []Row{{Kind: protocol.RowPlaylist, Name: "Found", URI: "spotify:playlist:" + sid(9), Art: true, CoverKey: songKey(7)}}
	r.mu.Unlock()
	if err := r.src.Do(query("x")); err != nil {
		t.Fatal(err)
	}
	rev := r.src.State(r.clk.Now()).SearchRev
	waitUntil(t, func() bool {
		a := r.src.Covers(searchCoversReq(rev, 0))
		return a.Status == protocol.ListOK && a.Pending == 0 && len(a.Covers) == 1 && a.Covers[0] != nil
	}, "the search cover")
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks for the search cover", n)
	}
	a := r.settle(r.songReq(0, 0), never)
	if len(a.Rows[0].Cell) != art.CellBytes {
		t.Fatal("the song did not take the search result's picture")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("a song of the same picture asked again: %d asks", n)
	}
}

func TestASearchRowTakesTheSongsPicture(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(7))})
	r.open(0)
	r.settle(r.songReq(0, 0), never)
	r.mu.Lock()
	r.search = []Row{{Kind: protocol.RowPlaylist, Name: "Found", URI: "spotify:playlist:" + sid(9), Art: true, CoverKey: songKey(7)}}
	r.mu.Unlock()
	if err := r.src.Do(query("x")); err != nil {
		t.Fatal(err)
	}
	rev := r.src.State(r.clk.Now()).SearchRev
	waitUntil(t, func() bool {
		a := r.src.Covers(searchCoversReq(rev, 0))
		return a.Status == protocol.ListOK && a.Pending == 0 && len(a.Covers) == 1 && a.Covers[0] != nil
	}, "the search cover")
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks in all", n)
	}
}

func TestAlbumAnswersNoPicturesAtOnce(t *testing.T) {
	r := newSongRig(t)
	r.library([]byte{protocol.RowAlbum}, []TrackRow{song(1, songKey(1)), song(2, songKey(2)), song(3, songKey(3))})
	r.open(0)
	a := r.src.SongCovers(r.songReq(0, 1), never)
	if a.Status != protocol.ListOK || a.Pending != 0 || len(a.Rows) != 2 || a.Item != 0 || a.Offset != 1 {
		t.Fatalf("%+v", a)
	}
	for i, row := range a.Rows {
		if row.Key != "" || row.Cell != nil {
			t.Fatalf("row %d is not empty", i)
		}
	}
	if n := r.coverAsks(); n != 0 {
		t.Fatalf("%d asks for an album", n)
	}
}

func TestRowsWithoutIdentityStayText(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{
		{Title: "local file", CoverKey: songKey(1)}, // no track address
		song(2, ""),
		song(3, "NOTAKEY"),
	})
	r.open(0)
	a := r.src.SongCovers(r.songReq(0, 0), never)
	if a.Status != protocol.ListOK || a.Pending != 0 || len(a.Rows) != 3 {
		t.Fatalf("%+v", a)
	}
	for i, row := range a.Rows {
		if row.Key != "" || row.Cell != nil {
			t.Fatalf("row %d has a picture", i)
		}
	}
	if n := r.coverAsks(); n != 0 {
		t.Fatalf("%d asks", n)
	}
}

func TestExpiredPageIsReadAgainNotAnsweredNone(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1)), song(2, songKey(2))})
	r.open(0)
	before := r.pageAsks()
	r.clk.Advance(pageTTL + time.Second)
	a := r.src.SongCovers(r.songReq(0, 0), never)
	if a.Status != protocol.ListOK && a.Status != protocol.ListLoading {
		t.Fatalf("status %d", a.Status)
	}
	if a.Status == protocol.ListOK && (a.Pending == 0 || len(a.Rows) != 2) {
		t.Fatalf("the forgotten page was answered: %+v", a)
	}
	waitUntil(t, func() bool { return r.pageAsks() > before }, "a page read")
	got := r.settle(r.songReq(0, 0), never)
	if got.Rows[0].Key != songKey(1) || got.Rows[1].Key != songKey(2) {
		t.Fatalf("rows after the read: %+v", got.Rows)
	}
}

func TestPageForgottenMidListIsReadAgain(t *testing.T) {
	r := newSongRig(t)
	var rows []TrackRow
	for i := range 60 {
		rows = append(rows, song(i, songKey(i)))
	}
	r.library(nil, rows)
	r.open(0)
	// Rows 20 to 49 span the first page and a second one that is not kept.
	req := r.songReq(0, 20)
	a := r.src.SongCovers(req, never)
	if a.Status != protocol.ListOK || a.Pending == 0 {
		t.Fatalf("a row of an unread page counted done: %+v", a)
	}
	got := r.settle(req, never)
	if len(got.Rows) != protocol.MaxSongCoverRows || got.Rows[29].Key != songKey(49) {
		t.Fatalf("rows %d, last %q", len(got.Rows), got.Rows[len(got.Rows)-1].Key)
	}
}

func TestStaleRevisionAnswersStale(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))})
	req := r.songReq(0, 0)
	req.Rev += 5
	a := r.src.SongCovers(req, never)
	if a.Status != protocol.ListStale || a.Rev != r.rev() || len(a.Rows) != 0 {
		t.Fatalf("%+v", a)
	}
	req.Kind = protocol.ListSearchSongCovers
	req.Rev = 77
	if err := r.src.Do(query("x")); err != nil {
		t.Fatal(err)
	}
	a = r.src.SongCovers(req, never)
	if a.Status != protocol.ListStale || a.Rev != r.src.State(r.clk.Now()).SearchRev {
		t.Fatalf("search: %+v", a)
	}
}

func TestNoSessionAnswersNone(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	for _, kind := range []byte{protocol.ListSongCovers, protocol.ListSearchSongCovers} {
		a := src.SongCovers(protocol.ListRequest{Kind: kind, Rev: 1, Item: 2, Offset: 3}, never)
		if a.Status != protocol.ListNone || a.Item != 2 || a.Offset != 3 {
			t.Fatalf("kind %d: %+v", kind, a)
		}
	}
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))})
	r.src.detach(r.src.current())
	if a := r.src.SongCovers(r.songReq(0, 0), never); a.Status != protocol.ListNone {
		t.Fatalf("after detach: %+v", a)
	}
}

func TestSongCoversRefuseWhatIsNotASongList(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))})
	if a := r.src.SongCovers(protocol.ListRequest{Kind: protocol.ListSongCovers, Rev: r.rev(), Item: 9}, never); a.Status != protocol.ListFailed {
		t.Fatalf("no such row: %+v", a)
	}
	if a := r.src.SongCovers(protocol.ListRequest{Kind: protocol.ListTracks, Rev: r.rev()}, never); a.Status != protocol.ListNone {
		t.Fatalf("a kind that is not song covers: %+v", a)
	}
}

func TestCacheIsBoundedAndOldestGoesFirst(t *testing.T) {
	r := newSongRig(t)
	var rows []TrackRow
	for i := range maxSongCells + 1 {
		rows = append(rows, song(i, songKey(i)))
	}
	r.library(nil, rows)
	r.open(0)
	r.settle(r.songReq(0, 0), never)  // songs 0 to 29
	r.settle(r.songReq(0, 30), never) // songs 30 to 48
	r.src.mu.Lock()
	defer r.src.mu.Unlock()
	if len(r.src.songCells) != maxSongCells {
		t.Fatalf("%d cells kept, want %d", len(r.src.songCells), maxSongCells)
	}
	if _, ok := r.src.songCells[songKey(maxSongCells)]; !ok {
		t.Fatal("the newest cell is missing")
	}
	if len(r.src.songOrder) != len(r.src.songCells) {
		t.Fatalf("order %d, cells %d", len(r.src.songOrder), len(r.src.songCells))
	}
}

func TestFailedFetchIsRemembered(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))})
	r.open(0)
	r.mu.Lock()
	r.fails["spotify:track:"+songID(1)] = true
	r.mu.Unlock()
	a := r.settle(r.songReq(0, 0), never)
	if a.Rows[0].Cell != nil || a.Rows[0].Key != "" {
		t.Fatalf("a failed picture is given: %+v", a.Rows[0])
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks", n)
	}
	r.settle(r.songReq(0, 0), never)
	r.clk.Advance(coverRetry - time.Second)
	r.settle(r.songReq(0, 0), never)
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("asked again before the retry was due: %d", n)
	}
	r.mu.Lock()
	delete(r.fails, "spotify:track:"+songID(1))
	r.mu.Unlock()
	r.clk.Advance(2 * time.Second)
	if a = r.src.SongCovers(r.songReq(0, 0), never); a.Pending != 1 {
		t.Fatalf("not retried when due: %+v", a)
	}
	got := r.settle(r.songReq(0, 0), never)
	if len(got.Rows[0].Cell) != art.CellBytes || r.coverAsks() != 2 {
		t.Fatalf("retry: %d bytes, %d asks", len(got.Rows[0].Cell), r.coverAsks())
	}
}

func TestMorePicturesThanWorkersAllArrive(t *testing.T) {
	was := coverWorkers
	coverWorkers = 2
	t.Cleanup(func() { coverWorkers = was })
	r := newSongRig(t)
	var rows []TrackRow
	for i := range 9 {
		rows = append(rows, song(i, songKey(i)))
	}
	r.library(nil, rows)
	r.open(0)
	r.hold()
	a := r.src.SongCovers(r.songReq(0, 0), never)
	if a.Pending != 9 {
		t.Fatalf("%+v", a)
	}
	r.src.mu.Lock()
	running := len(r.src.songFetching)
	r.src.mu.Unlock()
	if running != 2 {
		t.Fatalf("%d fetches under way, want 2", running)
	}
	r.release()
	got := r.settle(r.songReq(0, 0), never)
	for i, row := range got.Rows {
		if len(row.Cell) != art.CellBytes {
			t.Fatalf("row %d has no picture", i)
		}
	}
	if n := r.coverAsks(); n != 9 {
		t.Fatalf("%d asks", n)
	}
}

func TestSongPicturesComeFromTheDiskBeforeTheNetwork(t *testing.T) {
	r := newSongRig(t)
	disk := newDiskCovers(t.TempDir(), r.clk.Now, nil)
	r.src.mu.Lock()
	r.src.disk = disk
	r.src.mu.Unlock()
	r.library(nil, []TrackRow{song(1, songKey(1)), song(2, songKey(1))})
	r.open(0)
	r.settle(r.songReq(0, 0), never)
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks", n)
	}
	// The file is written just after the cell is kept.
	waitUntil(t, func() bool { return disk.load(songDiskKey, songKey(1)) != nil }, "the picture on disk")
	// Forgotten in memory, it is read from the disk, not asked for.
	r.src.mu.Lock()
	r.src.songCells, r.src.songOrder = nil, nil
	r.src.mu.Unlock()
	a := r.settle(r.songReq(0, 0), never)
	if len(a.Rows[0].Cell) != art.CellBytes || r.coverAsks() != 1 {
		t.Fatalf("%d bytes, %d asks", len(a.Rows[0].Cell), r.coverAsks())
	}
}

func TestCoverAnswerNamesTheKeyOfEachRow(t *testing.T) {
	r := newSongRig(t)
	r.src.PushLibrary(r.fb, []Row{
		{Kind: protocol.RowPlaylist, Name: "A", URI: "spotify:playlist:a", Art: true, CoverKey: songKey(1)},
		{Kind: protocol.RowPlaylist, Name: "B", URI: "spotify:playlist:b"},
		{Kind: protocol.RowPlaylist, Name: "C", URI: "spotify:playlist:c", Art: true, CoverKey: songKey(3)},
	})
	a := r.src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: r.rev(), Offset: 1})
	if a.Status != protocol.ListOK || fmt.Sprint(a.Keys) != fmt.Sprint([]string{"", songKey(3)}) || len(a.Covers) != 2 {
		t.Fatalf("keys %q for %d rows", a.Keys, len(a.Covers))
	}
	// A search answer names them the same way.
	r.mu.Lock()
	r.search = []Row{
		{Kind: protocol.RowPlaylist, Name: "X", URI: "spotify:playlist:" + sid(1), Art: true, CoverKey: songKey(8)},
		{Kind: protocol.RowPlaylist, Name: "Y", URI: "spotify:playlist:" + sid(2)},
	}
	r.mu.Unlock()
	if err := r.src.Do(query("q")); err != nil {
		t.Fatal(err)
	}
	rev := r.src.State(r.clk.Now()).SearchRev
	waitUntil(t, func() bool { return r.src.Covers(searchCoversReq(rev, 0)).Status == protocol.ListOK }, "results")
	a = r.src.Covers(searchCoversReq(rev, 0))
	if fmt.Sprint(a.Keys) != fmt.Sprint([]string{songKey(8), ""}) {
		t.Fatalf("search keys %q", a.Keys)
	}
}

func TestIndexAnswerNamesTheKeys(t *testing.T) {
	r := newSongRig(t)
	r.src.PushLibrary(r.fb, []Row{
		{Kind: protocol.RowPlaylist, Name: "A", URI: "spotify:playlist:a", Art: true, CoverKey: songKey(1)},
		{Kind: protocol.RowPlaylist, Name: "B", URI: "spotify:playlist:b"},
	})
	l := r.src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: r.rev()})
	if l.Status != protocol.ListOK || fmt.Sprint(l.IndexKeys) != fmt.Sprint([]string{songKey(1), ""}) || len(l.IndexKeys) != len(l.IndexCovers) {
		t.Fatalf("keys %q for %d covers", l.IndexKeys, len(l.IndexCovers))
	}
	r.mu.Lock()
	r.search = []Row{
		{Kind: protocol.RowPlaylist, Name: "X", URI: "spotify:playlist:" + sid(1), Art: true, CoverKey: songKey(8)},
		{Kind: protocol.RowPlaylist, Name: "Y", URI: "spotify:playlist:" + sid(2)},
	}
	r.mu.Unlock()
	if err := r.src.Do(query("q")); err != nil {
		t.Fatal(err)
	}
	rev := r.src.State(r.clk.Now()).SearchRev
	waitUntil(t, func() bool { return r.src.List(searchReq(protocol.ListSearch, rev, 0, 0)).Status == protocol.ListOK }, "results")
	l = r.src.List(searchReq(protocol.ListSearch, rev, 0, 0))
	if fmt.Sprint(l.IndexKeys) != fmt.Sprint([]string{songKey(8), ""}) || len(l.IndexKeys) != len(l.IndexCovers) {
		t.Fatalf("search keys %q", l.IndexKeys)
	}
}

func TestSongCoverRowsFollowTheRequestedRange(t *testing.T) {
	r := newSongRig(t)
	var rows []TrackRow
	for i := range 45 {
		rows = append(rows, song(i, songKey(i)))
	}
	r.library(nil, rows)
	r.open(0)
	// The page that holds the last songs is read, as the game does first.
	last := protocol.ListRequest{Kind: protocol.ListTracks, Rev: r.rev(), Offset: 40}
	waitUntil(t, func() bool { return r.src.List(last).Status == protocol.ListOK }, "the last page")
	a := r.src.SongCovers(r.songReq(0, 40), never)
	if a.Status != protocol.ListOK || len(a.Rows) != 5 {
		t.Fatalf("%d rows", len(a.Rows))
	}
	if a := r.src.SongCovers(r.songReq(0, 46), never); a.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", a)
	}
	if a := r.src.SongCovers(r.songReq(0, 45), never); a.Status != protocol.ListOK || len(a.Rows) != 0 {
		t.Fatalf("at the end: %+v", a)
	}
}

func TestSongCoversNeverLogAnAddress(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	r := newSongRig(t)
	r.src.mu.Lock()
	r.src.logf = func(f string, a ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}
	r.src.mu.Unlock()
	r.library(nil, []TrackRow{song(1, songKey(1))})
	r.open(0)
	r.settle(r.songReq(0, 0), never)
	mu.Lock()
	defer mu.Unlock()
	for _, l := range lines {
		if strings.Contains(l, songID(1)) || strings.Contains(l, songKey(1)) {
			t.Fatalf("logged %q", l)
		}
	}
}
