package art

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
// every UI reload and game start. The nonces and their next unused files are
// kept on disk, so a restart of this program does not reuse a file a running
// game has already shown and cached.
//
// A Store is not safe for concurrent use.
type Store struct {
	dir string

	mode  int
	blind uint32

	// loads are the game loads that were given files, the linked one first.
	// Each keeps its own count: two game clients share the folder, and a file
	// one of them has shown must not be rewritten for it when the link comes
	// back from the other.
	loads []load

	live  bool // a hello arrived since Open: loads[0] is the running load
	rows  int  // files newly handed out to rows and song sheets in the running load
	known map[[sha256.Size]byte]byte
	// whole holds the pixels (a file without its header) of every single
	// cover file this load wrote, so a cell of the same picture can point at
	// that file instead of taking a cell of its own.
	whole map[[sha256.Size]byte]byte

	cells    map[string]CellRef // keys with a place: written sheets and registered cells
	open     []queuedCell       // the sheet being filled, in cell order
	openKeys map[string]int     // the keys of open, with their place in it
	refused  map[string]struct{}
	// songRefused holds the keys refused only as songs, for the share.
	songRefused map[string]struct{}
	openSongs   bool // the open sheet holds a song's cell
	songFiles   int  // files song sheets took in the running load

	haveGen bool
	gen     uint64
	cur     byte
	wait    int // calls still to skip before a failed write is tried again

	err error
}

// load is one game load and the next file it has not been shown.
type load struct {
	nonce uint32
	next  int // 1..PoolSize+1
}

// maxLoads bounds the remembered loads. Every UI reload leaves one behind, so
// the oldest are dropped.
const maxLoads = 16

// retryAfter is how many Slot calls a cover whose file could not be written
// waits before the write is tried again.
const retryAfter = 40

const indexVersion = 2

// RowCoverBudget is how many pool files list-row covers may use in one game
// load. The rest of the pool stays for the playing track's cover, which is
// never refused because of row covers.
const RowCoverBudget = 120

// Open returns the store for dir, the art folder inside the addon's folder.
// Nothing is written until EnsurePool. A missing or unreadable index is read
// as a new pool, which keeps covers off until the game reloads.
func Open(dir string) *Store {
	s := &Store{
		dir: dir, mode: poolNew,
		known:       map[[sha256.Size]byte]byte{},
		whole:       map[[sha256.Size]byte]byte{},
		cells:       map[string]CellRef{},
		openKeys:    map[string]int{},
		refused:     map[string]struct{}{},
		songRefused: map[string]struct{}{},
	}
	data, err := os.ReadFile(filepath.Join(dir, indexName))
	if err != nil {
		return s
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	var version, mode int
	var blind uint32
	if n, err := fmt.Sscanf(lines[0], "wowify-art %d %d %x", &version, &mode, &blind); err != nil || n != 3 ||
		version != indexVersion || mode < poolNew || mode > poolSeen || len(lines)-1 > maxLoads {
		return s
	}
	var loads []load
	for _, line := range lines[1:] {
		var l load
		if n, err := fmt.Sscanf(line, "%x %d", &l.nonce, &l.next); err != nil || n != 2 || l.next < 1 || l.next > PoolSize+1 {
			return s
		}
		loads = append(loads, l)
	}
	s.mode, s.blind, s.loads = mode, blind, loads
	return s
}

func (s *Store) save() error {
	var b strings.Builder
	fmt.Fprintf(&b, "wowify-art %d %d %08x\n", indexVersion, s.mode, s.blind)
	for _, l := range s.loads {
		fmt.Fprintf(&b, "%08x %d\n", l.nonce, l.next)
	}
	return os.WriteFile(filepath.Join(s.dir, indexName), []byte(b.String()), 0o644)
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

// PoolPresent reports whether the pool's index file exists. It is one file
// lookup, no listing: a folder replaced by an addon manager loses the index
// with the rest, and EnsurePool then makes the pool again.
func (s *Store) PoolPresent() bool {
	_, err := os.Lstat(filepath.Join(s.dir, indexName))
	// Only a file that is not there counts as missing: another lookup error
	// (access denied, a sharing violation) says nothing about the folder.
	return !errors.Is(err, fs.ErrNotExist)
}

// OnHello tells the store which game load is linked. sawPool says the caller
// knows this load began after the pool existed; without that the store works
// it out from the nonces: the load that was running when the pool was made
// cannot see it, the next different one can.
func (s *Store) OnHello(nonce uint32, sawPool bool) {
	changed := !s.live
	s.live = true
	switch {
	case sawPool:
		if s.mode != poolSeen {
			s.mode, changed = poolSeen, true
		}
	case s.mode == poolNew:
		s.mode, s.blind, changed = poolBlind, nonce, true
	case s.mode == poolBlind && nonce != s.blind:
		s.mode, changed = poolSeen, true
	}
	if len(s.loads) == 0 || s.loads[0].nonce != nonce {
		// A load seen before goes on from its own count. Which picture is in
		// which of its files is not kept, so the pictures are forgotten.
		l := load{nonce: nonce, next: 1}
		for i, old := range s.loads {
			if old.nonce == nonce {
				l = old
				s.loads = append(s.loads[:i], s.loads[i+1:]...)
				break
			}
		}
		s.loads = append([]load{l}, s.loads...)
		if len(s.loads) > maxLoads {
			s.loads = s.loads[:maxLoads]
		}
		clear(s.known)
		clear(s.whole)
		clear(s.cells)
		clear(s.openKeys)
		clear(s.refused)
		clear(s.songRefused)
		s.open = nil
		s.openSongs = false
		s.rows, s.songFiles = 0, 0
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

// Slot returns the file number that holds cover, the bytes Prepare made,
// writing them first if this load has not shown that picture yet. gen names
// the cover: the work is done once per value, and a repeat returns the same
// answer. The result is 0, no cover, when there is none, when it is not a
// prepared cover, when it cannot be written, when the pool is used up, or when
// the running game cannot see the pool.
func (s *Store) Slot(cover []byte, gen uint64) byte {
	if !s.live || s.mode != poolSeen {
		return 0
	}
	if s.haveGen && gen == s.gen {
		if s.wait == 0 {
			return s.cur
		}
		if s.wait--; s.wait > 0 {
			return 0
		}
	}
	s.haveGen, s.gen, s.wait = true, gen, 0
	var failed bool
	s.cur, failed = s.place(cover)
	if failed {
		s.wait = retryAfter
	}
	return s.cur
}

// place returns the file for cover. failed is set when a file could not be
// written, which is worth another try later; the other reasons for 0 are not.
func (s *Store) place(cover []byte) (file byte, failed bool) {
	if len(cover) != FileBytes && len(cover) != SheetBytes {
		return 0, false
	}
	key := sha256.Sum256(cover)
	if slot, ok := s.known[key]; ok {
		return slot, false
	}
	cur := &s.loads[0]
	if cur.next > PoolSize {
		return 0, false
	}
	slot := cur.next
	// The file first, then the index, then the answer: a slot is never named
	// before its picture is complete, and never forgotten once it was named.
	if err := os.WriteFile(s.path(slot), cover, 0o644); err != nil {
		s.err = err
		return 0, true
	}
	cur.next = slot + 1
	if err := s.save(); err != nil {
		// Not named, because the index does not record it; and spent, so a
		// later picture cannot land in a file this one may already be in.
		s.err = err
		return 0, true
	}
	s.known[key] = byte(slot)
	if len(cover) == FileBytes {
		s.whole[sha256.Sum256(cover[headerBytes:])] = byte(slot)
	}
	return byte(slot), false
}

// Place returns the file that holds cover, the bytes Prepare or Sheet made,
// for a list row. The same picture gets the same file again at no cost, whether a row or
// the playing track put it there first. It is 0 when the picture is not a
// prepared cover, when the running game cannot see the pool, when the pool is
// used up, when RowCoverBudget new files have gone to rows and song sheets in
// this load (an open song sheet counts as one, so it never loses its file to
// a row), or when the file could not be written (the caller asks again later).
func (s *Store) Place(cover []byte) byte {
	if !s.live || s.mode != poolSeen || (len(cover) != FileBytes && len(cover) != SheetBytes) {
		return 0
	}
	if slot, ok := s.known[sha256.Sum256(cover)]; ok {
		return slot
	}
	if s.rows+s.reserved() >= RowCoverBudget {
		return 0
	}
	file, _ := s.placeCounted(cover, true, false)
	return file
}

// placeCounted is place for the callers that spend the load's file budget:
// a file newly written counts against the row budget (rowsToo) and against
// the song sheets' share (songs). A picture that already has a file costs
// nothing. The caller has checked the budget.
func (s *Store) placeCounted(cover []byte, rowsToo, songs bool) (file byte, failed bool) {
	if !s.live || s.mode != poolSeen {
		return 0, false
	}
	if slot, ok := s.known[sha256.Sum256(cover)]; ok {
		return slot, false
	}
	file, failed = s.place(cover)
	if file != 0 {
		if rowsToo {
			s.rows++
		}
		if songs {
			s.songFiles++
		}
	}
	return file, failed
}
