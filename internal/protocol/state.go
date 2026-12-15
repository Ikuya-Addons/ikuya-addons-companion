package protocol

import (
	"encoding/binary"
	"unicode/utf8"
)

// State is the player state a MsgState payload carries. The byte layout is
// specified in addon/WoWify/Link/Ingest.lua ("PAYLOAD WIRE FORMAT"); this is
// its only writer. A full body carries every field. Whether to send one at all is
// link.Sender's decision: while a track plays along the addon extrapolates the
// position itself and a no-change marker replaces the payload.
type State struct {
	Playing    bool
	Title      string
	Artist     string
	Album      string
	DurationMs uint32
	PositionMs uint32
	Shuffle    bool
	Repeat     byte // 0 off, 1 all, 2 one
	Liked      bool
	Volume     byte // 0..100
	CanSeek    bool
	CanNext    bool
	CanPrev    bool
	CanLike    bool
	ArtSlot    byte // 0 no cover, else the cover is in art file number ArtSlot
	Source     string
	CanShuffle bool
	CanRepeat  bool
	QueueRev   uint8 // changes whenever the upcoming-track list may have changed
	LibraryRev uint8 // revision of the browsable library, 0 = none; written only when non-zero
	// TrackID is the Spotify id of the playing track (22 letters or digits),
	// empty when there is none; written only when not empty.
	TrackID string
	// CanPlayTrack says the player can start a track by id (CmdPlayTrack);
	// written only when true.
	CanPlayTrack bool
	// CanVolume says the player's volume can be set (CmdVolume) and Volume is
	// its level; CanQueueEdit says the upcoming list can be edited
	// (CmdQueueEdit). Each is written only when true.
	CanVolume    bool
	CanQueueEdit bool
	// CanSearch says the player can search (CmdSearch); SearchRev is the
	// revision of the current result set, bumped for every new set and never 0
	// once there is one. Each is written only when true / non-zero.
	CanSearch bool
	SearchRev uint8
	// LyricsRev names the lyrics of the playing track: 0 means there is no
	// lyrics source for it, any other value changes whenever the playing track
	// changes or a source appears or disappears. Written only when non-zero.
	LyricsRev uint8
	// CoArtists names the track's artists other than Artist, joined with
	// ", "; empty when it has one artist or the player does not say. Written
	// only when not empty, clipped to MaxCoArtistBytes.
	CoArtists string
}

const stateVersion = 1

// MaxTextBytes is the most bytes of a title, artist, album or source that are
// sent. The text comes from whatever media app is playing, and every 255 bytes
// of state cost the addon one more slot file: without a bound, one very long
// title would use hundreds of them or fail to send at all.
const MaxTextBytes = 120

// MaxCoArtistBytes is the most bytes of the other artists' names that are sent.
const MaxCoArtistBytes = 80

const ellipsis = "…"

// clipTo returns s cut to at most limit bytes, ending in an ellipsis when it
// was cut. The cut never splits a UTF-8 sequence.
func clipTo(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := limit - len(ellipsis)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + ellipsis
}

// appendString appends v clipped to limit bytes, as a u16 big-endian length
// and the bytes: the string form of a state field without its tag.
func appendString(b []byte, v string, limit int) []byte {
	v = clipTo(v, limit)
	b = append(b, byte(len(v)>>8), byte(len(v)))
	return append(b, v...)
}

// EncodeState serializes s as a MsgState body. Text longer than MaxTextBytes
// is clipped.
func EncodeState(s State) []byte {
	b := []byte{stateVersion}
	boolean := func(tag byte, v bool) {
		x := byte(0)
		if v {
			x = 1
		}
		b = append(b, tag, x)
	}
	str := func(tag byte, v string) {
		b = append(b, tag)
		b = appendString(b, v, MaxTextBytes)
	}
	ms := func(tag byte, v uint32) {
		b = append(b, tag)
		b = binary.BigEndian.AppendUint32(b, v)
	}
	boolean(0x01, s.Playing)
	str(0x02, s.Title)
	str(0x03, s.Artist)
	str(0x04, s.Album)
	ms(0x05, s.DurationMs)
	ms(0x06, s.PositionMs)
	boolean(0x07, s.Shuffle)
	b = append(b, 0x08, s.Repeat)
	boolean(0x09, s.Liked)
	b = append(b, 0x0A, s.Volume)
	boolean(0x0B, s.CanSeek)
	boolean(0x0C, s.CanNext)
	boolean(0x0D, s.CanPrev)
	boolean(0x0E, s.CanLike)
	b = append(b, 0x0F, s.ArtSlot)
	str(0x10, s.Source)
	boolean(0x11, s.CanShuffle)
	boolean(0x12, s.CanRepeat)
	b = append(b, 0x13, s.QueueRev)
	if s.LibraryRev != 0 {
		b = append(b, 0x14, s.LibraryRev)
	}
	if s.TrackID != "" {
		b = append(b, 0x15)
		b = appendString(b, s.TrackID, MaxTrackIDBytes)
	}
	if s.CanPlayTrack {
		b = append(b, 0x16, 1)
	}
	if s.CanVolume {
		b = append(b, 0x17, 1)
	}
	if s.CanQueueEdit {
		b = append(b, 0x18, 1)
	}
	if s.CanSearch {
		b = append(b, 0x19, 1)
	}
	if s.SearchRev != 0 {
		b = append(b, 0x1A, s.SearchRev)
	}
	if s.LyricsRev != 0 {
		b = append(b, 0x1B, s.LyricsRev)
	}
	if s.CoArtists != "" {
		b = append(b, 0x1C)
		b = appendString(b, s.CoArtists, MaxCoArtistBytes)
	}
	return b
}
