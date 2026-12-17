package app

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
)

// autoFake is a game that is closed, with both parts a release behind.
func autoFake() *fake {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	f.status = engine.Status{Phase: engine.Asleep}
	return f
}

// autoTicks runs n ticks, waiting for the work of each to end.
func autoTicks(a *App, n int) {
	for range n {
		a.Tick()
		a.wait()
	}
}

func TestEachSwitchRunsOnlyItsOwnPart(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.Config
		want string
	}{
		{"addon", config.Config{AutoUpdateAddon: true},
			"Latest,FetchAsset,Install,RemoveAll"},
		{"companion", config.Config{AutoUpdate: true},
			"Latest,Writable,Fetch,Swap,RemoveAll,Quit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := autoFake()
			a, _ := newApp(t, f, tc.cfg)
			autoTicks(a, 8)
			if got := f.order(); got != tc.want {
				t.Errorf("order = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAllSwitchesRunInOrder(t *testing.T) {
	f := autoFake()
	a, _ := newApp(t, f, config.Config{AutoUpdate: true, AutoUpdateAddon: true})
	autoTicks(a, 1) // checks
	var after []string
	for range 2 { // one job per tick
		autoTicks(a, 1)
		after = append(after, f.order())
	}
	want := "Latest,FetchAsset,Install,RemoveAll,Writable,Fetch,Swap,RemoveAll,Quit"
	if got := f.order(); got != want {
		t.Errorf("order = %s\nwant    %s", got, want)
	}
	if after[0] != "Latest,FetchAsset,Install,RemoveAll" {
		t.Errorf("more than one job in a tick: %q", after)
	}
}

func TestNoSwitchNeverFetchesAnything(t *testing.T) {
	check := func(t *testing.T, f *fake) {
		t.Helper()
		for _, name := range []string{"Fetch", "FetchAsset", "Install", "Swap"} {
			if n := f.count(name); n != 0 {
				t.Errorf("%s was called %d times: %s", name, n, f.order())
			}
		}
	}
	f := autoFake()
	a, _ := newApp(t, f, config.Config{})
	autoTicks(a, 10)
	// A job that failed (here before it fetched anything) changes nothing.
	f.mu.Lock()
	f.tempErr = errors.New("no room")
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if row := a.Snapshot().Parts.Addon; row.Job != "failed" {
		t.Fatalf("setup: addon row = %+v", row)
	}
	autoTicks(a, 10)
	check(t, f)

	// So does an app object that is built again over the same files.
	d := f.deps(t, config.Config{})
	b := New(d)
	autoTicks(b, 2) // the new object checks and learns the release
	if row := b.Snapshot().Parts.Addon; row.Action != "update" || row.Latest != "2.0.0" {
		t.Fatalf("setup: the rebuilt app does not know the release: %+v", row)
	}
	autoTicks(b, 10)
	check(t, f)
}

func TestAddonsWaitForTheGameToClose(t *testing.T) {
	for _, tc := range []struct {
		phase engine.Phase
		runs  bool
	}{{engine.Linked, false}, {engine.Listening, false}, {engine.NoAddon, false}, {engine.Stopped, false}, {engine.Asleep, true}} {
		f := autoFake()
		f.status = engine.Status{Phase: tc.phase}
		a, _ := newApp(t, f, config.Config{AutoUpdateAddon: true})
		autoTicks(a, 4)
		if ran := f.count("Install") == 1; ran != tc.runs {
			t.Errorf("phase %v: ran %v, want %v (%s)", tc.phase, ran, tc.runs, f.order())
		}
		if tc.phase != engine.Asleep && f.count("FetchAsset") != 0 {
			t.Errorf("phase %v: fetched: %s", tc.phase, f.order())
		}
	}
}

func TestAddonsDoNotWaitForMusicButTheCompanionDoes(t *testing.T) {
	r := newDirectApp(t, config.Config{AutoUpdate: true, AutoUpdateAddon: true, SpotifyDirect: true}, "connected")
	r.f.withAddonAsset()
	r.f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	r.f.status = engine.Status{Phase: engine.Asleep}
	r.setPlaying(true)
	for range 5 {
		r.tick()
	}
	if r.f.count("Install") != 1 {
		t.Errorf("the addon waited for the music: %s", r.f.order())
	}
	if r.f.count("Fetch") != 0 || r.f.quits != 0 {
		t.Errorf("the companion updated while music played: %s", r.f.order())
	}
	r.setPlaying(false)
	r.tick()
	if r.f.quits != 1 {
		t.Errorf("the companion did not update once nothing played: %s", r.f.order())
	}
}

func TestFailedAddonIsNotRetriedUntilANewerRelease(t *testing.T) {
	f := autoFake()
	f.assetErr = errors.New("offline")
	a, _ := newApp(t, f, config.Config{AutoUpdateAddon: true})
	autoTicks(a, 2) // checks, tries once
	if f.count("FetchAsset") != 1 || a.Snapshot().Parts.Addon.Job != "failed" {
		t.Fatalf("setup: %s, row %+v", f.order(), a.Snapshot().Parts.Addon)
	}
	autoTicks(a, 5)
	if f.count("FetchAsset") != 1 {
		t.Fatalf("retried by itself: %s", f.order())
	}

	// A click on the row retries at once.
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatalf("the click was refused: %v", err)
	}
	a.wait()
	if f.count("FetchAsset") != 2 {
		t.Fatalf("the click did not retry: %s", f.order())
	}
	autoTicks(a, 5)
	if f.count("FetchAsset") != 2 {
		t.Fatalf("retried by itself after the click: %s", f.order())
	}

	// A newer release is a new chance.
	f.mu.Lock()
	f.latest.Version, f.latest.AddonVersion = "2.1.0", "2.1.0"
	f.withAddonAsset()
	f.mu.Unlock()
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	autoTicks(a, 1)
	if f.count("FetchAsset") != 3 {
		t.Fatalf("no attempt for the newer release: %s", f.order())
	}
	autoTicks(a, 5)
	if f.count("FetchAsset") != 3 {
		t.Errorf("retried the newer release by itself: %s", f.order())
	}
}

func TestFailedLookupIsNotRetriedByTick(t *testing.T) {
	f := autoFake()
	f.addonState = addon.State{}
	f.latestErr = errors.New("offline")
	a, _ := newApp(t, f, config.Config{AutoUpdateAddon: true})
	autoTicks(a, 2) // the check fails: no release is known, nothing is due
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if row := a.Snapshot().Parts.Addon; row.Job != "failed" || row.Note != hintLookupFailed {
		t.Fatalf("setup: addon row = %+v", row)
	}
	lookups := f.count("Latest")
	autoTicks(a, 10)
	if f.count("Latest") != lookups || f.count("FetchAsset") != 0 {
		t.Errorf("retried by itself: %s", f.order())
	}

	// Once a release is known, one attempt is made for it.
	f.mu.Lock()
	f.latestErr = nil
	f.now = f.now.Add(2 * time.Hour)
	f.mu.Unlock()
	autoTicks(a, 3)
	if f.count("Install") != 1 {
		t.Errorf("no install once the release was known: %s", f.order())
	}
}

func TestAFailedAddonJobDoesNotHoldBackTheCompanionsOwnUpdate(t *testing.T) {
	f := autoFake()
	f.assetErr = errors.New("offline")
	a, _ := newApp(t, f, config.Config{AutoUpdate: true, AutoUpdateAddon: true})
	autoTicks(a, 6)
	if f.count("FetchAsset") != 1 || f.count("Install") != 0 {
		t.Errorf("the addon went on after its download failed: %s", f.order())
	}
	if f.count("Fetch") != 1 || f.quits != 1 {
		t.Errorf("the companion's own update was held back: %s", f.order())
	}
}

func TestAnAddonSwitchNeverRunsWhileAnotherJobRuns(t *testing.T) {
	f := autoFake()
	f.fetchGate = make(chan struct{})
	a, _ := newApp(t, f, config.Config{AutoUpdate: true, AutoUpdateAddon: true})
	autoTicks(a, 1) // the check
	// The companion's own job is held in its download.
	if err := a.Do("updatePart", raw("companion")); err != nil {
		t.Fatal(err)
	}
	waitForCall(t, f, "Fetch")
	for range 5 {
		a.Tick()
	}
	if f.count("Install") != 0 || f.count("FetchAsset") != 0 {
		t.Errorf("the addon ran beside another job: %s", f.order())
	}
	close(f.fetchGate)
	a.wait()
}

func TestMissingWoWifyAddonIsInstalledWhenItsSwitchIsOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   bool
		want int
	}{{"switch on", true, 1}, {"switch off", false, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			f := autoFake()
			f.addonState = addon.State{}
			a, _ := newApp(t, f, config.Config{AutoUpdateAddon: tc.on})
			autoTicks(a, 6)
			if f.count("Install") != tc.want {
				t.Errorf("installs = %d, want %d: %s", f.count("Install"), tc.want, f.order())
			}
		})
	}
}

func TestSetPartAutoUpdateSavesEachKey(t *testing.T) {
	get := map[string]func(config.Config) bool{
		"companion": func(c config.Config) bool { return c.AutoUpdate },
		"addon":     func(c config.Config) bool { return c.AutoUpdateAddon },
	}
	for name, read := range get {
		t.Run(name, func(t *testing.T) {
			a, store := newApp(t, newFake(), config.Config{AutoUpdate: true, AutoUpdateAddon: true})
			for _, on := range []bool{false, true} {
				if err := a.Do("setPartAutoUpdate", raw(map[string]any{"part": name, "on": on})); err != nil {
					t.Fatal(err)
				}
				cfg := store.Get()
				if read(cfg) != on {
					t.Errorf("on=%v: saved %+v", on, cfg)
				}
				for other, readOther := range get {
					if other != name && !readOther(cfg) {
						t.Errorf("on=%v: %s switched too", on, other)
					}
				}
			}
		})
	}
	t.Run("unknown part", func(t *testing.T) {
		a, _ := newApp(t, newFake(), config.Config{})
		// The Full Player has no switch of its own any more.
		for _, name := range []string{"everything", "full"} {
			err := a.Do("setPartAutoUpdate", raw(map[string]any{"part": name, "on": true}))
			if err == nil || err.Error() != `unknown part "`+name+`"` {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	})
	t.Run("bad argument", func(t *testing.T) {
		a, _ := newApp(t, newFake(), config.Config{})
		want := "setPartAutoUpdate needs a part and true or false"
		for _, arg := range []any{"addon", 3, []bool{true}} {
			if err := a.Do("setPartAutoUpdate", raw(arg)); err == nil || err.Error() != want {
				t.Errorf("%v: err = %v", arg, err)
			}
		}
		if err := a.Do("setPartAutoUpdate", nil); err == nil || err.Error() != want {
			t.Errorf("no argument: err = %v", err)
		}
	})
}

func TestAnInstallThatChangesNothingIsNotTriedAgainEverySecond(t *testing.T) {
	f := autoFake()
	f.installNoEffect = true
	a, _ := newApp(t, f, config.Config{AutoUpdateAddon: true})
	autoTicks(a, 12)
	if n := f.count("Install"); n != 1 {
		t.Fatalf("installs = %d, want 1: %s", n, f.order())
	}

	// A newer release is a new chance, and a click is one at once.
	f.mu.Lock()
	f.latest.Version, f.latest.AddonVersion = "2.1.0", "2.1.0"
	f.withAddonAsset()
	f.mu.Unlock()
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	autoTicks(a, 6)
	if n := f.count("Install"); n != 2 {
		t.Errorf("installs = %d after a newer release, want 2: %s", n, f.order())
	}
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatalf("the click was refused: %v", err)
	}
	a.wait()
	if n := f.count("Install"); n != 3 {
		t.Errorf("installs = %d after a click, want 3: %s", n, f.order())
	}
}

func TestThereIsNoWayToRemoveTheFullPlayer(t *testing.T) {
	f := autoFake()
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("removeFullPlayer", nil); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Errorf("err = %v, want unknown action", err)
	}
}

// A request that does not say on or off is refused: it must not switch anything
// off by leaving a field out.
func TestSettingAPartSwitchNeedsAValue(t *testing.T) {
	f := autoFake()
	a, store := newApp(t, f, config.Config{AutoUpdate: true, AutoUpdateAddon: true})
	for _, part := range []string{"companion", "addon"} {
		err := a.Do("setPartAutoUpdate", raw(map[string]any{"part": part}))
		if err == nil {
			t.Errorf("%s: a request without a value was accepted", part)
		}
	}
	if c := store.Get(); !c.AutoUpdate || !c.AutoUpdateAddon {
		t.Errorf("a switch changed: %+v", c)
	}
	if err := a.Do("setPartAutoUpdate", raw(map[string]any{"part": "addon", "on": false})); err != nil {
		t.Fatal(err)
	}
	if store.Get().AutoUpdateAddon {
		t.Error("an explicit false was not saved")
	}
}
