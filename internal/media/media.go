// Package media is the companion's view of "what is playing": a Player
// interface the engine consumes, and the pure session-selection rule. The
// Windows implementation lives in package smtc.
package media

import (
	"strings"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
)

// Player reads and controls one media session.
type Player interface {
	// State returns the current state with the position extrapolated to now.
	// It is the zero State{} when there is no session. It never blocks on the
	// OS media session.
	State(now time.Time) protocol.State
	// Cover returns the current track's cover, nil when there is none, and a
	// number that grows each time the picture changes. The bytes are what the
	// player was set up to make of the app's picture (see smtc.New). The slice
	// must not be modified. It never blocks.
	Cover() (image []byte, generation uint64)
	// Queue returns the upcoming tracks and a number that changes when they
	// do; nil and 0 when this source has no queue. The slice must not be
	// modified. It never blocks.
	Queue() (tracks []protocol.QueueTrack, rev uint8)
	// List answers one page of the browsable library: Kind, Item and Offset
	// are echoed, Rev is the library's current revision and Status says why
	// there are no rows when there are none. A source without a library
	// answers ListNone. It never blocks.
	List(req protocol.ListRequest) protocol.List
	// Covers answers a run of library rows' covers: for each row from
	// req.Offset on, the prepared cover (the bytes art.Prepare makes), or nil
	// when there is none yet or never. Pending counts the rows still being
	// fetched. Status and Rev follow List's rules. A source without a library
	// answers ListNone. It never blocks.
	Covers(req protocol.ListRequest) protocol.CoverAnswer
	// AppID is the app id of the session this player follows, empty when
	// there is none. It never blocks.
	AppID() string
	// Changes ticks after any change. Ticks are coalesced and the sender never
	// blocks.
	Changes() <-chan struct{}
	// Do sends a transport command. It returns an error when the command is
	// refused, unsupported, or does not finish in time.
	Do(c protocol.Command) error
	// Close releases the session. It is safe to call twice.
	Close() error
}

// SessionInfo is what Select needs to know about one media session.
type SessionInfo struct {
	AppID      string
	Playing    bool
	LastPlayed time.Time
}

// IsSpotify reports whether appID names Spotify, by the same
// case-insensitive substring rule Select uses for its default preference.
func IsSpotify(appID string) bool {
	return strings.Contains(strings.ToLower(appID), "spotify")
}
