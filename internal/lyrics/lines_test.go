package lyrics

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func L(ms uint32, text string) protocol.LyricLine { return protocol.LyricLine{TimeMs: ms, Text: text} }

func TestParseLRC(t *testing.T) {
	for _, c := range []struct {
		name string
		in   string
		want []protocol.LyricLine
	}{
		{"every fraction form", "[00:01]a\n[00:02.5]b\n[00:03.25]c\n[01:04.125]d",
			[]protocol.LyricLine{L(1000, "a"), L(2500, "b"), L(3250, "c"), L(64125, "d")}},
		{"several tags on one line", "[00:10.00][01:20.50]chorus\n[00:30.00]verse",
			[]protocol.LyricLine{L(10000, "chorus"), L(80500, "chorus"), L(30000, "verse")}},
		{"metadata is skipped", "[ar:Someone]\n[ti:Song]\n[length: 03:20]\n[by:me]\n[00:05.00]hello",
			[]protocol.LyricLine{L(5000, "hello")}},
		{"untagged lines are dropped when some are tagged", "intro words\n[00:05.00]hello\nstray\n[00:06.00]world",
			[]protocol.LyricLine{L(5000, "hello"), L(6000, "world")}},
		{"no tags at all keeps the lines with time 0", "one\ntwo\n[ar:x]\nthree",
			[]protocol.LyricLine{L(0, "one"), L(0, "two"), L(0, "three")}},
		{"a tag only is an empty line", "[00:05.00]a\n[00:09.00]\n[00:12.00]b",
			[]protocol.LyricLine{L(5000, "a"), L(9000, ""), L(12000, "b")}},
		{"a bracket in the words stays", "[00:05.00][Chorus] la la",
			[]protocol.LyricLine{L(5000, "[Chorus] la la")}},
		{"carriage returns and blank lines", "[00:01.00]a\r\n\r\n[00:02.00]b\r\n",
			[]protocol.LyricLine{L(1000, "a"), L(2000, "b")}},
		{"not time tags", "[0:5]x\n[00:5]y\n[00:05.]z\n[00:05.1234]w\n[aa:bb]v\n[00:05.00",
			[]protocol.LyricLine{L(0, "[00:05.00")}},
		{"empty", "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ParseLRC(c.in); !slices.Equal(got, c.want) {
				t.Errorf("got %v\nwant %v", got, c.want)
			}
		})
	}
}

func TestParsePlain(t *testing.T) {
	got := ParsePlain("a\n\nb")
	if want := []protocol.LyricLine{L(0, "a"), L(0, ""), L(0, "b")}; !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestClean(t *testing.T) {
	long := make([]protocol.LyricLine, 500)
	for i := range long {
		long[i] = L(uint32(i+1), fmt.Sprint("line ", i))
	}
	for _, c := range []struct {
		name string
		in   []protocol.LyricLine
		want []protocol.LyricLine
	}{
		{"trims and collapses", []protocol.LyricLine{L(0, "  a \t b  c  ")}, []protocol.LyricLine{L(0, "a b c")}},
		{"removes the notes", []protocol.LyricLine{L(0, "♪ la ♫ la ♩♬"), L(0, "♪ ♫"), L(0, "end")},
			[]protocol.LyricLine{L(0, "la la"), L(0, ""), L(0, "end")}},
		{"empty edges go, middle pauses stay, never two in a row",
			[]protocol.LyricLine{L(0, ""), L(0, " "), L(0, "a"), L(0, ""), L(0, "♪"), L(0, "b"), L(0, ""), L(0, "")},
			[]protocol.LyricLine{L(0, "a"), L(0, ""), L(0, "b")}},
		{"synced lines are sorted, stable", []protocol.LyricLine{L(30, "c"), L(10, "a1"), L(10, "a2"), L(20, "b")},
			[]protocol.LyricLine{L(10, "a1"), L(10, "a2"), L(20, "b"), L(30, "c")}},
		{"unsynced lines keep their order", []protocol.LyricLine{L(0, "z"), L(0, "a")}, []protocol.LyricLine{L(0, "z"), L(0, "a")}},
		{"a zero first time among synced lines sorts first", []protocol.LyricLine{L(500, "b"), L(0, "a")},
			[]protocol.LyricLine{L(0, "a"), L(500, "b")}},
		{"nothing with text", []protocol.LyricLine{L(0, ""), L(1, "♪"), L(2, "  ")}, nil},
		{"none at all", nil, nil},
		{"at most 400", long, long[:protocol.MaxLyricLines]},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := slices.Clone(c.in)
			got := Clean(c.in)
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v\nwant %v", got, c.want)
			}
			if !slices.Equal(before, c.in) {
				t.Error("the input was changed")
			}
		})
	}
}

func TestCleanCutsAtTheLimitWithoutAnEmptyTail(t *testing.T) {
	var in []protocol.LyricLine
	for i := range protocol.MaxLyricLines - 1 {
		in = append(in, L(uint32(i+1), "x"))
	}
	in = append(in, L(1000, ""), L(1001, "past the limit"))
	got := Clean(in)
	if len(got) != protocol.MaxLyricLines-1 || got[len(got)-1].Text != "x" {
		t.Fatalf("%d lines, last %q", len(got), got[len(got)-1].Text)
	}
	if strings.Contains(fmt.Sprint(got), "past") {
		t.Fatal("kept a line past the limit")
	}
}
