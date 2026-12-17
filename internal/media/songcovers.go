package media

import "github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"

// SongCoverSource is implemented by a player that can name the album picture
// of each song of an opened list. It is optional: a player without it is
// answered ListNone.
type SongCoverSource interface {
	// SongCovers answers a song-covers request: for each song row from
	// req.Offset on, the picture's identity and, when the store does not hold
	// that picture already, its prepared cell bytes (art.PrepareCell). held
	// tells whether the store has an identity, or will place no picture of it
	// (its room is used up), so none is to be fetched; it is called only inside
	// SongCovers, on the caller's goroutine, so the store needs no lock, and a
	// source must never call it from a goroutine of its own. Item, Offset,
	// Status and Rev follow Covers' rules; Pending counts the songs of the
	// range still being fetched. It never blocks.
	SongCovers(req protocol.ListRequest, held func(key string) bool) protocol.SongCoverAnswer
}

// AskSongCovers asks p for song covers when it can give them, and answers
// ListNone, echoing the request, when it cannot.
func AskSongCovers(p Player, req protocol.ListRequest, held func(key string) bool) protocol.SongCoverAnswer {
	if s, ok := p.(SongCoverSource); ok {
		return s.SongCovers(req, held)
	}
	return protocol.SongCoverAnswer{Status: protocol.ListNone, Item: req.Item, Offset: req.Offset}
}
