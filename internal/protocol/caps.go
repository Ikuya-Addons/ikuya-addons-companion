package protocol

// RequestNoHold is bit 0 of the optional flags byte of a MsgRequest payload:
// the game asks for the answer at once, without the companion holding it.
// Mirrored by Protocol.REQUEST_NO_HOLD.
const RequestNoHold byte = 0x01

// The session token's capability marker. A companion that knows the flags
// draws every token as random16 << 16 | TokenMarker << 4 | caps, so the game
// can tell what it supports; a token without the marker means no
// capabilities. Mirrored by Protocol.TOKEN_MARKER, Protocol.CAP_NO_HOLD, Protocol.CAP_ROW_PLACES,
// Protocol.ComposeToken and Protocol.TokenCaps.
const (
	TokenMarker uint32 = 0x5A7
	// CapNoHold says the companion obeys RequestNoHold and ListNoHold.
	CapNoHold byte = 1
	// CapRowPlaces says the companion answers the pictures of library and
	// search rows by place, as the RowPlaces item of a covers request asks.
	// The capabilities are separate bits: a token may carry any of them.
	CapRowPlaces byte = 2
)

// ComposeToken builds a session token from the random part (only its top 16
// bits are used) and the capability bits (only the low four).
func ComposeToken(random uint32, caps byte) uint32 {
	return random&0xFFFF0000 | TokenMarker<<4 | uint32(caps&0xF)
}

// TokenCaps returns the capability bits of a session token, 0 when the token
// does not carry the marker.
func TokenCaps(token uint32) byte {
	if token>>4&0xFFF != TokenMarker {
		return 0
	}
	return byte(token & 0xF)
}
