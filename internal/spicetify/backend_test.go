package spicetify

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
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
