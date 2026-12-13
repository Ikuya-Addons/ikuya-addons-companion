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
		{engine.Status{Phase: engine.NoAddon}, "WoWify addon not found"},
		{engine.Status{Phase: engine.NoAddon, ReloadNeeded: true}, "WoWify addon not found"},
		{engine.Status{Phase: engine.Listening}, wait},
		{engine.Status{Phase: engine.Listening, ReloadNeeded: true}, wait},
		{engine.Status{Phase: engine.Linked, Title: "Song"}, "Linked — Song"},
		{engine.Status{Phase: engine.Linked}, "Linked — nothing playing"},
		{engine.Status{Phase: engine.Linked, Title: "Song", ReloadNeeded: true}, wait},
		{engine.Status{Phase: engine.Linked, ReloadNeeded: true}, wait},
	}
	for _, c := range cases {
		if got := statusText(c.st); got != c.want {
			t.Errorf("%+v: got %q want %q", c.st, got, c.want)
		}
	}
}

func TestLongTitleFitsTooltip(t *testing.T) {
	s := statusText(engine.Status{Phase: engine.Linked, Title: strings.Repeat("Z", 400)})
	tip := tray.TruncateTooltip(s)
	if n := len(utf16.Encode([]rune(tip))); n > tray.TooltipMax {
		t.Fatalf("%d", n)
	}
	if !strings.HasPrefix(tip, "Linked — ZZZ") || !strings.HasSuffix(tip, "…") {
		t.Fatal(tip)
	}
}
