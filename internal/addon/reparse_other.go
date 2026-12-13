//go:build !windows

package addon

// isReparsePoint has no meaning off Windows; the companion only ships for Windows.
func isReparsePoint(string) bool { return false }
