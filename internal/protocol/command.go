package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf8"
)

// Command ids: the first byte of a MsgCommand payload. Mirrored by
// Protocol.CMD_* in addon/WoWify/Link/Protocol.lua.
const (
	CmdPlay    byte = 0x01
	CmdPause   byte = 0x02
	CmdNext    byte = 0x03
	CmdPrev    byte = 0x04
	CmdSeek    byte = 0x05 // arg: position in ms, u32 big-endian
	CmdShuffle byte = 0x06 // arg: 0 off, 1 on
	CmdRepeat  byte = 0x07 // arg: 0 off, 1 all, 2 one
	CmdLike    byte = 0x08 // arg: 0 unlike, 1 like
	// CmdPlayList starts a library list or one of its songs: rev u8, item u16
	// (library row, 0-based), track u16 (0xFFFF, PlayFromTop, = from the top).
	CmdPlayList byte = 0x09
	// CmdPlayTrack starts a track by Spotify id at a position: trackId str,
	// positionMs u32 (the same field CmdSeek uses is Arg; this one is PositionMs).
	CmdPlayTrack byte = 0x0A
	// CmdQueueTrack adds a track by Spotify id to the queue: trackId str.
	CmdQueueTrack byte = 0x0B
	// CmdVolume sets the player's volume: level u8, 0..100 (carried in Arg).
	CmdVolume byte = 0x0C
	// CmdQueueEdit edits the upcoming-track list: op u8, queueRev u8, index u8,
	// to u8 (QueueOp, QueueRev, Index and To). Index and To are 0-based
	// positions below MaxQueueTracks.
	CmdQueueEdit byte = 0x0D
	// CmdSearch drives the search: op u8, item u16 BE, text str (SearchOp, Item,
	// Text).
	CmdSearch byte = 0x0E
	// CmdSearchPlay starts or queues a search result: searchRev u8, item u16 BE
	// (a row of the result set), track u16 BE (PlayFromTop, or a song of the
	// opened row), action u8 (SearchRev, Item, Track, Action).
	CmdSearchPlay byte = 0x0F
)

// The search operations. Query takes item 0 and the text (empty text clears the
// results); Artist opens the artist at row Item of the current set and takes
// no text; Back takes neither. Suggest has the wire shape of Query (item 0, then
// the text) but the text is required: an empty Suggest is refused, clearing the
// results stays Query's job. It asks for at most 12 rows in Spotify's best-match
// order, kinds mixed, to fill a dropdown under a search box; it opens a new
// result set under a new revision and replaces the current one, like a Query.
const (
	SearchOpQuery   byte = 1
	SearchOpArtist  byte = 2
	SearchOpBack    byte = 3
	SearchOpSuggest byte = 4
)

// The search-play actions: start the result now, or add it to the queue.
const (
	SearchActPlay  byte = 1
	SearchActQueue byte = 2
)

// MaxSearchBytes is the longest query text, in bytes. The longest search
// command (1 id + 1 op + 2 item + 2 length + text) must fit one uplink frame of
// the pixel strip, which carries 64 payload bytes (72 minus the 7-byte header
// and the CRC): 6 + 58 = 64.
const MaxSearchBytes = 58

// The queue-edit operations. Remove and Jump act on Index (To is 0); Move takes
// the song at Index to position To (Play next is a move to 0); Clear takes
// neither (both 0).
const (
	QueueOpRemove byte = 1
	QueueOpJump   byte = 2
	QueueOpMove   byte = 3
	QueueOpClear  byte = 4
)

// MaxVolume is the loudest level CmdVolume carries.
const MaxVolume = 100

// MaxTrackIDBytes is the length of a Spotify track id: exactly this many
// ASCII letters or digits.
const MaxTrackIDBytes = 22

// ValidTrackID reports whether s is a well-formed track id.
func ValidTrackID(s string) bool {
	if len(s) != MaxTrackIDBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// parseTrackID reads a str field holding a track id from the front of body and
// returns it with the bytes after it.
func parseTrackID(body []byte) (string, []byte, error) {
	if len(body) < 2 {
		return "", nil, errors.New("command: truncated track id")
	}
	n := int(body[0])<<8 | int(body[1])
	if n != MaxTrackIDBytes || len(body) < 2+n {
		return "", nil, fmt.Errorf("command: track id of %d bytes", n)
	}
	id := string(body[2 : 2+n])
	if !ValidTrackID(id) {
		return "", nil, errors.New("command: bad track id")
	}
	return id, body[2+n:], nil
}

// Command is a decoded MsgCommand payload. Arg is zero for commands without
// one. Rev, Item and Track are set only for CmdPlayList; TrackID only for
// CmdPlayTrack and CmdQueueTrack, PositionMs only for CmdPlayTrack. Arg is the
// level of CmdVolume; QueueOp, QueueRev, Index and To are set only for
// CmdQueueEdit. SearchOp, Item and Text are set only for CmdSearch; SearchRev,
// Item, Track and Action only for CmdSearchPlay.
type Command struct {
	ID         byte
	Arg        uint32
	Rev        byte
	Item       uint16
	Track      uint16
	TrackID    string
	PositionMs uint32
	QueueOp    byte
	QueueRev   byte
	Index      byte
	To         byte
	SearchOp   byte
	Text       string
	SearchRev  byte
	Action     byte
}

// ParseCommand decodes a MsgCommand payload. Layouts: play/pause/next/prev are
// [id]; seek is [id, ms u32 BE]; shuffle and like are [id, 0|1]; repeat is [id, 0|1|2];
// play-list is [id, rev u8, item u16 BE, track u16 BE]; play-track is [id,
// trackId str, ms u32 BE]; queue-track is [id, trackId str], str being a u16 BE
// length and the bytes; volume is [id, level u8 0..100]; queue-edit is [id, op
// u8, queueRev u8, index u8, to u8]; search is [id, op u8, item u16 BE, text
// str] and search-play [id, searchRev u8, item u16 BE, track u16 BE, action u8].
// Unknown ids, wrong lengths and out-of-range arguments are errors.
func ParseCommand(payload []byte) (Command, error) {
	if len(payload) == 0 {
		return Command{}, errors.New("command: empty payload")
	}
	id, body := payload[0], payload[1:]
	if id == CmdPlayTrack || id == CmdQueueTrack {
		track, rest, err := parseTrackID(body)
		if err != nil {
			return Command{}, err
		}
		c := Command{ID: id, TrackID: track}
		switch {
		case id == CmdQueueTrack && len(rest) == 0:
		case id == CmdPlayTrack && len(rest) == 4:
			c.PositionMs = binary.BigEndian.Uint32(rest)
		default:
			return Command{}, fmt.Errorf("command 0x%02x: %d bytes after the track id", id, len(rest))
		}
		return c, nil
	}
	if id == CmdSearch {
		return parseSearch(body)
	}
	want := 0
	switch id {
	case CmdSearchPlay:
		want = 6
	case CmdVolume:
		want = 1
	case CmdQueueEdit:
		want = 4
	case CmdPlay, CmdPause, CmdNext, CmdPrev:
	case CmdSeek:
		want = 4
	case CmdShuffle, CmdRepeat, CmdLike:
		want = 1
	case CmdPlayList:
		want = 5
	default:
		return Command{}, fmt.Errorf("command: unknown id 0x%02x", id)
	}
	if len(body) != want {
		return Command{}, fmt.Errorf("command 0x%02x: %d argument bytes, want %d", id, len(body), want)
	}
	c := Command{ID: id}
	switch id {
	case CmdSearchPlay:
		c.SearchRev = body[0]
		c.Item = binary.BigEndian.Uint16(body[1:])
		c.Track = binary.BigEndian.Uint16(body[3:])
		c.Action = body[5]
		if c.SearchRev == 0 {
			return Command{}, errors.New("command search play: revision 0")
		}
		if c.Action != SearchActPlay && c.Action != SearchActQueue {
			return Command{}, fmt.Errorf("command search play: unknown action %d", c.Action)
		}
	case CmdVolume:
		if body[0] > MaxVolume {
			return Command{}, fmt.Errorf("command volume: level %d out of range", body[0])
		}
		c.Arg = uint32(body[0])
	case CmdQueueEdit:
		c.QueueOp, c.QueueRev, c.Index, c.To = body[0], body[1], body[2], body[3]
		if err := validQueueEdit(c); err != nil {
			return Command{}, err
		}
	case CmdPlayList:
		c.Rev = body[0]
		c.Item = binary.BigEndian.Uint16(body[1:])
		c.Track = binary.BigEndian.Uint16(body[3:])
	case CmdSeek:
		c.Arg = binary.BigEndian.Uint32(body)
	case CmdShuffle:
		if body[0] > 1 {
			return Command{}, fmt.Errorf("command shuffle: argument %d out of range", body[0])
		}
		c.Arg = uint32(body[0])
	case CmdLike:
		if body[0] > 1 {
			return Command{}, fmt.Errorf("command like: argument %d out of range", body[0])
		}
		c.Arg = uint32(body[0])
	case CmdRepeat:
		if body[0] > 2 {
			return Command{}, fmt.Errorf("command repeat: argument %d out of range", body[0])
		}
		c.Arg = uint32(body[0])
	}
	return c, nil
}

// parseSearch decodes the body of a CmdSearch: op u8, item u16 BE, text str.
func parseSearch(body []byte) (Command, error) {
	if len(body) < 5 {
		return Command{}, fmt.Errorf("command search: %d bytes after the id, want at least 5", len(body))
	}
	c := Command{ID: CmdSearch, SearchOp: body[0], Item: binary.BigEndian.Uint16(body[1:])}
	n := int(body[3])<<8 | int(body[4])
	if n > MaxSearchBytes || len(body) != 5+n {
		return Command{}, fmt.Errorf("command search: text of %d bytes, %d present, at most %d", n, len(body)-5, MaxSearchBytes)
	}
	c.Text = string(body[5:])
	if !utf8.ValidString(c.Text) {
		return Command{}, errors.New("command search: text is not UTF-8")
	}
	for i := 0; i < len(c.Text); i++ {
		if ch := c.Text[i]; ch < 0x20 || ch == 0x7F {
			return Command{}, errors.New("command search: control character in the text")
		}
	}
	switch c.SearchOp {
	case SearchOpQuery:
		if c.Item != 0 {
			return Command{}, fmt.Errorf("command search: query takes item 0, not %d", c.Item)
		}
	case SearchOpSuggest:
		if c.Item != 0 {
			return Command{}, fmt.Errorf("command search: suggest takes item 0, not %d", c.Item)
		}
		if c.Text == "" {
			return Command{}, errors.New("command search: suggest needs text")
		}
	case SearchOpArtist:
		if c.Text != "" {
			return Command{}, errors.New("command search: artist takes no text")
		}
	case SearchOpBack:
		if c.Text != "" || c.Item != 0 {
			return Command{}, errors.New("command search: back takes no item and no text")
		}
	default:
		return Command{}, fmt.Errorf("command search: unknown op %d", c.SearchOp)
	}
	return c, nil
}

// validQueueEdit checks the operation and positions of a CmdQueueEdit.
func validQueueEdit(c Command) error {
	if c.Index >= MaxQueueTracks || c.To >= MaxQueueTracks {
		return fmt.Errorf("command queue edit: position %d or %d out of range", c.Index, c.To)
	}
	switch c.QueueOp {
	case QueueOpRemove, QueueOpJump:
		if c.To != 0 {
			return fmt.Errorf("command queue edit: op %d takes no destination", c.QueueOp)
		}
	case QueueOpMove:
		if c.Index == c.To {
			return errors.New("command queue edit: move to the same position")
		}
	case QueueOpClear:
		if c.Index != 0 || c.To != 0 {
			return errors.New("command queue edit: clear takes no positions")
		}
	default:
		return fmt.Errorf("command queue edit: unknown op %d", c.QueueOp)
	}
	return nil
}

// EncodeCommand is ParseCommand's inverse, for tests and tools. Arguments the
// command does not carry are ignored.
func EncodeCommand(c Command) []byte {
	switch c.ID {
	case CmdSearch:
		b := binary.BigEndian.AppendUint16([]byte{c.ID, c.SearchOp}, c.Item)
		return appendString(b, c.Text, MaxSearchBytes)
	case CmdSearchPlay:
		b := binary.BigEndian.AppendUint16([]byte{c.ID, c.SearchRev}, c.Item)
		b = binary.BigEndian.AppendUint16(b, c.Track)
		return append(b, c.Action)
	case CmdQueueEdit:
		return []byte{c.ID, c.QueueOp, c.QueueRev, c.Index, c.To}
	case CmdVolume:
		return []byte{c.ID, byte(c.Arg)}
	case CmdPlayTrack, CmdQueueTrack:
		b := appendString([]byte{c.ID}, c.TrackID, MaxTrackIDBytes)
		if c.ID == CmdPlayTrack {
			b = binary.BigEndian.AppendUint32(b, c.PositionMs)
		}
		return b
	case CmdPlayList:
		b := binary.BigEndian.AppendUint16([]byte{c.ID, c.Rev}, c.Item)
		return binary.BigEndian.AppendUint16(b, c.Track)
	case CmdSeek:
		return binary.BigEndian.AppendUint32([]byte{c.ID}, c.Arg)
	case CmdShuffle, CmdRepeat, CmdLike:
		return []byte{c.ID, byte(c.Arg)}
	}
	return []byte{c.ID}
}
