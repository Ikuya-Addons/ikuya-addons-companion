package spicetify

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func sid(n int) string { return fmt.Sprintf("%022d", n) }

func srRow(kind, name string, n int, withArt bool) map[string]any {
	typ := map[string]string{"song": "track", "artist": "artist", "album": "album", "playlist": "playlist", "single": "album", "compilation": "album", "appears": "album"}[kind]
	r := map[string]any{"kind": kind, "name": name, "sub": "sub of " + name, "count": 3, "uri": "spotify:" + typ + ":" + sid(n)}
	if withArt {
		r["art"] = true
		r["ck"] = fmt.Sprintf("%012x", n)
	}
	return r
}

func searchReply(id any, rows ...map[string]any) map[string]any {
	return map[string]any{"type": "search", "id": id, "items": rows}
}

// sampleResults has a song, an artist, an album and a playlist, in section order.
func sampleResults() []map[string]any {
	return []map[string]any{
		srRow("song", "Song One", 1, false),
		srRow("artist", "The Artist", 2, false),
		srRow("album", "The Album", 3, false),
		srRow("playlist", "The Playlist", 4, false),
	}
}

func searchUp(t *testing.T) (*testServer, *client, *Source) {
	t.Helper()
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": map[string]any{"seek": true, "playTrack": true, "search": true}}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).CanSearch }, "can search")
	return ts, c, p
}

func query(text string) protocol.Command {
	return protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: text}
}

func searchReq(kind, rev byte, item, offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: kind, Rev: rev, Item: item, Offset: offset}
}

// resultsFor runs a query and answers it with rows; it returns the new revision.
func resultsFor(t *testing.T, ts *testServer, c *client, p *Source, text string, rows ...map[string]any) uint8 {
	t.Helper()
	if err := p.Do(query(text)); err != nil {
		t.Fatalf("query: %v", err)
	}
	cmd := recvCmd(t, c, "search")
	c.sendJSON(searchReply(cmd["id"], rows...))
	rev := p.State(ts.clk.Now()).SearchRev
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, rev, 0, 0)).Status == protocol.ListOK }, "results")
	return rev
}

// parseSearch is parseSearchMsg in the four-value form the tests below read.
func parseSearch(text string) (uint64, []libItem, string, error) {
	id, r, err := parseSearchMsg(text)
	return id, r.items, r.reason, err
}

func TestParseSearch(t *testing.T) {
	good := mustJSON(t, map[string]any{"type": "search", "id": 7, "items": []map[string]any{
		srRow("song", "S\x00ong", 1, true),
		srRow("artist", "A", 2, false),
		{"kind": "album", "name": "Short address", "uri": "spotify:album:abc"},
		{"kind": "album", "name": "Wrong type", "uri": "spotify:playlist:" + sid(3)},
		{"kind": "podcast", "name": "x", "uri": "spotify:show:" + sid(4)},
		{"kind": "song", "name": "", "uri": "spotify:track:" + sid(5)},
		{"kind": "playlist", "name": "P", "sub": strings.Repeat("é", 30), "count": 99999999, "uri": "spotify:playlist:" + sid(6)},
	}})
	id, items, reason, err := parseSearch(good)
	if err != nil || id != 7 || reason != "" || len(items) != 3 {
		t.Fatalf("parse: %d %v %q %v", id, items, reason, err)
	}
	if items[0].kind != protocol.RowSong || items[0].name != "Song" || !items[0].art || items[0].ck != fmt.Sprintf("%012x", 1) {
		t.Fatalf("song row %+v", items[0])
	}
	if items[1].kind != protocol.RowArtist || items[1].art || items[1].ck != "" {
		t.Fatalf("artist row %+v", items[1])
	}
	if items[2].kind != protocol.RowPlaylist || len(items[2].sub) > protocol.ListSubBytes || items[2].count != 0xFFFF {
		t.Fatalf("playlist row %+v", items[2])
	}
	if _, items, reason, err := parseSearch(`{"type":"search","id":3,"error":"superseded"}`); err != nil || items != nil || reason != "superseded" {
		t.Fatalf("error reply: %v %q %v", items, reason, err)
	}
	if _, items, _, err := parseSearch(`{"type":"search","id":3}`); err != nil || items == nil || len(items) != 0 {
		t.Fatalf("empty reply: %v %v", items, err)
	}
	for _, bad := range []string{`{"items":[]}`, `{"id":-1}`, `{"id":1.5}`, `[`, "{\"id\":1,\"items\":[{\"kind\":\"song\",\"name\":\"\xff\"}]}"} {
		if _, _, _, err := parseSearch(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	var many []map[string]any
	for i := range maxSearchItems + 10 {
		many = append(many, srRow("song", "s", i, false))
	}
	if _, items, _, _ := parseSearch(mustJSON(t, map[string]any{"id": 1, "items": many})); len(items) != maxSearchItems {
		t.Errorf("%d rows kept, want %d", len(items), maxSearchItems)
	}
}

func TestSearchLifecycle(t *testing.T) {
	ts, c, p := searchUp(t)
	now := ts.clk.Now()
	if st := p.State(now); !st.CanSearch || st.SearchRev != 0 {
		t.Fatalf("before a search: %+v", st)
	}
	if l := p.List(searchReq(protocol.ListSearch, 0, 0, 0)); l.Status != protocol.ListNone {
		t.Fatalf("no set: %+v", l)
	}
	// Do answers at once, before the extension has said anything.
	start := time.Now()
	if err := p.Do(query("  daft punk ")); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Do took %v", d)
	}
	if st := p.State(now); st.SearchRev != 1 {
		t.Fatalf("revision right after the query: %d", st.SearchRev)
	}
	cmd := recvCmd(t, c, "search")
	if arg := cmd["arg"].(map[string]any); len(arg) != 1 || arg["query"] != "daft punk" {
		t.Fatalf("arg %v", cmd["arg"])
	}
	l := p.List(searchReq(protocol.ListSearch, 1, 0, 0))
	if l.Status != protocol.ListLoading || l.Rev != 1 {
		t.Fatalf("loading: %+v", l)
	}
	if l = p.List(searchReq(protocol.ListSearch, 9, 0, 0)); l.Status != protocol.ListStale || l.Rev != 1 {
		t.Fatalf("a wrong revision names the current one: %+v", l)
	}
	c.sendJSON(searchReply(cmd["id"], sampleResults()...))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 1, 0, 0)).Status == protocol.ListOK }, "ok")
	l = p.List(searchReq(protocol.ListSearch, 1, 0, 0))
	if l.Total != 4 || len(l.Index) != 4 || l.Rev != 1 {
		t.Fatalf("rows: %+v", l)
	}
	wantKinds := []byte{protocol.RowSong, protocol.RowArtist, protocol.RowAlbum, protocol.RowPlaylist}
	for i, r := range l.Index {
		if r.Kind != wantKinds[i] || r.Name == "" || r.Sub == "" || r.Count != 3 {
			t.Fatalf("row %d: %+v", i, r)
		}
	}
	if len(l.IndexCovers) != 4 || l.IndexCovers[0] != nil {
		t.Fatalf("covers are not asked for yet: %v", l.IndexCovers)
	}
	if l = p.List(searchReq(protocol.ListSearch, 1, 0, 2)); len(l.Index) != 2 || l.Index[0].Name != "The Album" {
		t.Fatalf("from row 2: %+v", l)
	}
	if l = p.List(searchReq(protocol.ListSearch, 1, 0, 5)); l.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", l)
	}
	// A new query makes a new set and a new revision, and an old reply is
	// no longer anything.
	if err := p.Do(query("again")); err != nil {
		t.Fatal(err)
	}
	if p.State(now).SearchRev != 2 {
		t.Fatalf("second query: rev %d", p.State(now).SearchRev)
	}
	cmd2 := recvCmd(t, c, "search")
	if l = p.List(searchReq(protocol.ListSearch, 1, 0, 0)); l.Status != protocol.ListStale || l.Rev != 2 {
		t.Fatalf("the old revision: %+v", l)
	}
	c.sendJSON(searchReply(cmd2["id"], srRow("song", "Second", 9, false)))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 2, 0, 0)).Status == protocol.ListOK }, "second set")
	// An empty query clears everything.
	if err := p.Do(query("   ")); err != nil {
		t.Fatal(err)
	}
	if st := p.State(now); st.SearchRev != 0 {
		t.Fatalf("after clearing: %+v", st)
	}
	if l = p.List(searchReq(protocol.ListSearch, 2, 0, 0)); l.Status != protocol.ListNone {
		t.Fatalf("cleared: %+v", l)
	}
	// The counter goes on from where it was; it never repeats a number.
	if err := p.Do(query("third")); err != nil {
		t.Fatal(err)
	}
	if got := p.State(now).SearchRev; got != 3 {
		t.Fatalf("after clearing a new set is rev %d, want 3", got)
	}
	recvCmd(t, c, "search")
}

func TestSearchRevisionSkipsZero(t *testing.T) {
	var st searchState
	for i := range 600 {
		set := st.begin("q", false)
		if set.rev == 0 {
			t.Fatalf("set %d has revision 0", i)
		}
	}
	if st.last != uint8((600-1)%255+1) {
		t.Fatalf("revision %d", st.last)
	}
}

func TestSearchFailsOnTimeoutAndOnAnError(t *testing.T) {
	old := searchTimeout
	searchTimeout = 80 * time.Millisecond
	t.Cleanup(func() { searchTimeout = old })
	ts, c, p := searchUp(t)
	if err := p.Do(query("slow")); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "search") // never answered
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 1, 0, 0)).Status == protocol.ListFailed }, "failed after the timeout")
	if st := p.State(ts.clk.Now()); st.SearchRev != 1 {
		t.Fatalf("a failed set still has its revision: %+v", st)
	}
	// An error answer fails the set at once.
	if err := p.Do(query("broken")); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "search")
	c.sendJSON(map[string]any{"type": "search", "id": cmd["id"], "error": "failed"})
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 2, 0, 0)).Status == protocol.ListFailed }, "failed by error")
	// Nothing about it went to the default log.
	for _, line := range ts.logged() {
		if strings.Contains(line, "search") && !strings.Contains(line, "extension") {
			t.Errorf("logged: %q", line)
		}
	}
}

func TestSearchSupersede(t *testing.T) {
	ts, c, p := searchUp(t)
	if err := p.Do(query("first")); err != nil {
		t.Fatal(err)
	}
	first := recvCmd(t, c, "search")
	if err := p.Do(query("second")); err != nil {
		t.Fatal(err)
	}
	second := recvCmd(t, c, "search")
	// The extension answers the old one with an error and even with rows: neither
	// touches the newest set.
	c.sendJSON(map[string]any{"type": "search", "id": first["id"], "error": "superseded"})
	c.sendJSON(searchReply(first["id"], srRow("song", "Old", 1, false)))
	c.sendJSON(searchReply(second["id"], srRow("song", "New", 2, false)))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 2, 0, 0)).Status == protocol.ListOK }, "newest")
	l := p.List(searchReq(protocol.ListSearch, 2, 0, 0))
	if len(l.Index) != 1 || l.Index[0].Name != "New" {
		t.Fatalf("rows %+v", l.Index)
	}
	if st := p.State(ts.clk.Now()); st.SearchRev != 2 {
		t.Fatalf("%+v", st)
	}
}

func TestSearchNeedsAnExtensionThatCanSearch(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	if err := p.Do(query("x")); !errors.Is(err, errNotConnected) && err == nil {
		t.Fatalf("before any state: %v", err)
	}
	c.sendJSON(goodState(nil)) // an older extension: no can.search
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Song" }, "state")
	if st := p.State(ts.clk.Now()); st.CanSearch || st.SearchRev != 0 {
		t.Fatalf("%+v", st)
	}
	for _, cmd := range []protocol.Command{query("x"), {ID: protocol.CmdSearchPlay, SearchRev: 1, Track: protocol.PlayFromTop, Action: protocol.SearchActPlay}} {
		if err := p.Do(cmd); !errors.Is(err, media.ErrUnsupported) {
			t.Fatalf("%#x: %v", cmd.ID, err)
		}
	}
	if l := p.List(searchReq(protocol.ListSearch, 1, 0, 0)); l.Status != protocol.ListNone {
		t.Fatalf("%+v", l)
	}
	p.detach(p.current())
	if err := p.Do(query("x")); !errors.Is(err, errNotConnected) {
		t.Fatalf("no extension: %v", err)
	}
}

// An artist's page carries releases under kinds of their own and related
// artists; a related artist opens from the page, and Back then returns to the
// results the first artist was opened from.
func TestSearchArtistPageSectionsAndArtistFromArtist(t *testing.T) {
	ts, c, p := searchUp(t)
	now := ts.clk.Now()
	resultsFor(t, ts, c, p, "band", sampleResults()...)
	artist := func(item uint16) protocol.Command {
		return protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: item}
	}
	if err := p.Do(artist(1)); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "artist")
	c.sendJSON(searchReply(cmd["id"],
		srRow("song", "Top", 10, false), srRow("album", "Disc", 11, false), srRow("single", "Single", 12, false),
		srRow("compilation", "Best of", 13, false), srRow("appears", "Guest", 14, false), srRow("artist", "Related", 15, false),
		map[string]any{"kind": "single", "name": "Not an album address", "uri": "spotify:track:" + sid(16)},
	))
	rev := p.State(now).SearchRev
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, rev, 0, 0)).Status == protocol.ListOK }, "artist page")
	l := p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	want := []byte{protocol.RowSong, protocol.RowAlbum, protocol.RowSingle, protocol.RowCompilation, protocol.RowAppearsOn, protocol.RowArtist}
	if len(l.Index) != len(want) {
		t.Fatalf("rows %+v", l.Index)
	}
	for i, k := range want {
		if l.Index[i].Kind != k {
			t.Fatalf("row %d kind %d, want %d", i, l.Index[i].Kind, k)
		}
	}
	// A release of any of the new kinds opens like an album; a song row does not.
	for item := uint16(1); item <= 4; item++ {
		if got := p.List(searchReq(protocol.ListSearchTracks, rev, item, 0)); got.Status == protocol.ListFailed || got.Status == protocol.ListNone {
			t.Fatalf("row %d does not open: %+v", item, got)
		}
		recvCmd(t, c, "tracks") // the companion asks the page for that release's songs
	}
	if got := p.List(searchReq(protocol.ListSearchTracks, rev, 0, 0)); got.Status != protocol.ListFailed {
		t.Fatalf("a song row opened: %+v", got)
	}
	// The related artist opens from the page.
	if err := p.Do(artist(5)); err != nil {
		t.Fatal(err)
	}
	cmd = recvCmd(t, c, "artist")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:artist:"+sid(15) {
		t.Fatalf("arg %v", arg)
	}
	c.sendJSON(searchReply(cmd["id"], srRow("song", "Other top", 20, false)))
	rev2 := p.State(now).SearchRev
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, rev2, 0, 0)).Status == protocol.ListOK }, "second artist page")
	// One Back returns to the query's results, and there is nothing behind them.
	back := protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpBack}
	if err := p.Do(back); err != nil {
		t.Fatal(err)
	}
	l = p.List(searchReq(protocol.ListSearch, p.State(now).SearchRev, 0, 0))
	if l.Status != protocol.ListOK || len(l.Index) != 4 || l.Index[1].Name != "The Artist" {
		t.Fatalf("back: %+v", l)
	}
	if err := p.Do(back); !errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("a second back: %v", err)
	}
}

func TestSearchArtistAndBack(t *testing.T) {
	ts, c, p := searchUp(t)
	now := ts.clk.Now()
	rev := resultsFor(t, ts, c, p, "band", sampleResults()...)
	artist := func(item uint16) protocol.Command {
		return protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: item}
	}
	back := protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpBack}
	// Only an artist row of the current set can be opened, and nothing is sent.
	for _, item := range []uint16{0, 2, 3, 4, 500} {
		if err := p.Do(artist(item)); !errors.Is(err, media.ErrQueueChanged) {
			t.Fatalf("item %d: %v", item, err)
		}
	}
	if err := p.Do(back); !errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("back with no earlier set: %v", err)
	}
	if p.State(now).SearchRev != rev {
		t.Fatal("a refusal changed the set")
	}
	if err := p.Do(artist(1)); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "artist")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:artist:"+sid(2) {
		t.Fatalf("arg %v", arg)
	}
	artistRev := p.State(now).SearchRev
	if artistRev == rev {
		t.Fatal("the artist's page kept the old revision")
	}
	if l := p.List(searchReq(protocol.ListSearch, artistRev, 0, 0)); l.Status != protocol.ListLoading {
		t.Fatalf("%+v", l)
	}
	// While it loads, nothing can be opened from it.
	if err := p.Do(artist(1)); !errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("artist while loading: %v", err)
	}
	c.sendJSON(searchReply(cmd["id"], srRow("song", "Top", 10, false), srRow("album", "Disc", 11, false)))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, artistRev, 0, 0)).Status == protocol.ListOK }, "artist page")
	// Back shows the earlier set again, as it was, under a new revision, and does not ask.
	if err := p.Do(back); err != nil {
		t.Fatal(err)
	}
	backRev := p.State(now).SearchRev
	if backRev == rev || backRev == artistRev || backRev == 0 {
		t.Fatalf("back: revision %d (was %d, artist %d)", backRev, rev, artistRev)
	}
	l := p.List(searchReq(protocol.ListSearch, backRev, 0, 0))
	if l.Status != protocol.ListOK || len(l.Index) != 4 || l.Index[1].Name != "The Artist" {
		t.Fatalf("back: %+v", l)
	}
	if l = p.List(searchReq(protocol.ListSearch, rev, 0, 0)); l.Status != protocol.ListStale {
		t.Fatalf("the earlier revision is gone: %+v", l)
	}
	if err := p.Do(back); !errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("a second back: %v", err)
	}
	// A new query drops what Back would have shown.
	if err := p.Do(artist(1)); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "artist")
	if err := p.Do(query("other")); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "search")
	if err := p.Do(back); !errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("back after a new query: %v", err)
	}
}

func TestSearchDroppedWithTheConnection(t *testing.T) {
	ts := startTest(t)
	c, token := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": map[string]any{"search": true}}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).CanSearch }, "can search")
	rev := resultsFor(t, ts, c, p, "keep", sampleResults()...)
	_ = c.nc.Close()
	waitUntil(t, func() bool { return !p.Connected() }, "disconnect")
	if l := p.List(searchReq(protocol.ListSearch, rev, 0, 0)); l.Status != protocol.ListNone {
		t.Fatalf("%+v", l)
	}
	c2 := ts.connectToken(token)
	c2.sendJSON(goodState(map[string]any{"can": map[string]any{"search": true}}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).CanSearch }, "reconnected")
	if st := p.State(ts.clk.Now()); st.SearchRev != 0 {
		t.Fatalf("a set survived the disconnect: %+v", st)
	}
	if err := p.Do(query("again")); err != nil {
		t.Fatal(err)
	}
	if got := p.State(ts.clk.Now()).SearchRev; got == 0 || got == rev {
		t.Fatalf("revision %d after the reconnect (was %d)", got, rev)
	}
}

func TestSearchPlayMapping(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "play", sampleResults()...)
	// Learn the album's size from a page, as the game does by opening it.
	songs := p.List(searchReq(protocol.ListSearchTracks, rev, 2, 0))
	if songs.Status != protocol.ListLoading {
		t.Fatalf("%+v", songs)
	}
	tr := recvCmd(t, c, "tracks")
	if arg := tr["arg"].(map[string]any); arg["uri"] != "spotify:album:"+sid(3) {
		t.Fatalf("tracks arg %v", arg)
	}
	c.sendJSON(tracksReply(tr["id"], 12, 0, 12))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearchTracks, rev, 2, 0)).Status == protocol.ListOK }, "page")

	do := func(c2 *client, cmd protocol.Command, wantName string) map[string]any {
		t.Helper()
		errc := make(chan error, 1)
		go func() { errc <- p.Do(cmd) }()
		m := recvCmd(t, c2, wantName)
		c2.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
		if err := <-errc; err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
		arg, _ := m["arg"].(map[string]any)
		return arg
	}
	play := func(item, track uint16, action byte) protocol.Command {
		return protocol.Command{ID: protocol.CmdSearchPlay, SearchRev: rev, Item: item, Track: track, Action: action}
	}
	if arg := do(c, play(0, protocol.PlayFromTop, protocol.SearchActPlay), "playTrack"); arg["uri"] != "spotify:track:"+sid(1) || arg["positionMs"] != float64(0) {
		t.Fatalf("play song: %v", arg)
	}
	if arg := do(c, play(0, protocol.PlayFromTop, protocol.SearchActQueue), "queueTrack"); arg["uri"] != "spotify:track:"+sid(1) || len(arg) != 1 {
		t.Fatalf("queue song: %v", arg)
	}
	if arg := do(c, play(2, protocol.PlayFromTop, protocol.SearchActPlay), "playList"); arg["uri"] != "spotify:album:"+sid(3) || len(arg) != 1 {
		t.Fatalf("play album: %v", arg)
	}
	if arg := do(c, play(2, 11, protocol.SearchActPlay), "playList"); arg["uri"] != "spotify:album:"+sid(3) || arg["index"] != float64(11) {
		t.Fatalf("play album from a song: %v", arg)
	}
	// A playlist whose size is not known takes any index.
	if arg := do(c, play(3, 500, protocol.SearchActPlay), "playList"); arg["uri"] != "spotify:playlist:"+sid(4) || arg["index"] != float64(500) {
		t.Fatalf("play playlist from a song: %v", arg)
	}
	changed := []protocol.Command{
		{ID: protocol.CmdSearchPlay, SearchRev: rev + 1, Item: 0, Track: protocol.PlayFromTop, Action: protocol.SearchActPlay}, // stale
		play(4, protocol.PlayFromTop, protocol.SearchActPlay),                                                                  // out of range
		play(2, 12, protocol.SearchActPlay),                                                                                    // beyond the known total
		play(2, 13, protocol.SearchActPlay),
	}
	for _, cmd := range changed {
		if err := p.Do(cmd); !errors.Is(err, media.ErrQueueChanged) {
			t.Fatalf("%+v: %v", cmd, err)
		}
	}
	for _, cmd := range []protocol.Command{
		play(2, protocol.PlayFromTop, protocol.SearchActQueue), // a whole list is not queued
		play(3, protocol.PlayFromTop, protocol.SearchActQueue),
		play(1, protocol.PlayFromTop, protocol.SearchActPlay), // an artist is not played
		play(1, protocol.PlayFromTop, protocol.SearchActQueue),
	} {
		if err := p.Do(cmd); !errors.Is(err, media.ErrUnsupported) {
			t.Fatalf("%+v: %v", cmd, err)
		}
	}
	if err := p.Do(play(0, 3, protocol.SearchActPlay)); err == nil || errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("a song row with a song index: %v", err)
	}
	// While a set loads, nothing in it can be played.
	if err := p.Do(query("next")); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "search")
	if err := p.Do(play(0, protocol.PlayFromTop, protocol.SearchActPlay)); !errors.Is(err, media.ErrQueueChanged) {
		t.Fatalf("loading set: %v", err)
	}
}

func TestSearchTracksLists(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "tracks", sampleResults()...)
	req := func(item, offset uint16) protocol.ListRequest {
		return searchReq(protocol.ListSearchTracks, rev, item, offset)
	}
	if l := p.List(searchReq(protocol.ListSearchTracks, rev+1, 2, 0)); l.Status != protocol.ListStale || l.Rev != rev {
		t.Fatalf("stale: %+v", l)
	}
	for _, item := range []uint16{0, 1, 9} { // a song, an artist, out of range
		if l := p.List(req(item, 0)); l.Status != protocol.ListFailed {
			t.Fatalf("item %d: %+v", item, l)
		}
	}
	if l := p.List(req(3, 0)); l.Status != protocol.ListLoading || l.Item != 3 {
		t.Fatalf("%+v", l)
	}
	cmd := recvCmd(t, c, "tracks")
	if arg := cmd["arg"].(map[string]any); arg["uri"] != "spotify:playlist:"+sid(4) || arg["offset"] != float64(0) || arg["limit"] != float64(protocol.MaxListRows) {
		t.Fatalf("arg %v", arg)
	}
	c.sendJSON(tracksReply(cmd["id"], 100, 0, 40))
	waitUntil(t, func() bool { return p.List(req(3, 0)).Status == protocol.ListOK }, "page")
	l := p.List(req(3, 0))
	if l.Total != 100 || len(l.Tracks) != 40 || l.Tracks[0].Title != "Song 0" {
		t.Fatalf("%+v", l)
	}
	// The next page is read ahead without being asked for.
	ahead := recvCmd(t, c, "tracks")
	if arg := ahead["arg"].(map[string]any); arg["offset"] != float64(40) {
		t.Fatalf("read ahead %v", arg)
	}
	c.sendJSON(tracksReply(ahead["id"], 100, 40, 40))
	waitUntil(t, func() bool { return p.List(req(3, 40)).Status == protocol.ListOK }, "second page")
	last := recvCmd(t, c, "tracks") // and the page after it
	c.sendJSON(tracksReply(last["id"], 100, 80, 20))
	// A failed page is a failed list.
	if l = p.List(req(2, 0)); l.Status != protocol.ListLoading {
		t.Fatalf("%+v", l)
	}
	bad := recvCmd(t, c, "tracks")
	c.sendJSON(map[string]any{"type": "ack", "id": bad["id"], "ok": false, "error": "no tracks found"})
	waitUntil(t, func() bool { return p.List(req(2, 0)).Status == protocol.ListFailed }, "failed page")
	// The pages stay while the set is held and go when it is replaced.
	if err := p.Do(query("elsewhere")); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "search")
	p.mu.Lock()
	left := len(p.lib.pages)
	p.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d pages of lists nobody holds", left)
	}
}

// A search page's songs are kept when the library changes under them.
func TestSearchPagesSurviveALibraryChange(t *testing.T) {
	src, sess := newUnit(t)
	src.mu.Lock()
	src.st.canSearch, src.hasState = true, true
	src.mu.Unlock()
	src.applyLibrary(sess, rows(3, "u"))
	src.mu.Lock()
	set := src.search.begin("q", false)
	set.status, set.items = searchOK, []libItem{{kind: protocol.RowAlbum, name: "A", uri: "spotify:album:" + sid(1)}}
	set.cells = make([]resultCell, 1)
	src.lib.pages = map[pageKey]pageEntry{
		{"spotify:album:" + sid(1), 0}: {at: src.now(), total: 3},
		{"spotify:album:" + sid(7), 0}: {at: src.now(), total: 3},
		{"u0", 0}:                      {at: src.now(), total: 3},
	}
	src.mu.Unlock()
	src.applyLibrary(sess, rows(4, "u"))
	src.mu.Lock()
	defer src.mu.Unlock()
	if _, ok := src.lib.pages[pageKey{"spotify:album:" + sid(1), 0}]; !ok {
		t.Error("the page of a result was dropped")
	}
	if _, ok := src.lib.pages[pageKey{"spotify:album:" + sid(7), 0}]; ok {
		t.Error("the page of an unheld list was kept")
	}
	if _, ok := src.lib.pages[pageKey{"u0", 0}]; !ok {
		t.Error("a library page was dropped")
	}
}

func TestSearchQueryIsNeverLogged(t *testing.T) {
	old := searchTimeout
	searchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { searchTimeout = old })
	ts, c, p := searchUp(t)
	secret := "zqxjk-secret-query"
	if err := p.Do(query(secret)); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "search")
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 1, 0, 0)).Status == protocol.ListFailed }, "timeout")
	if err := p.Do(query(secret + "2")); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "search")
	c.sendJSON(searchReply(cmd["id"], sampleResults()...))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 2, 0, 0)).Status == protocol.ListOK }, "ok")
	_ = p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpBack})
	_ = p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: 0})
	for _, line := range ts.logged() {
		if strings.Contains(line, "zqxjk") {
			t.Errorf("the query reached the log: %q", line)
		}
	}
	// The set's origin lives in memory only; the refusal texts hold no query.
	if err := p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: 0}); err != nil && strings.Contains(err.Error(), "zqxjk") {
		t.Errorf("error text %q", err)
	}
}

// ---- Covers ----

// artResults has six rows with art (rows 0, 2, 3, 5, 6 and 19) among 20.
func artResults() []map[string]any {
	var rows []map[string]any
	for i := range 20 {
		withArt := slices.Contains([]int{0, 2, 3, 5, 6, 19}, i)
		rows = append(rows, srRow("song", fmt.Sprint("S", i), 100+i, withArt))
	}
	return rows
}

func searchCoversReq(rev byte, offset uint16) protocol.ListRequest {
	return protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: rev, Offset: offset}
}

func TestSearchRowsAskedWithCoversCarryThemOnceFetched(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "covers", artResults()...)
	with := searchReq(protocol.ListSearch, rev, protocol.SearchWithCovers, 0)
	l := p.List(with)
	if l.Item != protocol.SearchWithCovers || l.CoversPending != 6 || slices.ContainsFunc(l.IndexCovers, func(b []byte) bool { return b != nil }) {
		t.Fatalf("first rows: item %d, %d covers pending", l.Item, l.CoversPending)
	}
	for n := range 6 {
		m := recvCmd(t, c, "cover")
		c.sendJSON(coverReply(m["id"], jpegB64(t, uint8(20+n))))
	}
	waitUntil(t, func() bool { return p.List(with).CoversPending == 0 }, "covers with the rows")
	l = p.List(with)
	if len(l.IndexCovers[0]) != art.SheetBytes || l.IndexCovers[1] != nil || len(l.IndexCovers[19]) != art.SheetBytes {
		t.Fatal("the rows do not carry their sheets")
	}
}

func TestSearchCoversAreFetchedWhenResultsArriveAndHaveTheirOwnSheets(t *testing.T) {
	ts, c, p := searchUp(t)
	// A library with covers, all fetched, first.
	c.sendJSON(coverLibrary())
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	asked := p.Covers(coversReq(1, 0))
	for range asked.Pending {
		m := recvCmd(t, c, "cover")
		c.sendJSON(coverReply(m["id"], jpegB64(t, 60)))
	}
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "library covers")
	libSheet := p.Covers(coversReq(1, 0)).Covers[0]
	if libSheet == nil {
		t.Fatal("no library sheet")
	}
	p.mu.Lock()
	libEntries := len(p.covers.entries)
	libBuilt := len(p.covers.sheets)
	p.mu.Unlock()

	rev := resultsFor(t, ts, c, p, "covers", artResults()...)
	// Arriving results start fetching their pictures at once, but no sheet is
	// made (no art file is spent) before the game asks for covers.
	p.mu.Lock()
	busy := p.search.cur.fetching
	built := len(p.search.cur.sheets)
	p.mu.Unlock()
	if busy != 6 || built != 0 {
		t.Fatalf("%d covers under way and %d sheets before the game asked, want 6 and 0", busy, built)
	}
	l := p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	if len(l.IndexCovers) != 20 || slices.ContainsFunc(l.IndexCovers, func(b []byte) bool { return b != nil }) {
		t.Fatal("rows have sheets before the covers were asked for")
	}
	a := p.Covers(searchCoversReq(rev, 0))
	if a.Status != protocol.ListOK || a.Rev != rev || len(a.Covers) != 20 || a.Pending != 6 {
		t.Fatalf("first ask: status %d rev %d covers %d pending %d", a.Status, a.Rev, len(a.Covers), a.Pending)
	}
	// The cover requests went out by themselves; all six are answered.
	got := map[string]bool{}
	for len(got) < 6 {
		m := recvCmd(t, c, "cover")
		uri := m["arg"].(map[string]any)["uri"].(string)
		got[uri] = true
		c.sendJSON(coverReply(m["id"], jpegB64(t, uint8(20+len(got)))))
	}
	for _, n := range []int{0, 2, 3, 5, 6, 19} {
		if !got["spotify:track:"+sid(100+n)] {
			t.Errorf("row %d: no cover request", n)
		}
	}
	waitUntil(t, func() bool { return p.Covers(searchCoversReq(rev, 0)).Pending == 0 }, "all result covers")
	a = p.Covers(searchCoversReq(rev, 0))
	if len(a.Covers[0]) != art.SheetBytes || &a.Covers[0][0] != &a.Covers[6][0] || a.Covers[1] != nil || a.Covers[4] != nil {
		t.Fatalf("rows 0 to 15 share one sheet and rows without art have none")
	}
	if len(a.Covers[19]) != art.SheetBytes || &a.Covers[19][0] == &a.Covers[0][0] {
		t.Fatal("row 19 is in the second block, a sheet of its own")
	}
	// The index rows now carry them, and the same bytes are handed out again.
	l = p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	if &l.IndexCovers[0][0] != &a.Covers[0][0] || l.IndexCovers[1] != nil {
		t.Fatal("index rows do not carry the sheets")
	}
	// The library is as it was: same entries, same sheet, nothing evicted.
	p.mu.Lock()
	if len(p.covers.entries) != libEntries || len(p.covers.sheets) != libBuilt {
		t.Errorf("the library's cover cache changed: %d entries (was %d), %d sheets (was %d)", len(p.covers.entries), libEntries, len(p.covers.sheets), libBuilt)
	}
	p.mu.Unlock()
	if again := p.Covers(coversReq(1, 0)).Covers[0]; &again[0] != &libSheet[0] {
		t.Error("the library's sheet was rebuilt")
	}
	// A stale revision is told so; no cover answer without a set.
	if a = p.Covers(searchCoversReq(rev+1, 0)); a.Status != protocol.ListStale || a.Rev != rev {
		t.Fatalf("%+v", a)
	}
	if a = p.Covers(searchCoversReq(rev, 99)); a.Status != protocol.ListFailed {
		t.Fatalf("%+v", a)
	}
}

func TestSearchCoverStatusesAndBackKeepsCovers(t *testing.T) {
	ts, c, p := searchUp(t)
	if a := p.Covers(searchCoversReq(1, 0)); a.Status != protocol.ListNone {
		t.Fatalf("no set: %+v", a)
	}
	if err := p.Do(query("x")); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "search")
	if a := p.Covers(searchCoversReq(1, 0)); a.Status != protocol.ListLoading || a.Rev != 1 {
		t.Fatalf("loading: %+v", a)
	}
	rows := append([]map[string]any{srRow("artist", "Art", 1, true)}, sampleResults()[2:]...)
	c.sendJSON(searchReply(cmd["id"], rows...))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 1, 0, 0)).Status == protocol.ListOK }, "ok")
	a := p.Covers(searchCoversReq(1, 0))
	if a.Pending != 1 {
		t.Fatalf("%+v", a)
	}
	m := recvCmd(t, c, "cover")
	c.sendJSON(coverReply(m["id"], jpegB64(t, 90)))
	waitUntil(t, func() bool { return p.Covers(searchCoversReq(1, 0)).Pending == 0 }, "cover")
	first := p.Covers(searchCoversReq(1, 0)).Covers[0]
	if first == nil {
		t.Fatal("no sheet")
	}
	// Open the artist, then go back: the cover is still there, with no fetch.
	if err := p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: 0}); err != nil {
		t.Fatal(err)
	}
	am := recvCmd(t, c, "artist")
	c.sendJSON(searchReply(am["id"], srRow("song", "Top", 50, false)))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 2, 0, 0)).Status == protocol.ListOK }, "artist page")
	if err := p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpBack}); err != nil {
		t.Fatal(err)
	}
	rev := p.State(ts.clk.Now()).SearchRev
	a = p.Covers(searchCoversReq(rev, 0))
	if a.Pending != 0 || a.Covers[0] == nil || &a.Covers[0][0] != &first[0] {
		t.Fatalf("back lost the covers: %+v", a)
	}
}

func TestSearchCoverShortcutsFromTheLibraryAndTheDisk(t *testing.T) {
	ts, c, p := searchUp(t)
	dir := t.TempDir()
	ts.srv.src.mu.Lock()
	ts.srv.src.disk = newDiskCovers(dir, time.Now, nil)
	ts.srv.src.mu.Unlock()
	// Row 0's cover is on disk under its identity; row 1's cover the library holds.
	p.mu.Lock()
	disk := p.disk
	p.mu.Unlock()
	disk.store(imageDiskKey, fmt.Sprintf("%012x", 100), decodeB64(t, jpegB64(t, 33)))
	lib := srRow("song", "S1", 101, true)
	p.mu.Lock()
	p.storeCover(lib["uri"].(string), lib["ck"].(string), art.PrepareCell(decodeB64(t, jpegB64(t, 77))), false)
	p.mu.Unlock()
	rev := resultsFor(t, ts, c, p, "short", srRow("song", "S0", 100, true), lib, srRow("song", "S2", 102, true))
	a := p.Covers(searchCoversReq(rev, 0))
	// Only row 2 needs the extension.
	m := recvCmd(t, c, "cover")
	if uri := m["arg"].(map[string]any)["uri"]; uri != "spotify:track:"+sid(102) {
		t.Fatalf("asked for %v", uri)
	}
	c.sendJSON(coverReply(m["id"], jpegB64(t, 5)))
	waitUntil(t, func() bool { return p.Covers(searchCoversReq(rev, 0)).Pending == 0 }, "covers")
	a = p.Covers(searchCoversReq(rev, 0))
	if a.Covers[0] == nil || a.Covers[1] == nil || a.Covers[2] == nil {
		t.Fatal("rows without a sheet")
	}
	// The fetched cover was kept on disk by its identity for next time.
	waitUntil(t, func() bool { return disk.load(imageDiskKey, fmt.Sprintf("%012x", 102)) != nil }, "stored on disk")
}

func TestSearchCoverFailureLeavesTheCellEmpty(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "bad", srRow("song", "A", 1, true), srRow("song", "B", 2, true))
	p.Covers(searchCoversReq(rev, 0))
	m := recvCmd(t, c, "cover")
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": false, "error": "no cover"})
	m = recvCmd(t, c, "cover")
	c.sendJSON(coverReply(m["id"], jpegB64(t, 40)))
	waitUntil(t, func() bool { return p.Covers(searchCoversReq(rev, 0)).Pending == 0 }, "settled")
	a := p.Covers(searchCoversReq(rev, 0))
	if a.Covers[0] != nil && a.Covers[1] != nil && &a.Covers[0][0] == &a.Covers[1][0] {
		t.Fatal("the failed row shares the sheet")
	}
	if a.Covers[1] == nil && a.Covers[0] == nil {
		t.Fatal("no sheet at all")
	}
}

// In-memory limits: result covers are never kept in the library's cache, whose
// maxCoverEntries therefore cannot be filled or evicted by a search.
func TestSearchCoversDoNotUseTheLibraryCacheLimit(t *testing.T) {
	old := maxCoverEntries
	maxCoverEntries = 3
	t.Cleanup(func() { maxCoverEntries = old })
	ts, c, p := searchUp(t)
	p.mu.Lock()
	p.storeCover("spotify:playlist:keep", "", []byte("x"), false)
	p.mu.Unlock()
	rev := resultsFor(t, ts, c, p, "many", artResults()...)
	p.Covers(searchCoversReq(rev, 0))
	for range 6 {
		m := recvCmd(t, c, "cover")
		c.sendJSON(coverReply(m["id"], jpegB64(t, 9)))
	}
	waitUntil(t, func() bool { return p.Covers(searchCoversReq(rev, 0)).Pending == 0 }, "settled")
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.covers.entries["spotify:playlist:keep"]; !ok || len(p.covers.entries) != 1 {
		t.Fatalf("library cache changed: %d entries", len(p.covers.entries))
	}
}

func decodeB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A song inside an opened album or playlist is queued by the address its page
// holds; a song whose page is not kept, or that has no address, is a changed
// list.
func TestSearchQueueSongOfAnOpenedList(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "queue", sampleResults()...)
	p.List(searchReq(protocol.ListSearchTracks, rev, 2, 0))
	tr := recvCmd(t, c, "tracks")
	reply := tracksReply(tr["id"], 100, 0, 40)
	rowsOut := reply["tracks"].([]map[string]any)
	for i, row := range rowsOut {
		row["uri"] = "spotify:track:" + sid(500+i)
	}
	delete(rowsOut[7], "uri") // a local file
	c.sendJSON(reply)
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearchTracks, rev, 2, 0)).Status == protocol.ListOK }, "page")
	ahead := recvCmd(t, c, "tracks") // the next page is read ahead; it fails here
	c.sendJSON(map[string]any{"type": "ack", "id": ahead["id"], "ok": false, "error": "no tracks found"})
	waitUntil(t, func() bool {
		return p.List(searchReq(protocol.ListSearchTracks, rev, 2, 40)).Status == protocol.ListFailed
	}, "ahead failed")
	queue := func(item, track uint16) protocol.Command {
		return protocol.Command{ID: protocol.CmdSearchPlay, SearchRev: rev, Item: item, Track: track, Action: protocol.SearchActQueue}
	}
	errc := make(chan error, 1)
	go func() { errc <- p.Do(queue(2, 5)) }()
	m := recvCmd(t, c, "queueTrack")
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if arg := m["arg"].(map[string]any); arg["uri"] != "spotify:track:"+sid(505) || len(arg) != 1 {
		t.Fatalf("queued %v", arg)
	}
	for name, cmd := range map[string]protocol.Command{
		"no address":       queue(2, 7),
		"page not kept":    queue(2, 60),
		"list from top":    queue(2, protocol.PlayFromTop),
		"playlist no page": queue(3, 1),
	} {
		err := p.Do(cmd)
		if name == "list from top" {
			if !errors.Is(err, media.ErrUnsupported) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !errors.Is(err, media.ErrQueueChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A reply for a set that was replaced keeps nothing.
func TestSearchSupersededReplyKeepsNothing(t *testing.T) {
	ts, c, p := searchUp(t)
	if err := p.Do(query("slow")); err != nil {
		t.Fatal(err)
	}
	slow := recvCmd(t, c, "search")
	resultsFor(t, ts, c, p, "fast", sampleResults()...)
	c.sendJSON(searchReply(slow["id"], srRow("album", "Late", 9, true)))
	time.Sleep(100 * time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, set := range []*resultSet{p.search.cur, p.search.prev} {
		if set != nil && set.origin == "slow" {
			t.Error("the replaced set is held")
		}
	}
	if slices.Contains(p.search.uris(), "spotify:album:"+sid(9)) {
		t.Error("a row of the replaced set is held")
	}
}

// Back shows the earlier set's rows again with the very same covers, and asks
// the extension for nothing.
func TestSearchBackAsksNothingAndKeepsTheSheets(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "first", srRow("artist", "Art", 1, true), srRow("song", "Song", 2, true))
	p.Covers(searchCoversReq(rev, 0))
	for range 2 {
		m := recvCmd(t, c, "cover")
		c.sendJSON(coverReply(m["id"], jpegB64(t, 70)))
	}
	waitUntil(t, func() bool { return p.Covers(searchCoversReq(rev, 0)).Pending == 0 }, "covers")
	before := p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	if before.IndexCovers[0] == nil {
		t.Fatal("no sheet before")
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: 0}); err != nil {
		t.Fatal(err)
	}
	am := recvCmd(t, c, "artist")
	c.sendJSON(searchReply(am["id"], srRow("song", "Top", 50, false)))
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, 2, 0, 0)).Status == protocol.ListOK }, "artist page")
	if err := p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpBack}); err != nil {
		t.Fatal(err)
	}
	back := p.State(ts.clk.Now()).SearchRev
	after := p.List(searchReq(protocol.ListSearch, back, 0, 0))
	if after.Status != protocol.ListOK || len(after.Index) != 2 || after.Index[0].Name != "Art" {
		t.Fatalf("%+v", after)
	}
	for i := range after.IndexCovers {
		if after.IndexCovers[i] == nil || &after.IndexCovers[i][0] != &before.IndexCovers[i][0] {
			t.Fatalf("row %d: another sheet after Back", i)
		}
	}
	// Nothing was sent for the Back: the next command is the one asked for now.
	if err := p.Do(query("next")); err != nil {
		t.Fatal(err)
	}
	recvCmd(t, c, "search")
}

// A song of the search results is asked for by id: a song row answers with its
// own, a list row with the song at the index, and everything else with a
// refusal or "not ready".
func TestSearchTrackIDLists(t *testing.T) {
	ts, c, p := searchUp(t)
	rev := resultsFor(t, ts, c, p, "ids", sampleResults()...)
	req := func(item, offset uint16) protocol.ListRequest {
		return searchReq(protocol.ListSearchTrackID, rev, item, offset)
	}
	if l := p.List(searchReq(protocol.ListSearchTrackID, rev+1, 0, 0)); l.Status != protocol.ListStale || l.Rev != rev {
		t.Fatalf("stale: %+v", l)
	}
	for name, tc := range map[string]struct {
		req    protocol.ListRequest
		status byte
		id     string
	}{
		"song row":               {req(0, 0), protocol.ListOK, sid(1)},
		"song row ignores index": {req(0, 7), protocol.ListOK, sid(1)},
		"artist":                 {req(1, 0), protocol.ListFailed, ""},
		"row out of range":       {req(9, 0), protocol.ListFailed, ""},
		"album not loaded":       {req(2, 5), protocol.ListLoading, ""},
	} {
		l := p.List(tc.req)
		if l.Status != tc.status || l.TrackID != tc.id || l.Kind != protocol.ListSearchTrackID || l.Item != tc.req.Item {
			t.Errorf("%s: %+v", name, l)
		}
	}
	cmd := recvCmd(t, c, "tracks")
	reply := tracksReply(cmd["id"], 100, 5, 40)
	for i, row := range reply["tracks"].([]map[string]any) {
		row["uri"] = "spotify:track:" + sid(500+i)
	}
	c.sendJSON(reply)
	waitUntil(t, func() bool { return p.List(req(2, 5)).Status == protocol.ListOK }, "page")
	if l := p.List(req(2, 7)); l.TrackID != sid(502) {
		t.Fatalf("album song: %+v", l)
	}
	if l := p.List(req(2, 100)); l.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", l)
	}
}
