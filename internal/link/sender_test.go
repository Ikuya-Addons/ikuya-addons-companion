package link

import (
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

var s0 = time.Unix(1_800_000_000, 0)

func playing() protocol.State {
	return protocol.State{Playing: true, Title: "A", Artist: "B", DurationMs: 200000, PositionMs: 10000, Volume: 50, Source: "t"}
}

// kindOf reads slot n's kind byte; 0 if the slot is still empty.
func kindOf(t *testing.T, dir string, n uint32) byte {
	t.Helper()
	b := slotData(t, dir, SlotName(n))
	if len(b) == 0 {
		return 0
	}
	return b[0]
}

func TestSenderFirstAnswerIsFull(t *testing.T) {
	w, _, dir := newTest(t)
	s := NewSender(w)
	full, err := s.Answer(1, playing(), s0)
	if err != nil || !full {
		t.Fatalf("full=%v err=%v", full, err)
	}
	if k := kindOf(t, dir, 1); k != protocol.SlotKindFrame {
		t.Fatalf("kind %d, want a frame", k)
	}
}

func TestSenderUnchangedAndPlayingAnswersNil(t *testing.T) {
	w, _, dir := newTest(t)
	s := NewSender(w)
	st := playing()
	s.Answer(1, st, s0)
	st.PositionMs += 5000 // exactly what the addon extrapolates over 5 s
	full, err := s.Answer(2, st, s0.Add(5*time.Second))
	if err != nil || full {
		t.Fatalf("full=%v err=%v", full, err)
	}
	if k := kindOf(t, dir, 2); k != protocol.SlotKindNoChange {
		t.Fatalf("kind %d, want no-change", k)
	}
	if b := slotData(t, dir, SlotName(2)); len(b) != protocol.SlotPrefixBytes {
		t.Fatalf("no-change slot carries %d bytes, want just the prefix", len(b))
	}
}

func TestSenderFullOnFieldChangeSeekPauseAndDrift(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*protocol.State)
	}{
		{"title", func(s *protocol.State) { s.Title = "Z"; s.PositionMs += 3000 }},
		{"seek forward", func(s *protocol.State) { s.PositionMs += 60000 }},
		{"seek back", func(s *protocol.State) { s.PositionMs = 1000 }},
		{"pause", func(s *protocol.State) { s.Playing = false; s.PositionMs += 3000 }},
		{"just past tolerance", func(s *protocol.State) { s.PositionMs += 3000 + PositionToleranceMs + 1 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, _, dir := newTest(t)
			s := NewSender(w)
			st := playing()
			s.Answer(1, st, s0)
			c.mutate(&st)
			full, err := s.Answer(2, st, s0.Add(3*time.Second))
			if err != nil || !full {
				t.Fatalf("full=%v err=%v", full, err)
			}
			if k := kindOf(t, dir, 2); k != protocol.SlotKindFrame {
				t.Errorf("slot 2 kind %d, want a frame", k)
			}
		})
	}
}

func TestSenderWithinToleranceIsNil(t *testing.T) {
	w, _, _ := newTest(t)
	s := NewSender(w)
	st := playing()
	s.Answer(1, st, s0)
	st.PositionMs += 3000 + PositionToleranceMs
	if full, _ := s.Answer(2, st, s0.Add(3*time.Second)); full {
		t.Fatal("drift exactly at tolerance must not trigger a full send")
	}
}

func TestSenderPausedExpectsFrozenPosition(t *testing.T) {
	w, _, _ := newTest(t)
	s := NewSender(w)
	st := playing()
	st.Playing = false
	s.Answer(1, st, s0)
	if full, _ := s.Answer(2, st, s0.Add(time.Minute)); full {
		t.Fatal("paused and unchanged must be a no-change answer")
	}
	st.PositionMs += 5000
	if full, _ := s.Answer(3, st, s0.Add(time.Minute)); !full {
		t.Fatal("a moved position while paused must be sent")
	}
}

func TestSenderClampsPredictionToDuration(t *testing.T) {
	w, _, _ := newTest(t)
	s := NewSender(w)
	st := playing()
	st.PositionMs = st.DurationMs - 1000
	s.Answer(1, st, s0)
	st.PositionMs = st.DurationMs // sitting at the end a minute later
	if full, _ := s.Answer(2, st, s0.Add(time.Minute)); full {
		t.Fatal("a track at its end looked like permanent drift")
	}
}

// The anchor a no-change answer is measured against must stay the LAST FULL
// SEND, never the last answer. The addon is extrapolating from the position it
// was last told, so that is the only value a drift check may compare against.
//
// This needs drift to actually accumulate to be a test at all: with the real
// position advancing in lockstep with wall time both implementations predict
// the same number, and a Sender that re-anchors on every nil answer passes.
// Here the track gains 3 s per 2 s of wall time, so each step is inside
// tolerance on its own while the error against gen 1 keeps growing. The real
// Sender corrects on the second step; a re-anchoring one never corrects at all
// and the addon's bar stays silently wrong for the rest of the track.
func TestSenderDriftIsMeasuredFromTheLastFullSend(t *testing.T) {
	w, _, _ := newTest(t)
	s := NewSender(w)
	st := playing()
	s.Answer(1, st, s0) // full: the anchor
	st.PositionMs += 3000
	// Believed P+2000, actual P+3000: 1 s of drift, inside the 1.5 s tolerance.
	if full, _ := s.Answer(2, st, s0.Add(2*time.Second)); full {
		t.Fatal("drift inside the tolerance must answer with a no-change marker")
	}
	st.PositionMs += 3000
	// Still P+4000 believed against P+6000 actual, because gen 2 moved nothing:
	// 2 s of drift, past the tolerance.
	if full, _ := s.Answer(3, st, s0.Add(4*time.Second)); !full {
		t.Fatal("drift measured from the last full send must exceed the tolerance here; " +
			"a Sender that re-anchored on gen 2 would see only 1 s and never correct")
	}
}

func TestSenderForgetMakesTheNextAnswerFull(t *testing.T) {
	w, _, dir := newTest(t)
	s := NewSender(w)
	st := playing()
	s.Answer(1, st, s0)
	if full, _ := s.Answer(2, st, s0); full {
		t.Fatal("precondition: an unchanged state is a no-change answer")
	}
	s.Forget()
	full, err := s.Answer(3, st, s0)
	if err != nil || !full {
		t.Fatalf("after Forget: full=%v err=%v", full, err)
	}
	if k := kindOf(t, dir, 3); k != protocol.SlotKindFrame {
		t.Fatalf("slot 3 kind %d, want a frame", k)
	}
	if full, _ := s.Answer(4, st, s0); full {
		t.Fatal("only one full answer per Forget")
	}
}

func TestSenderRefusesSlotsOutsideThePool(t *testing.T) {
	w, _, dir := newTest(t)
	s := NewSender(w)
	st := playing()
	if full, err := s.Answer(0, st, s0); err == nil || full {
		t.Fatal("expected refusal for slot 0")
	}
	if _, err := s.Answer(protocol.PoolSize+1, st, s0); err == nil {
		t.Fatal("expected refusal past the pool")
	}
	if len(names(t, dir)) != 0 {
		t.Fatal("refused answers wrote files")
	}
	// A refused first answer must not count as sent: the next one is still full.
	if full, err := s.Answer(1, st, s0); err != nil || !full {
		t.Fatalf("full=%v err=%v", full, err)
	}
}
