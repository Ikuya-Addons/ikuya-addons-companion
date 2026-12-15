package media

import (
	"errors"
	"math/rand"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
)

type fakeSrc struct {
	state     protocol.State
	cover     []byte
	coverGen  uint64
	queue     []protocol.QueueTrack
	listTotal uint16
	rev       uint8
	appID     string
	cmds      []protocol.Command
	closed    int
	ch        chan struct{}
}

func newSrc() *fakeSrc { return &fakeSrc{ch: make(chan struct{}, 1)} }

func (f *fakeSrc) State(time.Time) protocol.State        { return f.state }
func (f *fakeSrc) Cover() ([]byte, uint64)               { return f.cover, f.coverGen }
func (f *fakeSrc) Queue() ([]protocol.QueueTrack, uint8) { return f.queue, f.rev }
func (f *fakeSrc) List(req protocol.ListRequest) protocol.List {
	return protocol.List{Kind: req.Kind, Status: protocol.ListOK, Item: req.Item, Offset: req.Offset, Total: f.listTotal}
}
func (f *fakeSrc) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	return protocol.CoverAnswer{Status: protocol.ListOK, Offset: req.Offset, Pending: f.listTotal}
}
func (f *fakeSrc) AppID() string               { return f.appID }
func (f *fakeSrc) Changes() <-chan struct{}    { return f.ch }
func (f *fakeSrc) Close() error                { f.closed++; return nil }
func (f *fakeSrc) Do(c protocol.Command) error { f.cmds = append(f.cmds, c); return nil }
func (f *fakeSrc) tick() {
	select {
	case f.ch <- struct{}{}:
	default:
	}
}

func TestIsSpotify(t *testing.T) {
	for id, want := range map[string]bool{"Spotify.exe": true, "SPOTIFY": true, "SpotifyAB.SpotifyMusic_zpdnekdrzrea0!Spotify": true, "": false, "vlc.exe": false} {
		if got := IsSpotify(id); got != want {
			t.Errorf("IsSpotify(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestChooserActiveRule(t *testing.T) {
	rows := []struct {
		name      string
		connected bool
		appID     string
		sysPlays  bool
		extPlays  bool
		wantExt   bool
	}{
		{"disconnected, no session", false, "", false, false, false},
		{"disconnected, spotify", false, "Spotify.exe", true, true, false},
		{"connected, no session", true, "", false, true, true},
		{"connected, spotify", true, "Spotify.exe", true, true, true},
		{"connected, other app playing, spotify paused", true, "vlc.exe", true, false, false},
		{"connected, other app idle, spotify paused", true, "vlc.exe", false, false, true},
		{"connected, other app idle, spotify playing", true, "vlc.exe", false, true, true},
		{"connected, both playing", true, "vlc.exe", true, true, true},
		{"disconnected, other app", false, "vlc.exe", true, false, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			sys, ext := newSrc(), newSrc()
			sys.appID, ext.appID = r.appID, "ext"
			sys.state.Title, ext.state.Title = "sys", "ext"
			sys.state.Playing, ext.state.Playing = r.sysPlays, r.extPlays
			sys.rev, ext.rev = 3, 7
			c := NewChooser(sys, ext, func() bool { return r.connected })
			defer c.Close()
			wantTitle, wantRev, wantID := "sys", uint8(3), r.appID
			if r.wantExt {
				wantTitle, wantRev, wantID = "ext", 7, "ext"
			}
			if got := c.State(time.Time{}).Title; got != wantTitle {
				t.Errorf("State title %q, want %q", got, wantTitle)
			}
			if _, rev := c.Queue(); rev != wantRev {
				t.Errorf("Queue rev %d, want %d", rev, wantRev)
			}
			if got := c.AppID(); got != wantID {
				t.Errorf("AppID %q, want %q", got, wantID)
			}
			if err := c.Do(protocol.Command{ID: protocol.CmdNext}); err != nil {
				t.Fatal(err)
			}
			if (len(ext.cmds) == 1) != r.wantExt || (len(sys.cmds) == 1) == r.wantExt {
				t.Errorf("Do went to the wrong source: ext=%d sys=%d", len(ext.cmds), len(sys.cmds))
			}
		})
	}
}

func TestChooserSwitchesWhenConnectionFlips(t *testing.T) {
	sys, ext := newSrc(), newSrc()
	sys.state.Title, ext.state.Title = "sys", "ext"
	on := true
	c := NewChooser(sys, ext, func() bool { return on })
	defer c.Close()
	if c.State(time.Time{}).Title != "ext" {
		t.Fatal("want ext while connected")
	}
	on = false
	if c.State(time.Time{}).Title != "sys" {
		t.Fatal("want sys after the drop")
	}
}

func TestChooserLike(t *testing.T) {
	sys, ext := newSrc(), newSrc()
	on := false
	c := NewChooser(sys, ext, func() bool { return on })
	defer c.Close()
	like := protocol.Command{ID: protocol.CmdLike, Arg: 1}
	if err := c.Do(like); err == nil {
		t.Fatal("like on the system source must fail")
	}
	if len(sys.cmds) != 0 {
		t.Fatal("system player must not see like")
	}
	on = true
	if err := c.Do(like); err != nil || len(ext.cmds) != 1 {
		t.Fatalf("like on ext: err=%v cmds=%d", err, len(ext.cmds))
	}
}

func TestChooserCoverWithheldOnMismatch(t *testing.T) {
	sys, ext := newSrc(), newSrc()
	sys.cover, sys.coverGen = []byte{1, 2, 3}, 5
	sys.state = protocol.State{Title: "A", Artist: "x"}
	ext.state = protocol.State{Title: "A", Artist: "x"}
	c := NewChooser(sys, ext, func() bool { return true })
	defer c.Close()
	img, g1 := c.Cover()
	if img == nil || g1 == 0 {
		t.Fatalf("match must show the cover, got %v gen %d", img, g1)
	}
	ext.state.Title = "B"
	img, g2 := c.Cover()
	if img != nil || g2 != g1 {
		t.Fatalf("mismatch: want nil and gen %d, got %v gen %d", g1, img, g2)
	}
	ext.state.Title, ext.state.Artist = "A", "y"
	if img, g := c.Cover(); img != nil || g != g1 {
		t.Fatalf("artist mismatch: got %v gen %d", img, g)
	}
	ext.state.Artist = "x"
	img, g3 := c.Cover()
	if img == nil || g3 <= g1 {
		t.Fatalf("match again: want cover and gen > %d, got %v gen %d", g1, img, g3)
	}
	if _, g := c.Cover(); g != g3 {
		t.Fatalf("stable cover must keep its generation: %d vs %d", g, g3)
	}
}

func TestChooserCoverGenerationNeverDecreases(t *testing.T) {
	sys, ext := newSrc(), newSrc()
	sys.cover, sys.coverGen = []byte{1}, 9
	sys.state.Title, ext.state.Title = "A", "A"
	on := false
	c := NewChooser(sys, ext, func() bool { return on })
	defer c.Close()
	rng := rand.New(rand.NewSource(1))
	var last uint64
	for i := range 10 {
		on = rng.Intn(2) == 0
		if rng.Intn(2) == 0 {
			ext.state.Title = "B"
		} else {
			ext.state.Title = "A"
		}
		if rng.Intn(3) == 0 {
			sys.coverGen = uint64(rng.Intn(20))
			sys.cover = []byte{byte(i)}
		}
		_, g := c.Cover()
		if g < last {
			t.Fatalf("step %d: generation fell from %d to %d", i, last, g)
		}
		last = g
	}
}

func TestChooserMergesChanges(t *testing.T) {
	sys, ext := newSrc(), newSrc()
	c := NewChooser(sys, ext, func() bool { return true })
	defer c.Close()
	for name, src := range map[string]*fakeSrc{"system": sys, "extension": ext} {
		src.tick()
		select {
		case <-c.Changes():
		case <-time.After(2 * time.Second):
			t.Fatalf("no tick from %s", name)
		}
	}
	select {
	case <-c.Changes():
		t.Fatal("unexpected extra tick")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestChooserCloseTwiceAndNoLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	sys, ext := newSrc(), newSrc()
	c := NewChooser(sys, ext, func() bool { return true })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if ext.closed != 0 {
		t.Fatal("the extension player must not be closed")
	}
	for i := 0; i < 100 && runtime.NumGoroutine() > before; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("goroutines: %d before, %d after Close", before, n)
	}
}

func TestSameTrackToleratesClippingAndArtistLists(t *testing.T) {
	long := strings.Repeat("a", 200)
	for _, tc := range []struct {
		name string
		a, b protocol.State
		want bool
	}{
		{"equal", protocol.State{Title: "Song", Artist: "Band"}, protocol.State{Title: "Song", Artist: "Band"}, true},
		{"clipped title", protocol.State{Title: long, Artist: "Band"}, protocol.State{Title: long[:117] + "\u2026", Artist: "Band"}, true},
		{"clipped the other way", protocol.State{Title: long[:117] + "\u2026", Artist: "Band"}, protocol.State{Title: long, Artist: "Band"}, true},
		{"first artist of several", protocol.State{Title: "Song", Artist: "Band, Guest"}, protocol.State{Title: "Song", Artist: "Band"}, true},
		{"other title", protocol.State{Title: "Song", Artist: "Band"}, protocol.State{Title: "Other", Artist: "Band"}, false},
		{"other artist", protocol.State{Title: "Song", Artist: "Band"}, protocol.State{Title: "Song", Artist: "Them"}, false},
		{"a bare ellipsis matches nothing", protocol.State{Title: "\u2026", Artist: "Band"}, protocol.State{Title: "Song", Artist: "Band"}, false},
	} {
		if got := sameTrack(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: sameTrack = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestChooserListAndPlayList(t *testing.T) {
	sys, ext := newSrc(), newSrc()
	sys.listTotal, ext.listTotal = 1, 2
	on := false
	c := NewChooser(sys, ext, func() bool { return on })
	defer c.Close()
	req := protocol.ListRequest{Kind: protocol.ListIndex}
	if l := c.List(req); l.Total != 1 {
		t.Fatalf("list from the system player: %+v", l)
	}
	play := protocol.Command{ID: protocol.CmdPlayList, Rev: 1}
	if err := c.Do(play); err == nil || len(sys.cmds) != 0 {
		t.Fatalf("play-list on the system source: err=%v cmds=%d", err, len(sys.cmds))
	}
	on = true
	if l := c.List(req); l.Total != 2 {
		t.Fatalf("list from the extension: %+v", l)
	}
	if a := c.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Offset: 3}); a.Pending != 2 || a.Offset != 3 {
		t.Fatalf("covers from the extension: %+v", a)
	}
	if err := c.Do(play); err != nil || len(ext.cmds) != 1 {
		t.Fatalf("play-list on ext: err=%v cmds=%d", err, len(ext.cmds))
	}
}

func TestChooserTrackCommandsGoOnlyToTheExtension(t *testing.T) {
	for _, id := range []byte{protocol.CmdPlayTrack, protocol.CmdQueueTrack} {
		sys, ext := newSrc(), newSrc()
		connected := true
		c := NewChooser(sys, ext, func() bool { return connected })
		defer c.Close()
		cmd := protocol.Command{ID: id, TrackID: "4uLU6hMCjMI75M1A2tKUQC"}
		if err := c.Do(cmd); err != nil || len(ext.cmds) != 1 || len(sys.cmds) != 0 {
			t.Fatalf("command %#x with the extension: %v ext=%d sys=%d", id, err, len(ext.cmds), len(sys.cmds))
		}
		connected = false
		if err := c.Do(cmd); !errors.Is(err, ErrUnsupported) || len(sys.cmds) != 0 || len(ext.cmds) != 1 {
			t.Fatalf("command %#x on the system source: err=%v sys=%d", id, err, len(sys.cmds))
		}
	}
}

func TestChooserVolumeAndQueueEditGoOnlyToTheExtension(t *testing.T) {
	for _, cmd := range []protocol.Command{
		{ID: protocol.CmdVolume, Arg: 40},
		{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpRemove, QueueRev: 1},
	} {
		sys, ext := newSrc(), newSrc()
		connected := true
		c := NewChooser(sys, ext, func() bool { return connected })
		defer c.Close()
		if err := c.Do(cmd); err != nil || len(ext.cmds) != 1 || len(sys.cmds) != 0 {
			t.Fatalf("command %#x with the extension: %v ext=%d sys=%d", cmd.ID, err, len(ext.cmds), len(sys.cmds))
		}
		connected = false
		if err := c.Do(cmd); !errors.Is(err, ErrUnsupported) || len(sys.cmds) != 0 || len(ext.cmds) != 1 {
			t.Fatalf("command %#x on the system source: err=%v sys=%d", cmd.ID, err, len(sys.cmds))
		}
	}
}

func TestChooserSearchCommandsGoOnlyToTheExtension(t *testing.T) {
	for _, cmd := range []protocol.Command{
		{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: "dune"},
		{ID: protocol.CmdSearchPlay, SearchRev: 1, Track: protocol.PlayFromTop, Action: protocol.SearchActPlay},
	} {
		sys, ext := newSrc(), newSrc()
		connected := true
		c := NewChooser(sys, ext, func() bool { return connected })
		defer c.Close()
		if err := c.Do(cmd); err != nil || len(ext.cmds) != 1 || len(sys.cmds) != 0 {
			t.Fatalf("command %#x with the extension: %v ext=%d sys=%d", cmd.ID, err, len(ext.cmds), len(sys.cmds))
		}
		connected = false
		if err := c.Do(cmd); !errors.Is(err, ErrUnsupported) || len(sys.cmds) != 0 || len(ext.cmds) != 1 {
			t.Fatalf("command %#x on the system source: err=%v sys=%d", cmd.ID, err, len(sys.cmds))
		}
	}
}
