// Package memtune sets the garbage collector up for what the companion is: a
// small heap, a few megabytes live, that sits idle for hours and sees short
// bursts (a library's covers being prepared, an update being downloaded, the
// settings window opening). It does three things, all cheap: it lowers how far
// the heap may grow before a collection, it puts a soft ceiling on the Go
// runtime's memory, and it hands freed memory back to the operating system
// once a burst is over.
package memtune

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

const (
	// GCPercent is how far the heap may grow past what survived the last
	// collection before the next one starts. The default, 100, lets a 5 MiB
	// heap grow to 10 MiB; at 50 it stops at 7.5 MiB. A collection of a heap
	// this small takes well under a millisecond and runs on other cores, so
	// the extra collections cost nothing a user could see.
	GCPercent = 50

	// MemoryLimit is a soft ceiling on the memory the Go runtime holds (heap,
	// stacks and its own tables). Normal use stays near a tenth of it: the
	// most the program holds is a full library of covers, about 7 MiB live,
	// and the preparing of them reaches about 13 MiB before the limit-less
	// collector catches up. So the limit is never met in normal use, and a
	// burst larger than expected (a huge cover picture) makes the collector
	// work harder instead of the process growing. It is a limit, not a cap:
	// the runtime goes over it rather than fail.
	MemoryLimit = 64 << 20

	// ReleaseEvery is the least time between two returns of memory to the
	// operating system. Returning memory stops the program for a moment, and
	// the memory is wanted again by the next burst.
	ReleaseEvery = 30 * time.Second

	// settle is how long after a burst ends the memory is returned, so the
	// garbage the burst made has been dropped by then.
	settle = 2 * time.Second
)

// Plan is what Decide chose: a field is set only when the setting is ours to
// change.
type Plan struct {
	SetGCPercent bool
	GCPercent    int
	SetLimit     bool
	MemoryLimit  int64
}

// Decide chooses the settings. A setting the user made with the GOGC or
// GOMEMLIMIT environment variable is left as it is. getenv is os.Getenv.
func Decide(getenv func(string) string) Plan {
	var p Plan
	if getenv("GOGC") == "" {
		p.SetGCPercent, p.GCPercent = true, GCPercent
	}
	if getenv("GOMEMLIMIT") == "" {
		p.SetLimit, p.MemoryLimit = true, MemoryLimit
	}
	return p
}

// Apply makes the settings in p. It does nothing for what p leaves alone.
func (p Plan) Apply() {
	if p.SetGCPercent {
		debug.SetGCPercent(p.GCPercent)
	}
	if p.SetLimit {
		debug.SetMemoryLimit(p.MemoryLimit)
	}
}

// Apply chooses and makes the settings for this process. Call it first thing
// in main, before anything allocates much.
func Apply() Plan {
	p := Decide(os.Getenv)
	p.Apply()
	return p
}

// A Releaser returns freed memory to the operating system after a burst, at
// most once per ReleaseEvery. A request arms a timer and returns at once; the
// work runs on the timer's own goroutine, so a caller on the engine's tick or
// holding a lock is never stopped by it.
type Releaser struct {
	free  func()
	now   func() time.Time
	after func(d time.Duration, f func())

	mu    sync.Mutex
	armed bool
	last  time.Time // when memory was last returned
}

// NewReleaser returns a Releaser that calls debug.FreeOSMemory.
func NewReleaser() *Releaser {
	return &Releaser{
		free:  debug.FreeOSMemory,
		now:   time.Now,
		after: func(d time.Duration, f func()) { time.AfterFunc(d, f) },
	}
}

// Request asks for memory to be returned soon: after a short settling time,
// and not within ReleaseEvery of the last time. Requests that arrive while one
// is waiting join it. It never blocks. A nil Releaser does nothing.
func (r *Releaser) Request() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.armed {
		return
	}
	wait := settle
	if !r.last.IsZero() {
		wait = max(wait, r.last.Add(ReleaseEvery).Sub(r.now()))
	}
	r.armed = true
	r.after(wait, r.run)
}

func (r *Releaser) run() {
	r.mu.Lock()
	r.armed = false
	r.last = r.now()
	r.mu.Unlock()
	r.free() // not under mu: it stops the program for a moment
}

// Stats is one line for the trace log: what the Go runtime holds and what it
// has given back, in MiB, with the collections so far and the goroutines.
func Stats() string {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return formatStats(m, runtime.NumGoroutine())
}

func formatStats(m runtime.MemStats, goroutines int) string {
	const mib = 1 << 20
	return fmt.Sprintf("mem: heap in use %.1f MiB, heap released %.1f MiB, from the OS %.1f MiB, gc %d, goroutines %d",
		float64(m.HeapInuse)/mib, float64(m.HeapReleased)/mib, float64(m.Sys)/mib, m.NumGC, goroutines)
}

// LogEvery writes Stats to logf every period until quit is closed. It is for
// the trace flag only: nothing starts it by default.
func LogEvery(period time.Duration, logf func(string, ...any), quit <-chan struct{}) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-quit:
			return
		case <-t.C:
			logf("%s", Stats())
		}
	}
}
