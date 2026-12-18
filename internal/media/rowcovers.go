package media

import "github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"

// RowCoverSource is implemented by a player that can name the picture of each
// library or search row. It is optional: a player without it is answered
// ListNone.
type RowCoverSource interface {
	// RowCovers answers a ListCovers (library) or ListSearchCovers (current
	// result set) request: for each row from req.Offset on, at most
	// protocol.MaxCoverRows, the picture's identity and, when the store does
	// not hold that picture already, its prepared cell bytes
	// (art.PrepareCell). A row with no picture, or whose picture failed, is
	// an empty SongPicture and is not pending. held tells whether the store
	// has an identity, or will place no picture of it, so none is to be
	// fetched; it is called only inside RowCovers, on the caller's goroutine,
	// so the store needs no lock, and a source must never call it from a
	// goroutine of its own. Offset, Status and Rev follow Covers' rules;
	// Pending counts the rows of the range still being fetched. It never
	// blocks.
	RowCovers(req protocol.ListRequest, held func(key string) bool) protocol.RowCoverAnswer
}

// AskRowCovers asks p for row covers when it can give them, and answers
// ListNone, echoing the request's Offset, when it cannot.
func AskRowCovers(p Player, req protocol.ListRequest, held func(key string) bool) protocol.RowCoverAnswer {
	if s, ok := p.(RowCoverSource); ok {
		return s.RowCovers(req, held)
	}
	return protocol.RowCoverAnswer{Status: protocol.ListNone, Offset: req.Offset}
}
