// Package addon inspects the WoWify addon folder installed in the game and
// compares its version with the companion's. It only reads files.
package addon

import (
	"strconv"
	"strings"
)

// ParseVersion parses "MAJOR.MINOR.PATCH" with an optional leading "v". A
// suffix starting with "-" (for example "-dev") marks the version as dev. ok is
// false for anything else.
func ParseVersion(s string) (major, minor, patch int, dev, ok bool) {
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexByte(s, '-'); i >= 0 {
		dev = true
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false, false
	}
	var n [3]int
	for i, p := range parts {
		v, good := parseNumber(p)
		if !good {
			return 0, 0, 0, false, false
		}
		n[i] = v
	}
	return n[0], n[1], n[2], dev, true
}

// parseNumber accepts a non-empty run of ASCII digits.
func parseNumber(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	v, err := strconv.Atoi(s)
	return v, err == nil
}

// Compare returns the sign of a minus b as -1, 0 or 1. comparable is false when
// either version is unparsable or dev.
func Compare(a, b string) (cmp int, comparable bool) {
	am, an, ap, ad, aok := ParseVersion(a)
	bm, bn, bp, bd, bok := ParseVersion(b)
	if !aok || !bok || ad || bd {
		return 0, false
	}
	for _, p := range [][2]int{{am, bm}, {an, bn}, {ap, bp}} {
		switch {
		case p[0] < p[1]:
			return -1, true
		case p[0] > p[1]:
			return 1, true
		}
	}
	return 0, true
}

// Match is the result of comparing the companion's version with the addon's.
type Match int

const (
	// MatchUnknown means the versions cannot be compared (dev or unparsable).
	MatchUnknown Match = iota
	// MatchSame means the versions are equal.
	MatchSame
	// AddonOlder means the installed addon is older than the companion.
	AddonOlder
	// AddonNewer means the installed addon is newer than the companion.
	AddonNewer
)

// MatchVersions compares the companion's version with the installed addon's.
func MatchVersions(companion, addonVersion string) Match {
	c, ok := Compare(companion, addonVersion)
	if !ok {
		return MatchUnknown
	}
	switch {
	case c == 0:
		return MatchSame
	case c > 0:
		return AddonOlder
	default:
		return AddonNewer
	}
}
