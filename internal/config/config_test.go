package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMissingFileIsEmpty(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if c != (Config{}) {
		t.Fatalf("cfg = %+v", c)
	}
}

func TestLoadValues(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"wowDir":"C:\\Games\\WoW","preferredApp":"spotify"}`))
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.WowDir != `C:\Games\WoW` || c.PreferredApp != "spotify" {
		t.Fatalf("cfg = %+v", c)
	}
}

func TestLoadCaptureMethod(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"captureMethod":"printwindow"}`))
	c, err := Load(p)
	if err != nil || c.CaptureMethod != "printwindow" {
		t.Fatalf("cfg=%+v err=%v", c, err)
	}
	write(t, p, []byte(`{"wowDir":"x"}`))
	c, err = Load(p)
	if err != nil || c.CaptureMethod != "" {
		t.Fatalf("absent key: cfg=%+v err=%v", c, err)
	}
}

func TestLoadInvalidJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{not json`))
	if _, err := Load(p); err == nil {
		t.Fatal("want error")
	}
}

func TestLoadUnknownKeysIgnored(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"wowDir":"x","future":{"a":1}}`))
	c, err := Load(p)
	if err != nil || c.WowDir != "x" {
		t.Fatalf("cfg=%+v err=%v", c, err)
	}
}

func TestDefaultPath(t *testing.T) {
	t.Setenv("APPDATA", `C:\Users\x\AppData\Roaming`)
	p := DefaultPath()
	if !strings.HasSuffix(p, filepath.Join("IkuyaAddonCompanion", "config.json")) || !strings.Contains(p, "Roaming") {
		t.Fatalf("path = %q", p)
	}
}

func write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadBOM(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"wowDir":"x"}`)...))
	c, err := Load(p)
	if err != nil || c.WowDir != "x" {
		t.Fatalf("cfg=%+v err=%v", c, err)
	}
}

func TestLoadErrorNamesPath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.json")
	write(t, p, []byte(`{nope`))
	_, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadEmptyPath(t *testing.T) {
	c, err := Load("")
	if err != nil || c != (Config{}) {
		t.Fatalf("cfg=%+v err=%v", c, err)
	}
}

func TestDefaultPathNoAppData(t *testing.T) {
	t.Setenv("APPDATA", "")
	p := DefaultPath()
	if p != "" && !filepath.IsAbs(p) {
		t.Fatalf("relative path %q", p)
	}
}

func TestLoadCorruptKeepsCopy(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	orig := []byte(`{"wowDir": "C:\Games\WoW", oops`)
	write(t, p, orig)
	write(t, p+".bad", []byte("older"))
	c, err := Load(p)
	if err == nil || c != (Config{}) {
		t.Fatalf("cfg=%+v err=%v, want defaults and an error", c, err)
	}
	got, rerr := os.ReadFile(p + ".bad")
	if rerr != nil || string(got) != string(orig) {
		t.Fatalf(".bad = %q, %v", got, rerr)
	}
	if now, _ := os.ReadFile(p); string(now) != string(orig) {
		t.Fatal("the original file was changed")
	}
}

func TestLoadMissingLeavesNoBad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + ".bad"); err == nil {
		t.Fatal(".bad written for a missing file")
	}
}

func TestDirectSettingsDefaultsAndRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	// A config written by an older version has neither key.
	write(t, p, []byte(`{"wowDir":"x"}`))
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.SpotifyDirect || !c.DirectAutoReopen() {
		t.Fatalf("older config: direct=%v autoReopen=%v, want off and on", c.SpotifyDirect, c.DirectAutoReopen())
	}
	c.SpotifyDirect, c.SpotifyDirectNoAutoReopen = true, true
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"spotifyDirect": true`) || !strings.Contains(string(b), `"spotifyDirectNoAutoReopen": true`) {
		t.Fatalf("file = %s", b)
	}
	got, err := Load(p)
	if err != nil || !got.SpotifyDirect || got.DirectAutoReopen() {
		t.Fatalf("round trip: %+v err=%v", got, err)
	}
}

func TestSpicetifyInstallSettingsDefaultsAndRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	// A config written by an older version has none of the keys.
	write(t, p, []byte(`{"wowDir":"x"}`))
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Notifications() || c.SpicetifyAutoUpdate || c.SpicetifyByWoWify || c.SpicetifySeenConnected || c.SpicetifyNotifiedVersion != "" {
		t.Fatalf("older config: %+v", c)
	}
	c.NotificationsOff, c.SpicetifyAutoUpdate, c.SpicetifyByWoWify = true, true, true
	c.SpicetifySeenConnected, c.SpicetifyNotifiedVersion = true, "2.46.7"
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"notificationsOff": true`, `"spicetifyAutoUpdate": true`, `"spicetifyByWoWify": true`,
		`"spicetifySeenConnected": true`, `"spicetifyNotifiedVersion": "2.46.7"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("file lacks %s: %s", key, b)
		}
	}
	got, err := Load(p)
	if err != nil || got.Notifications() || !got.SpicetifyAutoUpdate || !got.SpicetifyByWoWify ||
		!got.SpicetifySeenConnected || got.SpicetifyNotifiedVersion != "2.46.7" {
		t.Fatalf("round trip: %+v err=%v", got, err)
	}
}

func TestNormalMode(t *testing.T) {
	for in, want := range map[string]string{"": ModeNative, "Native ": ModeNative, "SPICETIFY": ModeSpicetify, "account": ModeAccount, "x": ModeNative} {
		if got := NormalMode(in); got != want {
			t.Errorf("NormalMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestModePredicates(t *testing.T) {
	tests := []struct {
		name                   string
		c                      Config
		mode                   string
		direct, spicetify, acc bool
	}{
		{"empty", Config{}, ModeNative, false, false, false},
		{"native off", Config{SpotifyMode: ModeNative}, ModeNative, false, false, false},
		{"native armed", Config{SpotifyMode: ModeNative, SpotifyDirect: true}, ModeNative, true, false, false},
		{"empty armed", Config{SpotifyDirect: true}, ModeNative, true, false, false},
		{"spicetify with direct armed", Config{SpotifyMode: ModeSpicetify, SpotifyDirect: true}, ModeSpicetify, false, true, false},
		{"account", Config{SpotifyMode: ModeAccount, SpotifyDirect: true}, ModeAccount, false, false, true},
	}
	for _, tt := range tests {
		if tt.c.Mode() != tt.mode || tt.c.DirectOn() != tt.direct || tt.c.SpicetifyOn() != tt.spicetify || tt.c.AccountOn() != tt.acc {
			t.Errorf("%s: mode=%q direct=%v spicetify=%v account=%v", tt.name, tt.c.Mode(), tt.c.DirectOn(), tt.c.SpicetifyOn(), tt.c.AccountOn())
		}
	}
}

func TestMigrateMode(t *testing.T) {
	tests := []struct {
		name     string
		c        Config
		signedIn bool
		want     string
	}{
		{"direct", Config{SpotifyDirect: true}, false, ModeNative},
		{"both old switches", Config{SpotifyDirect: true, Spicetify: true}, true, ModeNative},
		{"spicetify", Config{Spicetify: true}, false, ModeSpicetify},
		{"signed in with spicetify", Config{Spicetify: true}, true, ModeSpicetify},
		{"signed in", Config{}, true, ModeAccount},
		{"nothing", Config{}, false, ModeNative},
	}
	for _, tt := range tests {
		if got := MigrateMode(tt.c, tt.signedIn); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestLoadKeepsEmptyMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"wowDir":"x"}`))
	c, err := Load(p)
	if err != nil || c.SpotifyMode != "" {
		t.Fatalf("mode %q err %v", c.SpotifyMode, err)
	}
}

func TestAutoUpdatePartsDefaultToOffAndRoundTrip(t *testing.T) {
	if z := (Config{}); z.AutoUpdate || z.AutoUpdateAddon || z.AutoUpdateFullPlayer {
		t.Fatalf("zero config: %+v", z)
	}
	p := filepath.Join(t.TempDir(), "c.json")
	if err := Save(p, Config{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"autoUpdateAddon": false`) || !strings.Contains(string(b), `"autoUpdateFullPlayer": false`) {
		t.Fatalf("file = %s", b)
	}
	if err := Save(p, Config{AutoUpdateAddon: true}); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil || !got.AutoUpdateAddon || got.AutoUpdateFullPlayer || got.AutoUpdate {
		t.Fatalf("round trip: %+v err=%v", got, err)
	}
}

func TestMigrateAutoUpdate(t *testing.T) {
	tests := []struct {
		name    string
		file    string // empty: no file
		on      bool   // Config.AutoUpdate as loaded
		changed bool
		failed  bool // the file could not be read as settings
	}{
		{"old switch on, no part keys", `{"autoUpdate":true}`, true, true, false},
		{"addon key present", `{"autoUpdate":true,"autoUpdateAddon":false}`, true, false, false},
		{"full player key present", `{"autoUpdate":true,"autoUpdateFullPlayer":false}`, true, false, false},
		{"both keys present", `{"autoUpdate":true,"autoUpdateAddon":false,"autoUpdateFullPlayer":false}`, true, false, false},
		{"old switch off", `{"autoUpdate":false}`, false, false, false},
		{"byte order mark", "\xEF\xBB\xBF" + `{"autoUpdate":true}`, true, true, false},
		{"no file", "", true, false, false},
		{"malformed file", `{"autoUpdate":tru`, true, false, true},
		{"not an object", `[1,2]`, true, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.json")
			if tt.file != "" {
				write(t, p, []byte(tt.file))
			}
			in := Config{AutoUpdate: tt.on}
			got, changed, err := MigrateAutoUpdate(p, in)
			if (err != nil) != tt.failed {
				t.Fatalf("err = %v, want failure %v", err, tt.failed)
			}
			if changed != tt.changed {
				t.Fatalf("changed = %v, want %v", changed, tt.changed)
			}
			if tt.changed {
				if !got.AutoUpdateAddon || !got.AutoUpdateFullPlayer || !got.AutoUpdate {
					t.Fatalf("got %+v, want both parts on", got)
				}
			} else if got != in {
				t.Fatalf("got %+v, want it unchanged", got)
			}
		})
	}
}

func TestMigrateAutoUpdateRunsOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"autoUpdate":true}`))
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	st := NewStore(p, c)
	next, changed, _ := MigrateAutoUpdate(p, st.Get())
	if !changed {
		t.Fatal("first run did not migrate")
	}
	if _, err := st.Update(func(c *Config) {
		c.AutoUpdateAddon, c.AutoUpdateFullPlayer = next.AutoUpdateAddon, next.AutoUpdateFullPlayer
	}); err != nil {
		t.Fatal(err)
	}
	if _, changed, _ := MigrateAutoUpdate(p, st.Get()); changed {
		t.Fatal("second run migrated again")
	}
}

// A file that cannot be read for a reason other than being absent migrates
// nothing, and says why.
func TestMigrateAutoUpdateUnreadableFileMigratesNothing(t *testing.T) {
	p := t.TempDir() // a folder where the file should be: reading it fails, and not as "missing"
	in := Config{AutoUpdate: true}
	got, changed, err := MigrateAutoUpdate(p, in)
	if err == nil || changed || got != in {
		t.Fatalf("got %+v changed %v err %v", got, changed, err)
	}
}
