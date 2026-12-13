package tray

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func TestTruncateTooltip(t *testing.T) {
	if got := TruncateTooltip("short"); got != "short" {
		t.Fatal(got)
	}
	long := strings.Repeat("a", 300)
	got := TruncateTooltip(long)
	if n := len(utf16.Encode([]rune(got))); n > TooltipMax {
		t.Fatalf("%d units", n)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
	exact := strings.Repeat("b", TooltipMax)
	if TruncateTooltip(exact) != exact {
		t.Fatal("exact fit changed")
	}
	// astral runes take two units and must not be split
	astral := strings.Repeat("😀", 100)
	got = TruncateTooltip(astral)
	if n := len(utf16.Encode([]rune(got))); n > TooltipMax {
		t.Fatalf("%d units", n)
	}
	for _, r := range got {
		if r == 0xFFFD {
			t.Fatal("split rune")
		}
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
	// em dash and CJK are one unit each
	got = TruncateTooltip("Linked — " + strings.Repeat("曲", 200))
	if n := len(utf16.Encode([]rune(got))); n > TooltipMax || !strings.HasSuffix(got, "…") {
		t.Fatal(n)
	}
}

func TestTruncateUTF16(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"ascii cut", "abcdef", 3, "abc"},
		{"exact fit", "abc", 3, "abc"},
		{"shorter", "ab", 5, "ab"},
		{"empty", "", 5, ""},
		{"zero max", "abc", 0, ""},
		{"negative max", "abc", -1, ""},
		{"pair fits", "a😀", 3, "a😀"},
		{"pair split dropped", "a😀", 2, "a"},
		{"pair first", "😀a", 1, ""},
		{"bmp multibyte", "ééé", 2, "éé"},
	}
	for _, c := range cases {
		got := truncateUTF16(c.in, c.max)
		if got != c.want {
			t.Errorf("%s: truncateUTF16(%q, %d) = %q, want %q", c.name, c.in, c.max, got, c.want)
		}
		if c.max > 0 && len(utf16.Encode([]rune(got))) > c.max {
			t.Errorf("%s: result longer than max", c.name)
		}
	}
}
