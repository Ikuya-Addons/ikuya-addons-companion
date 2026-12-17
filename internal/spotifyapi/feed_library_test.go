package spotifyapi

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// library gives the rig a playlist, an album and the pictures for them.
func (r *rig) library() {
	r.set("GET /me/playlists", 200, strings.ReplaceAll(`{"total":1,"next":null,"items":[
		{"id":"`+plID+`","name":"Road Trip","uri":"spotify:playlist:`+plID+`","items":{"total":12},
		 "images":[{"url":"IMGBASE/img/pl-big.png","width":640,"height":640},{"url":"IMGBASE/img/pl-small.png","width":300,"height":300}]},
		null]}`, "IMGBASE", r.api.srv.URL))
	r.set("GET /me/albums", 200, strings.ReplaceAll(`{"total":2,"next":null,"items":[
		{"album":{"id":"`+alID+`","name":"zebra","uri":"spotify:album:`+alID+`","artists":[{"name":"Z Band"}],"images":[{"url":"IMGBASE/img/z.png"}]}},
		{"album":{"id":"`+tid2+`","name":"Apple","uri":"spotify:album:`+tid2+`","artists":[{"name":"A Band"},{"name":"B"}],"images":[]}}]}`, "IMGBASE", r.api.srv.URL))
}

func (r *rig) index() protocol.List {
	r.t.Helper()
	var l protocol.List
	eventually(r.t, "the library index", func() bool {
		l = r.src.List(protocol.ListRequest{Kind: protocol.ListIndex})
		if l.Status == protocol.ListStale {
			l = r.src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: l.Rev})
		}
		return l.Status == protocol.ListOK
	})
	return l
}

func TestLibraryIsPushedInOrder(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.start()
	r.healthy()
	l := r.index()
	if len(l.Index) != 3 {
		t.Fatalf("index: %+v", l.Index)
	}
	want := []struct {
		kind       byte
		name, sub  string
		count      uint16
		artistWord string
	}{
		{protocol.RowPlaylist, "Road Trip", "", 12, ""},
		{protocol.RowAlbum, "Apple", "A Band", 0, ""},
		{protocol.RowAlbum, "zebra", "Z Band", 0, ""},
	}
	for i, w := range want {
		g := l.Index[i]
		if g.Kind != w.kind || g.Name != w.name || g.Sub != w.sub || g.Count != w.count {
			t.Errorf("row %d: %+v, want %+v", i, g, w)
		}
	}
	// Asking for the index starts the covers: the smallest picture of at least
	// 64 pixels, or the first when no size is given.
	eventually(t, "the covers", func() bool { return r.count("GET", "/img/pl-small.png") == 1 && r.count("GET", "/img/z.png") == 1 })
	if r.count("GET", "/img/pl-big.png") != 0 {
		t.Error("the large picture was fetched")
	}
}

func TestPlayListAndTracks(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.set("GET /playlists/"+plID+"/items", 200, `{"total":2,"next":null,"items":[
		{"item":{"id":"`+tid1+`","name":"One","uri":"spotify:track:`+tid1+`","duration_ms":1000,"artists":[{"name":"X"}]}},
		{"item":{"id":"","name":"Local","uri":"spotify:local:a:b:c:1","is_local":true,"duration_ms":2000,"artists":[]}}]}`)
	r.start()
	r.healthy()
	l := r.index()
	var tr protocol.List
	eventually(t, "the songs of the playlist", func() bool {
		tr = r.src.List(protocol.ListRequest{Kind: protocol.ListTracks, Rev: l.Rev, Item: 0})
		return tr.Status == protocol.ListOK
	})
	if tr.Total != 2 || len(tr.Tracks) != 2 || tr.Tracks[0].Title != "One" || tr.Tracks[0].Artist != "X" || tr.Tracks[1].Title != "Local" {
		t.Fatalf("tracks: %+v", tr)
	}
	id := r.src.List(protocol.ListRequest{Kind: protocol.ListTrackID, Rev: l.Rev, Item: 0, Offset: 0})
	if id.Status != protocol.ListOK || id.TrackID != tid1 {
		t.Errorf("track id of song 0: %+v", id)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: protocol.PlayFromTop}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	got := r.last("PUT", "/me/player/play")
	if !strings.Contains(got.Body, `"context_uri":"spotify:playlist:`+plID+`"`) {
		t.Fatalf("play body %s", got.Body)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 2, Track: 3}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	got = r.last("PUT", "/me/player/play")
	if !strings.Contains(got.Body, "spotify:album:"+alID) || !strings.Contains(got.Body, `"position":3`) {
		t.Fatalf("play body %s", got.Body)
	}
	r.quiet()
}

func TestSearch(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.set("GET /search", 200, strings.ReplaceAll(`{
		"tracks":{"items":[`+mustJSON(item(tid1, "Found Song", "Singer"))+`]},
		"albums":{"items":[{"id":"`+alID+`","name":"Found Album","uri":"spotify:album:`+alID+`","artists":[{"name":"Band"}],"images":[]}]},
		"playlists":{"items":[null,{"id":"`+plID+`","name":"Found List","uri":"spotify:playlist:`+plID+`","items":{"total":7},"images":[]}]}}`, "IMGBASE", r.api.srv.URL))
	r.start()
	r.healthy()
	if err := r.src.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: "found"}); err != nil {
		t.Fatal(err)
	}
	var l protocol.List
	eventually(t, "the results", func() bool {
		l = r.src.List(protocol.ListRequest{Kind: protocol.ListSearch})
		if l.Status == protocol.ListStale {
			l = r.src.List(protocol.ListRequest{Kind: protocol.ListSearch, Rev: l.Rev})
		}
		return l.Status == protocol.ListOK
	})
	if len(l.Index) != 3 || l.Index[0].Kind != protocol.RowSong || l.Index[0].Name != "Found Song" || l.Index[0].Sub != "Singer" ||
		l.Index[1].Kind != protocol.RowAlbum || l.Index[2].Kind != protocol.RowPlaylist || l.Index[2].Count != 7 {
		t.Fatalf("results: %+v", l.Index)
	}
	q := r.last("GET", "/search").Query
	if q.Get("q") != "found" || q.Get("type") != "track,artist,album,playlist" || q.Get("limit") != "10" {
		t.Fatalf("search query %v", q)
	}
	r.quiet()
}

// liked gives the rig an account and two saved songs.
func (r *rig) liked() {
	r.set("GET /me", 200, `{"id":"alice","display_name":"Alice"}`)
	r.set("GET /me/tracks", 200, `{"total":2,"next":null,"items":[
		{"added_at":"x","track":`+mustJSON(item(tid1, "First Like", "X"))+`},
		{"added_at":"x","track":`+mustJSON(item(tid2, "Second Like", "Y"))+`}]}`)
}

func TestLikedSongsComeFirstAndPlay(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.start()
	r.healthy()
	l := r.index()
	if len(l.Index) != 4 || l.Index[0].Kind != protocol.RowLiked || l.Index[0].Name != "Liked Songs" || l.Index[0].Count != 2 {
		t.Fatalf("index: %+v", l.Index)
	}
	for _, row := range l.Index {
		if row.Kind == protocol.RowRecent {
			t.Fatal("a Recent row with nothing played")
		}
	}
	var tr protocol.List
	eventually(t, "the liked songs", func() bool {
		tr = r.src.List(protocol.ListRequest{Kind: protocol.ListTracks, Rev: l.Rev, Item: 0})
		return tr.Status == protocol.ListOK
	})
	if tr.Total != 2 || len(tr.Tracks) != 2 || tr.Tracks[0].Title != "First Like" || tr.Tracks[1].Title != "Second Like" {
		t.Fatalf("tracks: %+v", tr)
	}
	// Spotify answers a read from offset 1 with the rows from there.
	r.set("GET /me/tracks", 200, `{"total":2,"next":null,"items":[
		{"added_at":"x","track":`+mustJSON(item(tid2, "Second Like", "Y"))+`}]}`)
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: 1}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := r.last("GET", "/me/tracks").Query.Get("offset"); got != "1" {
		t.Errorf("the songs were read from offset %q", got)
	}
	body := r.last("PUT", "/me/player/play").Body
	want := `"uris":["spotify:track:` + tid2 + `"]`
	if !strings.Contains(body, want) || !strings.Contains(body, `"position":0`) {
		t.Fatalf("play body %s", body)
	}
	r.quiet()
}

func TestAnUnavailableRowKeepsThePositions(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.set("GET /playlists/"+plID+"/items", 200, `{"total":3,"next":null,"items":[
		{"item":`+mustJSON(item(tid1, "One", "X"))+`},
		{"item":null},
		{"item":`+mustJSON(item(tid2, "Three", "Z"))+`}]}`)
	r.start()
	r.healthy()
	l := r.index()
	var tr protocol.List
	eventually(t, "the songs", func() bool {
		tr = r.src.List(protocol.ListRequest{Kind: protocol.ListTracks, Rev: l.Rev, Item: 0})
		return tr.Status == protocol.ListOK
	})
	if len(tr.Tracks) != 3 || tr.Tracks[1].Title != "Unavailable" || tr.Tracks[2].Title != "Three" {
		t.Fatalf("tracks: %+v", tr.Tracks)
	}
	if id := r.src.List(protocol.ListRequest{Kind: protocol.ListTrackID, Rev: l.Rev, Item: 0, Offset: 1}); id.TrackID != "" {
		t.Errorf("the unavailable row has the id %q", id.TrackID)
	}
	if id := r.src.List(protocol.ListRequest{Kind: protocol.ListTrackID, Rev: l.Rev, Item: 0, Offset: 2}); id.TrackID != tid2 {
		t.Errorf("song 2 has the id %q", id.TrackID)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: 2}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if body := r.last("PUT", "/me/player/play").Body; !strings.Contains(body, `"position":2`) {
		t.Fatalf("play body %s", body)
	}
	r.quiet()
}

func TestLibraryRefreshWithUnchangedDataChangesNothing(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.start()
	r.healthy()
	l1 := r.index()
	rows := slices.Clone(r.feed.lib)
	if len(rows) != 4 || rows[1].CoverKey == "" || rows[1].CoverKey != art.CoverKey(r.api.srv.URL+"/img/pl-small.png") {
		t.Fatalf("rows: %+v", rows)
	}
	for range 400 {
		if r.count("GET", "/me/playlists") >= 2 {
			break
		}
		r.fire()
	}
	if r.count("GET", "/me/playlists") != 2 {
		t.Fatal("the library was not read again")
	}
	if !slices.Equal(rows, r.feed.lib) {
		t.Fatalf("rows changed: %+v", r.feed.lib)
	}
	l2 := r.src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: l1.Rev})
	if l2.Status != protocol.ListOK || l2.Rev != l1.Rev {
		t.Fatalf("the library revision moved: %d -> %d (status %d)", l1.Rev, l2.Rev, l2.Status)
	}
}

func TestSearchAsksSpotifyForAtMostTenRows(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.start()
	r.healthy()
	if err := r.src.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: "ten"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the search request", func() bool { return r.count("GET", "/search") == 1 })
	q := r.last("GET", "/search").Query
	if q.Get("limit") != "10" || q.Get("offset") != "0" {
		t.Fatalf("search query %v", q)
	}
	r.quiet()
}

// recent gives the rig two songs played, one of them twice.
func (r *rig) recent() {
	row := func(it map[string]any) map[string]any { return map[string]any{"track": it, "played_at": "x"} }
	r.set("GET /me/player/recently-played", 200, mustJSON(map[string]any{"items": []any{
		row(item(tid1, "Latest", "X")), row(item(tid2, "Earlier", "Y")), row(item(tid1, "Latest", "X")),
	}}))
}

func TestRecentRowComesFirstAndReadsAndPlays(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.recent()
	r.start()
	r.healthy()
	l := r.index()
	if len(l.Index) != 5 || l.Index[0].Kind != protocol.RowRecent || l.Index[0].Count != 2 || l.Index[1].Kind != protocol.RowLiked {
		t.Fatalf("index: %+v", l.Index)
	}
	var tr protocol.List
	eventually(t, "the recent songs", func() bool {
		tr = r.src.List(protocol.ListRequest{Kind: protocol.ListTracks, Rev: l.Rev, Item: 0})
		return tr.Status == protocol.ListOK
	})
	if tr.Total != 2 || len(tr.Tracks) != 2 || tr.Tracks[0].Title != "Latest" || tr.Tracks[1].Title != "Earlier" {
		t.Fatalf("tracks: %+v", tr)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: 1}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	body := r.last("PUT", "/me/player/play").Body
	if !strings.Contains(body, `"uris":["spotify:track:`+tid2+`"]`) || strings.Contains(body, "context_uri") {
		t.Fatalf("play body %s", body)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 0, Track: protocol.PlayFromTop}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	body = r.last("PUT", "/me/player/play").Body
	if !strings.Contains(body, `"uris":["spotify:track:`+tid1+`","spotify:track:`+tid2+`"]`) {
		t.Fatalf("play body %s", body)
	}
	r.quiet()
}

func TestTheLibraryLoadsWhenRecentIsRefused(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.set("GET /me/player/recently-played", 403, `{"error":{"status":403,"message":"Insufficient client scope"}}`)
	r.start()
	r.healthy()
	l := r.index()
	if len(l.Index) != 3 || l.Index[0].Kind != protocol.RowPlaylist {
		t.Fatalf("index: %+v", l.Index)
	}
	r.quiet()
}

const artID = "4tZwfgrHOc3mvqYlEYSvVi"

func TestSearchOffersArtistsAndTheArtistAskReturnsAlbums(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.set("GET /search", 200, strings.ReplaceAll(`{
		"tracks":{"items":[`+mustJSON(item(tid1, "Found Song", "Singer"))+`]},
		"artists":{"items":[{"id":"`+artID+`","name":"Singer","uri":"spotify:artist:`+artID+`","images":[{"url":"IMGBASE/img/artist.png","width":320}]}]}}`, "IMGBASE", r.api.srv.URL))
	r.set("GET /artists/"+artID+"/albums", 200, strings.ReplaceAll(`{"total":2,"next":null,"items":[
		{"id":"`+alID+`","name":"First LP","uri":"spotify:album:`+alID+`","total_tracks":9,"artists":[{"name":"Singer"}],"images":[{"url":"IMGBASE/img/lp1.png"}]},
		{"id":"`+tid2+`","name":"Second LP","uri":"spotify:album:`+tid2+`","total_tracks":11,"artists":[{"name":"Singer"}],"images":[]}]}`, "IMGBASE", r.api.srv.URL))
	r.set("GET /artists/"+artID+"/albums single", 200, `{"total":2,"next":null,"items":[
		{"id":"`+tid1+`","name":"A Single","uri":"spotify:album:`+tid1+`","artists":[{"name":"Singer"}],"images":[]},
		{"id":"`+alID+`","name":"First LP","uri":"spotify:album:`+alID+`","artists":[{"name":"Singer"}],"images":[]}]}`)
	r.set("GET /artists/"+artID+"/albums compilation", 500, `{}`)
	r.set("GET /artists/"+artID+"/albums appears_on", 200, `{"total":1,"next":null,"items":[
		{"id":"`+tid3+`","name":"Guest Spot","uri":"spotify:album:`+tid3+`","artists":[{"name":"Someone"}],"images":[]}]}`)
	r.start()
	r.healthy()
	searchList := func() protocol.List {
		var l protocol.List
		eventually(r.t, "the results", func() bool {
			l = r.src.List(protocol.ListRequest{Kind: protocol.ListSearch})
			if l.Status == protocol.ListStale {
				l = r.src.List(protocol.ListRequest{Kind: protocol.ListSearch, Rev: l.Rev})
			}
			return l.Status == protocol.ListOK
		})
		return l
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: "singer"}); err != nil {
		t.Fatal(err)
	}
	l := searchList()
	if len(l.Index) != 2 || l.Index[0].Kind != protocol.RowSong || l.Index[1].Kind != protocol.RowArtist || l.Index[1].Name != "Singer" {
		t.Fatalf("results: %+v", l.Index)
	}
	if !strings.Contains(r.last("GET", "/search").Query.Get("type"), "artist") {
		t.Fatal("the search did not ask for artists")
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpArtist, Item: 1}); err != nil {
		t.Fatal(err)
	}
	var al protocol.List
	eventually(t, "the artist's albums", func() bool {
		al = r.src.List(protocol.ListRequest{Kind: protocol.ListSearch})
		if al.Status == protocol.ListStale {
			al = r.src.List(protocol.ListRequest{Kind: protocol.ListSearch, Rev: al.Rev})
		}
		return al.Status == protocol.ListOK && len(al.Index) == 4
	})
	if al.Index[0].Kind != protocol.RowAlbum || al.Index[0].Name != "First LP" || al.Index[0].Sub != "Singer" || al.Index[1].Name != "Second LP" {
		t.Fatalf("albums: %+v", al.Index)
	}
	// A release already listed is not repeated, a group that fails is left out,
	// and an appearance names the release's own artist.
	if al.Index[2].Kind != protocol.RowSingle || al.Index[2].Name != "A Single" {
		t.Fatalf("singles: %+v", al.Index)
	}
	if al.Index[3].Kind != protocol.RowAppearsOn || al.Index[3].Name != "Guest Spot" || al.Index[3].Sub != "Someone" {
		t.Fatalf("appearances: %+v", al.Index)
	}
	if n := r.count("GET", "/artists/"+artID+"/albums"); n != 4 {
		t.Fatalf("%d calls for the artist's releases, want one per group", n)
	}
	q := r.last("GET", "/artists/"+artID+"/albums").Query
	if q.Get("limit") != "10" || q.Get("offset") != "0" {
		t.Fatalf("albums query %v", q)
	}
	eventually(t, "the album cover", func() bool { return r.count("GET", "/img/lp1.png") == 1 })
	r.quiet()
}

func TestABadArtistAddressIsRefusedWithoutARequest(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.start()
	r.healthy()
	for _, uri := range []string{"", "spotify:artist:short", "spotify:album:" + artID, "spotify:artist:" + artID + "/../x", "https://x"} {
		rep, err := r.feed.Ask("artist", map[string]any{"uri": uri}, time.Second)
		if err != nil || rep.Err == nil {
			t.Errorf("uri %q: reply %+v, err %v", uri, rep, err)
		}
	}
	for _, q := range r.api.requests() {
		if strings.HasPrefix(q.Path, "/artists") {
			t.Fatalf("a request went to %s", q.Path)
		}
	}
	r.quiet()
}

func TestThePlaylistsShowWhenTheAlbumsCannotBeRead(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.set("GET /me/albums", 500, "{}")
	r.start()
	r.healthy()
	l := r.index()
	if len(l.Index) != 1 || l.Index[0].Kind != protocol.RowPlaylist || l.Index[0].Name != "Road Trip" {
		t.Fatalf("index: %+v", l.Index)
	}
	if n := r.logged("Spotify library not read"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
}

func TestTheNextPlaylistPageStartsAfterEveryRowSpotifySent(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	// One of the two rows is empty: the next page is still two further on.
	r.set("GET /me/playlists", 200, `{"total":3,"next":"more","items":[
		{"id":"`+plID+`","name":"Road Trip","uri":"spotify:playlist:`+plID+`","items":{"total":12}},null]}`)
	r.start()
	r.healthy()
	eventually(t, "the second page", func() bool {
		for _, q := range r.api.requests() {
			if q.Path == "/me/playlists" && q.Query.Get("offset") == "2" {
				return true
			}
		}
		return false
	})
	for _, q := range r.api.requests() {
		if q.Path == "/me/playlists" && q.Query.Get("offset") == "1" {
			t.Fatal("the next page started one row early")
		}
	}
}
