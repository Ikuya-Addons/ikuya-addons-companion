// Package version holds the program version a release build stamps in.
package version

// Version is the program version. A release build sets it with the linker.
var Version = "0.1.0-dev"

// Addon is the version of the addons (the newest release that changed them).
// A release build sets it with the linker; empty means the program version.
var Addon = ""

// AddonVersion is the version the bundled addons carry.
func AddonVersion() string {
	if Addon != "" {
		return Addon
	}
	return Version
}

func String() string {
	return Version
}
