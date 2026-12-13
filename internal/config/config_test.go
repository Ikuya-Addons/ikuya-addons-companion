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
	if !strings.HasSuffix(p, filepath.Join("WoWify", "config.json")) || !strings.Contains(p, "Roaming") {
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
