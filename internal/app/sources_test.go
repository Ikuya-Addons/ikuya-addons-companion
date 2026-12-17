package app

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

// addonSource is the second place releases come from: the one the addon
// archives are published in.
type addonSource struct {
	mu  sync.Mutex
	rel update.Release
	err error
}

func (s *addonSource) set(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// splitFake is a build whose companion release (0.3.0, no addon archive) and
// addon release (0.2.0, one archive) are different releases, with the game
// closed and the companion at 0.2.0. Both addon folders are installed at 0.1.0.
func splitFake() (*fake, *addonSource) {
	f := newFake()
	f.status = engine.Status{Phase: engine.Asleep}
	f.installVersion = "0.2.0"
	f.addonState = addon.State{Installed: true, Version: "0.1.0"}
	f.fullState = addon.State{Installed: true, Version: "0.1.0"}
	f.latest = update.Release{
		Version: "0.3.0", Notes: "companion notes", PageURL: "https://example.test/companion",
		Assets: map[string]string{"IkuyaAddonCompanion.exe": "https://example.test/c.exe"},
	}
	src := &addonSource{rel: update.Release{
		Version: "0.2.0", AddonVersion: "0.2.0", PageURL: "https://example.test/addons",
		Assets: map[string]string{"WoWify-0.2.0.zip": "https://example.test/a.zip"},
	}}
	return f, src
}

// withSource gives the app's dependencies the second lookup and an older
// companion.
func withSource(f *fake, src *addonSource) func(*Deps) {
	return func(d *Deps) {
		d.Version = "0.2.0"
		d.LatestAddon = func(context.Context) (update.Release, error) {
			f.rec("LatestAddon")
			src.mu.Lock()
			defer src.mu.Unlock()
			return src.rel, src.err
		}
	}
}

func splitApp(t *testing.T, f *fake, src *addonSource, cfg config.Config) *App {
	t.Helper()
	d := f.deps(t, cfg)
	withSource(f, src)(&d)
	return New(d)
}

func TestSplitRowsEachShowTheirOwnRelease(t *testing.T) {
	f, src := splitFake()
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	s := a.Snapshot()
	if c := s.Parts.Companion; c.Latest != "0.3.0" || c.Action != "update" || c.Status != "available" {
		t.Errorf("companion row = %+v", c)
	}
	if ad := s.Parts.Addon; ad.Latest != "0.2.0" || ad.Action != "update" || ad.Status != "available" {
		t.Errorf("addon row = %+v", ad)
	}
	if s.Update.Version != "0.3.0" || s.Update.Notes != "companion notes" || s.Update.PageURL != "https://example.test/companion" {
		t.Errorf("update = %+v", s.Update)
	}
	if got, want := f.order(), "Latest,LatestAddon"; got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
}

func TestSplitAddonUpToDateAgainstItsOwnReleaseNotTheCompanions(t *testing.T) {
	f, src := splitFake()
	f.addonState = addon.State{Installed: true, Version: "0.2.0"}
	f.fullState = addon.State{Installed: true, Version: "0.2.0"}
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	p := a.Snapshot().Parts
	if p.Addon.Status != "upToDate" || p.Addon.Action != "" {
		t.Errorf("addon row = %+v", p.Addon)
	}
	if p.Companion.Action != "update" {
		t.Errorf("companion row = %+v", p.Companion)
	}
}

func TestSplitMismatchedFullPlayerIsHealedAgainstTheAddonRelease(t *testing.T) {
	for _, tt := range []struct {
		name       string
		wowify     string
		wantAction string
	}{
		{"same version as the addon release", "0.2.0", "update"},
		{"behind", "0.1.0", "update"},
		// 0.3.0 is the companion's release; it must not be what the row reads.
		{"ahead of the addon release", "0.3.0", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, src := splitFake()
			f.addonState = addon.State{Installed: true, Version: tt.wowify}
			a := checkedApp(t, f, config.Config{}, withSource(f, src))
			if got := a.Snapshot().Parts.Addon; got.Action != tt.wantAction {
				t.Errorf("addon row = %+v", got)
			}
		})
	}
}

func TestSplitFailedAddonLookupLeavesTheCompanionRowWorking(t *testing.T) {
	f, src := splitFake()
	src.err = errors.New("offline")
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	s := a.Snapshot()
	if c := s.Parts.Companion; c.Action != "update" || c.Latest != "0.3.0" {
		t.Errorf("companion row = %+v", c)
	}
	if s.Update.State != "available" {
		t.Errorf("update state = %q", s.Update.State)
	}
	// The addon row says why and offers nothing.
	if ad := s.Parts.Addon; ad.Latest != "" || ad.Note != hintLookupFailed || ad.Status != "unavailable" || ad.Action != "" {
		t.Errorf("addon row = %+v", ad)
	}
	// The companion's own update still runs.
	f.reset()
	if err := a.Do("updatePart", raw("companion")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
}

func TestSplitFailedCompanionLookupLeavesTheAddonRowsWorking(t *testing.T) {
	f, src := splitFake()
	f.latestErr = errors.New("offline")
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	s := a.Snapshot()
	if ad := s.Parts.Addon; ad.Latest != "0.2.0" || ad.Action != "update" {
		t.Errorf("addon row = %+v", ad)
	}
	if s.Parts.Companion.Action != "" || s.Update.Error == "" {
		t.Errorf("companion row = %+v, error %q", s.Parts.Companion, s.Update.Error)
	}
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if !reflect.DeepEqual(f.assetRels, []string{"0.2.0"}) {
		t.Errorf("the archive came from release %v", f.assetRels)
	}
}

func TestSplitAddonRowOffersNothingUntilTheAddonReleaseIsKnown(t *testing.T) {
	for _, tt := range []struct {
		name  string
		err   error
		state addon.State
		note  string
	}{
		{"cannot be reached, nothing installed", errors.New("offline"), addon.State{}, hintLookupFailed},
		{"cannot be reached, installed", errors.New("offline"), addon.State{Installed: true, Version: "0.1.0"}, hintLookupFailed},
		{"no release yet, nothing installed", update.ErrNoRelease, addon.State{}, hintNoAddonRelease},
		{"no release yet, installed", update.ErrNoRelease, addon.State{Installed: true, Version: "0.1.0"}, hintNoAddonRelease},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, src := splitFake()
			f.addonState = tt.state
			src.err = tt.err
			a := checkedApp(t, f, config.Config{AutoUpdateAddon: true}, withSource(f, src))
			s := a.Snapshot()
			if got := s.Parts.Addon; got.Action != "" || got.Status != "unavailable" || got.Note != tt.note {
				t.Fatalf("addon row = %+v", got)
			}
			if s.Parts.Companion.Action != "update" {
				t.Errorf("the companion row was affected: %+v", s.Parts.Companion)
			}
			if err := a.Do("updatePart", raw("addon")); err == nil || err.Error() != tt.note {
				t.Errorf("a click was accepted or refused otherwise: %v", err)
			}
			// Nothing runs by itself either, and the companion's own update is not held up.
			f.reset()
			autoTicks(a, 4)
			if f.count("FetchAsset") != 0 || f.count("Install") != 0 {
				t.Errorf("the addon ran: %s", f.order())
			}
		})
	}
}

// The sentence is written out here, so a change of its words or punctuation is
// noticed: it ends like the other short row notes, without a stop.
func TestSplitNoAddonReleaseSentence(t *testing.T) {
	f, src := splitFake()
	src.err = update.ErrNoRelease
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	if got := a.Snapshot().Parts.Addon.Note; got != "There is no addon release yet" {
		t.Errorf("note = %q", got)
	}
}

func TestSplitFailedAddonLookupDoesNotBringTheNextCheckSooner(t *testing.T) {
	// A check that fails only on the addons' side waits as long as one that fails on
	// the companion's side does.
	next := func(f *fake, src *addonSource) time.Duration {
		t.Helper()
		a := checkedApp(t, f, config.Config{}, withSource(f, src))
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.nextCheck.Sub(f.now)
	}
	f1, src1 := splitFake()
	src1.err = errors.New("offline")
	f2, src2 := splitFake()
	f2.latestErr = errors.New("offline")
	if addonSide, companionSide := next(f1, src1), next(f2, src2); addonSide < companionSide {
		t.Errorf("the next check is %v after an addon failure but %v after a companion one", addonSide, companionSide)
	}
}

func TestSplitAddonLookupIsTriedAgainByTheNextCheck(t *testing.T) {
	f, src := splitFake()
	f.addonState = addon.State{}
	src.err = errors.New("offline")
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	if got := a.Snapshot().Parts.Addon; got.Action != "" {
		t.Fatalf("addon row = %+v", got)
	}
	src.set(nil)
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := a.Snapshot().Parts.Addon; got.Action != "install" {
		t.Fatalf("addon row after the lookup worked = %+v", got)
	}
	f.reset()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got, want := f.order(), "FetchAsset,Install,RemoveAll"; got != want {
		t.Errorf("order = %s, want %s", got, want)
	}
	if !reflect.DeepEqual(f.assetRels, []string{"0.2.0"}) {
		t.Errorf("the archive came from release %v", f.assetRels)
	}
}

func TestSplitUpdateAllUsesTheRightRelease(t *testing.T) {
	f, src := splitFake()
	a := splitApp(t, f, src, config.Config{})
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	f.reset()
	if got := a.Snapshot().Update.AllParts; !reflect.DeepEqual(got, []string{"addon", "companion"}) {
		t.Fatalf("AllParts = %v", got)
	}
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	want := "FetchAsset,Install,RemoveAll,Writable,Fetch,Swap,RemoveAll,Quit"
	if got := f.order(); got != want {
		t.Errorf("order = %s\nwant    %s", got, want)
	}
	if !reflect.DeepEqual(f.assetRels, []string{"0.2.0"}) {
		t.Errorf("the archives came from releases %v", f.assetRels)
	}
	if !reflect.DeepEqual(f.assetNames, []string{"WoWify-0.2.0.zip"}) {
		t.Errorf("archives = %v", f.assetNames)
	}
}

func TestSplitEachSwitchUsesItsOwnRelease(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.Config
		want string
		rels []string
	}{
		{"addon", config.Config{AutoUpdateAddon: true}, "Latest,LatestAddon,FetchAsset,Install,RemoveAll", []string{"0.2.0"}},
		{"companion", config.Config{AutoUpdate: true}, "Latest,LatestAddon,Writable,Fetch,Swap,RemoveAll,Quit", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, src := splitFake()
			a := splitApp(t, f, src, tc.cfg)
			autoTicks(a, 8)
			if got := f.order(); got != tc.want {
				t.Errorf("order = %s, want %s", got, tc.want)
			}
			if !reflect.DeepEqual(f.assetRels, tc.rels) {
				t.Errorf("archives came from %v", f.assetRels)
			}
		})
	}
}

func TestSameSourceLooksUpOnceAndUsesOneRelease(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(f *fake) func(*Deps)
	}{
		{"no second lookup", func(*fake) func(*Deps) { return nil }},
		{"second lookup says same place", func(f *fake) func(*Deps) {
			return func(d *Deps) {
				d.LatestAddon = func(context.Context) (update.Release, error) {
					f.rec("LatestAddon")
					return update.Release{}, update.ErrSameSource
				}
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			f.addonState = addon.State{Installed: true, Version: "1.0.0"}
			a := checkedApp(t, f, config.Config{}, tt.mutate(f))
			if f.count("Latest") != 1 {
				t.Errorf("calls = %s", f.order())
			}
			p := a.Snapshot().Parts
			if p.Addon.Latest != "2.0.0" || p.Addon.Action != "update" || p.Companion.Latest != "2.0.0" {
				t.Errorf("rows = %+v / %+v", p.Addon, p.Companion)
			}
			// A job reads the one release too and asks nothing more.
			f.reset()
			if err := a.Do("updatePart", raw("addon")); err != nil {
				t.Fatal(err)
			}
			a.wait()
			if got := f.order(); got != "FetchAsset,Install,RemoveAll" {
				t.Errorf("order = %s", got)
			}
		})
	}
}
