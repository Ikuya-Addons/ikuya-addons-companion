package spotifyapi

import "strings"

// Follow says which player the feed follows.
type Follow byte

const (
	// FollowPC follows Spotify on this PC only.
	FollowPC Follow = iota
	// FollowAny follows whichever Spotify player is active.
	FollowAny
)

// isThisPC reports whether d is the Spotify desktop app of this PC: a device of
// type Computer named like the host, in any case. It is listed as inactive
// while Spotify is open and idle, which still counts.
func isThisPC(d Device, hostname string) bool {
	return hostname != "" && d.Type == "Computer" && strings.EqualFold(d.Name, hostname)
}

// pickDevice chooses the device a command goes to. In FollowPC it is this PC's
// player, active or not; in FollowAny it is the active device.
func pickDevice(devs []Device, follow Follow, hostname string) (id string, ok bool) {
	for _, d := range devs {
		if d.ID == "" {
			continue
		}
		if follow == FollowPC && isThisPC(d, hostname) {
			return d.ID, true
		}
		if follow != FollowPC && d.IsActive {
			return d.ID, true
		}
	}
	return "", false
}
