package art

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func solid(w, h int, c color.RGBA) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(m.Pix); i += 4 {
		m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return m
}

func pngBytes(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// cover is a prepared cover of one colour, different for every r.
func cover(t *testing.T, r byte) []byte {
	t.Helper()
	c := Prepare(pngBytes(t, solid(40, 40, color.RGBA{r, 20, 30, 255})))
	if len(c) != FileBytes {
		t.Fatalf("Prepare returned %d bytes", len(c))
	}
	return c
}

func TestPrepare(t *testing.T) {
	got := Prepare(pngBytes(t, solid(300, 200, color.RGBA{1, 2, 3, 255})))
	if len(got) != FileBytes || got[12] != Size || got[14] != Size {
		t.Fatalf("%d bytes, header % x", len(got), got[:18])
	}
	if got[18] != 3 || got[19] != 2 || got[20] != 1 || got[21] != 255 {
		t.Fatalf("first pixel % d", got[18:22])
	}
	for name, raw := range map[string][]byte{"nothing": nil, "junk": []byte("not a picture")} {
		if Prepare(raw) != nil {
			t.Fatalf("%s was prepared", name)
		}
	}
}

func TestEncodeTGA(t *testing.T) {
	m := image.NewRGBA(image.Rect(0, 0, 2, 1))
	copy(m.Pix, []byte{1, 2, 3, 255, 4, 5, 6, 255})
	got := EncodeTGA(m)
	want := []byte{
		0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0,
		2, 0, 1, 0, 32, 0x28, // 2x1, 32 bit, top-left origin, 8 alpha bits
		3, 2, 1, 255, 6, 5, 4, 255, // BGRA
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x\nwant % x", got, want)
	}
}

func TestSquareCropsTheCentreAndAverages(t *testing.T) {
	// 256 wide, 128 high: left quarter red, right quarter blue, middle green.
	// The centre square is the green part.
	m := image.NewRGBA(image.Rect(0, 0, 256, 128))
	for y := range 128 {
		for x := range 256 {
			c := color.RGBA{0, 200, 0, 255}
			if x < 64 {
				c = color.RGBA{200, 0, 0, 255}
			} else if x >= 192 {
				c = color.RGBA{0, 0, 200, 255}
			}
			m.SetRGBA(x, y, c)
		}
	}
	out := Square(m)
	if out.Bounds() != image.Rect(0, 0, Size, Size) {
		t.Fatalf("bounds %v", out.Bounds())
	}
	for _, p := range []image.Point{{0, 0}, {Size - 1, 0}, {0, Size - 1}, {Size - 1, Size - 1}, {Size / 2, Size / 2}} {
		if got := out.RGBAAt(p.X, p.Y); got != (color.RGBA{0, 200, 0, 255}) {
			t.Fatalf("pixel %v = %v", p, got)
		}
	}
}

func TestSquareAveragesWhenShrinking(t *testing.T) {
	// A 256x256 checkerboard of single pixels averages to mid grey at 128.
	m := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for y := range 256 {
		for x := range 256 {
			v := byte(0)
			if (x+y)%2 == 0 {
				v = 200
			}
			m.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	got := Square(m).RGBAAt(17, 90)
	if got != (color.RGBA{100, 100, 100, 255}) {
		t.Fatalf("got %v", got)
	}
}

func TestSquareEnlargesSmallAndOffsetImages(t *testing.T) {
	m := image.NewRGBA(image.Rect(10, 10, 13, 13)) // bounds not at the origin
	for i := 0; i < len(m.Pix); i += 4 {
		copy(m.Pix[i:], []byte{9, 8, 7, 255})
	}
	out := Square(m)
	if got := out.RGBAAt(Size-1, Size-1); got != (color.RGBA{9, 8, 7, 255}) {
		t.Fatalf("got %v", got)
	}
}

func TestSquareMakesTransparentPixelsOpaque(t *testing.T) {
	m := image.NewNRGBA(image.Rect(0, 0, 4, 4)) // fully transparent
	if a := Square(m).RGBAAt(1, 1).A; a != 255 {
		t.Fatalf("alpha %d", a)
	}
}

func TestDecode(t *testing.T) {
	src := solid(8, 8, color.RGBA{10, 20, 30, 255})
	var j bytes.Buffer
	if err := jpeg.Encode(&j, src, nil); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"png": pngBytes(t, src), "jpeg": j.Bytes()} {
		m, err := Decode(data)
		if err != nil || m.Bounds().Dx() != 8 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, data := range map[string][]byte{"empty": nil, "junk": []byte("not an image at all")} {
		if _, err := Decode(data); err == nil {
			t.Fatalf("%s decoded", name)
		}
	}
	// A header that claims an enormous picture is refused before any pixel
	// buffer is allocated.
	huge := pngBytes(t, solid(1, 1, color.RGBA{}))
	copy(huge[16:24], []byte{0, 0, 0x40, 0, 0, 0, 0x40, 0}) // 16384 x 16384
	if _, err := Decode(pngBytes(t, solid(maxSourceSide+1, 1, color.RGBA{}))); err == nil {
		t.Fatal("an image wider than the limit decoded")
	}
	if _, err := Decode(huge); err == nil {
		t.Fatal("oversized image decoded")
	}
}

// store returns a store on a fresh pool for which nonce 1 is the game's load.
func store(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "art")
	s := Open(dir)
	if _, err := s.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

// visible returns a store whose pool the game can already see under nonce.
func visible(t *testing.T, nonce uint32) (*Store, string) {
	t.Helper()
	s, dir := store(t)
	s.OnHello(nonce-1, false) // the load that was running when the pool was made
	s.OnHello(nonce, false)
	if s.NeedsReload() {
		t.Fatal("still needs a reload after a second nonce")
	}
	return s, dir
}

func TestEnsurePoolCreatesPlaceholdersOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "art")
	s := Open(dir)
	created, err := s.EnsurePool()
	if err != nil || created != PoolSize {
		t.Fatalf("created %d, %v", created, err)
	}
	first, err := os.ReadFile(filepath.Join(dir, "a001.tga"))
	if err != nil || len(first) != 18+4 {
		t.Fatalf("placeholder: %d bytes, %v", len(first), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a255.tga")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a256.tga")); err == nil {
		t.Fatal("a256 exists")
	}
	if err := os.WriteFile(filepath.Join(dir, "a001.tga"), []byte("cover"), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err = Open(dir).EnsurePool()
	if err != nil || created != 0 {
		t.Fatalf("second run created %d, %v", created, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a001.tga")); string(b) != "cover" {
		t.Fatal("an existing file was rewritten")
	}
}

func TestPoolPresentFollowsTheIndexFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "art")
	s := Open(dir)
	if s.PoolPresent() {
		t.Fatal("present before EnsurePool")
	}
	if _, err := s.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	if !s.PoolPresent() {
		t.Fatal("absent after EnsurePool")
	}
	if err := os.Remove(filepath.Join(dir, "index")); err != nil {
		t.Fatal(err)
	}
	if s.PoolPresent() {
		t.Fatal("present after the index was removed")
	}
}

func TestEnsurePoolFillsGaps(t *testing.T) {
	s, dir := visible(t, 5)
	if err := os.Remove(filepath.Join(dir, "a009.tga")); err != nil {
		t.Fatal(err)
	}
	created, err := s.EnsurePool()
	if err != nil || created != 1 {
		t.Fatalf("created %d, %v", created, err)
	}
	if !s.NeedsReload() {
		t.Fatal("a file made while the game runs needs a reload")
	}
}

func TestNewPoolNeedsADifferentNonce(t *testing.T) {
	s, _ := store(t)
	if !s.NeedsReload() {
		t.Fatal("a new pool with no hello yet does not need a reload")
	}
	s.OnHello(7, false)
	if !s.NeedsReload() || s.Slot(cover(t, 1), 1) != 0 {
		t.Fatal("the load that was running when the pool was made got a slot")
	}
	s.OnHello(7, false)
	if !s.NeedsReload() {
		t.Fatal("the same nonce again cleared the reload")
	}
	s.OnHello(8, false)
	if s.NeedsReload() {
		t.Fatal("a new nonce still needs a reload")
	}
	if got := s.Slot(cover(t, 1), 1); got != 1 {
		t.Fatalf("slot %d", got)
	}
}

func TestNeedsReloadSurvivesARestart(t *testing.T) {
	s, dir := store(t)
	s2 := Open(dir) // restarted before any hello
	if _, err := s2.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	if !s2.NeedsReload() {
		t.Fatal("restart forgot the new pool")
	}
	s2.OnHello(7, false)
	s3 := Open(dir) // restarted again, same game load
	s3.EnsurePool()
	s3.OnHello(7, false)
	if !s3.NeedsReload() || s3.Slot(cover(t, 1), 1) != 0 {
		t.Fatal("restart forgot which load cannot see the pool")
	}
	s3.OnHello(9, false)
	if s3.NeedsReload() || s3.Slot(cover(t, 1), 1) != 1 {
		t.Fatal("a reload did not enable art")
	}
	_ = s
}

func TestSlotsAreHandedOutInOrderAndReusedPerImage(t *testing.T) {
	s, dir := visible(t, 5)
	a, b := cover(t, 1), cover(t, 2)
	if got := s.Slot(a, 1); got != 1 {
		t.Fatalf("first %d", got)
	}
	if got := s.Slot(a, 1); got != 1 {
		t.Fatalf("same generation %d", got)
	}
	if got := s.Slot(b, 2); got != 2 {
		t.Fatalf("second %d", got)
	}
	if got := s.Slot(a, 3); got != 1 {
		t.Fatalf("first again %d", got)
	}
	if got := s.Slot(nil, 4); got != 0 {
		t.Fatalf("no cover %d", got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "a002.tga"))
	if err != nil || len(data) != 18+Size*Size*4 {
		t.Fatalf("a002: %d bytes, %v", len(data), err)
	}
	if data[18] != 30 || data[19] != 20 || data[20] != 2 || data[21] != 255 {
		t.Fatalf("a002 first pixel % d", data[18:22])
	}
}

func TestUndecodableCoverIsNoArtAndCostsNoSlot(t *testing.T) {
	s, _ := visible(t, 5)
	if got := s.Slot([]byte("junk"), 1); got != 0 {
		t.Fatalf("junk %d", got)
	}
	if got := s.Slot(cover(t, 1), 2); got != 1 {
		t.Fatalf("next %d", got)
	}
}

func TestNewNonceStartsAgainSameNonceContinues(t *testing.T) {
	s, dir := visible(t, 5)
	s.Slot(cover(t, 1), 1)
	s.Slot(cover(t, 2), 2)
	s.OnHello(5, false) // relink, same load
	if got := s.Slot(cover(t, 3), 3); got != 3 {
		t.Fatalf("after a relink %d", got)
	}

	r := Open(dir) // the companion restarted, the game did not reload
	if _, err := r.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	r.OnHello(5, false)
	if got := r.Slot(cover(t, 1), 1); got != 4 {
		t.Fatalf("after a restart a cached slot was reused: %d", got)
	}

	r.OnHello(6, false) // /reload
	if got := r.Slot(cover(t, 9), 2); got != 1 {
		t.Fatalf("after a reload %d", got)
	}
}

func TestPoolRunsOut(t *testing.T) {
	s, _ := visible(t, 5)
	for i := 1; i <= PoolSize; i++ {
		m := solid(4, 4, color.RGBA{byte(i), byte(i >> 8), 77, 255})
		if got := s.Slot(Prepare(pngBytes(t, m)), uint64(i)); got != byte(i) {
			t.Fatalf("cover %d got slot %d", i, got)
		}
	}
	if got := s.Slot(cover(t, 200), 999); got != 0 {
		t.Fatalf("cover 256 got slot %d", got)
	}
	if got := s.Slot(Prepare(pngBytes(t, solid(4, 4, color.RGBA{3, 0, 77, 255}))), 1000); got != 3 {
		t.Fatalf("a known cover got slot %d", got)
	}
}

func TestBeforeAnyHelloThereIsNoSlot(t *testing.T) {
	s, dir := visible(t, 5)
	r := Open(dir)
	r.EnsurePool()
	if got := r.Slot(cover(t, 1), 1); got != 0 {
		t.Fatalf("slot %d with no hello", got)
	}
	_ = s
}

func TestCorruptIndexIsTreatedAsANewPool(t *testing.T) {
	s, dir := visible(t, 5)
	s.Slot(cover(t, 1), 1)
	if err := os.WriteFile(filepath.Join(dir, indexName), []byte("\x00garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := Open(dir)
	r.EnsurePool()
	r.OnHello(5, false)
	// What the game has cached is unknown, so this load gets no art.
	if !r.NeedsReload() || r.Slot(cover(t, 2), 1) != 0 {
		t.Fatal("art enabled on an unreadable index")
	}
	r.OnHello(6, false)
	if r.NeedsReload() || r.Slot(cover(t, 2), 1) != 1 {
		t.Fatal("a reload did not recover")
	}
}

func TestWriteFailureGivesNoSlotAndIsRetried(t *testing.T) {
	s, dir := visible(t, 5)
	path := filepath.Join(dir, "a001.tga")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil { // a directory cannot be written as a file
		t.Fatal(err)
	}
	if got := s.Slot(cover(t, 1), 1); got != 0 {
		t.Fatalf("slot %d for an unwritten file", got)
	}
	if s.Err() == nil {
		t.Fatal("no error reported")
	}
	if s.Err() != nil {
		t.Fatal("the error was reported twice")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// The same cover is tried again after a while, not on every call.
	for i := 1; i < retryAfter; i++ {
		if got := s.Slot(cover(t, 1), 1); got != 0 {
			t.Fatalf("retried on call %d", i)
		}
	}
	if got := s.Slot(cover(t, 1), 1); got != 1 {
		t.Fatalf("not retried: slot %d", got)
	}
	if got := s.Slot(cover(t, 1), 1); got != 1 {
		t.Fatalf("not kept: slot %d", got)
	}
}

func TestTwoGameClientsNeverShareAFileTheyHaveShown(t *testing.T) {
	s, dir := visible(t, 5)
	s.Slot(cover(t, 1), 1) // client A is shown file 1
	s.OnHello(9, false)    // the link moves to client B
	if got := s.Slot(cover(t, 2), 2); got != 1 {
		t.Fatalf("client B: slot %d", got)
	}
	s.OnHello(5, false) // and back to A, which still has its old file 1 cached
	if got := s.Slot(cover(t, 3), 3); got != 2 {
		t.Fatalf("client A was given a file it has already shown: slot %d", got)
	}
	// Even the picture A was first shown gets a new file: file 1 now holds B's.
	if got := s.Slot(cover(t, 1), 4); got != 3 {
		t.Fatalf("client A: slot %d", got)
	}
	r := Open(dir) // both counts survive a restart
	r.EnsurePool()
	r.OnHello(9, false)
	if got := r.Slot(cover(t, 4), 1); got != 2 {
		t.Fatalf("client B after a restart: slot %d", got)
	}
	r.OnHello(5, false)
	if got := r.Slot(cover(t, 5), 2); got != 4 {
		t.Fatalf("client A after a restart: slot %d", got)
	}
}

func TestOnlyTheNewestLoadsAreRemembered(t *testing.T) {
	s, dir := visible(t, 5)
	for n := uint32(100); n < 100+maxLoads+4; n++ {
		s.OnHello(n, false)
		s.Slot(cover(t, 1), uint64(n))
	}
	data, err := os.ReadFile(filepath.Join(dir, indexName))
	if err != nil || bytes.Count(data, []byte("\n")) != 1+maxLoads {
		t.Fatalf("index has %d lines, %v", bytes.Count(data, []byte("\n")), err)
	}
	if r := Open(dir); r.NeedsReload() {
		t.Fatal("the index did not read back")
	}
}

func TestALoadKnownToHaveSeenThePoolNeedsNoReload(t *testing.T) {
	s, dir := store(t)
	s.OnHello(7, true)
	if s.NeedsReload() || s.Slot(cover(t, 1), 1) != 1 {
		t.Fatal("art off for a load that saw the pool")
	}
	if Open(dir).NeedsReload() {
		t.Fatal("not remembered")
	}
}

func TestPlaceGivesTheSameFileForTheSameBytes(t *testing.T) {
	s, dir := visible(t, 5)
	a, b := cover(t, 1), cover(t, 2)
	fa, fb := s.Place(a), s.Place(b)
	if fa == 0 || fb == 0 || fa == fb {
		t.Fatalf("files %d %d", fa, fb)
	}
	if again := s.Place(append([]byte(nil), a...)); again != fa {
		t.Fatalf("same bytes got file %d, want %d", again, fa)
	}
	got, err := os.ReadFile(filepath.Join(dir, "a001.tga"))
	if err != nil || !bytes.Equal(got, a) {
		t.Fatalf("file 1 holds the wrong picture: %v", err)
	}
}

func TestPlaceRefusesWhatIsNotACoverOrCannotBeSeen(t *testing.T) {
	s, _ := store(t)
	if got := s.Place(cover(t, 1)); got != 0 {
		t.Fatalf("before any hello: %d", got)
	}
	s.OnHello(1, false) // the blind load
	if got := s.Place(cover(t, 1)); got != 0 {
		t.Fatalf("blind load: %d", got)
	}
	v, _ := visible(t, 5)
	if got := v.Place([]byte("not a prepared cover")); got != 0 {
		t.Fatalf("junk: %d", got)
	}
	if got := v.Place(nil); got != 0 {
		t.Fatalf("nil: %d", got)
	}
}

func TestPlaceStopsAtTheRowBudgetAndTheBudgetResetsWithTheLoad(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range RowCoverBudget {
		if s.Place(cover(t, byte(i))) == 0 {
			t.Fatalf("row %d refused inside the budget", i)
		}
	}
	over := cover(t, byte(RowCoverBudget))
	if got := s.Place(over); got != 0 {
		t.Fatalf("past the budget: file %d", got)
	}
	// A picture that already has a file is still answered.
	if got := s.Place(cover(t, 0)); got == 0 {
		t.Fatal("a placed picture was refused after the budget ran out")
	}
	s.OnHello(6, true)
	if got := s.Place(over); got == 0 {
		t.Fatal("the budget did not reset for a new load")
	}
}

func TestPlaceNeverTakesTheTrackCoverAway(t *testing.T) {
	s, _ := visible(t, 5)
	for i := range RowCoverBudget {
		s.Place(cover(t, byte(i)))
	}
	track := cover(t, 200)
	if got := s.Slot(track, 1); got == 0 {
		t.Fatal("the playing cover was refused after the row budget ran out")
	}
	// A picture placed for the track is reused by a row at no cost.
	if s.Place(track) == 0 {
		t.Fatal("a row could not reuse the track's file")
	}
}

// Only a missing index counts as a missing pool: any other lookup error is
// not proof the folder was replaced.
func TestPoolPresentIsFalseOnlyForAMissingIndex(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs a name the file system rejects without saying the file is missing")
	}
	dir := filepath.Join(t.TempDir(), "a*b")
	if _, err := os.Lstat(filepath.Join(dir, indexName)); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Skipf("lookup error %v is not the kind this test needs", err)
	}
	if !Open(dir).PoolPresent() {
		t.Fatal("an unreadable lookup counted as a missing pool")
	}
}
