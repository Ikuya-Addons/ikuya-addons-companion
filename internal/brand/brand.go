// Package brand is the one place that names the program. The display name is
// for people to read (window title, tray, message boxes), the short name for
// anything a program reads (log lines, the settings folder, the autostart value
// and the User-Agent).
package brand

// Name is the program's display name.
const Name = "Ikuya Addons Companion"

// Short is the program's short name: no spaces, safe as a folder or registry
// value name.
const Short = "IkuyaAddonCompanion"

// LegacyName is what the program was called before it served more than one
// addon. Its settings folder and autostart value carry that name and are moved
// to Short at start; nothing new is written under it.
const LegacyName = "WoWify"

// VersionLine is the text of the -version flag and of the first line of the
// log: the short name and the version.
func VersionLine(version string) string {
	return Short + " " + version
}
