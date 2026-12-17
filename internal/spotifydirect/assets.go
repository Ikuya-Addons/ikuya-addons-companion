package spotifydirect

import (
	_ "embed"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

//go:embed assets/wowify-direct.js
var adapterJS string

// Scripts returns what the companion runs in Spotify's page, in order: the
// adapter that finds Spotify's own services, then the same extension the
// Spicetify link uses.
func Scripts() []string {
	return []string{adapterJS, string(spicetify.ExtensionJS())}
}
