package spotifyapi

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// recentOf is the answer of the recently-played call for the given tracks.
func recentOf(its ...map[string]any) string {
	rows := make([]any, 0, len(its))
	for _, it := range its {
		rows = append(rows, map[string]any{"track": it, "played_at": "x"})
	}
	return strings.ReplaceAll(mustJSON(map[string]any{"items": rows}), "IMGBASE", "")
}

// refreshes fires waits until the library has been read n times.
func (r *rig) refreshes(n int) {
	r.t.Helper()
	for range 400 {
		if r.count("GET", "/me/playlists") >= n {
			r.quiet()
			return
		}
		r.fire()
	}
	r.t.Fatalf("the library was not read %d times", n)
}

func TestRecentRowHasNoCoverAndSurvivesAReorderedHistory(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.set("GET /me/player/recently-played", 200, recentOf(item(tid1, "A", "X"), item(tid2, "B", "Y")))
	r.start()
	r.healthy()
	l1 := r.index()
	if row := r.feed.lib[0]; row.Kind != protocol.RowRecent || row.Art || row.CoverKey != "" || row.Count != 2 {
		t.Fatalf("recent row: %+v", row)
	}
	r.set("GET /me/player/recently-played", 200, recentOf(item(tid2, "B", "Y"), item(tid1, "A", "X")))
	r.refreshes(2)
	l2 := r.src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: l1.Rev})
	if l2.Status != protocol.ListOK || l2.Rev != l1.Rev {
		t.Fatalf("the library revision moved: %d -> %d (status %d)", l1.Rev, l2.Rev, l2.Status)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l1.Rev, Item: 0, Track: protocol.PlayFromTop}); err != nil {
		t.Fatalf("a command from the older revision was refused: %v", err)
	}
	r.settle()
}

func TestATransientFailureKeepsTheRecentRow(t *testing.T) {
	for _, status := range []int{500, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			r := newRig(t, rigOpts{follow: FollowAny})
			r.library()
			r.set("GET /me/player/recently-played", 200, recentOf(item(tid1, "A", "X"), item(tid2, "B", "Y")))
			r.start()
			r.healthy()
			l1 := r.index()
			r.set("GET /me/player/recently-played", status, "")
			r.refreshes(2)
			l2 := r.src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: l1.Rev})
			if l2.Status != protocol.ListOK || l2.Rev != l1.Rev || len(l2.Index) != 4 || l2.Index[0].Kind != protocol.RowRecent {
				t.Fatalf("after a failed read: %+v", l2)
			}
			rep, err := r.feed.Ask("tracks", map[string]any{"uri": recentURI, "offset": 0}, time.Second)
			if err != nil || rep.Err != nil || rep.Tracks == nil || rep.Tracks.Total != 2 || rep.Tracks.Rows[0].Title != "A" {
				t.Fatalf("tracks while the read fails: %+v, %v", rep, err)
			}
		})
	}
}

func TestARefusedRecentListDropsTheRowAndTheTracks(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.set("GET /me/player/recently-played", 200, recentOf(item(tid1, "A", "X")))
	r.start()
	r.healthy()
	if l := r.index(); l.Index[0].Kind != protocol.RowRecent {
		t.Fatalf("index: %+v", l.Index)
	}
	r.set("GET /me/player/recently-played", 403, `{"error":{"status":403}}`)
	r.refreshes(2)
	for _, row := range r.feed.lib {
		if row.Kind == protocol.RowRecent {
			t.Fatal("the row stayed after Spotify refused the list")
		}
	}
	if rep, _ := r.feed.Ask("tracks", map[string]any{"uri": recentURI}, time.Second); rep.Err == nil {
		t.Fatal("tracks served from a list Spotify refused")
	}
}

func TestPlayingFromAnUnplayableRecentRowIsRefused(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	local := map[string]any{"id": "", "name": "Local", "uri": "spotify:local:a:b:c:1", "is_local": true, "duration_ms": 1000, "artists": []any{}}
	r.set("GET /me/player/recently-played", 200, recentOf(local, item(tid1, "A", "X")))
	r.start()
	r.healthy()
	rep, err := r.feed.Ask("playList", map[string]any{"uri": recentURI, "index": 0}, time.Second)
	if err != nil || !errors.Is(rep.Err, media.ErrUnsupported) {
		t.Fatalf("reply %+v, err %v", rep, err)
	}
	if r.count("PUT", "/me/player/play") != 0 {
		t.Fatal("a play request was sent")
	}
	if rep, _ := r.feed.Ask("playList", map[string]any{"uri": recentURI, "index": 1}, time.Second); rep.Err != nil {
		t.Fatalf("a playable row refused: %v", rep.Err)
	}
	r.settle()
	if rep, _ := r.feed.Ask("playList", map[string]any{"uri": recentURI, "index": 5}, time.Second); !errors.Is(rep.Err, media.ErrUnsupported) {
		t.Fatalf("a row past the end: %v", rep.Err)
	}
	if r.count("PUT", "/me/player/play") != 1 {
		t.Fatal("only the playable row is played")
	}
}

func TestAnArtistsAlbumsAddToTheKnownCoversAndStayBounded(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.set("GET /search", 200, strings.ReplaceAll(`{"tracks":{"items":[`+mustJSON(item(tid1, "Found", "Singer"))+`]}}`, "IMGBASE", r.api.srv.URL))
	r.set("GET /artists/"+artID+"/albums", 200, strings.ReplaceAll(`{"total":1,"next":null,"items":[
		{"id":"`+alID+`","name":"LP","uri":"spotify:album:`+alID+`","artists":[{"name":"Singer"}],"images":[{"url":"IMGBASE/img/lp1.png"}]}]}`, "IMGBASE", r.api.srv.URL))
	r.start()
	r.healthy()
	rep, err := r.feed.Ask("search", map[string]any{"query": "found"}, time.Second)
	if err != nil || rep.Err != nil || len(rep.Rows) != 1 {
		t.Fatalf("search: %+v, %v", rep, err)
	}
	song := rep.Rows[0].URI
	if rep, err := r.feed.Ask("artist", map[string]any{"uri": "spotify:artist:" + artID}, time.Second); err != nil || rep.Err != nil || len(rep.Rows) != 1 {
		t.Fatalf("artist: %+v, %v", rep, err)
	}
	for _, uri := range []string{song, "spotify:album:" + alID} {
		if rep, _ := r.feed.Ask("cover", map[string]any{"uri": uri}, time.Second); rep.Err != nil || len(rep.Image) == 0 {
			t.Errorf("cover of %s: %+v", uri, rep.Err)
		}
	}
	// Over the bound, the oldest go first.
	var many []Album
	for i := range maxKnownImages + 30 {
		many = append(many, Album{Name: "a", URI: fmt.Sprintf("spotify:album:%022d", i), Images: []Image{{URL: r.api.srv.URL + "/img/x.png"}}})
	}
	r.feed.albumRows(many, protocol.RowAlbum)
	r.feed.mu.Lock()
	n, oldest, newest := len(r.feed.findImages), r.feed.findImages[many[0].URI], r.feed.findImages[many[len(many)-1].URI]
	r.feed.mu.Unlock()
	if n != maxKnownImages || oldest != "" || newest == "" {
		t.Fatalf("known covers: %d, oldest %q, newest %q", n, oldest, newest)
	}
}

func TestRecentTracksCarryIt(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	played := func(it map[string]any) map[string]any { return map[string]any{"track": it, "played_at": "x"} }
	body := mustJSON(map[string]any{"items": []any{played(songOn(tid1, "A", "IMGBASE/img/alb1.png")), played(songOn(tid2, "B"))}})
	r.set("GET /me/player/recently-played", 200, strings.ReplaceAll(body, "IMGBASE", r.api.srv.URL))
	r.start()
	r.healthy()
	rep, err := r.feed.Ask("tracks", map[string]any{"uri": recentURI, "offset": 0}, time.Second)
	if err != nil || rep.Err != nil || rep.Tracks == nil || len(rep.Tracks.Rows) != 2 {
		t.Fatalf("tracks: %+v, %v", rep, err)
	}
	rows := rep.Tracks.Rows
	if rows[0].CoverKey != art.CoverKey(r.api.srv.URL+"/img/alb1.png") || rows[1].CoverKey != "" {
		t.Fatalf("rows: %+v", rows)
	}
	if rep, _ := r.feed.Ask("cover", map[string]any{"uri": "spotify:track:" + tid1}, time.Second); rep.Err != nil || len(rep.Image) == 0 {
		t.Fatalf("cover of a recent song: %+v", rep)
	}
}
