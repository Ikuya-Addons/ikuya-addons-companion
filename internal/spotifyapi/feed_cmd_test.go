package spotifyapi

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// commandsIdle reports that no command waits or runs.
func (f *Feed) commandsIdle() bool {
	f.cmdMu.Lock()
	defer f.cmdMu.Unlock()
	return len(f.cmdQ) == 0 && !f.cmdRunning
}

// settle waits for every command given so far to have been sent.
func (r *rig) settle() {
	r.t.Helper()
	eventually(r.t, "the commands to be sent", r.feed.commandsIdle)
}

// started waits for the request to key to be under way.
func (r *rig) started(method, path string, n int) {
	r.t.Helper()
	eventually(r.t, method+" "+path+" to be under way", func() bool { return r.count(method, path) >= n })
}

func TestAPlaybackCommandReturnsBeforeSpotifyAnswers(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	gate := r.hold("PUT /me/player/pause")
	rep, err := r.feed.Ask("pause", nil, time.Second)
	if err != nil || rep.Err != nil {
		t.Fatalf("reply %+v, err %v", rep, err)
	}
	r.started("PUT", "/me/player/pause", 1)
	if r.feed.commandsIdle() {
		t.Fatal("the command is done while Spotify has not answered")
	}
	gate <- ""
	r.settle()
	r.quiet()
}

func TestEveryPlaybackAskReturnsAtOnce(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	gate := r.hold("PUT /me/player/play")
	t.Cleanup(func() { gate <- "" })
	asks := []struct {
		name string
		arg  any
	}{
		{"playTrack", map[string]any{"uri": "spotify:track:" + tid2}},
		{"playList", map[string]any{"uri": "spotify:playlist:" + plID, "index": 1}},
		{"like", true},
	}
	for _, a := range asks {
		done := make(chan struct{})
		go func() {
			defer close(done)
			if rep, err := r.feed.Ask(a.name, a.arg, time.Second); err != nil || rep.Err != nil {
				t.Errorf("%s: reply %+v, err %v", a.name, rep, err)
			}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s waited for Spotify", a.name)
		}
	}
}

func TestCommandsReachSpotifyInTheOrderGiven(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	gate := r.hold("PUT /me/player/pause")
	for _, name := range []string{"pause", "next", "prev", "play"} {
		if rep, err := r.feed.Ask(name, nil, time.Second); err != nil || rep.Err != nil {
			t.Fatalf("%s: %+v %v", name, rep, err)
		}
	}
	r.started("PUT", "/me/player/pause", 1)
	gate <- ""
	r.settle()
	var got []string
	for _, q := range r.api.requests() {
		if q.Method != "GET" {
			got = append(got, q.Method+" "+q.Path)
		}
	}
	want := []string{"PUT /me/player/pause", "POST /me/player/next", "POST /me/player/previous", "PUT /me/player/play"}
	if len(got) != len(want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("requests %v, want %v", got, want)
		}
	}
	r.quiet()
}

func TestQueuedVolumeAndSeekAreReplacedByTheNewest(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	gate := r.hold("PUT /me/player/pause")
	if _, err := r.feed.Ask("pause", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	r.started("PUT", "/me/player/pause", 1)
	for _, lvl := range []int{10, 20, 30} {
		if rep, err := r.feed.Ask("setVolume", map[string]any{"level": lvl}, time.Second); err != nil || rep.Err != nil {
			t.Fatalf("volume %d: %+v %v", lvl, rep, err)
		}
	}
	for _, ms := range []int{1000, 2000} {
		if rep, err := r.feed.Ask("seek", ms, time.Second); err != nil || rep.Err != nil {
			t.Fatalf("seek %d: %+v %v", ms, rep, err)
		}
	}
	gate <- ""
	r.settle()
	if n := r.count("PUT", "/me/player/volume"); n != 1 {
		t.Fatalf("%d volume requests, want 1", n)
	}
	if got := r.last("PUT", "/me/player/volume").Query.Get("volume_percent"); got != "30" {
		t.Fatalf("volume %s, want 30", got)
	}
	if n := r.count("PUT", "/me/player/seek"); n != 1 {
		t.Fatalf("%d seek requests, want 1", n)
	}
	if got := r.last("PUT", "/me/player/seek").Query.Get("position_ms"); got != "2000" {
		t.Fatalf("seek %s, want 2000", got)
	}
	r.quiet()
}

func TestAFullQueueRefusesTheNextCommand(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	gate := r.hold("PUT /me/player/pause")
	if _, err := r.feed.Ask("pause", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	r.started("PUT", "/me/player/pause", 1) // running, so the queue behind it is empty
	for i := range maxQueuedCommands {
		if rep, err := r.feed.Ask("next", nil, time.Second); err != nil || rep.Err != nil {
			t.Fatalf("command %d: %+v %v", i, rep, err)
		}
	}
	rep, err := r.feed.Ask("next", nil, time.Second)
	if err != nil || !errors.Is(rep.Err, ErrRateLimited) {
		t.Fatalf("the 17th waiting command: reply %+v, err %v", rep, err)
	}
	gate <- ""
	r.settle()
	if n := r.count("POST", "/me/player/next"); n != maxQueuedCommands {
		t.Fatalf("%d next requests, want %d", n, maxQueuedCommands)
	}
	r.quiet()
}

func TestWhatNeedsNoNetworkIsDecidedBeforeReturning(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	phone := `{"id":"ph","is_active":true,"name":"Phone","type":"Smartphone","volume_percent":10,"supports_volume":true}`
	r.set("GET /me/player", 200, r.playback(phone, true, item(tid1, "Elsewhere", "A"), "track"))
	r.start()
	r.healthy()
	for _, name := range []string{"pause", "next", "prev"} {
		rep, err := r.feed.Ask(name, nil, time.Second)
		if err != nil || !errors.Is(rep.Err, media.ErrUnsupported) {
			t.Errorf("%s: reply %+v, err %v", name, rep, err)
		}
	}
	for _, c := range []struct {
		name string
		arg  any
	}{
		{"seek", "soon"}, {"shuffle", 3}, {"repeat", 9}, {"setVolume", nil}, {"playTrack", map[string]any{"uri": "nope"}}, {"like", "yes"},
	} {
		rep, err := r.feed.Ask(c.name, c.arg, time.Second)
		if err != nil || rep.Err == nil {
			t.Errorf("%s with a bad argument: reply %+v, err %v", c.name, rep, err)
		}
	}
	if rep, _ := r.feed.Ask("nonsense", nil, time.Second); !errors.Is(rep.Err, media.ErrUnsupported) {
		t.Errorf("unknown command: %+v", rep)
	}
	r.settle()
	before := len(r.api.requests())
	r.quiet()
	for _, q := range r.api.requests()[:before] {
		if q.Method != "GET" {
			t.Errorf("a refused command reached Spotify: %+v", q)
		}
	}
}

func TestAFailedCommandReReadsTheStateAndTicks(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A")) // shuffle is on at Spotify
	r.start()
	r.healthy()
	r.quiet()
	r.setRoute("PUT /me/player/shuffle", route{status: http.StatusBadGateway, body: "{}"})
	reads := r.count("GET", "/me/player")
	if err := r.src.Do(protocol.Command{ID: protocol.CmdShuffle, Arg: 0}); err != nil {
		t.Fatalf("the command was refused before it was tried: %v", err)
	}
	if st := r.src.State(r.clk.now()); st.Shuffle {
		t.Fatal("the screen does not show the commanded value at first")
	}
	r.settle()
	eventually(t, "the state to be read again", func() bool { r.quiet(); return r.count("GET", "/me/player") > reads })
	eventually(t, "the screen to go back to the truth", func() bool { return r.src.State(r.clk.now()).Shuffle })
	select {
	case <-r.src.Changes():
	default:
		t.Fatal("no change tick after a failed command")
	}
}

func TestACommandThatFailsForGoodAsksForSignIn(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.setRoute("PUT /me/player/pause", route{status: 403, body: `{"error":{"status":403,"message":"x","reason":"PREMIUM_REQUIRED"}}`})
	if _, err := r.feed.Ask("pause", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the sign-in flag", r.feed.NeedsSignIn)
	if !r.feed.Premium() {
		t.Fatal("Premium not flagged")
	}
	r.quiet()
}

func TestCloseDoesNotWaitForACommandInFlightAndDropsTheQueue(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	gate := r.hold("PUT /me/player/pause")
	t.Cleanup(func() { gate <- "" }) // the fake server cannot close while its handler waits
	if _, err := r.feed.Ask("pause", nil, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.started("PUT", "/me/player/pause", 1)
	if _, err := r.feed.Ask("next", nil, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { r.feed.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for a command in flight")
	}
	if n := r.count("POST", "/me/player/next"); n != 0 {
		t.Fatalf("a command queued at Close was sent (%d)", n)
	}
	if rep, err := r.feed.Ask("next", nil, time.Second); err == nil && rep.Err == nil {
		t.Fatal("a closed feed took a command")
	}
}
