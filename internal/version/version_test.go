package version

import (
	"regexp"
	"testing"
)

func TestStringIsSemver(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`).MatchString(String()) {
		t.Fatalf("version %q is not semver", String())
	}
}

func TestAddonVersionFallsBackToTheProgramVersion(t *testing.T) {
	old := Addon
	defer func() { Addon = old }()
	Addon = ""
	if got := AddonVersion(); got != Version {
		t.Errorf("AddonVersion = %q, want %q", got, Version)
	}
	Addon = "0.9.1"
	if got := AddonVersion(); got != "0.9.1" {
		t.Errorf("AddonVersion = %q", got)
	}
}
