package protocol

import "encoding/binary"

// QueueTrack is one upcoming track in a MsgQueue body.
type QueueTrack struct {
	Title      string
	Artist     string
	DurationMs uint32
}

const (
	// MaxQueueTracks is the most tracks one queue message carries.
	MaxQueueTracks = 10
	// QueueTitleBytes and QueueArtistBytes are the clip limits, in bytes, for
	// a queued track's text.
	QueueTitleBytes  = 48
	QueueArtistBytes = 32
)

// EncodeQueue serializes a MsgQueue body: rev, count, then per track the
// title and artist (u16 big-endian length and UTF-8 bytes, clipped with an
// ellipsis like state text) and the duration in milliseconds, u32 big-endian.
// Tracks beyond MaxQueueTracks are dropped.
func EncodeQueue(rev uint8, tracks []QueueTrack) []byte {
	tracks = tracks[:min(len(tracks), MaxQueueTracks)]
	b := []byte{rev, byte(len(tracks))}
	for _, t := range tracks {
		b = appendString(b, t.Title, QueueTitleBytes)
		b = appendString(b, t.Artist, QueueArtistBytes)
		b = binary.BigEndian.AppendUint32(b, t.DurationMs)
	}
	return b
}
