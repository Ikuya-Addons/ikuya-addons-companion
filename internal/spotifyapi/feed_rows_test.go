package spotifyapi

import (
	"strings"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
)

const tid3 = "5CQ30WqJwcep0pYcV4AMNc"

// showTracks asks for the first page of a library row, as the game does when
// the player opens it, and waits for it.
func (r *rig) showTracks(l protocol.List, row uint16) protocol.List {
	r.t.Helper()
	var tr protocol.List
	eventually(r.t, "the page of songs", func() bool {
		tr = r.src.List(protocol.ListRequest{Kind: protocol.ListTracks, Rev: l.Rev, Item: row})
		return tr.Status == protocol.ListOK
	})
	return tr
}

func playedURIs(r *rig) string {
	r.t.Helper()
	body := r.last("PUT", "/me/player/play").Body
	a, b := strings.Index(body, "["), strings.Index(body, "]")
	if a < 0 || b < a {
		r.t.Fatalf("play body %s", body)
	}
	return strings.ReplaceAll(body[a:b+1], "spotify:track:", "")
}

func TestRecentPlaysTheRowTheGameShowedEvenIfTheHistoryMoved(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.set("GET /me/player/recently-played", 200, recentOf(item(tid1, "A", "X"), item(tid2, "B", "Y")))
	r.start()
	r.healthy()
	l := r.index()
	if tr := r.showTracks(l, 0); len(tr.Tracks) != 2 || tr.Tracks[1].Title != "B" {
		t.Fatalf("page %+v", tr)
	}
	// A song finished since: the history now starts with another one.
	r.set("GET /me/player/recently-played", 200, recentOf(item(tid3, "C", "Z"), item(tid1, "A", "X"), item(tid2, "B", "Y")))
	reads := r.count("GET", "/me/player/recently-played")
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: 1}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := playedURIs(r); got != `["`+tid2+`"]` {
		t.Fatalf("played %s, want only the row that was clicked", got)
	}
	if got := r.count("GET", "/me/player/recently-played"); got != reads {
		t.Fatalf("the history was read again (%d -> %d)", reads, got)
	}
	r.quiet()
}

func TestRecentRefusesAnUnplayableRowAtOnceFromTheCachedList(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	local := map[string]any{"id": "", "name": "Local", "uri": "spotify:local:a:b:c:1", "is_local": true, "duration_ms": 1000, "artists": []any{}}
	r.set("GET /me/player/recently-played", 200, recentOf(local, item(tid1, "A", "X")))
	r.start()
	r.healthy()
	for _, idx := range []int{0, 5} {
		rep, err := r.feed.Ask("playList", map[string]any{"uri": recentURI, "index": idx}, time.Second)
		if err != nil || rep.Err == nil {
			t.Fatalf("row %d: reply %+v, err %v", idx, rep, err)
		}
	}
	r.settle()
	if r.count("PUT", "/me/player/play") != 0 {
		t.Fatal("a play request was sent")
	}
}

func TestLikedPlaysTheRowTheGameShowedWhenANewLikeShiftedTheList(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.start()
	r.healthy()
	l := r.index()
	r.showTracks(l, 0)
	// A song was liked since the page was shown: every row moved down one.
	r.set("GET /me/tracks", 200, `{"total":3,"next":null,"items":[
		{"added_at":"x","track":`+mustJSON(item(tid3, "New Like", "Z"))+`},
		{"added_at":"x","track":`+mustJSON(item(tid1, "First Like", "X"))+`},
		{"added_at":"x","track":`+mustJSON(item(tid2, "Second Like", "Y"))+`}]}`)
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: 0}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := playedURIs(r); got != `["`+tid1+`","`+tid2+`"]` {
		t.Fatalf("played %s, want the clicked row and the ones after it", got)
	}
	r.quiet()
}

func TestLikedPlaysJustTheClickedSongWhenItLeftThePage(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.start()
	r.healthy()
	l := r.index()
	r.showTracks(l, 0)
	// The clicked song was unliked, and another liked, since.
	r.set("GET /me/tracks", 200, `{"total":2,"next":null,"items":[
		{"added_at":"x","track":`+mustJSON(item(tid3, "New Like", "Z"))+`},
		{"added_at":"x","track":`+mustJSON(item(tid2, "Second Like", "Y"))+`}]}`)
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: 0}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := playedURIs(r); got != `["`+tid1+`"]` {
		t.Fatalf("played %s, want just the clicked song", got)
	}
	r.quiet()
}

func TestTheLikedFlagIsAskedAgainWithTheExtras(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	if r.src.State(r.clk.now()).Liked {
		t.Fatal("liked before anyone liked it")
	}
	// Liked in the Spotify app, not in the game.
	r.set("GET /me/library/contains", 200, `[true]`)
	for range 30 {
		r.untilRead()
		if r.src.State(r.clk.now()).Liked {
			return
		}
	}
	t.Fatal("a like made elsewhere never showed")
}

func TestTheLikedFlagIsNotAskedAtEveryRead(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.quiet()
	n, reads := r.count("GET", "/me/library/contains"), r.count("GET", "/me/player")
	for r.count("GET", "/me/player") < reads+5 {
		r.untilRead()
	}
	asked := r.count("GET", "/me/library/contains") - n
	if asked > 2 {
		t.Fatalf("the liked flag was asked %d times in 5 reads", asked)
	}
}
