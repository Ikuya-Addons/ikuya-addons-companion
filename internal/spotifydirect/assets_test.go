package spotifydirect

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedAdapterMatchesSource(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "spicetify", "wowify-direct.js"))
	if err != nil {
		t.Fatal(err)
	}
	norm := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }
	if !bytes.Equal(norm(src), norm([]byte(adapterJS))) {
		t.Fatal("companion/internal/spotifydirect/assets/wowify-direct.js differs from spicetify/wowify-direct.js; run tools/sync-extension.ps1")
	}
}

func TestScriptsRunTheAdapterFirst(t *testing.T) {
	s := Scripts()
	if len(s) != 2 || s[0] != adapterJS || s[0] == "" || s[1] == "" {
		t.Fatalf("Scripts() = %d scripts; want the adapter, then the extension", len(s))
	}
}
