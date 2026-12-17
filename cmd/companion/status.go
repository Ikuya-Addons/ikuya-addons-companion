package main

import (
	"strings"
	"unicode/utf16"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/tray"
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
	return joinNotice(phaseText(s), notice)
}

// joinNotice puts the notice after the status as its own sentence. A status
// that already ends a sentence, or ends in an ellipsis, gets no second stop.
func joinNotice(text, notice string) string {
	if notice == "" {
		return text
	}
	for _, end := range []string{".", "!", "?", "…"} {
		if strings.HasSuffix(text, end) {
			return text + " " + notice
		}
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

// titleNear is how far back from the end of a shortened song title a space is
// looked for, so that the cut lands between words and not inside one.
const titleNear = 12

// tooltipLine is the tray tooltip for a status and the addon notice. When the
// whole line is too long, the song title is what gives way. When that is not
// enough, the status is cut down to its first words, and then dropped, so that a
// notice that fits the tooltip is never the part that is cut. A line with no
// notice, or one whose notice cannot fit even alone, is cut at its end as
// tooltipText does.
func tooltipLine(s engine.Status, notice string, updateAvailable bool) string {
	line := statusText(s, notice)
	room := tray.TooltipMax
	if updateAvailable {
		room -= units(updateSuffix)
	}
	if units(line) <= room || notice == "" {
		return tooltipText(line, updateAvailable)
	}
	phase := phaseText(s)
	if strings.HasPrefix(phase, statusLinked) && s.Title != "" {
		// "Linked — ", the shortened title, "…", " " and the notice.
		budget := room - units(statusLinked) - units("…") - units(" ") - units(notice)
		if budget >= 1 {
			return tooltipText(joinNotice(statusLinked+shortenTitle(s.Title, budget)+"…", notice), updateAvailable)
		}
	}
	if short := joinNotice(firstWords(s), notice); units(short) <= room {
		return tooltipText(short, updateAvailable)
	}
	if units(notice) <= room {
		return tooltipText(notice, updateAvailable)
	}
	return tooltipText(line, updateAvailable)
}

// firstWords is the status in its shortest form that still says where things
// stand.
func firstWords(s engine.Status) string {
	switch s.Phase {
	case engine.Linked:
		return "Linked"
	case engine.Listening:
		return "Waiting for the addon"
	}
	return phaseText(s)
}

// shortenTitle is the start of title that fits in budget UTF-16 units, cut at a
// space when one lies within titleNear units of the end.
func shortenTitle(title string, budget int) string {
	used := 0
	var kept []rune
	for _, r := range title {
		w := units(string(r))
		if used+w > budget {
			break
		}
		kept = append(kept, r)
		used += w
	}
	if len(kept) == len([]rune(title)) {
		return title
	}
	for i := len(kept) - 1; i > 0 && len(kept)-i <= titleNear; i-- {
		if kept[i] == ' ' {
			kept = kept[:i]
			break
		}
	}
	return strings.TrimRight(string(kept), " ")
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
