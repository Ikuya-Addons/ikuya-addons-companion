package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveThenLoadRoundTrips(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "c.json")
	want := Config{
		WowDir:          `C:\Games\WoW`,
		PreferredApp:    "spotify",
		CaptureMethod:   "printwindow",
		AutoUpdate:      true,
		Appearance:      "night",
		SetupDone:       true,
		NotifiedVersion: "1.2.3",
		OnlineLyrics:    true,
		FullPlayer:      true,
		SpotifyClientID: "0123456789abcdef0123456789abcdef",
		SpotifyFollow:   "any",
	}
	if err := Save(p, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestOnlineLyricsIsOffByDefaultAndIsSavedUnderItsOwnKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if got, err := Load(p); err != nil || got.OnlineLyrics {
		t.Fatalf("a missing file: %+v, %v", got, err)
	}
	write(t, p, []byte(`{"wowDir":"x"}`))
	if got, err := Load(p); err != nil || got.OnlineLyrics {
		t.Fatalf("a file without the key: %+v, %v", got, err)
	}
	if err := Save(p, Config{OnlineLyrics: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(raw), `"onlineLyrics": true`) {
		t.Fatalf("saved %s, %v", raw, err)
	}
}

func TestSaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	original := []byte(`{"wowDir":"keep me"}`)
	write(t, p, original)

	old := renameFile
	renameFile = func(string, string) error { return errors.New("injected rename failure") }
	t.Cleanup(func() { renameFile = old })

	if err := Save(p, Config{WowDir: "new"}); err == nil {
		t.Fatal("want error from injected rename failure")
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("original changed: %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "c.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("temp file left behind: %v", names)
	}
}

func TestSavePreservesUnknownKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"wowDir":"x","future":{"a":1}}`))
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	c.WowDir = "y"
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("saved file is not JSON: %v", err)
	}
	var future bytes.Buffer
	if err := json.Compact(&future, m["future"]); err != nil || future.String() != `{"a":1}` {
		t.Fatalf("unknown key lost or changed: %s err=%v", m["future"], err)
	}
	back, err := Load(p)
	if err != nil || back.WowDir != "y" {
		t.Fatalf("cfg=%+v err=%v", back, err)
	}
}

func TestSaveCreatesDirAndEmptyPathFails(t *testing.T) {
	if err := Save("", Config{}); err == nil {
		t.Fatal("want error for empty path")
	}
}

func TestExists(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if Exists(p) {
		t.Fatal("missing file reported as existing")
	}
	write(t, p, []byte(`{}`))
	if !Exists(p) {
		t.Fatal("present file reported as missing")
	}
}

func TestAppearanceNormalised(t *testing.T) {
	cases := map[string]string{
		"":        "system",
		"bogus":   "system",
		"system":  "system",
		"night":   "night",
		"day":     "day",
		" Night ": "night",
	}
	for in, want := range cases {
		if got := NormalAppearance(in); got != want {
			t.Errorf("NormalAppearance(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadNormalisesAppearance(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	write(t, p, []byte(`{"appearance":"sepia"}`))
	c, err := Load(p)
	if err != nil || c.Appearance != "system" {
		t.Fatalf("cfg=%+v err=%v", c, err)
	}
}

func TestSaveWritesIndentedJSONWithNewKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if err := Save(p, Config{SetupDone: true}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"setupDone": true`) {
		t.Fatalf("file = %s", b)
	}
}

func TestSpotifyConnectionSettingsDefaultToOffAndThisPC(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	got, err := Load(p)
	if err != nil || got.SpotifyClientID != "" || NormalFollow(got.SpotifyFollow) != "pc" {
		t.Fatalf("defaults = %+v, %v", got, err)
	}
	if err := Save(p, Config{SpotifyClientID: "abc", SpotifyFollow: "any"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"spotifyClientId": "abc"`, `"spotifyFollow": "any"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("saved file lacks %s in %s", key, b)
		}
	}
	if strings.Contains(strings.ToLower(string(b)), "refresh") {
		t.Errorf("the file mentions a refresh token: %s", b)
	}
}

func TestNormalFollow(t *testing.T) {
	for in, want := range map[string]string{"": "pc", "pc": "pc", "PC": "pc", " any ": "any", "ANY": "any", "everything": "pc"} {
		if got := NormalFollow(in); got != want {
			t.Errorf("NormalFollow(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFullPlayerIsOffByDefaultAndIsSavedUnderItsOwnKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if got, err := Load(p); err != nil || got.FullPlayer {
		t.Fatalf("a missing file: %+v, %v", got, err)
	}
	write(t, p, []byte(`{"wowDir":"x","future":1}`))
	if got, err := Load(p); err != nil || got.FullPlayer {
		t.Fatalf("a file without the key: %+v, %v", got, err)
	}
	if err := Save(p, Config{FullPlayer: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(raw), `"fullPlayer": true`) || !strings.Contains(string(raw), `"future": 1`) {
		t.Fatalf("saved %s, %v", raw, err)
	}
	if got, err := Load(p); err != nil || !got.FullPlayer {
		t.Fatalf("after a save: %+v, %v", got, err)
	}
}
