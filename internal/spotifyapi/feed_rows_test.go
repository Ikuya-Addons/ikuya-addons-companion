package spotifyapi

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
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

// songOn is a song of an album whose pictures are the given addresses.
func songOn(id, title string, pics ...string) map[string]any {
	it := item(id, title, "X")
	imgs := []map[string]any{}
	for _, p := range pics {
		imgs = append(imgs, map[string]any{"url": p})
	}
	it["album"] = map[string]any{"name": "Album", "images": imgs}
	return it
}

// sized is a picture address with its width in pixels.
type sized struct {
	url   string
	width int
}

// songSized is a song of an album whose pictures are given with their sizes.
func songSized(id, title string, pics ...sized) map[string]any {
	it := item(id, title, "X")
	imgs := []map[string]any{}
	for _, p := range pics {
		imgs = append(imgs, map[string]any{"url": p.url, "width": p.width, "height": p.width})
	}
	it["album"] = map[string]any{"name": "Album", "images": imgs}
	return it
}

// webCalls counts the requests the fake server saw that are not picture downloads.
func (r *rig) webCalls() int {
	n := 0
	for _, q := range r.api.requests() {
		if !strings.HasPrefix(q.Path, "/img/") {
			n++
		}
	}
	return n
}

// playlistOf gives the rig's playlist the songs, one entry per row ("null" for
// a row Spotify counts but has no song for), with IMGBASE read as the image host.
func (r *rig) playlistOf(rows ...string) {
	items := make([]string, len(rows))
	for i, row := range rows {
		items[i] = `{"item":` + row + `}`
	}
	body := `{"total":` + strconv.Itoa(len(rows)) + `,"next":null,"items":[` + strings.Join(items, ",") + `]}`
	r.set("GET /playlists/"+plID+"/items", 200, strings.ReplaceAll(body, "IMGBASE", r.api.srv.URL))
}

// askTracksOf asks for the first page of the songs of a list and returns its rows.
func (r *rig) askTracksOf(uri string) []spicetify.TrackRow {
	r.t.Helper()
	rep, err := r.feed.Ask("tracks", map[string]any{"uri": uri, "offset": 0}, time.Second)
	if err != nil || rep.Err != nil || rep.Tracks == nil {
		r.t.Fatalf("tracks of %s: %+v, %v", uri, rep, err)
	}
	return rep.Tracks.Rows
}

func TestTracksCarryTheAlbumPictureIdentity(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.playlistOf(
		mustJSON(songOn(tid1, "One", "IMGBASE/img/alb1.png")),
		mustJSON(songOn(tid2, "Two", "IMGBASE/img/alb1.png")),
		mustJSON(songOn(tid3, "Bare")),
		"null",
	)
	r.start()
	r.healthy()
	before := r.webCalls()
	rows := r.askTracksOf("spotify:playlist:" + plID)
	if len(rows) != 4 {
		t.Fatalf("rows: %+v", rows)
	}
	if n := r.webCalls() - before; n != 1 {
		t.Errorf("listing the songs made %d Web API requests, want the one for the list", n)
	}
	want := art.CoverKey(r.api.srv.URL + "/img/alb1.png")
	if len(want) != 12 || rows[0].CoverKey != want || rows[1].CoverKey != want {
		t.Errorf("rows of one album: %q and %q, want %q", rows[0].CoverKey, rows[1].CoverKey, want)
	}
	if rows[2].CoverKey != "" {
		t.Errorf("a song whose album has no picture has the key %q", rows[2].CoverKey)
	}
	if rows[3].TrackID != "" || rows[3].CoverKey != "" {
		t.Errorf("the placeholder row: %+v", rows[3])
	}
}

func TestLikedSongsCarryTheAlbumPictureIdentity(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.liked()
	r.set("GET /me/tracks", 200, strings.ReplaceAll(`{"total":2,"next":null,"items":[
		{"added_at":"x","track":`+mustJSON(songOn(tid1, "First Like", "IMGBASE/img/alb1.png"))+`},
		{"added_at":"x","track":`+mustJSON(songOn(tid2, "Second Like"))+`}]}`, "IMGBASE", r.api.srv.URL))
	r.start()
	r.healthy()
	r.index()
	rows := r.askTracksOf("spotify:user:alice:collection")
	if len(rows) != 2 || rows[0].CoverKey != art.CoverKey(r.api.srv.URL+"/img/alb1.png") || rows[1].CoverKey != "" {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestTwoSizesOfOneImageGiveOneKeyByIdentityAlone(t *testing.T) {
	const tail = "0123456789abcdef01234567"
	host := "https://i.scdn.co/image/"
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.playlistOf(
		mustJSON(songOn(tid1, "Large", host+"ab67616d0000b273"+tail)),
		mustJSON(songOn(tid2, "Medium", host+"ab67616d00001e02"+tail)),
		mustJSON(songOn(tid3, "Small", host+"ab67616d00004851"+tail)),
	)
	r.start()
	r.healthy()
	rows := r.askTracksOf("spotify:playlist:" + plID)
	if len(rows) != 3 || rows[0].CoverKey == "" || rows[0].CoverKey != rows[1].CoverKey {
		t.Fatalf("the 640 and 300 pixel copies: %+v", rows)
	}
	if rows[2].CoverKey == "" || rows[2].CoverKey == rows[0].CoverKey {
		t.Errorf("the 64 pixel copy shares the key %q", rows[2].CoverKey)
	}
}

func TestAskCoverForASongUsesItsAlbumPicture(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.library()
	r.playlistOf(
		mustJSON(songOn(tid1, "One", "IMGBASE/img/alb1.png")),
		mustJSON(songOn(tid2, "Elsewhere", "https://pictures.example.invalid/alb2.png")),
		mustJSON(songOn(tid3, "Bare")),
	)
	r.start()
	r.healthy()
	r.askTracksOf("spotify:playlist:" + plID)
	before := r.webCalls()
	defer func() {
		if n := r.webCalls() - before; n != 0 {
			t.Errorf("asking for covers made %d Web API requests", n)
		}
	}()
	for i := 1; i <= 2; i++ {
		rep, err := r.feed.Ask("cover", map[string]any{"uri": "spotify:track:" + tid1}, time.Second)
		if err != nil || rep.Err != nil || len(rep.Image) == 0 {
			t.Fatalf("cover ask %d: %+v, %v", i, rep, err)
		}
		if n := r.count("GET", "/img/alb1.png"); n != i {
			t.Fatalf("after ask %d the picture was fetched %d times", i, n)
		}
	}
	// A song that was never listed (or has been forgotten), and one whose album
	// has no picture, are told apart from a list that has none: the companion
	// reads the page again for the first.
	for _, id := range []string{tid3, "0000000000000000000000"} {
		rep, _ := r.feed.Ask("cover", map[string]any{"uri": "spotify:track:" + id}, time.Second)
		if !errors.Is(rep.Err, spicetify.ErrUnknownSong) {
			t.Errorf("cover of %s: %+v", id, rep)
		}
	}
	if rep, _ := r.feed.Ask("cover", map[string]any{"uri": "spotify:album:" + tid3}, time.Second); rep.Err == nil || errors.Is(rep.Err, spicetify.ErrUnknownSong) || !strings.Contains(rep.Err.Error(), "no picture is known") {
		t.Errorf("cover of an album nobody knows: %+v", rep)
	}
	// A picture on a host that is not allowed is still refused.
	rep, _ := r.feed.Ask("cover", map[string]any{"uri": "spotify:track:" + tid2}, time.Second)
	if rep.Err == nil || !strings.Contains(rep.Err.Error(), "not an allowed image host") || len(rep.Image) != 0 {
		t.Errorf("cover from a host outside the list: %+v", rep)
	}
}

func TestSongImagesAreBounded(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.start()
	r.healthy()
	uri := func(i int) string { return fmt.Sprintf("spotify:track:%022d", i) }
	pic := func(i int) songPic { return songPic{uri(i), fmt.Sprintf("%s/img/%d.png", r.api.srv.URL, i)} }
	var many []songPic
	for i := range maxKnownSongs + 30 {
		many = append(many, pic(i))
	}
	r.feed.rememberSongImages(many)
	// A song met again is not stored twice and counts as new: with one more
	// song listed after it, the next oldest goes and it stays.
	r.feed.rememberSongImages([]songPic{pic(30)})
	r.feed.rememberSongImages([]songPic{pic(maxKnownSongs + 30)})
	r.feed.mu.Lock()
	n, order := len(r.feed.songImages), len(r.feed.songOrder)
	_, oldest := r.feed.songImages[uri(0)]
	_, next := r.feed.songImages[uri(31)]
	_, renewed := r.feed.songImages[uri(30)]
	_, newest := r.feed.songImages[uri(maxKnownSongs+30)]
	r.feed.mu.Unlock()
	if n != maxKnownSongs || order != maxKnownSongs || oldest || next || !renewed || !newest {
		t.Fatalf("known songs: %d (order %d), oldest kept %v, next oldest kept %v, renewed kept %v, newest kept %v", n, order, oldest, next, renewed, newest)
	}
}

func TestASongFetchesTheSizeItsAlbumCoverFetches(t *testing.T) {
	big, mid, small := "IMGBASE/img/big.png", "IMGBASE/img/mid.png", "IMGBASE/img/small.png"
	copies := []sized{{big, 640}, {mid, 300}, {small, 64}}
	r := newRig(t, rigOpts{follow: FollowAny})
	albumImgs := []map[string]any{}
	for _, c := range copies {
		albumImgs = append(albumImgs, map[string]any{"url": c.url, "width": c.width, "height": c.width})
	}
	r.set("GET /me/albums", 200, strings.ReplaceAll(`{"total":1,"next":null,"items":[
		{"album":{"id":"`+alID+`","name":"LP","uri":"spotify:album:`+alID+`","artists":[{"name":"Band"}],"images":`+mustJSON(albumImgs)+`}}]}`, "IMGBASE", r.api.srv.URL))
	r.playlistOf(mustJSON(songSized(tid1, "One", copies...)))
	r.start()
	r.healthy()
	l := r.index()
	// The library's own cover of the album is fetched once, at the middle size.
	eventually(t, "the album cover", func() bool { return r.count("GET", "/img/mid.png") == 1 })
	var album spicetify.Row
	for _, row := range slices.Clone(r.feed.lib) {
		if row.URI == "spotify:album:"+alID {
			album = row
		}
	}
	rows := r.askTracksOf("spotify:playlist:" + plID)
	if len(l.Index) != 1 || album.CoverKey == "" || len(rows) != 1 || rows[0].CoverKey != album.CoverKey {
		t.Fatalf("album row %+v, song rows %+v", album, rows)
	}
	if rep, _ := r.feed.Ask("cover", map[string]any{"uri": "spotify:track:" + tid1}, time.Second); rep.Err != nil || len(rep.Image) == 0 {
		t.Fatalf("cover of the song: %+v", rep)
	}
	if r.count("GET", "/img/mid.png") != 2 || r.count("GET", "/img/big.png") != 0 || r.count("GET", "/img/small.png") != 0 {
		t.Fatalf("fetched: mid %d, big %d, small %d", r.count("GET", "/img/mid.png"), r.count("GET", "/img/big.png"), r.count("GET", "/img/small.png"))
	}
}
