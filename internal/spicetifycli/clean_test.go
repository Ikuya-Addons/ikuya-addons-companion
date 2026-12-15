package spicetifycli

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\x1b[33mwarning\x1b[0m config key\r\n", "warning config key\n"},
		{"a\x00b\x07c", "abc"},
		{"caf\u00e9 \u266a \u65e5\u672c", "caf\u00e9 \u266a \u65e5\u672c"},
		{"\x1b]0;title\x07text", "text"},
		{"line1\nline2", "line1\nline2"},
		{"bad\xffbyte", "badbyte"},
		{"\x1b[2K\x1b[1Gprogress", "progress"},
		{"a\u202eb\u200bc\u2066d\u2069e\ufeff", "abcde"},
		{"\u009b31mred\u009b0m", "red"},
		{"\u009b2K\u009b1Gprogress", "progress"},
	}
	for _, c := range cases {
		if got := Clean(c.in); got != c.want {
			t.Errorf("Clean(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestLastLines(t *testing.T) {
	out := "one\n\n\x1b[31mtwo\x1b[0m\r\nthree\n  \nfour\n"
	if got, want := LastLines(out, 3), []string{"two", "three", "four"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := LastLines(out, 10); len(got) != 4 {
		t.Fatalf("got %q", got)
	}
	if got := LastLines("", 3); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
	if got := LastLines("x", 0); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestLastLinesClips(t *testing.T) {
	long := strings.Repeat("a", 500)
	if got := LastLines(long, 1); len(got) != 1 || len(got[0]) != 200 {
		t.Fatalf("ascii clip: %d", len(got[0]))
	}
	// 3-byte runes: 200 is not a multiple of 3, so the clip must back up.
	multi := strings.Repeat("\u65e5", 100)
	got := LastLines(multi, 1)
	if len(got[0]) != 198 || strings.ContainsRune(got[0], '\ufffd') {
		t.Fatalf("rune clip: %d bytes %q", len(got[0]), got[0])
	}
}

func (f *fakeRunner) RunToEnd(ctx context.Context, exe string, args ...string) (string, int, error) {
	return f.Run(ctx, exe, args...)
}

type fakeRunner struct {
	out  string
	exit int
	err  error
	args []string
}

func (f *fakeRunner) Run(_ context.Context, _ string, args ...string) (string, int, error) {
	f.args = args
	return f.out, f.exit, f.err
}
