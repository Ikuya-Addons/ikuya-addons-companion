package autostart

import (
	"errors"
	"testing"
)

type fakeEntry struct {
	data   string
	expand bool
}

// fakeKey is a Run key in memory: the tests never touch the registry.
type fakeKey struct {
	values  map[string]fakeEntry
	reads   int
	getErr  error
	putErr  error
	removed []string
}

func newFakeKey(kv ...string) *fakeKey {
	k := &fakeKey{values: map[string]fakeEntry{}}
	for i := 0; i+1 < len(kv); i += 2 {
		k.values[kv[i]] = fakeEntry{data: kv[i+1]}
	}
	return k
}

func (k *fakeKey) Get(name string) (string, bool, bool, error) {
	k.reads++
	if k.getErr != nil {
		return "", false, false, k.getErr
	}
	e, ok := k.values[name]
	return e.data, e.expand, ok, nil
}

func (k *fakeKey) Put(name, data string, expand bool) error {
	if k.putErr != nil {
		return k.putErr
	}
	k.values[name] = fakeEntry{data, expand}
	return nil
}

func (k *fakeKey) Remove(name string) error {
	k.removed = append(k.removed, name)
	delete(k.values, name)
	return nil
}

func TestNames(t *testing.T) {
	if ValueName != "IkuyaAddonCompanion" || LegacyValueName != "WoWify" {
		t.Errorf("ValueName = %q, LegacyValueName = %q", ValueName, LegacyValueName)
	}
}

func TestMigrate(t *testing.T) {
	const cmd = `"C:\Games\wowify-companion.exe"`
	cases := []struct {
		name    string
		start   []string
		want    Outcome
		wantNew string // "" means the new value must be absent
		wantOld bool
	}{
		{"old only: moved with the same data", []string{LegacyValueName, cmd}, Renamed, cmd, false},
		{"new only: nothing to do", []string{ValueName, cmd}, Unchanged, cmd, false},
		{"both: the new one is kept, the old removed", []string{LegacyValueName, `"C:\old.exe"`, ValueName, cmd}, OldRemoved, cmd, false},
		{"neither: autostart stays off", nil, Unchanged, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k := newFakeKey(c.start...)
			got, err := migrate(k)
			if err != nil || got != c.want {
				t.Fatalf("migrate = %v, %v; want %v", got, err, c.want)
			}
			e, ok := k.values[ValueName]
			if ok != (c.wantNew != "") || e.data != c.wantNew {
				t.Errorf("new value = %q (present %v), want %q", e.data, ok, c.wantNew)
			}
			if _, ok := k.values[LegacyValueName]; ok != c.wantOld {
				t.Errorf("old value present = %v", ok)
			}
		})
	}
}

func TestMigrateKeepsTheValueKind(t *testing.T) {
	k := newFakeKey()
	k.values[LegacyValueName] = fakeEntry{`%LOCALAPPDATA%\x.exe`, true}
	if _, err := migrate(k); err != nil {
		t.Fatal(err)
	}
	if e := k.values[ValueName]; e.data != `%LOCALAPPDATA%\x.exe` || !e.expand {
		t.Errorf("new value = %+v", e)
	}
}

func TestMigrateWithNothingToMoveReadsOnce(t *testing.T) {
	k := newFakeKey()
	if _, err := migrate(k); err != nil {
		t.Fatal(err)
	}
	if k.reads != 1 || len(k.removed) != 0 {
		t.Errorf("reads = %d, removed = %v", k.reads, k.removed)
	}
}

func TestMigrateDoesNotDeleteTheOldValueWhenTheNewOneIsNotWritten(t *testing.T) {
	k := newFakeKey(LegacyValueName, "cmd")
	k.putErr = errors.New("denied")
	if got, err := migrate(k); err == nil || got != Unchanged {
		t.Fatalf("migrate = %v, %v", got, err)
	}
	if _, ok := k.values[LegacyValueName]; !ok {
		t.Error("the old value was removed although the new one was not written")
	}
}

func TestMigrateReportsReadError(t *testing.T) {
	k := newFakeKey()
	k.getErr = errors.New("denied")
	if _, err := migrate(k); err == nil {
		t.Fatal("want an error")
	}
}

func TestSetOnWritesTheNewValueAndDropsALeftoverOne(t *testing.T) {
	k := newFakeKey(LegacyValueName, "stale")
	if err := setOn(k, `C:\x.exe`, true); err != nil {
		t.Fatal(err)
	}
	if e := k.values[ValueName]; e.data != CommandLine(`C:\x.exe`) {
		t.Errorf("value = %+v", e)
	}
	if _, ok := k.values[LegacyValueName]; ok {
		t.Error("the leftover old value is still there")
	}
}

func TestSetOffRemovesBoth(t *testing.T) {
	k := newFakeKey(LegacyValueName, "stale", ValueName, "cmd")
	if err := setOn(k, "", false); err != nil {
		t.Fatal(err)
	}
	if len(k.values) != 0 {
		t.Errorf("values left: %v", k.values)
	}
}
