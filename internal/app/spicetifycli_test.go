package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetifycli"
)

// fakeCLI is a SpicetifyCLI whose answers a test sets before it acts. A job
// reports its steps, waits for gate when one is set, and returns err.
type fakeCLI struct {
	mu         sync.Mutex
	calls      []string
	kind       string
	version    string
	spotify    bool
	registered bool
	latest     string
	latestErr  error
	steps      []string
	gate       chan struct{}
	atGate     chan struct{} // told when a job has reported its steps and waits
	err        error
	fresh      bool
	left       []string
	dataKept   bool

	marketplaceArg bool
	deleteArg      bool
	notifiesAtJob  int
	lastCtx        context.Context
	fp             string        // what Fingerprint says; a test changes it to show the disk changed
	locateReached  chan struct{} // when set, Locate tells it and waits for locateGate
	locateGate     chan struct{}
	notifies       func() int
	fingerprints   int // how often the disk was looked at; it is not among calls, which tests compare
}

func (c *fakeCLI) rec(s string) { c.mu.Lock(); c.calls = append(c.calls, s); c.mu.Unlock() }
func (c *fakeCLI) count(s string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, x := range c.calls {
		if x == s {
			n++
		}
	}
	return n
}

func (c *fakeCLI) Locate() (string, string) {
	c.rec("Locate")
	c.mu.Lock()
	reached, gate := c.locateReached, c.locateGate
	c.mu.Unlock()
	if gate != nil {
		reached <- struct{}{}
		<-gate
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kind, c.version
}
func (c *fakeCLI) Fingerprint() string {
	c.mu.Lock()
	c.fingerprints++
	defer c.mu.Unlock()
	return c.fp
}
func (c *fakeCLI) Register(_ context.Context, p func(string)) error { return c.job("Register", p) }
func (c *fakeCLI) UnregisterExtension(_ context.Context, p func(string)) error {
	return c.job("UnregisterExtension", p)
}
func (c *fakeCLI) UserDataKept() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dataKept
}
func (c *fakeCLI) SpotifyInstalled() bool {
	c.rec("SpotifyInstalled")
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spotify
}
func (c *fakeCLI) Registered() bool {
	c.rec("Registered")
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.registered
}
func (c *fakeCLI) Latest(context.Context) (string, error) {
	c.rec("Latest")
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest, c.latestErr
}

func (c *fakeCLI) job(name string, progress func(string)) error {
	c.rec(name)
	c.mu.Lock()
	steps, gate, err := c.steps, c.gate, c.err
	if c.notifies != nil {
		c.notifiesAtJob = c.notifies()
	}
	c.mu.Unlock()
	for _, s := range steps {
		progress(s)
	}
	if gate != nil {
		if c.atGate != nil {
			c.atGate <- struct{}{}
		}
		<-gate
	}
	return err
}

func (c *fakeCLI) Install(_ context.Context, marketplace bool, p func(string)) (string, bool, error) {
	c.mu.Lock()
	c.marketplaceArg = marketplace
	c.mu.Unlock()
	err := c.job("Install", p)
	c.mu.Lock()
	defer c.mu.Unlock()
	return "2.46.7", c.fresh, err
}
func (c *fakeCLI) Update(_ context.Context, p func(string)) (string, error) {
	err := c.job("Update", p)
	return "2.46.7", err
}
func (c *fakeCLI) Apply(ctx context.Context, p func(string)) error {
	c.mu.Lock()
	c.lastCtx = ctx
	c.mu.Unlock()
	return c.job("Apply", p)
}
func (c *fakeCLI) Marketplace(_ context.Context, p func(string)) error {
	return c.job("Marketplace", p)
}
func (c *fakeCLI) Remove(_ context.Context, deleteFolders bool, p func(string)) ([]string, error) {
	c.mu.Lock()
	c.deleteArg = deleteFolders
	c.mu.Unlock()
	err := c.job("Remove", p)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.left, err
}

type cliRig struct {
	a     *App
	f     *fake
	c     *fakeCLI
	store *config.Store
	link  *fakeLink

	mu      sync.Mutex
	playing bool
	known   bool
	running bool
}

// newCLIRig builds an App over fake Spicetify, a fake Spotify link and a fake
// clock, and lets the first refresh read the fake disk. By default music is
// known to be paused and the Spotify app runs.
func newCLIRig(t *testing.T, cfg config.Config, c *fakeCLI) *cliRig {
	t.Helper()
	return newCLIRigWith(t, cfg, c, nil)
}

// newCLIRigWith is newCLIRig with a chance to change the dependencies first.
func newCLIRigWith(t *testing.T, cfg config.Config, c *fakeCLI, mod func(*Deps)) *cliRig {
	t.Helper()
	if cfg.SpotifyMode == "" {
		cfg.SpotifyMode = config.ModeSpicetify // these tests are about Spicetify; a test of another mode says so
	}
	r := &cliRig{f: newFake(), c: c, link: &fakeLink{present: true, current: true, found: true}, known: true, running: true}
	r.f.latest.Version = "1.0.0" // the companion itself is current: only Spicetify's notices are in play
	c.notifies = func() int { r.f.mu.Lock(); defer r.f.mu.Unlock(); return len(r.f.notifies) }
	d := r.f.deps(t, cfg)
	d.CLI = c
	d.Spotify = r.link
	d.PlayingKnown = func() (bool, bool) { r.mu.Lock(); defer r.mu.Unlock(); return r.playing, r.known }
	d.SpotifyAppRunning = func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.running }
	if mod != nil {
		mod(&d)
	}
	r.a = New(d)
	r.store = d.Store
	r.a.Refresh()
	return r
}

func (r *cliRig) set(playing, known bool) {
	r.mu.Lock()
	r.playing, r.known = playing, known
	r.mu.Unlock()
}

func (r *cliRig) advance(d time.Duration) {
	r.f.mu.Lock()
	r.f.now = r.f.now.Add(d)
	r.f.mu.Unlock()
}

func (r *cliRig) tick()         { r.a.Tick(); r.a.wait() }
func (r *cliRig) cli() CLIView  { return r.a.Snapshot().Spotify.CLI }
func (r *cliRig) state() string { return r.cli().State }
func (r *cliRig) do(action string, arg any) error {
	var raw json.RawMessage
	if arg != nil {
		raw = mustJSON(arg)
	}
	return r.a.Do(action, raw)
}

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func (r *cliRig) notified() []string {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return append([]string(nil), r.f.notifies...)
}

func managed() *fakeCLI {
	return &fakeCLI{kind: "managed", version: "2.46.1", spotify: true, registered: true}
}

// learnLatest makes the App look up the newest release.
func (r *cliRig) learnLatest(t *testing.T, v string) {
	t.Helper()
	r.c.mu.Lock()
	r.c.latest = v
	r.c.mu.Unlock()
	if err := r.do("showPage", "spotify"); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
}

func TestCLIAbsentOrUnreadHasNoState(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	if s := a.Snapshot(); s.Spotify.CLI.State != "" || s.SpotifyMark {
		t.Errorf("no CLI: %+v mark %v", s.Spotify.CLI, s.SpotifyMark)
	}
	if err := a.Do("cliInstall", nil); err == nil {
		t.Error("an action ran without a CLI")
	}
	// With one, the disk is read by the refresh and not by New.
	c := managed()
	d := f.deps(t, config.Config{SpotifyMode: config.ModeSpicetify})
	d.CLI = c
	b := New(d)
	if got := b.Snapshot().Spotify.CLI.State; got != "" || c.count("Locate") != 0 {
		t.Errorf("before the first refresh: state %q, %d reads", got, c.count("Locate"))
	}
	b.Tick()
	b.wait()
	if got := b.Snapshot().Spotify.CLI.State; got != "installed" {
		t.Errorf("after the first tick: %q", got)
	}
}

func TestCLIStatesInOrderOfPrecedence(t *testing.T) {
	newer := func(c *fakeCLI) *fakeCLI { c.latest = "2.46.7"; return c }
	cases := []struct {
		name     string
		cfg      config.Config
		cli      *fakeCLI
		latest   string
		lost     bool // the extension has been away for good
		want     string
		external bool
	}{
		{name: "no Spotify", cli: &fakeCLI{}, want: "noSpotify"},
		{name: "not installed", cli: &fakeCLI{spotify: true}, want: "notInstalled"},
		{name: "installed", cli: managed(), want: "installed"},
		{name: "installed and current", cli: newer(&fakeCLI{kind: "managed", version: "2.46.7", spotify: true, registered: true}), latest: "2.46.7", want: "installed"},
		{name: "update available", cli: managed(), latest: "2.46.7", want: "updateAvailable"},
		{name: "external", cli: &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true}, want: "installed", external: true},
		{name: "external update", cli: &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true}, latest: "2.46.7", want: "updateAvailable", external: true},
		{name: "needs applying beats update", cfg: config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}, cli: managed(), latest: "2.46.7", lost: true, want: "needsApply"},
		{name: "installed without Spotify", cli: &fakeCLI{kind: "managed", version: "2.46.7", registered: true}, want: "installed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newCLIRig(t, tc.cfg, tc.cli)
			if tc.latest != "" {
				r.learnLatest(t, tc.latest)
			}
			if tc.lost {
				r.tick()
				r.advance(cliLostFor + time.Second)
			}
			v := r.cli()
			if v.State != tc.want || v.External != tc.external {
				t.Fatalf("state %q external %v, want %q %v", v.State, v.External, tc.want, tc.external)
			}
			if v.Lines == nil {
				t.Error("lines must be an array, not null")
			}
		})
	}
}

func TestCLIWorkingBeatsFailedBeatsTheRest(t *testing.T) {
	c := managed()
	c.gate, c.atGate = make(chan struct{}), make(chan struct{}, 1)
	c.steps = []string{"download", "apply"}
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepApply, Lines: []string{"line"}, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{}, c)
	if err := r.do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	<-c.atGate
	if v := r.cli(); v.State != "working" || v.Step != "Applying Spicetify: applying to Spotify" {
		t.Fatalf("working view = %+v", v)
	}
	close(c.gate)
	r.a.wait()
	if v := r.cli(); v.State != "failed" || v.Error != "Spicetify could not be applied to Spotify." || len(v.Lines) != 1 || v.Lines[0] != "line" {
		t.Fatalf("failed view = %+v", v)
	}
}

func TestCLIProgressStepsAreSentences(t *testing.T) {
	cases := []struct {
		spec cliSpec
		step string
		want string
	}{
		{cliSpec{kind: cliJobInstall}, "", "Installing Spicetify"},
		{cliSpec{kind: cliJobInstall}, "download", "Installing Spicetify: downloading"},
		{cliSpec{kind: cliJobInstall}, "unpack", "Installing Spicetify: unpacking"},
		{cliSpec{kind: cliJobInstall}, "setup", "Installing Spicetify: setting up"},
		{cliSpec{kind: cliJobInstall}, "apply", "Installing Spicetify: applying to Spotify"},
		{cliSpec{kind: cliJobUpdate}, "download", "Updating Spicetify: downloading"},
		{cliSpec{kind: cliJobRemove}, "restore", "Removing Spicetify: putting Spotify back"},
	}
	for _, tc := range cases {
		if got := tc.spec.working(tc.step); got != tc.want {
			t.Errorf("working(%v, %q) = %q, want %q", tc.spec.kind, tc.step, got, tc.want)
		}
	}
}

func TestCLIFailureSentencesPerStep(t *testing.T) {
	cases := map[spicetifycli.Step]string{
		spicetifycli.StepDownload:    "Spicetify could not be downloaded.",
		spicetifycli.StepUnpack:      "Spicetify could not be unpacked.",
		spicetifycli.StepSetup:       "Spicetify could not be set up.",
		spicetifycli.StepMarketplace: "Marketplace could not be installed.",
		spicetifycli.StepApply:       "Spicetify could not be applied to Spotify.",
		spicetifycli.StepRestore:     "Spotify could not be put back as it was.",
		spicetifycli.StepDelete:      "Spicetify could not be removed.",
	}
	for step, want := range cases {
		c := &fakeCLI{spotify: true, err: &spicetifycli.JobError{Step: step, Err: errors.New("x")}}
		r := newCLIRig(t, config.Config{}, c)
		if err := r.do("cliInstall", map[string]bool{"marketplace": false}); err != nil {
			t.Fatal(err)
		}
		r.a.wait()
		if v := r.cli(); v.State != "failed" || v.Error != want {
			t.Errorf("step %s: %+v, want %q", step, v, want)
		}
	}
	// Anything else, and a command that ran out of time.
	c := &fakeCLI{spotify: true, err: errors.New("boom")}
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliInstall", nil)
	r.a.wait()
	if v := r.cli(); v.Error != "Something went wrong." {
		t.Errorf("plain error: %+v", v)
	}
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepApply, Err: context.DeadlineExceeded}
	_ = r.do("cliRetry", nil)
	r.a.wait()
	if v := r.cli(); v.Error != "Spicetify did not finish in time." {
		t.Errorf("deadline: %+v", v)
	}
}

func TestCLIApplyFailureWithNewerSpicetifyAvailableSaysSo(t *testing.T) {
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepApply, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{}, c)
	r.learnLatest(t, "2.46.7")
	_ = r.do("cliApply", nil)
	r.a.wait()
	if v := r.cli(); !strings.Contains(v.Error, "Spotify may be newer than this Spicetify supports") {
		t.Errorf("error = %q", v.Error)
	}
}

func TestCLIBusyRefusesEveryAction(t *testing.T) {
	c := &fakeCLI{spotify: true, gate: make(chan struct{})}
	r := newCLIRig(t, config.Config{}, c)
	if err := r.do("cliInstall", map[string]bool{"marketplace": true}); err != nil {
		t.Fatal(err)
	}
	for _, act := range []string{"cliInstall", "cliUpdate", "cliApply", "cliMarketplace", "cliRemove", "cliUnregister", "cliRetry"} {
		err := r.do(act, nil)
		if act == "cliRetry" {
			if err == nil {
				t.Errorf("%s ran while busy", act)
			}
			continue
		}
		if err == nil || err.Error() != "Spicetify is busy." {
			t.Errorf("%s while busy: %v", act, err)
		}
	}
	close(c.gate)
	r.a.wait()
	if c.count("Install") != 1 || !c.marketplaceArg {
		t.Errorf("calls %v marketplace %v", c.calls, c.marketplaceArg)
	}
}

func TestCLISelfUpdateDoesNotStartWhileAJobRuns(t *testing.T) {
	c := managed()
	c.gate = make(chan struct{})
	r := newCLIRig(t, config.Config{}, c)
	r.f.latest.Version = "2.0.0"
	_ = r.do("checkUpdate", nil)
	r.a.wait()
	if err := r.do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.do("startUpdate", nil); err == nil || err.Error() != "Spicetify is busy." {
		t.Errorf("startUpdate during a job: %v", err)
	}
	if r.f.count("Fetch") != 0 {
		t.Error("the companion's update was fetched during a job")
	}
	r.a.Tick() // the automatic update is off here, but a tick must not start one either
	close(c.gate)
	r.a.wait()
	if err := r.do("startUpdate", nil); err != nil {
		t.Errorf("after the job: %v", err)
	}
	r.a.wait()
	if r.f.count("Fetch") != 1 {
		t.Errorf("calls %s", r.f.order())
	}
}

func TestCLIJobRefusedWhileTheCompanionUpdates(t *testing.T) {
	r := newCLIRig(t, config.Config{}, managed())
	r.f.latest.Version = "2.0.0"
	_ = r.do("checkUpdate", nil)
	r.a.wait()
	r.f.fetchGate = make(chan struct{})
	if err := r.do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.do("cliApply", nil); err == nil {
		t.Error("a Spicetify job started while the companion was replacing itself")
	}
	close(r.f.fetchGate)
	r.a.wait()
}

func TestCLIActionsNeedTheRightState(t *testing.T) {
	r := newCLIRig(t, config.Config{}, &fakeCLI{})
	if err := r.do("cliInstall", nil); err == nil || err.Error() != "Install the Spotify desktop app first." {
		t.Errorf("install without Spotify: %v", err)
	}
	for _, act := range []string{"cliApply", "cliMarketplace", "cliRemove", "cliUpdate"} {
		if err := r.do(act, nil); err == nil {
			t.Errorf("%s ran with nothing installed", act)
		}
	}
	e := newCLIRig(t, config.Config{}, &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true})
	e.learnLatest(t, "2.46.7")
	if err := e.do("cliUpdate", nil); err == nil {
		t.Error("an install the companion did not make was updated")
	}
	if err := e.do("cliInstall", nil); err == nil {
		t.Error("installed over an existing install")
	}
	if err := e.do("cliRetry", nil); err == nil || err.Error() != "There is nothing to try again." {
		t.Errorf("retry with no failure: %v", err)
	}
}

func TestCLIRetryRepeatsTheFailedJob(t *testing.T) {
	c := &fakeCLI{spotify: true, err: &spicetifycli.JobError{Step: spicetifycli.StepDownload, Err: errors.New("x")}}
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliInstall", map[string]bool{"marketplace": true})
	r.a.wait()
	c.mu.Lock()
	c.err = nil
	c.marketplaceArg = false
	c.mu.Unlock()
	if err := r.do("cliRetry", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if c.count("Install") != 2 || !c.marketplaceArg {
		t.Errorf("calls %v marketplace %v", c.calls, c.marketplaceArg)
	}
	if r.cli().State == "failed" {
		t.Error("still failed after a good retry")
	}
}

func TestCLIInstallRemembersAFreshInstall(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		c := &fakeCLI{spotify: true, fresh: fresh}
		r := newCLIRig(t, config.Config{SpicetifySeenConnected: true}, c)
		_ = r.do("cliInstall", nil)
		r.a.wait()
		cfg := r.store.Get()
		if cfg.SpicetifyByWoWify != fresh {
			t.Errorf("fresh=%v: byWoWify=%v", fresh, cfg.SpicetifyByWoWify)
		}
		if cfg.SpicetifySeenConnected {
			t.Errorf("fresh=%v: seen-connected not cleared by the apply", fresh)
		}
	}
	// A failed install records nothing.
	c := &fakeCLI{spotify: true, fresh: true, err: errors.New("x")}
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliInstall", nil)
	r.a.wait()
	if r.store.Get().SpicetifyByWoWify {
		t.Error("a failed install was recorded as made by WoWify")
	}
}

func TestCLIRemoveDeletesFoldersOnlyWhenWoWifyMadeTheInstall(t *testing.T) {
	cases := []struct {
		name   string
		kind   string
		byUs   bool
		delete bool
	}{
		{"managed and made by WoWify", "managed", true, true},
		{"managed but not made by WoWify", "managed", false, false},
		{"external though flagged", "external", true, false},
		{"external", "external", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fakeCLI{kind: tc.kind, version: "2.46.7", spotify: true, registered: true}
			cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifyByWoWify: tc.byUs, SpicetifySeenConnected: true, SpicetifyNotifiedVersion: "2.46.7", SpicetifyAutoUpdate: true}
			r := newCLIRig(t, cfg, c)
			if got := r.cli().CanRemoveFolders; got != tc.delete {
				t.Errorf("canRemoveFolders = %v, want %v", got, tc.delete)
			}
			if err := r.do("cliRemove", nil); err != nil {
				t.Fatal(err)
			}
			r.a.wait()
			if c.deleteArg != tc.delete {
				t.Errorf("deleteFolders = %v, want %v", c.deleteArg, tc.delete)
			}
			got := r.store.Get()
			if got.SpicetifyByWoWify || got.SpicetifySeenConnected || got.SpicetifyNotifiedVersion != "" {
				t.Errorf("flags after removing: %+v", got)
			}
			if !got.SpicetifyAutoUpdate {
				t.Error("the automatic-update choice was cleared")
			}
			// The mode stays Spicetify after a removal and the listener stays open: the
			// panel offers Install again.
			if got.Mode() != config.ModeSpicetify || r.link.count("Stop") != 0 {
				t.Errorf("mode %q after a removal, %d stops", got.Mode(), r.link.count("Stop"))
			}
		})
	}
}

func TestCLIRemoveFailureLeavesTheFlags(t *testing.T) {
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepRestore, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpicetifyByWoWify: true}, c)
	_ = r.do("cliRemove", nil)
	r.a.wait()
	got := r.store.Get()
	if got.Mode() != config.ModeSpicetify || !got.SpicetifyByWoWify {
		t.Errorf("a failed removal changed the settings: %+v", got)
	}
}

func TestCLIRemoveNamesTheFoldersItLeft(t *testing.T) {
	c := &fakeCLI{kind: "external", version: "2.46.7", spotify: true, registered: true, left: []string{`D:\keep`}}
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliRemove", nil)
	r.a.wait()
	if v := r.cli(); len(v.Lines) != 2 || !strings.Contains(v.Lines[0], `D:\keep`) ||
		v.Lines[1] != "Spicetify itself was installed another way. Remove it with the tool you installed it with." {
		t.Errorf("lines = %v", v.Lines)
	}
}

func TestCLIRemoveOfAnInstallWoWifyMadeHasNoInstalledElsewhereLine(t *testing.T) {
	c := &fakeCLI{kind: "managed", version: "2.46.7", spotify: true, registered: true}
	r := newCLIRig(t, config.Config{SpicetifyByWoWify: true}, c)
	_ = r.do("cliRemove", nil)
	r.a.wait()
	if v := r.cli(); len(v.Lines) != 0 {
		t.Errorf("lines = %v", v.Lines)
	}
}

func TestCLIMarketplaceFlagAfterInstallAndButton(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{}, c)
	if r.cli().Marketplace {
		t.Fatal("marketplace reported before it was installed")
	}
	_ = r.do("cliMarketplace", nil)
	r.a.wait()
	if !r.cli().Marketplace || c.count("Marketplace") != 1 {
		t.Errorf("view %+v calls %v", r.cli(), c.calls)
	}
}

func TestCLINeedsApplyTiming(t *testing.T) {
	cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}
	r := newCLIRig(t, cfg, managed())
	r.tick() // the extension is away from a running Spotify: the clock starts
	if r.state() != "installed" {
		t.Fatalf("at 0 s: %q", r.state())
	}
	r.advance(89 * time.Second)
	if got := r.state(); got != "installed" {
		t.Errorf("at 89 s: %q", got)
	}
	r.advance(2 * time.Second)
	if got := r.state(); got != "needsApply" {
		t.Errorf("at 91 s: %q", got)
	}
	if !r.a.Snapshot().SpotifyMark {
		t.Error("no mark on the Tools tab")
	}
}

func TestCLINeedsApplyConditions(t *testing.T) {
	lost := func(t *testing.T, r *cliRig) string {
		t.Helper()
		r.tick()
		r.advance(cliLostFor + time.Second)
		return r.state()
	}
	base := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}
	t.Run("never seen connected", func(t *testing.T) {
		r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, managed())
		if got := lost(t, r); got != "installed" {
			t.Errorf("%q", got)
		}
	})
	t.Run("another mode picked", func(t *testing.T) {
		r := newCLIRig(t, config.Config{SpotifyMode: config.ModeNative, SpicetifySeenConnected: true}, managed())
		if got := lost(t, r); got != "" {
			t.Errorf("%q: Spicetify was read outside its mode", got)
		}
	})
	t.Run("not registered", func(t *testing.T) {
		c := managed()
		c.registered = false
		r := newCLIRig(t, base, c)
		if got := lost(t, r); got != "installed" {
			t.Errorf("%q", got)
		}
	})
	t.Run("extension file missing", func(t *testing.T) {
		r := newCLIRig(t, base, managed())
		r.link.mu.Lock()
		r.link.present = false
		r.link.mu.Unlock()
		r.a.Refresh()
		if got := lost(t, r); got != "installed" {
			t.Errorf("%q", got)
		}
	})
	t.Run("Spotify not running", func(t *testing.T) {
		r := newCLIRig(t, base, managed())
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
		r.a.Refresh()
		if got := lost(t, r); got != "installed" {
			t.Errorf("%q", got)
		}
	})
	t.Run("connected again", func(t *testing.T) {
		r := newCLIRig(t, base, managed())
		r.tick()
		r.advance(cliLostFor + time.Second)
		r.link.mu.Lock()
		r.link.status = spicetify.Status{Connected: true}
		r.link.mu.Unlock()
		r.tick()
		if got := r.state(); got != "installed" {
			t.Errorf("%q", got)
		}
	})
	t.Run("a Spotify that just started is given the time", func(t *testing.T) {
		r := newCLIRig(t, base, managed())
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
		r.a.Refresh()
		r.tick()
		r.advance(time.Hour)
		r.mu.Lock()
		r.running = true
		r.mu.Unlock()
		r.a.Refresh()
		r.tick()
		if got := r.state(); got != "installed" {
			t.Errorf("%q right after Spotify started", got)
		}
	})
}

func TestCLISeenConnectedIsRememberedAndClearedByAnApply(t *testing.T) {
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify}, managed())
	r.link.mu.Lock()
	r.link.status = spicetify.Status{Connected: true}
	r.link.mu.Unlock()
	r.tick()
	if !r.store.Get().SpicetifySeenConnected {
		t.Fatal("a connected extension was not remembered")
	}
	_ = r.do("cliApply", nil)
	r.a.wait()
	if r.store.Get().SpicetifySeenConnected {
		t.Error("an apply did not clear it")
	}
}

func TestCLINeedsApplyIsNotifiedOncePerEntry(t *testing.T) {
	cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}
	r := newCLIRig(t, cfg, managed())
	r.tick()
	r.advance(cliLostFor + time.Second)
	for range 3 {
		r.tick()
	}
	want := "Spicetify needs applying again|Open Ikuya Addons Companion to fix it."
	if got := r.notified(); len(got) != 1 || got[0] != want {
		t.Fatalf("notifications = %v", got)
	}
	// Applying leaves the state; a new loss enters it again.
	_ = r.do("cliApply", nil)
	r.a.wait()
	r.store.Update(func(c *config.Config) { c.SpicetifySeenConnected = true })
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if got := r.notified(); len(got) != 2 {
		t.Errorf("notifications = %v", got)
	}
}

func TestCLINeedsApplyNotNotifiedWithTheWindowOpen(t *testing.T) {
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}, managed())
	r.f.windowOpen = true
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if got := r.notified(); len(got) != 0 {
		t.Errorf("notifications = %v", got)
	}
}

func TestCLIUpdateAvailableIsNotifiedOncePerVersionWhenAutoIsOff(t *testing.T) {
	r := newCLIRig(t, config.Config{}, managed())
	r.learnLatest(t, "2.46.7")
	r.tick()
	r.tick()
	want := "Spicetify 2.46.7 is available|Open Ikuya Addons Companion to update it."
	if got := r.notified(); len(got) != 1 || got[0] != want {
		t.Fatalf("notifications = %v", got)
	}
	if r.store.Get().SpicetifyNotifiedVersion != "2.46.7" {
		t.Error("the told version was not remembered")
	}
	// A new run of the program knows it was told.
	r2 := newCLIRig(t, config.Config{SpicetifyNotifiedVersion: "2.46.7"}, managed())
	r2.learnLatest(t, "2.46.7")
	r2.tick()
	if got := r2.notified(); len(got) != 0 {
		t.Errorf("told again after a restart: %v", got)
	}
	// An install the companion cannot update says nothing.
	r3 := newCLIRig(t, config.Config{}, &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true})
	r3.learnLatest(t, "2.46.7")
	r3.tick()
	if got := r3.notified(); len(got) != 0 {
		t.Errorf("external install notified: %v", got)
	}
}

func TestCLISpotifyMark(t *testing.T) {
	r := newCLIRig(t, config.Config{}, managed())
	if r.a.Snapshot().SpotifyMark {
		t.Error("mark on a current install")
	}
	r.learnLatest(t, "2.46.7")
	if !r.a.Snapshot().SpotifyMark {
		t.Error("no mark for an update the player has to start")
	}
	_ = r.do("setSpicetifyAutoUpdate", true)
	if r.a.Snapshot().SpotifyMark {
		t.Error("mark although the update is automatic")
	}
	e := newCLIRig(t, config.Config{}, &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true})
	e.learnLatest(t, "2.46.7")
	if e.a.Snapshot().SpotifyMark {
		t.Error("mark for an update the companion cannot make")
	}
}

func TestShowPageSpotifyIsAccepted(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{SetupDone: true})
	if err := a.Do("showPage", raw("spotify")); err != nil {
		t.Fatal(err)
	}
	if got := a.Snapshot().Page; got != "spotify" {
		t.Errorf("page = %q", got)
	}
	_ = store
	if err := a.Do("showPage", raw("nowhere")); err == nil {
		t.Error("an unknown page was accepted")
	}
}

func TestCLIAutoUpdateWaitsForPositiveQuiet(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{SpicetifyAutoUpdate: true}, c)
	r.learnLatest(t, "2.46.7")
	for _, tc := range []struct {
		name           string
		playing, known bool
	}{{"playing", true, true}, {"unknown", false, false}, {"contradictory", true, false}} {
		r.set(tc.playing, tc.known)
		r.tick()
		if c.count("Update") != 0 {
			t.Fatalf("updated while %s", tc.name)
		}
	}
	if got := r.notified(); len(got) != 0 {
		t.Fatalf("notified before updating: %v", got)
	}
	r.set(false, true)
	r.tick()
	if c.count("Update") != 1 {
		t.Fatalf("calls %v", c.calls)
	}
	if c.notifiesAtJob != 1 {
		t.Errorf("%d notifications had been sent when the job started, want 1", c.notifiesAtJob)
	}
	if got := r.notified(); len(got) != 1 || got[0] != "Updating Spicetify|Spotify will restart." {
		t.Errorf("notifications = %v", got)
	}
	if r.store.Get().SpicetifyNotifiedVersion != "" {
		t.Error("the update-available notice was sent as well")
	}
}

func TestCLIAutoUpdateOnlyForAManagedInstallAndOnlyWhenOn(t *testing.T) {
	ext := &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true}
	r := newCLIRig(t, config.Config{SpicetifyAutoUpdate: true}, ext)
	r.learnLatest(t, "2.46.7")
	r.tick()
	if ext.count("Update") != 0 {
		t.Error("an external install was updated")
	}
	c := managed()
	r2 := newCLIRig(t, config.Config{}, c)
	r2.learnLatest(t, "2.46.7")
	r2.tick()
	if c.count("Update") != 0 {
		t.Error("updated with the setting off")
	}
}

func TestCLIAutoUpdateIsNotRetriedForAFailedVersion(t *testing.T) {
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepDownload, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{SpicetifyAutoUpdate: true}, c)
	r.learnLatest(t, "2.46.7")
	r.tick()
	if c.count("Update") != 1 {
		t.Fatalf("calls %v", c.calls)
	}
	if r.state() != "failed" {
		t.Errorf("state %q", r.state())
	}
	want := []string{"Updating Spicetify|Spotify will restart.", "Spicetify could not be updated|Open Ikuya Addons Companion to see why."}
	if got := r.notified(); strings.Join(got, "#") != strings.Join(want, "#") {
		t.Errorf("notifications = %v", got)
	}
	for range 3 {
		r.advance(time.Minute)
		r.tick()
	}
	if c.count("Update") != 1 {
		t.Errorf("retried the failed version: %v", c.calls)
	}
	// A still newer version is tried.
	r.advance(2 * time.Hour)
	r.learnLatest(t, "2.46.8")
	r.tick()
	if c.count("Update") != 2 {
		t.Errorf("a newer version was not tried: %v", c.calls)
	}
}

func TestCLIAutoRepairFollowsTheSameRule(t *testing.T) {
	c := managed()
	cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true, SpicetifyAutoUpdate: true}
	r := newCLIRig(t, cfg, c)
	r.set(true, true)
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if c.count("Apply") != 0 {
		t.Fatal("repaired while music played")
	}
	r.set(false, true)
	r.tick()
	if c.count("Apply") != 1 {
		t.Fatalf("calls %v", c.calls)
	}
	if got := r.notified(); len(got) != 1 || !strings.HasPrefix(got[0], "Applying Spicetify again|") {
		t.Errorf("notifications = %v", got)
	}
}

func TestCLIAutoRepairFailureIsNotRetried(t *testing.T) {
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepApply, Err: errors.New("x")}
	cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true, SpicetifyAutoUpdate: true}
	r := newCLIRig(t, cfg, c)
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	for range 3 {
		r.advance(time.Minute)
		r.tick()
	}
	if c.count("Apply") != 1 {
		t.Errorf("calls %v", c.calls)
	}
}

func TestNotificationsOffSilencesEverything(t *testing.T) {
	// The existing release notice.
	f := newFake()
	a, _ := newApp(t, f, config.Config{NotificationsOff: true})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if len(f.notifies) != 0 {
		t.Errorf("the update notice went out: %v", f.notifies)
	}
	// The new ones: automatic update, its failure, needs applying, available.
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepDownload, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{NotificationsOff: true, SpicetifyAutoUpdate: true, SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}, c)
	r.learnLatest(t, "2.46.7")
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if c.count("Update") != 1 {
		t.Fatalf("the update did not run: %v", c.calls)
	}
	if got := r.notified(); len(got) != 0 {
		t.Errorf("notifications = %v", got)
	}
	r2 := newCLIRig(t, config.Config{NotificationsOff: true}, managed())
	r2.learnLatest(t, "2.46.7")
	r2.tick()
	if got := r2.notified(); len(got) != 0 {
		t.Errorf("notifications = %v", got)
	}
	// Turning them off at run time works too, and turning them on again.
	r3 := newCLIRig(t, config.Config{}, managed())
	_ = r3.do("setNotifications", false)
	if r3.a.Snapshot().Settings.Notifications || !r3.store.Get().NotificationsOff {
		t.Error("setNotifications(false) did not turn them off")
	}
	_ = r3.do("setNotifications", true)
	if !r3.a.Snapshot().Settings.Notifications {
		t.Error("setNotifications(true) did not turn them on")
	}
}

func TestCLILatestIsAskedAtMostOncePerHour(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{}, c)
	r.learnLatest(t, "2.46.7")
	_ = r.do("showPage", "spotify")
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Latest") != 1 {
		t.Fatalf("asked %d times within the hour", c.count("Latest"))
	}
	r.advance(59 * time.Minute)
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Latest") != 1 {
		t.Fatalf("asked again after 59 minutes")
	}
	r.advance(2 * time.Minute)
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Latest") != 2 {
		t.Errorf("not asked after an hour: %d", c.count("Latest"))
	}
	// The updates page does not ask.
	r.advance(2 * time.Hour)
	_ = r.do("showPage", "updates")
	r.a.wait()
	if c.count("Latest") != 2 {
		t.Error("asked from the updates page")
	}
}

func TestCLILatestRidesOnTheReleaseCheck(t *testing.T) {
	c := managed()
	c.latest = "2.46.7"
	r := newCLIRig(t, config.Config{}, c)
	r.tick() // the first tick makes the companion's own release check
	if c.count("Latest") != 1 || r.state() != "updateAvailable" {
		t.Errorf("asked %d times, state %q", c.count("Latest"), r.state())
	}
}

func TestCLILatestFailureKeepsTheLastAnswerAndWaitsAnHour(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{}, c)
	r.learnLatest(t, "2.46.7")
	r.advance(2 * time.Hour)
	c.mu.Lock()
	c.latestErr = errors.New("offline")
	c.latest = ""
	c.mu.Unlock()
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if r.state() != "updateAvailable" {
		t.Errorf("state %q", r.state())
	}
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Latest") != 2 {
		t.Errorf("asked %d times", c.count("Latest"))
	}
}

func TestCLIDiskIsNotReadByTheSnapshotAndSpicetifyIsRunOnlyWhenSomethingChanged(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{}, c)
	before := len(c.calls)
	for range 5 {
		r.a.Snapshot()
	}
	if len(c.calls) != before {
		t.Errorf("the snapshot ran %v", c.calls[before:])
	}
	// Nothing changes and no page is shown: an hour of ticks and refreshes
	// never runs Spicetify again.
	for range 60 {
		r.advance(time.Minute)
		r.a.Tick()
		r.a.wait()
		r.a.Refresh()
	}
	if c.count("Locate") != 1 || c.count("Registered") != 1 {
		t.Errorf("Spicetify was run without a reason: %d Locate, %d Registered", c.count("Locate"), c.count("Registered"))
	}
	// The disk changes: it is read at the next refresh.
	c.mu.Lock()
	c.fp = "changed"
	c.version = "2.46.9"
	c.mu.Unlock()
	r.a.Refresh()
	if c.count("Locate") != 2 || r.cli().Version != "2.46.9" {
		t.Errorf("a change was not noticed: %d reads, version %q", c.count("Locate"), r.cli().Version)
	}
	r.a.Refresh()
	if c.count("Locate") != 2 {
		t.Error("read again without a change")
	}
	// A job's end reads at once.
	_ = r.do("cliApply", nil)
	r.a.wait()
	if c.count("Locate") != 3 {
		t.Errorf("not read after a job: %d", c.count("Locate"))
	}
}

func TestCLIPageShownReadsAtMostOncePerMinute(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Locate") != 1 {
		t.Fatalf("read %d times within a minute of the last read", c.count("Locate"))
	}
	r.advance(time.Minute)
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Locate") != 2 {
		t.Errorf("not read after a minute: %d", c.count("Locate"))
	}
	_ = r.do("showPage", "updates")
	r.advance(time.Hour)
	r.a.wait()
	r.a.Refresh()
	if c.count("Locate") != 2 {
		t.Errorf("the updates page read it: %d", c.count("Locate"))
	}
}

func TestCLIDiskIsNotReadWhileAJobRuns(t *testing.T) {
	c := managed()
	c.gate = make(chan struct{})
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliApply", nil)
	r.advance(time.Hour)
	r.a.Refresh()
	if c.count("Locate") != 1 {
		t.Errorf("read during a job: %d", c.count("Locate"))
	}
	close(c.gate)
	r.a.wait()
}

func TestCLISnapshotShape(t *testing.T) {
	r := newCLIRig(t, config.Config{}, managed())
	b, err := json.Marshal(r.a.Snapshot().Spotify.CLI)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"state":"installed","version":"2.46.1","latest":"","external":false,"step":"","error":"","lines":[],"canRemoveFolders":false,"keepsUserData":false,"marketplace":false,"registered":true}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	var m map[string]json.RawMessage
	all, _ := json.Marshal(r.a.Snapshot())
	_ = json.Unmarshal(all, &m)
	for _, k := range []string{"spotifyMark", "settings"} {
		if _, ok := m[k]; !ok {
			t.Errorf("snapshot lacks %q", k)
		}
	}
	var s struct {
		Settings map[string]any `json:"settings"`
	}
	_ = json.Unmarshal(all, &s)
	if s.Settings["notifications"] != true || s.Settings["spicetifyAutoUpdate"] != false {
		t.Errorf("settings = %v", s.Settings)
	}
}

func TestSetSpicetifyAutoUpdateRoundTrip(t *testing.T) {
	r := newCLIRig(t, config.Config{}, managed())
	if err := r.do("setSpicetifyAutoUpdate", true); err != nil {
		t.Fatal(err)
	}
	if !r.store.Get().SpicetifyAutoUpdate || !r.a.Snapshot().Settings.SpicetifyAutoUpdate {
		t.Error("not turned on")
	}
	if err := r.do("setSpicetifyAutoUpdate", "yes"); err == nil {
		t.Error("a non-boolean was accepted")
	}
	if err := r.do("setNotifications", "yes"); err == nil {
		t.Error("a non-boolean was accepted")
	}
}

func TestCLIPanicInAJobEndsAsAFailure(t *testing.T) {
	c := &panicCLI{fakeCLI: fakeCLI{spotify: true}}
	f := newFake()
	d := f.deps(t, config.Config{SpotifyMode: config.ModeSpicetify})
	d.CLI = c
	a := New(d)
	a.Refresh()
	if err := a.Do("cliInstall", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if v := a.Snapshot().Spotify.CLI; v.State != "failed" || v.Error != "Something went wrong." {
		t.Errorf("view = %+v", v)
	}
}

type panicCLI struct{ fakeCLI }

func (*panicCLI) Install(context.Context, bool, func(string)) (string, bool, error) { panic("boom") }

func TestCLIClockStartsAfreshWhenTheLinkIsSwitchedBackOn(t *testing.T) {
	cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true, SpicetifyAutoUpdate: true}
	c := managed()
	r := newCLIRig(t, cfg, c)
	if err := r.do("setSpotifyMode", map[string]any{"mode": "native"}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.advance(time.Hour)
	r.tick()
	if err := r.do("setSpotifyMode", map[string]any{"mode": "spicetify"}); err != nil {
		t.Fatal(err)
	}
	r.tick() // the clock starts now
	r.advance(89 * time.Second)
	r.tick()
	if got := r.state(); got != "installed" || c.count("Apply") != 0 {
		t.Fatalf("at 89 s: state %q, %d applies", got, c.count("Apply"))
	}
	r.advance(2 * time.Second)
	if got := r.state(); got != "needsApply" {
		t.Errorf("at 91 s: %q", got)
	}
}

func TestCLINeedsApplyAtExactlyNinetySeconds(t *testing.T) {
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}, managed())
	r.tick()
	r.advance(cliLostFor)
	if got := r.state(); got != "needsApply" {
		t.Errorf("at 90 s: %q", got)
	}
}

func TestCLIAFailedUpdateIsNotRetriedByTheAutomaticOneWhoeverStartedIt(t *testing.T) {
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepDownload, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{SpicetifyAutoUpdate: true}, c)
	r.set(true, true) // music plays, so the automatic update waits
	r.learnLatest(t, "2.46.7")
	r.tick()
	if err := r.do("cliUpdate", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	r.set(false, true)
	for range 5 {
		r.advance(time.Minute)
		r.tick()
	}
	if c.count("Update") != 1 {
		t.Fatalf("the failed version was tried again: %v", c.calls)
	}
	r.advance(2 * time.Hour)
	r.learnLatest(t, "2.46.8")
	r.tick()
	if c.count("Update") != 2 {
		t.Errorf("a newer version was not tried: %v", c.calls)
	}
}

func TestCLIAFailedApplyIsNotRetriedUntilTheExtensionHasConnectedAgain(t *testing.T) {
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepApply, Err: errors.New("x")}
	cfg := config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true, SpicetifyAutoUpdate: true}
	r := newCLIRig(t, cfg, c)
	r.set(true, true)
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if err := r.do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	r.set(false, true)
	for range 5 {
		r.advance(time.Minute)
		r.tick()
	}
	if c.count("Apply") != 1 {
		t.Fatalf("applied again by itself: %v", c.calls)
	}
	setConnected := func(v bool) {
		r.link.mu.Lock()
		r.link.status = spicetify.Status{Connected: v}
		r.link.mu.Unlock()
	}
	setConnected(true)
	r.tick()
	setConnected(false)
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if c.count("Apply") != 2 {
		t.Errorf("not tried after the extension connected again: %v", c.calls)
	}
}

func TestCLINotificationsCarryTheirPage(t *testing.T) {
	pages := func(r *cliRig) string {
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		return strings.Join(r.f.notifyPages, ",")
	}
	// The companion's own release: the Updates page.
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if got := strings.Join(f.notifyPages, ","); got != "updates" {
		t.Errorf("release notice pages = %q", got)
	}
	// Needs applying and an update of Spicetify: the Spotify tab.
	r := newCLIRig(t, config.Config{SpotifyMode: config.ModeSpicetify, SpicetifySeenConnected: true}, managed())
	r.learnLatest(t, "2.46.7")
	r.tick()
	r.advance(cliLostFor + time.Second)
	r.tick()
	if got := pages(r); got != "spotify,spotify" {
		t.Errorf("pages = %q, want spotify,spotify", got)
	}
	// An automatic update, started and failed.
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepDownload, Err: errors.New("x")}
	r2 := newCLIRig(t, config.Config{SpicetifyAutoUpdate: true}, c)
	r2.learnLatest(t, "2.46.7")
	r2.tick()
	if got := pages(r2); got != "spotify,spotify" {
		t.Errorf("automatic update pages = %q", got)
	}
}

func TestCLINotifiedVersionIsNotStoredWhileNotificationsAreOff(t *testing.T) {
	r := newCLIRig(t, config.Config{NotificationsOff: true}, managed())
	r.learnLatest(t, "2.46.7")
	r.tick()
	r.tick()
	if v := r.store.Get().SpicetifyNotifiedVersion; v != "" {
		t.Fatalf("stored %q although nothing was sent", v)
	}
	_ = r.do("setNotifications", true)
	r.tick()
	r.tick()
	if got := r.notified(); len(got) != 1 {
		t.Errorf("notifications = %v, want one", got)
	}
	if v := r.store.Get().SpicetifyNotifiedVersion; v != "2.46.7" {
		t.Errorf("stored %q", v)
	}
}

func TestCLIViewStaysWorkingUntilTheDiskHasBeenReadAgain(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{SpicetifyAutoUpdate: true}, c)
	c.mu.Lock()
	c.locateReached, c.locateGate = make(chan struct{}, 1), make(chan struct{})
	c.mu.Unlock()
	if err := r.do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	<-c.locateReached // the job is over and the re-read is blocked
	if v := r.cli(); v.State != "working" || v.Version != "2.46.1" {
		t.Fatalf("during the re-read: %+v", v)
	}
	if err := r.do("cliApply", nil); err == nil || err.Error() != "Spicetify is busy." {
		t.Errorf("a job started during the re-read: %v", err)
	}
	r.a.Tick() // must not act on the old state either
	c.mu.Lock()
	c.version = "2.46.9"
	c.mu.Unlock()
	close(c.locateGate)
	r.a.wait()
	if v := r.cli(); v.State != "installed" || v.Version != "2.46.9" {
		t.Errorf("after the re-read: %+v", v)
	}
	if c.count("Apply") != 1 {
		t.Errorf("calls %v", c.calls)
	}
}

func TestCLICloseStopsAJobAndNoJobStartsAfterIt(t *testing.T) {
	c := managed()
	c.gate, c.atGate = make(chan struct{}), make(chan struct{}, 1)
	r := newCLIRig(t, config.Config{}, c)
	if err := r.do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	<-c.atGate
	c.mu.Lock()
	ctx := c.lastCtx
	c.mu.Unlock()
	if ctx.Err() != nil {
		t.Fatal("the job's context ended before Close")
	}
	r.a.Close()
	if ctx.Err() == nil {
		t.Error("Close did not tell the job to stop")
	}
	close(c.gate)
	r.a.wait()
	if err := r.do("cliApply", nil); err == nil {
		t.Error("a job started after Close")
	}
}

func TestCLICloseBeforeAnyJobStillEndsTheContext(t *testing.T) {
	c := managed()
	r := newCLIRig(t, config.Config{}, c)
	r.a.Close() // no job has run, so no context exists yet
	if err := r.do("cliApply", nil); err == nil || err.Error() != "Ikuya Addons Companion is closing." {
		t.Errorf("job after Close: %v", err)
	}
	if r.a.cliContext().Err() == nil {
		t.Error("a context made after Close is alive")
	}
	if c.count("Apply") != 0 {
		t.Error("Apply ran after Close")
	}
}

func TestCLILatestIsAskedOnlyOfThoseItConcerns(t *testing.T) {
	c := &fakeCLI{spotify: true, latest: "2.46.7"} // no Spicetify
	r := newCLIRig(t, config.Config{}, c)
	r.f.latest.Version = "2.0.0"
	_ = r.do("checkUpdate", nil) // the daily release check
	r.a.wait()
	for range 3 {
		r.advance(2 * time.Hour)
		_ = r.do("showPage", "settings")
		r.tick()
	}
	if c.count("Latest") != 0 {
		t.Fatalf("asked %d times although no Spicetify is installed and Tools was never shown", c.count("Latest"))
	}
	_ = r.do("showPage", "spotify")
	r.a.wait()
	if c.count("Latest") != 1 {
		t.Errorf("not asked when Tools was shown: %d", c.count("Latest"))
	}
}

func TestCLIRegisterAddsTheExtensionToAnInstalledSpicetify(t *testing.T) {
	for _, kind := range []string{"managed", "external"} {
		c := &fakeCLI{kind: kind, version: "2.46.1", spotify: true, registered: false}
		c.gate, c.atGate = make(chan struct{}), make(chan struct{}, 1)
		r := newCLIRig(t, config.Config{SpicetifySeenConnected: true}, c)
		if v := r.cli(); v.State != "installed" || v.Registered {
			t.Fatalf("%s before: %+v", kind, v)
		}
		if err := r.do("cliRegister", nil); err != nil {
			t.Fatal(err)
		}
		<-c.atGate
		c.mu.Lock()
		c.registered = true // what the job did
		c.mu.Unlock()
		close(c.gate)
		r.a.wait()
		if v := r.cli(); v.State != "installed" || !v.Registered {
			t.Errorf("%s after: %+v", kind, v)
		}
		if c.count("Register") != 1 || r.store.Get().SpicetifySeenConnected {
			t.Errorf("%s: calls %v, seen-connected %v", kind, c.calls, r.store.Get().SpicetifySeenConnected)
		}
	}
	none := newCLIRig(t, config.Config{}, &fakeCLI{spotify: true})
	if err := none.do("cliRegister", nil); err == nil {
		t.Error("registered into nothing")
	}
}

func TestCLITryAgainIsDecidedFromWhatIsOnDiskNow(t *testing.T) {
	fail := func(step spicetifycli.Step) error {
		return &spicetifycli.JobError{Step: step, Err: errors.New("x")}
	}
	cases := []struct {
		name  string
		start *fakeCLI
		first string // the job that fails
		arg   any
		step  spicetifycli.Step
		after func(c *fakeCLI) // the disk after the failure
		want  string           // the job Try again runs ("" for none)
	}{
		{"install failed before anything was unpacked", &fakeCLI{spotify: true}, "cliInstall", map[string]bool{"marketplace": true}, spicetifycli.StepDownload,
			func(c *fakeCLI) {}, "Install"},
		{"install failed after unpacking, not registered", &fakeCLI{spotify: true}, "cliInstall", nil, spicetifycli.StepSetup,
			func(c *fakeCLI) { c.kind, c.version, c.registered, c.fp = "managed", "2.46.7", false, "a" }, "Register"},
		{"install failed at apply", &fakeCLI{spotify: true}, "cliInstall", nil, spicetifycli.StepApply,
			func(c *fakeCLI) { c.kind, c.version, c.registered, c.fp = "managed", "2.46.7", true, "a" }, "Apply"},
		{"install failed at Marketplace", &fakeCLI{spotify: true}, "cliInstall", map[string]bool{"marketplace": true}, spicetifycli.StepMarketplace,
			func(c *fakeCLI) { c.kind, c.version, c.registered, c.fp = "managed", "2.46.7", true, "a" }, "Marketplace"},
		{"update failed at apply, nothing newer left", managed(), "cliUpdate", nil, spicetifycli.StepApply,
			func(c *fakeCLI) { c.version, c.fp = "2.46.7", "a" }, "Apply"},
		{"update failed at download", managed(), "cliUpdate", nil, spicetifycli.StepDownload,
			func(c *fakeCLI) {}, "Update"},
		{"apply failed", managed(), "cliApply", nil, spicetifycli.StepApply, func(c *fakeCLI) {}, "Apply"},
		{"Marketplace failed", managed(), "cliMarketplace", nil, spicetifycli.StepMarketplace, func(c *fakeCLI) {}, "Marketplace"},
		{"register failed", &fakeCLI{kind: "external", version: "2.46.1", spotify: true}, "cliRegister", nil, spicetifycli.StepSetup,
			func(c *fakeCLI) {}, "Register"},
		{"unregister failed, still registered", &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true}, "cliUnregister", nil, spicetifycli.StepApply,
			func(c *fakeCLI) {}, "UnregisterExtension"},
		{"unregister failed, only the file is left", &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true}, "cliUnregister", nil, spicetifycli.StepDelete,
			func(c *fakeCLI) { c.registered, c.fp = false, "a" }, "UnregisterExtension"},
		{"unregister failed and the program is gone", &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true}, "cliUnregister", nil, spicetifycli.StepApply,
			func(c *fakeCLI) { c.kind, c.version, c.registered, c.fp = "", "", false, "a" }, ""},
		{"Marketplace failed without the extension registered", &fakeCLI{kind: "external", version: "2.46.1", spotify: true}, "cliMarketplace", nil, spicetifycli.StepMarketplace,
			func(c *fakeCLI) {}, "Marketplace"},
		{"apply failed and the program is gone", managed(), "cliApply", nil, spicetifycli.StepApply,
			func(c *fakeCLI) { c.kind, c.version, c.registered, c.fp = "", "", false, "a" }, ""},
		{"remove failed", managed(), "cliRemove", nil, spicetifycli.StepRestore, func(c *fakeCLI) {}, "Remove"},
		{"remove failed but the program is gone", managed(), "cliRemove", nil, spicetifycli.StepDelete,
			func(c *fakeCLI) { c.kind, c.version, c.registered, c.fp = "", "", false, "a" }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.start
			r := newCLIRig(t, config.Config{}, c)
			r.learnLatest(t, "2.46.7")
			c.mu.Lock()
			c.err = fail(tc.step)
			c.mu.Unlock()
			if err := r.do(tc.first, tc.arg); err != nil {
				t.Fatal(err)
			}
			r.a.wait()
			c.mu.Lock()
			c.err = nil
			tc.after(c)
			c.calls = nil
			c.mu.Unlock()
			r.a.Refresh()
			if r.state() != "failed" {
				t.Fatalf("state %q after the failure", r.state())
			}
			if err := r.do("cliRetry", nil); err != nil {
				t.Fatalf("Try again was refused: %v", err)
			}
			r.a.wait()
			var ran []string
			for _, call := range c.calls {
				if call != "Locate" && call != "Registered" && call != "SpotifyInstalled" && call != "Latest" {
					ran = append(ran, call)
				}
			}
			if tc.want == "" {
				if len(ran) != 0 || r.state() == "failed" {
					t.Errorf("ran %v, state %q", ran, r.state())
				}
				return
			}
			if len(ran) != 1 || ran[0] != tc.want {
				t.Errorf("ran %v, want %s", ran, tc.want)
			}
			if tc.want == "Install" && !c.marketplaceArg {
				t.Error("the Marketplace choice was lost")
			}
		})
	}
}

func TestCLIAFreshInstallThatFailedLaterIsStillRemembered(t *testing.T) {
	c := &fakeCLI{spotify: true, fresh: true, err: &spicetifycli.JobError{Step: spicetifycli.StepApply, Err: errors.New("x")}}
	r := newCLIRig(t, config.Config{}, c)
	c.mu.Lock()
	c.kind, c.version, c.registered = "managed", "2.46.7", true // it was unpacked
	c.mu.Unlock()
	_ = r.do("cliInstall", nil)
	r.a.wait()
	if !r.store.Get().SpicetifyByWoWify {
		t.Error("a folder WoWify made was not remembered")
	}
	// Nothing was unpacked: nothing to remember.
	c2 := &fakeCLI{spotify: true, fresh: true, err: &spicetifycli.JobError{Step: spicetifycli.StepDownload, Err: errors.New("x")}}
	r2 := newCLIRig(t, config.Config{}, c2)
	_ = r2.do("cliInstall", nil)
	r2.a.wait()
	if r2.store.Get().SpicetifyByWoWify {
		t.Error("remembered an install that never happened")
	}
}

func TestCLIDirectConnectionStaysOutOfAJobsWay(t *testing.T) {
	// A job runs only in Spicetify mode, where the direct connection is not in
	// use. The player may switch to Native the moment it ends (here the mode is set
	// in the store, as a switch would): the connection then still leaves Spotify
	// alone while the job runs and for a while after it, which Spicetify spends
	// restarting Spotify.
	c := managed()
	c.gate, c.atGate = make(chan struct{}), make(chan struct{}, 1)
	var link *fakeDirect
	r := newCLIRigWith(t, config.Config{SpotifyMode: config.ModeSpicetify, SpotifyDirect: true}, c, func(d *Deps) {
		link = &fakeDirect{state: "needsReopen", stray: true}
		d.Direct = link
		d.Playing = func() bool { return false }
	})
	r.advance(time.Minute)
	if err := r.do("cliApply", nil); err != nil {
		t.Fatal(err)
	}
	<-c.atGate
	_, _ = r.store.Update(func(c *config.Config) { c.SpotifyMode = config.ModeNative })
	r.a.Tick() // starts nothing, so there is nothing to wait for
	if link.count("Stray") != 0 || link.count("Open") != 0 {
		t.Fatalf("the direct connection acted during a job: %v", link.calls)
	}
	close(c.gate)
	r.a.wait()
	r.advance(59 * time.Second)
	r.tick()
	if link.count("Open") != 0 {
		t.Fatalf("reopened %d s after the job", 59)
	}
	r.advance(2 * time.Second)
	r.tick()
	if link.count("Open") != 1 {
		t.Errorf("did not reopen after the quiet time: %v", link.calls)
	}
}

func TestCLIUnregisterTakesOnlyTheExtensionOut(t *testing.T) {
	c := &fakeCLI{kind: "managed", version: "2.46.1", spotify: true, registered: true}
	c.gate, c.atGate = make(chan struct{}), make(chan struct{}, 1)
	c.steps = []string{string(spicetifycli.StepDelete)}
	r := newCLIRig(t, config.Config{SpicetifyByWoWify: true, SpicetifySeenConnected: true}, c)
	if v := r.cli(); v.State != "installed" || !v.Registered {
		t.Fatalf("before: %+v", v)
	}
	if err := r.do("cliUnregister", nil); err != nil {
		t.Fatal(err)
	}
	<-c.atGate
	if v := r.cli(); v.State != "working" || v.Step != "Removing the WoWify extension: removing files" {
		t.Errorf("during: %+v", v)
	}
	c.mu.Lock()
	c.registered = false // what the job did
	c.mu.Unlock()
	close(c.gate)
	r.a.wait()
	if v := r.cli(); v.State != "installed" || v.Registered || v.Version != "2.46.1" {
		t.Errorf("after: %+v", v)
	}
	if !r.store.Get().SpicetifyByWoWify {
		t.Error("Spicetify is still installed by WoWify")
	}
	if r.store.Get().SpicetifySeenConnected {
		t.Error("the extension has to connect again after Spotify was changed")
	}
	if c.count("UnregisterExtension") != 1 || c.count("Remove") != 0 {
		t.Errorf("calls %v", c.calls)
	}
	if !r.a.cli.quietUntil.After(r.a.d.Now()) {
		t.Error("no quiet period for the direct connection after the job")
	}
}

func TestCLIUnregisterNeedsSpicetify(t *testing.T) {
	none := newCLIRig(t, config.Config{}, &fakeCLI{spotify: true})
	if err := none.do("cliUnregister", nil); err == nil || err.Error() != "Spicetify is not installed." {
		t.Errorf("unregistered from nothing: %v", err)
	}
	if n := none.c.count("UnregisterExtension"); n != 0 {
		t.Errorf("the job ran %d times", n)
	}
}

func TestCLITryAgainAfterAnUnregisterThatLeftNothingOnlyClearsTheFailure(t *testing.T) {
	c := &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true,
		err: &spicetifycli.JobError{Step: spicetifycli.StepDelete, Err: errors.New("x")}}
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliUnregister", nil)
	r.a.wait()
	c.mu.Lock()
	c.err, c.registered, c.fp, c.calls = nil, false, "a", nil
	c.mu.Unlock()
	r.link.mu.Lock()
	r.link.present = false
	r.link.mu.Unlock()
	r.a.Refresh()
	if r.state() != "failed" {
		t.Fatalf("state %q", r.state())
	}
	if err := r.do("cliRetry", nil); err != nil {
		t.Fatal(err)
	}
	r.a.wait()
	if c.count("UnregisterExtension") != 0 || c.count("Apply") != 0 || c.count("Register") != 0 || r.state() == "failed" {
		t.Errorf("calls %v state %q", c.calls, r.state())
	}
}

func TestCLIViewSaysWhenTheUserDataFolderWouldStay(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     string
		byUs     bool
		dataKept bool
		want     bool
	}{
		{"made by WoWify, data folder elsewhere", "managed", true, true, true},
		{"made by WoWify, data folder deletable", "managed", true, false, false},
		{"not made by WoWify", "managed", false, true, false},
		{"external", "external", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &fakeCLI{kind: tc.kind, version: "2.46.7", spotify: true, registered: true, dataKept: tc.dataKept}
			r := newCLIRig(t, config.Config{SpicetifyByWoWify: tc.byUs}, c)
			if got := r.cli().KeepsUserData; got != tc.want {
				t.Errorf("KeepsUserData = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCLIFailedUnregisterDoesNotSayThatSpicetifyCouldNotBeRemoved(t *testing.T) {
	for step, want := range map[spicetifycli.Step]string{
		spicetifycli.StepDelete: "The WoWify extension could not be removed.",
		spicetifycli.StepApply:  "Spicetify could not be applied to Spotify.",
	} {
		c := &fakeCLI{kind: "external", version: "2.46.1", spotify: true, registered: true,
			err: &spicetifycli.JobError{Step: step, Err: errors.New("x")}}
		r := newCLIRig(t, config.Config{}, c)
		_ = r.do("cliUnregister", nil)
		r.a.wait()
		if v := r.cli(); v.State != "failed" || v.Error != want {
			t.Errorf("%s: %+v", step, v)
		}
	}
	// A failed removal of Spicetify itself keeps its own sentence.
	c := managed()
	c.err = &spicetifycli.JobError{Step: spicetifycli.StepDelete, Err: errors.New("x")}
	r := newCLIRig(t, config.Config{}, c)
	_ = r.do("cliRemove", nil)
	r.a.wait()
	if v := r.cli(); v.Error != "Spicetify could not be removed." {
		t.Errorf("remove: %+v", v)
	}
}
