//go:build ignore

// genicon writes icon.ico: a dark rounded square with a gold ring and a gold
// dot, 16x16 and 32x32, 32-bit. Original artwork. Run: go run genicon.go
package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
)

// pixel returns BGRA for the point (x,y) in a size x size icon, supersampled.
func pixel(x, y, size int) (b, g, r, a uint8) {
	const ss = 4
	var sb, sg, sr, sa float64
	for j := 0; j < ss; j++ {
		for i := 0; i < ss; i++ {
			fx := (float64(x) + (float64(i)+0.5)/ss) / float64(size)
			fy := (float64(y) + (float64(j)+0.5)/ss) / float64(size)
			pr, pg, pb, pa := sample(fx, fy)
			sr += pr * pa
			sg += pg * pa
			sb += pb * pa
			sa += pa
		}
	}
	n := float64(ss * ss)
	if sa > 0 {
		return uint8(sb / sa), uint8(sg / sa), uint8(sr / sa), uint8(255 * sa / n)
	}
	return 0, 0, 0, 0
}

// sample works in unit coordinates.
func sample(x, y float64) (r, g, b, a float64) {
	// rounded square, corner radius 0.2
	const rad = 0.2
	dx := math.Max(math.Abs(x-0.5)-(0.5-rad), 0)
	dy := math.Max(math.Abs(y-0.5)-(0.5-rad), 0)
	if math.Hypot(dx, dy) > rad {
		return 0, 0, 0, 0
	}
	d := math.Hypot(x-0.5, y-0.5)
	if (d > 0.27 && d < 0.39) || d < 0.1 {
		return 0xC9, 0xA2, 0x27, 1 // gold ring and dot
	}
	return 0x1B, 0x1A, 0x22, 1 // dark
}

func image(size int) []byte {
	var buf bytes.Buffer
	w := func(v any) { binary.Write(&buf, binary.LittleEndian, v) }
	w(uint32(40))
	w(int32(size))
	w(int32(size * 2)) // XOR + AND mask
	w(uint16(1))
	w(uint16(32))
	w(uint32(0))
	w(uint32(0))
	w(int32(0))
	w(int32(0))
	w(uint32(0))
	w(uint32(0))
	for y := size - 1; y >= 0; y-- {
		for x := 0; x < size; x++ {
			b, g, r, a := pixel(x, y, size)
			buf.Write([]byte{b, g, r, a})
		}
	}
	stride := ((size + 31) / 32) * 4
	buf.Write(make([]byte, stride*size)) // AND mask: all zero, alpha rules
	return buf.Bytes()
}

func main() {
	sizes := []int{16, 32}
	var imgs [][]byte
	for _, s := range sizes {
		imgs = append(imgs, image(s))
	}
	var out bytes.Buffer
	w := func(v any) { binary.Write(&out, binary.LittleEndian, v) }
	w(uint16(0))
	w(uint16(1))
	w(uint16(len(sizes)))
	off := 6 + 16*len(sizes)
	for i, s := range sizes {
		out.Write([]byte{byte(s), byte(s), 0, 0})
		w(uint16(1))
		w(uint16(32))
		w(uint32(len(imgs[i])))
		w(uint32(off))
		off += len(imgs[i])
	}
	for _, im := range imgs {
		out.Write(im)
	}
	if err := os.WriteFile("icon.ico", out.Bytes(), 0o644); err != nil {
		panic(err)
	}
}
