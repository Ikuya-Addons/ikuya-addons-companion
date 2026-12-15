//go:build windows

package wow

import "testing"

// BenchmarkWindows is the window scan the engine makes on every tick.
func BenchmarkWindows(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Windows()
	}
}
