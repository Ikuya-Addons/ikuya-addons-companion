package protocol

import (
	"encoding/binary"
	"fmt"
)

// Library list messages. Mirrored by Protocol.* in addon/WoWify/Link/Protocol.lua.
const (
	// ListIndex asks for / carries the library index; ListTracks the songs of
	// one library row.
	ListIndex  byte = 0
	ListTracks byte = 1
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
)

const (
	// MaxListRows is the most rows one MsgList carries.
	MaxListRows = 10
	// ListNameBytes and ListSubBytes are the clip limits, in bytes, for an
	// index row's text.
	ListNameBytes = 40
	ListSubBytes  = 24
	// PlayFromTop as a CmdPlayList track means "start the list at its top".
	PlayFromTop uint16 = 0xFFFF

	listRequestBytes = 10
)

// ListRequest is a decoded MsgListRequest.
type ListRequest struct {
	Kind, Rev    byte
	Item, Offset uint16
}

// ParseListRequest reads the 10-byte MsgListRequest payload:
// slot u32 | kind u8 | rev u8 | item u16 | offset u16, big-endian.
func ParseListRequest(payload []byte) (slot uint32, req ListRequest, err error) {
	if len(payload) != listRequestBytes {
		return 0, ListRequest{}, fmt.Errorf("list request: %d bytes, want %d", len(payload), listRequestBytes)
	}
	if payload[4] > ListTracks {
		return 0, ListRequest{}, fmt.Errorf("list request: kind %d out of range", payload[4])
	}
	return binary.BigEndian.Uint32(payload), ListRequest{
		Kind:   payload[4],
		Rev:    payload[5],
		Item:   binary.BigEndian.Uint16(payload[6:]),
		Offset: binary.BigEndian.Uint16(payload[8:]),
	}, nil
}

// IndexRow is one row of the library index.
type IndexRow struct {
	Kind  byte
	Name  string
	Sub   string
	Count uint16
}

// List is a MsgList body.
type List struct {
	Kind, Status, Rev   byte
	Item, Offset, Total uint16
	Index               []IndexRow   // when Kind == ListIndex
	Tracks              []QueueTrack // when Kind == ListTracks
}

// ClampU16 converts n to a uint16, sending anything above 65535 as 65535 and
// anything below 0 as 0.
func ClampU16(n int) uint16 {
	return uint16(max(0, min(n, 0xFFFF)))
}

// EncodeList serializes a MsgList body: kind, status, rev, item u16, offset
// u16, total u16, count, then the rows. Rows beyond MaxListRows are dropped;
// a status other than ListOK sends no rows.
func EncodeList(l List) []byte {
	var index []IndexRow
	var tracks []QueueTrack
	if l.Status == ListOK {
		if l.Kind == ListIndex {
			index = l.Index[:min(len(l.Index), MaxListRows)]
		} else {
			tracks = l.Tracks[:min(len(l.Tracks), MaxListRows)]
		}
	}
	b := []byte{l.Kind, l.Status, l.Rev}
	b = binary.BigEndian.AppendUint16(b, l.Item)
	b = binary.BigEndian.AppendUint16(b, l.Offset)
	b = binary.BigEndian.AppendUint16(b, l.Total)
	b = append(b, byte(len(index)+len(tracks)))
	for _, r := range index {
		b = append(b, r.Kind)
		b = appendString(b, r.Name, ListNameBytes)
		b = appendString(b, r.Sub, ListSubBytes)
		b = binary.BigEndian.AppendUint16(b, r.Count)
	}
	for _, t := range tracks {
		b = appendString(b, t.Title, QueueTitleBytes)
		b = appendString(b, t.Artist, QueueArtistBytes)
		b = binary.BigEndian.AppendUint32(b, t.DurationMs)
	}
	return b
}
