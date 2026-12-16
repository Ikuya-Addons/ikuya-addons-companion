package main

import (
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/tray"
)

func TestStatusText(t *testing.T) {
	const wait = "Waiting for the addon (type /reload in game if this persists)"
	cases := []struct {
		st   engine.Status
		want string
	}{
		{engine.Status{Phase: engine.Asleep}, "Waiting for World of Warcraft"},
		{engine.Status{Phase: engine.Asleep, ReloadNeeded: true}, "Waiting for World of Warcraft"},
		{engine.Status{Phase: engine.NoAddon}, "Waiting for the WoWify addon"},
		{engine.Status{Phase: engine.NoAddon, ReloadNeeded: true}, "Waiting for the WoWify addon"},
		{engine.Status{Phase: engine.Listening}, wait},
		{engine.Status{Phase: engine.Listening, ReloadNeeded: true}, wait},
		{engine.Status{Phase: engine.Linked, Title: "Song"}, "Linked — Song"},
		{engine.Status{Phase: engine.Linked}, "Linked — nothing playing"},
		{engine.Status{Phase: engine.Linked, Title: "Song", ReloadNeeded: true}, wait},
		{engine.Status{Phase: engine.Linked, ReloadNeeded: true}, wait},
	}
	for _, c := range cases {
		if got := statusText(c.st, ""); got != c.want {
			t.Errorf("%+v: got %q want %q", c.st, got, c.want)
		}
		if got := statusText(c.st, testNotice); got != c.want+". "+testNotice {
			t.Errorf("%+v with a notice: got %q", c.st, got)
		}
	}
}

const testNotice = "The WoWify addon is newer than this companion. Update the companion."

func TestLongTitleFitsTooltip(t *testing.T) {
	s := statusText(engine.Status{Phase: engine.Linked, Title: strings.Repeat("Z", 400)}, "")
	tip := tray.TruncateTooltip(s)
	if n := len(utf16.Encode([]rune(tip))); n > tray.TooltipMax {
		t.Fatalf("%d", n)
	}
	if !strings.HasPrefix(tip, "Linked — ZZZ") || !strings.HasSuffix(tip, "…") {
		t.Fatal(tip)
	}
}

func TestTooltipTextAddsTheUpdateSuffix(t *testing.T) {
	if got := tooltipText("Waiting for World of Warcraft", false); got != "Waiting for World of Warcraft" {
		t.Fatalf("no update: %q", got)
	}
	if got := tooltipText("Linked — Song", true); got != "Linked — Song (update available)" {
		t.Fatalf("update: %q", got)
	}
}

func TestTooltipTextKeepsTheSuffixWithinTheLimit(t *testing.T) {
	long := statusText(engine.Status{Phase: engine.Linked, Title: strings.Repeat("Z", 400)}, testNotice)
	got := tooltipText(long, true)
	if n := len(utf16.Encode([]rune(got))); n > tray.TooltipMax {
		t.Fatalf("%d units", n)
	}
	if !strings.HasSuffix(got, " (update available)") || !strings.Contains(got, "…") {
		t.Fatalf("suffix lost or no ellipsis: %q", got)
	}
	if !strings.HasPrefix(got, "Linked — ZZZ") {
		t.Fatalf("prefix lost: %q", got)
	}
	// What the tray does with it must not cut the suffix off.
	if tray.TruncateTooltip(got) != got {
		t.Fatalf("the tray would shorten it again: %q", tray.TruncateTooltip(got))
	}
}

func TestTooltipTextShortStatusWithNoticeFitsTheLimit(t *testing.T) {
	long := statusText(engine.Status{Phase: engine.Asleep}, testNotice)
	for _, update := range []bool{false, true} {
		got := tooltipText(long, update)
		if tray.TruncateTooltip(got) != tray.TruncateTooltip(tray.TruncateTooltip(got)) {
			t.Fatalf("unstable: %q", got)
		}
		if update && (units(got) > tray.TooltipMax || !strings.HasSuffix(got, updateSuffix)) {
			t.Fatalf("%d units: %q", units(got), got)
		}
	}
}

func TestTooltipTextWithMultiUnitRunes(t *testing.T) {
	got := tooltipText(strings.Repeat("😀", 100), true)
	if n := len(utf16.Encode([]rune(got))); n > tray.TooltipMax {
		t.Fatalf("%d units", n)
	}
	if !strings.HasSuffix(got, " (update available)") {
		t.Fatal(got)
	}
}

func TestMenuTextIsNeverShortened(t *testing.T) {
	long := statusText(engine.Status{Phase: engine.Linked, Title: strings.Repeat("Z", 60)}, testNotice)
	if got := menuText(long, false); got != long {
		t.Fatalf("no update: %q", got)
	}
	if got := menuText(long, true); got != long+" (update available)" {
		t.Fatalf("update: %q", got)
	}
	if units(menuText(long, true)) <= tray.TooltipMax {
		t.Fatal("the case must be longer than a tooltip to prove anything")
	}
}

func TestStatusTextDoesNotDoubleThePunctuation(t *testing.T) {
	for title, want := range map[string]string{
		"What?": "Linked — What? " + testNotice,
		"Stop!": "Linked — Stop! " + testNotice,
		"End.":  "Linked — End. " + testNotice,
		"Song":  "Linked — Song. " + testNotice,
	} {
		if got := statusText(engine.Status{Phase: engine.Linked, Title: title}, testNotice); got != want {
			t.Errorf("%q: got %q, want %q", title, got, want)
		}
	}
}
