package addon

import "testing"

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in                  string
		major, minor, patch int
		dev, ok             bool
	}{
		{"1.2.3", 1, 2, 3, false, true},
		{"v1.2.3", 1, 2, 3, false, true},
		{"0.0.0", 0, 0, 0, false, true},
		{"1.2.3-dev", 1, 2, 3, true, true},
		{"0.1.0-dev", 0, 1, 0, true, true},
		{"v2.0.10-rc.1", 2, 0, 10, true, true},
		{"", 0, 0, 0, false, false},
		{"1.2", 0, 0, 0, false, false},
		{"1.2.3.4", 0, 0, 0, false, false},
		{"1..3", 0, 0, 0, false, false},
		{"1.x.3", 0, 0, 0, false, false},
		{"1.2.-3", 0, 0, 0, false, false},
		{"+1.2.3", 0, 0, 0, false, false},
		{"v", 0, 0, 0, false, false},
		{"1.2.3 ", 0, 0, 0, false, false},
		{"-1.2.3", 0, 0, 0, false, false},
	}
	for _, c := range cases {
		major, minor, patch, dev, ok := ParseVersion(c.in)
		if ok != c.ok {
			t.Errorf("ParseVersion(%q) ok = %v, want %v", c.in, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if major != c.major || minor != c.minor || patch != c.patch || dev != c.dev {
			t.Errorf("ParseVersion(%q) = %d.%d.%d dev=%v, want %d.%d.%d dev=%v",
				c.in, major, minor, patch, dev, c.major, c.minor, c.patch, c.dev)
		}
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b       string
		cmp        int
		comparable bool
	}{
		{"0.2.0", "0.1.9", 1, true},
		{"0.1.9", "0.2.0", -1, true},
		{"1.0.0", "0.99.99", 1, true},
		{"1.10.0", "1.9.0", 1, true},
		{"1.2.3", "v1.2.3", 0, true},
		{"1.2.3", "1.2.3", 0, true},
		{"1.2.3-dev", "1.2.3", 0, false},
		{"1.2.3", "1.2.3-dev", 0, false},
		{"1.2.3-dev", "1.2.4", 0, false},
		{"1.2.3", "bogus", 0, false},
		{"bogus", "1.2.3", 0, false},
		{"", "", 0, false},
	}
	for _, c := range cases {
		cmp, ok := Compare(c.a, c.b)
		if ok != c.comparable || (ok && cmp != c.cmp) {
			t.Errorf("Compare(%q, %q) = %d, %v; want %d, %v", c.a, c.b, cmp, ok, c.cmp, c.comparable)
		}
	}
}

func TestMatchVersions(t *testing.T) {
	cases := []struct {
		companion, addon string
		want             Match
	}{
		{"0.2.0", "0.2.0", MatchSame},
		{"v0.2.0", "0.2.0", MatchSame},
		{"0.2.0", "0.1.9", AddonOlder},
		{"0.1.9", "0.2.0", AddonNewer},
		{"0.2.0", "0.2.0-dev", MatchUnknown},
		{"0.2.0-dev", "0.2.0", MatchUnknown},
		{"0.2.0-dev", "0.2.0-dev", MatchUnknown},
		{"0.2.0", "", MatchUnknown},
		{"", "0.2.0", MatchUnknown},
	}
	for _, c := range cases {
		if got := MatchVersions(c.companion, c.addon); got != c.want {
			t.Errorf("MatchVersions(%q, %q) = %d, want %d", c.companion, c.addon, got, c.want)
		}
	}
}
