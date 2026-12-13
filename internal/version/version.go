// Package version holds the program version a release build stamps in.
package version

// Version is the program version. A release build sets it with the linker.
var Version = "0.1.0-dev"

func String() string {
	return Version
}
