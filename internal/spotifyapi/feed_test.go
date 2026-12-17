package spotifyapi

import (
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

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
	// Asked when the track began and again when the extras came round (5 s
	// while playing), not at every read.
	if n := r.count("GET", "/me/library/contains"); n < 1 || n > 2 {
		t.Fatalf("liked asked %d times in four reads of one track", n)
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
