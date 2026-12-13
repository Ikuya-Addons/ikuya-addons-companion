package spicetify

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func extensionsRoot(t *testing.T) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	dir = filepath.Join(root, "Extensions")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

func TestEmbeddedCopyMatchesSource(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "spicetify", "wowify.js"))
	if err != nil {
		t.Fatal(err)
	}
	norm := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }
	if !bytes.Equal(norm(src), norm(ExtensionJS())) {
		t.Fatal("companion/internal/spicetify/extension/wowify.js differs from spicetify/wowify.js; run tools/sync-extension.ps1")
	}
}

func TestExtensionDirHonoursEnvironment(t *testing.T) {
	root, dir := extensionsRoot(t)
	t.Setenv("SPICETIFY_CONFIG", root)
	got, ok := ExtensionDir()
	if !ok || got != dir {
		t.Fatalf("ExtensionDir = %q, %v; want %q, true", got, ok, dir)
	}

	t.Setenv("SPICETIFY_CONFIG", "")
	appData := t.TempDir()
	t.Setenv("APPDATA", appData)
	if _, ok := ExtensionDir(); ok {
		t.Fatal("ExtensionDir reported a folder that does not exist")
	}
	if err := os.MkdirAll(filepath.Join(appData, "spicetify", "Extensions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := ExtensionDir(); !ok || got != filepath.Join(appData, "spicetify", "Extensions") {
		t.Fatalf("ExtensionDir = %q, %v", got, ok)
	}
}

func TestInstallRemoveInstalled(t *testing.T) {
	root, dir := extensionsRoot(t)
	t.Setenv("SPICETIFY_CONFIG", root)

	if p, c := Installed(); p || c {
		t.Fatalf("Installed before install = %v, %v", p, c)
	}
	if err := Install(); err != nil {
		t.Fatal(err)
	}
	if p, c := Installed(); !p || !c {
		t.Fatalf("Installed after install = %v, %v", p, c)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "wowify.js" {
		t.Fatalf("Extensions folder holds %v; want only wowify.js", entries)
	}

	if err := os.WriteFile(filepath.Join(dir, "wowify.js"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, c := Installed(); !p || c {
		t.Fatalf("Installed with an older copy = %v, %v", p, c)
	}
	if err := Install(); err != nil {
		t.Fatal(err)
	}
	if p, c := Installed(); !p || !c {
		t.Fatalf("Installed after reinstall = %v, %v", p, c)
	}

	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if err := Remove(); err != nil {
		t.Fatalf("second Remove: %v", err)
	}
	if p, _ := Installed(); p {
		t.Fatal("still installed after Remove")
	}
}

func TestInstallWithoutExtensionsFolder(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SPICETIFY_CONFIG", root)
	err := Install()
	if err == nil || !strings.Contains(err.Error(), "Extensions folder") {
		t.Fatalf("Install = %v; want a clear error about the Extensions folder", err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("Install created %v", entries)
	}
	if err := Remove(); err != nil {
		t.Fatalf("Remove without folder: %v", err)
	}
}
