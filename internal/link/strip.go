package link

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image/color"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// The uplink: the addon draws StripCells coloured squares, each one RGB byte
// triple (byte i is channel i%3 of cell i/3, per golden.json "strip"). The
// frame inside is a normal protocol frame, zero-padded to StripBytes.
const (
	StripCells = 24
	StripBytes = StripCells * 3
)

// idleNoise is how far from zero a channel may read and still count as the
// idle (black) strip. Safe because every data frame starts with magic 0x57.
// It is deliberately NOT applied to data: the encoder uses all 256 levels per
// channel, so there is no redundancy to snap noise onto, and "correcting" a
// channel would turn capture noise into silent corruption. A noisy data
// channel instead fails the CRC and the frame is dropped.
const idleNoise = 2

// ErrIdle means the strip is blank: nothing is being said. Distinct from a
// decode error, which means something arrived broken.
var ErrIdle = errors.New("link: strip idle")

func stripBytes(px []color.RGBA) []byte {
	b := make([]byte, 0, StripBytes)
	for _, c := range px {
		b = append(b, c.R, c.G, c.B)
	}
	return b
}

// StripMessage is one decoded strip frame, with the frame's seq the addon stamped.
type StripMessage struct {
	Type    byte
	Seq     uint8
	Payload []byte
}

// DecodeStripMessage decodes one captured strip into a single-chunk message.
// It keeps the frame's seq, which a command handler needs to tell a repeat
// from a new command.
func DecodeStripMessage(pixels []color.RGBA) (StripMessage, error) {
	if len(pixels) != StripCells {
		return StripMessage{}, fmt.Errorf("link: strip has %d cells, want %d", len(pixels), StripCells)
	}
	// An idle strip, nearly all of the time, is told apart before any bytes
	// are built, so the common case allocates nothing.
	idle := true
	for _, c := range pixels {
		if c.R > idleNoise || c.G > idleNoise || c.B > idleNoise {
			idle = false
			break
		}
	}
	if idle {
		return StripMessage{}, ErrIdle
	}
	b := stripBytes(pixels)
	h, err := protocol.DecodeHeader(b)
	if err != nil {
		return StripMessage{}, err
	}
	// The frame is shorter than the strip and the rest is zero padding;
	// DecodeFrame demands the exact length, so trim before it sees the CRC.
	n := protocol.HeaderBytes + int(h.Length) + 1
	if n > len(b) {
		return StripMessage{}, fmt.Errorf("link: length %d does not fit the %d-byte strip", h.Length, StripBytes)
	}
	c, err := protocol.DecodeFrame(b[:n])
	if err != nil {
		return StripMessage{}, err
	}
	if c.Count != 1 {
		return StripMessage{}, fmt.Errorf("link: strip carries one chunk, header says chunk %d of %d", c.Index, c.Count)
	}
	return StripMessage{Type: c.MsgType, Seq: c.Seq, Payload: c.Payload}, nil
}

// ParseHello reads a MsgHello payload: exactly 8 bytes, the addon's session
// nonce then the session token it read from the sentinel (both uint32
// big-endian; token 0 means the addon read none).
func ParseHello(payload []byte) (nonce, token uint32, err error) {
	if len(payload) != 8 {
		return 0, 0, fmt.Errorf("link: hello payload is %d bytes, want 8", len(payload))
	}
	return binary.BigEndian.Uint32(payload), binary.BigEndian.Uint32(payload[4:]), nil
}

// ParseRequest reads a MsgRequest payload: the slot the addon wants answered
// in, uint32 big-endian, then optionally one flags byte. noHold is the
// protocol.RequestNoHold bit; any other bit of the flags is an error.
func ParseRequest(payload []byte) (slot uint32, noHold bool, err error) {
	if len(payload) != 4 && len(payload) != 5 {
		return 0, false, fmt.Errorf("link: request payload is %d bytes, want 4 or 5", len(payload))
	}
	if len(payload) == 5 {
		flags := payload[4]
		if flags&^protocol.RequestNoHold != 0 {
			return 0, false, fmt.Errorf("link: request flags %#02x not understood", flags)
		}
		noHold = flags&protocol.RequestNoHold != 0
	}
	return binary.BigEndian.Uint32(payload), noHold, nil
}
