package spicetify

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func artRow(kind, name, uri string) map[string]any {
	r := libRow(kind, name, uri)
	r["art"] = true
	return r
}

// coverLibrary has two playlists with art (rows 0 and 2), a liked row and an
// album, and one playlist without art.
func coverLibrary() map[string]any {
	return libMsg(
		artRow("recent", "Recent One", "spotify:playlist:r1"),
		libRow("liked", "Liked Songs", "spotify:user:me:collection"),
		artRow("playlist", "Mix", "spotify:playlist:p1"),
		libRow("album", "Record", "spotify:album:a1"),
		libRow("playlist", "Bare", "spotify:playlist:p2"),
	)
}

func jpegB64(t *testing.T, shade uint8) string {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for i := 0; i < len(m.Pix); i += 4 {
		m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = shade, 40, 90, 255
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, nil); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func coverReply(id any, image string) map[string]any {
	return map[string]any{"type": "cover", "id": id, "image": image}
}

func coversReq(rev byte, offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: protocol.ListCovers, Rev: rev, Offset: offset}
}

func coversUp(t *testing.T, ts *testServer) (*client, *Source) {
	t.Helper()
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(coverLibrary())
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	return c, p
}

func TestParseLibraryArtFlag(t *testing.T) {
	items, err := parseLibrary(mustJSON(t, coverLibrary()))
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, false, true, false, false}
	for i, it := range items {
		if it.art != want[i] {
			t.Errorf("row %d: art %v", i, it.art)
		}
	}
	// Only a real true counts.
	items, err = parseLibrary(`{"items":[{"kind":"playlist","name":"x","uri":"spotify:playlist:1","art":"yes"}]}`)
	if err == nil && items[0].art {
		t.Error("a text art flag counted")
	}
}

func TestParseCover(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("jpeg bytes"))
	id, raw, err := parseCover(mustJSON(t, coverReply(7, good)))
	if err != nil || id != 7 || string(raw) != "jpeg bytes" {
		t.Fatalf("good: %d %q %v", id, raw, err)
	}
	huge := strings.Repeat("A", base64.StdEncoding.EncodedLen(maxCoverBytes)+4)
	if id, raw, err = parseCover(mustJSON(t, coverReply(8, huge))); err != nil || id != 8 || raw != nil {
		t.Fatalf("oversize must answer its id with no image: %d %v %v", id, len(raw), err)
	}
	if _, raw, err = parseCover(mustJSON(t, coverReply(9, "!!not base64!!"))); err != nil || raw != nil {
		t.Fatalf("bad base64: %v %v", raw, err)
	}
	for _, bad := range []string{`{"type":"cover","image":"AAAA"}`, `{"type":"cover","id":-1}`, `[`} {
		if _, _, err := parseCover(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestCoversStatuses(t *testing.T) {
	src, sess := newUnit(t)
	if a := src.Covers(coversReq(0, 0)); a.Status != protocol.ListNone {
		t.Fatalf("no library: %+v", a)
	}
	src.applyLibrary(sess, rows(3, "u"))
	if a := src.Covers(coversReq(9, 4)); a.Status != protocol.ListStale || a.Rev != 1 || len(a.Covers) != 0 || a.Offset != 4 {
		t.Fatalf("wrong revision: %+v", a)
	}
	a := src.Covers(coversReq(1, 0))
	if a.Status != protocol.ListOK || len(a.Covers) != 3 || a.Pending != 0 {
		t.Fatalf("rows without art: %+v", a)
	}
	if a = src.Covers(coversReq(1, 3)); a.Status != protocol.ListOK || len(a.Covers) != 0 {
		t.Fatalf("exactly at the end: %+v", a)
	}
	if a = src.Covers(coversReq(1, 9)); a.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", a)
	}
	src.detach(sess)
	if a = src.Covers(coversReq(1, 0)); a.Status != protocol.ListNone {
		t.Fatalf("no session: %+v", a)
	}
}

func TestCoversFetchOneAtATimeAndKeep(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, p := coversUp(t, ts)
	a := p.Covers(coversReq(1, 0))
	if a.Status != protocol.ListOK || len(a.Covers) != 5 || a.Pending != 2 {
		t.Fatalf("first ask: %+v", a)
	}
	cmd := recvCmd(t, c, "cover")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:playlist:r1" {
		t.Fatalf("first fetch: %v", arg)
	}
	// Asking again while that fetch is out sends nothing more.
	if a = p.Covers(coversReq(1, 0)); a.Pending != 2 {
		t.Fatalf("second ask: %+v", a)
	}
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 200)))
	// The second goes out by itself, with no further ask. Until it is back
	// the rows' sheet is not complete, so no row is given a picture yet.
	cmd = recvCmd(t, c, "cover")
	if a = p.Covers(coversReq(1, 0)); a.Covers[0] != nil || a.Pending != 2 {
		t.Fatalf("a sheet was handed out before it was complete: pending %d", a.Pending)
	}
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:playlist:p1" {
		t.Fatalf("second fetch: %v", arg)
	}
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 10)))
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "all fetched")
	a = p.Covers(coversReq(1, 0))
	if len(a.Covers[0]) != art.SheetBytes || a.Covers[1] != nil || &a.Covers[0][0] != &a.Covers[2][0] {
		t.Fatalf("rows 0 and 2 should share one sheet, row 1 has none: %d bytes", len(a.Covers[0]))
	}
	a = p.Covers(coversReq(1, 2))
	if len(a.Covers) != 3 || a.Offset != 2 || a.Covers[0] == nil || a.Covers[1] != nil || a.Covers[2] != nil {
		t.Fatalf("from row 2: pending %d", a.Pending)
	}
	// Kept: a cover is not fetched again.
	ts.clk.Advance(10 * time.Minute)
	if a = p.Covers(coversReq(1, 0)); a.Pending != 0 || a.Covers[0] == nil {
		t.Fatalf("a kept cover was dropped: %+v", a)
	}
}

func TestCoversRefuseAnImageThatIsNotAPicture(t *testing.T) {
	ts := startTest(t)
	c, p := coversUp(t, ts)
	p.Covers(coversReq(1, 0))
	cmd := recvCmd(t, c, "cover")
	c.sendJSON(coverReply(cmd["id"], base64.StdEncoding.EncodeToString([]byte("not a picture"))))
	waitUntil(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.covers.entries[cmd["arg"].(map[string]any)["uri"].(string)].failed
	}, "junk marked failed")
}

func TestCoversFailureIsRetriedAfterAMinute(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, p := coversUp(t, ts)
	p.Covers(coversReq(1, 0))
	cmd := recvCmd(t, c, "cover")
	c.sendJSON(map[string]any{"type": "ack", "id": cmd["id"], "ok": false, "error": "no image"})
	// Row 0 is failed (final for now), so the next fetch is row 2's.
	cmd = recvCmd(t, c, "cover")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:playlist:p1" {
		t.Fatalf("after a failure: %v", arg)
	}
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 1)))
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "second cover")
	ts.clk.Advance(59 * time.Second)
	if a := p.Covers(coversReq(1, 0)); a.Pending != 0 {
		t.Fatalf("retried early: %+v", a)
	}
	ts.clk.Advance(2 * time.Second)
	if a := p.Covers(coversReq(1, 0)); a.Pending == 0 {
		t.Fatalf("not retried after a minute: %+v", a)
	}
	cmd = recvCmd(t, c, "cover")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:playlist:r1" {
		t.Fatalf("retry: %v", arg)
	}
}

func TestCoversNeverFetchesAnItemWithoutArt(t *testing.T) {
	var spawned atomic.Int32
	src := newSource(time.Now, func(f func()) bool { spawned.Add(1); go f(); return true })
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{})
	src.applyLibrary(sess, rows(5, "u")) // none carries art
	for range 3 {
		if a := src.Covers(coversReq(1, 0)); a.Pending != 0 {
			t.Fatalf("pending without art: %+v", a)
		}
	}
	if spawned.Load() != 0 {
		t.Fatalf("%d fetches for items without art", spawned.Load())
	}
}

func TestCoverCacheHoldsAtMostAHundredFiftyAndDropsTheOldest(t *testing.T) {
	src, _ := newUnit(t)
	src.mu.Lock()
	defer src.mu.Unlock()
	for i := range maxCoverEntries + 10 {
		src.storeCover(fmt.Sprint("spotify:playlist:", i), "", []byte{byte(i)}, false)
	}
	if n := len(src.covers.entries); n != maxCoverEntries {
		t.Fatalf("%d entries", n)
	}
	if _, ok := src.covers.entries["spotify:playlist:0"]; ok {
		t.Fatal("the oldest entry was kept")
	}
	if _, ok := src.covers.entries[fmt.Sprint("spotify:playlist:", maxCoverEntries+9)]; !ok {
		t.Fatal("the newest entry was dropped")
	}
	// Storing an address again replaces it without growing the cache.
	src.storeCover("spotify:playlist:50", "", nil, true)
	if len(src.covers.entries) != maxCoverEntries || len(src.covers.order) != maxCoverEntries {
		t.Fatalf("%d entries, %d in order", len(src.covers.entries), len(src.covers.order))
	}
}

func TestCoversStopWhenTheSessionEnds(t *testing.T) {
	ts := startTest(t)
	c, p := coversUp(t, ts)
	p.Covers(coversReq(1, 0))
	recvCmd(t, c, "cover")
	_ = c.nc.Close()
	waitUntil(t, func() bool { return !ts.srv.Status().Connected }, "disconnected")
	waitUntil(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.covers.fetching) == 0
	}, "fetch ended")
	// The session going away is not the picture's fault: nothing is marked failed.
	p.mu.Lock()
	n := len(p.covers.entries)
	p.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d entries recorded after a disconnect", n)
	}
}

// inFlight is how many cover commands wait for an answer.
func inFlight(p *Source) int {
	p.mu.Lock()
	sess := p.sess
	p.mu.Unlock()
	if sess == nil {
		return 0
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return len(sess.pending)
}

func artLibrary(n int) map[string]any {
	var items []map[string]any
	for i := range n {
		items = append(items, artRow("playlist", fmt.Sprint("P", i), fmt.Sprint("spotify:playlist:a", i)))
	}
	return libMsg(items...)
}

func TestCoversOneAskFetchesEveryArtRowOneAtATime(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(6))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	if a := p.Covers(coversReq(1, 0)); a.Pending != 6 {
		t.Fatalf("ask: %+v", a)
	}
	for i := range 6 {
		cmd := recvCmd(t, c, "cover")
		if arg := cmd["arg"].(map[string]any); arg["uri"] != fmt.Sprint("spotify:playlist:a", i) {
			t.Fatalf("fetch %d: %v", i, arg)
		}
		if n := inFlight(p); n != 1 {
			t.Fatalf("%d fetches in flight", n)
		}
		c.sendJSON(coverReply(cmd["id"], jpegB64(t, uint8(i*20))))
	}
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "all fetched")
	waitUntil(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.covers.fetching) == 0
	}, "chain ended")
	if n := inFlight(p); n != 0 {
		t.Fatalf("%d in flight after the last", n)
	}
}

func TestCoversChainStopsWhenTheLibraryRevisionChanges(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(4))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.Covers(coversReq(1, 0))
	cmd := recvCmd(t, c, "cover")
	c.sendJSON(artLibrary(5))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 2 }, "new library")
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 9)))
	waitUntil(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.covers.fetching) == 0
	}, "chain ended")
	p.mu.Lock()
	n := len(p.covers.entries)
	p.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d covers kept, want only the one in flight", n)
	}
}

func TestCoversChainStopsWhenTheSessionEnds(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(4))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.Covers(coversReq(1, 0))
	cmd := recvCmd(t, c, "cover")
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 9)))
	recvCmd(t, c, "cover") // the chain went on to the second row
	_ = c.nc.Close()
	waitUntil(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.covers.fetching) == 0
	}, "chain ended")
	p.mu.Lock()
	n := len(p.covers.entries)
	p.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d covers kept after the session ended", n)
	}
}

func TestMaximalCoverFitsTheMessageLimit(t *testing.T) {
	raw := bytes.Repeat([]byte{0xAB}, maxCoverBytes)
	msg := mustJSON(t, coverReply(uint64(1<<31-1), base64.StdEncoding.EncodeToString(raw)))
	if len(msg) >= MaxMessage {
		t.Fatalf("a maximal cover message is %d bytes, the limit is %d", len(msg), MaxMessage)
	}
	if _, got, err := parseCover(msg); err != nil || len(got) != maxCoverBytes {
		t.Fatalf("a maximal cover was refused: %d %v", len(got), err)
	}
}

// oneCoverWorker makes covers fetch one at a time, for tests that follow the
// order of the commands.
func oneCoverWorker(t *testing.T) {
	t.Helper()
	was := coverWorkers
	coverWorkers = 1
	t.Cleanup(func() { coverWorkers = was })
}

func TestCoversFetchSeveralAtOnce(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(6))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.Covers(coversReq(1, 0))
	// Four commands arrive before any is answered, each for a different row.
	seen := map[any]bool{}
	for range coverWorkers {
		cmd := recvCmd(t, c, "cover")
		seen[cmd["arg"].(map[string]any)["uri"]] = true
	}
	if len(seen) != coverWorkers {
		t.Fatalf("want %d different rows under way, got %v", coverWorkers, seen)
	}
	// Asking again while they are under way starts no fifth.
	p.Covers(coversReq(1, 0))
	p.mu.Lock()
	n := len(p.covers.fetching)
	p.mu.Unlock()
	if n != coverWorkers {
		t.Fatalf("%d fetches under way, want %d", n, coverWorkers)
	}
}

func indexReq(rev byte) protocol.ListRequest {
	return protocol.ListRequest{Kind: protocol.ListIndex, Rev: rev}
}

func fetchingNow(p *Source) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.covers.fetching)
}

func TestEagerCoversWaitForTheGameToAskForTheIndex(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(20))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	time.Sleep(100 * time.Millisecond)
	if n := fetchingNow(p); n != 0 || inFlight(p) != 0 {
		t.Fatalf("%d fetches before the game asked for the index", n)
	}
	// A stale index ask starts nothing either.
	p.List(indexReq(9))
	if n := fetchingNow(p); n != 0 {
		t.Fatalf("%d fetches after a stale ask", n)
	}
	p.List(indexReq(1))
	seen := map[any]bool{}
	for range coverWorkers {
		seen[recvCmd(t, c, "cover")["arg"].(map[string]any)["uri"]] = true
	}
	if len(seen) != coverWorkers || fetchingNow(p) != coverWorkers {
		t.Fatalf("want %d rows under way, got %v (%d)", coverWorkers, seen, fetchingNow(p))
	}
	p.List(indexReq(1)) // asking again starts no more than the cap
	if n := fetchingNow(p); n != coverWorkers {
		t.Fatalf("%d fetches under way, cap %d", n, coverWorkers)
	}
}

func TestEagerCoversGoOnInLibraryOrderAndSkipWhatIsKept(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(4))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.mu.Lock()
	p.storeCover("spotify:playlist:a1", "", []byte("kept"), false)
	p.mu.Unlock()
	l := p.List(indexReq(1))
	if len(l.IndexCovers) != 4 || l.IndexCovers[1] != nil || l.IndexCovers[0] != nil {
		t.Fatal("a sheet was handed out before its covers were fetched")
	}
	for _, want := range []int{0, 2, 3} { // row 1 is kept
		cmd := recvCmd(t, c, "cover")
		if arg := cmd["arg"].(map[string]any); arg["uri"] != fmt.Sprint("spotify:playlist:a", want) {
			t.Fatalf("fetch for row %d: %v", want, arg)
		}
		c.sendJSON(coverReply(cmd["id"], jpegB64(t, uint8(want*30))))
	}
	waitUntil(t, func() bool { return fetchingNow(p) == 0 }, "chain ended")
	if l = p.List(indexReq(1)); l.IndexCovers[0] == nil || l.IndexCovers[1] == nil || l.IndexCovers[2] == nil || l.IndexCovers[3] == nil {
		t.Fatal("fetched covers are not handed out with the index")
	}
}

func TestEagerCoversAreAskedRangeFirstAndCappedAtTheCache(t *testing.T) {
	oneCoverWorker(t)
	was := maxCoverEntries
	maxCoverEntries = 150
	t.Cleanup(func() { maxCoverEntries = was })
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(maxCoverEntries + 20))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.List(indexReq(1))
	first := recvCmd(t, c, "cover")
	// The game asks about rows far down: their block (rows 96 to 111) comes
	// before the rest, from its first row.
	req := coversReq(1, 100)
	p.Covers(req)
	c.sendJSON(coverReply(first["id"], jpegB64(t, 1)))
	cmd := recvCmd(t, c, "cover")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:playlist:a96" {
		t.Fatalf("asked range did not come first: %v", arg)
	}
	p.mu.Lock()
	p.covers.asked = coverAsk{}
	for i := range maxCoverEntries {
		p.covers.entries[fmt.Sprint("spotify:playlist:a", i)] = coverEntry{cover: []byte{1}}
	}
	got := p.nextWanted()
	p.mu.Unlock()
	if got != "" {
		t.Fatalf("eager fetching went past the first %d rows: %q", maxCoverEntries, got)
	}
}

func TestEagerCoversStopOnRevisionChangeUntilAskedAgain(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(5))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.List(indexReq(1))
	cmd := recvCmd(t, c, "cover")
	c.sendJSON(artLibrary(6))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 2 }, "new library")
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 9)))
	waitUntil(t, func() bool { return fetchingNow(p) == 0 }, "chain ended")
	time.Sleep(50 * time.Millisecond)
	if n := inFlight(p); n != 0 {
		t.Fatalf("%d fetches after the revision changed", n)
	}
	p.List(indexReq(2))
	if arg := recvCmd(t, c, "cover")["arg"].(map[string]any); arg["uri"] != "spotify:playlist:a1" {
		t.Fatalf("after asking again: %v (row 0 is kept)", arg)
	}
}

func TestEagerCoversStopWhenTheSessionEnds(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(5))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.List(indexReq(1))
	cmd := recvCmd(t, c, "cover")
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 9)))
	recvCmd(t, c, "cover")
	_ = c.nc.Close()
	waitUntil(t, func() bool { return fetchingNow(p) == 0 }, "chain ended")
	p.mu.Lock()
	n := len(p.covers.entries)
	p.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d covers kept after the session ended", n)
	}
}

func solidCellOf(v byte) []byte {
	c := make([]byte, art.CellBytes)
	for i := range c {
		c[i] = v
	}
	return c
}

// A sheet is made from the cells when asked for and kept for the asks that
// follow, as the same bytes; a cell that changes makes a new sheet, and a
// failed cover that is due another try makes its block pending again.
func TestSheetsAreKeptAndMadeAgain(t *testing.T) {
	src, sess := newUnit(t)
	was := coverWorkers
	coverWorkers = 0 // nothing is fetched: the session here has no connection
	t.Cleanup(func() { coverWorkers = was })
	var clock atomic.Int64
	src.now = func() time.Time { return time.Unix(1_000_000+clock.Load(), 0) }
	items := rows(art.SheetCells+4, "u")
	for i := range items {
		items[i].art = true
	}
	src.applyLibrary(sess, items)
	src.mu.Lock()
	for i := range items {
		src.storeCover(items[i].uri, "", solidCellOf(byte(i+1)), false)
	}
	src.mu.Unlock()

	first := src.Covers(coversReq(1, 0))
	if first.Pending != 0 || len(first.Covers[0]) != art.SheetBytes || &first.Covers[0][0] != &first.Covers[art.SheetCells-1][0] {
		t.Fatalf("first ask: pending %d", first.Pending)
	}
	if again := src.Covers(coversReq(1, 3)); &again.Covers[0][0] != &first.Covers[0][0] {
		t.Fatal("the same covers were copied into a new sheet")
	}
	other := src.Covers(coversReq(1, art.SheetCells)).Covers[0]
	if &other[0] == &first.Covers[0][0] {
		t.Fatal("two blocks share a sheet")
	}

	src.mu.Lock()
	src.storeCover(items[2].uri, "", solidCellOf(200), false)
	src.mu.Unlock()
	changed := src.Covers(coversReq(1, 0)).Covers[0]
	if bytes.Equal(changed, first.Covers[0]) {
		t.Fatal("a changed cover left the sheet as it was")
	}
	if got := changed[18+(2*art.CellSize)*4]; got != 200 { // cell 2, top left pixel
		t.Fatalf("cell 2 shows %d", got)
	}

	src.mu.Lock()
	src.storeCover(items[4].uri, "", nil, true)
	src.mu.Unlock()
	a := src.Covers(coversReq(1, 0))
	if a.Pending != 0 || a.Covers[0] == nil || a.Covers[4] != nil {
		t.Fatalf("a failed cover: pending %d, sheet %v, own cell %v", a.Pending, a.Covers[0] != nil, a.Covers[4] != nil)
	}
	clock.Store(int64(coverRetry/time.Second) + 1)
	src.mu.Lock()
	for _, it := range items {
		if it.uri != items[4].uri {
			src.storeCover(it.uri, "", solidCellOf(7), false) // as fresh as the clock now
		}
	}
	src.mu.Unlock()
	if a = src.Covers(coversReq(1, 0)); a.Pending == 0 {
		t.Fatal("a failed cover due another try did not make its block pending")
	}
}
