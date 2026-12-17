package app

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/update"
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
// addon release (0.2.0, both archives) are different releases, with the game
// closed and the companion at 0.2.0. Both addons are installed at 0.1.0.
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
		Assets: map[string]string{
			"WoWify-0.2.0.zip":            "https://example.test/a.zip",
			"WoWify_FullPlayer-0.2.0.zip": "https://example.test/f.zip",
		},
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
	if fp := s.Parts.Full; fp.Latest != "0.2.0" || fp.Action != "update" || fp.Disabled != hintWoWifyFirst {
		t.Errorf("full row = %+v", fp)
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
	if p.Addon.Status != "upToDate" || p.Addon.Action != "" || p.Full.Status != "upToDate" || p.Full.Action != "" {
		t.Errorf("addon rows = %+v / %+v", p.Addon, p.Full)
	}
	if p.Companion.Action != "update" {
		t.Errorf("companion row = %+v", p.Companion)
	}
}

func TestSplitFullPlayerRuleComparesAgainstTheAddonRelease(t *testing.T) {
	for _, tt := range []struct {
		name     string
		wowify   addon.State
		wantDisb string
	}{
		{"same version as the addon release", addon.State{Installed: true, Version: "0.2.0"}, ""},
		{"behind", addon.State{Installed: true, Version: "0.1.0"}, hintWoWifyFirst},
		// 0.3.0 is the companion's release; it must not be what the rule reads.
		{"ahead of the addon release", addon.State{Installed: true, Version: "0.3.0"}, hintWoWifyNewer},
		{"missing", addon.State{}, hintWoWifyFirst},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, src := splitFake()
			f.addonState = tt.wowify
			a := checkedApp(t, f, config.Config{}, withSource(f, src))
			if got := a.Snapshot().Parts.Full; got.Action != "update" || got.Disabled != tt.wantDisb {
				t.Errorf("full row = %+v", got)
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
	if ad := s.Parts.Addon; ad.Latest != "" || ad.Note != hintLookupFailed || ad.Status != "unknown" {
		t.Errorf("addon row = %+v", ad)
	}
	if fp := s.Parts.Full; fp.Latest != "" || fp.Note != hintLookupFailed {
		t.Errorf("full row = %+v", fp)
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

func TestSplitAddonLookupRetriedWhenAJobNeedsTheRelease(t *testing.T) {
	f, src := splitFake()
	f.addonState = addon.State{}
	src.err = errors.New("offline")
	a := checkedApp(t, f, config.Config{}, withSource(f, src))
	if got := a.Snapshot().Parts.Addon; got.Action != "install" {
		t.Fatalf("addon row = %+v", got)
	}
	src.set(nil)
	f.reset()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got, want := f.order(), "LatestAddon,FetchAsset,Install,RemoveAll"; got != want {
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
	if got := a.Snapshot().Update.AllParts; !reflect.DeepEqual(got, []string{"addon", "full", "companion"}) {
		t.Fatalf("AllParts = %v", got)
	}
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	want := "FetchAsset,Install,RemoveAll,FetchAsset,InstallFull,RemoveAll,Writable,Fetch,Swap,RemoveAll,Quit"
	if got := f.order(); got != want {
		t.Errorf("order = %s\nwant    %s", got, want)
	}
	if !reflect.DeepEqual(f.assetRels, []string{"0.2.0", "0.2.0"}) {
		t.Errorf("the archives came from releases %v", f.assetRels)
	}
	if !reflect.DeepEqual(f.assetNames, []string{"WoWify-0.2.0.zip", "WoWify_FullPlayer-0.2.0.zip"}) {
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

func TestSplitFullPlayerSwitchRunsWhenTheAddonReleaseMatches(t *testing.T) {
	f, src := splitFake()
	f.addonState = addon.State{Installed: true, Version: "0.2.0"}
	a := splitApp(t, f, src, config.Config{AutoUpdateFullPlayer: true})
	autoTicks(a, 8)
	if got, want := f.order(), "Latest,LatestAddon,FetchAsset,InstallFull,RemoveAll"; got != want {
		t.Errorf("order = %s, want %s", got, want)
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
			f.bothArchives()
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
