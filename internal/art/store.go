package art

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
)

// PoolSize is the number of cover files. The state message names one in a
// single byte, with 0 meaning no cover.
const PoolSize = 255

// DirName is the pool's folder inside the addon's folder.
const DirName = "art"

const indexName = "index"

// What the running game can see of the pool.
const (
	// poolNew: files were created and no game load has said hello since. The
	// load that says hello first was already running, so it cannot see them.
	poolNew = iota
	// poolBlind: the load with nonce blind cannot see the pool.
	poolBlind
	// poolSeen: every load from now on has the whole pool.
	poolSeen
)

// Store hands out pool files. A file is written at most once per game load:
// the load is named by the nonce of the addon's hello, which is new after
// every UI reload and game start. The nonce and the next unused file are kept
// on disk, so a restart of this program does not reuse a file the running game
// has already shown and cached.
//
// A Store is not safe for concurrent use.
type Store struct {
	dir string

	mode  int
	blind uint32

	haveNonce bool
	nonce     uint32
	next      int // next unused file, 1..PoolSize+1

	live  bool // a hello arrived since Open: nonce is the running load
	known map[[sha256.Size]byte]byte

	haveGen bool
	gen     uint64
	cur     byte

	err error
}

// Open returns the store for dir, the art folder inside the addon's folder.
// Nothing is written until EnsurePool. A missing or unreadable index is read
// as a new pool, which keeps covers off until the game reloads.
func Open(dir string) *Store {
	s := &Store{dir: dir, mode: poolNew, next: 1, known: map[[sha256.Size]byte]byte{}}
	data, err := os.ReadFile(filepath.Join(dir, indexName))
	if err != nil {
		return s
	}
	var version, mode, have, next int
	var blind, nonce uint32
	n, err := fmt.Sscanf(string(data), "wowify-art %d %d %x %d %x %d", &version, &mode, &blind, &have, &nonce, &next)
	if err != nil || n != 6 || version != 1 || mode < poolNew || mode > poolSeen || next < 1 || next > PoolSize+1 {
		return s
	}
	s.mode, s.blind, s.haveNonce, s.nonce, s.next = mode, blind, have == 1, nonce, next
	return s
}

func (s *Store) save() error {
	have := 0
	if s.haveNonce {
		have = 1
	}
	line := fmt.Sprintf("wowify-art 1 %d %08x %d %08x %d\n", s.mode, s.blind, have, s.nonce, s.next)
	return os.WriteFile(filepath.Join(s.dir, indexName), []byte(line), 0o644)
}

func (s *Store) path(slot int) string {
	return filepath.Join(s.dir, fmt.Sprintf("a%03d.tga", slot))
}

// EnsurePool creates the folder and every missing cover file as a 1x1
// placeholder, and reports how many it created. Existing files are left alone.
// Files created now are invisible to a game that is already running.
func (s *Store) EnsurePool() (created int, err error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return 0, err
	}
	placeholder := EncodeTGA(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	for slot := 1; slot <= PoolSize; slot++ {
		p := s.path(slot)
		if _, err := os.Lstat(p); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return created, err
		}
		if err := os.WriteFile(p, placeholder, 0o644); err != nil {
			return created, err
		}
		created++
	}
	if created > 0 {
		s.mode = poolNew
		s.haveGen = false
	}
	// Written even when nothing was created: a pool whose index was lost is
	// recorded as new, so the next start does not have to guess again.
	return created, s.save()
}

// OnHello tells the store which game load is running.
func (s *Store) OnHello(nonce uint32) {
	changed := !s.live
	s.live = true
	switch {
	case s.mode == poolNew:
		s.mode, s.blind, changed = poolBlind, nonce, true
	case s.mode == poolBlind && nonce != s.blind:
		s.mode, changed = poolSeen, true
	}
	if !s.haveNonce || nonce != s.nonce {
		s.haveNonce, s.nonce, s.next = true, nonce, 1
		clear(s.known)
		changed = true
	}
	if !changed {
		return
	}
	s.haveGen = false
	if err := s.save(); err != nil {
		s.err = err
	}
}

// NeedsReload reports whether the game has to reload its UI before covers can
// be shown.
func (s *Store) NeedsReload() bool { return s.mode != poolSeen }

// Err returns the file error met since the last call, or nil.
func (s *Store) Err() error {
	err := s.err
	s.err = nil
	return err
}

// Slot returns the file number that holds cover, a JPEG or PNG, writing it
// first if this load has not shown that picture yet. gen names the cover: the
// work is done once per value, and a repeat returns the same answer. The
// result is 0, no cover, when there is none, when it cannot be decoded or
// written, when the pool is used up, or when the running game cannot see the
// pool.
func (s *Store) Slot(cover []byte, gen uint64) byte {
	if !s.live || s.mode != poolSeen {
		return 0
	}
	if s.haveGen && gen == s.gen {
		return s.cur
	}
	s.haveGen, s.gen = true, gen
	s.cur = s.place(cover)
	return s.cur
}

func (s *Store) place(cover []byte) byte {
	if len(cover) == 0 {
		return 0
	}
	m, err := Decode(cover)
	if err != nil {
		return 0
	}
	sq := Square(m)
	key := sha256.Sum256(sq.Pix)
	if slot, ok := s.known[key]; ok {
		return slot
	}
	if s.next > PoolSize {
		return 0
	}
	slot := s.next
	// The file first, then the index, then the answer: a slot is never named
	// before its picture is complete, and never forgotten once it was named.
	if err := os.WriteFile(s.path(slot), EncodeTGA(sq), 0o644); err != nil {
		s.err = err
		return 0
	}
	s.next = slot + 1
	if err := s.save(); err != nil {
		// The file may be half replaced, so the slot is spent either way.
		s.err = err
		return 0
	}
	s.known[key] = byte(slot)
	return byte(slot)
}
