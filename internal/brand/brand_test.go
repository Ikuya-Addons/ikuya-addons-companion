package brand

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	if Name != "Ikuya Addons Companion" {
		t.Errorf("Name = %q", Name)
	}
	if Short != "IkuyaAddonCompanion" {
		t.Errorf("Short = %q", Short)
	}
	if LegacyName != "WoWify" {
		t.Errorf("LegacyName = %q", LegacyName)
	}
}

func TestVersionLine(t *testing.T) {
	if got := VersionLine("1.2.3"); got != "IkuyaAddonCompanion 1.2.3" {
		t.Errorf("VersionLine = %q", got)
	}
}

// The program's name lives in this package only. A second hard-coded copy of
// the settings folder, the autostart value or the old program prefix in
// non-test code is how the names drift apart again.
func TestNoSecondCopyOfTheNames(t *testing.T) {
	// Files that may spell "WoWify" as a whole string: the addon's own folder
	// and package name, and the test harness that checks that folder.
	addonName := map[string]bool{
		"internal/addon/package.go": true,
		"internal/wow/install.go":   true,
		"cmd/linkcheck/main.go":     true,
	}
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`"WoWify"`),
		regexp.MustCompile(`"IkuyaAddonCompanion"`),
		regexp.MustCompile(`"Ikuya Addons Companion"`),
		regexp.MustCompile(`(?i)\bwowify-companion[ :]`),
		regexp.MustCompile(`WoWify-companion`),
	}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			rel == "internal/brand/brand.go" || strings.HasPrefix(rel, "cmd/padprobe/") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, p := range patterns {
			if i == 0 && addonName[rel] {
				continue
			}
			if loc := p.FindIndex(b); loc != nil {
				line := 1 + strings.Count(string(b[:loc[0]]), "\n")
				t.Errorf("%s:%d spells the name out (%s); use package brand", rel, line, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
