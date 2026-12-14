package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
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
)

// Command is a decoded MsgCommand payload. Arg is zero for commands without
// one. Rev, Item and Track are set only for CmdPlayList.
type Command struct {
	ID    byte
	Arg   uint32
	Rev   byte
	Item  uint16
	Track uint16
}

// ParseCommand decodes a MsgCommand payload. Layouts: play/pause/next/prev are
// [id]; seek is [id, ms u32 BE]; shuffle and like are [id, 0|1]; repeat is [id, 0|1|2];
// play-list is [id, rev u8, item u16 BE, track u16 BE].
// Unknown ids, wrong lengths and out-of-range arguments are errors.
func ParseCommand(payload []byte) (Command, error) {
	if len(payload) == 0 {
		return Command{}, errors.New("command: empty payload")
	}
	id, body := payload[0], payload[1:]
	want := 0
	switch id {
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

// EncodeCommand is ParseCommand's inverse, for tests and tools. Arguments the
// command does not carry are ignored.
func EncodeCommand(c Command) []byte {
	switch c.ID {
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
