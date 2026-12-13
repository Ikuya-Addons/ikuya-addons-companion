package main

import "github.com/wowify/wowify/companion/internal/engine"

const (
	statusAsleep  = "Waiting for World of Warcraft"
	statusNoAddon = "WoWify addon not found"
	statusListen  = "Waiting for the addon (type /reload in game if this persists)"
	statusLinked  = "Linked — "
	statusNoTrack = "Linked — nothing playing"
)

// statusText is the one-line status shown in the tray tooltip and menu.
func statusText(s engine.Status) string {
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
