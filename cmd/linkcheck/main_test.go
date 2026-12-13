package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/link"
	"github.com/wowify/wowify/companion/internal/protocol"
)

var t0 = time.Unix(1_800_000_000, 0)

func TestStubFreezesWhilePausedAndDoesNotJumpOnResume(t *testing.T) {
	s := newStub(t0)
	s.advance(t0.Add(10 * time.Second))
	s.paused = true
	s.advance(t0.Add(10 * time.Second))
	frozen := s.pos
	s.advance(t0.Add(70 * time.Second)) // a minute paused
	if s.pos != frozen {
		t.Fatalf("position moved while paused: %v -> %v", frozen, s.pos)
	}
	s.paused = false
	s.advance(t0.Add(71 * time.Second))
	if got := s.pos - frozen; got != time.Second {
		t.Fatalf("resume advanced %v, want 1s", got)
	}
}

func TestStubCyclesThroughAllTracks(t *testing.T) {
	s := newStub(t0)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		s.advance(t0.Add(time.Duration(i) * time.Second))
		seen[s.state().Title] = true
	}
	if len(seen) != len(tracks) {
		t.Fatalf("saw %d tracks, want %d", len(seen), len(tracks))
	}
}

const testNonce = 0xabcd1234

// slotKind reads the kind byte of slot n: the advance of the first data glyph
// (glyph 96) is (16+kind)*16. ok is false if the slot is missing or empty.
func slotKind(t *testing.T, dir string, n uint32) (kind byte, ok bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, link.SlotName(n)))
	if err != nil || len(b) == 0 {
		return 0, false
	}
	// The first data glyph is glyph 96; hmtx entries are 4 bytes. Locate hmtx
	// through the table directory.
	nt := int(binary.BigEndian.Uint16(b[4:]))
	for i := 0; i < nt; i++ {
		e := b[12+16*i:]
		if string(e[:4]) == "hmtx" {
			off := binary.BigEndian.Uint32(e[8:])
			adv := binary.BigEndian.Uint16(b[off+4*96:])
			return byte(adv/16 - 16), true
		}
	}
	t.Fatal("no hmtx")
	return 0, false
}

func written(t *testing.T, dir string, slots ...uint32) []bool {
	var out []bool
	for _, s := range slots {
		_, ok := slotKind(t, dir, s)
		out = append(out, ok)
	}
	return out
}

func TestCadenceKeepsThreeSlotsAheadOfTheAddonsRead(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, testNonce, 100, 50, t0)
	if err := h.Tick(t0); err != nil { // not started: nothing
		t.Fatal(err)
	}
	if h.answered != 0 {
		t.Fatal("wrote before Enter")
	}
	h.Start(t0, 1)
	// Index 1: the addon reads slot 100. The window is 100..102.
	if err := h.Tick(t0); err != nil {
		t.Fatal(err)
	}
	if got := written(t, dir, 99, 100, 101, 102, 103); !reflect.DeepEqual(got, []bool{false, true, true, true, false}) {
		t.Fatalf("window at index 1: %v", got)
	}
	if k, _ := slotKind(t, dir, 100); k != protocol.SlotKindFrame {
		t.Fatalf("slot 100 kind %d, want a full frame", k)
	}
	// Index 2 begins at 2 s: the addon reads slot 101; the window is 101..103.
	if err := h.Tick(t0.Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := written(t, dir, 103, 104); !reflect.DeepEqual(got, []bool{true, false}) {
		t.Fatalf("window at index 2: %v", got)
	}
}

func TestCadenceRewritesEveryHalfSecondAndOnlyThen(t *testing.T) {
	h := newHarness(t.TempDir(), testNonce, 1, 50, t0)
	h.Start(t0, 1)
	for _, off := range []time.Duration{0, 100 * time.Millisecond, 400 * time.Millisecond} {
		if err := h.Tick(t0.Add(off)); err != nil {
			t.Fatal(err)
		}
	}
	if h.answered != window {
		t.Fatalf("answered=%d after three ticks inside 500 ms, want %d", h.answered, window)
	}
	if err := h.Tick(t0.Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if h.answered != 2*window {
		t.Fatalf("answered=%d, want %d", h.answered, 2*window)
	}
}

func TestCadenceSurvivesALateTickByJumpingToTheCurrentIndex(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, testNonce, 10, 50, t0)
	h.Start(t0, 1)
	if err := h.Tick(t0.Add(7 * time.Second)); err != nil { // index 4: reads slot 13
		t.Fatal(err)
	}
	if got := written(t, dir, 12, 13, 14, 15); !reflect.DeepEqual(got, []bool{false, true, true, true}) {
		t.Fatalf("%v", got)
	}
}

func TestRestartAtAGivenIndex(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, testNonce, 5, 50, t0)
	h.Start(t0, 17) // reads slot 5 + 17 - 1 = 21
	if err := h.Tick(t0); err != nil {
		t.Fatal(err)
	}
	if got := written(t, dir, 20, 21, 22, 23); !reflect.DeepEqual(got, []bool{false, true, true, true}) {
		t.Fatalf("%v", got)
	}
}

func TestCadenceDoesNotRunOffTheEndOfThePool(t *testing.T) {
	h := newHarness(t.TempDir(), testNonce, protocol.PoolSize-1, 50, t0)
	h.Start(t0, 1)
	if err := h.Tick(t0); err != nil {
		t.Fatalf("a window crossing the pool end must be clipped, not fail: %v", err)
	}
	if h.answered != 2 {
		t.Fatalf("answered=%d, want the two slots that exist", h.answered)
	}
}

func TestSweepKeepsRecentWindowAndEmptiesOldSlots(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, testNonce, 1, 3, t0)
	h.Start(t0, 1)
	for i := 0; i <= 40; i++ {
		if err := h.Tick(t0.Add(time.Duration(i) * 500 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	// Index 11 at 20 s reads slot 11: the window is 11..13. Old slots are emptied
	// but still exist.
	if got := written(t, dir, 1, 5, 10, 11, 12, 13); !reflect.DeepEqual(got, []bool{false, false, false, true, true, true}) {
		t.Fatalf("%v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, link.SlotName(1))); err != nil {
		t.Fatal("a swept slot file vanished")
	}
}

func cmd(seq, id byte) link.StripMessage {
	return link.StripMessage{Type: protocol.MsgCommand, Seq: seq, Payload: []byte{id}}
}

func TestRepeatedCommandActsOnce(t *testing.T) {
	h := newHarness(t.TempDir(), 7, 1, 20, t0)
	for i := 0; i < 5; i++ { // the addon repeats the same frame
		if err := h.Handle(cmd(1, cmdNext), t0); err != nil {
			t.Fatal(err)
		}
	}
	if h.commands != 1 || h.stub.idx != 1 {
		t.Fatalf("commands=%d idx=%d, want one skip", h.commands, h.stub.idx)
	}
	if err := h.Handle(cmd(2, cmdNext), t0); err != nil {
		t.Fatal(err)
	}
	if h.commands != 2 || h.stub.idx != 2 {
		t.Fatalf("a new seq must act: commands=%d idx=%d", h.commands, h.stub.idx)
	}
}

func TestNewSessionNonceResetsDedupe(t *testing.T) {
	h := newHarness(t.TempDir(), 7, 1, 20, t0)
	if err := h.Handle(cmd(1, cmdNext), t0); err != nil {
		t.Fatal(err)
	}
	// /reload: new nonce, seq restarts at 1.
	hello := link.StripMessage{Type: protocol.MsgHello, Payload: []byte{0, 0, 0, 8, 0, 0, 0, 0}}
	if err := h.Handle(hello, t0); err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(cmd(1, cmdNext), t0); err != nil {
		t.Fatal(err)
	}
	if h.commands != 2 {
		t.Fatalf("first command of a new session was dropped as a repeat (commands=%d)", h.commands)
	}
}

func TestRequestIsAnsweredInTheNamedSlot(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, 0x10, 1, 20, t0)
	req := link.StripMessage{Type: protocol.MsgRequest, Payload: []byte{0, 0, 0x03, 0xE8}}
	if err := h.Handle(req, t0); err != nil {
		t.Fatal(err)
	}
	if k, ok := slotKind(t, dir, 1000); !ok || k != protocol.SlotKindFrame { // the slot the request named
		t.Fatalf("slot 1000: kind %d ok %v", k, ok)
	}
}

func TestPlayingAlongIsAnsweredWithNoChangeSlots(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, 0x10, 1, 50, t0)
	var lines []string
	h.onAnswer = func(s uint32, full bool) {
		lines = append(lines, strconv.FormatUint(uint64(s), 10)+map[bool]string{true: " full", false: " nil"}[full])
	}
	for i := 0; i < 4; i++ {
		req := link.StripMessage{Type: protocol.MsgRequest, Payload: []byte{0, 0, 0, byte(i + 1)}}
		if err := h.Handle(req, t0.Add(time.Duration(2*i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if h.fulls != 1 || h.noChange != 3 || len(lines) != 4 {
		t.Fatalf("fulls=%d noChange=%d lines=%v", h.fulls, h.noChange, lines)
	}
	if k, _ := slotKind(t, dir, 3); k != protocol.SlotKindNoChange {
		t.Fatalf("slot 3 kind %d, want no-change", k)
	}
}

func TestHelloWithTheCurrentTokenRotatesTheSentinel(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, 0x10, 1, 20, t0)
	tok, err := h.w.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	read := func() []byte { b, _ := os.ReadFile(filepath.Join(dir, link.SessionFileName)); return b }
	before := read()
	hello := func(token uint32) link.StripMessage {
		return link.StripMessage{Type: protocol.MsgHello, Payload: []byte{0, 0, 0, 0x10, byte(token >> 24), byte(token >> 16), byte(token >> 8), byte(token)}}
	}
	if err := h.Handle(hello(0), t0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(), before) {
		t.Fatal("a hello that read no token rotated the sentinel")
	}
	if err := h.Handle(hello(tok), t0); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(read(), before) {
		t.Fatal("a hello with the current token did not rotate the sentinel")
	}
}

func TestPauseIsAFullAnswerInTheNextWindow(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(dir, 0x10, 1, 50, t0)
	h.Start(t0, 1)
	h.Tick(t0)
	h.togglePause(t0.Add(time.Second))
	if !h.stub.paused {
		t.Fatal("not paused")
	}
	if err := h.Tick(t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if h.answered != 2*window {
		t.Fatalf("answered=%d", h.answered)
	}
}
