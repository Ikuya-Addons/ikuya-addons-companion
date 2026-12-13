//go:build windows

package autostart

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"

	"golang.org/x/sys/windows/registry"
)

const testExe = `C:\Program Files\WoWify\wowify-companion.exe`

// useTestKey points runKeyPath at a fresh throwaway key, creates it, fixes the
// exe path, and deletes only that key in cleanup. The real Run key is never touched.
func useTestKey(t *testing.T) {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	path := `Software\WoWifyTest\Run-` + hex.EncodeToString(b[:])

	oldPath, oldExe := runKeyPath, currentExe
	runKeyPath = path
	currentExe = func() (string, error) { return testExe, nil }

	k, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
	if err != nil {
		t.Fatalf("create test key: %v", err)
	}
	k.Close()

	t.Cleanup(func() {
		runKeyPath, currentExe = oldPath, oldExe
		_ = registry.DeleteKey(registry.CURRENT_USER, path)
	})
}

func readValue(t *testing.T) (string, bool) {
	t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test key: %v", err)
	}
	defer k.Close()
	v, _, err := k.GetStringValue(ValueName)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read value: %v", err)
	}
	return v, true
}

func TestSetOnThenEnabled(t *testing.T) {
	useTestKey(t)

	if on, err := Enabled(); err != nil || on {
		t.Fatalf("before Set: Enabled() = %v, %v; want false, nil", on, err)
	}
	if err := Set(true); err != nil {
		t.Fatalf("Set(true): %v", err)
	}
	if v, ok := readValue(t); !ok || v != CommandLine(testExe) {
		t.Fatalf("value = %q (present=%v), want %q", v, ok, CommandLine(testExe))
	}
	if on, err := Enabled(); err != nil || !on {
		t.Fatalf("after Set(true): Enabled() = %v, %v; want true, nil", on, err)
	}
}

func TestSetOffRemoves(t *testing.T) {
	useTestKey(t)

	if err := Set(true); err != nil {
		t.Fatalf("Set(true): %v", err)
	}
	if err := Set(false); err != nil {
		t.Fatalf("Set(false): %v", err)
	}
	if _, ok := readValue(t); ok {
		t.Fatal("value still present after Set(false)")
	}
	if on, err := Enabled(); err != nil || on {
		t.Fatalf("after Set(false): Enabled() = %v, %v; want false, nil", on, err)
	}
}

func TestSetOffWhenAbsent(t *testing.T) {
	useTestKey(t)

	if err := Set(false); err != nil {
		t.Fatalf("Set(false) with no value: %v", err)
	}
}

func TestEnabledFalseWhenPathDiffers(t *testing.T) {
	useTestKey(t)

	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		t.Fatalf("open test key: %v", err)
	}
	if err := k.SetStringValue(ValueName, `"C:\Old Location\wowify-companion.exe"`); err != nil {
		k.Close()
		t.Fatalf("write stale value: %v", err)
	}
	k.Close()

	if on, err := Enabled(); err != nil || on {
		t.Fatalf("stale path: Enabled() = %v, %v; want false, nil", on, err)
	}
}

func TestEnabledFalseWhenKeyMissing(t *testing.T) {
	useTestKey(t)
	if err := registry.DeleteKey(registry.CURRENT_USER, runKeyPath); err != nil {
		t.Fatalf("delete test key: %v", err)
	}
	if on, err := Enabled(); err != nil || on {
		t.Fatalf("missing key: Enabled() = %v, %v; want false, nil", on, err)
	}
}
