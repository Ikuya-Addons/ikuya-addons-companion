package main

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wowify/wowify/companion/internal/ui"
)

type fakeOpen struct {
	installed bool
	openErr   error
	opened    []string
	boxes     int
	logs      int
	boxGate   chan struct{} // when set, the box blocks until closed
}

func (f *fakeOpen) opener() *opener {
	return &opener{
		installed: func() bool { return f.installed },
		open:      func(_ ui.Model, page string) error { f.opened = append(f.opened, page); return f.openErr },
		box: func() {
			f.boxes++
			if f.boxGate != nil {
				<-f.boxGate
			}
		},
		logf: func(string, ...any) { f.logs++ },
	}
}

func TestOpenerOpensTheWindowOnThePage(t *testing.T) {
	f := &fakeOpen{installed: true}
	o := f.opener()
	o.Open("updates")
	o.Open("")
	if len(f.opened) != 2 || f.opened[0] != "updates" || f.opened[1] != "" || f.boxes != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestOpenerWithoutRuntimeShowsTheBoxInstead(t *testing.T) {
	f := &fakeOpen{}
	o := f.opener()
	o.Open("")
	if len(f.opened) != 0 || f.boxes != 1 {
		t.Fatalf("%+v", f)
	}
}

func TestOpenerRuntimeMissingFromOpenShowsTheBox(t *testing.T) {
	f := &fakeOpen{installed: true, openErr: ui.ErrRuntimeMissing}
	o := f.opener()
	o.Open("")
	if f.boxes != 1 || f.logs != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestOpenerLogsAFailureOnce(t *testing.T) {
	f := &fakeOpen{installed: true, openErr: errors.New("no")}
	o := f.opener()
	o.Open("")
	if f.logs != 1 || f.boxes != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestOpenerShowsOneBoxAtATime(t *testing.T) {
	f := &fakeOpen{boxGate: make(chan struct{})}
	var boxes atomic.Int32
	o := f.opener()
	inner := o.box
	started := make(chan struct{})
	var once sync.Once
	o.box = func() { boxes.Add(1); once.Do(func() { close(started) }); inner() }
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); o.Open("") }()
	<-started
	o.Open("") // a second request while the box is up does nothing
	close(f.boxGate)
	wg.Wait()
	if boxes.Load() != 1 {
		t.Fatalf("%d boxes", boxes.Load())
	}
	f.boxGate = nil
	o.Open("") // once it is closed, a new one may show
	if f.boxes != 2 {
		t.Fatalf("boxes %d", f.boxes)
	}
}

func TestOpenerDoesNothingAfterClose(t *testing.T) {
	f := &fakeOpen{installed: true}
	o := f.opener()
	o.Close()
	o.Open("")
	if len(f.opened) != 0 || f.boxes != 0 {
		t.Fatalf("%+v", f)
	}
}
