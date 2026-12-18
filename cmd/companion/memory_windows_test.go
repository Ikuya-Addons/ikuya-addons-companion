//go:build windows

package main

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
)

func heapNow() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// The live heap of the idle core: the engine with its screen capturer and the
// Spotify link listening with nobody connected, no game running. The numbers
// are logged for comparison; the limit catches only a large regression.
func TestIdleCoreHeap(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // nothing here may touch the real folder
	base := heapNow()
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"), config.Config{})
	spot := newSpotifyLink(store, func(string, ...any) {})
	spot.ports = []int{0}
	t.Cleanup(spot.Stop)
	if err := spot.Start(); err != nil {
		t.Skipf("no listener here: %v", err)
	}
	eng, release, err := buildEngine(store, spot, nil, nil, nil, func(string, ...any) {})
	if err != nil {
		t.Skipf("no capture here: %v", err)
	}
	defer release()
	for range 5 {
		eng.Tick()
	}
	live := int64(heapNow()) - int64(base)
	runtime.KeepAlive(eng)
	t.Logf("live heap at the start of the test binary %d KiB; the idle core adds %d KiB", base>>10, live>>10)
	if live > 4<<20 {
		t.Errorf("the idle core holds %d KiB", live>>10)
	}
}
