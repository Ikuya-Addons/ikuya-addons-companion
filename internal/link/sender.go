package link

import (
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// PositionToleranceMs is how far the addon's extrapolated position may drift
// from the real one before a full state is worth sending. The bar is read at
// seconds resolution, and position only drifts by clock-rate error between two
// real readings, so 1.5 s is invisible on screen but still catches a seek.
const PositionToleranceMs = 1500

// Sender answers the addon's requests, sending full state only when the addon's
// own extrapolation would be wrong. The addon holds position plus the instant it
// received it and advances the bar locally while playing, so a track that simply
// plays along needs no payload: a no-change answer is a slot of just the 8 byte
// prefix, so the addon reads ~8 bytes where a full state is one slot of ~117.
// Either way an answer costs the addon exactly one slot.
//
// On clocks: the rule "slots are a counter, never a clock" bars
// comparing absolute timestamps across the WoW and machine clocks (they differ
// by ~15 s, not constantly). Answer does not do that. It compares this
// machine's own time.Now() readings against each other, an elapsed interval on
// one clock that a skew against WoW's clock cannot touch. Slot numbers
// still come only from the addon's request, never from any clock.
type Sender struct {
	w      *Writer
	have   bool
	last   protocol.State // the last state sent in full
	lastAt time.Time      // the caller's now when it was sent
}

// NewSender returns a Sender that writes through w.
func NewSender(w *Writer) *Sender { return &Sender{w: w} }

// Answer answers slot with the current state st, observed at now. It
// sends the full state when nothing was sent yet, when any field other than
// PositionMs changed, or when the addon's extrapolated position is more than
// PositionToleranceMs off; otherwise it sends a no-change answer.
func (s *Sender) Answer(slot uint32, st protocol.State, now time.Time) (sentFull bool, err error) {
	if !s.needsFull(st, now) {
		return false, s.w.SendNoChange(slot)
	}
	if err := s.w.Send(slot, protocol.MsgState, protocol.EncodeState(st)); err != nil {
		return false, err
	}
	s.have, s.last, s.lastAt = true, st, now
	return true, nil
}

// Forget makes the next Answer a full state, whatever the state is. The engine
// calls it when the addon's picture of the player can no longer be assumed to
// match the last full state this Sender sent: a command was refused or changed
// nothing (the addon holds an optimistic value), or an answer arrived too late
// to be read.
func (s *Sender) Forget() { s.have = false }

func (s *Sender) needsFull(st protocol.State, now time.Time) bool {
	if !s.have {
		return true
	}
	a, b := s.last, st
	a.PositionMs, b.PositionMs = 0, 0
	if a != b {
		return true
	}
	believed := int64(s.last.PositionMs)
	if s.last.Playing {
		believed += now.Sub(s.lastAt).Milliseconds()
	}
	if believed > int64(s.last.DurationMs) { // the addon clamps to the duration too
		believed = int64(s.last.DurationMs)
	}
	drift := int64(st.PositionMs) - believed
	if drift < 0 {
		drift = -drift
	}
	return drift > PositionToleranceMs
}
