package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

// modeRig is an App with every Spotify connection faked, so a test can see
// which ones a mode switch touched.
type modeRig struct {
	a     *App
	f     *fake
	d     *fakeDirect
	l     *fakeLink
	acc   *fakeAccount
	c     *fakeCLI
	store *config.Store
	path  string
}

// newModeRig starts in cfg's mode with the direct link in directState.
func newModeRig(t *testing.T, cfg config.Config, directState string) *modeRig {
	t.Helper()
	r := &modeRig{
		f:   newFake(),
		d:   &fakeDirect{state: directState},
		l:   &fakeLink{found: true, present: true, current: true},
		acc: &fakeAccount{status: AccountStatus{State: "connected", Name: "Ada"}},
		c:   managed(),
	}
	r.f.latest.Version = "1.0.0"
	dp := r.f.deps(t, cfg)
	r.path = filepath.Join(t.TempDir(), "mode.json")
	dp.Store = config.NewStore(r.path, cfg)
	dp.Direct, dp.Spotify, dp.Account, dp.CLI = r.d, r.l, r.acc, r.c
	dp.PlayingKnown = func() (bool, bool) { return false, true }
	dp.SpotifyAppRunning = func() bool { return true }
	r.a = New(dp)
	r.a.wait()
	r.store = dp.Store
	return r
}

func (r *modeRig) switchTo(mode string, confirm bool) error {
	return r.a.Do("setSpotifyMode", mustJSON(map[string]any{"mode": mode, "confirm": confirm}))
}

func (r *modeRig) saved() bool { _, err := os.Stat(r.path); return err == nil }

func TestSameModeChangesNothing(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeNative, SpotifyDirect: true}, "connected")
	if err := r.switchTo(config.ModeNative, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.saved() || r.f.restarts != 0 || r.d.order() != "" {
		t.Fatalf("saved=%v restarts=%d direct=%q", r.saved(), r.f.restarts, r.d.order())
	}
	// An empty mode in the file reads as Native: asking for Native is the same mode.
	r = newModeRig(t, config.Config{}, "off")
	if err := r.switchTo(config.ModeNative, false); err != nil || r.saved() || r.f.restarts != 0 {
		t.Fatalf("err=%v saved=%v restarts=%d", err, r.saved(), r.f.restarts)
	}
}

func TestUnknownModeIsAnErrorAndChangesNothing(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeNative, SpotifyDirect: true}, "connected")
	for _, m := range []string{"", "Native ", "tools", "direct", "ACCOUNT"} {
		if err := r.switchTo(m, true); err == nil {
			t.Errorf("mode %q was accepted", m)
		}
	}
	if err := r.a.Do("setSpotifyMode", json.RawMessage(`"spicetify"`)); err == nil {
		t.Error("a bare string was accepted")
	}
	r.a.wait()
	if r.saved() || r.f.restarts != 0 || r.d.order() != "" || r.l.count("Start") != 0 {
		t.Fatalf("something changed: saved=%v restarts=%d direct=%q", r.saved(), r.f.restarts, r.d.order())
	}
}

func TestLeavingAConnectedNativeAsksFirstThenStartsSpotifyPlainly(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyDirect: true}, "connected")
	err := r.switchTo(config.ModeSpicetify, false)
	if err == nil || err.Error() != "Spotify will restart." {
		t.Fatalf("err = %v", err)
	}
	r.a.wait()
	if r.store.Get().Mode() != config.ModeNative || r.d.order() != "" || r.l.count("Start") != 0 || r.f.restarts != 0 {
		t.Fatalf("the refused switch changed something: %q %q", r.store.Get().Mode(), r.d.order())
	}
	if err := r.switchTo(config.ModeSpicetify, true); err != nil {
		t.Fatal(err)
	}
	// Disable is called before the call returns, so no queued Open can start Spotify.
	if got := r.d.count("Disable"); got != 1 {
		t.Fatalf("Disable called %d times before returning", got)
	}
	r.a.wait()
	if got := r.d.order(); got != "Disable,Close,StartPlain" {
		t.Fatalf("direct calls = %q", got)
	}
	got := r.store.Get()
	if got.Mode() != config.ModeSpicetify || !got.SpotifyDirect {
		t.Fatalf("mode %q armed %v: the armed flag must be left alone", got.Mode(), got.SpotifyDirect)
	}
	if r.l.count("Start") != 1 || !r.l.Running() || r.f.restarts != 1 {
		t.Fatalf("starts=%d running=%v restarts=%d", r.l.count("Start"), r.l.Running(), r.f.restarts)
	}
}

func TestLeavingNativeWhileTheLinkIsStartingClosesAndStartsPlainlyOnce(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyDirect: true}, "starting")
	if err := r.switchTo(config.ModeAccount, true); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if got := r.d.order(); got != "Disable,Close,StartPlain" {
		t.Fatalf("direct calls = %q", got)
	}
}

func TestLeavingNativeWithNoSpotifyOfOursNeedsNoQuestionAndStartsNothing(t *testing.T) {
	for _, st := range []string{"off", "failed", "unsupported", "needsReopen"} {
		r := newModeRig(t, config.Config{SpotifyDirect: true}, st)
		if err := r.switchTo(config.ModeAccount, false); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
		r.a.wait()
		if got := r.d.order(); got != "Disable,Close" {
			t.Errorf("%s: direct calls = %q, want Close and no StartPlain", st, got)
		}
		if r.d.count("StartPlain") != 0 || r.f.restarts != 1 {
			t.Errorf("%s: restarts=%d", st, r.f.restarts)
		}
	}
}

func TestLeavingNativeThatWasNeverConnectedLeavesTheLinkAlone(t *testing.T) {
	r := newModeRig(t, config.Config{}, "off")
	if err := r.switchTo(config.ModeSpicetify, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if got := r.d.order(); got != "" {
		t.Fatalf("the direct link was touched: %q", got)
	}
	if r.store.Get().Mode() != config.ModeSpicetify || r.l.count("Start") != 1 || r.f.restarts != 1 {
		t.Fatalf("mode %q starts %d restarts %d", r.store.Get().Mode(), r.l.count("Start"), r.f.restarts)
	}
}

func TestEnteringNativeThatIsArmedAlwaysAsks(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpotifyDirect: true}, "off")
	err := r.switchTo(config.ModeNative, false)
	if err == nil || err.Error() != "Spotify will restart." {
		t.Fatalf("err = %v", err)
	}
	if r.store.Get().Mode() != config.ModeSpicetify || r.l.count("Stop") != 0 || r.d.order() != "" {
		t.Fatal("the refused switch changed something")
	}
	if err := r.switchTo(config.ModeNative, true); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.l.count("Stop") != 1 || r.l.Running() {
		t.Errorf("the listener was left open: stops=%d", r.l.count("Stop"))
	}
	if got := r.d.order(); got != "Enable,Open" {
		t.Errorf("direct calls = %q, want Enable then one Open", got)
	}
	if r.f.restarts != 1 {
		t.Errorf("restarts = %d", r.f.restarts)
	}
}

func TestEnteringNativeThatIsNotArmedAsksNothingAndOpensNothing(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	if err := r.switchTo(config.ModeNative, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if got := r.d.order(); got != "" {
		t.Fatalf("direct calls = %q", got)
	}
	if r.l.Running() || r.store.Get().Mode() != config.ModeNative || r.f.restarts != 1 {
		t.Fatalf("running=%v mode=%q restarts=%d", r.l.Running(), r.store.Get().Mode(), r.f.restarts)
	}
}

func TestLeavingSpicetifyWhileAJobRunsIsRefused(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	r.a.Refresh() // reads Spicetify, as the first tick does
	r.c.gate, r.c.atGate = make(chan struct{}), make(chan struct{}, 1)
	if err := r.a.Do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	<-r.c.atGate
	for _, m := range []string{config.ModeNative, config.ModeAccount} {
		err := r.switchTo(m, true)
		if err == nil || err.Error() != "Spicetify is busy." {
			t.Fatalf("to %s: err = %v", m, err)
		}
	}
	if r.store.Get().Mode() != config.ModeSpicetify || r.l.count("Stop") != 0 || r.f.restarts != 0 || !r.l.Running() {
		t.Fatal("a refused switch changed something")
	}
	close(r.c.gate)
	r.a.wait()
	if err := r.switchTo(config.ModeAccount, false); err != nil {
		t.Fatalf("after the job: %v", err)
	}
}

func TestLeavingSpicetifyStopsTheListenerAndOnlyThatOneConnectionIsOn(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpotifyDirect: false}, "off")
	if !r.l.Running() {
		t.Fatal("the listener was not started in Spicetify mode")
	}
	if err := r.switchTo(config.ModeAccount, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.l.Running() || r.d.order() != "" {
		t.Fatalf("running=%v direct=%q", r.l.Running(), r.d.order())
	}
}

func TestEnteringSpicetifyWithABusyPortStillChangesTheMode(t *testing.T) {
	r := newModeRig(t, config.Config{}, "off")
	r.l.mu.Lock()
	r.l.startErr = os.ErrExist
	r.l.mu.Unlock()
	if err := r.switchTo(config.ModeSpicetify, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	sp := r.a.Snapshot().Spotify
	if sp.Mode != config.ModeSpicetify || sp.State != "portsBusy" {
		t.Fatalf("mode %q state %q", sp.Mode, sp.State)
	}
}

func TestEnteringSpicetifyReadsWhatIsInstalledAndLooksUpTheLatest(t *testing.T) {
	r := newModeRig(t, config.Config{}, "off")
	r.c.mu.Lock()
	r.c.latest = "2.46.7"
	r.c.mu.Unlock()
	if r.c.count("Locate") != 0 {
		t.Fatal("Spicetify was read while in Native")
	}
	if err := r.switchTo(config.ModeSpicetify, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.c.count("Locate") != 1 || r.c.count("Latest") != 1 {
		t.Fatalf("calls = %v", r.c.calls)
	}
}

func TestLeavingDevAppCancelsAWaitingSignIn(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeAccount}, "off")
	if err := r.switchTo(config.ModeNative, false); err != nil {
		t.Fatal(err)
	}
	r.a.wait() // the cancel runs on a worker, outside the locks
	if r.acc.count("Cancel") != 1 {
		t.Fatalf("Cancel called %d times", r.acc.count("Cancel"))
	}
	if r.acc.count("Disconnect") != 0 {
		t.Fatal("leaving Dev App signed the player out")
	}
	r2 := newModeRig(t, config.Config{SpotifyMode: config.ModeNative}, "off")
	_ = r2.switchTo(config.ModeSpicetify, false)
	r2.a.wait()
	if r2.acc.count("Cancel") != 0 {
		t.Fatal("a sign-in was cancelled by a switch that did not leave Dev App")
	}
}

// Two switches that really overlap end in one of the two modes, with exactly
// the connection of that mode on: the listener, the direct link and the
// account each match the mode that was saved last.
func TestOverlappingSwitchesLeaveExactlyOneConnectionOn(t *testing.T) {
	modes := []string{config.ModeNative, config.ModeSpicetify, config.ModeAccount}
	for i := range 60 {
		first, second := modes[i%3], modes[(i+1+i/3%2)%3]
		r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpotifyDirect: true}, "off")
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, m := range []string{first, second} {
			wg.Go(func() {
				<-start
				_ = r.switchTo(m, true)
			})
		}
		close(start)
		wg.Wait()
		r.a.wait()
		cfg := r.store.Get()
		if cfg.Mode() != first && cfg.Mode() != second {
			t.Fatalf("ended in %q, asked for %q and %q", cfg.Mode(), first, second)
		}
		if r.l.Running() != cfg.SpicetifyOn() {
			t.Fatalf("mode %q but listener running=%v", cfg.Mode(), r.l.Running())
		}
		state, _ := r.d.State()
		if want := map[bool]string{true: "starting", false: "off"}[cfg.DirectOn()]; state != want {
			t.Fatalf("mode %q: direct link %q, want %q (calls %s)", cfg.Mode(), state, want, r.d.order())
		}
		if r.acc.count("Disconnect") != 0 {
			t.Fatal("a switch signed the account out")
		}
	}
}

func TestSetSpotifyDirectIsRefusedOutsideNative(t *testing.T) {
	for _, m := range []string{config.ModeSpicetify, config.ModeAccount} {
		r := newModeRig(t, config.Config{SpotifyMode: m, SpotifyDirect: true}, "off")
		for _, act := range []struct {
			name string
			arg  any
		}{{"setSpotifyDirect", true}, {"setSpotifyDirect", false}, {"directReopen", nil}, {"setSpotifyDirectAutoReopen", false}} {
			err := r.a.Do(act.name, mustJSON(act.arg))
			if err == nil || err.Error() != "Pick Native first." {
				t.Errorf("%s in %s: err = %v", act.name, m, err)
			}
		}
		r.a.wait()
		if r.d.order() != "" || !r.store.Get().SpotifyDirect || !r.store.Get().DirectAutoReopen() {
			t.Errorf("%s: something changed: %q", m, r.d.order())
		}
	}
}

func TestAccountSignInIsRefusedOutsideDevApp(t *testing.T) {
	for _, m := range []string{config.ModeNative, config.ModeSpicetify} {
		r := newModeRig(t, config.Config{SpotifyMode: m, SpotifyClientID: goodClientID}, "off")
		for _, act := range []string{"accountBegin", "accountFollow"} {
			err := r.a.Do(act, mustJSON("any"))
			if err == nil || err.Error() != "Pick Spotify Dev App first." {
				t.Errorf("%s in %s: err = %v", act, m, err)
			}
		}
		if r.acc.count("Begin") != 0 || r.acc.count("SetFollow") != 0 {
			t.Errorf("%s: the account was asked: %v", m, r.acc.calls)
		}
	}
}

func TestAccountCancelDisconnectAndTheSiteWorkInAnyMode(t *testing.T) {
	for _, m := range []string{config.ModeNative, config.ModeSpicetify, config.ModeAccount} {
		r := newModeRig(t, config.Config{SpotifyMode: m}, "off")
		if err := r.a.Do("accountCancel", nil); err != nil {
			t.Errorf("%s: cancel: %v", m, err)
		}
		if err := r.a.Do("accountDisconnect", nil); err != nil {
			t.Errorf("%s: disconnect: %v", m, err)
		}
		if r.acc.count("Cancel") != 1 || r.acc.count("Disconnect") != 1 {
			t.Errorf("%s: calls %v", m, r.acc.calls)
		}
		var opened int
		dp := r.f.deps(t, config.Config{SpotifyMode: m})
		dp.Account = r.acc
		dp.OpenURL = func(string) error { opened++; return nil }
		if err := New(dp).Do("accountOpenDeveloperSite", nil); err != nil || opened != 1 {
			t.Errorf("%s: site: err=%v opened=%d", m, err, opened)
		}
	}
}

func TestSignInBeginsInDevApp(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeAccount}, "off")
	if err := r.a.Do("accountBegin", mustJSON(goodClientID)); err != nil {
		t.Fatal(err)
	}
	if r.acc.count("Begin") != 1 {
		t.Fatalf("calls %v", r.acc.calls)
	}
}

func TestEverySpicetifyActionIsRefusedOutsideSpicetify(t *testing.T) {
	actions := []struct {
		name string
		arg  any
	}{
		{"cliInstall", nil}, {"cliUpdate", nil}, {"cliApply", nil}, {"cliMarketplace", nil},
		{"cliRemove", nil}, {"cliRegister", nil}, {"cliUnregister", nil}, {"cliRetry", nil},
		{"installExtension", nil}, {"removeExtension", nil}, {"forgetExtension", nil},
		{"setSpicetifyAutoUpdate", true},
	}
	for _, m := range []string{config.ModeNative, config.ModeAccount} {
		r := newModeRig(t, config.Config{SpotifyMode: m}, "off")
		for _, act := range actions {
			err := r.a.Do(act.name, mustJSON(act.arg))
			if err == nil || err.Error() != "Pick Spicetify first." {
				t.Errorf("%s in %s: err = %v", act.name, m, err)
			}
		}
		r.a.wait()
		if len(r.c.calls) != 0 || len(r.l.calls) != 0 || r.store.Get().SpicetifyAutoUpdate {
			t.Errorf("%s: something ran: cli %v link %v", m, r.c.calls, r.l.calls)
		}
	}
}

func TestSetSpicetifyIsGone(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	if err := r.a.Do("setSpicetify", mustJSON(false)); err == nil {
		t.Fatal("setSpicetify still exists")
	}
	if !r.l.Running() || r.l.count("Stop") != 0 {
		t.Fatal("the listener was stopped by a removed action")
	}
}

func TestSpicetifyActionsWorkInSpicetifyMode(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	r.a.Refresh()
	if err := r.a.Do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.c.count("Apply") != 1 {
		t.Fatalf("calls %v", r.c.calls)
	}
	if err := r.a.Do("forgetExtension", nil); err != nil || r.l.count("Forget") != 1 {
		t.Fatalf("forget: %v", err)
	}
}

func TestOutsideSpicetifyNothingAsksSpicetifyAnything(t *testing.T) {
	for _, tc := range []struct {
		m    string
		auto bool
	}{{config.ModeNative, true}, {config.ModeNative, false}, {config.ModeAccount, true}, {config.ModeAccount, false}} {
		m := tc.m
		cfg := config.Config{SpotifyMode: m, SpicetifyAutoUpdate: tc.auto, SpicetifySeenConnected: true}
		r := newModeRig(t, cfg, "off")
		// The cached state would say an update is available and Spicetify needs applying.
		r.a.mu.Lock()
		r.a.cli.known, r.a.cli.kind, r.a.cli.version, r.a.cli.latest = true, cliManaged, "2.46.1", "2.46.7"
		r.a.cli.registered, r.a.cli.spotRunning = true, true
		r.a.spotInstalled = true
		r.a.cli.lostAt = r.f.now.Add(-time.Hour)
		r.a.mu.Unlock()
		before := len(r.c.calls)
		for range 3 {
			r.f.mu.Lock()
			r.f.now = r.f.now.Add(2 * time.Minute)
			r.f.mu.Unlock()
			r.a.Tick()
			r.a.wait()
		}
		r.a.Refresh()
		if got := r.c.calls[before:]; len(got) != 0 {
			t.Errorf("%s: Spicetify was asked %v", m, got)
		}
		if r.c.fingerprints != 0 {
			t.Errorf("%s: the fingerprint was read %d times", m, r.c.fingerprints)
		}
		if len(r.f.notifies) != 0 {
			t.Errorf("%s: notified %v", m, r.f.notifies)
		}
		if r.a.Snapshot().SpotifyMark {
			t.Errorf("%s: mark set although Spicetify is not the mode", m)
		}
	}
}

func TestOutsideSpicetifyTheReleaseLookupAndTheDiskProbesAreSkipped(t *testing.T) {
	probes := &probeLink{}
	f := newFake()
	c := managed()
	dp := f.deps(t, config.Config{SpotifyMode: config.ModeNative})
	dp.Spotify, dp.CLI = probes, c
	a := New(dp)
	a.Refresh()
	a.mu.Lock()
	a.cli.known, a.cli.kind = true, cliManaged // as if Spicetify had been read earlier, so only the mode holds the lookup back
	a.mu.Unlock()
	_ = a.Do("checkUpdate", nil)
	a.wait()
	_ = a.Do("showPage", mustJSON("spotify"))
	_ = a.Do("showPage", mustJSON("settings"))
	a.wait()
	if probes.probes != 0 || len(c.calls) != 0 || c.fingerprints != 0 {
		t.Fatalf("link probes %d, Spicetify calls %v, fingerprints %d", probes.probes, c.calls, c.fingerprints)
	}
}

// probeLink counts the reads of Spicetify's folder and extension file.
type probeLink struct {
	fakeLink
	probes int
}

func (p *probeLink) Found() bool              { p.probes++; return true }
func (p *probeLink) Installed() (bool, bool)  { p.probes++; return true, true }
func (p *probeLink) Status() spicetify.Status { return spicetify.Status{} }

func TestStartUpReadsSpicetifyOnlyInSpicetifyMode(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		locate int
	}{{config.ModeNative, 0}, {config.ModeAccount, 0}, {config.ModeSpicetify, 1}} {
		r := newModeRig(t, config.Config{SpotifyMode: tc.mode}, "off")
		r.a.Tick() // the first tick reads Spicetify, when it is to be read at all
		r.a.wait()
		if got := r.c.count("Locate"); got != tc.locate {
			t.Errorf("%s: Locate called %d times, want %d", tc.mode, got, tc.locate)
		}
	}
}

func TestShowPageToolsIsRefusedAndSpotifyIsAccepted(t *testing.T) {
	r := newModeRig(t, config.Config{SetupDone: true}, "off")
	if err := r.a.Do("showPage", mustJSON("tools")); err == nil {
		t.Error("the Tools page is still accepted")
	}
	if err := r.a.Do("showPage", mustJSON("spotify")); err != nil {
		t.Fatal(err)
	}
	if got := r.a.Snapshot().Page; got != "spotify" {
		t.Errorf("page = %q", got)
	}
	for _, p := range []string{"settings", "updates", "setup"} {
		if err := r.a.Do("showPage", mustJSON(p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestShowingSpotifyReadsSpicetifyOnlyInSpicetifyMode(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeNative}, "off")
	_ = r.a.Do("showPage", mustJSON("spotify"))
	r.a.wait()
	if len(r.c.calls) != 0 {
		t.Fatalf("Native: %v", r.c.calls)
	}
	r = newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	r.c.mu.Lock()
	r.c.latest = "2.46.7"
	r.c.mu.Unlock()
	r.a.Tick()
	r.a.wait()
	before := r.c.count("Locate")
	r.f.mu.Lock()
	r.f.now = r.f.now.Add(2 * time.Minute)
	r.f.mu.Unlock()
	_ = r.a.Do("showPage", mustJSON("spotify"))
	r.a.wait()
	if r.c.count("Locate") != before+1 || r.c.count("Latest") != 1 {
		t.Fatalf("Spicetify mode: calls %v", r.c.calls)
	}
}

func TestShowingSettingsNoLongerReadsSpicetify(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	r.a.Tick()
	r.a.wait()
	n := len(r.c.calls)
	r.f.mu.Lock()
	r.f.now = r.f.now.Add(10 * time.Minute)
	r.f.mu.Unlock()
	_ = r.a.Do("showPage", mustJSON("settings"))
	r.a.wait()
	if len(r.c.calls) != n {
		t.Fatalf("Settings read Spicetify: %v", r.c.calls[n:])
	}
}

func TestNotificationsOpenTheSpotifyPage(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}, c)
	r.learnLatest(t, "2.46.7")
	r.tick()
	if len(r.f.notifyPages) == 0 {
		t.Fatal("no notification was sent")
	}
	for _, p := range r.f.notifyPages {
		if p != "spotify" {
			t.Errorf("a notification opens %q", p)
		}
	}
}

func TestSnapshotCarriesTheModeAndTheArmedFlag(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpotifyDirect: true}, "connected")
	b, _ := json.Marshal(r.a.Snapshot())
	var m struct {
		Spotify map[string]any `json:"spotify"`
		Direct  map[string]any `json:"direct"`
		Account map[string]any `json:"account"`
	}
	var all map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	_ = json.Unmarshal(b, &all)
	if m.Spotify["mode"] != "spicetify" || m.Direct["armed"] != true {
		t.Fatalf("spotify.mode=%v direct.armed=%v", m.Spotify["mode"], m.Direct["armed"])
	}
	if m.Direct["state"] != "off" {
		t.Errorf("direct state %v while another mode is picked", m.Direct["state"])
	}
	if _, ok := m.Account["yielding"]; ok {
		t.Error("account.yielding is still in the snapshot")
	}
	if _, ok := all["toolsMark"]; ok {
		t.Error("toolsMark is still in the snapshot")
	}
	if _, ok := all["spotifyMark"]; !ok {
		t.Error("spotifyMark is missing")
	}
	r = newModeRig(t, config.Config{}, "off")
	b, _ = json.Marshal(r.a.Snapshot())
	_ = json.Unmarshal(b, &m)
	if m.Spotify["mode"] != "native" || m.Direct["armed"] != false {
		t.Fatalf("default: spotify.mode=%v direct.armed=%v", m.Spotify["mode"], m.Direct["armed"])
	}
}

func TestSnapshotDoesNotReadTheListenerOutsideSpicetify(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeNative}, "off")
	r.l.mu.Lock()
	r.l.running = true
	r.l.status = spicetify.Status{Port: 47611, Connected: true}
	r.l.mu.Unlock()
	sp := r.a.Snapshot().Spotify
	if sp.Enabled || sp.State != "off" || sp.Port != 0 {
		t.Fatalf("%+v", sp)
	}
}

func TestRemovingSpicetifyKeepsTheModeAndTheListener(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, c)
	if err := r.a.Do("setSpotifyMode", mustJSON(map[string]any{"mode": "spicetify"})); err != nil {
		t.Fatal(err)
	}
	if err := r.do("cliRemove", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if got := r.store.Get(); got.Mode() != config.ModeSpicetify {
		t.Fatalf("mode after a removal = %q", got.Mode())
	}
	if r.link.count("Stop") != 0 {
		t.Error("the listener was closed by a removal")
	}
}

func (d *fakeDirect) startCount() int { d.mu.Lock(); defer d.mu.Unlock(); return d.starts }

func TestConnectThenSwitchBeforeTheQueuedOpenRunsAsksAndThenClosesAndStartsPlainly(t *testing.T) {
	r := newModeRig(t, config.Config{}, "off")
	r.d.openGate = make(chan struct{})
	if err := r.a.Do("setSpotifyDirect", mustJSON(true)); err != nil {
		t.Fatal(err)
	}
	// The link's own state is still off: the Open has not begun.
	err := r.switchTo(config.ModeSpicetify, false)
	if err == nil || err.Error() != "Spotify will restart." {
		t.Fatalf("err = %v", err)
	}
	if err := r.switchTo(config.ModeSpicetify, true); err != nil {
		t.Fatal(err)
	}
	// Disable came before the call returned, so the Open that is gated cannot
	// start Spotify when it is let go.
	close(r.d.openGate)
	r.a.wait()
	if r.d.startCount() != 0 {
		t.Fatalf("Spotify was started by an Open that was disabled: %q", r.d.order())
	}
	if got := r.d.order(); got != "Enable,Open,Disable,Close,StartPlain" {
		t.Fatalf("direct calls = %q", got)
	}
}

func TestRoundTripThroughSpicetifyEndsWithOneOpenAndTheListenerStopped(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyDirect: true}, "off")
	if err := r.switchTo(config.ModeSpicetify, false); err != nil {
		t.Fatal(err)
	}
	if err := r.switchTo(config.ModeNative, true); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if r.d.count("Open") != 1 || r.d.startCount() != 1 {
		t.Fatalf("opens %d starts %d: %q", r.d.count("Open"), r.d.startCount(), r.d.order())
	}
	if r.l.Running() || r.l.count("Stop") != 1 {
		t.Fatalf("listener running=%v stops=%d", r.l.Running(), r.l.count("Stop"))
	}
}

func TestTheUpdateQuestionNamesSpotifyOnlyInNativeWithAnAttachedLink(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		armed bool
		state string
		want  bool
	}{
		{config.ModeNative, true, "starting", true},
		{config.ModeNative, true, "connected", true},
		{config.ModeNative, true, "off", false},
		{config.ModeNative, false, "connected", false},
		{config.ModeSpicetify, true, "connected", false},
		{config.ModeAccount, true, "starting", false},
	} {
		r := newModeRig(t, config.Config{SpotifyMode: tc.mode, SpotifyDirect: tc.armed}, tc.state)
		if got := r.a.closesSpotify(r.store.Get()); got != tc.want {
			t.Errorf("%s armed=%v link=%s: closesSpotify = %v, want %v", tc.mode, tc.armed, tc.state, got, tc.want)
		}
	}
}

// blockingBegin is an account whose Begin waits, as a sign-in does while an
// earlier one is still closing its listener.
type blockingBegin struct {
	fakeAccount
	in, gate chan struct{}
}

func (b *blockingBegin) Begin(id string) error {
	b.rec("Begin " + id)
	close(b.in)
	<-b.gate
	return nil
}

func TestSwitchingModeDoesNotWaitForASlowSignInAndTheSignInIsCancelled(t *testing.T) {
	acc := &blockingBegin{in: make(chan struct{}), gate: make(chan struct{})}
	f := newFake()
	dp := f.deps(t, config.Config{SpotifyMode: config.ModeAccount})
	dp.Account = acc
	a := New(dp)
	errc := make(chan error, 1)
	go func() { errc <- a.Do("accountBegin", mustJSON(goodClientID)) }()
	<-acc.in
	done := make(chan error, 1)
	go func() {
		done <- a.Do("setSpotifyMode", mustJSON(map[string]any{"mode": "native"}))
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the switch waited for the sign-in to start")
	}
	close(acc.gate)
	err := <-errc
	a.wait()
	if err == nil || err.Error() != "Pick Spotify Dev App first." {
		t.Fatalf("err = %v", err)
	}
	// Once by the switch, and once more for the sign-in that began after it.
	if acc.count("Cancel") != 2 {
		t.Fatalf("Cancel called %d times", acc.count("Cancel"))
	}
	a.wait()
}

func TestSwitchingModeDoesNotWaitForTheReadAfterAnExtensionInstall(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, "off")
	r.a.Refresh()
	r.c.mu.Lock()
	r.c.locateReached, r.c.locateGate = make(chan struct{}, 1), make(chan struct{})
	r.c.fp = "changed" // the extension file changed: the refresh runs Spicetify
	reached, gate := r.c.locateReached, r.c.locateGate
	r.c.mu.Unlock()
	errc := make(chan error, 1)
	go func() { errc <- r.a.Do("installExtension", nil) }()
	<-reached
	done := make(chan error, 1)
	go func() { done <- r.switchTo(config.ModeAccount, false) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the switch waited for Spicetify to be read")
	}
	close(gate)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	r.a.wait()
}

func TestLeavingDevAppRunsNoSpicetifyWhileTheLocksAreHeld(t *testing.T) {
	r := newModeRig(t, config.Config{SpotifyMode: config.ModeAccount}, "off")
	// As the real account does, Cancel tells the window's state to refresh. Spicetify
	// has not been read this session, so that refresh runs it.
	r.acc.onCancel = r.a.Refresh
	r.c.mu.Lock()
	r.c.locateReached, r.c.locateGate = make(chan struct{}, 1), make(chan struct{})
	reached, gate := r.c.locateReached, r.c.locateGate
	r.c.mu.Unlock()
	if err := r.switchTo(config.ModeSpicetify, false); err != nil {
		t.Fatal(err)
	}
	<-reached // Spicetify is being run now; no lock may be held across it
	free := make(chan struct{})
	go func() {
		r.a.modeMu.Lock()
		r.a.directSwitch.Lock()
		_ = r.store.Get() // something to do while both are held
		r.a.directSwitch.Unlock()
		r.a.modeMu.Unlock()
		close(free)
	}()
	select {
	case <-free:
	case <-time.After(5 * time.Second):
		t.Fatal("Spicetify was run while the mode lock or the direct switch was held")
	}
	close(gate)
	r.a.wait()
}
