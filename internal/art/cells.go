package art

import (
	"crypto/sha256"
	"slices"
)

// CellWhole is the cell number of a picture that fills its file: the playing
// cover's file, or a list cover a cell of the same picture can point at.
const CellWhole byte = 255

// SongSheetBudget is how many pool files song sheets may use in one game
// load. They count against RowCoverBudget too, so list and search covers keep
// the rest of it.
const SongSheetBudget = 80

// headerBytes is the length of a cover file's TGA header.
const headerBytes = 18

// CellRef says where a picture is: a pool file and a cell of it, or CellWhole
// for the whole file.
type CellRef struct{ File, Cell byte }

// CellState is the answer of QueueCell.
type CellState int

const (
	// CellPlaced: the picture has a place; Lookup returns it.
	CellPlaced CellState = iota
	// CellQueued: the picture waits in the open sheet, which is written when
	// it is full or flushed.
	CellQueued
	// CellRefused: the picture gets no place in this load.
	CellRefused
)

type queuedCell struct {
	key  string
	cell []byte
}

// reserved is the files the open sheet will take when it is written, so list
// covers placed meanwhile cannot use up the budget under it. An open sheet
// that is never flushed keeps its file reserved for the rest of the load, so
// whoever queues cells flushes the sheet when it has nothing more to add.
func (s *Store) reserved() int {
	if len(s.open) > 0 {
		return 1
	}
	return 0
}

// Held reports whether the store has the picture of key: a place for it, a
// registered cell, or its bytes in the open sheet.
func (s *Store) Held(key string) bool {
	if _, ok := s.cells[key]; ok {
		return true
	}
	_, ok := s.openKeys[key]
	return ok
}

// Lookup returns the place of key's picture. It is false while the picture is
// only queued.
func (s *Store) Lookup(key string) (CellRef, bool) {
	ref, ok := s.cells[key]
	return ref, ok
}

// RegisterCell records that key's picture is in cell of file, a cell the
// caller placed in a sheet of its own. A key already held is left alone.
func (s *Store) RegisterCell(key string, file, cell byte) {
	if s.Held(key) {
		return
	}
	s.cells[key] = CellRef{File: file, Cell: cell}
}

// QueueCell gives key's picture, cell as PrepareCell made it, a place in the
// running load, as a song's. A held key changes nothing. A picture that is
// already a whole file points at that file. Otherwise it joins the open sheet,
// which is started only when there is none and written when it holds
// SheetCells. A picture is refused when the game cannot see the pool, and, for
// the rest of the load, when the song sheets' share or the row budget has run
// out. A song cell is also refused, without being remembered, when it would
// join a sheet that holds no song while the song sheets' share is used up.
func (s *Store) QueueCell(key string, cell []byte) CellState {
	return s.queue(key, cell, true)
}

// QueueRowCell is QueueCell for the picture of a list row. It shares the open
// sheet with songs, but only the row budget gates it: the song sheets' share
// does not apply.
func (s *Store) QueueRowCell(key string, cell []byte) CellState {
	return s.queue(key, cell, false)
}

func (s *Store) queue(key string, cell []byte, songs bool) CellState {
	if _, ok := s.cells[key]; ok {
		return CellPlaced
	}
	if _, ok := s.openKeys[key]; ok {
		return CellQueued
	}
	if len(cell) != CellBytes || !s.live || s.mode != poolSeen {
		return CellRefused
	}
	if s.remembered(key, songs) {
		return CellRefused // before the hash: a source sends the bytes again at every ask
	}
	if file, ok := s.whole[sha256.Sum256(cell)]; ok {
		s.cells[key] = CellRef{File: file, Cell: CellWhole}
		return CellPlaced
	}
	if len(s.open) >= SheetCells {
		// A full sheet whose write failed takes nothing more until it is
		// out (SheetStuck); FlushOpenSheet is what tries the write again, so
		// the pace of the retries does not depend on how many pictures are
		// asked for.
		return CellRefused
	}
	if len(s.open) == 0 && s.refusesNewSheet(songs) {
		s.refuseNewSheet(key, songs)
		return CellRefused
	}
	if songs && len(s.open) > 0 && !s.openSongs && s.songFiles >= SongSheetBudget {
		// Joining would make the sheet count as a song sheet. Not final: the
		// sheet may be written and then the song is refused for good.
		return CellRefused
	}
	// The cell is kept: the caller reuses its buffer for the next picture.
	s.openKeys[key] = len(s.open)
	s.open = append(s.open, queuedCell{key: key, cell: slices.Clone(cell)})
	if songs {
		s.openSongs = true
	}
	if len(s.open) == SheetCells && s.writeOpen() {
		return CellPlaced
	}
	return CellQueued
}

// refusesNewSheet reports whether a cell that would start a sheet is refused
// for the rest of the load: the row budget is used up, or, for a song, its
// share of it.
func (s *Store) refusesNewSheet(songs bool) bool {
	return s.rows >= RowCoverBudget || (songs && s.songFiles >= SongSheetBudget)
}

// refuseNewSheet remembers that key's picture, which would start a sheet, is
// refused for the rest of the load. When only the song sheets' share is used
// up, the refusal is the songs' alone: the same picture may still be a row's.
func (s *Store) refuseNewSheet(key string, songs bool) {
	if songs && s.rows < RowCoverBudget {
		s.refuseSong(key)
		return
	}
	s.refuse(key)
}

// remembered reports whether key was refused for the rest of the load, for
// songs or, when songs is false, for rows.
func (s *Store) remembered(key string, songs bool) bool {
	if _, ok := s.refused[key]; ok {
		return true
	}
	if songs {
		_, ok := s.songRefused[key]
		return ok
	}
	return false
}

// Refuses reports whether a song's picture with key, not held, would be refused
// for the rest of the load: it was refused before, or the song sheets' share or
// the row budget is used up and no open sheet that holds a song has room. A
// source that knows this need not fetch the picture. It is false while the game
// must reload first and while a full sheet waits on a write, when a refusal is
// not final.
func (s *Store) Refuses(key string) bool { return s.refuses(key, true) }

// RefusesRow is Refuses for the picture of a list row, which only the row
// budget limits.
func (s *Store) RefusesRow(key string) bool { return s.refuses(key, false) }

func (s *Store) refuses(key string, songs bool) bool {
	if s.Held(key) {
		return false
	}
	if s.remembered(key, songs) {
		return true
	}
	if !s.live || s.mode != poolSeen {
		return false
	}
	if len(s.open) == 0 {
		return s.refusesNewSheet(songs)
	}
	return songs && !s.openSongs && s.songFiles >= SongSheetBudget
}

// OpenCells is how many pictures wait in the open sheet.
func (s *Store) OpenCells() int { return len(s.open) }

// SheetStuck reports whether the open sheet is full and waiting on a write
// that failed: it takes no more cells until FlushOpenSheet gets it out, so a
// refusal meanwhile is not final.
func (s *Store) SheetStuck() bool { return len(s.open) >= SheetCells }

// FlushOpenSheet writes the open sheet now, part full, and places its keys.
// It is false when no sheet is open or the write did not happen; after a
// failed write the cells stay queued, no file is spent, and the next call
// tries again. The caller sets the pace: once per answered request.
func (s *Store) FlushOpenSheet() (written bool) {
	if len(s.open) == 0 {
		return false
	}
	return s.writeOpen()
}

// writeOpen writes the open sheet and places its keys.
func (s *Store) writeOpen() bool {
	if len(s.open) == 0 || !s.live || s.mode != poolSeen {
		return false
	}
	cells := make([][]byte, len(s.open))
	for i, q := range s.open {
		cells[i] = q.cell
	}
	file, failed := s.placeCounted(Sheet(cells), true, s.openSongs)
	switch {
	case failed:
		return false
	case file == 0:
		// The pool is used up: these pictures will not get a place.
		for _, q := range s.open {
			s.refuse(q.key)
		}
	default:
		for i, q := range s.open {
			s.cells[q.key] = CellRef{File: file, Cell: byte(i)}
		}
	}
	s.open = nil
	s.openSongs = false
	clear(s.openKeys)
	return file != 0
}

// maxRefusedKeys bounds the refusals that are remembered: the keys come from
// the player's pages. A refusal past the bound is simply decided again.
const maxRefusedKeys = 4096

// refuseSong remembers that key's picture gets no place as a song's in this
// load because the song sheets' share is used up; as a row's it still may.
func (s *Store) refuseSong(key string) {
	if len(s.songRefused) < maxRefusedKeys {
		s.songRefused[key] = struct{}{}
	}
}

// refuse remembers that key's picture gets no place in this load.
func (s *Store) refuse(key string) {
	if len(s.refused) < maxRefusedKeys {
		s.refused[key] = struct{}{}
	}
}
