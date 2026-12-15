package spotifyapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/art"
	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
	"github.com/wowify/wowify/companion/internal/spicetify"
)

const (
	hostName = "mypc"
	plID     = "37i9dQZF1DXcBWIGoYBM5M"
	alID     = "1ATL5GLyefJaxhQzSPVrLX"
)

// fakeTimers stands in for the feed's timer: each wait is handed to the test,
// which advances the fake clock and fires it.
type fakeTimers struct{ waits chan wait }

type wait struct {
	d  time.Duration
	ch chan time.Time
}

func (f *fakeTimers) after(d time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time, 1)
	f.waits <- wait{d, ch}
	return ch, func() {}
}

type route struct {
	status int
	header map[string]string
	body   string
}

type recLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *recLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

type rig struct {
	t      *testing.T
	api    *fakeAPI
	client *Client
	clk    *clock
	src    *spicetify.Source
	feed   *Feed
	tm     *fakeTimers
	cur    wait
	linked atomic.Bool
	follow atomic.Int32
	logs   *recLog

	mu     sync.Mutex
	routes map[string]route
}

type rigOpts struct {
	signedOut bool
	follow    Follow
}

func newRig(t *testing.T, o rigOpts) *rig {
	t.Helper()
	r := &rig{t: t, tm: &fakeTimers{waits: make(chan wait, 4096)}, routes: map[string]route{}, logs: &recLog{}}
	r.linked.Store(true)
	r.follow.Store(int32(o.follow))
	r.api = newFakeAPI(t)
	r.api.reply = r.handle
	if o.signedOut {
		acc := newFakeAccounts(t)
		ts, _, clk := newSource(t, acc, "")
		ep := acc.endpoints()
		ep.API = r.api.srv.URL
		r.client, r.clk = NewClient(ep, ts, clk.now), clk
	} else {
		r.client, _, r.clk = newTestClient(t, r.api)
	}
	r.client.imageOK = func(u string) bool { return strings.HasPrefix(u, r.api.srv.URL+"/img/") }
	r.src = spicetify.NewSource(r.clk.now, r.logs.logf)
	t.Cleanup(func() { _ = r.src.Close() })
	t.Cleanup(func() {
		r.logs.mu.Lock()
		defer r.logs.mu.Unlock()
		for _, l := range r.logs.lines {
			if strings.Contains(l, "tok-1") || strings.Contains(l, "stored-refresh") {
				t.Errorf("a log line carries a secret: %q", l)
			}
		}
	})
	return r
}

func (r *rig) start() {
	r.t.Helper()
	r.feed = startFeed(FeedOptions{
		Client: r.client, Source: r.src, Hostname: hostName, Now: r.clk.now, Logf: r.logs.logf,
		Follow: func() Follow { return Follow(r.follow.Load()) },
		Linked: r.linked.Load,
	}, r.tm.after)
	r.t.Cleanup(r.feed.Close)
	r.next()
}

func (r *rig) set(key string, status int, body string) {
	r.setRoute(key, route{status: status, body: body})
}

func (r *rig) setRoute(key string, rt route) {
	r.mu.Lock()
	r.routes[key] = rt
	r.mu.Unlock()
}

func (r *rig) handle(_ int, req *http.Request) (int, map[string]string, string) {
	if strings.HasPrefix(req.URL.Path, "/img/") {
		return 200, nil, pngBytes()
	}
	key := req.Method + " " + req.URL.Path
	r.mu.Lock()
	rt, ok := r.routes[key]
	r.mu.Unlock()
	if ok {
		return rt.status, rt.header, rt.body
	}
	switch key {
	case "GET /me/playlists", "GET /me/albums":
		return 200, nil, `{"items":[],"total":0,"next":null}`
	case "GET /me/player/queue":
		return 200, nil, `{"queue":[]}`
	case "GET /me/player/devices":
		return 200, nil, `{"devices":[]}`
	case "GET /me/library/contains":
		return 200, nil, `[false]`
	case "GET /search":
		return 200, nil, `{}`
	}
	return 204, nil, ""
}

func pngBytes() string {
	m := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			m.Set(x, y, color.RGBA{R: 200, G: byte(x * 30), B: 50, A: 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, m)
	return b.String()
}

// next waits for the feed to arrive at its next wait.
func (r *rig) next() {
	r.t.Helper()
	select {
	case w := <-r.tm.waits:
		r.cur = w
	case <-time.After(5 * time.Second):
		r.t.Fatal("the feed did not come to rest")
	}
}

// quiet takes waits until none comes for a moment, for a wake-up whose number
// of rounds is not fixed.
func (r *rig) quiet() {
	r.t.Helper()
	for {
		select {
		case w := <-r.tm.waits:
			r.cur = w
		case <-time.After(30 * time.Millisecond):
			return
		}
	}
}

// fire lets the pending wait pass in fake time, and waits for the next.
func (r *rig) fire() {
	r.t.Helper()
	r.clk.advance(r.cur.d)
	r.cur.ch <- r.clk.now()
	r.next()
}

// untilRead fires waits until the feed has read the playback once more.
func (r *rig) untilRead() {
	r.t.Helper()
	n := r.count("GET", "/me/player")
	for range 20 {
		r.fire()
		if r.count("GET", "/me/player") > n {
			return
		}
	}
	r.t.Fatal("the feed did not read the playback")
}

// gap is the fake time between two consecutive reads of the playback.
func (r *rig) gap() time.Duration {
	r.t.Helper()
	r.untilRead()
	t0 := r.clk.now()
	r.untilRead()
	return r.clk.now().Sub(t0)
}

func (r *rig) count(method, path string) int {
	n := 0
	for _, q := range r.api.requests() {
		if q.Method == method && q.Path == path {
			n++
		}
	}
	return n
}

func (r *rig) last(method, path string) seen {
	r.t.Helper()
	rs := r.api.requests()
	for _, q := range slices.Backward(rs) {
		if q.Method == method && q.Path == path {
			return q
		}
	}
	r.t.Fatalf("no %s %s request", method, path)
	return seen{}
}

// healthy fires waits until the feed is healthy.
func (r *rig) healthy() {
	r.t.Helper()
	for range 5 {
		if r.feed.Healthy() {
			return
		}
		r.fire()
	}
	if !r.feed.Healthy() {
		r.t.Fatal("the feed did not become healthy")
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func pcDevice(active bool, volume bool) string {
	return fmt.Sprintf(`{"id":"dev-pc","is_active":%v,"name":"MyPC","type":"Computer","volume_percent":40,"supports_volume":%v}`, active, volume)
}

func item(id, title string, artists ...string) map[string]any {
	as := []map[string]string{}
	for _, a := range artists {
		as = append(as, map[string]string{"name": a})
	}
	return map[string]any{
		"id": id, "name": title, "uri": "spotify:track:" + id, "duration_ms": 200000, "is_local": false,
		"artists": as,
		"album": map[string]any{"name": "Album", "images": []map[string]any{
			{"url": "IMGBASE/img/" + id + "-big.png", "width": 640, "height": 640},
			{"url": "IMGBASE/img/" + id + "-small.png", "width": 64, "height": 64},
		}},
	}
}

// playback is the body of a playback state.
func (r *rig) playback(device string, playing bool, it map[string]any, typ string) string {
	pb := map[string]any{
		"device": json.RawMessage(device), "shuffle_state": true, "repeat_state": "context",
		"progress_ms": 12000, "is_playing": playing, "currently_playing_type": typ, "item": it,
	}
	b, err := json.Marshal(pb)
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "IMGBASE", r.api.srv.URL)
}

func (r *rig) play(it map[string]any) {
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), true, it, "track"))
}

func TestPickDevice(t *testing.T) {
	pc := Device{ID: "pc", Name: "MyPC", Type: "Computer"}
	active := Device{ID: "phone", Name: "Phone", Type: "Smartphone", IsActive: true}
	namesake := Device{ID: "speaker", Name: "mypc", Type: "Speaker"}
	cases := []struct {
		name   string
		devs   []Device
		follow Follow
		want   string
		ok     bool
	}{
		{"PC mode picks the computer by name, in any case", []Device{active, pc}, FollowPC, "pc", true},
		{"PC mode picks an idle computer too", []Device{pc, active}, FollowPC, "pc", true},
		{"PC mode: no computer of that name", []Device{active, {ID: "x", Name: "Other", Type: "Computer"}}, FollowPC, "", false},
		{"PC mode: a speaker of that name is not this PC", []Device{namesake}, FollowPC, "", false},
		{"PC mode: no devices", nil, FollowPC, "", false},
		{"any mode picks the active device", []Device{pc, active}, FollowAny, "phone", true},
		{"any mode: nothing active", []Device{pc}, FollowAny, "", false},
	}
	for _, c := range cases {
		id, ok := pickDevice(c.devs, c.follow, "mypc")
		if id != c.want || ok != c.ok {
			t.Errorf("%s: got %q, %v", c.name, id, ok)
		}
	}
}

func TestNoRequestsWhileNotLinked(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.linked.Store(false)
	r.start()
	for range 600 { // ten minutes
		r.fire()
	}
	if n := len(r.api.requests()); n != 0 {
		t.Fatalf("%d requests while the game was not linked", n)
	}
	r.feed.Nudge()
	r.quiet()
	if n := len(r.api.requests()); n != 0 {
		t.Fatalf("a nudge made %d requests while not linked", n)
	}
	r.linked.Store(true)
	r.fire()
	if r.count("GET", "/me/player") != 1 {
		t.Fatal("no read once the game linked")
	}
}

func TestStateIsPushed(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "A Song", "First", "Second", "Third"))
	r.set("GET /me/library/contains", 200, `[true]`)
	r.start()
	if r.src.Connected() {
		t.Fatal("attached before two good reads")
	}
	r.healthy()
	if !r.src.Connected() {
		t.Fatal("not attached once healthy")
	}
	st := r.src.State(r.clk.now())
	if st.Title != "A Song" || st.Artist != "First" || st.CoArtists != "Second, Third" || st.Album != "Album" {
		t.Errorf("text: %+v", st)
	}
	if st.DurationMs != 200000 || st.PositionMs != 12000 || !st.Playing {
		t.Errorf("timing: %+v", st)
	}
	if st.TrackID != tid1 || !st.Liked || !st.CanLike {
		t.Errorf("identity: %+v", st)
	}
	if !st.Shuffle || st.Repeat != 1 || !st.CanVolume || st.Volume != 40 || !st.CanSearch || !st.CanPlayTrack || !st.CanSeek {
		t.Errorf("flags: %+v", st)
	}
	if st.CanQueueEdit {
		t.Error("the queue cannot be edited here")
	}
	r.fire()
	r.fire()
	if n := r.count("GET", "/me/library/contains"); n != 1 {
		t.Fatalf("liked asked %d times for one track", n)
	}
}

func TestVolumeIsOffWhenTheDeviceCannot(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.set("GET /me/player", 200, r.playback(pcDevice(true, false), true, item(tid1, "S", "A"), "track"))
	r.start()
	r.healthy()
	if r.src.State(r.clk.now()).CanVolume {
		t.Fatal("volume offered for a device that cannot")
	}
}

func TestCadence(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	if g := r.gap(); g != 2*time.Second {
		t.Fatalf("FollowAny reads every %v, want 2s", g)
	}

	r = newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	if g := r.gap(); g != 5*time.Second {
		t.Fatalf("PC mode, playing, reads every %v, want 5s", g)
	}

	r = newRig(t, rigOpts{follow: FollowPC})
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), false, item(tid1, "S", "A"), "track"))
	r.start()
	r.healthy()
	if g := r.gap(); g != 30*time.Second {
		t.Fatalf("PC mode, paused, reads every %v, want 30s", g)
	}
}

func TestNoContentPushesNothingPlaying(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.start() // 204: nothing plays anywhere
	r.healthy()
	if !r.src.Connected() {
		t.Fatal("not attached")
	}
	if st := r.src.State(r.clk.now()); st.Playing || st.Title != "" || st.TrackID != "" {
		t.Fatalf("State = %+v", st)
	}

	// In PC mode, playing on another device is nothing playing too.
	r = newRig(t, rigOpts{follow: FollowPC})
	phone := `{"id":"ph","is_active":true,"name":"Phone","type":"Smartphone","volume_percent":10,"supports_volume":true}`
	r.set("GET /me/player", 200, r.playback(phone, true, item(tid1, "Elsewhere", "A"), "track"))
	r.start()
	r.healthy()
	if st := r.src.State(r.clk.now()); st.Playing || st.Title != "" {
		t.Fatalf("playback elsewhere shown: %+v", st)
	}
	if n := r.count("GET", "/me/library/contains"); n != 0 {
		t.Fatalf("liked asked %d times for playback elsewhere", n)
	}
}

func TestLocalTrackHasNoID(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	local := item("", "My Own Tune", "Me")
	local["uri"], local["is_local"], local["id"] = "spotify:local:Me:Album:My+Own+Tune:200", true, nil
	r.play(local)
	r.start()
	r.healthy()
	st := r.src.State(r.clk.now())
	if st.Title != "My Own Tune" || st.TrackID != "" || st.CanLike {
		t.Fatalf("local file: %+v", st)
	}

	episode := item("", "An Episode")
	episode["uri"] = "spotify:episode:" + tid2
	episode["id"] = tid2
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), true, episode, "episode"))
	r.fire()
	r.fire()
	st = r.src.State(r.clk.now())
	if st.Title != "An Episode" || st.TrackID != "" || st.CanLike {
		t.Fatalf("episode: %+v", st)
	}
	if n := r.count("GET", "/me/library/contains"); n != 0 {
		t.Fatalf("liked asked %d times for items with no track id", n)
	}
}

func TestTextFromSpotifyIsCleaned(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "Ti\u0000tle\u0007 "+strings.Repeat("long ", 80), "Ar\u001btist\n"))
	r.start()
	r.healthy()
	st := r.src.State(r.clk.now())
	for _, s := range []string{st.Title, st.Artist} {
		for _, c := range s {
			if c < ' ' || c == 0x7f {
				t.Fatalf("control character %U in %q", c, s)
			}
		}
	}
	if len(st.Title) == 0 || len(st.Title) > protocol.MaxTextBytes {
		t.Fatalf("title of %d bytes: %q", len(st.Title), st.Title)
	}
	if !strings.HasPrefix(st.Title, "Title") || st.Artist != "Artist" {
		t.Fatalf("State = %q by %q", st.Title, st.Artist)
	}
}

func TestCommandMapping(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	table := []struct {
		name   string
		cmd    protocol.Command
		method string
		path   string
		check  func(seen) bool
	}{
		{"play", protocol.Command{ID: protocol.CmdPlay}, "PUT", "/me/player/play", func(s seen) bool { return s.Body == "" }},
		{"pause", protocol.Command{ID: protocol.CmdPause}, "PUT", "/me/player/pause", nil},
		{"next", protocol.Command{ID: protocol.CmdNext}, "POST", "/me/player/next", nil},
		{"prev", protocol.Command{ID: protocol.CmdPrev}, "POST", "/me/player/previous", nil},
		{"seek", protocol.Command{ID: protocol.CmdSeek, Arg: 5000}, "PUT", "/me/player/seek", func(s seen) bool { return s.Query.Get("position_ms") == "5000" }},
		{"shuffle", protocol.Command{ID: protocol.CmdShuffle, Arg: 0}, "PUT", "/me/player/shuffle", func(s seen) bool { return s.Query.Get("state") == "false" }},
		{"repeat", protocol.Command{ID: protocol.CmdRepeat, Arg: 2}, "PUT", "/me/player/repeat", func(s seen) bool { return s.Query.Get("state") == "track" }},
		{"like", protocol.Command{ID: protocol.CmdLike, Arg: 1}, "PUT", "/me/library", func(s seen) bool { return s.Query.Get("uris") == "spotify:track:"+tid1 }},
		{"unlike", protocol.Command{ID: protocol.CmdLike, Arg: 0}, "DELETE", "/me/library", nil},
		{"setVolume", protocol.Command{ID: protocol.CmdVolume, Arg: 30}, "PUT", "/me/player/volume", func(s seen) bool { return s.Query.Get("volume_percent") == "30" }},
		{"playTrack", protocol.Command{ID: protocol.CmdPlayTrack, TrackID: tid2, PositionMs: 1500}, "PUT", "/me/player/play", func(s seen) bool {
			return strings.Contains(s.Body, "spotify:track:"+tid2) && strings.Contains(s.Body, "1500")
		}},
		{"queueTrack", protocol.Command{ID: protocol.CmdQueueTrack, TrackID: tid2}, "POST", "/me/player/queue", func(s seen) bool { return s.Query.Get("uri") == "spotify:track:"+tid2 }},
	}
	for _, c := range table {
		before := len(r.api.requests())
		if err := r.src.Do(c.cmd); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		got := r.api.requests()[before:]
		var hit *seen
		for i := range got {
			if got[i].Method == c.method && got[i].Path == c.path {
				hit = &got[i]
			}
		}
		if hit == nil {
			t.Errorf("%s: no %s %s among %+v", c.name, c.method, c.path, got)
		} else if c.check != nil && !c.check(*hit) {
			t.Errorf("%s: unexpected request %+v", c.name, *hit)
		}
	}
	r.quiet()
}

// library gives the rig a playlist, an album and the pictures for them.
func (r *rig) library() {
	r.set("GET /me/playlists", 200, strings.ReplaceAll(`{"total":1,"next":null,"items":[
		{"id":"`+plID+`","name":"Road Trip","uri":"spotify:playlist:`+plID+`","items":{"total":12},
		 "images":[{"url":"IMGBASE/img/pl-big.png","width":640,"height":640},{"url":"IMGBASE/img/pl-small.png","width":96,"height":96}]},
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
	got := r.last("PUT", "/me/player/play")
	if !strings.Contains(got.Body, `"context_uri":"spotify:playlist:`+plID+`"`) {
		t.Fatalf("play body %s", got.Body)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayList, Rev: l.Rev, Item: 2, Track: 3}); err != nil {
		t.Fatal(err)
	}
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
	if q.Get("q") != "found" || q.Get("type") != "track,album,playlist" || q.Get("limit") != "10" {
		t.Fatalf("search query %v", q)
	}
	r.quiet()
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestQueueIsPushed(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.set("GET /me/player/queue", 200, `{"queue":[`+mustJSON(item(tid2, "Next Up", "Other", "More"))+`]}`)
	r.start()
	r.healthy()
	q, rev := r.src.Queue()
	if rev == 0 || len(q) != 1 || q[0].Title != "Next Up" || q[0].Artist != "Other" {
		t.Fatalf("queue %+v rev %d", q, rev)
	}
}

func TestQueueEditIsUnsupported(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	before := len(r.api.requests())
	for _, op := range []byte{protocol.QueueOpRemove, protocol.QueueOpMove, protocol.QueueOpJump, protocol.QueueOpClear} {
		err := r.src.Do(protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: op, QueueRev: 1})
		if !errors.Is(err, media.ErrUnsupported) {
			t.Errorf("queue op %d: %v", op, err)
		}
	}
	// The feed itself answers the same, for names the Source never sends here.
	for _, name := range []string{"queueEdit", "lyrics", "artist", "nonsense"} {
		rep, err := r.feed.Ask(name, nil, time.Second)
		if err != nil || !errors.Is(rep.Err, media.ErrUnsupported) {
			t.Errorf("%s: reply %+v, err %v", name, rep, err)
		}
	}
	if len(r.api.requests()) != before {
		t.Error("an unsupported request reached Spotify")
	}
	if st := r.src.State(r.clk.now()); st.CanQueueEdit {
		t.Error("queue editing offered")
	}
}

func TestPCModeNamesThisDevice(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	// Open and idle: listed as not active, which still counts.
	r.set("GET /me/player/devices", 200, `{"devices":[{"id":"ph","is_active":true,"name":"Phone","type":"Smartphone"},`+pcDevice(false, true)+`]}`)
	r.start()
	r.healthy()
	for _, c := range []protocol.Command{
		{ID: protocol.CmdPlay},
		{ID: protocol.CmdPlayTrack, TrackID: tid2},
	} {
		if err := r.src.Do(c); err != nil {
			t.Fatal(err)
		}
		if got := r.last("PUT", "/me/player/play").Query.Get("device_id"); got != "dev-pc" {
			t.Errorf("command %#x went to device %q", c.ID, got)
		}
	}
	r.quiet()
}

func TestPCModeWithoutTheDeviceRefuses(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.set("GET /me/player/devices", 200, `{"devices":[{"id":"ph","is_active":true,"name":"Phone","type":"Smartphone"}]}`)
	r.start()
	r.healthy()
	for _, c := range []protocol.Command{{ID: protocol.CmdPlay}, {ID: protocol.CmdPause}, {ID: protocol.CmdPlayTrack, TrackID: tid2}} {
		if err := r.src.Do(c); !errors.Is(err, media.ErrUnsupported) {
			t.Errorf("command %#x: %v", c.ID, err)
		}
	}
	if r.count("PUT", "/me/player/play") != 0 || r.count("PUT", "/me/player/pause") != 0 {
		t.Error("a command reached Spotify without this PC's device")
	}
	r.quiet()
}

func TestUnhealthyAfterThreeFailuresHealthyAfterTwoGoodReads(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	select {
	case <-r.feed.Changes():
	default:
		t.Fatal("no change ticked when the feed became healthy")
	}
	r.set("GET /me/player", 500, "")
	r.fire()
	r.fire()
	if !r.feed.Healthy() || !r.src.Connected() {
		t.Fatal("unhealthy after two failures")
	}
	r.fire()
	if r.feed.Healthy() || r.src.Connected() {
		t.Fatal("still healthy after three failures")
	}
	select {
	case <-r.feed.Changes():
	default:
		t.Fatal("no change ticked when the feed became unhealthy")
	}
	r.play(item(tid1, "S", "A"))
	r.fire()
	if r.feed.Healthy() {
		t.Fatal("healthy after one good read")
	}
	r.fire()
	if !r.feed.Healthy() || !r.src.Connected() {
		t.Fatal("not healthy after two good reads")
	}
	if st := r.src.State(r.clk.now()); st.Title != "S" {
		t.Fatalf("State after reattaching = %+v", st)
	}
}

func TestUnhealthyAfterTenSeconds(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.set("GET /me/player", 500, "")
	r.untilRead() // the first failure
	if r.cur.d > 3*time.Second {
		t.Fatalf("retry after %v", r.cur.d)
	}
	r.clk.advance(11 * time.Second)
	r.cur.ch <- r.clk.now()
	r.next()
	if r.feed.Healthy() {
		t.Fatal("still healthy ten seconds after the first failure")
	}
}

func TestRateLimitStopsPollingUntilRetryAfter(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.setRoute("GET /me/player", route{status: 429, header: map[string]string{"Retry-After": "40"}})
	r.untilRead() // the read that is refused
	n := len(r.api.requests())
	if r.feed.Healthy() == false {
		t.Fatal("one refused read made the feed unhealthy")
	}
	if r.cur.d != failWindow {
		t.Fatalf("waits %v, want the 10 s after which the feed counts as unhealthy", r.cur.d)
	}
	r.fire()
	if r.feed.Healthy() {
		t.Fatal("healthy after ten seconds of refusals")
	}
	if r.cur.d != 30*time.Second {
		t.Fatalf("waits %v for the rest of the pause", r.cur.d)
	}
	if len(r.api.requests()) != n {
		t.Fatal("a request was made during the pause")
	}
	r.play(item(tid1, "S", "A"))
	r.fire()
	if len(r.api.requests()) == n {
		t.Fatal("no request after the pause")
	}
	r.fire()
	if !r.feed.Healthy() {
		t.Fatal("not healthy after reads came back")
	}
	for _, l := range r.logs.lines {
		if strings.Count(l, "asked for a pause") > 1 {
			t.Fatal("the pause was logged more than once per line")
		}
	}
}

func TestSignInNeededStopsPollingAndFlags(t *testing.T) {
	r := newRig(t, rigOpts{signedOut: true, follow: FollowAny})
	r.start()
	r.quiet()
	if !r.feed.NeedsSignIn() {
		t.Fatal("sign-in not flagged")
	}
	select {
	case <-r.feed.Changes():
	default:
		t.Fatal("no change ticked")
	}
	if r.src.Connected() || r.feed.Healthy() {
		t.Fatal("attached without a login")
	}
	if r.cur.d < time.Minute {
		t.Fatalf("keeps polling every %v", r.cur.d)
	}
	r.fire()
	r.fire()
	if n := len(r.api.requests()); n != 0 {
		t.Fatalf("%d requests without a login", n)
	}
	if r.feed.Premium() {
		t.Error("Premium flagged for a missing login")
	}
}

func TestPremiumNeededIsFlaggedSeparately(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.setRoute("PUT /me/player/pause", route{status: 403, body: `{"error":{"status":403,"message":"x","reason":"PREMIUM_REQUIRED"}}`})
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPause}); !errors.Is(err, ErrPremium) {
		t.Fatalf("Do = %v", err)
	}
	eventually(t, "the sign-in flag", r.feed.NeedsSignIn)
	r.quiet()
	if !r.feed.Premium() || r.src.Connected() {
		t.Fatalf("premium %v, connected %v", r.feed.Premium(), r.src.Connected())
	}
}

func TestNudgeReadsAtOnce(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	n := r.count("GET", "/me/player")
	r.feed.Nudge()
	r.quiet()
	if got := r.count("GET", "/me/player"); got != n+1 {
		t.Fatalf("reads after a nudge: %d, want %d", got, n+1)
	}
	if r.cur.d != 700*time.Millisecond {
		t.Fatalf("the track did not change; the next read is in %v, want 700ms", r.cur.d)
	}
	r.fire()
	if got := r.count("GET", "/me/player"); got != n+2 {
		t.Fatalf("reads after the recheck: %d", got)
	}
	if r.cur.d <= 700*time.Millisecond {
		t.Fatalf("back to the normal cadence expected, got %v", r.cur.d)
	}

	// A track that changed needs no second look.
	r.play(item(tid2, "T", "B"))
	r.feed.Nudge()
	r.quiet()
	if r.cur.d <= 700*time.Millisecond {
		t.Fatalf("after a change the wait is %v", r.cur.d)
	}
	if st := r.src.State(r.clk.now()); st.Title != "T" {
		t.Fatalf("State = %+v", st)
	}
}

func TestCommandIsFollowedByARead(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.set("GET /me/player/devices", 200, `{"devices":[`+pcDevice(true, true)+`]}`)
	r.start()
	r.healthy()
	n := r.count("GET", "/me/player")
	if err := r.src.Do(protocol.Command{ID: protocol.CmdNext}); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	if r.cur.d != 300*time.Millisecond {
		t.Fatalf("the read after a command is in %v, want 300ms", r.cur.d)
	}
	r.fire()
	if got := r.count("GET", "/me/player"); got != n+1 {
		t.Fatalf("reads: %d, want %d", got, n+1)
	}
}

func TestCoverFollowsTheTrack(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	b1, g1 := r.feed.Cover()
	if len(b1) != art.FileBytes || g1 == 0 {
		t.Fatalf("cover of %d bytes, generation %d", len(b1), g1)
	}
	imgs := func() int {
		n := 0
		for _, q := range r.api.requests() {
			if strings.HasPrefix(q.Path, "/img/"+tid1) || strings.HasPrefix(q.Path, "/img/"+tid2) {
				n++
			}
		}
		return n
	}
	if imgs() != 1 {
		t.Fatalf("%d image requests for one track", imgs())
	}
	for range 3 {
		r.fire()
	}
	if imgs() != 1 {
		t.Fatalf("the same track fetched its picture %d times", imgs())
	}
	if _, g := r.feed.Cover(); g != g1 {
		t.Fatalf("generation moved from %d to %d without a change", g1, g)
	}
	r.play(item(tid2, "T", "B"))
	r.fire()
	if imgs() != 2 {
		t.Fatalf("%d image requests after the second track", imgs())
	}
	if _, g := r.feed.Cover(); g <= g1 {
		t.Fatalf("generation %d did not grow past %d", g, g1)
	}
}

func TestNoCoverInPCMode(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	for _, q := range r.api.requests() {
		if strings.HasPrefix(q.Path, "/img/") {
			t.Fatal("a picture was fetched in PC mode")
		}
	}
}

func TestCloseIsSafeTwiceAndStops(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.feed.Close()
	r.feed.Close()
	if r.src.Connected() {
		t.Fatal("still attached after Close")
	}
	r.feed.Nudge()
	n := len(r.api.requests())
	time.Sleep(20 * time.Millisecond)
	if len(r.api.requests()) != n {
		t.Fatal("requests after Close")
	}
	if _, err := r.feed.Ask("play", nil, time.Second); err == nil {
		// A closed feed may refuse; it must not hang either way.
		t.Log("Ask after Close answered")
	}
}
