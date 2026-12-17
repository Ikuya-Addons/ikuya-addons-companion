package main

import (
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/tray"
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

// When the song title makes the line too long, the title gives way and the
// notice about the addon stays whole.
func TestTooltipLineShortensTheTitleAndKeepsTheNotice(t *testing.T) {
	long := engine.Status{Phase: engine.Linked, Title: "A very long song title that goes on and on and on and on and on and on"}
	for _, update := range []bool{false, true} {
		got := tooltipLine(long, testNotice, update)
		if units(got) > tray.TooltipMax {
			t.Fatalf("update %v: %d units: %q", update, units(got), got)
		}
		if !strings.Contains(got, testNotice) {
			t.Errorf("update %v: the notice was cut: %q", update, got)
		}
		if strings.HasSuffix(got, updateSuffix) != update {
			t.Errorf("update %v: suffix wrong: %q", update, got)
		}
		if !strings.HasPrefix(got, "Linked — A very long") || !strings.Contains(got, "… "+testNotice) {
			t.Errorf("update %v: the title was not what gave way: %q", update, got)
		}
	}
}

func TestTooltipLineCutsTheTitleAtAWordWhenOneIsNear(t *testing.T) {
	st := engine.Status{Phase: engine.Linked, Title: "Alpha Beta Gamma Delta Epsilon Zeta Eta Theta Iota Kappa Lambda Mu"}
	got := tooltipLine(st, testNotice, false)
	before, _, found := strings.Cut(got, "… "+testNotice)
	if !found {
		t.Fatalf("no cut in %q", got)
	}
	cut := strings.TrimPrefix(before, statusLinked)
	for word := range strings.FieldsSeq(cut) {
		if !strings.Contains(st.Title, word+" ") && word != "Mu" {
			t.Errorf("the cut split a word: %q in %q", word, got)
		}
	}
	// No word is cut when the title is one long word.
	one := tooltipLine(engine.Status{Phase: engine.Linked, Title: strings.Repeat("Z", 300)}, testNotice, false)
	if units(one) > tray.TooltipMax || !strings.Contains(one, "… "+testNotice) {
		t.Errorf("one long word: %q", one)
	}
}

func TestTooltipLineLeavesWhatFitsAlone(t *testing.T) {
	st := engine.Status{Phase: engine.Linked, Title: "Song"}
	if got, want := tooltipLine(st, testNotice, true), "Linked — Song. "+testNotice+updateSuffix; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got, want := tooltipLine(st, "", false), "Linked — Song"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

// With no title to give way, the line is cut as before.
func TestTooltipLineWithoutATitleStillFitsTheLimit(t *testing.T) {
	st := engine.Status{Phase: engine.Listening}
	got := tooltipLine(st, "The WoWify addon is older than this companion. Some things may not work until it is updated.", true)
	if units(got) > tray.TooltipMax || !strings.HasSuffix(got, updateSuffix) {
		t.Errorf("%d units: %q", units(got), got)
	}
}

func TestStatusTextDoesNotDoubleAnEllipsis(t *testing.T) {
	got := statusText(engine.Status{Phase: engine.Linked, Title: "Wait…"}, testNotice)
	if got != "Linked — Wait… "+testNotice {
		t.Errorf("got %q", got)
	}
}

// A notice that fits the tooltip by itself is never the part that is cut, even
// when the status in front of it has to give way entirely.
func TestTooltipLineKeepsALongNoticeWhole(t *testing.T) {
	const older = "The WoWify addon is older than this companion. Some things may not work until it is updated."
	for _, st := range []engine.Status{
		{Phase: engine.Linked, Title: "A song title"},
		{Phase: engine.Listening},
	} {
		for _, update := range []bool{false, true} {
			got := tooltipLine(st, older, update)
			if units(got) > tray.TooltipMax {
				t.Errorf("%+v update %v: %d units: %q", st, update, units(got), got)
			}
			if !strings.Contains(got, older) {
				t.Errorf("%+v update %v: the notice was cut: %q", st, update, got)
			}
			if strings.HasSuffix(got, updateSuffix) != update {
				t.Errorf("%+v update %v: suffix wrong: %q", st, update, got)
			}
		}
	}
}
