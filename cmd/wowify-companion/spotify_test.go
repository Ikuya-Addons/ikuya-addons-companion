package main

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
	"github.com/wowify/wowify/companion/internal/spicetify"
)

type stubPlayer struct{}

func (stubPlayer) State(time.Time) protocol.State          { return protocol.State{} }
func (stubPlayer) Cover() ([]byte, uint64)                 { return nil, 0 }
func (stubPlayer) Queue() ([]protocol.QueueTrack, uint8)   { return nil, 0 }
func (stubPlayer) List(protocol.ListRequest) protocol.List { return protocol.List{} }
func (stubPlayer) Covers(protocol.ListRequest) protocol.CoverAnswer {
	return protocol.CoverAnswer{Status: protocol.ListNone}
}
func (stubPlayer) AppID() string             { return "" }
func (stubPlayer) Changes() <-chan struct{}  { return nil }
func (stubPlayer) Do(protocol.Command) error { return nil }
func (stubPlayer) Close() error              { return nil }

func testLink(t *testing.T) *spotifyLink {
	t.Helper()
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"), config.Config{})
	l := newSpotifyLink(store, func(string, ...any) {})
	l.ports = []int{0} // any free port
	t.Cleanup(l.Stop)
	return l
}

func TestWrapPlayerIsTheSystemPlayerUntilTheLinkRuns(t *testing.T) {
	l := testLink(t)
	var sys media.Player = stubPlayer{}
	if got := l.wrapPlayer(sys, nil); got != sys {
		t.Fatal("wrapped while the link is off")
	}
	if err := l.Start(); err != nil {
		t.Fatal(err)
	}
	got := l.wrapPlayer(sys, nil)
	if got == sys {
		t.Fatal("not wrapped while the link runs")
	}
	_ = got.Close()
	l.Stop()
	if got := l.wrapPlayer(sys, nil); got != sys {
		t.Fatal("wrapped after Stop")
	}
}

func TestSpotifyLinkStartIsIdempotentAndStopFreesIt(t *testing.T) {
	l := testLink(t)
	if l.Running() {
		t.Fatal("running before Start")
	}
	if err := l.Start(); err != nil || !l.Running() {
		t.Fatalf("start: %v", err)
	}
	first := l.server()
	if err := l.Start(); err != nil || l.server() != first {
		t.Fatal("a second Start must keep the first server")
	}
	if l.Status().Port == 0 {
		t.Error("no port in the status")
	}
	l.Stop()
	if l.Running() || l.Status() != (spicetify.Status{}) {
		t.Error("still running after Stop")
	}
}

func TestSpotifyLinkForgetWithoutServerClearsTheHash(t *testing.T) {
	l := testLink(t)
	_, _ = l.store.Update(func(c *config.Config) { c.SpicetifyTokenHash = "abc" })
	if err := l.Forget(); err != nil || l.store.Get().SpicetifyTokenHash != "" {
		t.Fatalf("forget: %v %q", err, l.store.Get().SpicetifyTokenHash)
	}
}

func TestOpenPlayerPutsTheExtensionInFrontWhileTheLinkRuns(t *testing.T) {
	var sys media.Player = stubPlayer{}
	old := newSystemPlayer
	newSystemPlayer = func(string) (media.Player, error) { return sys, nil }
	t.Cleanup(func() { newSystemPlayer = old })

	l := testLink(t)
	got, err := openPlayer("", l, nil)
	if err != nil || got != sys {
		t.Fatalf("link off: got %v, %v; want the system player", got, err)
	}
	if err := l.Start(); err != nil {
		t.Fatal(err)
	}
	got, err = openPlayer("", l, nil)
	if err != nil || got == sys {
		t.Fatalf("link running: the engine would still read only the Windows session (%v)", err)
	}
	_ = got.Close()
}

func TestWrapPlayerPutsTheDirectConnectionInFrontOnlyWhileItsSwitchIsOn(t *testing.T) {
	l := testLink(t)
	l.direct = newDirectLink(func(string, ...any) {})
	t.Cleanup(l.direct.Shutdown)
	var sys media.Player = stubPlayer{}
	if got := l.wrapPlayer(sys, nil); got != sys {
		t.Fatal("wrapped with the switch off")
	}
	_, _ = l.store.Update(func(c *config.Config) { c.SpotifyDirect = true })
	got := l.wrapPlayer(sys, nil)
	if got == sys {
		t.Fatal("not wrapped with the switch on")
	}
	_ = got.Close()
	if l.direct.Connected() {
		t.Fatal("connected before anything was started")
	}
}

func TestDirectPlayingIsFalseWithoutAnyPlayer(t *testing.T) {
	old := newSystemPlayer
	newSystemPlayer = func(string) (media.Player, error) { return stubPlayer{}, nil }
	t.Cleanup(func() { newSystemPlayer = old })
	d := newDirectLink(func(string, ...any) {})
	if d.Playing() {
		t.Fatal("playing with nothing playing")
	}
	d.Shutdown()
	if d.Playing() {
		t.Fatal("playing after shutdown")
	}
}

func TestAccountStandsByWhileEitherExtensionAnswers(t *testing.T) {
	for _, tc := range []struct{ link, direct, want bool }{
		{false, false, false}, {true, false, true}, {false, true, true}, {true, true, true},
	} {
		got := accountIdle(func() bool { return tc.link }, func() bool { return tc.direct })()
		if got != tc.want {
			t.Errorf("link=%v direct=%v: idle=%v", tc.link, tc.direct, got)
		}
	}
	// With no extension running, the real link reports not connected.
	if spicetifyConnected(testLink(t))() {
		t.Fatal("connected with no server")
	}
}

func TestDirectProbeRetriesAFailedSessionOnlyOncePerMinute(t *testing.T) {
	calls := 0
	old := newSystemPlayer
	newSystemPlayer = func(string) (media.Player, error) { calls++; return nil, errors.New("no session") }
	t.Cleanup(func() { newSystemPlayer = old })
	d := newDirectLink(func(string, ...any) {})
	t.Cleanup(d.Shutdown)
	for range 5 {
		if d.Playing() {
			t.Fatal("playing without a session")
		}
	}
	if calls != 1 {
		t.Fatalf("the session was opened %d times", calls)
	}
}
