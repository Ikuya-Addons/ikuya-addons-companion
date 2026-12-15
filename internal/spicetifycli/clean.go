package spicetifycli

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ansi matches CSI sequences (the two-character form and the single
// character U+009B) and OSC sequences (ended by BEL or ST).
var ansi = regexp.MustCompile(`(?:\x1b\[|\x{9b})[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[@-Z\\-_]`)

// Clean strips ANSI escapes, control characters and format characters (such
// as the bidirectional overrides) from program output. It
// keeps printable text and newlines; a tab becomes a space.
func Clean(out string) string {
	out = ansi.ReplaceAllString(out, "")
	out = strings.ToValidUTF8(out, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, out)
}

const maxLineBytes = 200

// LastLines returns the last n non-empty cleaned lines, each clipped to 200
// bytes on a rune boundary.
func LastLines(out string, n int) []string {
	if n <= 0 {
		return nil
	}
	var lines []string
	for line := range strings.SplitSeq(Clean(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, clip(line))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func clip(s string) string {
	if len(s) <= maxLineBytes {
		return s
	}
	cut := maxLineBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
