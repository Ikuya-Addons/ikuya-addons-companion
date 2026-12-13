//go:build windows

package wow

import "testing"

// Machine-dependent, so it only checks the call is safe and logs what it found.
func TestUninstallInstallIsSafe(t *testing.T) {
	p, ok := UninstallInstall()
	t.Logf("UninstallInstall found=%v", ok) // the path is not logged: it is a machine's install location
	if ok && p == "" {
		t.Fatal("ok with an empty path")
	}
}
