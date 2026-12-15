package memtune

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDecideLeavesWhatTheUserSet(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		name string
		env  map[string]string
		want Plan
	}{
		{"nothing set", nil, Plan{true, GCPercent, true, MemoryLimit}},
		{"GOGC set", map[string]string{"GOGC": "200"}, Plan{SetLimit: true, MemoryLimit: MemoryLimit}},
		{"GOGC off", map[string]string{"GOGC": "off"}, Plan{SetLimit: true, MemoryLimit: MemoryLimit}},
		{"GOMEMLIMIT set", map[string]string{"GOMEMLIMIT": "1GiB"}, Plan{SetGCPercent: true, GCPercent: GCPercent}},
		{"both set", map[string]string{"GOGC": "100", "GOMEMLIMIT": "1GiB"}, Plan{}},
		{"empty counts as unset", map[string]string{"GOGC": "", "GOMEMLIMIT": ""}, Plan{true, GCPercent, true, MemoryLimit}},
	} {
		if got := Decide(env(c.env)); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// The limit must sit far above what the program holds, or it would make the
// collector run all the time.
func TestLimitIsWellAboveTheLiveHeap(t *testing.T) {
	const liveHeapOfAFullLibrary = 8 << 20
	if MemoryLimit < 4*liveHeapOfAFullLibrary {
		t.Fatalf("limit %d MiB is too close to a live heap of %d MiB", MemoryLimit>>20, liveHeapOfAFullLibrary>>20)
	}
	if GCPercent < 10 || GCPercent > 100 {
		t.Fatalf("GC percent %d", GCPercent)
	}
}

type fakeTimers struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
	fns   []func()
	freed int
}

func (f *fakeTimers) releaser() *Releaser {
	return &Releaser{
		now:  func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		free: func() { f.mu.Lock(); f.freed++; f.mu.Unlock() },
		after: func(d time.Duration, fn func()) {
			f.mu.Lock()
			f.waits = append(f.waits, d)
			f.fns = append(f.fns, fn)
			f.mu.Unlock()
		},
	}
}

// fire runs the armed timer after d has passed.
func (f *fakeTimers) fire(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	fn := f.fns[len(f.fns)-1]
	f.mu.Unlock()
	fn()
}

func TestReleaserDebouncesAndCoalesces(t *testing.T) {
	f := &fakeTimers{now: time.Unix(1000, 0)}
	r := f.releaser()
	r.Request()
	r.Request() // joins the first
	r.Request()
	if len(f.waits) != 1 || f.waits[0] != settle {
		t.Fatalf("first requests armed %v", f.waits)
	}
	f.fire(settle)
	if f.freed != 1 {
		t.Fatalf("freed %d times", f.freed)
	}
	// Another burst a few seconds later waits out the rest of ReleaseEvery.
	f.mu.Lock()
	f.now = f.now.Add(5 * time.Second)
	f.mu.Unlock()
	r.Request()
	if len(f.waits) != 2 || f.waits[1] != ReleaseEvery-5*time.Second {
		t.Fatalf("second request armed %v", f.waits)
	}
	f.fire(f.waits[1])
	if f.freed != 2 {
		t.Fatalf("freed %d times", f.freed)
	}
	// Long after, only the settling time.
	f.mu.Lock()
	f.now = f.now.Add(time.Hour)
	f.mu.Unlock()
	r.Request()
	if f.waits[2] != settle {
		t.Fatalf("a request an hour later waited %v", f.waits[2])
	}
}

func TestReleaserFreesOutsideItsLockAndNilIsSafe(t *testing.T) {
	var r *Releaser
	r.Request() // must not panic
	f := &fakeTimers{now: time.Unix(1000, 0)}
	r = f.releaser()
	r.free = func() { r.Request() } // a request from inside the work must not deadlock
	r.Request()
	f.fire(settle)
	if len(f.waits) != 2 || f.waits[1] != ReleaseEvery {
		t.Fatalf("request during the work armed %v", f.waits)
	}
}

func TestStatsLine(t *testing.T) {
	s := Stats()
	for _, want := range []string{"heap in use", "heap released", "from the OS", "gc ", "goroutines "} {
		if !strings.Contains(s, want) {
			t.Errorf("%q lacks %q", s, want)
		}
	}
}

func TestLogEveryStops(t *testing.T) {
	lines := make(chan string, 4)
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		LogEvery(time.Millisecond, func(f string, a ...any) {
			select {
			case lines <- f:
			default:
			}
		}, quit)
		close(done)
	}()
	select {
	case <-lines:
	case <-time.After(5 * time.Second):
		t.Fatal("no line logged")
	}
	close(quit)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
}
