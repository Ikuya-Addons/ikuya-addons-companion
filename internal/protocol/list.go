package protocol

import (
	"encoding/binary"
	"fmt"
)

// Library list messages. Mirrored by Protocol.* in addon/WoWify/Link/Protocol.lua.
const (
	// ListIndex asks for / carries the library index; ListTracks the songs of
	// one library row; ListCovers the cover-file numbers of a run of index rows.
	ListIndex  byte = 0
	ListTracks byte = 1
	ListCovers byte = 2
	// ListTrackID asks for the Spotify id of one song: Item is the library row,
	// Offset the song's index in that list. The answer is one row, a trackId str.
	ListTrackID byte = 3
	// The search twins of the library lists, all asked with the search revision
	// as Rev: ListSearch carries the result rows (index form, kinds up to
	// RowAppearsOn), ListSearchTracks the songs of one result row (like
	// ListTracks), ListSearchCovers the cover-file numbers of result rows (like
	// ListCovers).
	ListSearch       byte = 4
	ListSearchTracks byte = 5
	ListSearchCovers byte = 6
	// ListLyrics asks for / carries the lyric lines of the playing track. Rev
	// is the lyrics revision (State.LyricsRev) the game saw, Item is 0 and
	// Offset the index of the first line wanted. ListOK with Total > 0 carries
	// lines from Offset, ListOK with Total 0 says the track has no lyrics,
	// ListLoading that they are being fetched, ListStale that Rev is not the
	// current revision (the answer's Rev is), ListNone that there is no lyrics
	// source and ListFailed that Offset is beyond the lines.
	ListLyrics byte = 7
	// ListSearchTrackID asks for the Spotify id of one song of the search
	// results: Rev is the search revision, Item the result row, Offset the
	// song's index in that row when it is an album or playlist (0 when the row
	// is itself a song). The answer has the body of ListTrackID.
	ListSearchTrackID byte = 8
	// ListSongCovers and ListSearchSongCovers ask for the album pictures of the
	// songs of an opened list: Rev is the library (search) revision, Item the
	// list's row and Offset the first song row wanted. The answer echoes Kind,
	// Item and Offset, Rev is the current revision and Total is the count of
	// songs of the asked range still being fetched. Each row is two bytes, file
	// then cell: file 0 is "no picture" (cell then 0), cell 0 to 15 is the cell
	// of a 4 x 4 sheet counted from the top left, CellWhole is the whole file.
	ListSongCovers       byte = 9
	ListSearchSongCovers byte = 10

	// ListNoHold is bit 0x80 of a request's kind byte: the game asks for the
	// answer at once, without the companion holding it. ParseListRequest
	// clears it, so Kind is the base kind. Mirrored by Protocol.LIST_NO_HOLD.
	ListNoHold byte = 0x80

	// SearchWithCovers, as the item of a ListSearch request, says the game
	// wants the rows' covers with them: the answer then names the cover files
	// that are ready, and no separate covers request is needed for those.
	SearchWithCovers uint16 = 1

	// RowPlaces, as the item of a ListCovers or ListSearchCovers request, asks
	// for each row's place: the answer echoes item RowPlaces and gives two
	// bytes per row, file then cell, like ListSongCovers. A companion that
	// does not know it ignores the item of these kinds and answers one file
	// byte per row with item 0, so an echo of 0 tells the game it is the old
	// form.
	RowPlaces uint16 = 1
	// NoRowArt, as the item of a ListIndex or ListSearch request, says the game
	// draws the rows' pictures from their places: the rows then carry Art 0. A
	// companion that does not know it ignores the item and sends Art as before.
	NoRowArt uint16 = 2
)

// List statuses.
const (
	ListOK byte = iota
	ListLoading
	ListStale
	ListFailed
	ListNone
)

// Index row kinds.
const (
	RowRecent byte = iota + 1
	RowLiked
	RowPlaylist
	RowAlbum
	// RowSong and RowArtist appear only in search results: a song (name = title,
	// sub = first artist, count = length in seconds) and an artist (sub empty,
	// count 0).
	RowSong
	RowArtist
	// RowSingle, RowCompilation and RowAppearsOn appear only on an artist's
	// page: a release that is an album in all but its heading (a single or
	// EP, a compilation, another artist's release this artist appears on).
	RowSingle
	RowCompilation
	RowAppearsOn
)

// RowIsAlbum reports whether a row of this kind opens and plays as an album.
func RowIsAlbum(kind byte) bool {
	return kind == RowAlbum || kind == RowSingle || kind == RowCompilation || kind == RowAppearsOn
}

const (
	// MaxListRows is the most rows one MsgList carries. A full answer is longer
	// than one frame and goes out over consecutive slots, like the queue.
	MaxListRows = 40
	// MaxCoverRows is the most cover bytes one MsgList of kind ListCovers carries.
	MaxCoverRows = 30
	// MaxSongCoverRows is the most song rows (two bytes each) one MsgList of
	// kind ListSongCovers or ListSearchSongCovers carries.
	MaxSongCoverRows = 30
	// CellWhole, as the cell of a song cover, means the whole file.
	CellWhole byte = 255
	// ListNameBytes and ListSubBytes are the clip limits, in bytes, for an
	// index row's text.
	ListNameBytes = 40
	ListSubBytes  = 24
	// PlayFromTop as a CmdPlayList track means "start the list at its top".
	PlayFromTop uint16 = 0xFFFF
	// MaxLyricRows is the most lines one MsgList of kind ListLyrics carries,
	// LyricLineBytes the clip limit, in bytes, of a line's text, and
	// MaxLyricLines the most lines a track's lyrics keep.
	MaxLyricRows   = 24
	LyricLineBytes = 180
	MaxLyricLines  = 400

	listRequestBytes = 10
)

// ListRequest is a decoded MsgListRequest.
type ListRequest struct {
	Kind, Rev    byte
	Item, Offset uint16
	NoHold       bool // the kind byte carried ListNoHold
}

// ParseListRequest reads the 10-byte MsgListRequest payload:
// slot u32 | kind u8 | rev u8 | item u16 | offset u16, big-endian. The kind
// byte may carry ListNoHold; the range check applies to the base kind.
func ParseListRequest(payload []byte) (slot uint32, req ListRequest, err error) {
	if len(payload) != listRequestBytes {
		return 0, ListRequest{}, fmt.Errorf("list request: %d bytes, want %d", len(payload), listRequestBytes)
	}
	kind := payload[4] &^ ListNoHold
	if kind > ListSearchSongCovers {
		return 0, ListRequest{}, fmt.Errorf("list request: kind %d out of range", kind)
	}
	return binary.BigEndian.Uint32(payload), ListRequest{
		Kind:   kind,
		Rev:    payload[5],
		Item:   binary.BigEndian.Uint16(payload[6:]),
		Offset: binary.BigEndian.Uint16(payload[8:]),
		NoHold: payload[4]&ListNoHold != 0,
	}, nil
}

// IndexRow is one row of the library index.
type IndexRow struct {
	Kind  byte
	Name  string
	Sub   string
	Count uint16
	Art   byte // pool file number of the row's cover, 0 when this answer gives none
}

// SongCover is one row of a song-covers answer: the pool file and the cell in
// it, File 0 for no picture.
type SongCover struct{ File, Cell byte }

// SongPicture is a player's answer for one song row: Key is the picture's
// identity ("" for none) and Cell the bytes art.PrepareCell makes, or nil.
type SongPicture struct {
	Key  string
	Cell []byte
}

// SongCoverAnswer is what a player says to a song-covers request. Item and
// Offset are echoed from the request; Pending is how many songs of the range
// are still being fetched.
type SongCoverAnswer struct {
	Status, Rev  byte
	Item, Offset uint16
	Pending      uint16
	Rows         []SongPicture
}

// RowCoverAnswer is what a player says to a request for the pictures of
// library or search rows: the same shape as a song-covers answer, one
// SongPicture per row from the request's Offset; Item is not used.
type RowCoverAnswer = SongCoverAnswer

// LyricLine is one line of a track's lyrics. TimeMs is when it starts, 0 for
// every line of unsynced lyrics.
type LyricLine struct {
	TimeMs uint32
	Text   string
}

// List is a MsgList body.
type List struct {
	Kind, Status, Rev   byte
	Item, Offset, Total uint16
	Index               []IndexRow   // when Kind == ListIndex or ListSearch
	Tracks              []QueueTrack // when Kind == ListTracks or ListSearchTracks
	Covers              []byte       // when Kind == ListCovers or ListSearchCovers: one pool file number per row, 0 for none
	TrackID             string       // when Kind == ListTrackID or ListSearchTrackID: the one row, if not empty
	Lines               []LyricLine  // when Kind == ListLyrics
	// IndexCovers is for a player to hand the engine: the prepared cover of each
	// index row, nil for none, in the order of Index. The engine turns each into
	// IndexRow.Art; it is never encoded.
	IndexCovers [][]byte
	// CoversPending is for a player to hand the engine with IndexCovers: how
	// many of the rows' covers are wanted and still being fetched. It is never
	// encoded.
	CoversPending uint16
	// IndexKeys is the identity of each index row's cover, parallel to
	// IndexCovers, "" for none. It is never encoded.
	IndexKeys []string
	// SongCovers is the file and cell of each row, when Kind is ListSongCovers
	// or ListSearchSongCovers, or ListCovers or ListSearchCovers with Item
	// RowPlaces.
	SongCovers []SongCover
}

// CoverAnswer is what a player says to a covers request: the rows' prepared
// cover images, not yet turned into pool file numbers.
type CoverAnswer struct {
	Status  byte
	Rev     byte
	Offset  uint16
	Pending uint16   // rows in the range whose cover is still being fetched
	Covers  [][]byte // one entry per row answered; nil for none
	// Keys is parallel to Covers: the identity of each row's own picture, ""
	// for none. It is never encoded.
	Keys []string
}

// ClampU16 converts n to a uint16, sending anything above 65535 as 65535 and
// anything below 0 as 0.
func ClampU16(n int) uint16 {
	return uint16(max(0, min(n, 0xFFFF)))
}

// EncodeList serializes a MsgList body: kind, status, rev, item u16, offset
// u16, total u16, count, then the rows (one byte each for covers, two for
// covers with Item RowPlaces). Rows beyond
// MaxListRows (MaxCoverRows for covers) are dropped;
// a status other than ListOK sends no rows.
func EncodeList(l List) []byte {
	var index []IndexRow
	var tracks []QueueTrack
	var covers []byte
	var songCovers []SongCover
	var trackID string
	var lines []LyricLine
	if l.Status == ListOK {
		switch l.Kind {
		case ListLyrics:
			lines = l.Lines[:min(len(l.Lines), MaxLyricRows)]
		case ListTrackID, ListSearchTrackID:
			trackID = l.TrackID
		case ListIndex, ListSearch:
			index = l.Index[:min(len(l.Index), MaxListRows)]
		case ListCovers, ListSearchCovers:
			if l.Item == RowPlaces {
				songCovers = l.SongCovers[:min(len(l.SongCovers), MaxCoverRows)]
			} else {
				covers = l.Covers[:min(len(l.Covers), MaxCoverRows)]
			}
		case ListSongCovers, ListSearchSongCovers:
			songCovers = l.SongCovers[:min(len(l.SongCovers), MaxSongCoverRows)]
		default: // ListTracks, ListSearchTracks
			tracks = l.Tracks[:min(len(l.Tracks), MaxListRows)]
		}
	}
	b := []byte{l.Kind, l.Status, l.Rev}
	b = binary.BigEndian.AppendUint16(b, l.Item)
	b = binary.BigEndian.AppendUint16(b, l.Offset)
	b = binary.BigEndian.AppendUint16(b, l.Total)
	rows := len(index) + len(tracks) + len(covers) + len(songCovers) + len(lines)
	if trackID != "" {
		rows++
	}
	b = append(b, byte(rows))
	b = append(b, covers...)
	for _, c := range songCovers {
		b = append(b, c.File, c.Cell)
	}
	if trackID != "" {
		b = appendString(b, trackID, MaxTrackIDBytes)
	}
	for _, r := range index {
		b = append(b, r.Kind)
		b = appendString(b, r.Name, ListNameBytes)
		b = appendString(b, r.Sub, ListSubBytes)
		b = binary.BigEndian.AppendUint16(b, r.Count)
		b = append(b, r.Art)
	}
	for _, ln := range lines {
		b = binary.BigEndian.AppendUint32(b, ln.TimeMs)
		b = appendString(b, ln.Text, LyricLineBytes)
	}
	for _, t := range tracks {
		b = appendString(b, t.Title, QueueTitleBytes)
		b = appendString(b, t.Artist, QueueArtistBytes)
		b = binary.BigEndian.AppendUint32(b, t.DurationMs)
	}
	return b
}
