// Package lyrics finds the lyrics of the playing song for the game. It wraps
// the media player the engine reads: the wrapped player's state carries a
// lyrics revision and its list answers the game's lyrics requests, from
// memory, while the lines are fetched in the background from the Spotify
// extension and, when the user allows it, from lrclib.net.
package lyrics

import (
	"slices"
	"sort"
	"strings"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// symbols are the music notes some lyrics put in front of or between lines.
const symbols = "♪♫♩♬"

// Clean turns lines from any source into what is kept and sent: each text is
// trimmed, its runs of whitespace collapsed and the music notes removed;
// synced lines (any time above 0) are put in time order, keeping the order of
// equal times; empty lines at the start and the end are dropped and two empty
// lines in a row become one (an empty line in the middle is a pause); at most
// protocol.MaxLyricLines lines remain. It returns nil when no line has text.
// The result does not share memory with lines.
func Clean(lines []protocol.LyricLine) []protocol.LyricLine {
	out := make([]protocol.LyricLine, 0, min(len(lines), protocol.MaxLyricLines))
	for _, ln := range lines {
		out = append(out, protocol.LyricLine{TimeMs: ln.TimeMs, Text: cleanLine(ln.Text)})
	}
	if slices.ContainsFunc(out, func(l protocol.LyricLine) bool { return l.TimeMs > 0 }) {
		sort.SliceStable(out, func(i, j int) bool { return out[i].TimeMs < out[j].TimeMs })
	}
	kept := out[:0]
	for _, ln := range out {
		if ln.Text == "" && (len(kept) == 0 || kept[len(kept)-1].Text == "") {
			continue
		}
		kept = append(kept, ln)
		if len(kept) == protocol.MaxLyricLines {
			break
		}
	}
	for len(kept) > 0 && kept[len(kept)-1].Text == "" {
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 0 {
		return nil
	}
	return slices.Clip(kept)
}

func cleanLine(s string) string {
	if strings.ContainsAny(s, symbols) {
		s = strings.Map(func(r rune) rune {
			if strings.ContainsRune(symbols, r) {
				return -1
			}
			return r
		}, s)
	}
	return strings.Join(strings.Fields(s), " ")
}

// ParseLRC reads LRC text: lines that start with one or more time tags
// ([mm:ss], [mm:ss.x], [mm:ss.xx] or [mm:ss.xxx]) followed by the words, one
// line per tag. Lines that start with another tag ([ar:...], [length:...])
// are skipped. When some lines have time tags and some do not, those without
// are dropped; when none has, every line is kept with time 0. The result is
// not cleaned (see Clean).
func ParseLRC(text string) []protocol.LyricLine {
	var tagged, plain []protocol.LyricLine
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		var times []uint32
		rest := line
		meta := false
		for strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				break
			}
			ms, ok := parseTimeTag(rest[1:end])
			if !ok {
				meta = len(times) == 0
				break
			}
			times = append(times, ms)
			rest = rest[end+1:]
		}
		switch {
		case meta:
		case len(times) == 0:
			plain = append(plain, protocol.LyricLine{Text: line})
		default:
			for _, ms := range times {
				tagged = append(tagged, protocol.LyricLine{TimeMs: ms, Text: rest})
			}
		}
	}
	if len(tagged) > 0 {
		return tagged
	}
	return plain
}

// parseTimeTag reads "mm:ss" with an optional fraction of one to three digits
// into milliseconds.
func parseTimeTag(s string) (uint32, bool) {
	mins, rest, ok := strings.Cut(s, ":")
	if !ok || mins == "" || len(mins) > 4 {
		return 0, false
	}
	secs, frac, hasFrac := strings.Cut(rest, ".")
	if len(secs) != 2 || (hasFrac && (len(frac) == 0 || len(frac) > 3)) {
		return 0, false
	}
	m, ok := digits(mins)
	if !ok {
		return 0, false
	}
	sec, ok := digits(secs)
	if !ok {
		return 0, false
	}
	ms := 0
	if hasFrac {
		f, ok := digits(frac)
		if !ok {
			return 0, false
		}
		for range 3 - len(frac) {
			f *= 10
		}
		ms = f
	}
	return uint32(m*60000 + sec*1000 + ms), true
}

func digits(s string) (int, bool) {
	n := 0
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

// ParsePlain splits plain lyrics into lines, all with time 0. The result is
// not cleaned (see Clean).
func ParsePlain(text string) []protocol.LyricLine {
	var out []protocol.LyricLine
	for raw := range strings.SplitSeq(text, "\n") {
		out = append(out, protocol.LyricLine{Text: raw})
	}
	return out
}
