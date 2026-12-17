package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

func TestUpdateAvailableToastWhenWindowOpen(t *testing.T) {
	f := newFake()
	f.windowOpen = true
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	s := a.Snapshot()
	if s.Update.State != "available" || s.Update.Version != "2.0.0" || s.Update.PageURL != "https://example.test/r" || s.Update.Notes != "notes" {
		t.Errorf("update = %+v", s.Update)
	}
	want := Toast{Text: "Ikuya Addons Companion 2.0.0 is ready to install", Action: "showPage:updates", Label: "See what changed"}
	if s.Toast == nil || *s.Toast != want {
		t.Errorf("toast = %+v", s.Toast)
	}
	if len(f.notifies) != 0 {
		t.Error("notified with the window open")
	}
}

func TestDismissedToastIsNotRaisedAgain(t *testing.T) {
	f := newFake()
	f.windowOpen = true
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	_ = a.Do("dismissToast", nil)
	if a.Snapshot().Toast != nil {
		t.Fatal("toast not cleared")
	}
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if a.Snapshot().Toast != nil {
		t.Error("dismissed version raised again")
	}
	f.latest.Version = "2.1.0"
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if a.Snapshot().Toast == nil {
		t.Error("a newer version should raise a toast")
	}
}

func TestUpdateAvailableNotifiesOncePerVersionWhenClosed(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	for range 2 {
		_ = a.Do("checkUpdate", nil)
		a.wait()
	}
	if len(f.notifies) != 1 || f.notifies[0] != "Ikuya Addons Companion 2.0.0 is available|Open Ikuya Addons Companion to update." {
		t.Errorf("notifies = %v", f.notifies)
	}
	if a.Snapshot().Toast != nil {
		t.Error("toast set with the window closed")
	}
	f.latest.Version = "2.0.1"
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if len(f.notifies) != 2 {
		t.Errorf("new version not notified: %v", f.notifies)
	}
}

func TestNotesAreTruncated(t *testing.T) {
	f := newFake()
	f.latest.Notes = strings.Repeat("é", 5000)
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if n := len([]rune(a.Snapshot().Update.Notes)); n != 4000 {
		t.Errorf("notes length %d", n)
	}
}

func TestSameVersionIsNotAvailable(t *testing.T) {
	f := newFake()
	f.latest.Version = "1.0.0"
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if s := a.Snapshot(); s.Update.State != "idle" || len(f.notifies) != 0 {
		t.Errorf("update = %+v", s.Update)
	}
}

func availableApp(t *testing.T, f *fake, cfg config.Config) *App {
	t.Helper()
	a, _ := newApp(t, f, cfg)
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if a.Snapshot().Update.State != "available" {
		t.Fatal("setup: update not available")
	}
	return a
}

func TestStartUpdateWhileLinkedNeedsConfirm(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	f.status = engine.Status{Phase: engine.Linked}
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	s := a.Snapshot()
	if !s.Update.NeedsConfirm || s.Update.State != "available" || f.count("Fetch") != 0 || f.count("Writable") != 0 {
		t.Fatalf("update = %+v calls %s", s.Update, f.order())
	}
	if err := a.Do("confirmUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("Swap") != 1 || f.quits != 1 {
		t.Errorf("calls %s", f.order())
	}
}

func TestStartUpdateWhenNotLinkedRuns(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	f.status = engine.Status{Phase: engine.Listening}
	_ = a.Do("startUpdate", nil)
	a.wait()
	if f.quits != 1 {
		t.Errorf("calls %s", f.order())
	}
}

func TestStartUpdateWithNothingAvailable(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	if err := a.Do("startUpdate", nil); err == nil {
		t.Fatal("accepted")
	}
}

func TestUpdateSequenceOrder(t *testing.T) {
	f := newFake()
	f.fetchProg = [][2]int64{{10, 100}, {150, 100}}
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
	if got := strings.Join(f.swapArgs, " "); got != "-updated" {
		t.Errorf("swap args %q", got)
	}
	if len(f.removed) != 1 {
		t.Errorf("temp dir not removed after a successful swap: %v", f.removed)
	}
	if s := a.Snapshot(); s.Update.Done != 100 || s.Update.Total != 100 {
		t.Errorf("progress = %d/%d", s.Update.Done, s.Update.Total)
	}
}

func TestUpdateFailureLeavesStateFailed(t *testing.T) {
	for name, set := range map[string]func(*fake){
		"fetch": func(f *fake) { f.fetchErr = errors.New("checksum does not match") },
		"swap":  func(f *fake) { f.swapErr = errors.New("cannot start new version") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			set(f)
			a := availableApp(t, f, config.Config{})
			_ = a.Do("startUpdate", nil)
			a.wait()
			s := a.Snapshot()
			if s.Update.State != "failed" || !strings.HasSuffix(s.Update.Error, ".") || s.Update.Error[0] < 'A' || s.Update.Error[0] > 'Z' {
				t.Errorf("update = %+v", s.Update)
			}
			if f.quits != 0 || len(f.removed) != 1 || s.Toast == nil || s.Toast.Text != s.Update.Error {
				t.Errorf("quits %d removed %v toast %+v", f.quits, f.removed, s.Toast)
			}
			if name != "swap" && f.count("Swap") != 0 {
				t.Error("swapped after a failure")
			}
		})
	}
}

func TestNotWritable(t *testing.T) {
	f := newFake()
	f.writableErr = update.ErrNotWritable
	a := availableApp(t, f, config.Config{})
	_ = a.Do("startUpdate", nil)
	a.wait()
	if s := a.Snapshot(); s.Update.State != "notWritable" || f.count("Fetch") != 0 || f.quits != 0 {
		t.Errorf("update %+v calls %s", s.Update, f.order())
	}
}

func TestAutoUpdateOffByDefault(t *testing.T) {
	f := newFake()
	f.status = engine.Status{Phase: engine.Asleep}
	a, _ := newApp(t, f, config.Config{})
	a.Tick()
	a.wait()
	a.Tick()
	a.wait()
	if f.count("Fetch") != 0 || f.quits != 0 {
		t.Errorf("updated without being asked: %s", f.order())
	}
}

func TestAutoUpdateOnlyWhenAsleep(t *testing.T) {
	for _, tc := range []struct {
		phase engine.Phase
		runs  bool
	}{{engine.Linked, false}, {engine.Listening, false}, {engine.NoAddon, false}, {engine.Stopped, false}, {engine.Asleep, true}} {
		f := newFake()
		f.status = engine.Status{Phase: tc.phase}
		a, _ := newApp(t, f, config.Config{AutoUpdate: true})
		a.Tick() // checks
		a.wait()
		a.Tick() // may update
		a.wait()
		if ran := f.quits == 1; ran != tc.runs {
			t.Errorf("phase %v: ran %v, want %v (%s)", tc.phase, ran, tc.runs, f.order())
		}
	}
}

func TestCheckEvery24h(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	tick := func(after time.Duration) {
		f.mu.Lock()
		f.now = f.now.Add(after)
		f.mu.Unlock()
		a.Tick()
		a.wait()
	}
	tick(0)
	if f.count("Latest") != 1 {
		t.Fatal("no check at the first tick")
	}
	tick(23 * time.Hour)
	if f.count("Latest") != 1 {
		t.Error("checked early")
	}
	tick(time.Hour)
	if f.count("Latest") != 2 {
		t.Error("no check after 24 h")
	}
}

func TestFailedCheckRetriesAfterAnHour(t *testing.T) {
	f := newFake()
	f.latestErr = errors.New("no network")
	a, _ := newApp(t, f, config.Config{})
	tick := func(after time.Duration) {
		f.mu.Lock()
		f.now = f.now.Add(after)
		f.mu.Unlock()
		a.Tick()
		a.wait()
	}
	tick(0)
	tick(59 * time.Minute)
	if f.count("Latest") != 1 {
		t.Error("retried early")
	}
	tick(time.Minute)
	if f.count("Latest") != 2 {
		t.Error("no retry after an hour")
	}
	if s := a.Snapshot(); s.Update.Error != "No network." || s.Toast != nil {
		t.Errorf("update %+v toast %+v (scheduled failures stay quiet)", s.Update, s.Toast)
	}
}

func TestSecondLongActionRefused(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.assetGate = make(chan struct{})
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("installAddon", nil); err != nil {
		t.Fatal(err)
	}
	for _, act := range []string{"checkUpdate", "installAddon"} {
		if err := a.Do(act, nil); err == nil || err.Error() != "Already working" {
			t.Errorf("%s: %v", act, err)
		}
	}
	close(f.assetGate)
	a.wait()
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Errorf("refused after the first finished: %v", err)
	}
	a.wait()
}

func TestTickDoesNotBlockOnLongWork(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.assetGate = make(chan struct{})
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("installAddon", nil)
	done := make(chan struct{})
	go func() { a.Tick(); a.Snapshot(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Tick or Snapshot blocked")
	}
	close(f.assetGate)
	a.wait()
}

func TestTickRefreshesCacheEvery5sWhileTheWindowIsOpen(t *testing.T) {
	f := newFake()
	f.windowOpen = true
	a, _ := newApp(t, f, config.Config{})
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.mu.Lock()
	f.now = f.now.Add(4 * time.Second)
	f.mu.Unlock()
	a.Tick()
	a.wait()
	if a.Snapshot().Addon.State != "missing" {
		t.Error("refreshed before 5 s")
	}
	f.mu.Lock()
	f.now = f.now.Add(time.Second)
	f.mu.Unlock()
	a.Tick()
	a.wait()
	if a.Snapshot().Addon.State != "ok" {
		t.Error("not refreshed after 5 s")
	}
}

func TestUpdateCanBeRetriedAfterFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		set   func(*fake)
		clear func(*fake)
		state UpdateState
	}{
		"failed":      {func(f *fake) { f.swapErr = errors.New("busy") }, func(f *fake) { f.swapErr = nil }, "failed"},
		"notWritable": {func(f *fake) { f.writableErr = update.ErrNotWritable }, func(f *fake) { f.writableErr = nil }, "notWritable"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			tc.set(f)
			a := availableApp(t, f, config.Config{})
			_ = a.Do("startUpdate", nil)
			a.wait()
			if s := a.Snapshot(); s.Update.State != tc.state {
				t.Fatalf("setup: state %q", s.Update.State)
			}
			tc.clear(f)
			if err := a.Do("startUpdate", nil); err != nil {
				t.Fatalf("retry refused: %v", err)
			}
			a.wait()
			if f.quits != 1 {
				t.Errorf("retry did not finish: %s", f.order())
			}
		})
	}
}

func TestFailedAutoUpdateIsNotRetriedByTick(t *testing.T) {
	f := newFake()
	f.status = engine.Status{Phase: engine.Asleep}
	f.fetchErr = errors.New("offline")
	a, _ := newApp(t, f, config.Config{AutoUpdate: true})
	a.Tick() // checks
	a.wait()
	a.Tick() // tries once
	a.wait()
	if f.count("Fetch") != 1 || a.Snapshot().Update.State != "failed" {
		t.Fatalf("setup: %s state %q", f.order(), a.Snapshot().Update.State)
	}
	for range 5 {
		a.Tick()
		a.wait()
	}
	if f.count("Fetch") != 1 || f.count("Latest") != 1 {
		t.Errorf("retried by itself: %s", f.order())
	}
}

func TestCheckKeepsKnownReleaseAvailable(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	f.latestGate = make(chan struct{})
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	s := a.Snapshot()
	if s.Update.State != "available" || s.Update.Version != "2.0.0" {
		t.Errorf("while checking: %+v", s.Update)
	}
	close(f.latestGate)
	a.wait()
	if a.Snapshot().Update.State != "available" {
		t.Error("lost after the check")
	}

	// With nothing known yet the page may show the check.
	g := newFake()
	g.latestGate = make(chan struct{})
	b, _ := newApp(t, g, config.Config{})
	_ = b.Do("checkUpdate", nil)
	if st := b.Snapshot().Update.State; st != "checking" {
		t.Errorf("first check shows %q", st)
	}
	close(g.latestGate)
	b.wait()
}

func TestUpdateToastReplacesToastWithoutAction(t *testing.T) {
	f := newFake()
	f.windowOpen = true
	f.withAddonAsset()
	f.installErr = errors.New("disk is full")
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("installAddon", nil)
	a.wait()
	if s := a.Snapshot(); s.Toast == nil || s.Toast.Action != "" {
		t.Fatalf("setup: toast %+v", s.Toast)
	}
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if s := a.Snapshot(); s.Toast == nil || s.Toast.Action != "showPage:updates" {
		t.Errorf("toast = %+v", s.Toast)
	}
}

func TestRetryWhileLinkedStillNeedsConfirm(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	f.swapErr = errors.New("busy")
	_ = a.Do("startUpdate", nil)
	a.wait()
	if s := a.Snapshot(); s.Update.State != "failed" {
		t.Fatalf("state = %q", s.Update.State)
	}
	f.swapErr = nil
	f.status = engine.Status{Phase: engine.Linked}
	swaps := f.count("Swap")
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if s := a.Snapshot(); !s.Update.NeedsConfirm || f.count("Swap") != swaps {
		t.Fatalf("update = %+v calls %s", s.Update, f.order())
	}
	if err := a.Do("confirmUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.quits != 1 {
		t.Errorf("calls %s", f.order())
	}
}

func TestNotifiedVersionIsRemembered(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if len(f.notifies) != 1 || store.Get().NotifiedVersion != "2.0.0" {
		t.Fatalf("notifies %v, saved %q", f.notifies, store.Get().NotifiedVersion)
	}

	// A new process with the saved value says nothing about the same version.
	g := newFake()
	b, _ := newApp(t, g, config.Config{NotifiedVersion: "2.0.0"})
	_ = b.Do("checkUpdate", nil)
	b.wait()
	if len(g.notifies) != 0 {
		t.Errorf("notified again: %v", g.notifies)
	}
	if b.Snapshot().Update.State != "available" {
		t.Error("update not offered")
	}
	g.latest.Version = "2.0.1"
	_ = b.Do("checkUpdate", nil)
	b.wait()
	if len(g.notifies) != 1 {
		t.Errorf("newer version not notified: %v", g.notifies)
	}
}

func TestPanicInLookupIsContained(t *testing.T) {
	f := newFake()
	f.latestPanic = true
	a, _ := newApp(t, f, config.Config{})
	a.Tick()
	a.wait()
	s := a.Snapshot()
	if s.Update.State != "idle" || s.Update.Error == "" {
		t.Fatalf("update = %+v", s.Update)
	}
	for range 3 {
		a.Tick()
		a.wait()
	}
	if f.count("Latest") != 1 {
		t.Errorf("retried at once: %d lookups", f.count("Latest"))
	}
	f.mu.Lock()
	f.now = f.now.Add(time.Hour)
	f.mu.Unlock()
	f.latestPanic = false
	a.Tick()
	a.wait()
	if f.count("Latest") != 2 || a.Snapshot().Update.State != "available" {
		t.Errorf("no retry after an hour: %s", f.order())
	}
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Errorf("busy flag left set: %v", err)
	}
	a.wait()
}

func TestPanicInUpdateFailsIt(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	f.mu.Lock()
	f.fetchPanic = true
	f.mu.Unlock()
	_ = a.Do("startUpdate", nil)
	a.wait()
	s := a.Snapshot()
	if s.Update.State != "failed" || s.Update.Error == "" || f.quits != 0 {
		t.Fatalf("update = %+v quits %d", s.Update, f.quits)
	}
	if len(f.removed) != 1 {
		t.Errorf("temp folder left: %v", f.removed)
	}
	f.fetchPanic = false
	if err := a.Do("startUpdate", nil); err != nil {
		t.Errorf("cannot retry: %v", err)
	}
	a.wait()
}

func TestTickRefreshesCacheEveryMinuteWhileTheWindowIsClosed(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.mu.Lock()
	f.now = f.now.Add(59 * time.Second)
	f.mu.Unlock()
	a.Tick()
	a.wait()
	if a.Snapshot().Addon.State != "missing" {
		t.Error("refreshed before a minute with the window closed")
	}
	f.mu.Lock()
	f.now = f.now.Add(time.Second)
	f.mu.Unlock()
	a.Tick()
	a.wait()
	if a.Snapshot().Addon.State != "ok" {
		t.Error("not refreshed after a minute")
	}
}

func TestUpdateAvailable(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	if a.UpdateAvailable() {
		t.Error("available before any lookup")
	}
	b := availableApp(t, newFake(), config.Config{SetupDone: true})
	if !b.UpdateAvailable() {
		t.Error("not available after a lookup found a newer release")
	}
}

// Memory is asked to be returned as soon as the download is over, whether it
// worked or not, and before anything is installed.
func TestUpdateAsksForMemoryToBeReturnedAfterTheDownload(t *testing.T) {
	for _, fetchErr := range []error{nil, errors.New("checksum does not match")} {
		f := newFake()
		f.fetchErr = fetchErr
		d := f.deps(t, config.Config{})
		d.Trim = func() { f.rec("Trim") }
		a := New(d)
		_ = a.Do("checkUpdate", nil)
		a.wait()
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		_ = a.Do("startUpdate", nil)
		a.wait()
		if got := f.order(); !strings.HasPrefix(got, "Writable,Fetch,Trim") {
			t.Errorf("fetch error %v: order %s", fetchErr, got)
		}
	}
}

// The update view carries only what the page reads: the versions of the parts
// are on their rows, and the question arrives whole as confirmText.
func TestSnapshotUpdateHoldsNoUnreadKeys(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	b, err := json.Marshal(a.Snapshot().Update)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"latest", "addonLatest", "confirmNote"} {
		if _, ok := keys[gone]; ok {
			t.Errorf("the update view still carries %q", gone)
		}
	}
	if row := a.Snapshot().Parts; row.Companion.Latest != "2.0.0" || row.Addon.Latest != "2.0.0" {
		t.Errorf("rows = %+v", row)
	}
}

// A refusal is shown to the player as it is, so it starts with a capital letter.
func TestRefusalsStartWithACapital(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	a, _ := newApp(t, f, config.Config{})
	check := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: no refusal", name)
			return
		}
		if r, _ := utf8.DecodeRuneInString(err.Error()); !unicode.IsUpper(r) {
			t.Errorf("%s: %q does not start with a capital", name, err)
		}
	}
	check("nothing to install", a.Do("installAddon", nil))
	check("no update", a.Do("startUpdate", nil))
	check("nothing to update", a.Do("updateAll", nil))
	check("nothing to confirm", a.Do("confirmUpdate", nil))
	a.mu.Lock()
	a.busy = true
	a.mu.Unlock()
	check("busy", a.Do("checkUpdate", nil))
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
}

// Finishing setup by hand needs the choice saved: when it cannot be, the player
// is told and stays on the setup page.
func TestInstallAddonMyselfReportsASaveError(t *testing.T) {
	f := newFake()
	d := f.deps(t, config.Config{})
	d.Store = config.NewStore(t.TempDir(), config.Config{}) // a folder is not a settings file
	a := New(d)
	if err := a.Do("installAddonMyself", nil); err == nil {
		t.Fatal("a failed save was not reported")
	}
	if s := a.Snapshot(); s.SetupDone || s.Page != "setup" {
		t.Errorf("setupDone %v page %q", s.SetupDone, s.Page)
	}
}

// A Yes that arrives while a job runs is refused as busy, and the job goes on.
func TestConfirmUpdateWhileAJobRunsIsRefused(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{})
	f.status = engine.Status{Phase: engine.Linked}
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	if !a.Snapshot().Update.NeedsConfirm {
		t.Fatal("setup: no question")
	}
	a.mu.Lock()
	a.busy = true // a job of another kind holds the gate
	a.mu.Unlock()
	if err := a.Do("confirmUpdate", nil); err == nil || err.Error() != errAlreadyBusy {
		t.Errorf("err = %v", err)
	}
	if f.count("Fetch") != 0 || f.count("Swap") != 0 {
		t.Errorf("the update started: %s", f.order())
	}
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
}
