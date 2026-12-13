package protocol

// Slot channel constants and body layout; see
// docs/superpowers/specs/2026-12-12-wowify-slot-channel-design.md. Mirrored by
// golden.json "slots" and addon/WoWify/Link/Protocol.lua.
const (
	// PoolSize is the number of slot files, s00001.ttf .. s16384.ttf.
	PoolSize = 16384
	// SlotPrefixBytes is kind(1) slot(2) nonce(4) crc8(1).
	SlotPrefixBytes = 8

	SlotKindFrame    byte = 0x01 // a protocol frame follows the prefix
	SlotKindNoChange byte = 0x02 // the addon's own extrapolation still stands
	SlotKindSession  byte = 0x03 // the sentinel file: nonce field holds the token
)

// SlotBody builds the data bytes of a slot: kind, slot (big-endian u16), nonce
// (big-endian u32), CRC-8 of those seven bytes, then frame (may be nil).
func SlotBody(kind byte, slot uint16, nonce uint32, frame []byte) []byte {
	b := make([]byte, 0, SlotPrefixBytes+len(frame))
	b = append(b, kind, byte(slot>>8), byte(slot), byte(nonce>>24), byte(nonce>>16), byte(nonce>>8), byte(nonce))
	b = append(b, CRC8(b))
	return append(b, frame...)
}
