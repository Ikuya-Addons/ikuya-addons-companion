package media

import (
	"errors"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func sysAndWeb() (*fakeSrc, *fakeSrc) {
	sys, web := newSrc(), newSrc()
	sys.appID = "Spotify.exe"
	sys.state = protocol.State{
		Playing: true, Title: "Song", Artist: "Band", Album: "Record",
		PositionMs: 5000, DurationMs: 200000, CanSeek: true, CanNext: true, CanPrev: true,
	}
	web.state = protocol.State{
		Playing: false, Title: " song", Artist: "BAND ", Album: "Other", PositionMs: 1, DurationMs: 9,
		TrackID: "4uLU6hMCjMI75M1A2tKUQC", Liked: true, Shuffle: true, Repeat: 2, Volume: 40,
		CoArtists: "Guest", CanLike: true, CanShuffle: true, CanRepeat: true,
		CanPlayTrack: true, CanVolume: true, CanQueueEdit: true, CanSearch: true,
		QueueRev: 4, LibraryRev: 5, SearchRev: 6,
	}
	return sys, web
}

func TestMergeTakesPlaybackFromSystemAndExtrasFromWeb(t *testing.T) {
	sys, web := sysAndWeb()
	m := NewMerge(sys, web, nil)
	defer m.Close()
	got := m.State(time.Time{})
	want := sys.state
	want.TrackID, want.Liked, want.Shuffle, want.Repeat, want.Volume = web.state.TrackID, true, true, 2, 40
	want.CoArtists, want.CanLike, want.CanShuffle, want.CanRepeat = "Guest", true, true, true
	want.CanPlayTrack, want.CanVolume, want.CanQueueEdit, want.CanSearch = true, true, true, true
	want.QueueRev, want.LibraryRev, want.SearchRev = 4, 5, 6
	if got != want {
		t.Fatalf("merged state\n got %+v\nwant %+v", got, want)
	}
	if m.AppID() != "Spotify.exe" {
		t.Fatalf("AppID %q", m.AppID())
	}
	web.queue, web.rev = []protocol.QueueTrack{{}}, 9
	if q, rev := m.Queue(); len(q) != 1 || rev != 9 {
		t.Fatalf("queue from web: %v %d", q, rev)
	}
	web.listTotal = 7
	if l := m.List(protocol.ListRequest{Kind: protocol.ListIndex}); l.Total != 7 {
		t.Fatalf("list from web: %+v", l)
	}
	if a := m.Covers(protocol.ListRequest{Kind: protocol.ListCovers}); a.Pending != 7 {
		t.Fatalf("covers from web: %+v", a)
	}
}

func TestMergeWithholdsExtrasWhileTracksDiffer(t *testing.T) {
	sys, web := sysAndWeb()
	web.state.Title = "Another"
	m := NewMerge(sys, web, nil)
	defer m.Close()
	got := m.State(time.Time{})
	if got.TrackID != "" || got.Liked || got.CanLike || got.CoArtists != "" || got.Shuffle || got.Repeat != 0 {
		t.Fatalf("track extras leaked: %+v", got)
	}
	if got.Title != "Song" || !got.Playing || got.PositionMs != 5000 {
		t.Fatalf("playback must stay the system's: %+v", got)
	}
	if !got.CanSearch || !got.CanPlayTrack || !got.CanVolume || !got.CanQueueEdit || got.Volume != 40 {
		t.Fatalf("track-independent capabilities were dropped: %+v", got)
	}
}

func TestMergeSameSongRules(t *testing.T) {
	long := "A very long title"
	cases := []struct {
		name                string
		sysTitle, sysArtist string
		webTitle, webArtist string
		want                bool
	}{
		{"featured artist", "Song", "Band, Guest", "Song", "Band", true},
		{"clipped web title", long, "Band", "A very…", "Band", true},
		{"clipped title and featured artist", long, "Band, Guest", "A very…", "Band", true},
		{"different titles", "Song", "Band", "Another", "Band", false},
		{"different artists", "Song", "Band", "Song", "Other", false},
		{"case and space", " SONG ", " band", "song", "BAND ", true},
		{"empty web artist", "Song", "Band", "Song", "", false},
		{"empty system artist", "Song", "", "Song", "Band", false},
		{"both artists empty", "Song", "", "Song", "", true},
		{"empty system title", "", "Band", "", "Band", false},
	}
	for _, c := range cases {
		sys := protocol.State{Title: c.sysTitle, Artist: c.sysArtist}
		web := protocol.State{Title: c.webTitle, Artist: c.webArtist}
		if got := sameSong(sys, web); got != c.want {
			t.Errorf("%s: sameSong = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMergeKeepsExtrasForFeaturedArtistAndClippedTitle(t *testing.T) {
	sys, web := sysAndWeb()
	sys.state.Artist = "Band, Guest"
	sys.state.Title = "A very long title"
	web.state.Artist = "Band"
	web.state.Title = "A very…"
	m := NewMerge(sys, web, nil)
	defer m.Close()
	got := m.State(time.Time{})
	if got.TrackID != web.state.TrackID || !got.Liked || !got.CanLike {
		t.Fatalf("extras dropped: %+v", got)
	}
}

func TestMergeLikeIsRefusedWhileTracksDiffer(t *testing.T) {
	sys, web := sysAndWeb()
	web.state.Artist = "Someone else"
	m := NewMerge(sys, web, nil)
	defer m.Close()
	err := m.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if len(web.cmds) != 0 || len(sys.cmds) != 0 {
		t.Fatalf("a refused like reached a source: web=%d sys=%d", len(web.cmds), len(sys.cmds))
	}
	web.state.Artist = "Band"
	if err := m.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}); err != nil || len(web.cmds) != 1 {
		t.Fatalf("like on the same track: err=%v web=%d", err, len(web.cmds))
	}
}

func TestMergeRoutesCommands(t *testing.T) {
	for _, id := range []byte{protocol.CmdPlay, protocol.CmdPause, protocol.CmdNext, protocol.CmdPrev, protocol.CmdSeek} {
		sys, web := sysAndWeb()
		m := NewMerge(sys, web, nil)
		if err := m.Do(protocol.Command{ID: id}); err != nil || len(sys.cmds) != 1 || len(web.cmds) != 0 {
			t.Fatalf("command %#x: err=%v sys=%d web=%d", id, err, len(sys.cmds), len(web.cmds))
		}
		m.Close()
	}
	for _, id := range []byte{protocol.CmdShuffle, protocol.CmdRepeat, protocol.CmdVolume, protocol.CmdPlayTrack, protocol.CmdQueueEdit, protocol.CmdSearch} {
		sys, web := sysAndWeb()
		m := NewMerge(sys, web, nil)
		if err := m.Do(protocol.Command{ID: id}); err != nil || len(sys.cmds) != 0 || len(web.cmds) != 1 {
			t.Fatalf("command %#x: err=%v sys=%d web=%d", id, err, len(sys.cmds), len(web.cmds))
		}
		m.Close()
	}
}

func TestMergeNudgesOnSystemChange(t *testing.T) {
	sys, web := sysAndWeb()
	nudged := make(chan struct{}, 4)
	m := NewMerge(sys, web, func() { nudged <- struct{}{} })
	defer m.Close()
	sys.tick()
	select {
	case <-nudged:
	case <-time.After(2 * time.Second):
		t.Fatal("no nudge for a system change")
	}
	select {
	case <-m.Changes():
	case <-time.After(2 * time.Second):
		t.Fatal("no tick for a system change")
	}
	web.tick()
	select {
	case <-m.Changes():
	case <-time.After(2 * time.Second):
		t.Fatal("no tick for a web change")
	}
	select {
	case <-nudged:
		t.Fatal("a web change nudged")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestMergeCloseClosesNeitherSideAndIsSafeTwice(t *testing.T) {
	sys, web := sysAndWeb()
	m := NewMerge(sys, web, nil)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if sys.closed != 0 || web.closed != 0 {
		t.Fatalf("closed sys=%d web=%d", sys.closed, web.closed)
	}
}

func TestMergeOffersNoLyrics(t *testing.T) {
	sys, web := sysAndWeb()
	m := NewMerge(sys, web, nil)
	defer m.Close()
	ls, ok := m.(LyricsSource)
	if !ok || ls.CanLyrics() {
		t.Fatalf("lyrics: ok=%v", ok)
	}
	if _, err := ls.Lyrics("x"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestMergeRowCoversIsTheConnections(t *testing.T) {
	sys, _ := sysAndWeb()
	web := &rowSrc{fakeSrc: newSrc()}
	m := NewMerge(sys, web, nil)
	t.Cleanup(func() { _ = m.Close() })
	a := m.(RowCoverSource).RowCovers(rowReq, func(string) bool { return false })
	if a.Status != protocol.ListOK || len(web.asked) != 1 || web.asked[0] != rowReq {
		t.Fatalf("answer %+v, asked %+v", a, web.asked)
	}
}
