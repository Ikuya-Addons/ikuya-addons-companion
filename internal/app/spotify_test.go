package app

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

// fakeLink is a SpotifyLink whose answers a test sets before it acts.
type fakeLink struct {
	mu       sync.Mutex
	calls    []string
	running  bool
	startErr error
	opErr    error
	status   spicetify.Status
	present  bool
	current  bool
	found    bool
}

func (l *fakeLink) rec(s string) { l.mu.Lock(); l.calls = append(l.calls, s); l.mu.Unlock() }
func (l *fakeLink) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.calls {
		if c == s {
			n++
		}
	}
	return n
}

func (l *fakeLink) Start() error {
	l.rec("Start")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.startErr != nil {
		return l.startErr
	}
	l.running = true
	return nil
}
func (l *fakeLink) Stop()         { l.rec("Stop"); l.mu.Lock(); l.running = false; l.mu.Unlock() }
func (l *fakeLink) Running() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.running }
func (l *fakeLink) Status() spicetify.Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}
func (l *fakeLink) Forget() error { l.rec("Forget"); return l.opErr }
func (l *fakeLink) Install() error {
	l.rec("Install")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.opErr == nil {
		l.present, l.current = true, true
	}
	return l.opErr
}
func (l *fakeLink) Remove() error {
	l.rec("Remove")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.opErr == nil {
		l.present, l.current = false, false
	}
	return l.opErr
}
func (l *fakeLink) Installed() (bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.present, l.current
}
func (l *fakeLink) Found() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.found }

func newLinkedApp(t *testing.T, l *fakeLink, cfg config.Config) (*App, *config.Store, *fake) {
	t.Helper()
	f := newFake()
	d := f.deps(t, cfg)
	d.Spotify = l
	return New(d), d.Store, f
}

func TestSpotifyStates(t *testing.T) {
	paired := spicetify.Status{Port: 47611, Paired: true}
	cases := []struct {
		name  string
		cfg   bool
		l     *fakeLink
		state string
		code  string
	}{
		{"off", false, &fakeLink{found: true, present: true, running: true, status: spicetify.Status{Code: "ABC234"}}, "off", ""},
		{"portsBusy", true, &fakeLink{found: true, present: true, startErr: errors.New("busy")}, "portsBusy", ""},
		{"mismatch wins over connected", true, &fakeLink{running: true, found: true, present: true, status: spicetify.Status{Port: 47611, Paired: true, Connected: true, ProtoMismatch: "extension"}}, "mismatch", ""},
		{"connected", true, &fakeLink{running: true, status: spicetify.Status{Port: 47611, Paired: true, Connected: true}}, "connected", ""},
		{"notFound", true, &fakeLink{running: true, status: spicetify.Status{Port: 47611, Code: "ABC234"}}, "notFound", ""},
		{"notInstalled", true, &fakeLink{running: true, found: true, status: spicetify.Status{Port: 47611, Code: "ABC234"}}, "notInstalled", ""},
		{"pairing", true, &fakeLink{running: true, found: true, present: true, current: true, status: spicetify.Status{Port: 47611, Code: "ABC234"}}, "pairing", "ABC234"},
		{"waiting", true, &fakeLink{running: true, found: true, present: true, current: true, status: paired}, "waiting", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mode := config.ModeNative
			if c.cfg {
				mode = config.ModeSpicetify
			}
			a, _, _ := newLinkedApp(t, c.l, config.Config{SpotifyMode: mode})
			a.wait()
			sp := a.Snapshot().Spotify
			if sp.State != c.state || sp.Code != c.code || sp.Enabled != c.cfg {
				t.Fatalf("state %q code %q enabled %v, want %q %q %v", sp.State, sp.Code, sp.Enabled, c.state, c.code, c.cfg)
			}
			if len(sp.Commands) != 2 || sp.Commands[0] != "spicetify config extensions wowify.js" || sp.Commands[1] != "spicetify apply" {
				t.Errorf("commands = %v", sp.Commands)
			}
			if len(sp.RemoveCommands) != 2 || sp.RemoveCommands[0] != "spicetify config extensions wowify.js-" || sp.RemoveCommands[1] != "spicetify apply" {
				t.Errorf("removeCommands = %v", sp.RemoveCommands)
			}
		})
	}
}

func TestSpotifyMismatchNamesTheSide(t *testing.T) {
	l := &fakeLink{running: true, status: spicetify.Status{ProtoMismatch: "companion"}}
	a, _, _ := newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	if sp := a.Snapshot().Spotify; sp.State != "mismatch" || sp.Mismatch != "companion" {
		t.Fatalf("%+v", sp)
	}
}

func TestSpotifyPortAndFlags(t *testing.T) {
	l := &fakeLink{running: true, found: true, present: true, current: false, status: spicetify.Status{Port: 47612, Paired: true}}
	a, _, _ := newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	sp := a.Snapshot().Spotify
	if sp.Port != 47612 || !sp.Found || !sp.Installed || sp.Current {
		t.Fatalf("%+v", sp)
	}
}

func TestSpotifyNilLinkIsOff(t *testing.T) {
	f := newFake()
	d := f.deps(t, config.Config{SpotifyMode: config.ModeSpicetify})
	a := New(d)
	if sp := a.Snapshot().Spotify; sp.State != "off" || sp.Enabled {
		t.Fatalf("%+v", sp)
	}
	if err := a.Do("setSpotifyMode", raw(map[string]any{"mode": "native"})); err != nil {
		t.Errorf("switching modes without a link failed: %v", err)
	}
	if err := a.Do("installExtension", nil); err == nil {
		t.Error("install without a link must fail")
	}
}

func TestEnteringSpicetifyPersistsStartsAndRestarts(t *testing.T) {
	l := &fakeLink{found: true}
	a, store, f := newLinkedApp(t, l, config.Config{})
	if err := a.Do("setSpotifyMode", raw(map[string]any{"mode": "spicetify"})); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if store.Get().Mode() != config.ModeSpicetify || l.count("Start") != 1 || !l.Running() {
		t.Fatalf("mode %q starts %d", store.Get().Mode(), l.count("Start"))
	}
	if f.restarts != 1 {
		t.Errorf("restarts = %d; the engine must reopen its player", f.restarts)
	}
	if got := a.Snapshot().Spotify.State; got != "notInstalled" {
		t.Errorf("state = %q", got)
	}
}

func TestLeavingSpicetifyStopsBeforeRestart(t *testing.T) {
	l := &fakeLink{running: true}
	f := newFake()
	d := f.deps(t, config.Config{SpotifyMode: config.ModeSpicetify})
	d.Spotify = l
	var runningAtRestart []bool
	d.Restart = func() { runningAtRestart = append(runningAtRestart, l.Running()) }
	a := New(d)
	if err := a.Do("setSpotifyMode", raw(map[string]any{"mode": "native"})); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if d.Store.Get().SpicetifyOn() || l.count("Stop") != 1 || l.Running() {
		t.Fatal("not switched off")
	}
	if len(runningAtRestart) != 1 || runningAtRestart[0] {
		t.Errorf("link running at restart: %v; it must be stopped first", runningAtRestart)
	}
	if a.Snapshot().Spotify.State != "off" {
		t.Error("state not off")
	}
}

func TestEnteringSpicetifyWithAStartFailureKeepsTheMode(t *testing.T) {
	l := &fakeLink{startErr: errors.New("ports in use")}
	a, store, f := newLinkedApp(t, l, config.Config{})
	if err := a.Do("setSpotifyMode", raw(map[string]any{"mode": "spicetify"})); err != nil {
		t.Fatalf("the mode changes even though the port is busy: %v", err)
	}
	a.wait()
	sp := a.Snapshot().Spotify
	if !store.Get().SpicetifyOn() || !sp.Enabled || sp.State != "portsBusy" {
		t.Fatalf("%+v", sp)
	}
	if f.restarts != 1 {
		t.Errorf("restarts = %d", f.restarts)
	}
}

func TestSetSpotifyModeRejectsBadArguments(t *testing.T) {
	a, _, _ := newLinkedApp(t, &fakeLink{}, config.Config{})
	for _, arg := range []string{``, `null`, `"spicetify"`, `true`, `{"mode": 3}`, `{}`} {
		if err := a.Do("setSpotifyMode", json.RawMessage(arg)); err == nil {
			t.Errorf("%q was accepted", arg)
		}
	}
}

func TestStartupWithSwitchOnStartsTheLink(t *testing.T) {
	l := &fakeLink{}
	newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	if l.count("Start") != 1 {
		t.Fatalf("starts = %d", l.count("Start"))
	}
	l = &fakeLink{}
	newLinkedApp(t, l, config.Config{})
	if l.count("Start") != 0 {
		t.Fatal("started with the switch off")
	}
}

func TestStartupStartFailureIsLoggedOnceAndShowsPortsBusy(t *testing.T) {
	l := &fakeLink{startErr: errors.New("ports in use")}
	f := newFake()
	d := f.deps(t, config.Config{SpotifyMode: config.ModeSpicetify})
	d.Spotify = l
	var logs int
	d.Log = func(string, ...any) { logs++ }
	a := New(d)
	if logs != 1 || a.Snapshot().Spotify.State != "portsBusy" {
		t.Fatalf("logs %d state %q", logs, a.Snapshot().Spotify.State)
	}
}

func TestInstallExtensionRefreshesFlags(t *testing.T) {
	l := &fakeLink{running: true, found: true, status: spicetify.Status{Port: 47611, Code: "ABC234"}}
	a, _, _ := newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	if s := a.Snapshot().Spotify; s.State != "notInstalled" || s.Installed {
		t.Fatalf("before: %+v", s)
	}
	if err := a.Do("installExtension", nil); err != nil {
		t.Fatal(err)
	}
	if l.count("Install") != 1 {
		t.Fatal("Install not called")
	}
	if s := a.Snapshot().Spotify; s.State != "pairing" || !s.Installed || !s.Current {
		t.Fatalf("after: %+v", s)
	}
}

func TestInstallExtensionErrorIsReturned(t *testing.T) {
	l := &fakeLink{found: true, opErr: errors.New("disk full")}
	a, _, _ := newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	if err := a.Do("installExtension", nil); err == nil {
		t.Fatal("expected the error")
	}
}

func TestRemoveExtensionRefreshesFlags(t *testing.T) {
	l := &fakeLink{running: true, found: true, present: true, current: true, status: spicetify.Status{Port: 47611, Paired: true}}
	a, _, _ := newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	if err := a.Do("removeExtension", nil); err != nil {
		t.Fatal(err)
	}
	if s := a.Snapshot().Spotify; s.Installed || s.State != "notInstalled" || l.count("Remove") != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestForgetExtensionCallsThrough(t *testing.T) {
	l := &fakeLink{running: true, found: true, present: true, current: true, status: spicetify.Status{Paired: true}}
	a, _, _ := newLinkedApp(t, l, config.Config{SpotifyMode: config.ModeSpicetify})
	if err := a.Do("forgetExtension", nil); err != nil || l.count("Forget") != 1 {
		t.Fatalf("err %v forgets %d", err, l.count("Forget"))
	}
	l.opErr = errors.New("cannot save")
	if err := a.Do("forgetExtension", nil); err == nil {
		t.Error("expected the error")
	}
}

func TestSpotifyActionsDoNotOverlap(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{})
	l := &blockingLink{fakeLink: fakeLink{found: true}, gate: gate, started: started}
	a, _, _ := newLinkedApp(t, &l.fakeLink, config.Config{SpotifyMode: config.ModeSpicetify})
	a.d.Spotify = l
	done := make(chan struct{})
	go func() { _ = a.Do("installExtension", nil); close(done) }()
	<-started
	second := make(chan struct{})
	go func() { _ = a.Do("removeExtension", nil); close(second) }()
	select {
	case <-second:
		t.Fatal("remove ran while install was still running")
	default:
	}
	close(gate)
	<-done
	<-second
	if l.overlap {
		t.Fatal("actions overlapped")
	}
}

type blockingLink struct {
	fakeLink
	gate    chan struct{}
	started chan struct{}
	inside  int
	overlap bool
}

func (b *blockingLink) enter() {
	b.mu.Lock()
	b.inside++
	if b.inside > 1 {
		b.overlap = true
	}
	b.mu.Unlock()
}
func (b *blockingLink) leave() { b.mu.Lock(); b.inside--; b.mu.Unlock() }
func (b *blockingLink) Install() error {
	b.enter()
	defer b.leave()
	close(b.started)
	<-b.gate
	return nil
}
func (b *blockingLink) Remove() error { b.enter(); defer b.leave(); return nil }
