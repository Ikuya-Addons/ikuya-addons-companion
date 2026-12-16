package addon

import "path/filepath"

// Package names one addon folder the companion manages: the only top-level
// folder its release archive may hold, and the manifest that folder must hold.
type Package struct {
	// Root is the folder name inside AddOns, and the archive's only top folder.
	Root string
	// TOC is the manifest file inside Root that marks the folder as this addon.
	TOC string
}

var (
	// Main is the WoWify addon.
	Main = Package{Root: "WoWify", TOC: "WoWify.toc"}
	// FullPlayer is the load-on-demand Full Player addon.
	FullPlayer = Package{Root: "WoWify_FullPlayer", TOC: "WoWify_FullPlayer.toc"}
)

// hasRootName reports whether the last element of dir is p.Root.
func (p Package) hasRootName(dir string) bool {
	return asciiEqualFold(filepath.Base(filepath.Clean(dir)), p.Root)
}

// asciiEqualFold compares two names ignoring the case of ASCII letters only,
// so no Unicode folding can make a different name match.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// Install installs the main addon; see Package.Install.
func Install(zipPath, addonDir string) (InstallResult, error) {
	return Main.Install(zipPath, addonDir)
}

// Inspect reads the main addon's folder; see Package.Inspect.
func Inspect(addonDir string) State { return Main.Inspect(addonDir) }
