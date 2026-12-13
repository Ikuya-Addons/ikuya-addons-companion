// Package tray is the notification-area icon and its menu, written directly
// on Win32. The pure helpers (tooltip truncation, ICO parsing) are
// platform-independent so they can be tested anywhere.
package tray

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"
)

// TooltipMax is how many UTF-16 units a NOTIFYICONDATA tooltip holds, leaving
// room for the terminating NUL (szTip is 128 units).
const TooltipMax = 127

// TruncateTooltip shortens s to at most TooltipMax UTF-16 units on a rune
// boundary, ending with an ellipsis when it had to cut.
func TruncateTooltip(s string) string {
	units := 0
	for _, r := range s {
		units += len(utf16.Encode([]rune{r}))
	}
	if units <= TooltipMax {
		return s
	}
	budget := TooltipMax - 1 // the ellipsis is one unit
	out := make([]rune, 0, 64)
	used := 0
	for _, r := range s {
		w := len(utf16.Encode([]rune{r}))
		if used+w > budget {
			break
		}
		out = append(out, r)
		used += w
	}
	return string(out) + "…"
}

// PickICOEntry returns the image data of the .ico directory entry whose width
// is closest to want (ties go to the larger). The data is what
// CreateIconFromResourceEx expects (a BMP DIB or a PNG).
func PickICOEntry(ico []byte, want int) ([]byte, error) {
	if len(ico) < 6 {
		return nil, errors.New("tray: ico too short")
	}
	if binary.LittleEndian.Uint16(ico[0:]) != 0 || binary.LittleEndian.Uint16(ico[2:]) != 1 {
		return nil, errors.New("tray: not an ico file")
	}
	n := int(binary.LittleEndian.Uint16(ico[4:]))
	if n == 0 {
		return nil, errors.New("tray: ico has no images")
	}
	if len(ico) < 6+16*n {
		return nil, errors.New("tray: ico directory truncated")
	}
	best, bestW, bestDiff := -1, 0, 0
	for i := 0; i < n; i++ {
		w := int(ico[6+16*i])
		if w == 0 {
			w = 256
		}
		d := w - want
		if d < 0 {
			d = -d
		}
		if best < 0 || d < bestDiff || (d == bestDiff && w > bestW) {
			best, bestW, bestDiff = i, w, d
		}
	}
	e := ico[6+16*best:]
	size := int(binary.LittleEndian.Uint32(e[8:]))
	off := int(binary.LittleEndian.Uint32(e[12:]))
	if size <= 0 || off < 6+16*n || off > len(ico) || size > len(ico)-off {
		return nil, errors.New("tray: ico image out of range")
	}
	return ico[off : off+size], nil
}

// truncateUTF16 shortens s so its UTF-16 encoding is at most max units. A
// surrogate pair that would be split is dropped whole. max <= 0 gives "".
func truncateUTF16(s string, max int) string {
	if max <= 0 {
		return ""
	}
	used := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if used+w > max {
			return s[:i]
		}
		used += w
	}
	return s
}
