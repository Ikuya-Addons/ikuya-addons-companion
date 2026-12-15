package spotifyapi

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSearchLimitIsTen(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"tracks":{"items":[{"id":"`+tid1+`","name":"T","uri":"spotify:track:`+tid1+`","duration_ms":1000,"artists":[{"name":"A"}],"album":{"name":"Al","images":[{"url":"u","width":64,"height":64}]}}],"total":1},
		"albums":{"items":[{"id":"`+tid2+`","name":"Al","uri":"spotify:album:`+tid2+`","total_tracks":9,"artists":[{"name":"A"}],"images":null}]},
		"playlists":{"items":[null,{"id":"`+tid2+`","name":"P","uri":"spotify:playlist:`+tid2+`","images":null,"items":{"total":12}}]}}`)
	c, _, _ := newTestClient(t, api)
	r, err := c.Search(bg, "daft punk", []string{"track", "album", "playlist"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	q := api.requests()[0].Query
	if q.Get("limit") != "10" || q.Get("q") != "daft punk" || q.Get("type") != "track,album,playlist" || q.Get("offset") != "3" {
		t.Fatalf("query = %v", q)
	}
	if len(r.Tracks) != 1 || r.Tracks[0].Album.Images[0].URL != "u" || r.Tracks[0].Artists[0].Name != "A" {
		t.Fatalf("tracks = %+v", r.Tracks)
	}
	if len(r.Albums) != 1 || r.Albums[0].TotalTracks != 9 || r.Albums[0].Images != nil {
		t.Fatalf("albums = %+v", r.Albums)
	}
	if len(r.Playlists) != 1 || r.Playlists[0].TrackCount != 12 || r.Playlists[0].Name != "P" {
		t.Fatalf("playlists (null skipped) = %+v", r.Playlists)
	}
	if _, err := c.Search(bg, "x", []string{"show"}, 0); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if _, err := c.Search(bg, " ", []string{"track"}, 0); err == nil {
		t.Fatal("empty query accepted")
	}
}

func TestNoPlayerErrors(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   error
	}{
		{404, `{"error":{"status":404,"message":"Player command failed: No active device found","reason":"NO_ACTIVE_DEVICE"}}`, ErrNoDevice},
		{403, `{"error":{"status":403,"message":"Player command failed: Premium required","reason":"PREMIUM_REQUIRED"}}`, ErrPremium},
	}
	for _, tc := range cases {
		api := newFakeAPI(t)
		api.answer(tc.status, tc.body)
		c, _, _ := newTestClient(t, api)
		if err := c.Pause(bg, ""); !errors.Is(err, tc.want) {
			t.Errorf("status %d: err = %v, want %v", tc.status, err, tc.want)
		}
	}
	api := newFakeAPI(t)
	api.answer(500, `{"error":{"status":500,"message":"secret-body-text"}}`)
	c, _, _ := newTestClient(t, api)
	err := c.Pause(bg, "")
	if err == nil || strings.Contains(err.Error(), "secret-body-text") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlaybackDecodes(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"device":{"id":"d1","is_active":true,"name":"PC","type":"Computer","volume_percent":40,"supports_volume":true},
		"shuffle_state":true,"repeat_state":"context","progress_ms":1234,"is_playing":true,"currently_playing_type":"track",
		"context":{"uri":"spotify:playlist:`+tid2+`","type":"playlist"},
		"item":{"id":"`+tid1+`","name":"Song","uri":"spotify:track:`+tid1+`","duration_ms":200000,"is_local":false,"artists":[{"name":"A"},{"name":"B"}],"album":{"name":"Al","images":[{"url":"https://i.scdn.co/image/x","width":640,"height":640}]}}}`)
	c, _, _ := newTestClient(t, api)
	p, err := c.Playback(bg)
	if err != nil || p == nil {
		t.Fatalf("%v %v", p, err)
	}
	if p.Device.ID != "d1" || !p.Device.IsActive || p.Device.VolumePercent != 40 || !p.ShuffleState ||
		p.RepeatState != "context" || p.ProgressMs != 1234 || !p.IsPlaying || p.CurrentlyPlayingType != "track" ||
		p.Context == nil || p.Context.Type != "playlist" || p.Item == nil || p.Item.DurationMs != 200000 ||
		len(p.Item.Artists) != 2 || p.Item.Album.Images[0].Width != 640 {
		t.Fatalf("decoded %+v", p)
	}
	if r := api.requests()[0]; r.Method != "GET" || r.Path != "/me/player" {
		t.Fatalf("request %+v", r)
	}

	api.answer(200, `{"device":{"id":"d1"},"is_playing":false,"currently_playing_type":"ad","context":null,"item":null}`)
	p, err = c.Playback(bg)
	if err != nil || p == nil || p.Item != nil || p.Context != nil {
		t.Fatalf("null item/context: %+v, %v", p, err)
	}
}

func TestQueueDecodes(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"currently_playing":null,"queue":[{"id":"`+tid1+`","name":"Q1","uri":"spotify:track:`+tid1+`","duration_ms":5}]}`)
	c, _, _ := newTestClient(t, api)
	q, err := c.Queue(bg)
	if err != nil || q.CurrentlyPlaying != nil || len(q.Queue) != 1 || q.Queue[0].Name != "Q1" {
		t.Fatalf("%+v, %v", q, err)
	}
	if r := api.requests()[0]; r.Path != "/me/player/queue" {
		t.Fatalf("path %s", r.Path)
	}
}

func TestDevicesAndMeDecode(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"devices":[{"id":"abc","is_active":false,"is_private_session":false,"is_restricted":false,"name":"Host","supports_volume":true,"type":"Computer","volume_percent":null}]}`)
	c, _, _ := newTestClient(t, api)
	d, err := c.Devices(bg)
	if err != nil || len(d) != 1 || d[0].Name != "Host" || d[0].Type != "Computer" || !d[0].SupportsVolume {
		t.Fatalf("%+v, %v", d, err)
	}
	api.answer(200, `{"display_name":"Name","id":"uid","images":[],"uri":"spotify:user:uid"}`)
	p, err := c.Me(bg)
	if err != nil || p.DisplayName != "Name" || p.ID != "uid" {
		t.Fatalf("%+v, %v", p, err)
	}
}

func TestPlaylistsDecode(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"href":"h","limit":50,"next":"https://api.spotify.com/v1/me/playlists?offset=50","offset":0,"previous":null,"total":61,
		"items":[{"id":"`+tid1+`","name":"Mix","description":"","collaborative":false,"public":false,"snapshot_id":"s","uri":"spotify:playlist:`+tid1+`","images":null,"owner":{"id":"o"},"items":{"href":"x","total":7}}]}`)
	c, _, _ := newTestClient(t, api)
	pg, err := c.Playlists(bg, 0)
	if err != nil || pg.Total != 61 || !pg.HasMore || len(pg.Items) != 1 {
		t.Fatalf("%+v, %v", pg, err)
	}
	if p := pg.Items[0]; p.TrackCount != 7 || p.Images != nil || p.URI != "spotify:playlist:"+tid1 {
		t.Fatalf("%+v", p)
	}
	if q := api.requests()[0].Query; q.Get("limit") != "50" || q.Get("offset") != "0" {
		t.Fatalf("query %v", q)
	}
}

func TestPlaylistItemsDecode(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"total":2,"next":null,"items":[
		{"added_at":"x","is_local":false,"item":{"id":"`+tid1+`","name":"T","uri":"spotify:track:`+tid1+`","duration_ms":9,"is_local":false,"is_playable":true,"type":"track","artists":[{"name":"A","id":"1"}],"album":{"name":"Al","id":"2","images":[]}}},
		{"added_at":"x","item":null}]}`)
	c, _, _ := newTestClient(t, api)
	pg, err := c.PlaylistItems(bg, tid2, 100)
	if err != nil || pg.Total != 2 || pg.HasMore || len(pg.Items) != 2 || pg.Items[0].Name != "T" ||
		pg.Items[0].Placeholder || !pg.Items[1].Placeholder || pg.Items[1].ID != "" {
		t.Fatalf("%+v, %v", pg, err)
	}
	if r := api.requests()[0]; r.Path != "/playlists/"+tid2+"/items" || r.Query.Get("offset") != "100" {
		t.Fatalf("request %+v", r)
	}
	if _, err := c.PlaylistItems(bg, "../me", 0); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestAlbumsDecode(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"total":1,"next":null,"items":[{"added_at":"x","album":{"id":"`+tid1+`","name":"Al","uri":"spotify:album:`+tid1+`","total_tracks":10,"artists":[{"name":"A"}],"images":[{"url":"u","width":1,"height":1}],"tracks":{"items":[],"total":10,"next":null}}}]}`)
	c, _, _ := newTestClient(t, api)
	pg, err := c.Albums(bg, 0)
	if err != nil || len(pg.Items) != 1 || pg.Items[0].TotalTracks != 10 || pg.Items[0].Artists[0].Name != "A" {
		t.Fatalf("%+v, %v", pg, err)
	}
	// Albums carry their track lists: a small page with the country lists left
	// out keeps the answer well under the size limit.
	if r := api.requests()[0]; r.Path != "/me/albums" || r.Query.Get("limit") != "20" || r.Query.Get("market") != "from_token" {
		t.Fatalf("request %+v", r)
	}
	if pg.Rows != 1 {
		t.Fatalf("rows %d", pg.Rows)
	}
}

func TestAlbumTracksDecode(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"total":1,"next":"n","items":[{"id":"`+tid1+`","name":"T","uri":"spotify:track:`+tid1+`","duration_ms":3,"is_local":false,"track_number":1,"artists":[{"name":"A"}]}]}`)
	c, _, _ := newTestClient(t, api)
	pg, err := c.AlbumTracks(bg, tid2, 0)
	if err != nil || !pg.HasMore || len(pg.Items) != 1 || pg.Items[0].DurationMs != 3 {
		t.Fatalf("%+v, %v", pg, err)
	}
	if r := api.requests()[0]; r.Path != "/albums/"+tid2+"/tracks" {
		t.Fatalf("path %s", r.Path)
	}
}

func TestSavedTracksDecode(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"total":120,"next":"https://api.spotify.com/x","items":[
		{"added_at":"x","track":{"id":"`+tid1+`","name":"Liked","uri":"spotify:track:`+tid1+`","duration_ms":9,"artists":[{"name":"A"}]}},
		{"added_at":"x","track":null}]}`)
	c, _, _ := newTestClient(t, api)
	pg, err := c.SavedTracks(bg, 50)
	if err != nil || pg.Total != 120 || !pg.HasMore || len(pg.Items) != 2 || pg.Items[0].Name != "Liked" || !pg.Items[1].Placeholder {
		t.Fatalf("%+v, %v", pg, err)
	}
	if r := api.requests()[0]; r.Method != "GET" || r.Path != "/me/tracks" || r.Query.Get("limit") != "50" || r.Query.Get("offset") != "50" {
		t.Fatalf("request %+v", r)
	}
}

func TestRecentlyPlayedKeepsEachTrackOnceInOrder(t *testing.T) {
	api := newFakeAPI(t)
	row := func(id, name string) string {
		return `{"track":{"id":"` + id + `","name":"` + name + `","uri":"spotify:track:` + id + `","duration_ms":1000,"artists":[{"name":"A"}]},"played_at":"x","context":null}`
	}
	api.answer(200, `{"items":[`+row(tid1, "One")+`,`+row(tid2, "Two")+`,`+row(tid1, "One again")+`,{"track":null}]}`)
	c, _, _ := newTestClient(t, api)
	tracks, err := c.RecentlyPlayed(bg)
	if err != nil {
		t.Fatal(err)
	}
	q := api.requests()[0]
	if q.Method != "GET" || q.Path != "/me/player/recently-played" || q.Query.Get("limit") != "50" {
		t.Fatalf("request %+v", q)
	}
	if len(tracks) != 2 || tracks[0].Name != "One" || tracks[1].Name != "Two" {
		t.Fatalf("tracks = %+v", tracks)
	}
}

func TestScopesIncludeRecentlyPlayed(t *testing.T) {
	if !slices.Contains(Scopes, "user-read-recently-played") {
		t.Fatalf("scopes = %v", Scopes)
	}
}

func TestSearchDecodesArtists(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"artists":{"items":[null,{"id":"`+tid1+`","name":"Daft Punk","uri":"spotify:artist:`+tid1+`","images":[{"url":"u","width":64,"height":64}]}]}}`)
	c, _, _ := newTestClient(t, api)
	r, err := c.Search(bg, "daft", []string{"artist"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := api.requests()[0].Query.Get("type"); got != "artist" {
		t.Fatalf("type = %q", got)
	}
	if len(r.Artists) != 1 || r.Artists[0].Name != "Daft Punk" || r.Artists[0].URI != "spotify:artist:"+tid1 || r.Artists[0].Images[0].URL != "u" {
		t.Fatalf("artists = %+v", r.Artists)
	}
}

func TestArtistAlbums(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"total":23,"next":"https://api.spotify.com/x","items":[null,{"id":"`+tid2+`","name":"Discovery","uri":"spotify:album:`+tid2+`","total_tracks":14,"artists":[{"name":"Daft Punk"}],"images":[{"url":"u"}]}]}`)
	c, _, _ := newTestClient(t, api)
	pg, err := c.ArtistAlbums(bg, tid1, GroupSingle, 10)
	if err != nil {
		t.Fatal(err)
	}
	q := api.requests()[0]
	if q.Path != "/artists/"+tid1+"/albums" || q.Query.Get("limit") != "10" || q.Query.Get("offset") != "10" || q.Query.Get("include_groups") != "single" {
		t.Fatalf("request %+v", q)
	}
	if pg.Total != 23 || !pg.HasMore || len(pg.Items) != 1 || pg.Items[0].Name != "Discovery" || pg.Items[0].TotalTracks != 14 {
		t.Fatalf("page = %+v", pg)
	}
	for _, bad := range []string{"", "short", tid1 + "x", "../me/player/play12345", "spotify:artist:" + tid1} {
		if _, err := c.ArtistAlbums(bg, bad, GroupAlbum, 0); err == nil {
			t.Errorf("artist id %q accepted", bad)
		}
	}
	for _, bad := range []string{"", "album,single", "ALBUM", "x&market=US"} {
		if _, err := c.ArtistAlbums(bg, tid1, bad, 0); err == nil {
			t.Errorf("release group %q accepted", bad)
		}
	}
	if n := len(api.requests()); n != 1 {
		t.Fatalf("%d requests, a bad id reached Spotify", n)
	}
}
