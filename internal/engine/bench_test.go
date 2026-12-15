package engine

import "testing"

// A linked tick with nothing new on the strip is what the companion does
// about twenty times a second for as long as the game is open. The addon
// draws nothing between its messages, so the strip is black.
func BenchmarkTickLinkedIdle(b *testing.B) {
	r := makeRig(b, false)
	r.e.d.Log = func(string, ...any) {}
	r.e.d.Trace = nil
	r.link(nonceA)
	delete(r.cap.frames, win1)
	r.e.Tick()
	b.ReportAllocs()
	for b.Loop() {
		r.e.Tick()
	}
}

// The same tick while the addon is still showing the frame it last drew (it
// holds one for a second): the frame is decoded again and found answered.
func BenchmarkTickLinkedFrameHeld(b *testing.B) {
	r := makeRig(b, false)
	r.e.d.Log = func(string, ...any) {}
	r.e.d.Trace = nil
	r.link(nonceA)
	b.ReportAllocs()
	for b.Loop() {
		r.e.Tick()
	}
}

// With no game window the engine is asleep, which is most of a day.
func BenchmarkTickAsleep(b *testing.B) {
	r := makeRig(b, false)
	r.e.d.Log = func(string, ...any) {}
	r.e.d.Trace = nil
	r.wins = nil
	b.ReportAllocs()
	for b.Loop() {
		r.e.Tick()
	}
}
