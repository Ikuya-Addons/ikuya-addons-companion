package spotifyapi

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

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
		r.settle()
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
	for _, name := range []string{"queueEdit", "lyrics", "nonsense"} {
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
		r.settle()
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
	for _, c := range []protocol.Command{{ID: protocol.CmdPlay}, {ID: protocol.CmdPlayTrack, TrackID: tid2}, {ID: protocol.CmdQueueTrack, TrackID: tid2}} {
		// Looking for the device takes the network, so the refusal is not the
		// answer; the command is dropped by the worker.
		if err := r.src.Do(c); err != nil {
			t.Errorf("command %#x: %v", c.ID, err)
		}
	}
	r.settle()
	if r.count("PUT", "/me/player/play") != 0 || r.count("POST", "/me/player/queue") != 0 {
		t.Error("a command reached Spotify without this PC's device")
	}
	r.quiet()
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

// sevenControls are the seven that act on whatever is playing.
func sevenControls() []protocol.Command {
	return []protocol.Command{
		{ID: protocol.CmdPause}, {ID: protocol.CmdNext}, {ID: protocol.CmdPrev}, {ID: protocol.CmdSeek, Arg: 4000},
		{ID: protocol.CmdShuffle, Arg: 1}, {ID: protocol.CmdRepeat, Arg: 1}, {ID: protocol.CmdVolume, Arg: 20},
	}
}

func TestPCModeRefusesControlWhileAnotherDevicePlays(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	phone := `{"id":"ph","is_active":true,"name":"Phone","type":"Smartphone","volume_percent":10,"supports_volume":true}`
	r.set("GET /me/player", 200, r.playback(phone, true, item(tid1, "Elsewhere", "A"), "track"))
	r.set("GET /me/player/devices", 200, `{"devices":[`+phone+`,`+pcDevice(false, true)+`]}`)
	r.start()
	r.healthy()
	before := len(r.api.requests())
	for _, c := range sevenControls() {
		if err := r.src.Do(c); !errors.Is(err, media.ErrUnsupported) {
			t.Errorf("command %#x: %v", c.ID, err)
		}
	}
	if got := len(r.api.requests()); got != before {
		t.Fatalf("%d requests reached Spotify for refused commands: %+v", got-before, r.api.requests()[before:])
	}
	// The commands that start something name this PC's device.
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPlayTrack, TrackID: tid2}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := r.last("PUT", "/me/player/play").Query.Get("device_id"); got != "dev-pc" {
		t.Errorf("playTrack went to %q", got)
	}
	if err := r.src.Do(protocol.Command{ID: protocol.CmdQueueTrack, TrackID: tid2}); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := r.last("POST", "/me/player/queue").Query.Get("device_id"); got != "dev-pc" {
		t.Errorf("queueTrack went to %q", got)
	}
	r.quiet()
}

func TestPCModeControlCommandsCarryTheDeviceID(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	paths := map[byte][2]string{
		protocol.CmdPause: {"PUT", "/me/player/pause"}, protocol.CmdNext: {"POST", "/me/player/next"},
		protocol.CmdPrev: {"POST", "/me/player/previous"}, protocol.CmdSeek: {"PUT", "/me/player/seek"},
		protocol.CmdShuffle: {"PUT", "/me/player/shuffle"}, protocol.CmdRepeat: {"PUT", "/me/player/repeat"},
		protocol.CmdVolume: {"PUT", "/me/player/volume"},
	}
	for _, c := range sevenControls() {
		if err := r.src.Do(c); err != nil {
			t.Fatalf("command %#x: %v", c.ID, err)
		}
		r.settle()
		p := paths[c.ID]
		if got := r.last(p[0], p[1]).Query.Get("device_id"); got != "dev-pc" {
			t.Errorf("command %#x went to device %q", c.ID, got)
		}
	}
	r.quiet()
}

// readsAt fires waits one by one and returns the offsets from t0 at which the
// playback was read, until n reads have been seen.
func (r *rig) readsAt(t0 time.Time, n int) []time.Duration {
	r.t.Helper()
	var at []time.Duration
	last := r.count("GET", "/me/player")
	for range 40 {
		if len(at) == n {
			return at
		}
		r.fire()
		if c := r.count("GET", "/me/player"); c > last {
			last = c
			at = append(at, r.clk.now().Sub(t0))
		}
	}
	r.t.Fatalf("reads at %v, wanted %d", at, n)
	return at
}

func TestACommandIsConfirmedByASecondRead(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.set("GET /me/player/devices", 200, `{"devices":[`+pcDevice(true, true)+`]}`)
	r.start()
	r.healthy()
	t0 := r.clk.now()
	if err := r.src.Do(protocol.Command{ID: protocol.CmdNext}); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	got := r.readsAt(t0, 2)
	if got[0] != 300*time.Millisecond || got[1] != 1200*time.Millisecond {
		t.Fatalf("reads at %v, want 300ms and 1.2s", got)
	}
}

func TestASecondCommandKeepsBothOfItsReads(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.set("GET /me/player/devices", 200, `{"devices":[`+pcDevice(true, true)+`]}`)
	r.start()
	r.healthy()
	t0 := r.clk.now()
	if err := r.src.Do(protocol.Command{ID: protocol.CmdNext}); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	r.clk.advance(100 * time.Millisecond)
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPrev}); err != nil {
		t.Fatal(err)
	}
	r.quiet()
	got := r.readsAt(t0, 4)
	want := []time.Duration{300 * time.Millisecond, 400 * time.Millisecond, 1200 * time.Millisecond, 1300 * time.Millisecond}
	if !slices.Equal(got, want) {
		t.Fatalf("reads at %v, want %v", got, want)
	}
}
