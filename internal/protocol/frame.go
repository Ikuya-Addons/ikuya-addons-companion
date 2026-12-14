// Package protocol is the wire format shared by both ends of the WoWify link.
// addon/WoWify/Link/Protocol.lua must stay byte-identical in behaviour; both
// run the vectors in testdata/golden.json.
//
// A frame is the bits of one generation, packed big-endian into bytes:
//
//	magic(2) type(1) seq(1) index(1) count(1) length(1) payload(length) crc8(1)
//
// The header is HeaderBytes (7, 56 bits) and fixed; a reader fetches it first,
// reads length, then fetches exactly length*8+8 more bits. The CRC covers every
// byte before it, header and payload. Chunk indices are 0-based and count is
// the total number of chunks (1..255). An empty payload is one frame with
// length 0.
//
// length is read before the CRC can be verified, so a corrupt length is only
// caught by the CRC check one step later and the frame is then discarded. A
// reader must not trust length for anything but sizing its next read.
package protocol

import (
	"errors"
	"fmt"
)

const (
	// HeaderBytes is magic + type + seq + index + count + length.
	HeaderBytes = 7
	// HeaderBits is HeaderBytes in bits.
	HeaderBits = HeaderBytes * 8
	// MaxChunkPayload is the payload bytes one frame can carry (length is a byte).
	MaxChunkPayload = 255
	// FrameBytes is the longest possible frame: header, full payload, CRC.
	FrameBytes = HeaderBytes + MaxChunkPayload + 1
	// BitsPerGeneration is the MAXIMUM a single generation may occupy, not a
	// fixed size: most frames are far shorter. Encode starts another generation
	// rather than exceed it.
	BitsPerGeneration = FrameBytes * 8
	// MaxChunks is what the one-byte chunk count can express.
	MaxChunks = 255

	Magic0 byte = 0x57 // 'W'
	Magic1 byte = 0x46 // 'F'
)

// Message types.
const (
	// MsgHello is addon to companion: 8 bytes, the addon's session nonce (u32
	// big-endian) then the session token it read from the sentinel (u32
	// big-endian; 0 means the addon read none).
	MsgHello   byte = 0x01
	MsgCommand byte = 0x02 // addon to companion: command id and arguments
	MsgState   byte = 0x03 // companion to addon: serialized player state
	// MsgRequest is addon to companion: "answer me in slot S" (u32 big-endian).
	MsgRequest byte = 0x04
	// MsgQueueRequest is addon to companion: "answer with the queue in slot
	// S", the payload the same as MsgRequest's.
	MsgQueueRequest byte = 0x05
	// MsgQueue is companion to addon: the upcoming tracks, see EncodeQueue.
	MsgQueue byte = 0x06
	// MsgListRequest is addon to companion: "answer with this library list
	// in slot S", see ParseListRequest.
	MsgListRequest byte = 0x07
	// MsgList is companion to addon: a page of the library, see EncodeList.
	MsgList byte = 0x08
)

// Frame is one encoded frame, at most FrameBytes long.
type Frame []byte

// CRC8 is CRC-8 with polynomial 0x07, init 0x00, no reflection, no final XOR.
func CRC8(b []byte) byte {
	var crc byte
	for _, x := range b {
		crc ^= x
		for range 8 {
			if crc&0x80 != 0 {
				crc = crc<<1 ^ 0x07
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// Encode splits payload into frames. It returns nil if the payload needs more
// than MaxChunks chunks.
func Encode(msgType byte, seq uint8, payload []byte) []Frame {
	n := (len(payload) + MaxChunkPayload - 1) / MaxChunkPayload
	if n == 0 {
		n = 1
	}
	if n > MaxChunks {
		return nil
	}
	frames := make([]Frame, n)
	for i := range frames {
		lo := i * MaxChunkPayload
		hi := min(lo+MaxChunkPayload, len(payload))
		f := make(Frame, 0, FrameBytes)
		f = append(f, Magic0, Magic1, msgType, seq, byte(i), byte(n), byte(hi-lo))
		if lo < hi {
			f = append(f, payload[lo:hi]...)
		}
		frames[i] = append(f, CRC8(f))
	}
	return frames
}

// Header is the fixed HeaderBytes prefix of a frame.
type Header struct {
	MsgType byte
	Seq     uint8
	Index   uint8
	Count   uint8
	// Length is the payload length the header claims. Untrusted until the
	// frame's CRC has been verified; use it only to size the next read.
	Length uint8
}

// DecodeHeader parses the first HeaderBytes of a frame. It checks magic and
// the chunk index/count, but cannot check the CRC.
func DecodeHeader(b []byte) (Header, error) {
	if len(b) < HeaderBytes {
		return Header{}, fmt.Errorf("protocol: header needs %d bytes, have %d", HeaderBytes, len(b))
	}
	if b[0] != Magic0 || b[1] != Magic1 {
		return Header{}, errors.New("protocol: bad magic")
	}
	h := Header{MsgType: b[2], Seq: b[3], Index: b[4], Count: b[5], Length: b[6]}
	if h.Count == 0 || h.Index >= h.Count {
		return Header{}, fmt.Errorf("protocol: chunk %d of %d", h.Index, h.Count)
	}
	return h, nil
}

// Chunk is one decoded frame.
type Chunk struct {
	Header
	Payload []byte
}

// DecodeFrame validates and unpacks a single frame: header, exact length, CRC.
func DecodeFrame(f Frame) (Chunk, error) {
	if len(f) < HeaderBytes+1 || len(f) > FrameBytes {
		return Chunk{}, fmt.Errorf("protocol: frame length %d outside %d..%d", len(f), HeaderBytes+1, FrameBytes)
	}
	h, err := DecodeHeader(f)
	if err != nil {
		return Chunk{}, err
	}
	if len(f) != HeaderBytes+int(h.Length)+1 {
		return Chunk{}, fmt.Errorf("protocol: frame is %d bytes but length says %d", len(f), h.Length)
	}
	if CRC8(f[:len(f)-1]) != f[len(f)-1] {
		return Chunk{}, errors.New("protocol: bad crc")
	}
	return Chunk{Header: h, Payload: append([]byte(nil), f[HeaderBytes:len(f)-1]...)}, nil
}

// Decode reassembles a complete message. The frames must be every chunk, in
// order, with one type and sequence; anything else is rejected.
func Decode(frames []Frame) (msgType byte, seq uint8, payload []byte, err error) {
	if len(frames) == 0 {
		return 0, 0, nil, errors.New("protocol: no frames")
	}
	var out []byte
	var first Chunk
	for i, f := range frames {
		c, err := DecodeFrame(f)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("frame %d: %w", i, err)
		}
		if i == 0 {
			first = c
			if int(c.Count) != len(frames) {
				return 0, 0, nil, fmt.Errorf("protocol: have %d frames, message has %d", len(frames), c.Count)
			}
		}
		if c.MsgType != first.MsgType || c.Seq != first.Seq || c.Count != first.Count {
			return 0, 0, nil, fmt.Errorf("protocol: frame %d belongs to a different message", i)
		}
		if int(c.Index) != i {
			return 0, 0, nil, fmt.Errorf("protocol: frame %d carries chunk %d", i, c.Index)
		}
		out = append(out, c.Payload...)
	}
	return first.MsgType, first.Seq, out, nil
}
