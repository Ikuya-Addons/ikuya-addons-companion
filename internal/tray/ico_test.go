package tray

import (
	"encoding/binary"
	"testing"
)

func mkICO(entries [][3]int) []byte { // w, h, imageOffsetMarker
	b := make([]byte, 6+16*len(entries))
	binary.LittleEndian.PutUint16(b[2:], 1)
	binary.LittleEndian.PutUint16(b[4:], uint16(len(entries)))
	off := len(b)
	for i, e := range entries {
		d := b[6+16*i:]
		d[0], d[1] = byte(e[0]), byte(e[1])
		binary.LittleEndian.PutUint16(d[6:], 32)
		binary.LittleEndian.PutUint32(d[8:], 4)
		binary.LittleEndian.PutUint32(d[12:], uint32(off))
		b = append(b, byte(e[2]), 0, 0, 0)
		off += 4
	}
	return b
}

func TestPickICOEntry(t *testing.T) {
	ico := mkICO([][3]int{{16, 16, 1}, {32, 32, 2}})
	img, err := PickICOEntry(ico, 16)
	if err != nil || len(img) != 4 || img[0] != 1 {
		t.Fatalf("%v %v", img, err)
	}
	img, _ = PickICOEntry(ico, 32)
	if img[0] != 2 {
		t.Fatal("want 32")
	}
	img, _ = PickICOEntry(ico, 20) // closer to 16 than 32
	if img[0] != 1 {
		t.Fatal("want 16 for 20")
	}
	img, _ = PickICOEntry(ico, 48)
	if img[0] != 2 {
		t.Fatal("want 32 for 48")
	}
	// width byte 0 means 256
	big := mkICO([][3]int{{0, 0, 9}, {16, 16, 1}})
	img, _ = PickICOEntry(big, 256)
	if img[0] != 9 {
		t.Fatal("256")
	}
}

func TestPickICOEntryErrors(t *testing.T) {
	good := mkICO([][3]int{{16, 16, 1}})
	cases := map[string][]byte{
		"empty":     nil,
		"short":     good[:5],
		"type":      append([]byte{0, 0, 2, 0}, good[4:]...),
		"zero":      {0, 0, 1, 0, 0, 0},
		"truncdir":  good[:10],
		"truncdata": good[:len(good)-2],
	}
	for n, b := range cases {
		if _, err := PickICOEntry(b, 16); err == nil {
			t.Errorf("%s: no error", n)
		}
	}
}
