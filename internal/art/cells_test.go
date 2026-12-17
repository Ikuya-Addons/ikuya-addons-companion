package art

import (
	"bytes"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

// cellN is a cell of its own colour for every n.
func cellN(n int) []byte {
	return solidCell(color.RGBA{R: byte(n), G: byte(n >> 8), B: 7})
}

func keyN(n int) string { return fmt.Sprintf("k%d", n) }

// queueN queues cells from..to-1 under their own keys and returns the states.
func queueN(s *Store, from, to int) []CellState {
	var out []CellState
	for n := from; n < to; n++ {
		out = append(out, s.QueueCell(keyN(n), cellN(n)))
	}
	return out
}

func fileOf(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("a%03d.tga", n)) }

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestQueueCellSharesOneCellPerKey(t *testing.T) {
	s, dir := visible(t, 5)
	if got := s.QueueCell("a", cellN(1)); got != CellQueued {
		t.Fatalf("first: %v", got)
	}
	if got := s.QueueCell("a", cellN(1)); got != CellQueued {
		t.Fatalf("second, still queued: %v", got)
	}
	if _, ok := s.Lookup("a"); ok {
		t.Fatal("a queued key has a cell")
	}
	if !s.FlushOpenSheet() {
		t.Fatal("flush wrote nothing")
	}
	ref, ok := s.Lookup("a")
	if !ok || ref.File != 1 || ref.Cell != 0 {
		t.Fatalf("lookup after flush: %v %v", ref, ok)
	}
	if got := s.QueueCell("a", cellN(1)); got != CellPlaced {
		t.Fatalf("third, placed: %v", got)
	}
	if s.FlushOpenSheet() {
		t.Fatal("a held key opened a second sheet")
	}
	if _, err := os.Stat(fileOf(dir, 2)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, fileOf(dir, 2)); len(got) == SheetBytes {
		t.Fatal("a second file was written")
	}
}

func TestSheetIsWrittenWhenSixteenAreQueued(t *testing.T) {
	s, dir := visible(t, 5)
	states := queueN(s, 0, SheetCells-1)
	for _, st := range states {
		if st != CellQueued {
			t.Fatalf("state %v before the sheet is full", st)
		}
	}
	if got := readFile(t, fileOf(dir, 1)); len(got) == SheetBytes {
		t.Fatal("written before it was full")
	}
	if got := s.QueueCell(keyN(SheetCells-1), cellN(SheetCells-1)); got != CellPlaced {
		t.Fatalf("16th: %v", got)
	}
	cells := make([][]byte, SheetCells)
	for i := range cells {
		cells[i] = cellN(i)
	}
	if !bytes.Equal(readFile(t, fileOf(dir, 1)), Sheet(cells)) {
		t.Fatal("file 1 is not the sheet of the sixteen cells")
	}
	for i := range SheetCells {
		ref, ok := s.Lookup(keyN(i))
		if !ok || ref != (CellRef{File: 1, Cell: byte(i)}) {
			t.Fatalf("key %d: %v %v", i, ref, ok)
		}
	}
	if got := s.QueueCell(keyN(SheetCells), cellN(SheetCells)); got != CellQueued {
		t.Fatalf("17th: %v", got)
	}
	if !s.FlushOpenSheet() {
		t.Fatal("no second sheet")
	}
	ref, _ := s.Lookup(keyN(SheetCells))
	if ref != (CellRef{File: 2, Cell: 0}) {
		t.Fatalf("17th cell: %v", ref)
	}
}

func TestNoSecondSheetWhilePartFullOneHasRoom(t *testing.T) {
	s, dir := visible(t, 5)
	queueN(s, 0, 5)
	if s.songFiles != 0 || len(s.open) != 5 {
		t.Fatalf("files %d, open %d", s.songFiles, len(s.open))
	}
	s.QueueCell(keyN(5), cellN(5))
	if s.songFiles != 0 || len(s.open) != 6 {
		t.Fatalf("files %d, open %d", s.songFiles, len(s.open))
	}
	if got := readFile(t, fileOf(dir, 1)); len(got) == SheetBytes {
		t.Fatal("a file was written")
	}
}

func TestFlushWritesPartFullOnceAndNeverAgain(t *testing.T) {
	s, dir := visible(t, 5)
	if s.FlushOpenSheet() {
		t.Fatal("flushed nothing")
	}
	queueN(s, 0, 5)
	if !s.FlushOpenSheet() {
		t.Fatal("not flushed")
	}
	cells := make([][]byte, 5)
	for i := range cells {
		cells[i] = cellN(i)
	}
	first := readFile(t, fileOf(dir, 1))
	if !bytes.Equal(first, Sheet(cells)) {
		t.Fatal("part-full sheet is not the sheet of its cells")
	}
	if pixelOf(first, 5) != [3]byte{} {
		t.Fatal("an empty cell is not black")
	}
	if s.FlushOpenSheet() {
		t.Fatal("second flush wrote again")
	}
	if got := s.QueueCell("later", cellN(100)); got != CellQueued {
		t.Fatalf("next cell: %v", got)
	}
	if !s.FlushOpenSheet() {
		t.Fatal("new sheet not written")
	}
	if ref, _ := s.Lookup("later"); ref.File != 2 {
		t.Fatalf("later cell went to file %d", ref.File)
	}
	if !bytes.Equal(readFile(t, fileOf(dir, 1)), first) {
		t.Fatal("the first sheet changed")
	}
}

func pixelOf(sheet []byte, n int) [3]byte {
	return pixel(sheet, (n%SheetSide)*CellSize+1, (n/SheetSide)*CellSize+1)
}

func TestHeldCoversQueuedAndPlaced(t *testing.T) {
	s, _ := visible(t, 5)
	if s.Held("a") {
		t.Fatal("unknown key held")
	}
	s.QueueCell("a", cellN(1))
	if !s.Held("a") {
		t.Fatal("queued key not held")
	}
	s.FlushOpenSheet()
	if !s.Held("a") {
		t.Fatal("placed key not held")
	}
	s.RegisterCell("b", 9, 2)
	if !s.Held("b") {
		t.Fatal("registered key not held")
	}
	if s.Held("c") {
		t.Fatal("other key held")
	}
}

func TestSongSheetsStopAtTheirShare(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range SongSheetBudget * SheetCells {
		if got := s.QueueCell(keyN(i), cellN(i)); got == CellRefused {
			t.Fatalf("cell %d refused inside the budget", i)
		}
	}
	if s.songFiles != SongSheetBudget {
		t.Fatalf("song files %d", s.songFiles)
	}
	n := SongSheetBudget * SheetCells
	if got := s.QueueCell(keyN(n), cellN(n)); got != CellRefused {
		t.Fatalf("past the share: %v", got)
	}
	if _, ok := s.Lookup(keyN(0)); !ok {
		t.Fatal("a placed key was lost")
	}
	if got := s.QueueCell(keyN(0), cellN(0)); got != CellPlaced {
		t.Fatalf("placed key answered %v", got)
	}
	for i := range RowCoverBudget - SongSheetBudget {
		if s.Place(cover(t, byte(i))) == 0 {
			t.Fatalf("list cover %d refused though only the song share is used", i)
		}
	}
	if s.Place(cover(t, 250)) != 0 {
		t.Fatal("list covers went past the whole budget")
	}
}

func TestBudgetIsSharedWithRowCovers(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range 100 {
		if s.Place(cover(t, byte(i))) == 0 {
			t.Fatalf("row cover %d", i)
		}
	}
	for i := range 20 * SheetCells {
		if got := s.QueueCell(keyN(i), cellN(i)); got == CellRefused {
			t.Fatalf("cell %d refused with room left", i)
		}
	}
	n := 20 * SheetCells
	if got := s.QueueCell(keyN(n), cellN(n)); got != CellRefused {
		t.Fatalf("past the shared budget: %v", got)
	}

	full, _ := visible(t, 5)
	for i := range RowCoverBudget {
		full.Place(cover(t, byte(i)))
	}
	if got := full.QueueCell("a", cellN(1)); got != CellRefused {
		t.Fatalf("with nothing left: %v", got)
	}
}

func TestOpenSheetKeepsItsFileAgainstRowCovers(t *testing.T) {
	s, dir := visible(t, 5)
	for i := range RowCoverBudget - 1 {
		s.Place(cover(t, byte(i)))
	}
	s.QueueCell("a", cellN(1))
	if s.Place(cover(t, 200)) != 0 {
		t.Fatal("a row cover took the file the open sheet needs")
	}
	if !s.FlushOpenSheet() {
		t.Fatal("the open sheet lost its file")
	}
	if len(readFile(t, fileOf(dir, RowCoverBudget))) != SheetBytes {
		t.Fatal("sheet not in the last budgeted file")
	}
}

func TestRefusedKeyIsNotQueuedAgain(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range RowCoverBudget {
		s.Place(cover(t, byte(i)))
	}
	if got := s.QueueCell("a", cellN(1)); got != CellRefused {
		t.Fatalf("%v", got)
	}
	if s.Held("a") || len(s.open) != 0 {
		t.Fatal("a refused key was queued")
	}
	if got := s.QueueCell("a", cellN(1)); got != CellRefused {
		t.Fatalf("again: %v", got)
	}
	if _, ok := s.refused["a"]; !ok {
		t.Fatal("refusal not remembered")
	}
}

func TestPlayingCoverFileIsReusedForTheSamePicture(t *testing.T) {
	s, dir := visible(t, 5)
	raw := pngBytes(t, solid(300, 200, color.RGBA{R: 40, G: 90, B: 160, A: 255}))
	file := s.Slot(Prepare(raw), 1)
	if file == 0 {
		t.Fatal("no slot")
	}
	cell := PrepareCell(raw)
	if got := s.QueueCell("a", cell); got != CellPlaced {
		t.Fatalf("%v", got)
	}
	ref, ok := s.Lookup("a")
	if !ok || ref != (CellRef{File: file, Cell: CellWhole}) {
		t.Fatalf("lookup: %v %v", ref, ok)
	}
	if s.FlushOpenSheet() || len(s.open) != 0 {
		t.Fatal("something was queued")
	}
	if got := readFile(t, fileOf(dir, int(file)+1)); len(got) == SheetBytes || len(got) == FileBytes {
		t.Fatal("a new file was written")
	}
	// A different picture is not mistaken for it.
	other := PrepareCell(pngBytes(t, solid(300, 200, color.RGBA{R: 41, G: 90, B: 160, A: 255})))
	if got := s.QueueCell("b", other); got != CellQueued {
		t.Fatalf("other picture: %v", got)
	}
}

func TestPlacedCoverFromAListIsReusedToo(t *testing.T) {
	s, _ := visible(t, 5)
	raw := pngBytes(t, solid(64, 64, color.RGBA{R: 1, G: 2, B: 3, A: 255}))
	file := s.Place(Prepare(raw))
	if got := s.QueueCell("a", PrepareCell(raw)); got != CellPlaced {
		t.Fatalf("%v", got)
	}
	if ref, _ := s.Lookup("a"); ref != (CellRef{File: file, Cell: CellWhole}) {
		t.Fatalf("%v", ref)
	}
}

func TestRegisteredListCellIsReused(t *testing.T) {
	s, dir := visible(t, 5)
	s.RegisterCell("k", 7, 3)
	if got := s.QueueCell("k", cellN(1)); got != CellPlaced {
		t.Fatalf("%v", got)
	}
	if ref, ok := s.Lookup("k"); !ok || ref != (CellRef{File: 7, Cell: 3}) {
		t.Fatalf("%v %v", ref, ok)
	}
	if s.FlushOpenSheet() || len(readFile(t, fileOf(dir, 1))) == SheetBytes {
		t.Fatal("something was written")
	}
	s.RegisterCell("k", 8, 1)
	if ref, _ := s.Lookup("k"); ref.File != 7 {
		t.Fatal("a held key was overwritten")
	}
	s.QueueCell("q", cellN(2))
	s.RegisterCell("q", 9, 9)
	if _, ok := s.Lookup("q"); ok {
		t.Fatal("a queued key was registered over")
	}
}

func TestFailedFlushKeepsTheQueueAndSpendsNoFile(t *testing.T) {
	s, dir := visible(t, 5)
	queueN(s, 0, 5)
	path := fileOf(dir, 1)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	next := s.loads[0].next
	if s.FlushOpenSheet() {
		t.Fatal("flushed into a directory")
	}
	if s.Err() == nil {
		t.Fatal("no error reported")
	}
	if s.loads[0].next != next || s.songFiles != 0 || len(s.open) != 5 {
		t.Fatalf("next %d, files %d, open %d", s.loads[0].next, s.songFiles, len(s.open))
	}
	if !s.Held("k0") {
		t.Fatal("queue lost")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// The next flush is the retry, with no pause in between.
	if !s.FlushOpenSheet() {
		t.Fatal("not retried at the next flush")
	}
	if ref, ok := s.Lookup("k4"); !ok || ref != (CellRef{File: 1, Cell: 4}) {
		t.Fatalf("%v %v", ref, ok)
	}
}

func TestSheetThatKeepsFailingSpendsNoFileAndIsAttemptedOncePerFlush(t *testing.T) {
	s, dir := visible(t, 5)
	queueN(s, 0, 5)
	path := fileOf(dir, 1)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	next := s.loads[0].next
	for i := range 3 {
		if s.FlushOpenSheet() {
			t.Fatalf("flush %d wrote into a directory", i)
		}
		if s.Err() == nil {
			t.Fatalf("flush %d: no error, so no attempt was made", i)
		}
		if s.Err() != nil {
			t.Fatalf("flush %d tried more than once", i)
		}
		if s.loads[0].next != next || s.songFiles != 0 || len(s.open) != 5 {
			t.Fatalf("flush %d: next %d, files %d, open %d", i, s.loads[0].next, s.songFiles, len(s.open))
		}
	}
}

func TestFullSheetThatCannotBeWrittenTakesNoMoreCells(t *testing.T) {
	s, dir := visible(t, 5)
	path := fileOf(dir, 1)
	os.Remove(path)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	queueN(s, 0, SheetCells)
	if len(s.open) != SheetCells {
		t.Fatalf("open %d", len(s.open))
	}
	if !s.SheetStuck() {
		t.Fatal("a full sheet waiting on its write is not reported stuck")
	}
	for range 10 {
		if got := s.QueueCell("extra", cellN(99)); got != CellRefused {
			t.Fatalf("%v", got)
		}
	}
	if _, ok := s.refused["extra"]; ok {
		t.Fatal("a transient refusal was remembered")
	}
	if s.Held("extra") || len(s.open) != SheetCells {
		t.Fatal("the cell was kept")
	}
	// Once the write goes through the sheet is not stuck and takes cells again.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !s.FlushOpenSheet() || s.SheetStuck() {
		t.Fatal("the sheet is still stuck after a good write")
	}
	if got := s.QueueCell("extra", cellN(99)); got != CellQueued {
		t.Fatalf("after the write: %v", got)
	}
}

func TestOnlyAFullSheetIsStuck(t *testing.T) {
	s, _ := visible(t, 5)
	if s.SheetStuck() {
		t.Fatal("stuck with no open sheet")
	}
	queueN(s, 0, 5)
	if s.SheetStuck() {
		t.Fatal("a part-full sheet is stuck")
	}
	queueN(s, 5, SheetCells) // written at 16
	if s.SheetStuck() {
		t.Fatal("a written sheet is stuck")
	}
}

func TestNewLoadClearsTheTable(t *testing.T) {
	s, dir := visible(t, 5)
	raw := pngBytes(t, solid(300, 200, color.RGBA{R: 40, G: 90, B: 160, A: 255}))
	if s.Slot(Prepare(raw), 1) == 0 {
		t.Fatal("no slot for the playing cover")
	}
	queueN(s, 0, SheetCells) // file 2, placed
	queueN(s, 20, 23)        // open
	s.RegisterCell("registered", 9, 1)
	s.refused["refused"] = struct{}{}
	if len(s.known) == 0 || len(s.whole) == 0 || len(s.cells) == 0 || len(s.open) == 0 || len(s.openKeys) == 0 {
		t.Fatal("the setup left something empty")
	}

	s.OnHello(6, true)
	if len(s.known) != 0 || len(s.whole) != 0 || len(s.cells) != 0 || len(s.open) != 0 || len(s.openKeys) != 0 ||
		len(s.refused) != 0 || s.songFiles != 0 || s.rows != 0 {
		t.Fatalf("a new load kept state: known %d, whole %d, cells %d, open %d, openKeys %d, refused %d, song files %d, rows %d",
			len(s.known), len(s.whole), len(s.cells), len(s.open), len(s.openKeys), len(s.refused), s.songFiles, s.rows)
	}
	for _, key := range []string{keyN(0), keyN(20), "registered", "refused"} {
		if s.Held(key) {
			t.Fatalf("%s survived a new load", key)
		}
	}
	// The old playing cover's file is not this load's: its picture is queued.
	if got := s.QueueCell("playing", PrepareCell(raw)); got != CellQueued {
		t.Fatalf("a whole file of the old load was pointed at: %v", got)
	}
	// A refusal and a failed write of the old load do not hold this one back.
	if !s.FlushOpenSheet() {
		t.Fatal("the first flush of the new load was held back")
	}
	ref, ok := s.Lookup("playing")
	if !ok || ref.File != 1 {
		t.Fatalf("the new load starts from its own count: %v %v", ref, ok)
	}
	if !bytes.Equal(readFile(t, fileOf(dir, 1)), Sheet([][]byte{PrepareCell(raw)})) {
		t.Fatal("the new load's sheet holds cells of the old one")
	}
	// Back to the first load: it goes on from its own count.
	s.OnHello(5, true)
	s.QueueCell(keyN(40), cellN(40))
	s.FlushOpenSheet()
	if ref, _ := s.Lookup(keyN(40)); ref.File != 3 {
		t.Fatalf("returned load reused a shown file: %d", ref.File)
	}
}

func TestSheetOfKnownPicturesCostsNoFile(t *testing.T) {
	s, _ := visible(t, 5)
	queueN(s, 0, SheetCells)
	used, rows := s.songFiles, s.rows
	for n := range SheetCells {
		key := "again" + keyN(n)
		if got := s.QueueCell(key, cellN(n)); got == CellRefused {
			t.Fatalf("cell %d refused", n)
		}
	}
	if s.songFiles != used || s.rows != rows {
		t.Fatalf("files %d -> %d, rows %d -> %d", used, s.songFiles, rows, s.rows)
	}
	for n := range SheetCells {
		if ref, ok := s.Lookup("again" + keyN(n)); !ok || ref != (CellRef{File: 1, Cell: byte(n)}) {
			t.Fatalf("cell %d: %v %v", n, ref, ok)
		}
	}
}

func TestUsedUpPoolRefusesTheOpenSheet(t *testing.T) {
	s, _ := visible(t, 5)
	s.loads[0].next = PoolSize + 1
	if got := s.QueueCell("a", cellN(1)); got != CellQueued {
		t.Fatalf("%v", got)
	}
	if s.FlushOpenSheet() {
		t.Fatal("flushed with no file left")
	}
	if _, ok := s.refused["a"]; !ok || s.Held("a") || len(s.open) != 0 {
		t.Fatal("the pictures of a sheet that cannot be written were kept")
	}
	if got := s.QueueCell("a", cellN(1)); got != CellRefused {
		t.Fatalf("%v", got)
	}
}

func TestPoolNotSeenRefuses(t *testing.T) {
	s, dir := store(t)
	if got := s.QueueCell("a", cellN(1)); got != CellRefused {
		t.Fatalf("before hello: %v", got)
	}
	s.OnHello(1, false)
	if got := s.QueueCell("a", cellN(1)); got != CellRefused {
		t.Fatalf("blind: %v", got)
	}
	if s.Held("a") || s.FlushOpenSheet() {
		t.Fatal("something was queued")
	}
	if len(readFile(t, fileOf(dir, 1))) == SheetBytes {
		t.Fatal("written")
	}
	s.OnHello(2, false)
	if got := s.QueueCell("a", cellN(1)); got != CellQueued {
		t.Fatalf("seen: %v", got)
	}
}

func TestMalformedCellIsRefused(t *testing.T) {
	s, _ := visible(t, 5)
	if got := s.QueueCell("a", []byte{1, 2, 3}); got != CellRefused {
		t.Fatalf("%v", got)
	}
	if got := s.QueueCell("a", nil); got != CellRefused {
		t.Fatalf("%v", got)
	}
	if s.Held("a") {
		t.Fatal("held")
	}
}

func TestRefusesSaysWhenAPictureCannotBePlaced(t *testing.T) {
	s, _ := visible(t, 5)
	if s.Refuses("a") {
		t.Fatal("refuses with the whole budget left")
	}
	// A part-full sheet takes more cells while its file is reserved.
	s.QueueCell("a", cellN(1))
	if s.Refuses("b") {
		t.Fatal("refuses with room in the open sheet")
	}
	s.FlushOpenSheet()
	for i := range SongSheetBudget * SheetCells {
		s.QueueCell(keyN(1000+i), cellN(1000+i))
	}
	if s.songFiles != SongSheetBudget {
		t.Fatalf("song files %d", s.songFiles)
	}
	if !s.Refuses("new") {
		t.Fatal("takes a picture past the song share")
	}
	if s.Refuses("a") {
		t.Fatal("a placed key is never refused")
	}
}

func TestRefusesIsNotFinalWhileTheGameMustReload(t *testing.T) {
	s, _ := store(t)
	if s.Refuses("a") {
		t.Fatal("refuses before the game saw the pool")
	}
}

func TestRefusesWhenTheRowBudgetIsUsedUp(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range RowCoverBudget {
		s.Place(cover(t, byte(i)))
	}
	if !s.Refuses("a") {
		t.Fatal("the row budget is used up")
	}
}

func TestRefusedKeysAreRememberedOnlyUpToABound(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range RowCoverBudget {
		s.Place(cover(t, byte(i)))
	}
	for i := range maxRefusedKeys + 10 {
		if got := s.QueueCell(keyN(i), cellN(i)); got != CellRefused {
			t.Fatalf("key %d: %v", i, got)
		}
	}
	if len(s.refused) != maxRefusedKeys {
		t.Fatalf("%d refused keys remembered, want %d", len(s.refused), maxRefusedKeys)
	}
}
