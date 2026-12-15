//go:build ignore

// genicon makes the program's icon resource from icon.ico, so that Explorer,
// the taskbar and the settings window show the WoWify mark. icon.ico is a copy
// of logos/wowify.ico at the repository root.
//
// It writes rsrc_windows_amd64.syso, an object file holding one .rsrc section
// that the Go linker puts into the exe: every picture of the .ico as an icon
// resource, and one icon group, id 1, that lists them. Nothing else is in it.
//
// Run from this folder after icon.ico changes: go run genicon.go
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
)

const (
	rtIcon      = 3
	rtGroupIcon = 14
	groupID     = 1
	langEnUS    = 0x0409

	machineAMD64    = 0x8664
	relAMD64Addr32N = 3          // an address relative to the image base
	sectionFlags    = 0x40000040 // initialised data, readable
	subdirectory    = 0x80000000
)

// picture is one image of the .ico: its directory fields and its bytes.
type picture struct {
	width, height, colours, reserved byte
	planes, bits                     uint16
	data                             []byte
}

func readICO(b []byte) ([]picture, error) {
	if len(b) < 6 || binary.LittleEndian.Uint16(b[0:]) != 0 || binary.LittleEndian.Uint16(b[2:]) != 1 {
		return nil, fmt.Errorf("not an .ico file")
	}
	n := int(binary.LittleEndian.Uint16(b[4:]))
	if n == 0 || len(b) < 6+16*n {
		return nil, fmt.Errorf("bad .ico directory")
	}
	var out []picture
	for i := 0; i < n; i++ {
		e := b[6+16*i:]
		size := int(binary.LittleEndian.Uint32(e[8:]))
		off := int(binary.LittleEndian.Uint32(e[12:]))
		if size <= 0 || off < 6+16*n || off+size > len(b) {
			return nil, fmt.Errorf("picture %d is out of range", i)
		}
		out = append(out, picture{
			width: e[0], height: e[1], colours: e[2], reserved: e[3],
			planes: binary.LittleEndian.Uint16(e[4:]), bits: binary.LittleEndian.Uint16(e[6:]),
			data: b[off : off+size],
		})
	}
	return out, nil
}

// groupData is the icon group: the .ico directory with each picture named by
// its resource id instead of its place in the file.
func groupData(pics []picture) []byte {
	var g bytes.Buffer
	le := func(v any) { _ = binary.Write(&g, binary.LittleEndian, v) }
	le(uint16(0))
	le(uint16(1))
	le(uint16(len(pics)))
	for i, p := range pics {
		g.Write([]byte{p.width, p.height, p.colours, p.reserved})
		le(p.planes)
		le(p.bits)
		le(uint32(len(p.data)))
		le(uint16(i + 1))
	}
	return g.Bytes()
}

// section builds the resource section and returns it with the offsets, inside
// it, of every field that holds an address the linker has to fill in.
//
// The layout is the usual three levels (type, then id, then language), then
// the data entries, then the data:
//
//	root: icon, icon group
//	  icon: 1..n            icon group: 1
//	    one language each     one language
func section(pics []picture) (sec []byte, relocs []uint32) {
	n := len(pics)
	const dirHead, dirEntry, dataEntry = 16, 8, 16
	offRoot := 0
	offIcons := offRoot + dirHead + 2*dirEntry
	offGroups := offIcons + dirHead + n*dirEntry
	offLangs := offGroups + dirHead + dirEntry // n+1 language directories follow
	langSize := dirHead + dirEntry
	offEntries := offLangs + (n+1)*langSize
	offData := offEntries + (n+1)*dataEntry

	blobs := make([][]byte, 0, n+1)
	for _, p := range pics {
		blobs = append(blobs, p.data)
	}
	blobs = append(blobs, groupData(pics))

	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	dir := func(ids int) {
		le(uint32(0)) // characteristics
		le(uint32(0)) // time
		le(uint32(0)) // version
		le(uint16(0)) // entries with a name
		le(uint16(ids))
	}

	dir(2)
	le(uint32(rtIcon))
	le(uint32(subdirectory | offIcons))
	le(uint32(rtGroupIcon))
	le(uint32(subdirectory | offGroups))

	dir(n)
	for i := 0; i < n; i++ {
		le(uint32(i + 1))
		le(uint32(subdirectory | (offLangs + i*langSize)))
	}

	dir(1)
	le(uint32(groupID))
	le(uint32(subdirectory | (offLangs + n*langSize)))

	for i := 0; i <= n; i++ {
		dir(1)
		le(uint32(langEnUS))
		le(uint32(offEntries + i*dataEntry))
	}

	at := offData
	for _, blob := range blobs {
		relocs = append(relocs, uint32(b.Len()))
		le(uint32(at)) // the linker adds where the section ends up
		le(uint32(len(blob)))
		le(uint32(0)) // code page
		le(uint32(0)) // reserved
		at += (len(blob) + 7) &^ 7
	}
	for _, blob := range blobs {
		b.Write(blob)
		b.Write(make([]byte, (8-len(blob)%8)%8))
	}
	return b.Bytes(), relocs
}

// object wraps the section in a COFF object file with one symbol (the
// section) and one relocation for each address.
func object(sec []byte, relocs []uint32) []byte {
	const fileHead, sectionHead, relocSize = 20, 40, 10
	offSection := fileHead + sectionHead
	offRelocs := offSection + len(sec)
	offSymbols := offRelocs + len(relocs)*relocSize

	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }

	le(uint16(machineAMD64))
	le(uint16(1)) // sections
	le(uint32(0)) // time: fixed, so the file is the same every run
	le(uint32(offSymbols))
	le(uint32(1)) // symbols
	le(uint16(0)) // no optional header
	le(uint16(0)) // characteristics

	b.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	le(uint32(0)) // virtual size
	le(uint32(0)) // virtual address
	le(uint32(len(sec)))
	le(uint32(offSection))
	le(uint32(offRelocs))
	le(uint32(0)) // line numbers
	le(uint16(len(relocs)))
	le(uint16(0))
	le(uint32(sectionFlags))

	b.Write(sec)

	for _, r := range relocs {
		le(r)
		le(uint32(0)) // symbol 0, the section
		le(uint16(relAMD64Addr32N))
	}

	b.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	le(uint32(0))  // value
	le(uint16(1))  // section 1
	le(uint16(0))  // type
	b.WriteByte(3) // static
	b.WriteByte(0) // no auxiliary records

	le(uint32(4)) // an empty string table is its own four-byte length
	return b.Bytes()
}

func main() {
	ico, err := os.ReadFile("icon.ico")
	if err == nil {
		var pics []picture
		if pics, err = readICO(ico); err == nil {
			sec, relocs := section(pics)
			err = os.WriteFile("rsrc_windows_amd64.syso", object(sec, relocs), 0o644)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "genicon:", err)
		os.Exit(1)
	}
}
