package addon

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

// Install installs the main addon; see Package.Install.
func Install(zipPath, addonDir string) (InstallResult, error) {
	return Main.Install(zipPath, addonDir)
}

// Inspect reads the main addon's folder; see Package.Inspect.
func Inspect(addonDir string) State { return Main.Inspect(addonDir) }
