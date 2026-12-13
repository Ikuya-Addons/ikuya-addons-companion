package engine

import "testing"

// A linked tick with nothing new on the strip is what the companion does
// about ten times a second for as long as the game is open.
func BenchmarkTickLinkedIdle(b *testing.B) {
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
