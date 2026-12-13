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
