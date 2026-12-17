package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
)

// fakeDirect is a DirectLink whose answers a test sets before it acts.
type fakeDirect struct {
	mu       sync.Mutex
	calls    []string
	state    string
	reason   string
	stray    bool
	openErr  error
	openTo   string // the state Open leaves the link in; "starting" when empty
	openGate chan struct{}
	disabled bool // set by Disable, cleared by Enable, as in the real link
	starts   int  // times an Open really started Spotify; not among calls, which tests compare
}

func (d *fakeDirect) rec(s string) { d.mu.Lock(); d.calls = append(d.calls, s); d.mu.Unlock() }
func (d *fakeDirect) count(s string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if c == s {
			n++
		}
	}
	return n
}

func (d *fakeDirect) StartPlain() error { d.rec("StartPlain"); return nil }
func (d *fakeDirect) Enable() {
	d.rec("Enable")
	d.mu.Lock()
	d.disabled = false
	d.mu.Unlock()
}

func (d *fakeDirect) Disable() {
	d.rec("Disable")
	d.mu.Lock()
	d.disabled = true
	d.mu.Unlock()
}

func (d *fakeDirect) Open(context.Context) error {
	d.rec("Open")
	d.mu.Lock()
	gate, off := d.openGate, d.disabled
	d.mu.Unlock()
	if off {
		return errors.New("disabled") // the real link returns at once while disabled
	}
	if gate != nil {
		<-gate
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.disabled {
		return errors.New("disabled") // Disable ends an Open that is running
	}
	d.starts++
	d.state = "starting"
	if d.openTo != "" {
		d.state = d.openTo
	}
	return d.openErr
}

func (d *fakeDirect) Close() error {
	d.rec("Close")
	d.mu.Lock()
	d.state = "off"
	d.mu.Unlock()
	return nil
}

func (d *fakeDirect) State() (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state, d.reason
}

func (d *fakeDirect) Stray() bool { d.rec("Stray"); d.mu.Lock(); defer d.mu.Unlock(); return d.stray }

func (d *fakeDirect) order() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.calls, ",")
}

func (d *fakeDirect) set(state, reason string) {
	d.mu.Lock()
	d.state, d.reason = state, reason
	d.mu.Unlock()
}

type directRig struct {
	a       *App
	f       *fake
	d       *fakeDirect
	store   *config.Store
	playing *bool
	mu      sync.Mutex
}

func newDirectApp(t *testing.T, cfg config.Config, state string) *directRig {
	t.Helper()
	r := &directRig{f: newFake(), d: &fakeDirect{state: state}}
	playing := false
	r.playing = &playing
	dp := r.f.deps(t, cfg)
	dp.Direct = r.d
	dp.Playing = func() bool { r.mu.Lock(); defer r.mu.Unlock(); return *r.playing }
	r.a = New(dp)
	r.store = dp.Store
	return r
}

func (r *directRig) setPlaying(v bool) { r.mu.Lock(); *r.playing = v; r.mu.Unlock() }

func (r *directRig) advance(d time.Duration) {
	r.f.mu.Lock()
	r.f.now = r.f.now.Add(d)
	r.f.mu.Unlock()
}

func (r *directRig) tick() { r.a.Tick(); r.a.wait() }

func TestDirectSnapshotShape(t *testing.T) {
	r := newDirectApp(t, config.Config{}, "off")
	b, err := json.Marshal(r.a.Snapshot().Direct)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"state":"off","error":"","autoReopen":true,"armed":false}`; string(b) != want {
		t.Fatalf("got %s want %s", b, want)
	}
}

func TestDirectSnapshotFollowsTheSwitchAndTheLink(t *testing.T) {
	for _, tc := range []struct {
		name         string
		on           bool
		state        string
		reason       string
		want, wantEr string
	}{
		{"switch off", false, "connected", "", "off", ""},
		{"switch on, link not opened yet", true, "off", "", "starting", ""},
		{"starting", true, "starting", "", "starting", ""},
		{"connected", true, "connected", "", "connected", ""},
		{"needs reopen", true, "needsReopen", "", "needsReopen", ""},
		{"failed", true, "failed", "Spotify could not be started.", "failed", "Spotify could not be started."},
		{"unsupported", true, "unsupported", "Spotify was not found on this PC. Install it from spotify.com.", "unsupported", "Spotify was not found on this PC. Install it from spotify.com."},
		{"a starting state carries its reason (the sign-in sentence)", true, "starting", "Sign in to Spotify to finish connecting.", "starting", "Sign in to Spotify to finish connecting."},
	} {
		r := newDirectApp(t, config.Config{SpotifyDirect: tc.on}, tc.state)
		r.d.set(tc.state, tc.reason)
		s := r.a.Snapshot().Direct
		if s.State != tc.want || s.Error != tc.wantEr || !s.AutoReopen {
			t.Errorf("%s: %+v", tc.name, s)
		}
	}
}

func TestDirectAbsentWithoutALink(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{SpotifyDirect: true})
	if s := a.Snapshot().Direct; s.State != "off" {
		t.Fatalf("%+v", s)
	}
	if err := a.Do("setSpotifyDirect", raw(true)); err == nil {
		t.Fatal("an absent link accepted the switch")
	}
	a.StartDirect() // must not panic
	a.wait()
}

func TestTurningOnSavesAndOpens(t *testing.T) {
	r := newDirectApp(t, config.Config{}, "off")
	if err := r.a.Do("setSpotifyDirect", raw(true)); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if !r.store.Get().SpotifyDirect || r.d.count("Open") != 1 {
		t.Fatalf("saved=%v opens=%d", r.store.Get().SpotifyDirect, r.d.count("Open"))
	}
	if r.f.restarts != 1 {
		t.Fatalf("the engine was restarted %d times, want 1", r.f.restarts)
	}
}

func TestTurningOffWhileAttachedNeedsTheConfirmation(t *testing.T) {
	for _, st := range []string{"starting", "connected"} {
		r := newDirectApp(t, config.Config{SpotifyDirect: true}, st)
		err := r.a.Do("setSpotifyDirect", raw(false))
		if err == nil || err.Error() != "Spotify will close." {
			t.Fatalf("%s: err = %v", st, err)
		}
		err = r.a.Do("setSpotifyDirect", raw(map[string]any{"on": false}))
		if err == nil || err.Error() != "Spotify will close." {
			t.Fatalf("%s: object without confirm: err = %v", st, err)
		}
		r.a.wait()
		if !r.store.Get().SpotifyDirect || r.d.count("Close") != 0 {
			t.Fatalf("%s: a refused request changed something", st)
		}
		if err := r.a.Do("setSpotifyDirect", raw(map[string]any{"on": false, "confirm": true})); err != nil {
			t.Fatalf("%s: confirmed: %v", st, err)
		}
		r.a.wait()
		if r.store.Get().SpotifyDirect || r.d.count("Close") != 1 || r.f.restarts != 1 {
			t.Fatalf("%s: saved=%v closes=%d restarts=%d", st, r.store.Get().SpotifyDirect, r.d.count("Close"), r.f.restarts)
		}
	}
}

func TestTurningOffWithNothingAttachedNeedsNoConfirmation(t *testing.T) {
	for _, st := range []string{"needsReopen", "failed", "unsupported", "off"} {
		r := newDirectApp(t, config.Config{SpotifyDirect: true}, st)
		if err := r.a.Do("setSpotifyDirect", raw(false)); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
		r.a.wait()
		if r.store.Get().SpotifyDirect || r.d.count("Close") != 1 {
			t.Fatalf("%s: saved=%v closes=%d", st, r.store.Get().SpotifyDirect, r.d.count("Close"))
		}
	}
}

func TestTurningOffShowsOffAtOnce(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "connected")
	if err := r.a.Do("setSpotifyDirect", raw(map[string]any{"on": false, "confirm": true})); err != nil {
		t.Fatal(err)
	}
	if s := r.a.Snapshot().Direct.State; s != "off" {
		t.Fatalf("state = %s", s)
	}
	r.a.wait()
}

func TestSetSpotifyDirectRejectsOtherArguments(t *testing.T) {
	r := newDirectApp(t, config.Config{}, "off")
	for _, arg := range []string{`"yes"`, `3`, `{"on":"x"}`, `null`} {
		if err := r.a.Do("setSpotifyDirect", json.RawMessage(arg)); err == nil {
			t.Errorf("%s accepted", arg)
		}
	}
	r.a.wait()
	if r.store.Get().SpotifyDirect {
		t.Fatal("a bad argument turned the switch on")
	}
}

func TestDirectReopenRunsOpenAndOnlyWhileOn(t *testing.T) {
	r := newDirectApp(t, config.Config{}, "off")
	if err := r.a.Do("directReopen", nil); err == nil {
		t.Fatal("reopen accepted with the switch off")
	}
	r.a.wait()
	if r.d.count("Open") != 0 {
		t.Fatal("opened with the switch off")
	}
	_, _ = r.store.Update(func(c *config.Config) { c.SpotifyDirect = true })
	r.d.set("failed", "Spotify could not be started.")
	if err := r.a.Do("directReopen", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.d.count("Open") != 1 {
		t.Fatalf("opens = %d", r.d.count("Open"))
	}
}

func TestAutoReopenSettingPersistsAndShows(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "connected")
	if err := r.a.Do("setSpotifyDirectAutoReopen", raw(false)); err != nil {
		t.Fatal(err)
	}
	if r.store.Get().DirectAutoReopen() || r.a.Snapshot().Direct.AutoReopen {
		t.Fatal("not turned off")
	}
	if err := r.a.Do("setSpotifyDirectAutoReopen", raw(true)); err != nil {
		t.Fatal(err)
	}
	if !r.store.Get().DirectAutoReopen() || !r.a.Snapshot().Direct.AutoReopen {
		t.Fatal("not turned on")
	}
	if err := r.a.Do("setSpotifyDirectAutoReopen", raw("x")); err == nil {
		t.Fatal("a bad argument was accepted")
	}
}

func TestStartDirectOpensOnceWhenOn(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "off")
	r.a.StartDirect()
	r.a.wait()
	if r.d.count("Open") != 1 {
		t.Fatalf("opens = %d", r.d.count("Open"))
	}
	off := newDirectApp(t, config.Config{}, "off")
	off.a.StartDirect()
	off.a.wait()
	if off.d.count("Open") != 0 {
		t.Fatal("opened with the switch off")
	}
}

func TestStartDirectDoesNotBlock(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "off")
	r.d.openGate = make(chan struct{})
	done := make(chan struct{})
	go func() { r.a.StartDirect(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StartDirect waited for Open")
	}
	close(r.d.openGate)
	r.a.wait()
}

func TestAutoReopenRules(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     config.Config
		stray   bool
		playing bool
		state   string
		want    int
	}{
		{"stray, nothing playing", config.Config{SpotifyDirect: true}, true, false, "needsReopen", 1},
		{"stray but playing", config.Config{SpotifyDirect: true}, true, true, "needsReopen", 0},
		{"nothing stray", config.Config{SpotifyDirect: true}, false, false, "needsReopen", 0},
		{"automatic reopen off", config.Config{SpotifyDirect: true, SpotifyDirectNoAutoReopen: true}, true, false, "needsReopen", 0},
		{"switch off", config.Config{}, true, false, "off", 0},
	} {
		r := newDirectApp(t, tc.cfg, tc.state)
		r.d.stray = tc.stray
		r.setPlaying(tc.playing)
		r.advance(time.Minute)
		r.tick()
		if got := r.d.count("Open"); got != tc.want {
			t.Errorf("%s: opens = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAutoReopenIsCheckedAtMostEveryTenSeconds(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "needsReopen")
	r.advance(time.Minute)
	r.tick()
	r.tick()
	r.advance(9 * time.Second)
	r.tick()
	if got := r.d.count("Stray"); got != 1 {
		t.Fatalf("looked at the processes %d times within 9 s", got)
	}
	r.advance(2 * time.Second)
	r.tick()
	if got := r.d.count("Stray"); got != 2 {
		t.Fatalf("looked %d times after 11 s", got)
	}
}

func TestAutoReopenWaitsTwoMinutesAfterAFailedOpen(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "needsReopen")
	r.d.stray = true
	r.d.openErr = errors.New("no")
	r.d.openTo = "failed"
	r.advance(time.Minute)
	r.tick()
	if r.d.count("Open") != 1 {
		t.Fatalf("opens = %d", r.d.count("Open"))
	}
	r.d.set("needsReopen", "")
	r.advance(time.Minute + 50*time.Second)
	r.tick()
	if r.d.count("Open") != 1 {
		t.Fatalf("tried again within two minutes: %d", r.d.count("Open"))
	}
	r.advance(15 * time.Second)
	r.tick()
	if r.d.count("Open") != 2 {
		t.Fatalf("did not try again after two minutes: %d", r.d.count("Open"))
	}
}

func TestAutoReopenAfterASuccessfulOpenHasNoPause(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "needsReopen")
	r.d.stray = true
	r.advance(time.Minute)
	r.tick()
	r.d.set("needsReopen", "")
	r.advance(11 * time.Second)
	r.tick()
	if r.d.count("Open") != 2 {
		t.Fatalf("opens = %d", r.d.count("Open"))
	}
}

func TestAutoReopenDoesNotStackOpens(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "needsReopen")
	r.d.stray = true
	r.d.openGate = make(chan struct{})
	r.advance(time.Minute)
	r.a.Tick()
	waitUntil(t, func() bool { return r.d.count("Open") == 1 })
	r.advance(11 * time.Second)
	r.a.Tick()
	// Let the first Open end; wait covers every worker the second Tick may have
	// started wrongly, and each of those would call Open.
	close(r.d.openGate)
	r.a.wait()
	if r.d.count("Open") != 1 {
		t.Fatalf("a second Open started while one ran: %d", r.d.count("Open"))
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	for range 400 {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestAutomaticUpdateWaitsWhileSpotifyPlaysThroughTheDirectConnection(t *testing.T) {
	r := newDirectApp(t, config.Config{AutoUpdate: true, SpotifyDirect: true}, "connected")
	r.f.status = engine.Status{Phase: engine.Asleep}
	r.tick() // the check finds the release
	r.setPlaying(true)
	r.tick()
	r.tick()
	if r.f.quits != 0 || r.f.count("Fetch") != 0 {
		t.Fatalf("updated while music played: %s", r.f.order())
	}
	r.setPlaying(false)
	r.tick()
	if r.f.quits != 1 {
		t.Fatalf("did not update once nothing played: %s", r.f.order())
	}
}

func TestAutomaticUpdateDoesNotWaitWithoutAnAttachedSpotify(t *testing.T) {
	for _, st := range []string{"off", "needsReopen", "failed", "unsupported"} {
		r := newDirectApp(t, config.Config{AutoUpdate: true, SpotifyDirect: true}, st)
		r.f.status = engine.Status{Phase: engine.Asleep}
		r.setPlaying(true)
		r.tick()
		r.tick()
		if r.f.quits != 1 {
			t.Errorf("%s: waited for music that is not ours: %s", st, r.f.order())
		}
	}
}

func TestTurningOffThenOnClosesBeforeItOpensAndNeverLeavesTheLinkDisabled(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "connected")
	if err := r.a.Do("setSpotifyDirect", raw(map[string]any{"on": false, "confirm": true})); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Do("setSpotifyDirect", raw(true)); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	calls := strings.Split(r.d.order(), ",")
	at := func(name string) int { return slices.Index(calls, name) }
	if at("Disable") < 0 || at("Disable") > at("Enable") || at("Close") < 0 || at("Close") > at("Open") || at("Enable") > at("Open") {
		t.Fatalf("calls = %v", calls)
	}
}

func TestUpdateConfirmationNames(t *testing.T) {
	for _, tc := range []struct {
		name        string
		phase       engine.Phase
		direct      string
		wantConfirm bool
		wantNote    string
	}{
		{"game linked only", engine.Linked, "off", true, ""},
		{"Spotify attached only", engine.Asleep, "connected", true, "Spotify will close."},
		{"Spotify starting only", engine.Asleep, "starting", true, "Spotify will close."},
		{"both", engine.Linked, "connected", true, "Spotify will close."},
		{"neither", engine.Asleep, "needsReopen", false, ""},
	} {
		r := newDirectApp(t, config.Config{SpotifyDirect: true}, tc.direct)
		r.f.status = engine.Status{Phase: tc.phase}
		r.tick() // finds the release
		err := r.a.Do("startUpdate", nil)
		r.a.wait()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		u := r.a.Snapshot().Update
		if u.NeedsConfirm != tc.wantConfirm || strings.Contains(u.ConfirmText, msgSpotifyWillClose) != (tc.wantNote != "") {
			t.Errorf("%s: needsConfirm=%v text=%q", tc.name, u.NeedsConfirm, u.ConfirmText)
		}
		if tc.wantConfirm && r.f.count("Fetch") != 0 {
			t.Errorf("%s: installed without asking", tc.name)
		}
		if tc.wantConfirm {
			if err := r.a.Do("confirmUpdate", nil); err != nil {
				t.Fatal(err)
			}
			r.a.wait()
			if r.f.count("Fetch") != 1 {
				t.Errorf("%s: the confirmed update did not run", tc.name)
			}
		}
	}
}

func TestConfirmationClearsWhenNothingWouldClose(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "connected")
	r.f.status = engine.Status{Phase: engine.Asleep}
	r.tick()
	_ = r.a.Do("startUpdate", nil)
	r.d.set("needsReopen", "")
	r.tick()
	if r.a.Snapshot().Update.NeedsConfirm {
		t.Fatal("the question outlived what it asked about")
	}
}

func TestReopenThatReadTheSwitchBeforeTurnOffStartsNothing(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "needsReopen")
	// The turn-off holds the lock the reopen needs; the reopen was called first.
	r.a.directSwitch.Lock()
	done := make(chan error, 1)
	go func() { done <- r.a.Do("directReopen", nil) }()
	_, _ = r.store.Update(func(c *config.Config) { c.SpotifyDirect = false })
	r.d.Disable()
	r.a.directSwitch.Unlock()
	if err := <-done; err == nil {
		t.Fatal("a reopen was accepted after the turn-off")
	}
	r.a.wait()
	if r.d.count("Enable") != 0 || r.d.count("Open") != 0 {
		t.Fatalf("the reopen undid the turn-off: %s", r.d.order())
	}
}

func TestOffThenOnDoesNotPauseAutomaticReopening(t *testing.T) {
	r := newDirectApp(t, config.Config{SpotifyDirect: true}, "needsReopen")
	r.d.stray = true
	// An Open that was refused or cancelled returns an error and leaves the link off.
	r.d.openErr = errors.New("cancelled")
	r.d.openTo = "off"
	r.advance(time.Minute)
	r.tick()
	if r.d.count("Open") != 1 {
		t.Fatalf("opens = %d", r.d.count("Open"))
	}
	r.d.set("needsReopen", "")
	r.advance(11 * time.Second)
	r.tick()
	if r.d.count("Open") != 2 {
		t.Fatalf("a refused Open paused automatic reopening: opens = %d", r.d.count("Open"))
	}
}
