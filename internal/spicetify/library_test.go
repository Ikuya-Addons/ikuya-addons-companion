package spicetify

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func libMsg(items ...map[string]any) map[string]any {
	return map[string]any{"type": "library", "items": items}
}

func libRow(kind, name, uri string) map[string]any {
	return map[string]any{"kind": kind, "name": name, "sub": "", "count": 3, "uri": uri}
}

func testLibrary() map[string]any {
	return libMsg(
		libRow("recent", "Recent One", "spotify:playlist:r1"),
		libRow("liked", "Liked Songs", "spotify:user:me:collection"),
		libRow("playlist", "Mix", "spotify:playlist:p1"),
		libRow("album", "Record", "spotify:album:a1"),
	)
}

func TestParseLibrary(t *testing.T) {
	text := func(m map[string]any) string { return mustJSON(t, m) }
	items, err := parseLibrary(text(map[string]any{"type": "library", "items": []map[string]any{
		{"kind": "album", "name": "N\x00ame", "sub": strings.Repeat("é", 30), "count": 99999999, "uri": "spotify:album:a"},
	}}))
	if err != nil || len(items) != 1 {
		t.Fatalf("good library: %v %v", items, err)
	}
	it := items[0]
	if it.kind != protocol.RowAlbum || it.name != "Name" || len(it.sub) > protocol.ListSubBytes || it.count != 0xFFFF {
		t.Fatalf("item %+v", it)
	}
	if got, err := parseLibrary(`{"type":"library","items":[]}`); err != nil || got == nil {
		t.Fatalf("empty library: %v %v", got, err)
	}
	var many []map[string]any
	for i := range maxLibraryItems + 1 {
		many = append(many, libRow("playlist", "x", fmt.Sprint("spotify:playlist:", i)))
	}
	for name, bad := range map[string]string{
		"no items":      `{"type":"library"}`,
		"too many":      text(map[string]any{"items": many}),
		"unknown kind":  text(libMsg(libRow("podcast", "x", "spotify:show:1"))),
		"no address":    text(libMsg(libRow("playlist", "x", ""))),
		"foreign addr":  text(libMsg(libRow("playlist", "x", "http://example.com"))),
		"long address":  text(libMsg(libRow("playlist", "x", "spotify:playlist:"+strings.Repeat("a", 300)))),
		"bad utf8":      "{\"type\":\"library\",\"items\":[{\"kind\":\"playlist\",\"name\":\"\xff\",\"uri\":\"spotify:playlist:1\"}]}",
		"not json":      `[`,
		"items is text": `{"items":"x"}`,
	} {
		if _, err := parseLibrary(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(many) != maxLibraryItems+1 {
		t.Fatal("test setup")
	}
	if _, err := parseLibrary(text(map[string]any{"items": many[:maxLibraryItems]})); err != nil {
		t.Errorf("exactly the limit: %v", err)
	}
}

func newUnit(t *testing.T) (*Source, *session) {
	t.Helper()
	src := newSource(time.Now, func(f func()) bool { go f(); return true })
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{})
	return src, sess
}

func rows(n int, uriPrefix string) []libItem {
	var out []libItem
	for i := range n {
		out = append(out, libItem{kind: protocol.RowPlaylist, name: fmt.Sprint("P", i), sub: "s", count: uint16(i), uri: fmt.Sprint(uriPrefix, i)})
	}
	return out
}

func TestLibraryRevisionRules(t *testing.T) {
	src, sess := newUnit(t)
	if r := src.State(time.Now()).LibraryRev; r != 0 {
		t.Fatalf("rev %d before any library", r)
	}
	src.applyLibrary(sess, rows(3, "u"))
	rev := func() uint8 { return src.State(time.Now()).LibraryRev }
	if rev() != 1 {
		t.Fatalf("first library: rev %d", rev())
	}
	src.applyLibrary(sess, rows(3, "u"))
	if rev() != 1 {
		t.Fatal("an unchanged library bumped the revision")
	}
	counts := rows(3, "u")
	counts[0].count = 500
	src.applyLibrary(sess, counts)
	if rev() != 1 {
		t.Fatal("a changed count bumped the revision")
	}
	src.applyLibrary(sess, rows(4, "u"))
	if rev() != 2 {
		t.Fatalf("changed library: rev %d", rev())
	}
	// Reconnecting to the same library keeps its number; no library, no number.
	src.detach(sess)
	if src.State(time.Now()).LibraryRev != 0 {
		t.Fatal("LibraryRev without a session")
	}
	sess2 := newSession(nil, hello{})
	src.attach(sess2)
	src.applyState(sess2, stateData{})
	if rev() != 0 {
		t.Fatal("LibraryRev before the new connection sent its library")
	}
	src.applyLibrary(sess2, rows(4, "u"))
	if rev() != 2 {
		t.Fatalf("same library after reconnect: rev %d, want 2", rev())
	}
	// A library from a connection that is no longer current is ignored.
	src.applyLibrary(sess, rows(9, "z"))
	if rev() != 2 {
		t.Fatal("a stale connection changed the library")
	}
	for i := range 600 {
		src.applyLibrary(sess2, rows(5, fmt.Sprint("w", i, "-")))
		if r := rev(); r == 0 {
			t.Fatalf("update %d: the revision reached 0", i)
		}
	}
	if r := rev(); r != uint8((2+600-1)%255+1) {
		t.Fatalf("after wrapping: rev %d", r)
	}
}

func TestListIndexAnswers(t *testing.T) {
	src, sess := newUnit(t)
	req := func(rev byte, off uint16) protocol.ListRequest {
		return protocol.ListRequest{Kind: protocol.ListIndex, Rev: rev, Offset: off}
	}
	if l := src.List(req(0, 0)); l.Status != protocol.ListNone || l.Rev != 0 || l.Kind != protocol.ListIndex {
		t.Fatalf("no library: %+v", l)
	}
	src.applyLibrary(sess, rows(65, "u"))
	l := src.List(req(1, 0))
	if l.Status != protocol.ListOK || l.Rev != 1 || l.Total != 65 || len(l.Index) != protocol.MaxListRows || l.Index[0].Name != "P0" || l.Index[0].Kind != protocol.RowPlaylist {
		t.Fatalf("first page: %+v", l)
	}
	if l = src.List(req(1, 60)); l.Status != protocol.ListOK || len(l.Index) != 5 || l.Offset != 60 {
		t.Fatalf("last page: %+v", l)
	}
	if l = src.List(req(1, 65)); l.Status != protocol.ListOK || len(l.Index) != 0 || l.Total != 65 {
		t.Fatalf("exactly at the end: %+v", l)
	}
	if l = src.List(req(1, 66)); l.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", l)
	}
	if l = src.List(req(7, 0)); l.Status != protocol.ListStale || l.Rev != 1 || len(l.Index) != 0 {
		t.Fatalf("wrong revision: %+v", l)
	}
	if l = src.List(protocol.ListRequest{Kind: protocol.ListTracks, Rev: 1, Item: 65}); l.Status != protocol.ListFailed || l.Item != 65 {
		t.Fatalf("row outside the library: %+v", l)
	}
	src.detach(sess)
	if l = src.List(req(1, 0)); l.Status != protocol.ListNone {
		t.Fatalf("no session: %+v", l)
	}
}

// recvCmd reads the next command the companion sent.
func recvCmd(t *testing.T, c *client, name string) map[string]any {
	t.Helper()
	m := c.recvJSON()
	if m["type"] != "cmd" || m["name"] != name {
		t.Fatalf("got %v, want a %s command", m, name)
	}
	return m
}

func tracksReply(id any, total, offset, n int) map[string]any {
	var l []map[string]any
	for i := range n {
		l = append(l, map[string]any{"title": fmt.Sprint("Song ", offset+i), "artist": "Band", "durationMs": 1000})
	}
	return map[string]any{"type": "tracks", "id": id, "total": total, "offset": offset, "tracks": l}
}

func libraryUp(t *testing.T, ts *testServer) (*client, *Source) {
	t.Helper()
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(testLibrary())
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	return c, p
}

func TestListTracksFetchCacheAndExpiry(t *testing.T) {
	ts := startTest(t)
	c, p := libraryUp(t, ts)
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 1, Item: 2}
	l := p.List(req)
	if l.Status != protocol.ListLoading || len(l.Tracks) != 0 || l.Rev != 1 {
		t.Fatalf("first ask: %+v", l)
	}
	cmd := recvCmd(t, c, "tracks")
	arg := cmd["arg"].(map[string]any)
	if arg["uri"] != "spotify:playlist:p1" || arg["offset"] != float64(0) || arg["limit"] != float64(protocol.MaxListRows) {
		t.Fatalf("tracks arg %v", arg)
	}
	// Asking again while it is under way sends nothing more.
	if l = p.List(req); l.Status != protocol.ListLoading {
		t.Fatalf("second ask: %+v", l)
	}
	select {
	case <-p.Changes():
	default:
	}
	c.sendJSON(tracksReply(cmd["id"], 596, 0, protocol.MaxListRows))
	waitUntil(t, func() bool { return p.List(req).Status == protocol.ListOK }, "page")
	// Answering a page starts the next one, once however often it is asked.
	ahead := recvCmd(t, c, "tracks")
	if a := ahead["arg"].(map[string]any); a["offset"] != float64(protocol.MaxListRows) || a["uri"] != "spotify:playlist:p1" {
		t.Fatalf("read-ahead %v", a)
	}
	p.List(req)
	p.List(req)
	c.sendJSON(tracksReply(ahead["id"], 596, protocol.MaxListRows, protocol.MaxListRows))
	next := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 1, Item: 2, Offset: protocol.MaxListRows}
	waitUntil(t, func() bool { return p.List(next).Status == protocol.ListOK }, "read-ahead page")
	recvCmd(t, c, "tracks") // asking for that page read ahead once more; left unanswered
	l = p.List(req)
	if l.Total != 596 || len(l.Tracks) != protocol.MaxListRows || l.Tracks[3].Title != "Song 3" || l.Item != 2 || l.Rev != 1 {
		t.Fatalf("page: %+v", l)
	}
	select {
	case <-p.Changes():
		t.Fatal("a page arriving must not look like a change in what is playing")
	default:
	}
	// Cached: no new command until it expires.
	ts.clk.Advance(59 * time.Second)
	if p.List(req).Status != protocol.ListOK {
		t.Fatal("page dropped early")
	}
	ts.clk.Advance(2 * time.Second)
	if l = p.List(req); l.Status != protocol.ListLoading {
		t.Fatalf("expired page: %+v", l)
	}
	cmd = recvCmd(t, c, "tracks")
	if cmd["arg"].(map[string]any)["offset"] != float64(0) {
		t.Fatalf("expired page asked as %v", cmd["arg"])
	}
	// The end: an offset exactly at the total is empty and fine, past it fails.
	end := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 1, Item: 2, Offset: 596}
	c.sendJSON(tracksReply(cmd["id"], 596, 0, protocol.MaxListRows))
	waitUntil(t, func() bool { return p.List(req).Status == protocol.ListOK }, "refetched page")
	recvCmd(t, c, "tracks") // its read-ahead, left unanswered
	p.List(end)
	cmd = recvCmd(t, c, "tracks")
	c.sendJSON(tracksReply(cmd["id"], 596, 596, 0))
	waitUntil(t, func() bool { return p.List(end).Status == protocol.ListOK }, "end page")
	if l = p.List(end); len(l.Tracks) != 0 || l.Total != 596 {
		t.Fatalf("end page: %+v", l)
	}
	past := end
	past.Offset = 600
	p.List(past)
	cmd = recvCmd(t, c, "tracks")
	c.sendJSON(tracksReply(cmd["id"], 596, 600, 0))
	waitUntil(t, func() bool { return p.List(past).Status == protocol.ListFailed }, "past the end")
}

func TestListTracksFailureAndLibraryChange(t *testing.T) {
	ts := startTest(t)
	c, p := libraryUp(t, ts)
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 1, Item: 3}
	p.List(req)
	cmd := recvCmd(t, c, "tracks")
	c.sendJSON(map[string]any{"type": "ack", "id": cmd["id"], "ok": false, "error": "no tracks found"})
	waitUntil(t, func() bool { return p.List(req).Status == protocol.ListFailed }, "failure")
	// A failure is remembered briefly, then asked again.
	ts.clk.Advance(6 * time.Second)
	if p.List(req).Status != protocol.ListLoading {
		t.Fatal("a failure was never retried")
	}
	cmd = recvCmd(t, c, "tracks")
	// The library changes while that fetch is out: its answer is still right for
	// a list that remains, and is dropped for one that is gone.
	changed := testLibrary()
	changed["items"] = append(changed["items"].([]map[string]any), libRow("playlist", "New", "spotify:playlist:p2"))
	c.sendJSON(changed)
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 2 }, "new revision")
	c.sendJSON(tracksReply(cmd["id"], 5, 0, 5))
	if l := p.List(req); l.Status != protocol.ListStale || l.Rev != 2 {
		t.Fatalf("old revision: %+v", l)
	}
	req.Rev = 2
	waitUntil(t, func() bool { return p.List(req).Status == protocol.ListOK }, "the answer for a list that remains")
}

func TestPlayListCommand(t *testing.T) {
	ts := startTest(t)
	c, p := libraryUp(t, ts)
	play := func(cmd protocol.Command, ok bool) (map[string]any, error) {
		errc := make(chan error, 1)
		go func() { errc <- p.Do(cmd) }()
		if !ok {
			return nil, <-errc
		}
		m := recvCmd(t, c, "playList")
		c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
		return m, <-errc
	}
	m, err := play(protocol.Command{ID: protocol.CmdPlayList, Rev: 1, Item: 2, Track: 4}, true)
	arg, _ := m["arg"].(map[string]any)
	if err != nil || arg["uri"] != "spotify:playlist:p1" || arg["index"] != float64(4) {
		t.Fatalf("play a song: %v %v", m, err)
	}
	m, err = play(protocol.Command{ID: protocol.CmdPlayList, Rev: 1, Item: 3, Track: protocol.PlayFromTop}, true)
	arg, _ = m["arg"].(map[string]any)
	if _, has := arg["index"]; err != nil || has || arg["uri"] != "spotify:album:a1" {
		t.Fatalf("play from the top: %v %v", m, err)
	}
	if _, err := play(protocol.Command{ID: protocol.CmdPlayList, Rev: 9, Item: 2}, false); err == nil {
		t.Fatal("a stale revision played")
	}
	if _, err := play(protocol.Command{ID: protocol.CmdPlayList, Rev: 1, Item: 4}, false); err == nil {
		t.Fatal("a row outside the library played")
	}
}

func TestPlayListWithoutLibrary(t *testing.T) {
	ts := startTest(t)
	p := ts.srv.Player()
	if err := p.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: 1}); err == nil {
		t.Fatal("played without a connection")
	}
	ts.pair()
	if err := p.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: 1}); err == nil {
		t.Fatal("played without a library")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLibraryChangeLogsWhy(t *testing.T) {
	src, sess := newUnit(t)
	var lines []string
	src.logf = func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	src.applyLibrary(sess, rows(3, "u"))
	src.applyLibrary(sess, rows(3, "u")) // unchanged: no line
	if len(lines) != 1 || lines[0] != "spicetify: library changed (rev 1): 3 added, 0 removed, 0 renamed, order kept" {
		t.Fatalf("first library: %q", lines)
	}
	added := append(rows(3, "u"), libItem{kind: protocol.RowAlbum, name: "New", uri: "n"})
	src.applyLibrary(sess, added)
	if got := lines[len(lines)-1]; got != "spicetify: library changed (rev 2): 1 added, 0 removed, 0 renamed, order kept" {
		t.Fatalf("added: %q", got)
	}
	renamed := append(rows(3, "u"), libItem{kind: protocol.RowAlbum, name: "Newer", uri: "n"})
	src.applyLibrary(sess, renamed)
	if got := lines[len(lines)-1]; got != "spicetify: library changed (rev 3): 0 added, 0 removed, 1 renamed, order kept" {
		t.Fatalf("renamed: %q", got)
	}
	moved := slices.Clone(renamed)
	moved[0], moved[1] = moved[1], moved[0]
	src.applyLibrary(sess, moved)
	if got := lines[len(lines)-1]; got != "spicetify: library changed (rev 4): 0 added, 0 removed, 0 renamed, order changed" {
		t.Fatalf("moved: %q", got)
	}
	src.applyLibrary(sess, moved[1:])
	if got := lines[len(lines)-1]; got != "spicetify: library changed (rev 5): 0 added, 1 removed, 0 renamed, order kept" {
		t.Fatalf("removed: %q", got)
	}
}

func TestPagesSurviveARevisionBumpWhileTheListExists(t *testing.T) {
	src, sess := newUnit(t)
	src.applyLibrary(sess, rows(3, "u"))
	at := src.now()
	src.lib.pages = map[pageKey]pageEntry{
		{"u0", 0}: {at: at, total: 1},
		{"u2", 0}: {at: at, total: 1},
	}
	src.lib.inflight = map[pageKey]uint64{{"u2", 40}: src.lib.gen, {"u1", 0}: src.lib.gen}
	gen := src.lib.gen
	// u0 moves to the end, u1 is gone, u2 stays.
	next := []libItem{rows(3, "u")[2], rows(3, "u")[0], {kind: protocol.RowAlbum, name: "X", uri: "x"}}
	src.applyLibrary(sess, next)
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.lib.rev != 2 {
		t.Fatalf("rev %d", src.lib.rev)
	}
	if len(src.lib.pages) != 2 {
		t.Fatalf("pages %v", src.lib.pages)
	}
	if src.lib.gen != gen || len(src.lib.inflight) != 1 {
		t.Fatalf("fetches %v: one for a list that is gone must go, the other stay", src.lib.inflight)
	}
	src.mu.Unlock()
	src.applyLibrary(sess, next[:1])
	src.mu.Lock()
	if _, ok := src.lib.pages[pageKey{"u0", 0}]; ok {
		t.Fatal("a page of a list that is gone was kept")
	}
	if _, ok := src.lib.pages[pageKey{"u2", 0}]; !ok {
		t.Fatal("a page of a list that remains was dropped")
	}
	if len(src.lib.inflight) != 1 {
		t.Fatal("a fetch of a list that remains was dropped")
	}
}
