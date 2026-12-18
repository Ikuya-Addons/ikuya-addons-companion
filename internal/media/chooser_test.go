package media

import (
	"errors"
	"math/rand"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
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

// answerOf names the source a chooser answered from, by what its state shows:
// the extension, the connection on its own, the connection merged with the
// system session (the system's album with the connection's track id) or the
// system session alone.
func answerOf(st protocol.State) string {
	switch {
	case st.Album == "ext":
		return "ext"
	case st.Album == "web":
		return "web"
	case st.Album == "sys" && st.TrackID != "":
		return "merge"
	case st.Album == "sys":
		return "system"
	}
	return "?" + st.Album
}

func webSources(extConnected, webUsable, any bool, app string, sysPlays, webPlays, extPlays bool) (Sources, *fakeSrc, *fakeSrc, *fakeSrc) {
	sys, ext, web := newSrc(), newSrc(), newSrc()
	sys.appID, ext.appID, web.appID = app, "ext", "web"
	song := protocol.State{Title: "Song", Artist: "Band"}
	sys.state, ext.state, web.state = song, song, song
	sys.state.Album, ext.state.Album, web.state.Album = "sys", "ext", "web"
	web.state.TrackID = "4uLU6hMCjMI75M1A2tKUQC"
	sys.state.Playing, ext.state.Playing, web.state.Playing = sysPlays, extPlays, webPlays
	return Sources{
		System: sys, Ext: ext, Web: web,
		ExtConnected:  func() bool { return extConnected },
		WebUsable:     func() bool { return webUsable },
		WebFollowsAny: func() bool { return any },
	}, sys, ext, web
}

func TestChooserPriority(t *testing.T) {
	rows := []struct {
		name         string
		extConnected bool
		webUsable    bool
		followAny    bool
		app          string
		sysPlays     bool
		webPlays     bool
		extPlays     bool
		want         string
	}{
		{"extension connected, Spotify app, web usable, this PC", true, true, false, "Spotify.exe", true, true, true, "ext"},
		{"extension connected, no session, web usable, any", true, true, true, "", false, true, true, "ext"},
		{"extension connected, other app idle, web usable, any", true, true, true, "vlc.exe", false, false, false, "ext"},
		{"extension connected but other app plays, web usable, this PC", true, true, false, "vlc.exe", true, false, false, "system"},
		{"extension connected but other app plays, web playing, any", true, true, true, "vlc.exe", true, true, false, "web"},
		{"extension disconnected, Spotify app, this PC", false, true, false, "Spotify.exe", true, true, false, "merge"},
		{"extension disconnected, Spotify app paused, this PC", false, true, false, "Spotify.exe", false, false, false, "merge"},
		{"extension disconnected, other app plays, this PC", false, true, false, "vlc.exe", true, true, false, "system"},
		{"extension disconnected, no session, this PC", false, true, false, "", false, true, false, "system"},
		{"extension disconnected, other app plays, web paused, any", false, true, true, "vlc.exe", true, false, false, "system"},
		{"extension disconnected, other app plays, web playing, any", false, true, true, "vlc.exe", true, true, false, "web"},
		{"extension disconnected, nothing plays, any", false, true, true, "vlc.exe", false, false, false, "web"},
		{"extension disconnected, no session, any", false, true, true, "", false, false, false, "web"},
		{"extension disconnected, Spotify app plays, web paused, any", false, true, true, "Spotify.exe", true, false, false, "system"},
		{"extension disconnected, Spotify app plays, web playing, any", false, true, true, "Spotify.exe", true, true, false, "web"},
		{"web unusable, Spotify app, this PC", false, false, false, "Spotify.exe", true, true, false, "system"},
		{"web unusable, nothing local, any", false, false, true, "", false, true, false, "system"},
		{"web unusable, extension connected, Spotify app", true, false, false, "Spotify.exe", true, false, true, "ext"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, _, _, _ := webSources(r.extConnected, r.webUsable, r.followAny, r.app, r.sysPlays, r.webPlays, r.extPlays)
			c := NewChooserOf(s)
			defer c.Close()
			if got := answerOf(c.State(time.Time{})); got != r.want {
				t.Fatalf("answered from %s, want %s", got, r.want)
			}
		})
	}
}

func TestChooserSendsCommandsToTheAnsweringSource(t *testing.T) {
	// Merged: transport goes to the system session, a like to the connection.
	s, sys, _, web := webSources(false, true, false, "Spotify.exe", true, true, false)
	c := NewChooserOf(s)
	defer c.Close()
	if err := c.Do(protocol.Command{ID: protocol.CmdNext}); err != nil || len(sys.cmds) != 1 || len(web.cmds) != 0 {
		t.Fatalf("next: err=%v sys=%d web=%d", err, len(sys.cmds), len(web.cmds))
	}
	if err := c.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}); err != nil || len(sys.cmds) != 1 || len(web.cmds) != 1 {
		t.Fatalf("like: err=%v sys=%d web=%d", err, len(sys.cmds), len(web.cmds))
	}
	// System alone: connection-only commands are refused.
	s, sys, _, web = webSources(false, false, false, "Spotify.exe", true, true, false)
	c2 := NewChooserOf(s)
	defer c2.Close()
	for _, id := range []byte{protocol.CmdLike, protocol.CmdVolume, protocol.CmdSearch, protocol.CmdPlayTrack} {
		if err := c2.Do(protocol.Command{ID: id}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("command %#x: err=%v", id, err)
		}
	}
	if len(sys.cmds) != 0 || len(web.cmds) != 0 {
		t.Fatalf("refused commands reached a source: sys=%d web=%d", len(sys.cmds), len(web.cmds))
	}
}

func TestChooserWebCoverInAnyMode(t *testing.T) {
	s, sys, _, _ := webSources(false, true, true, "vlc.exe", false, false, false)
	sys.cover, sys.coverGen = []byte{1}, 3
	webImg, webGen := []byte{9, 9}, uint64(1)
	s.WebCover = func() ([]byte, uint64) { return webImg, webGen }
	c := NewChooserOf(s)
	defer c.Close()
	img, g1 := c.Cover()
	if len(img) != 2 || img[0] != 9 || g1 == 0 {
		t.Fatalf("any mode: want the web cover, got %v gen %d", img, g1)
	}
	if _, g := c.Cover(); g != g1 {
		t.Fatalf("a stable cover must keep its generation: %d vs %d", g, g1)
	}
	webImg, webGen = []byte{8}, 2
	if img, g := c.Cover(); img[0] != 8 || g <= g1 {
		t.Fatalf("a new web cover must grow the generation: %v %d", img, g)
	}
	_, g2 := c.Cover()
	// Another app starts playing and the connection is not: the system cover
	// takes over, with a larger generation.
	sys.state.Playing = true
	if img, g := c.Cover(); len(img) != 1 || img[0] != 1 || g <= g2 {
		t.Fatalf("system cover after the switch: %v %d (was %d)", img, g, g2)
	}
	// No web cover func or no image: none.
	s2, _, _, _ := webSources(false, true, true, "", false, false, false)
	c2 := NewChooserOf(s2)
	defer c2.Close()
	if img, _ := c2.Cover(); img != nil {
		t.Fatalf("no WebCover: got %v", img)
	}
	// This PC mode merged: the system's cover.
	s3, sys3, _, _ := webSources(false, true, false, "Spotify.exe", true, true, false)
	sys3.cover, sys3.coverGen = []byte{5}, 1
	s3.WebCover = func() ([]byte, uint64) { return []byte{7}, 1 }
	c3 := NewChooserOf(s3)
	defer c3.Close()
	if img, _ := c3.Cover(); len(img) != 1 || img[0] != 5 {
		t.Fatalf("this PC mode: want the system cover, got %v", img)
	}
}

func TestChooserDoesNotFlapOnOneFailure(t *testing.T) {
	s, _, _, _ := webSources(false, true, false, "Spotify.exe", true, true, false)
	usable := true
	asked := 0
	s.WebUsable = func() bool { asked++; return usable }
	c := NewChooserOf(s)
	defer c.Close()
	var lines []string
	LogSwitches(c, func(f string, a ...any) { lines = append(lines, f) })
	step := func(wantUsable bool, want string) {
		t.Helper()
		usable = wantUsable
		before := asked
		for range 3 {
			if got := answerOf(c.State(time.Time{})); got != want {
				t.Fatalf("usable=%v: answered from %s, want %s", wantUsable, got, want)
			}
		}
		if asked <= before {
			t.Fatal("the chooser did not ask WebUsable")
		}
	}
	step(true, "merge")
	step(false, "system") // the connection says so: followed at once, nothing cached
	step(true, "merge")
	step(true, "merge")
	if len(lines) != 2 {
		t.Fatalf("want one log line per switch (2), got %d: %v", len(lines), lines)
	}
}

func TestChooserLogsEachSwitchOnce(t *testing.T) {
	s, _, _, _ := webSources(true, true, false, "Spotify.exe", true, true, true)
	ext := true
	s.ExtConnected = func() bool { return ext }
	c := NewChooserOf(s)
	defer c.Close()
	var lines []string
	LogSwitches(c, func(f string, a ...any) { lines = append(lines, f) })
	c.State(time.Time{})
	ext = false
	for range 3 {
		c.State(time.Time{})
	}
	if len(lines) != 1 || lines[0] != "player: answering from the Spotify account connection" {
		t.Fatalf("lines: %v", lines)
	}
}

func TestChooserClosesTheSystemOnly(t *testing.T) {
	s, sys, ext, web := webSources(false, true, false, "Spotify.exe", true, true, false)
	c := NewChooserOf(s)
	c.Close()
	c.Close()
	if sys.closed != 2 || ext.closed != 0 || web.closed != 0 {
		t.Fatalf("closed sys=%d ext=%d web=%d", sys.closed, ext.closed, web.closed)
	}
}

func TestChooserMergesWebChanges(t *testing.T) {
	s, _, _, web := webSources(false, true, false, "Spotify.exe", true, true, false)
	c := NewChooserOf(s)
	defer c.Close()
	web.tick()
	select {
	case <-c.Changes():
	case <-time.After(2 * time.Second):
		t.Fatal("no tick from the connection")
	}
}

func TestChooserWithWebTicksOnSystemChangeAndNudges(t *testing.T) {
	s, sys, _, _ := webSources(false, true, false, "Spotify.exe", true, true, false)
	nudged := make(chan struct{}, 2)
	s.OnLocalChange = func() { nudged <- struct{}{} }
	c := NewChooserOf(s)
	defer c.Close()
	sys.tick()
	for name, ch := range map[string]<-chan struct{}{"chooser": c.Changes(), "nudge": nudged} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("no %s for a system change", name)
		}
	}
}

// rowSrc is a fake source that names row pictures.
type rowSrc struct {
	*fakeSrc
	asked []protocol.ListRequest
	held  []bool
}

func (c *rowSrc) RowCovers(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	c.asked = append(c.asked, req)
	c.held = append(c.held, held("k"))
	return protocol.RowCoverAnswer{Status: protocol.ListOK, Rev: 3, Offset: req.Offset,
		Rows: []protocol.SongPicture{{Key: "k"}}}
}

var rowReq = protocol.ListRequest{Kind: protocol.ListCovers, Rev: 3, Offset: 12}

func TestChooserRowCoversAsksTheActivePlayer(t *testing.T) {
	ext := &rowSrc{fakeSrc: newSrc()}
	p := NewChooser(newSrc(), ext, func() bool { return true })
	t.Cleanup(func() { _ = p.Close() })
	s, ok := p.(RowCoverSource)
	if !ok {
		t.Fatal("the chooser does not offer row covers")
	}
	a := s.RowCovers(rowReq, func(string) bool { return true })
	if a.Status != protocol.ListOK || len(a.Rows) != 1 || len(ext.asked) != 1 || ext.asked[0] != rowReq || !ext.held[0] {
		t.Fatalf("answer %+v, asked %+v held %v", a, ext.asked, ext.held)
	}
	// A player without row pictures is answered none, echoing the offset.
	q := NewChooser(newSrc(), newSrc(), func() bool { return true })
	t.Cleanup(func() { _ = q.Close() })
	if a := q.(RowCoverSource).RowCovers(rowReq, never); a.Status != protocol.ListNone || a.Offset != rowReq.Offset || len(a.Rows) != 0 {
		t.Fatalf("answer %+v", a)
	}
}

func never(string) bool { return false }
