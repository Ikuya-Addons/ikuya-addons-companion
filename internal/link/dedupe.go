package link

import "time"

// DedupeWindow is how long a (nonce, seq) is remembered after it was last
// SEEN on the strip. The addon shows a command up to six times, with other
// frames between, so consecutive sightings are a few seconds apart at most;
// seq wraps at 256, so entries that stop being seen must eventually go.
const DedupeWindow = 10 * time.Second

// Deduper drops repeated commands. The addon repeats a command until it sees
// the state change it caused, because a strip frame can be missed; every
// repeat carries the same frame seq, and the capture sees the same frame many
// times anyway. Without this one click would skip two tracks.
//
// The key is (nonce, seq): the addon's seq restarts from 0 on every reload, and
// a reload also draws a new nonce, so a fresh session's first command is never
// mistaken for a repeat of the previous session's last one.
//
// It remembers a recent set rather than the last command: the addon re-queues a
// repeated command at the BACK of its strip queue, so the capture can see
// A, B, A and the second A must still be dropped.
type Deduper struct {
	nonce uint32
	seen  map[uint8]time.Time // seq -> when last seen, accepted or not
}

// Accept reports whether the command identified by (nonce, seq) is new. It is
// true once per (nonce, seq): every sighting, accepted or rejected, refreshes
// the entry, so a frame that stays on the strip (or is re-shown within
// DedupeWindow of its last sighting) is never acted on twice. An entry is
// forgotten only when it has not been seen for more than DedupeWindow. A
// different nonce clears the set. The caller acts on a command only when this
// returns true.
func (d *Deduper) Accept(nonce uint32, seq uint8, now time.Time) bool {
	if d.seen == nil || d.nonce != nonce {
		d.nonce = nonce
		d.seen = make(map[uint8]time.Time)
	}
	for s, last := range d.seen {
		if now.Sub(last) > DedupeWindow {
			delete(d.seen, s)
		}
	}
	_, dup := d.seen[seq]
	d.seen[seq] = now
	return !dup
}
