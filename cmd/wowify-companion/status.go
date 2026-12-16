package main

import (
	"strings"
	"unicode/utf16"

	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/tray"
)

const (
	statusAsleep  = "Waiting for World of Warcraft"
	statusNoAddon = "Waiting for the WoWify addon"
	statusListen  = "Waiting for the addon (type /reload in game if this persists)"
	statusLinked  = "Linked — "
	statusNoTrack = "Linked — nothing playing"
)

// statusText is the one-line status shown in the tray tooltip and menu. A
// notice about the addon being out of step follows it as its own sentence.
func statusText(s engine.Status, notice string) string {
	text := phaseText(s)
	if notice == "" {
		return text
	}
	if strings.HasSuffix(text, ".") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "?") {
		return text + " " + notice
	}
	return text + ". " + notice
}

func phaseText(s engine.Status) string {
	switch s.Phase {
	case engine.Asleep:
		return statusAsleep
	case engine.NoAddon:
		return statusNoAddon
	}
	if s.ReloadNeeded || s.Phase == engine.Listening {
		return statusListen
	}
	if s.Title == "" {
		return statusNoTrack
	}
	return statusLinked + s.Title
}

// statusUnavailable is shown when the link engine could not be built (for
// example the capture method failed); the details are in the log.
const statusUnavailable = "The link could not start (see the log)"

const updateSuffix = " (update available)"

// tooltipText is the tray tooltip: the status, plus a note when an update is
// ready. The status is shortened first so the note always fits within the
// tooltip limit the tray enforces.
func tooltipText(status string, updateAvailable bool) string {
	if !updateAvailable {
		return status
	}
	room := tray.TooltipMax - units(updateSuffix)
	if units(status) > room {
		used := 0
		var out []rune
		for _, r := range status {
			w := units(string(r))
			if used+w > room-1 { // one unit for the ellipsis
				break
			}
			out = append(out, r)
			used += w
		}
		status = string(out) + "…"
	}
	return status + updateSuffix
}

// menuText is the tray menu's first line: the same status and note as the
// tooltip, never shortened, because a menu line has no length limit.
func menuText(status string, updateAvailable bool) string {
	if !updateAvailable {
		return status
	}
	return status + updateSuffix
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }
