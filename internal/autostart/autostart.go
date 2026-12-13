// Package autostart turns "start with Windows" on and off for the current user
// by writing a single value under the HKCU Run key.
package autostart

// ValueName is the name of the Run-key value that launches the companion.
const ValueName = "WoWify"

// CommandLine returns the Run-key command for exe: the path in double quotes,
// with no arguments.
func CommandLine(exe string) string {
	return `"` + exe + `"`
}
