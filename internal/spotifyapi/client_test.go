package spotifyapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tid1 = "4uLU6hMCjMI75M1A2tKUQC" // 22 characters
	tid2 = "0VjIjW4GlUZAMYd2vXMi3b"
)

type seen struct {
	Method, Path, Auth, Body string
	Query                    url.Values
}

// fakeAPI answers with whatever reply says and records every request.
type fakeAPI struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []seen
	reply func(n int, r *http.Request) (status int, header map[string]string, body string)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, seen{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b), r.URL.Query()})
		n := len(f.reqs)
		f.mu.Unlock()
		status, hdr, body := f.reply(n, r)
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) requests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.reqs...)
}

func (f *fakeAPI) answer(status int, body string) {
	f.reply = func(int, *http.Request) (int, map[string]string, string) { return status, nil, body }
}

// newTestClient returns a client signed in with the access token "tok-1".
func newTestClient(t *testing.T, api *fakeAPI) (*Client, *fakeAccounts, *clock) {
	t.Helper()
	acc := newFakeAccounts(t)
	ts, _, clk := newSource(t, acc, "stored-refresh")
	if err := ts.Adopt(Tokens{Access: "tok-1", Refresh: "stored-refresh", Expires: clk.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ep := acc.endpoints()
	ep.API = api.srv.URL
	return NewClient(ep, ts, clk.now), acc, clk
}

var bg = context.Background()

func TestBearerGoesOnlyToTheAPIHost(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"id":"u","display_name":"Me"}`)
	img := newFakeAPI(t)
	img.answer(200, "PNGDATA")
	c, _, _ := newTestClient(t, api)
	c.imageOK = func(raw string) bool { return strings.HasPrefix(raw, img.srv.URL) }

	if _, err := c.Me(bg); err != nil {
		t.Fatal(err)
	}
	if got := api.requests()[0].Auth; got != "Bearer tok-1" {
		t.Fatalf("API Authorization = %q", got)
	}
	b, err := c.Image(bg, img.srv.URL+"/image/x")
	if err != nil || string(b) != "PNGDATA" {
		t.Fatalf("Image = %q, %v", b, err)
	}
	if got := img.requests()[0].Auth; got != "" {
		t.Fatalf("the image host received Authorization %q", got)
	}
}

func TestAllowedImageURL(t *testing.T) {
	for _, u := range []string{
		"https://i.scdn.co/image/x",
		"https://mosaic.scdn.co/640/x",
		"https://image-cdn-fa.spotifycdn.com/image/x",
	} {
		if !AllowedImageURL(u) {
			t.Errorf("%s refused", u)
		}
	}
	for _, u := range []string{
		"http://i.scdn.co/x",
		"https://i.scdn.co.evil.example/x",
		"https://evil.example/i.scdn.co",
		"https://image-cdn-fa.spotifycdn.com.evil.example/x",
		"https://image-cdn-abc.spotifycdn.com/x",
		"https://api.spotify.com/v1/me",
		"https://image-cdn-FA.spotifycdn.com/x",
		"https://image-cdn-f1.spotifycdn.com/x",
		"https://user@i.scdn.co/x",
		"https://i.scdn.co:8443/x",
		"https://i.scdn.co@evil.example/",
		"https://i.scdn.co./x",
		"https://I.SCDN.CO/x",
		"https://i.scdn.cо/x",
		"https://x@evil.example\\@i.scdn.co/x",
		"",
	} {
		if AllowedImageURL(u) {
			t.Errorf("%s allowed", u)
		}
	}
}

func TestImageHostMustBeAllowed(t *testing.T) {
	img := newFakeAPI(t)
	img.answer(200, "x")
	api := newFakeAPI(t)
	c, _, _ := newTestClient(t, api)
	if _, err := c.Image(bg, img.srv.URL+"/a.png"); err == nil {
		t.Fatal("an image on another host was fetched")
	}
	if n := len(img.requests()); n != 0 {
		t.Fatalf("%d requests reached the refused host", n)
	}
}

func Test401RefreshesAndRetriesOnce(t *testing.T) {
	api := newFakeAPI(t)
	api.reply = func(_ int, r *http.Request) (int, map[string]string, string) {
		if r.Header.Get("Authorization") == "Bearer tok-2" {
			return 200, nil, `{"id":"u"}`
		}
		return 401, nil, `{"error":{"status":401,"message":"The access token expired"}}`
	}
	c, acc, _ := newTestClient(t, api)
	acc.respond(200, `{"access_token":"tok-2","expires_in":3600}`)
	p, err := c.Me(bg)
	if err != nil || p.ID != "u" {
		t.Fatalf("Me = %+v, %v", p, err)
	}
	if n := len(api.requests()); n != 2 {
		t.Fatalf("%d requests, want 2", n)
	}

	// A second 401 is an error, after exactly two requests.
	api2 := newFakeAPI(t)
	api2.answer(401, `{"error":{"status":401}}`)
	c2, acc2, _ := newTestClient(t, api2)
	acc2.respond(200, `{"access_token":"tok-2","expires_in":3600}`)
	if _, err := c2.Me(bg); err == nil || errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if n := len(api2.requests()); n != 2 {
		t.Fatalf("%d requests, want exactly 2", n)
	}
}

func TestSignInNeededPassesThrough(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{}`)
	acc := newFakeAccounts(t)
	ts, _, clk := newSource(t, acc, "")
	ep := acc.endpoints()
	ep.API = api.srv.URL
	c := NewClient(ep, ts, clk.now)
	if _, err := c.Me(bg); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v", err)
	}
	if n := len(api.requests()); n != 0 {
		t.Fatalf("%d requests without a login", n)
	}
}

func Test429StopsEveryCallUntilRetryAfter(t *testing.T) {
	api := newFakeAPI(t)
	api.reply = func(n int, _ *http.Request) (int, map[string]string, string) {
		if n == 1 {
			return 429, map[string]string{"Retry-After": "7"}, ``
		}
		return 200, nil, `{"id":"u"}`
	}
	c, _, clk := newTestClient(t, api)
	if _, err := c.Me(bg); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if got, want := c.Blocked(), t0.Add(7*time.Second); !got.Equal(want) {
		t.Fatalf("Blocked = %v, want %v", got, want)
	}
	clk.advance(6 * time.Second)
	for _, call := range []func() error{
		func() error { _, err := c.Me(bg); return err },
		func() error { return c.Pause(bg, "") },
		func() error { _, err := c.Playback(bg); return err },
	} {
		if err := call(); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v while blocked", err)
		}
	}
	if n := len(api.requests()); n != 1 {
		t.Fatalf("%d requests while blocked, want 1", n)
	}
	clk.advance(time.Second)
	if !c.Blocked().IsZero() {
		t.Fatal("still blocked after the window")
	}
	if _, err := c.Me(bg); err != nil {
		t.Fatalf("err = %v after the window", err)
	}
}

func Test429WithoutRetryAfterStillPauses(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(429, ``)
	c, _, _ := newTestClient(t, api)
	_ = c.Pause(bg, "")
	if c.Blocked().IsZero() {
		t.Fatal("no pause recorded")
	}
}

func TestPlaybackNoContentIsNil(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(204, ``)
	c, _, _ := newTestClient(t, api)
	p, err := c.Playback(bg)
	if err != nil || p != nil {
		t.Fatalf("Playback = %+v, %v", p, err)
	}
}

func TestResponseOverTheCapIsRefused(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"id":"`+strings.Repeat("a", 1<<20)+`"}`)
	c, _, _ := newTestClient(t, api)
	if _, err := c.Me(bg); err == nil {
		t.Fatal("a response over 1 MiB was accepted")
	}

	img := newFakeAPI(t)
	img.answer(200, strings.Repeat("a", 2<<20+1))
	c.imageOK = func(string) bool { return true }
	if _, err := c.Image(bg, img.srv.URL+"/x"); err == nil {
		t.Fatal("an image over 2 MiB was accepted")
	}
	img.answer(200, strings.Repeat("a", 2<<20))
	if b, err := c.Image(bg, img.srv.URL+"/x"); err != nil || len(b) != 2<<20 {
		t.Fatalf("an image of exactly 2 MiB: %d, %v", len(b), err)
	}
}

func TestRedirectIsRefused(t *testing.T) {
	target := newFakeAPI(t)
	target.answer(200, `{"id":"u"}`)
	api := newFakeAPI(t)
	api.reply = func(int, *http.Request) (int, map[string]string, string) {
		return 302, map[string]string{"Location": target.srv.URL + "/me"}, ``
	}
	c, _, _ := newTestClient(t, api)
	_, err := c.Me(bg)
	if err == nil {
		t.Fatal("a redirect was followed")
	}
	if n := len(target.requests()); n != 0 {
		t.Fatalf("%d requests reached the redirect target", n)
	}
	if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "tok-1") {
		t.Fatalf("error leaks: %v", err)
	}

	c.imageOK = func(string) bool { return true }
	if _, err := c.Image(bg, api.srv.URL+"/x"); err == nil {
		t.Fatal("an image redirect was followed")
	}
	if n := len(target.requests()); n != 0 {
		t.Fatalf("%d requests reached the redirect target", n)
	}
}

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
	if r := api.requests()[0]; r.Path != "/me/albums" {
		t.Fatalf("path %s", r.Path)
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

func TestSavedAndSave(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `[true]`)
	c, _, _ := newTestClient(t, api)
	ok, err := c.Saved(bg, tid1)
	if err != nil || !ok {
		t.Fatalf("Saved = %v, %v", ok, err)
	}
	if r := api.requests()[0]; r.Method != "GET" || r.Path != "/me/library/contains" || r.Query.Get("uris") != "spotify:track:"+tid1 {
		t.Fatalf("request %+v", r)
	}
	api.answer(200, `[]`)
	if _, err := c.Saved(bg, tid1); err == nil {
		t.Fatal("empty answer accepted")
	}
	api.answer(200, ``)
	if err := c.Save(bg, tid1, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(bg, tid1, false); err != nil {
		t.Fatal(err)
	}
	rs := api.requests()
	if rs[len(rs)-2].Method != "PUT" || rs[len(rs)-1].Method != "DELETE" || rs[len(rs)-1].Path != "/me/library" ||
		rs[len(rs)-1].Query.Get("uris") != "spotify:track:"+tid1 {
		t.Fatalf("requests %+v", rs)
	}
	if err := c.Save(bg, "bad", true); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestCommandsBuildTheDocumentedRequests(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(204, ``)
	c, _, _ := newTestClient(t, api)
	calls := []struct {
		name   string
		do     func() error
		method string
		path   string
		query  map[string]string
		body   string
	}{
		{"play", func() error { return c.Play(bg, "dev1") }, "PUT", "/me/player/play", map[string]string{"device_id": "dev1"}, ""},
		{"play resumes without device", func() error { return c.Play(bg, "") }, "PUT", "/me/player/play", nil, ""},
		{"track", func() error { return c.PlayTrack(bg, "dev1", tid1, 5000) }, "PUT", "/me/player/play", map[string]string{"device_id": "dev1"},
			`{"position_ms":5000,"uris":["spotify:track:` + tid1 + `"]}`},
		{"context", func() error { return c.PlayContext(bg, "", "spotify:playlist:"+tid2, 3) }, "PUT", "/me/player/play", nil,
			`{"context_uri":"spotify:playlist:` + tid2 + `","offset":{"position":3}}`},
		{"pause", func() error { return c.Pause(bg, "") }, "PUT", "/me/player/pause", nil, ""},
		{"next", func() error { return c.Next(bg, "") }, "POST", "/me/player/next", nil, ""},
		{"previous", func() error { return c.Previous(bg, "") }, "POST", "/me/player/previous", nil, ""},
		{"seek", func() error { return c.Seek(bg, "", 42000) }, "PUT", "/me/player/seek", map[string]string{"position_ms": "42000"}, ""},
		{"shuffle on", func() error { return c.Shuffle(bg, "", true) }, "PUT", "/me/player/shuffle", map[string]string{"state": "true"}, ""},
		{"shuffle off", func() error { return c.Shuffle(bg, "", false) }, "PUT", "/me/player/shuffle", map[string]string{"state": "false"}, ""},
		{"repeat 0", func() error { return c.Repeat(bg, "", 0) }, "PUT", "/me/player/repeat", map[string]string{"state": "off"}, ""},
		{"repeat 1", func() error { return c.Repeat(bg, "", 1) }, "PUT", "/me/player/repeat", map[string]string{"state": "context"}, ""},
		{"repeat 2", func() error { return c.Repeat(bg, "", 2) }, "PUT", "/me/player/repeat", map[string]string{"state": "track"}, ""},
		{"volume", func() error { return c.Volume(bg, "", 55) }, "PUT", "/me/player/volume", map[string]string{"volume_percent": "55"}, ""},
		{"volume clamps", func() error { return c.Volume(bg, "", 500) }, "PUT", "/me/player/volume", map[string]string{"volume_percent": "100"}, ""},
		{"queue", func() error { return c.AddToQueue(bg, "", "spotify:track:"+tid1) }, "POST", "/me/player/queue", map[string]string{"uri": "spotify:track:" + tid1}, ""},
		{"pause on a device", func() error { return c.Pause(bg, "dev1") }, "PUT", "/me/player/pause", map[string]string{"device_id": "dev1"}, ""},
		{"next on a device", func() error { return c.Next(bg, "dev1") }, "POST", "/me/player/next", map[string]string{"device_id": "dev1"}, ""},
		{"previous on a device", func() error { return c.Previous(bg, "dev1") }, "POST", "/me/player/previous", map[string]string{"device_id": "dev1"}, ""},
		{"seek on a device", func() error { return c.Seek(bg, "dev1", 7) }, "PUT", "/me/player/seek", map[string]string{"device_id": "dev1", "position_ms": "7"}, ""},
		{"shuffle on a device", func() error { return c.Shuffle(bg, "dev1", true) }, "PUT", "/me/player/shuffle", map[string]string{"device_id": "dev1", "state": "true"}, ""},
		{"repeat on a device", func() error { return c.Repeat(bg, "dev1", 1) }, "PUT", "/me/player/repeat", map[string]string{"device_id": "dev1", "state": "context"}, ""},
		{"volume on a device", func() error { return c.Volume(bg, "dev1", 9) }, "PUT", "/me/player/volume", map[string]string{"device_id": "dev1", "volume_percent": "9"}, ""},
		{"queue on a device", func() error { return c.AddToQueue(bg, "dev1", "spotify:track:"+tid1) }, "POST", "/me/player/queue", map[string]string{"device_id": "dev1", "uri": "spotify:track:" + tid1}, ""},
		{"tracks", func() error { return c.PlayTracks(bg, "dev1", []string{tid1, tid2}, 1) }, "PUT", "/me/player/play", map[string]string{"device_id": "dev1"},
			`{"offset":{"position":1},"uris":["spotify:track:` + tid1 + `","spotify:track:` + tid2 + `"]}`},
	}
	for i, tc := range calls {
		if err := tc.do(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		r := api.requests()[i]
		if r.Method != tc.method || r.Path != tc.path || r.Body != tc.body || len(r.Query) != len(tc.query) {
			t.Errorf("%s: sent %+v", tc.name, r)
		}
		for k, v := range tc.query {
			if r.Query.Get(k) != v {
				t.Errorf("%s: query %s = %q, want %q", tc.name, k, r.Query.Get(k), v)
			}
		}
	}
}

func TestCommandsRefuseBadArguments(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(204, ``)
	c, _, _ := newTestClient(t, api)
	for name, err := range map[string]error{
		"device":      c.Play(bg, "a&b=c"),
		"track":       c.PlayTrack(bg, "", "short", 0),
		"context":     c.PlayContext(bg, "", "spotify:track:"+tid1, 0),
		"context uri": c.PlayContext(bg, "", "spotify:playlist:../x", 0),
		"repeat":      c.Repeat(bg, "", 3),
		"queue":       c.AddToQueue(bg, "", "spotify:album:"+tid1),
		"queue dev":   c.AddToQueue(bg, "a&b", "spotify:track:"+tid1),
		"pause dev":   c.Pause(bg, "a&b"),
		"seek dev":    c.Seek(bg, "a b", 1),
		"tracks none": c.PlayTracks(bg, "", nil, 0),
		"tracks bad":  c.PlayTracks(bg, "", []string{"short"}, 0),
		"tracks many": c.PlayTracks(bg, "", make([]string, 51), 0),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(api.requests()); n != 0 {
		t.Fatalf("%d requests for invalid arguments", n)
	}
}

func TestErrorsNeverCarryTheTokenOrURL(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{}`)
	c, _, _ := newTestClient(t, api)
	api.srv.Close()
	_, err := c.Me(bg)
	if err == nil {
		t.Fatal("no error from a closed server")
	}
	for _, bad := range []string{"tok-1", "stored-refresh", "http://"} {
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("error %q contains %q", err, bad)
		}
	}
}

func TestRetryAfterIsReadSafely(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"7":                    7 * time.Second,
		" 12 ":                 12 * time.Second,
		"":                     defaultPause,
		"soon":                 defaultPause,
		"-5":                   defaultPause,
		"86401":                maxPause,
		"10000000000":          maxPause,
		"9223372036854775807":  maxPause,
		"99999999999999999999": defaultPause,
	} {
		c := &Client{now: func() time.Time { return base }}
		c.pause(header)
		if got := c.Blocked().Sub(base); got != want {
			t.Errorf("Retry-After %q: paused for %v, want %v", header, got, want)
		}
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
	pg, err := c.ArtistAlbums(bg, tid1, 10)
	if err != nil {
		t.Fatal(err)
	}
	q := api.requests()[0]
	if q.Path != "/artists/"+tid1+"/albums" || q.Query.Get("limit") != "10" || q.Query.Get("offset") != "10" {
		t.Fatalf("request %+v", q)
	}
	if pg.Total != 23 || !pg.HasMore || len(pg.Items) != 1 || pg.Items[0].Name != "Discovery" || pg.Items[0].TotalTracks != 14 {
		t.Fatalf("page = %+v", pg)
	}
	for _, bad := range []string{"", "short", tid1 + "x", "../me/player/play12345", "spotify:artist:" + tid1} {
		if _, err := c.ArtistAlbums(bg, bad, 0); err == nil {
			t.Errorf("artist id %q accepted", bad)
		}
	}
	if n := len(api.requests()); n != 1 {
		t.Fatalf("%d requests, a bad id reached Spotify", n)
	}
}
