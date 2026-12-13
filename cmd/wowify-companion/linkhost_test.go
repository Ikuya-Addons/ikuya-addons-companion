package main

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/wow"
)

type hostProbe struct {
	builds, closes atomic.Int32
	live, maxLive  atomic.Int32
	failNext       atomic.Bool
	logs           atomic.Int32
}

func (p *hostProbe) host() *linkHost {
	return newLinkHost(func() (*engine.Engine, func(), error) {
		if p.failNext.Load() {
			return nil, nil, errors.New("no capture")
		}
		p.builds.Add(1)
		n := p.live.Add(1)
		for {
			m := p.maxLive.Load()
			if n <= m || p.maxLive.CompareAndSwap(m, n) {
				break
			}
		}
		eng := engine.New(engine.Deps{Windows: func() []wow.Window { return nil }})
		return eng, func() { p.live.Add(-1); p.closes.Add(1) }, nil
	}, func(string, ...any) { p.logs.Add(1) })
}

func TestLinkHostStartAndStop(t *testing.T) {
	p := &hostProbe{}
	h := p.host()
	h.Restart()
	if p.builds.Load() != 1 || h.Unavailable() {
		t.Fatalf("builds %d", p.builds.Load())
	}
	if st, ok := h.Status(); !ok || st.Phase != engine.Asleep {
		t.Fatalf("%+v %v", st, ok)
	}
	h.Stop()
	if p.closes.Load() != 1 || p.live.Load() != 0 {
		t.Fatalf("closes %d live %d", p.closes.Load(), p.live.Load())
	}
	h.Stop() // twice is fine
	h.Restart()
	if p.builds.Load() != 1 {
		t.Fatal("restarted after stop")
	}
}

func TestLinkHostRestartReplacesTheRunner(t *testing.T) {
	p := &hostProbe{}
	h := p.host()
	h.Restart()
	h.Restart()
	if p.builds.Load() != 2 || p.closes.Load() != 1 || p.live.Load() != 1 {
		t.Fatalf("builds %d closes %d live %d", p.builds.Load(), p.closes.Load(), p.live.Load())
	}
	h.Stop()
	if p.live.Load() != 0 {
		t.Fatal("still live")
	}
}

func TestLinkHostFailedRebuildIsLoggedOnceAndRecovers(t *testing.T) {
	p := &hostProbe{}
	h := p.host()
	h.Restart()
	p.failNext.Store(true)
	h.Restart()
	if !h.Unavailable() || p.logs.Load() != 1 || p.live.Load() != 0 {
		t.Fatalf("unavailable=%v logs=%d live=%d", h.Unavailable(), p.logs.Load(), p.live.Load())
	}
	if _, ok := h.Status(); ok {
		t.Fatal("status reported ok with no engine")
	}
	p.failNext.Store(false)
	h.Restart()
	if h.Unavailable() || p.live.Load() != 1 {
		t.Fatal("did not recover")
	}
	h.Stop()
}

func TestLinkHostConcurrentRestartsNeverOverlap(t *testing.T) {
	p := &hostProbe{}
	h := p.host()
	h.Restart()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); h.Restart(); h.Status() }()
	}
	wg.Wait()
	h.Stop()
	if p.maxLive.Load() != 1 || p.live.Load() != 0 || p.builds.Load() != 9 {
		t.Fatalf("maxLive %d live %d builds %d", p.maxLive.Load(), p.live.Load(), p.builds.Load())
	}
}
