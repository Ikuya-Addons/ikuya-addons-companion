package spicetify

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// fakeBackend records what a Source asks of it and answers from a table.
type fakeBackend struct {
	mu    sync.Mutex
	asked []askedCmd
	reply func(name string, arg any) (Reply, error)
}

type askedCmd struct {
	name string
	arg  any
}

func (f *fakeBackend) Ask(name string, arg any, _ time.Duration) (Reply, error) {
	f.mu.Lock()
	f.asked = append(f.asked, askedCmd{name, arg})
	f.mu.Unlock()
	if f.reply != nil {
		return f.reply(name, arg)
	}
	return Reply{}, nil
}

func (f *fakeBackend) last() askedCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.asked) == 0 {
		return askedCmd{}
	}
	return f.asked[len(f.asked)-1]
}

const goodID = "4cOdK2wGLETKBW3PvgPWqT"

func TestSourceDrivenByABackend(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	fb := &fakeBackend{reply: func(name string, _ any) (Reply, error) {
		if name == "tracks" {
			return Reply{Tracks: &TrackPage{Total: 2, Rows: []TrackRow{
				{Title: "One", Artist: "A", DurationMs: 1000, TrackID: goodID},
				{Title: "Two", Artist: "B", DurationMs: 2000},
			}}}, nil
		}
		return Reply{}, nil
	}}
	if src.Connected() {
		t.Fatal("connected before Attach")
	}
	detach := src.Attach(fb)
	if !src.Connected() {
		t.Fatal("not connected after Attach")
	}
	src.PushState(fb, PlayState{
		Playing: true, Title: "Song", Artist: "Artist", DurationMs: 5000,
		TrackID: goodID, CanSeek: true, CanLike: true, CanPlayTrack: true,
	})
	st := src.State(time.Now())
	if st.Title != "Song" || st.TrackID != goodID || !st.CanSeek || !st.CanLike || !st.CanPlayTrack || !st.Playing {
		t.Fatalf("state %+v", st)
	}
	if err := src.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}); err != nil {
		t.Fatal(err)
	}
	if got := fb.last(); got.name != "like" || got.arg != true {
		t.Fatalf("backend asked %+v", got)
	}

	src.PushLibrary(fb, []Row{{Kind: protocol.RowPlaylist, Name: "Mix", Sub: "me", Count: 2, URI: "spotify:playlist:p1"}})
	l := src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: 1})
	if l.Status != protocol.ListOK || len(l.Index) != 1 || l.Index[0].Name != "Mix" {
		t.Fatalf("list %+v", l)
	}
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 1, Item: 0}
	src.List(req)
	deadline := time.Now().Add(5 * time.Second)
	for {
		l = src.List(req)
		if l.Status == protocol.ListOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("page never arrived: %+v", l)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(l.Tracks) != 2 || l.Tracks[0].Title != "One" || l.Total != 2 {
		t.Fatalf("page %+v", l)
	}

	detach()
	if src.Connected() {
		t.Fatal("connected after detach")
	}
	if err := src.Do(protocol.Command{ID: protocol.CmdPlay}); err == nil {
		t.Fatal("Do succeeded with no backend")
	}
}

func TestBackendRefusalAndStalePushes(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	refuse := fmt.Errorf("no: %w", media.ErrUnsupported)
	a := &fakeBackend{reply: func(string, any) (Reply, error) { return Reply{Err: refuse}, nil }}
	b := &fakeBackend{}
	src.Attach(a)
	src.PushState(a, PlayState{Title: "A"})
	if err := src.Do(protocol.Command{ID: protocol.CmdPlay}); !errors.Is(err, media.ErrUnsupported) {
		t.Fatalf("refusal: %v", err)
	}
	src.Attach(b)
	src.PushState(a, PlayState{Title: "stale"})
	if src.State(time.Now()).Title == "stale" {
		t.Fatal("a replaced backend's push was kept")
	}
	src.PushState(b, PlayState{Title: "B"})
	if src.State(time.Now()).Title != "B" {
		t.Fatal("current backend's push lost")
	}
}

func TestBackendInputIsValidated(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	fb := &fakeBackend{}
	src.Attach(fb)
	src.PushState(fb, PlayState{Title: "t\x01itle", TrackID: "short", DurationMs: 1 << 60, Repeat: 9})
	st := src.State(time.Now())
	if st.Title != "title" || st.TrackID != "" || st.DurationMs != uint32(maxMs) || st.Repeat != 0 {
		t.Fatalf("state not sanitised: %+v", st)
	}
	src.PushLibrary(fb, []Row{
		{Kind: 99, Name: "bad kind", URI: "spotify:playlist:x"},
		{Kind: protocol.RowAlbum, Name: "no uri"},
		{Kind: protocol.RowAlbum, Name: "ok", URI: "spotify:album:x"},
	})
	l := src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: 1})
	if len(l.Index) != 1 || l.Index[0].Name != "ok" {
		t.Fatalf("library rows %+v", l.Index)
	}
}

func TestAttachNilBackendAttachesNothing(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	detach := src.Attach(nil)
	if detach == nil {
		t.Fatal("nil detach")
	}
	detach()
	if src.Connected() {
		t.Fatal("connected after Attach(nil)")
	}
}

func TestBackendRowsAreValidUTF8(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	fb := &fakeBackend{}
	src.Attach(fb)
	src.PushLibrary(fb, []Row{
		{Kind: protocol.RowPlaylist, Name: "bad\xffname", Sub: "s\xfe", URI: "spotify:playlist:a"},
		{Kind: protocol.RowPlaylist, Name: "uri", URI: "spotify:playlist:\xff"},
	})
	l := src.List(protocol.ListRequest{Kind: protocol.ListIndex, Rev: 1})
	if len(l.Index) != 1 || !utf8.ValidString(l.Index[0].Name) || !utf8.ValidString(l.Index[0].Sub) {
		t.Fatalf("library rows %+v", l.Index)
	}
	items := searchItems([]Row{{Kind: protocol.RowSong, Name: "x\xff", Sub: "\xc3", URI: "spotify:track:" + goodID}})
	if len(items) != 1 || !utf8.ValidString(items[0].name) || !utf8.ValidString(items[0].sub) {
		t.Fatalf("search rows %+v", items)
	}
}

func TestBackendLyricsTimeIsClamped(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	fb := &fakeBackend{reply: func(string, any) (Reply, error) {
		return Reply{Lyrics: &LyricsData{Lines: []protocol.LyricLine{{TimeMs: 1<<32 - 1, Text: "a"}}}}, nil
	}}
	src.Attach(fb)
	src.PushState(fb, PlayState{CanLyrics: true})
	lines, err := src.Lyrics(goodID)
	if err != nil || len(lines) != 1 || int64(lines[0].TimeMs) != maxMs {
		t.Fatalf("lines %+v, err %v", lines, err)
	}
}

func TestLateReplyAfterReplacementIsNotHeld(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	release := make(chan struct{})
	entered := make(chan struct{})
	slow := &fakeBackend{reply: func(string, any) (Reply, error) {
		close(entered)
		<-release
		return Reply{}, nil
	}}
	src.Attach(slow)
	src.PushState(slow, PlayState{Title: "old"})
	done := make(chan error, 1)
	go func() { done <- src.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}) }()
	<-entered
	next := &fakeBackend{}
	src.Attach(next)
	src.PushState(next, PlayState{Title: "new"})
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if st := src.State(time.Now()); st.Liked || st.Title != "new" {
		t.Fatalf("late reply leaked into the new backend's state: %+v", st)
	}
}

// loose holds an interface field whose value cannot be compared.
type loose struct{ x any }

func (loose) Ask(string, any, time.Duration) (Reply, error) { return Reply{}, nil }

func TestUncomparableBackendDoesNotPanic(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	b := loose{x: []int{1}}
	src.Attach(b)
	src.PushState(b, PlayState{Title: "x"}) // must not panic
	if src.State(time.Now()).Title == "x" {
		t.Fatal("push from an uncomparable backend was kept")
	}
}

func TestTouchForgetsHeldCommandsAndTicks(t *testing.T) {
	src := NewSource(time.Now, nil)
	t.Cleanup(func() { _ = src.Close() })
	fb := &fakeBackend{}
	src.Attach(fb)
	src.PushState(fb, PlayState{Playing: true, Title: "Song", Artist: "A", TrackID: goodID, CanShuffle: true, CanVolume: true, HasVolume: true, Volume: 40})
	if err := src.Do(protocol.Command{ID: protocol.CmdShuffle, Arg: 1}); err != nil {
		t.Fatal(err)
	}
	if err := src.Do(protocol.Command{ID: protocol.CmdVolume, Arg: 90}); err != nil {
		t.Fatal(err)
	}
	if st := src.State(time.Now()); !st.Shuffle || st.Volume != 90 {
		t.Fatalf("the acknowledged commands do not show: %+v", st)
	}
	select {
	case <-src.Changes():
	default:
	}
	src.Touch()
	select {
	case <-src.Changes():
	default:
		t.Fatal("Touch did not tick")
	}
	// The player's own report, equal to the one before the commands, is now
	// shown as it is.
	src.PushState(fb, PlayState{Playing: true, Title: "Song", Artist: "A", TrackID: goodID, CanShuffle: true, CanVolume: true, HasVolume: true, Volume: 40})
	if st := src.State(time.Now()); st.Shuffle || st.Volume != 40 {
		t.Fatalf("a held command outlived Touch: %+v", st)
	}
}
