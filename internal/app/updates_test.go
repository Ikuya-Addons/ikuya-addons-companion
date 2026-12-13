package app

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/update"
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
	want := Toast{Text: "WoWify 2.0.0 is ready to install", Action: "showPage:updates", Label: "See what changed"}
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
	if len(f.notifies) != 1 || f.notifies[0] != "WoWify 2.0.0 is available|Open WoWify to update." {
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
	if got := f.order(); got != "Writable,Fetch,Install,Swap,Quit" {
		t.Errorf("order = %s", got)
	}
	if len(f.swapArgs) != 1 || f.swapArgs[0] != "-updated" {
		t.Errorf("swap args %v", f.swapArgs)
	}
	if len(f.removed) != 0 {
		t.Errorf("temp dir removed after a successful swap: %v", f.removed)
	}
	if s := a.Snapshot(); s.Update.Done != 100 || s.Update.Total != 100 {
		t.Errorf("progress = %d/%d", s.Update.Done, s.Update.Total)
	}
}

func TestUpdateSkipsAddonForDevAndMissingFolder(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Dev: true}
	a := availableApp(t, f, config.Config{})
	_ = a.Do("startUpdate", nil)
	a.wait()
	if f.count("Install") != 0 || f.quits != 1 {
		t.Errorf("dev: %s", f.order())
	}

	f = newFake()
	f.rootOK = false
	a = availableApp(t, f, config.Config{})
	_ = a.Do("startUpdate", nil)
	a.wait()
	if f.count("Install") != 0 || f.quits != 1 {
		t.Errorf("no folder: %s", f.order())
	}
}

func TestUpdateFailureLeavesStateFailed(t *testing.T) {
	for name, set := range map[string]func(*fake){
		"fetch":   func(f *fake) { f.fetchErr = errors.New("checksum does not match") },
		"install": func(f *fake) { f.installErr = errors.New("file is locked") },
		"swap":    func(f *fake) { f.swapErr = errors.New("cannot start new version") },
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
	}{{engine.Linked, false}, {engine.Listening, false}, {engine.NoAddon, false}, {engine.Asleep, true}} {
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
	f.fetchGate = make(chan struct{})
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("installAddon", nil); err != nil {
		t.Fatal(err)
	}
	for _, act := range []string{"checkUpdate", "installAddon"} {
		if err := a.Do(act, nil); err == nil || err.Error() != "already working" {
			t.Errorf("%s: %v", act, err)
		}
	}
	close(f.fetchGate)
	a.wait()
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Errorf("refused after the first finished: %v", err)
	}
	a.wait()
}

func TestTickDoesNotBlockOnLongWork(t *testing.T) {
	f := newFake()
	f.fetchGate = make(chan struct{})
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("installAddon", nil)
	done := make(chan struct{})
	go func() { a.Tick(); a.Snapshot(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Tick or Snapshot blocked")
	}
	close(f.fetchGate)
	a.wait()
}

func TestTickRefreshesCacheEvery5s(t *testing.T) {
	f := newFake()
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
