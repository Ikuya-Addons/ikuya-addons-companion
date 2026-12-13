package media

import "strings"

// AnyApp is the preferred value that means "no preferred app".
const AnyApp = "any"

// Select picks which session to show and returns its index, or -1 when there
// are no sessions. Order: the first session whose AppID contains preferred
// (case-insensitive; empty means "spotify"; AnyApp skips this step); else the
// first that is playing;
// else the one with the latest non-zero LastPlayed (ties go to the lowest
// index); else index 0, because a lone paused session is still the thing to
// show.
func Select(sessions []SessionInfo, preferred string) int {
	if len(sessions) == 0 {
		return -1
	}
	want := strings.ToLower(strings.TrimSpace(preferred))
	if want == "" {
		want = "spotify"
	}
	if want != AnyApp {
		for i, s := range sessions {
			if strings.Contains(strings.ToLower(s.AppID), want) {
				return i
			}
		}
	}
	for i, s := range sessions {
		if s.Playing {
			return i
		}
	}
	best := -1
	for i, s := range sessions {
		if s.LastPlayed.IsZero() {
			continue
		}
		if best < 0 || s.LastPlayed.After(sessions[best].LastPlayed) {
			best = i
		}
	}
	if best < 0 {
		return 0
	}
	return best
}
