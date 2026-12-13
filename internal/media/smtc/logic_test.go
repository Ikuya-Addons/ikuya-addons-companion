package smtc

import (
	"errors"
	"testing"
)

func base() snapshot {
	return snapshot{
		present: true, source: "Spotify.exe", title: "t", artist: "a", album: "b",
		playing: true, pos: 1000, end: 5000, updatedTicks: 777, startTicks: 0,
		shuffle: false, repeat: 0, canSeek: true, canNext: true, canPrev: true,
		canShuffle: true, canRep: true,
	}
}

func TestSnapshotsDifferEqual(t *testing.T) {
	if snapshotsDiffer(base(), base()) {
		t.Fatal("equal snapshots must not differ")
	}
	// Paused: the report time is invisible to State.
	a, b := base(), base()
	a.playing, b.playing = false, false
	b.updatedTicks = 999
	if snapshotsDiffer(a, b) {
		t.Fatal("updatedTicks must be ignored while paused")
	}
}

func TestSnapshotsDifferChanges(t *testing.T) {
	muts := map[string]func(*snapshot){
		"title":      func(s *snapshot) { s.title = "x" },
		"artist":     func(s *snapshot) { s.artist = "x" },
		"playing":    func(s *snapshot) { s.playing = false },
		"position":   func(s *snapshot) { s.pos = 2000 },
		"updated":    func(s *snapshot) { s.updatedTicks = 888 },
		"shuffle":    func(s *snapshot) { s.shuffle = true },
		"repeat":     func(s *snapshot) { s.repeat = 2 },
		"canSeek":    func(s *snapshot) { s.canSeek = false },
		"canRepeat":  func(s *snapshot) { s.canRep = false },
		"present":    func(s *snapshot) { s.present = false },
		"startTicks": func(s *snapshot) { s.startTicks = 5 },
	}
	for name, m := range muts {
		b := base()
		m(&b)
		if !snapshotsDiffer(base(), b) {
			t.Errorf("%s change not detected", name)
		}
	}
}

func TestDecideSession(t *testing.T) {
	cases := []struct {
		name     string
		haveCur  bool
		curID    string
		chosen   bool
		chosenID string
		changed  bool // sessions-changed reload
		failed   bool // reading the current session failed
		want     sessionDecision
	}{
		{"same id keeps", true, "Spotify.exe", true, "Spotify.exe", false, false, decideKeep},
		{"different id switches", true, "Spotify.exe", true, "Chrome", false, false, decideSwitch},
		{"none chosen drops", true, "Spotify.exe", false, "", false, false, decideDrop},
		{"none current switches", false, "", true, "Spotify.exe", false, false, decideSwitch},
		{"nothing at all drops", false, "", false, "", false, false, decideDrop},
		{"same id + sessions changed switches", true, "Spotify.exe", true, "Spotify.exe", true, false, decideSwitch},
		{"same id + read failed switches", true, "Spotify.exe", true, "Spotify.exe", false, true, decideSwitch},
		{"none chosen + sessions changed drops", true, "Spotify.exe", false, "", true, true, decideDrop},
	}
	for _, c := range cases {
		if got := decideSession(c.haveCur, c.curID, c.chosen, c.chosenID, c.changed, c.failed); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestSeekTicksAddsStart(t *testing.T) {
	if got := seekTicks(300_000_000, 0); got != 300_000_000 {
		t.Fatalf("got %d", got)
	}
	if got := seekTicks(300_000_000, 50_000_000); got != 350_000_000 {
		t.Fatalf("got %d", got)
	}
}

func TestProtocolRepeat(t *testing.T) {
	for in, want := range map[int32]byte{0: 0, 1: 2, 2: 1, 9: 0, -1: 0} {
		if got := protocolRepeat(in); got != want {
			t.Errorf("protocolRepeat(%d)=%d want %d", in, got, want)
		}
	}
}

func TestSessionDead(t *testing.T) {
	boom := errors.New("HRESULT")
	cases := []struct {
		name        string
		playbackErr error
		timelineErr error
		want        bool
	}{
		{"nil pointers, no errors: alive", nil, nil, false},
		{"playback info error: dead", boom, nil, true},
		{"timeline error: dead", nil, boom, true},
		{"both errors: dead", boom, boom, true},
	}
	for _, c := range cases {
		if got := sessionDead(c.playbackErr, c.timelineErr); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestCoverStateGenerationFollowsThePicture(t *testing.T) {
	var c coverState
	c.apply("a", []byte{1}, true)
	if c.gen != 1 || string(c.data) != "\x01" {
		t.Fatalf("first picture: %+v", c)
	}
	c.apply("a", []byte{1}, true) // read again, same bytes
	c.apply("b", []byte{1}, true) // next track, same album
	if c.gen != 1 || c.key != "b" {
		t.Fatalf("an unchanged picture is a new generation: %+v", c)
	}
	c.apply("b", []byte{2}, true) // the picture arrived after the title
	if c.gen != 2 {
		t.Fatalf("late picture: %+v", c)
	}
	c.apply("b", nil, true) // the app stopped publishing one
	if c.gen != 3 || c.data != nil {
		t.Fatalf("no picture: %+v", c)
	}
	c.apply("b", nil, true)
	if c.gen != 3 {
		t.Fatalf("still no picture: %+v", c)
	}
}

func TestCoverStateFailedRead(t *testing.T) {
	var c coverState
	c.apply("a", []byte{1}, true)
	c.apply("a", nil, false) // same track: keep what was read
	if c.gen != 1 || c.data == nil {
		t.Fatalf("a failed re-read dropped the picture: %+v", c)
	}
	c.apply("b", nil, false) // new track: the old picture is not this track's
	if c.gen != 2 || c.data != nil || c.key != "b" {
		t.Fatalf("a failed read kept another track's picture: %+v", c)
	}
}

func TestTrackKeySeparatesFields(t *testing.T) {
	a := trackKey(snapshot{source: "s", title: "ab", artist: "c"})
	b := trackKey(snapshot{source: "s", title: "a", artist: "bc"})
	if a == b {
		t.Fatal("different tracks share a key")
	}
}
