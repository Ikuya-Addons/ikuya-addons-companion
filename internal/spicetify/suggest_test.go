package spicetify

import (
	"fmt"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func suggest(text string) protocol.Command {
	return protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpSuggest, Text: text}
}

// suggestFor runs a suggest command and answers it; ordered marks the reply.
func suggestFor(t *testing.T, ts *testServer, c *client, p *Source, text string, ordered bool, rows ...map[string]any) (rev uint8, arg map[string]any) {
	t.Helper()
	if err := p.Do(suggest(text)); err != nil {
		t.Fatalf("suggest: %v", err)
	}
	cmd := recvCmd(t, c, "search")
	arg, _ = cmd["arg"].(map[string]any)
	reply := searchReply(cmd["id"], rows...)
	if ordered {
		reply["ordered"] = true
	}
	c.sendJSON(reply)
	rev = p.State(ts.clk.Now()).SearchRev
	waitUntil(t, func() bool { return p.List(searchReq(protocol.ListSearch, rev, 0, 0)).Status == protocol.ListOK }, "suggestions")
	return rev, arg
}

func names(l protocol.List) []string {
	var out []string
	for _, r := range l.Index {
		out = append(out, r.Name)
	}
	return out
}

func TestSuggestAsksThePageWithTheFlagAndOpensANewRevision(t *testing.T) {
	ts, c, p := searchUp(t)
	rev, arg := suggestFor(t, ts, c, p, "  daft ", true, srRow("song", "Daft Punk", 1, false))
	if rev != 1 || len(arg) != 2 || arg["query"] != "daft" || arg["suggest"] != true {
		t.Fatalf("rev %d arg %v", rev, arg)
	}
	// A second suggest replaces the first under the next revision.
	rev2, _ := suggestFor(t, ts, c, p, "daft p", true, srRow("song", "Daft Punk", 1, false))
	if rev2 != 2 {
		t.Fatalf("second revision %d", rev2)
	}
	if l := p.List(searchReq(protocol.ListSearch, 1, 0, 0)); l.Status != protocol.ListStale || l.Rev != 2 {
		t.Fatalf("old revision: %+v", l)
	}
}

func TestSuggestKeepsAnOrderedReplyInOrderAndCutsToTwelve(t *testing.T) {
	ts, c, p := searchUp(t)
	var rows []map[string]any
	for i := range 15 {
		kind := []string{"song", "artist", "album", "playlist"}[i%4]
		rows = append(rows, srRow(kind, fmt.Sprintf("zz%02d", i), i+1, false))
	}
	rev, _ := suggestFor(t, ts, c, p, "a", true, rows...)
	l := p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	if l.Total != maxSuggestRows || len(l.Index) != maxSuggestRows {
		t.Fatalf("total %d rows %d", l.Total, len(l.Index))
	}
	for i, n := range names(l) {
		if n != fmt.Sprintf("zz%02d", i) {
			t.Fatalf("row %d is %q", i, n)
		}
	}
}

func TestSuggestRanksAnUnorderedReply(t *testing.T) {
	ts, c, p := searchUp(t)
	rev, _ := suggestFor(t, ts, c, p, "dune", false,
		srRow("song", "Sand dune", 1, false),
		srRow("artist", "Dune", 2, false),
		srRow("album", "Dunes of Mars", 3, false),
		srRow("playlist", "Noise", 4, false),
		srRow("song", "Dune", 5, false),
	)
	l := p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	want := []string{"Dune", "Dune", "Dunes of Mars", "Sand dune", "Noise"}
	got := names(l)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if l.Index[0].Kind != protocol.RowArtist || l.Index[1].Kind != protocol.RowSong {
		t.Fatalf("kinds %d %d", l.Index[0].Kind, l.Index[1].Kind)
	}
}

func TestSuggestRowPositionsAreThoseOfTheHeldOrder(t *testing.T) {
	ts, c, p := searchUp(t)
	// Arrives song first; ranked, the artist named exactly comes first.
	rev, _ := suggestFor(t, ts, c, p, "abba", false,
		srRow("song", "Abba Gold", 1, false),
		srRow("artist", "ABBA", 2, false),
	)
	if l := p.List(searchReq(protocol.ListSearch, rev, 0, 0)); l.Index[0].Name != "ABBA" {
		t.Fatalf("rows %v", names(l))
	}
	// Row 1 is the song: play acts on it.
	errc := make(chan error, 1)
	go func() {
		errc <- p.Do(protocol.Command{ID: protocol.CmdSearchPlay, SearchRev: rev, Item: 1, Track: protocol.PlayFromTop, Action: protocol.SearchActPlay})
	}()
	m := recvCmd(t, c, "playTrack")
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if arg, _ := m["arg"].(map[string]any); arg["uri"] != "spotify:track:"+sid(1) {
		t.Fatalf("played %v", arg)
	}
	// Row 0 is the artist: open it.
	if err := p.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: 0}); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "artist")
	if arg, _ := cmd["arg"].(map[string]any); arg["uri"] != "spotify:artist:"+sid(2) {
		t.Fatalf("artist arg %v", arg)
	}
}

func TestPlainQueryAfterASuggestIsGroupedAsBefore(t *testing.T) {
	ts, c, p := searchUp(t)
	suggestFor(t, ts, c, p, "x", false, srRow("song", "Other", 9, false), srRow("artist", "X", 8, false))
	rev := resultsFor(t, ts, c, p, "band", sampleResults()...)
	l := p.List(searchReq(protocol.ListSearch, rev, 0, 0))
	if fmt.Sprint(names(l)) != "[Song One The Artist The Album The Playlist]" {
		t.Fatalf("rows %v", names(l))
	}
	// The plain query asked without the flag.
	if err := p.Do(query("again")); err != nil {
		t.Fatal(err)
	}
	cmd := recvCmd(t, c, "search")
	if arg, _ := cmd["arg"].(map[string]any); len(arg) != 1 || arg["query"] != "again" {
		t.Fatalf("arg %v", arg)
	}
}

func TestSuggestRefusesEmptyTextAtTheSource(t *testing.T) {
	_, _, p := searchUp(t)
	if err := p.Do(suggest("   ")); err == nil {
		t.Fatal("an empty suggest was accepted")
	}
}

func TestParseSearchReadsTheOrderedFlag(t *testing.T) {
	_, ordered, err := parseSearchMsg(`{"type":"search","id":1,"ordered":true,"items":[]}`)
	if err != nil || !ordered.ordered {
		t.Fatalf("%+v %v", ordered, err)
	}
	_, plain, err := parseSearchMsg(`{"type":"search","id":1,"items":[]}`)
	if err != nil || plain.ordered {
		t.Fatalf("%+v %v", plain, err)
	}
}

func TestRankSuggestions(t *testing.T) {
	it := func(kind byte, name string) libItem { return libItem{kind: kind, name: name} }
	const (
		song   = protocol.RowSong
		artist = protocol.RowArtist
		album  = protocol.RowAlbum
		list   = protocol.RowPlaylist
	)
	tests := []struct {
		name  string
		q     string
		in    []libItem
		order []string
	}{
		{"classes", "mars", []libItem{
			it(song, "Nothing"), it(song, "Summarsh"), it(song, "Red Mars"), it(song, "Marshal"), it(song, "MARS"),
		}, []string{"MARS", "Marshal", "Red Mars", "Summarsh", "Nothing"}},
		{"interleaved kinds in one class", "go", []libItem{
			it(list, "Go 1"), it(album, "Go 2"), it(song, "Go 3"), it(artist, "Go 4"),
			it(song, "Go 5"), it(artist, "Go 6"),
		}, []string{"Go 4", "Go 3", "Go 2", "Go 1", "Go 6", "Go 5"}},
		{"arrival order within a kind", "a", []libItem{
			it(song, "A two"), it(song, "A one"),
		}, []string{"A two", "A one"}},
		{"trim and case", "  ÉCLAIR ", []libItem{
			it(song, "x éclair y"), it(song, "Éclair"),
		}, []string{"Éclair", "x éclair y"}},
		{"pattern characters are plain text", "a.c", []libItem{
			it(song, "abc"), it(song, "a.c b"), it(song, "[a.c]"),
		}, []string{"a.c b", "[a.c]", "abc"}},
		{"regexp characters", ".*", []libItem{
			it(song, "anything"), it(song, ".* all"),
		}, []string{".* all", "anything"}},
		{"a query of several words matches from a word", "punk fo", []libItem{
			it(song, "Hippunk fo"), it(song, "Daft Punk Forever"), it(song, "Zzz punk fox"),
		}, []string{"Daft Punk Forever", "Zzz punk fox", "Hippunk fo"}},
		{"word after punctuation", "pu", []libItem{
			it(song, "Daft-Punk"), it(song, "Zzz"),
		}, []string{"Daft-Punk", "Zzz"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := rankSuggestions(tc.in, tc.q)
			var names []string
			for _, g := range got {
				names = append(names, g.name)
			}
			if fmt.Sprint(names) != fmt.Sprint(tc.order) {
				t.Fatalf("got %v want %v", names, tc.order)
			}
		})
	}
}

func TestBackendReplyCarriesTheOrderedFlag(t *testing.T) {
	rows := []Row{{Kind: protocol.RowSong, Name: "S", URI: "spotify:track:" + sid(1)}}
	if r := resultOf(Reply{Rows: rows, Ordered: true}); !r.ordered || len(r.search) != 1 {
		t.Fatalf("%+v", r)
	}
	if r := resultOf(Reply{Rows: rows}); r.ordered {
		t.Fatal("an unmarked reply counts as ordered")
	}
}
