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
