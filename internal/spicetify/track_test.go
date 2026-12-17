package spicetify

import (
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

const (
	idA = "4uLU6hMCjMI75M1A2tKUQC"
	idB = "11dFghVXANMlKmJXsNCbNl"
)

func TestStateCarriesTrackIDAndCanPlayTrack(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	caps := func(playTrack bool) map[string]any {
		return map[string]any{"seek": true, "like": true, "playTrack": playTrack}
	}
	c.sendJSON(goodState(map[string]any{"track": "spotify:track:" + idA, "can": caps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).TrackID == idA }, "track id")
	if st := p.State(ts.clk.Now()); !st.CanPlayTrack {
		t.Fatalf("CanPlayTrack false: %+v", st)
	}
	// An older extension has neither the field nor the capability.
	c.sendJSON(goodState(map[string]any{"title": "Old"}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Old" }, "old state")
	if st := p.State(ts.clk.Now()); st.TrackID != "" || st.CanPlayTrack {
		t.Fatalf("old extension: %+v", st)
	}
	// Anything that is not a track address is no track.
	for _, bad := range []string{"spotify:episode:" + idA, "spotify:track:short", "spotify:track:" + idA + "x", "spotify:track:" + strings.Repeat("é", 11)} {
		c.sendJSON(goodState(map[string]any{"title": bad, "track": bad, "can": caps(true)}))
		waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == bad }, "state")
		if got := p.State(ts.clk.Now()).TrackID; got != "" {
			t.Fatalf("%q gave track id %q", bad, got)
		}
	}
}

func TestDoPlayAndQueueTrack(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	for _, tc := range []struct {
		cmd  protocol.Command
		name string
		want map[string]any
	}{
		{protocol.Command{ID: protocol.CmdPlayTrack, TrackID: idA, PositionMs: 61000}, "playTrack",
			map[string]any{"uri": "spotify:track:" + idA, "positionMs": float64(61000)}},
		{protocol.Command{ID: protocol.CmdQueueTrack, TrackID: idB}, "queueTrack",
			map[string]any{"uri": "spotify:track:" + idB}},
	} {
		errc := make(chan error, 1)
		go func() { errc <- p.Do(tc.cmd) }()
		m := recvCmd(t, c, tc.name)
		arg, _ := m["arg"].(map[string]any)
		if len(arg) != len(tc.want) || arg["uri"] != tc.want["uri"] || arg["positionMs"] != tc.want["positionMs"] {
			t.Fatalf("%s: arg %v", tc.name, m["arg"])
		}
		c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
		if err := <-errc; err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	for _, bad := range []protocol.Command{
		{ID: protocol.CmdPlayTrack, TrackID: "short"},
		{ID: protocol.CmdPlayTrack, TrackID: idA[:21] + "!"},
		{ID: protocol.CmdQueueTrack},
	} {
		if err := p.Do(bad); err == nil {
			t.Fatalf("Do(%+v) succeeded", bad)
		}
	}
}

func TestPlayTrackUsesTheUsualTimeout(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	old := ackTimeout
	ackTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ackTimeout = old })
	errc := make(chan error, 1)
	go func() { errc <- p.Do(protocol.Command{ID: protocol.CmdPlayTrack, TrackID: idA, PositionMs: 5000}) }()
	recvCmd(t, c, "playTrack")
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("no answer should be an error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("playTrack waited longer than the usual timeout")
	}
}

func trackRows(n int, withURI func(i int) string) map[string]any {
	var l []map[string]any
	for i := range n {
		row := map[string]any{"title": "S", "artist": "B", "durationMs": 1000}
		if u := withURI(i); u != "" {
			row["uri"] = u
		}
		l = append(l, row)
	}
	return map[string]any{"type": "tracks", "total": 30, "offset": 0, "tracks": l}
}

func TestListTrackID(t *testing.T) {
	ts := startTest(t)
	c, p := libraryUp(t, ts)
	req := protocol.ListRequest{Kind: protocol.ListTrackID, Rev: 1, Item: 2, Offset: 2}
	if l := p.List(protocol.ListRequest{Kind: protocol.ListTrackID, Rev: 9, Item: 2}); l.Status != protocol.ListStale {
		t.Fatalf("stale: %+v", l)
	}
	if l := p.List(protocol.ListRequest{Kind: protocol.ListTrackID, Rev: 1, Item: 40}); l.Status != protocol.ListFailed {
		t.Fatalf("row outside the library: %+v", l)
	}
	// Not kept: the page starting at the index is fetched.
	if l := p.List(req); l.Status != protocol.ListLoading || l.Kind != protocol.ListTrackID {
		t.Fatalf("first ask: %+v", l)
	}
	cmd := recvCmd(t, c, "tracks")
	if a := cmd["arg"].(map[string]any); a["offset"] != float64(2) || a["uri"] != "spotify:playlist:p1" {
		t.Fatalf("fetch arg %v", a)
	}
	reply := trackRows(5, func(i int) string {
		if i == 1 {
			return "spotify:local:a:b:c:9"
		}
		return "spotify:track:" + strings.Repeat("a", 21) + string(rune('a'+i))
	})
	reply["id"], reply["offset"] = cmd["id"], 2
	c.sendJSON(reply)
	waitUntil(t, func() bool { return p.List(req).Status == protocol.ListOK }, "page")
	l := p.List(req)
	if l.TrackID != strings.Repeat("a", 21)+"a" || l.Item != 2 || l.Offset != 2 || l.Total != 30 {
		t.Fatalf("id: %+v", l)
	}
	// Any index inside the kept page is answered from it, no new fetch.
	req.Offset = 4
	if l = p.List(req); l.Status != protocol.ListOK || l.TrackID != strings.Repeat("a", 21)+"c" {
		t.Fatalf("later index: %+v", l)
	}
	// A song with no track address is ok with no id.
	req.Offset = 3
	if l = p.List(req); l.Status != protocol.ListOK || l.TrackID != "" {
		t.Fatalf("no uri: %+v", l)
	}
	// An index past the total fails.
	req.Offset = 31
	if l = p.List(req); l.Status != protocol.ListFailed {
		t.Fatalf("past the end: %+v", l)
	}
	// Kept pages expire like any other.
	req.Offset = 2
	ts.clk.Advance(61 * time.Second)
	if l = p.List(req); l.Status != protocol.ListLoading {
		t.Fatalf("expired: %+v", l)
	}
}

func TestListTrackIDWithoutSession(t *testing.T) {
	src, sess := newUnit(t)
	req := protocol.ListRequest{Kind: protocol.ListTrackID, Rev: 1}
	if l := src.List(req); l.Status != protocol.ListNone {
		t.Fatalf("no library: %+v", l)
	}
	src.detach(sess)
	if l := src.List(req); l.Status != protocol.ListNone {
		t.Fatalf("no session: %+v", l)
	}
}

func TestSearchListKindsAreNotServedYet(t *testing.T) {
	ts := startTest(t)
	_, p := libraryUp(t, ts)
	for _, k := range []byte{protocol.ListSearch, protocol.ListSearchTracks, protocol.ListSearchCovers} {
		if l := p.List(protocol.ListRequest{Kind: k, Rev: 1}); l.Status != protocol.ListNone || l.Kind != k {
			t.Fatalf("kind %d: %+v", k, l)
		}
	}
}
