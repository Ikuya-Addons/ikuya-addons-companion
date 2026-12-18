// Package timing is a measuring aid: with the -timing flag the companion
// appends one short line per event to timing.log in its settings folder, so a
// real session shows where each wait comes from. Without the flag no Recorder
// exists (it is nil) and every method does nothing.
//
// A line is "<unix ms> <event> key=value ...". Keys, values and the event name
// hold only letters, digits, dot and minus; anything else is turned into a
// minus. Callers pass counts, durations and fixed words, never a title, a name,
// a search text, an address or a message: the package cannot tell them apart,
// so that rule is the callers'.
package timing

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	// FileName is the file in the settings folder.
	FileName = "timing.log"
	// MaxBytes is the size at which the file stops growing.
	MaxBytes = 4 << 20

	flushEvery = time.Second
	maxWord    = 24
)

// Recorder writes the lines. A nil *Recorder is valid and does nothing. It is
// safe for concurrent use.
type Recorder struct {
	now   func() time.Time
	limit int64

	mu     sync.Mutex
	w      *bufio.Writer
	closer io.Closer
	size   int64
	full   bool
	closed bool

	tick tickWindow

	stop chan struct{}
	done chan struct{}
}

// Open opens (creating, appending to) timing.log in dir. The caller closes
// the Recorder.
func Open(dir string) (*Recorder, error) {
	f, err := os.OpenFile(filepath.Join(dir, FileName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	var size int64
	if fi, err := f.Stat(); err == nil {
		size = fi.Size()
	}
	r := newRecorder(f, f, size, MaxBytes, time.Now)
	return r, nil
}

func newRecorder(w io.Writer, c io.Closer, size, limit int64, now func() time.Time) *Recorder {
	r := &Recorder{
		now:    now,
		limit:  limit,
		w:      bufio.NewWriterSize(w, 32<<10),
		closer: c,
		size:   size,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	if size >= limit {
		r.full = true
	}
	go r.flushLoop()
	return r
}

func (r *Recorder) flushLoop() {
	defer close(r.done)
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			r.mu.Lock()
			if !r.closed {
				_ = r.w.Flush()
			}
			r.mu.Unlock()
		}
	}
}

// On reports whether lines are being recorded.
func (r *Recorder) On() bool { return r != nil }

// Close flushes and closes the file. Lines after it are dropped.
func (r *Recorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.flushTick()
	r.closed = true
	err := r.w.Flush()
	r.mu.Unlock()
	close(r.stop)
	<-r.done
	if r.closer != nil {
		if cerr := r.closer.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// Line is one event being built. The zero Line (from a nil Recorder) ignores
// every call and allocates nothing.
type Line struct {
	r *Recorder
	b []byte
}

// Begin starts a line for event.
func (r *Recorder) Begin(event string) Line {
	if r == nil {
		return Line{}
	}
	b := make([]byte, 0, 128)
	b = strconv.AppendInt(b, r.now().UnixMilli(), 10)
	b = append(b, ' ')
	b = appendClean(b, event, false)
	return Line{r: r, b: b}
}

// Int adds key=v.
func (l Line) Int(key string, v int64) Line {
	if l.r == nil {
		return l
	}
	l.b = append(l.b, ' ')
	l.b = appendClean(l.b, key, true)
	l.b = append(l.b, '=')
	l.b = strconv.AppendInt(l.b, v, 10)
	return l
}

// Ms adds key=<whole milliseconds of d>.
func (l Line) Ms(key string, d time.Duration) Line {
	return l.Int(key, d.Milliseconds())
}

// Bool adds key=true or key=false.
func (l Line) Bool(key string, v bool) Line {
	if l.r == nil {
		return l
	}
	if v {
		return l.Word(key, "true")
	}
	return l.Word(key, "false")
}

// Word adds key=v for a short fixed word. Characters other than letters,
// digits, dot and minus become a minus; the word is cut at 24 characters.
func (l Line) Word(key, v string) Line {
	if l.r == nil {
		return l
	}
	l.b = append(l.b, ' ')
	l.b = appendClean(l.b, key, true)
	l.b = append(l.b, '=')
	l.b = appendClean(l.b, v, false)
	return l
}

// End writes the line.
func (l Line) End() {
	if l.r == nil {
		return
	}
	l.r.write(append(l.b, '\n'))
}

// appendClean appends s keeping [A-Za-z0-9.-]. With lettersOnly (a key) other
// characters are dropped; otherwise they become '-'. An empty result becomes
// "x" so a token is never empty.
func appendClean(b []byte, s string, lettersOnly bool) []byte {
	start := len(b)
	for i := 0; i < len(s) && len(b)-start < maxWord; i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			b = append(b, c)
		case lettersOnly:
		case c >= '0' && c <= '9', c == '.', c == '-':
			b = append(b, c)
		default:
			b = append(b, '-')
		}
	}
	if len(b) == start {
		b = append(b, 'x')
	}
	return b
}

func (r *Recorder) write(line []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeLocked(line)
}

func (r *Recorder) writeLocked(line []byte) {
	if r.closed || r.full {
		return
	}
	if r.size+int64(len(line)) > r.limit {
		r.full = true
		return
	}
	n, _ := r.w.Write(line)
	r.size += int64(n)
}

// tickWindow sums the engine ticks of one second.
type tickWindow struct {
	started   bool
	winStart  time.Time
	lastStart time.Time
	n         int64
	sumTotal  time.Duration
	maxTotal  time.Duration
	slowPart  int // 0 scan, 1 cover, 2 serve, of the slowest tick
	slowest   time.Duration
	periods   int64
	sumPeriod time.Duration
	maxPeriod time.Duration
}

var partNames = [3]string{"scan", "cover", "serve"}

// Tick records one engine tick that began at start, took total, and spent
// parts (scan, cover, serve) in its three stages. It writes a "tick" line
// once a second with the count, the average and longest tick, the longest
// stage of the slowest tick and the real period between ticks.
func (r *Recorder) Tick(start time.Time, total time.Duration, parts [3]time.Duration) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	w := &r.tick
	if !w.started {
		w.started, w.winStart = true, start
	}
	if !w.lastStart.IsZero() {
		p := start.Sub(w.lastStart)
		w.periods++
		w.sumPeriod += p
		w.maxPeriod = max(w.maxPeriod, p)
	}
	w.lastStart = start
	w.n++
	w.sumTotal += total
	if total >= w.maxTotal {
		w.maxTotal = total
		w.slowPart, w.slowest = 0, parts[0]
		for i, d := range parts {
			if d > w.slowest {
				w.slowPart, w.slowest = i, d
			}
		}
	}
	if start.Sub(w.winStart) >= time.Second {
		r.flushTick()
	}
}

// flushTick writes the pending tick window as one line. Callers hold mu.
func (r *Recorder) flushTick() {
	w := &r.tick
	if w.n == 0 {
		*w = tickWindow{lastStart: w.lastStart}
		return
	}
	b := make([]byte, 0, 160)
	b = strconv.AppendInt(b, r.now().UnixMilli(), 10)
	b = append(b, " tick n="...)
	b = strconv.AppendInt(b, w.n, 10)
	b = append(b, " maxMs="...)
	b = strconv.AppendInt(b, w.maxTotal.Milliseconds(), 10)
	b = append(b, " avgMs="...)
	b = strconv.AppendInt(b, (w.sumTotal / time.Duration(w.n)).Milliseconds(), 10)
	b = append(b, " part="...)
	b = append(b, partNames[w.slowPart]...)
	b = append(b, " partMs="...)
	b = strconv.AppendInt(b, w.slowest.Milliseconds(), 10)
	if w.periods > 0 {
		b = append(b, " periodAvgMs="...)
		b = strconv.AppendInt(b, (w.sumPeriod / time.Duration(w.periods)).Milliseconds(), 10)
		b = append(b, " periodMaxMs="...)
		b = strconv.AppendInt(b, w.maxPeriod.Milliseconds(), 10)
	}
	b = append(b, '\n')
	r.writeLocked(b)
	*w = tickWindow{lastStart: w.lastStart}
}
