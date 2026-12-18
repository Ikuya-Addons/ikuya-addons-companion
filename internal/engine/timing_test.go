package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
)

// With a recorder set, one request and its answer leave a tick, req and ans
// line, every token key=value with nothing but letters and digits.
func TestTimingLinesForARequest(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	rec, err := timing.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.e.d.Timing = rec
	r.see(win1, helloPx(nonceA, 0))
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("slot 1 was not answered")
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, timing.FileName))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{" tick n=2 ", " req kind=state slot=1 noHold=false\n", " ans kind=state slot=1 result=full frames=1 "} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in %q", want, text)
		}
	}
	tok := regexp.MustCompile(`^[a-zA-Z]+=[A-Za-z0-9.\-]+$`)
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		for _, f := range strings.Fields(line)[2:] {
			if !tok.MatchString(f) {
				t.Fatalf("token %q in line %q", f, line)
			}
		}
		if strings.Contains(line, "Song") || strings.Contains(line, "Band") {
			t.Fatalf("track text in %q", line)
		}
	}
}
