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
	"github.com/wowify/wowify/companion/internal/spotifydirect"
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
	_, _ = l.store.Update(func(c *config.Config) { c.SpotifyMode = config.ModeSpicetify })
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
	_, _ = l.store.Update(func(c *config.Config) { c.SpotifyMode = config.ModeSpicetify })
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

func TestAccountStandsByUnlessItIsThePickedMode(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"), config.Config{})
	idle := accountStandsBy(store)
	for _, tc := range []struct {
		mode string
		want bool
	}{
		{"", true}, {config.ModeNative, true}, {config.ModeSpicetify, true}, {config.ModeAccount, false},
	} {
		_, _ = store.Update(func(c *config.Config) { c.SpotifyMode = tc.mode })
		if got := idle(); got != tc.want {
			t.Errorf("mode %q: idle=%v, want %v", tc.mode, got, tc.want)
		}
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

func TestWrapPlayerFollowsThePickedMode(t *testing.T) {
	var sys media.Player = stubPlayer{}
	set := func(l *spotifyLink, mode string, direct bool) {
		_, _ = l.store.Update(func(c *config.Config) { c.SpotifyMode, c.SpotifyDirect = mode, direct })
	}

	// Spicetify mode with the direct switch still armed: no direct source.
	l := testLink(t)
	l.direct = newDirectLink(func(string, ...any) {})
	t.Cleanup(l.direct.Shutdown)
	set(l, config.ModeSpicetify, true)
	if got := l.wrapPlayer(sys, nil); got != sys {
		t.Fatal("the direct source was kept outside Native")
	}

	// A running Spicetify listener is not read outside Spicetify mode.
	if err := l.Start(); err != nil {
		t.Fatal(err)
	}
	set(l, config.ModeNative, false)
	if got := l.wrapPlayer(sys, nil); got != sys {
		t.Fatal("the extension was read in Native mode")
	}
	set(l, config.ModeAccount, false)
	if got := l.wrapPlayer(sys, nil); got != sys {
		t.Fatal("the extension was read in Spotify Dev App mode")
	}
}

func TestWrapPlayerGivesTheAccountSourceOnlyInAccountMode(t *testing.T) {
	var sys media.Player = stubPlayer{}
	r := newAcctRig(t, config.Config{SpotifyMode: config.ModeSpicetify})
	l := testLink(t)
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if r.a.Source() == nil {
		t.Fatal("no account source to hide")
	}
	if got := l.wrapPlayer(sys, r.a); got != sys {
		t.Fatal("the account source was given in Spicetify mode")
	}
	_, _ = l.store.Update(func(c *config.Config) { c.SpotifyMode = config.ModeAccount })
	got := l.wrapPlayer(sys, r.a)
	if got == sys {
		t.Fatal("the account source was not given in Spotify Dev App mode")
	}
	_ = got.Close()
}

func TestMigrateSpotifyModeSavesOnceAndLeavesAChosenModeAlone(t *testing.T) {
	probes := 0
	signedIn := func(string) bool { probes++; return true }
	quiet := func(string, ...any) {}
	newStore := func(c config.Config) *config.Store {
		return config.NewStore(filepath.Join(t.TempDir(), "config.json"), c)
	}

	// Both old switches on: Native, saved to the file.
	st := newStore(config.Config{Spicetify: true, SpotifyDirect: true})
	migrateSpotifyMode(st, signedIn, quiet)
	if st.Get().SpotifyMode != config.ModeNative {
		t.Fatalf("mode %q", st.Get().SpotifyMode)
	}
	if probes != 0 {
		t.Error("probed for a login with no Client ID saved")
	}

	// A login and a Client ID, nothing else on: the account.
	st = newStore(config.Config{SpotifyClientID: "id"})
	migrateSpotifyMode(st, signedIn, quiet)
	if st.Get().SpotifyMode != config.ModeAccount || probes != 1 {
		t.Fatalf("mode %q after %d probes", st.Get().SpotifyMode, probes)
	}
	// A second run changes nothing and probes nothing.
	_, _ = st.Update(func(c *config.Config) { c.Spicetify = true })
	migrateSpotifyMode(st, signedIn, quiet)
	if st.Get().SpotifyMode != config.ModeAccount || probes != 1 {
		t.Fatalf("second run: mode %q after %d probes", st.Get().SpotifyMode, probes)
	}

	// A mode the player chose stays.
	st = newStore(config.Config{SpotifyMode: config.ModeSpicetify, SpotifyDirect: true})
	migrateSpotifyMode(st, signedIn, quiet)
	if st.Get().SpotifyMode != config.ModeSpicetify {
		t.Fatalf("mode %q", st.Get().SpotifyMode)
	}
}

type plainLauncher struct {
	spotifydirect.Launcher
	got   []string
	calls int
}

func (p *plainLauncher) StartPlain(exe string) error {
	p.calls++
	p.got = append(p.got, exe)
	return nil
}

func TestStartPlainStartsExactlyTheSpotifyPath(t *testing.T) {
	d := newDirectLink(func(string, ...any) {})
	t.Cleanup(d.Shutdown)
	pl := &plainLauncher{}
	d.launcher = pl
	d.exe = func() (string, bool) { return `C:\Spotify\Spotify.exe`, true }
	if err := d.StartPlain(); err != nil {
		t.Fatal(err)
	}
	if pl.calls != 1 || pl.got[0] != `C:\Spotify\Spotify.exe` {
		t.Fatalf("started %v", pl.got)
	}
	d.exe = func() (string, bool) { return "", false }
	if err := d.StartPlain(); err == nil || pl.calls != 1 {
		t.Fatalf("no Spotify: err=%v calls=%d", err, pl.calls)
	}
}
