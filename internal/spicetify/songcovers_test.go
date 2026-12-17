package spicetify

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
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

	forgot  map[string]bool // songs the player has forgotten until a page is read again
	unknown map[string]bool // songs the player never remembers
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

		forgot:  map[string]bool{},
		unknown: map[string]bool{},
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
		clear(r.forgot) // reading a page teaches the player its songs again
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
		forgotten := r.forgot[uri] || r.unknown[uri]
		r.shade++
		shade := r.shade
		r.mu.Unlock()
		if forgotten {
			return Reply{Err: fmt.Errorf("refused: %w", ErrUnknownSong)}, nil
		}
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
	if _, ok := r.src.songCells[songKey(1)]; !ok {
		t.Fatal("a held picture left the cell cache: a new game load or a list cover would ask for it again")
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
	waitUntil(t, func() bool { return disk.load(imageDiskKey, songKey(1)) != nil }, "the picture on disk")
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

// libraryRows sets the library to rows, each with art of the identity ck.
func (r *songRig) libraryRows(cks ...string) {
	var rows []Row
	for i, ck := range cks {
		rows = append(rows, Row{Kind: protocol.RowPlaylist, Name: fmt.Sprint("P", i), URI: fmt.Sprintf("spotify:playlist:L%d", i), Art: true, CoverKey: ck})
	}
	r.src.PushLibrary(r.fb, rows)
}

// startSearch runs a search that answers rows with art of the identities cks,
// and returns its revision once the results are in.
func (r *songRig) startSearch(cks ...string) byte {
	r.t.Helper()
	r.mu.Lock()
	r.search = nil
	for i, ck := range cks {
		r.search = append(r.search, Row{Kind: protocol.RowPlaylist, Name: fmt.Sprint("R", i), URI: "spotify:playlist:" + sid(50+i), Art: true, CoverKey: ck})
	}
	r.mu.Unlock()
	if err := r.src.Do(query("q")); err != nil {
		r.t.Fatal(err)
	}
	rev := r.src.State(r.clk.Now()).SearchRev
	waitUntil(r.t, func() bool { return r.src.List(searchReq(protocol.ListSearch, rev, 0, 0)).Status == protocol.ListOK }, "results")
	return rev
}

func (r *songRig) libraryCovers() protocol.CoverAnswer {
	return r.src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: r.rev()})
}

func (r *songRig) searchCovers(rev byte) protocol.CoverAnswer {
	return r.src.Covers(searchCoversReq(rev, 0))
}

func (r *songRig) settleLibrary() protocol.CoverAnswer {
	r.t.Helper()
	var a protocol.CoverAnswer
	waitUntil(r.t, func() bool { a = r.libraryCovers(); return a.Status == protocol.ListOK && a.Pending == 0 }, "the library covers")
	return a
}

func (r *songRig) settleSearch(rev byte) protocol.CoverAnswer {
	r.t.Helper()
	var a protocol.CoverAnswer
	waitUntil(r.t, func() bool { a = r.searchCovers(rev); return a.Status == protocol.ListOK && a.Pending == 0 }, "the search covers")
	return a
}

func (r *songRig) waitAsks(n int) {
	r.t.Helper()
	waitUntil(r.t, func() bool { return r.coverAsks() >= n }, "the asks")
}

func TestLibraryAndSearchCoverOfOneIdentityCostOneAsk(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(1))
	r.hold()
	r.libraryCovers()
	r.waitAsks(1)
	rev := r.startSearch(songKey(1))
	r.searchCovers(rev)
	r.release()
	lib, srch := r.settleLibrary(), r.settleSearch(rev)
	if lib.Covers[0] == nil || srch.Covers[0] == nil {
		t.Fatal("a cover is missing")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks for one picture", n)
	}
}

func TestTwoSearchRowsOfOneIdentityCostOneAsk(t *testing.T) {
	r := newSongRig(t)
	r.hold()
	rev := r.startSearch(songKey(2), songKey(2), songKey(3))
	r.searchCovers(rev)
	r.waitAsks(2)
	r.release()
	a := r.settleSearch(rev)
	if a.Covers[0] == nil || a.Covers[1] == nil || a.Covers[2] == nil {
		t.Fatal("a cover is missing")
	}
	if n := r.coverAsks(); n != 2 {
		t.Fatalf("%d asks for two pictures", n)
	}
}

func TestTwoLibraryRowsOfOneIdentityCostOneAsk(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(4), songKey(4), songKey(5))
	r.hold()
	r.libraryCovers()
	r.waitAsks(2)
	r.release()
	a := r.settleLibrary()
	if a.Covers[0] == nil || a.Covers[1] == nil || a.Covers[2] == nil {
		t.Fatal("a cover is missing")
	}
	if n := r.coverAsks(); n != 2 {
		t.Fatalf("%d asks for two pictures", n)
	}
}

func TestASongWaitsForACoverInFlight(t *testing.T) {
	r := newSongRig(t)
	r.mu.Lock()
	r.lists["spotify:playlist:L0"] = []TrackRow{song(1, songKey(6))}
	r.mu.Unlock()
	r.libraryRows(songKey(6))
	r.open(0)
	r.hold()
	r.libraryCovers()
	r.waitAsks(1)
	a := r.src.SongCovers(r.songReq(0, 0), never)
	if a.Status != protocol.ListOK || a.Pending != 1 {
		t.Fatalf("%+v", a)
	}
	r.release()
	got := r.settle(r.songReq(0, 0), never)
	if len(got.Rows[0].Cell) != art.CellBytes {
		t.Fatal("the song got no picture")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks", n)
	}
}

func TestACoverWaitsForASongInFlight(t *testing.T) {
	r := newSongRig(t)
	r.mu.Lock()
	r.lists["spotify:playlist:L0"] = []TrackRow{song(1, songKey(7))}
	r.mu.Unlock()
	r.libraryRows(songKey(7))
	r.open(0)
	r.hold()
	r.src.SongCovers(r.songReq(0, 0), never)
	r.waitAsks(1)
	if a := r.libraryCovers(); a.Pending != 1 {
		t.Fatalf("%+v", a)
	}
	rs := r.startSearch(songKey(7))
	if a := r.searchCovers(rs); a.Pending != 1 {
		t.Fatalf("search %+v", a)
	}
	r.release()
	if a := r.settleLibrary(); a.Covers[0] == nil {
		t.Fatal("no library cover")
	}
	if a := r.settleSearch(rs); a.Covers[0] == nil {
		t.Fatal("no search cover")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks", n)
	}
}

func TestAFailedFetchReleasesTheRowsThatJoinedIt(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(8), songKey(8))
	r.mu.Lock()
	r.fails["spotify:playlist:L0"] = true
	r.fails["spotify:playlist:L1"] = true
	r.fails["spotify:playlist:"+sid(50)] = true
	r.mu.Unlock()
	rev := r.startSearch(songKey(8))
	lib := r.settleLibrary()
	srch := r.settleSearch(rev)
	if lib.Covers[0] != nil || lib.Covers[1] != nil || srch.Covers[0] != nil {
		t.Fatal("a failed picture was given")
	}
	asks := r.coverAsks()
	if asks != 1 {
		t.Fatalf("%d asks for a picture that failed, the others waited", asks)
	}
	// Not cached for good: once the pause is over and the picture can be had,
	// it is asked for again and every row gets it.
	r.mu.Lock()
	clear(r.fails)
	r.mu.Unlock()
	r.clk.Advance(coverRetry + time.Second)
	waitUntil(t, func() bool { a := r.libraryCovers(); return a.Pending == 0 && a.Covers[0] != nil && a.Covers[1] != nil }, "the retry")
	if n := r.coverAsks(); n != asks+1 {
		t.Fatalf("%d asks after the retry, want %d", n, asks+1)
	}
}

func TestAFailedSongFetchMakesCoverRowsWaitOutThePause(t *testing.T) {
	r := newSongRig(t)
	r.mu.Lock()
	r.lists["spotify:playlist:L0"] = []TrackRow{song(1, songKey(9))}
	r.fails["spotify:track:"+songID(1)] = true
	r.mu.Unlock()
	r.libraryRows(songKey(9))
	r.open(0)
	r.settle(r.songReq(0, 0), never)
	a := r.settleLibrary()
	if a.Covers[0] != nil {
		t.Fatal("a failed picture was given")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks: the cover row retried at once", n)
	}
}

func TestHeldIsCalledWithoutTheLock(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))})
	r.open(0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.src.SongCovers(r.songReq(0, 0), func(string) bool {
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

func TestOneDiskKeyForAnIdentityWhicheverRouteFetchedIt(t *testing.T) {
	r := newSongRig(t)
	disk := newDiskCovers(t.TempDir(), r.clk.Now, nil)
	r.src.mu.Lock()
	r.src.disk = disk
	r.src.mu.Unlock()
	r.libraryRows(songKey(11))
	r.settleLibrary()
	waitUntil(t, func() bool { return disk.load(imageDiskKey, songKey(11)) != nil }, "the library cover on disk")
	rs := r.startSearch(songKey(12))
	r.settleSearch(rs)
	waitUntil(t, func() bool { return disk.load(imageDiskKey, songKey(12)) != nil }, "the search cover on disk")
}

func TestASearchRowIsTriedAgainAfterItsOwnFailure(t *testing.T) {
	r := newSongRig(t)
	r.mu.Lock()
	r.fails["spotify:playlist:"+sid(50)] = true
	r.mu.Unlock()
	rev := r.startSearch(songKey(20))
	if a := r.settleSearch(rev); a.Covers[0] != nil {
		t.Fatal("a failed picture was given")
	}
	r.mu.Lock()
	clear(r.fails)
	r.mu.Unlock()
	r.clk.Advance(coverRetry + time.Second)
	waitUntil(t, func() bool { return r.searchCovers(rev).Covers[0] != nil }, "the retry")
	if n := r.coverAsks(); n != 2 {
		t.Fatalf("%d asks", n)
	}
}

func TestASearchRowThatInheritedAFailureIsTriedAgainAfterThePause(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(21))
	r.mu.Lock()
	r.fails["spotify:playlist:L0"] = true
	r.mu.Unlock()
	r.settleLibrary()
	r.mu.Lock()
	clear(r.fails)
	r.mu.Unlock()
	rev := r.startSearch(songKey(21))
	if a := r.settleSearch(rev); a.Covers[0] != nil {
		t.Fatal("a failed picture was given")
	}
	if n := r.coverAsks(); n != 1 {
		t.Fatalf("%d asks inside the pause", n)
	}
	r.clk.Advance(coverRetry + time.Second)
	waitUntil(t, func() bool { return r.searchCovers(rev).Covers[0] != nil }, "the retry")
}

func TestQueuedSongFetchesLeaveAFailedPictureAlone(t *testing.T) {
	was := coverWorkers
	coverWorkers = 1
	t.Cleanup(func() { coverWorkers = was })
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(30)), song(2, songKey(31))})
	r.open(0)
	r.hold()
	r.src.SongCovers(r.songReq(0, 0), never)
	r.waitAsks(1)
	r.src.mu.Lock()
	r.src.noteImageFailure(songKey(31), r.clk.Now())
	r.src.mu.Unlock()
	r.release()
	waitUntil(t, func() bool {
		r.src.mu.Lock()
		defer r.src.mu.Unlock()
		_, kept := r.src.songCells[songKey(30)]
		return kept && len(r.src.songFetching) == 0
	}, "the first picture and an idle queue")
	a := r.settle(r.songReq(0, 0), never)
	if len(a.Rows[0].Cell) != art.CellBytes || a.Rows[1].Cell != nil {
		t.Fatalf("rows %d %d", len(a.Rows[0].Cell), len(a.Rows[1].Cell))
	}
	if n := r.asksFor("spotify:track:" + songID(2)); n != 0 {
		t.Fatalf("%d asks for a picture that failed lately", n)
	}
}

func TestASessionThatEndsDuringTheAskAnswersNone(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(32))})
	r.open(0)
	a := r.src.SongCovers(r.songReq(0, 0), func(string) bool {
		r.src.detach(r.src.current())
		return false
	})
	if a.Status != protocol.ListNone || a.Item != 0 {
		t.Fatalf("%+v", a)
	}
}

func TestAnIdentityHeldByAnOlderAddressIsStillFound(t *testing.T) {
	r := newSongRig(t)
	cell := make([]byte, art.CellBytes)
	r.src.mu.Lock()
	defer r.src.mu.Unlock()
	r.src.storeCover("spotify:playlist:a", songKey(33), cell, false)
	r.src.storeCover("spotify:playlist:b", songKey(33), cell, false)
	r.src.storeCover("spotify:playlist:b", songKey(33), nil, true) // the newest address lost it
	if r.src.cellForKey(songKey(33)) == nil {
		t.Fatal("the older address's cell was not found")
	}
}

func TestAFetchInFlightWhenTheSessionIsReplacedLeavesNothingBehind(t *testing.T) {
	r := newSongRig(t)
	r.libraryRows(songKey(34))
	r.hold()
	r.libraryCovers()
	r.waitAsks(1) // the old session's ask is under way and held
	asks2 := 0
	var mu2 sync.Mutex
	fb2 := &fakeBackend{reply: func(name string, arg any) (Reply, error) {
		if name != "cover" {
			return Reply{}, nil
		}
		mu2.Lock()
		asks2++
		mu2.Unlock()
		return Reply{Image: decodeB64(t, jpegB64(t, 200))}, nil
	}}
	r.src.Attach(fb2)
	r.src.PushState(fb2, PlayState{Title: "S"})
	r.src.mu.Lock()
	leaked := len(r.src.imgFetching)
	r.src.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("%d in-flight entries survived the replaced session", leaked)
	}
	r.src.PushLibrary(fb2, []Row{{Kind: protocol.RowPlaylist, Name: "P0", URI: "spotify:playlist:L0", Art: true, CoverKey: songKey(34)}})
	a := r.settleLibrary()
	if a.Covers[0] == nil {
		t.Fatal("no cover in the new session")
	}
	mu2.Lock()
	got := asks2
	mu2.Unlock()
	if got != 1 {
		t.Fatalf("%d asks in the new session", got)
	}
	r.src.mu.Lock()
	before := r.src.covers.entries["spotify:playlist:L0"].cover
	r.src.mu.Unlock()
	r.release()
	_ = r.src.Close() // waits for the old goroutine to end
	r.src.mu.Lock()
	defer r.src.mu.Unlock()
	if after := r.src.covers.entries["spotify:playlist:L0"].cover; !bytes.Equal(before, after) {
		t.Fatal("the old session's late picture replaced the new one")
	}
	if len(r.src.imgFetching) != 0 {
		t.Fatal("an in-flight entry leaked")
	}
}

func TestASongThePlayerForgotGetsItsPictureAfterAPageReread(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1)), song(2, songKey(2))})
	r.open(0)
	uri := trackURIPrefix + songID(1)
	r.mu.Lock()
	r.forgot[uri] = true
	r.mu.Unlock()
	reads := r.pageAsks()
	got := r.settle(r.songReq(0, 0), never)
	if len(got.Rows[0].Cell) != art.CellBytes || len(got.Rows[1].Cell) != art.CellBytes {
		t.Fatalf("rows without a picture: %d and %d bytes", len(got.Rows[0].Cell), len(got.Rows[1].Cell))
	}
	if n := r.pageAsks() - reads; n != 1 {
		t.Fatalf("%d page reads, want one", n)
	}
	if n := r.asksFor(uri); n != 2 {
		t.Fatalf("%d asks for the song, want the refused one and one more", n)
	}
	s := r.src
	s.mu.Lock()
	failed := len(s.imgFailed)
	s.mu.Unlock()
	if failed != 0 {
		t.Fatalf("%d failures remembered", failed)
	}
}

func TestASongTheRereadDoesNotTeachIsAnOrdinaryFailure(t *testing.T) {
	r := newSongRig(t)
	r.library(nil, []TrackRow{song(1, songKey(1))})
	r.open(0)
	uri := trackURIPrefix + songID(1)
	r.mu.Lock()
	r.unknown[uri] = true
	r.mu.Unlock()
	reads := r.pageAsks()
	got := r.settle(r.songReq(0, 0), never)
	if got.Rows[0].Cell != nil || got.Rows[0].Key != "" {
		t.Fatalf("a picture the player never had: %+v", got.Rows[0])
	}
	if n := r.pageAsks() - reads; n != 1 {
		t.Fatalf("%d page reads, want one", n)
	}
	if n := r.asksFor(uri); n != 2 {
		t.Fatalf("%d asks, want two", n)
	}
	// Failed like any other: no more reads or asks until the retry is due.
	r.settle(r.songReq(0, 0), never)
	r.clk.Advance(coverRetry - time.Second)
	r.settle(r.songReq(0, 0), never)
	if r.pageAsks()-reads != 1 || r.asksFor(uri) != 2 {
		t.Fatalf("looped: %d reads, %d asks", r.pageAsks()-reads, r.asksFor(uri))
	}
}

func TestAnUnknownSongAckIsTold(t *testing.T) {
	sess := newSession(nil, hello{})
	ch, err := sess.register(1)
	if err != nil {
		t.Fatal(err)
	}
	sess.resolve(1, false, "unknown song")
	if r := <-ch; !errors.Is(r.err, ErrUnknownSong) {
		t.Fatalf("error %v", r.err)
	}
	ch, _ = sess.register(2)
	sess.resolve(2, false, "failed")
	if r := <-ch; r.err == nil || errors.Is(r.err, ErrUnknownSong) {
		t.Fatalf("error %v", r.err)
	}
}

func TestALikedSongShiftingTheListMovesTheRevisionAndAsksForNothingNew(t *testing.T) {
	r := newSongRig(t)
	var rows []TrackRow
	for i := range 100 {
		rows = append(rows, song(i, songKey(i%5)))
	}
	r.library(nil, rows)
	r.open(0)
	oldRev := r.rev()
	r.waitPage(40)
	first := r.settle(r.songReq(0, 0), never)
	if first.Rows[0].Key != songKey(0) {
		t.Fatalf("first row %q", first.Rows[0].Key)
	}
	downloads := r.coverAsks()
	if downloads != 5 {
		t.Fatalf("%d downloads for five albums", downloads)
	}
	// The player likes a song: it becomes row 0 and every other row moves down.
	r.mu.Lock()
	r.lists["spotify:playlist:L0"] = append([]TrackRow{song(200, songKey(0))}, rows...)
	r.mu.Unlock()
	r.clk.Advance(pageTTL + time.Second)
	if a := r.src.SongCovers(r.songReq(0, 40), never); a.Status == protocol.ListOK && a.Pending == 0 {
		t.Fatalf("an expired page answered as done: %+v", a)
	}
	waitUntil(t, func() bool { return r.rev() != oldRev }, "the library revision to move")
	old := r.songReq(0, 0)
	old.Rev = oldRev
	if a := r.src.SongCovers(old, never); a.Status != protocol.ListStale || a.Rev != r.rev() {
		t.Fatalf("the old revision is answered %+v", a)
	}
	r.src.mu.Lock()
	for k, p := range r.src.lib.pages {
		if p.total != 101 {
			t.Errorf("a page of the old list is kept: %+v read under %d", k, p.total)
		}
	}
	r.src.mu.Unlock()
	req := r.songReq(0, 0)
	got := r.settle(req, never)
	if got.Rev != r.rev() || len(got.Rows) != protocol.MaxSongCoverRows {
		t.Fatalf("answer %+v", got)
	}
	if n := r.coverAsks(); n != downloads {
		t.Fatalf("%d downloads after the list moved, want %d", n, downloads)
	}
}

func TestAListWhoseTotalStaysIsKeptAcrossARead(t *testing.T) {
	r := newSongRig(t)
	var rows []TrackRow
	for i := range 100 {
		rows = append(rows, song(i, songKey(i%5)))
	}
	r.library(nil, rows)
	r.open(0)
	oldRev := r.rev()
	r.waitPage(40)
	r.clk.Advance(pageTTL + time.Second)
	reads := r.pageAsks()
	r.src.SongCovers(r.songReq(0, 40), never)
	waitUntil(t, func() bool { return r.pageAsks() > reads }, "a page read")
	r.settle(r.songReq(0, 40), never)
	if r.rev() != oldRev {
		t.Fatalf("the revision moved from %d to %d with the list unchanged", oldRev, r.rev())
	}
}

// waitPage waits until the page of list L0 at offset is kept, so that a read
// still under way cannot land after a clock jump.
func (r *songRig) waitPage(offset int) {
	r.t.Helper()
	waitUntil(r.t, func() bool {
		r.src.mu.Lock()
		defer r.src.mu.Unlock()
		_, ok := r.src.lib.pages[pageKey{"spotify:playlist:L0", offset}]
		return ok
	}, "the page")
}
