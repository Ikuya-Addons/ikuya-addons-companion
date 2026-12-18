package timing

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func fixed(ms int64) func() time.Time {
	return func() time.Time { return time.UnixMilli(ms) }
}

func TestNilRecorderIsNoOp(t *testing.T) {
	var r *Recorder
	if r.On() {
		t.Fatal("nil recorder reports on")
	}
	r.Begin("req").Word("kind", "list").Int("off", 3).Ms("ms", time.Second).Bool("ok", true).End()
	r.Tick(time.Now(), time.Millisecond, [3]time.Duration{})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		r.Begin("req").Word("kind", "list").Int("off", 3).Ms("ms", time.Second).Bool("ok", true).End()
		r.Tick(time.Time{}, 0, [3]time.Duration{})
	})
	if allocs != 0 {
		t.Fatalf("nil recorder allocates %v times", allocs)
	}
}

func TestLineFormat(t *testing.T) {
	var buf syncBuf
	r := newRecorder(&buf, nil, 0, MaxBytes, fixed(1234567))
	r.Begin("ans").Word("kind", "list").Int("slot", 12).Ms("heldMs", 250*time.Millisecond).Bool("ok", true).Int("neg", -4).End()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "1234567 ans kind=list slot=12 heldMs=250 ok=true neg=-4\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

var token = regexp.MustCompile(`^[a-zA-Z]+=[A-Za-z0-9.\-]+$`)

func TestLineHoldsOnlyKeyValueTokens(t *testing.T) {
	var buf syncBuf
	r := newRecorder(&buf, nil, 0, MaxBytes, fixed(1))
	// Text that must never reach a log, and would if it were passed through.
	r.Begin("ev ent!").
		Word("kind", "Some Song — Artist (feat. X) spotify:track:abc https://x/y?z=1").
		Word("k e y=1", "").
		Word("é", "ü").
		Int("n", 1<<40).
		End()
	r.Tick(time.UnixMilli(0), time.Millisecond, [3]time.Duration{time.Millisecond})
	r.Tick(time.UnixMilli(2000), time.Millisecond, [3]time.Duration{time.Millisecond})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("lines = %q", lines)
	}
	for _, line := range lines {
		fields := strings.Split(line, " ")
		if len(fields) < 2 {
			t.Fatalf("line %q too short", line)
		}
		if _, err := time.ParseDuration(fields[0] + "ms"); err != nil {
			t.Fatalf("line %q does not start with a number", line)
		}
		for _, f := range fields[2:] {
			if !token.MatchString(f) {
				t.Fatalf("token %q of line %q is not key=value of letters and digits", f, line)
			}
		}
	}
	if strings.ContainsAny(buf.String(), ":/?()!") {
		t.Fatalf("punctuation passed through: %q", buf.String())
	}
}

func TestCapStopsWriting(t *testing.T) {
	var buf syncBuf
	r := newRecorder(&buf, nil, 0, 200, fixed(1))
	for range 100 {
		r.Begin("req").Word("kind", "state").Int("slot", 1).End()
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(buf.String()); n == 0 || n > 200 {
		t.Fatalf("wrote %d bytes, want 1..200", n)
	}
	if !strings.HasSuffix(buf.String(), "\n") {
		t.Fatalf("cut in the middle of a line: %q", buf.String())
	}
}

func TestExistingSizeCountsAgainstCap(t *testing.T) {
	var buf syncBuf
	r := newRecorder(&buf, nil, 150, 200, fixed(1))
	for range 100 {
		r.Begin("req").Word("kind", "state").End()
	}
	_ = r.Close()
	if n := len(buf.String()); n > 50 {
		t.Fatalf("wrote %d bytes past a 150 byte file with a 200 byte cap", n)
	}
	var full syncBuf
	r = newRecorder(&full, nil, 200, 200, fixed(1))
	r.Begin("req").End()
	_ = r.Close()
	if full.String() != "" {
		t.Fatal("a full file was written to")
	}
}

func TestConcurrentWrites(t *testing.T) {
	var buf syncBuf
	r := newRecorder(&buf, nil, 0, MaxBytes, fixed(1))
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				r.Begin("cover").Word("src", "page").Int("g", int64(g)).Int("i", int64(i)).End()
				r.Tick(time.UnixMilli(int64(i*10)), time.Millisecond, [3]time.Duration{})
			}
		})
	}
	wg.Wait()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	cover := 0
	for line := range strings.SplitSeq(strings.TrimRight(buf.String(), "\n"), "\n") {
		if strings.Contains(line, " cover ") {
			cover++
			if !regexp.MustCompile(`^1 cover src=page g=\d+ i=\d+$`).MatchString(line) {
				t.Fatalf("torn line %q", line)
			}
		}
	}
	if cover != 1600 {
		t.Fatalf("cover lines = %d, want 1600", cover)
	}
}

func TestTickSummary(t *testing.T) {
	var buf syncBuf
	r := newRecorder(&buf, nil, 0, MaxBytes, fixed(9))
	base := time.UnixMilli(1000)
	r.Tick(base, 2*time.Millisecond, [3]time.Duration{time.Millisecond, 0, time.Millisecond})
	r.Tick(base.Add(50*time.Millisecond), 30*time.Millisecond, [3]time.Duration{time.Millisecond, 4 * time.Millisecond, 25 * time.Millisecond})
	r.Tick(base.Add(150*time.Millisecond), 4*time.Millisecond, [3]time.Duration{})
	r.Tick(base.Add(1100*time.Millisecond), 1*time.Millisecond, [3]time.Duration{})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "9 tick n=4 maxMs=30 avgMs=9 part=serve partMs=25 periodAvgMs=366 periodMaxMs=950\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestOpenWritesFileInDir(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.Begin("now").Int("changeMs", 5).End()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), " now changeMs=5\n") {
		t.Fatalf("file = %q", data)
	}
	// A second open appends.
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.Begin("now").Int("changeMs", 6).End()
	_ = r.Close()
	data, _ = os.ReadFile(filepath.Join(dir, FileName))
	if strings.Count(string(data), "\n") != 2 {
		t.Fatalf("file = %q", data)
	}
}
