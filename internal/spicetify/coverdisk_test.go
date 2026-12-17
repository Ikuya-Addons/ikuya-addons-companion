package spicetify

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// fakeCover is a small JPEG of one shade, as the extension would send.
func fakeCover(shade byte) []byte {
	m := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for i := 0; i < len(m.Pix); i += 4 {
		m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = shade, 40, 90, 255
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, nil); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// noisyCover is a JPEG with texture, of a size and decoding cost like a real
// cover's.
func noisyCover(seed int64) []byte {
	r := rand.New(rand.NewSource(seed))
	m := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := range 128 {
		for x := range 128 {
			i := m.PixOffset(x, y)
			m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = byte(x*2+r.Intn(60)), byte(y*2+r.Intn(60)), byte(r.Intn(256)), 255
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 85}); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func newDisk(t *testing.T) (*diskCovers, *[]string) {
	t.Helper()
	var logs []string
	d := newDiskCovers(filepath.Join(t.TempDir(), "covers"), time.Now, func(f string, a ...any) {
		logs = append(logs, fmt.Sprintf(f, a...))
	})
	return d, &logs
}

func coverFiles(t *testing.T, d *diskCovers) []string {
	t.Helper()
	es, err := os.ReadDir(d.dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestDiskCoverRoundTripKeepsTheOriginalBytes(t *testing.T) {
	d, _ := newDisk(t)
	if _, err := os.Stat(d.dir); err == nil {
		t.Fatal("the folder exists before a write")
	}
	if d.load("spotify:playlist:a", "aaaaaaaaaaaa") != nil {
		t.Fatal("a hit from nothing")
	}
	raw := fakeCover(7)
	d.store("spotify:playlist:a", "aaaaaaaaaaaa", raw)
	if got := d.load("spotify:playlist:a", "aaaaaaaaaaaa"); !bytes.Equal(got, raw) {
		t.Fatalf("round trip: %d bytes, want %d", len(got), len(raw))
	}
	if d.load("spotify:playlist:a", "bbbbbbbbbbbb") != nil || d.load("spotify:playlist:b", "aaaaaaaaaaaa") != nil {
		t.Fatal("another key or address hit")
	}
	for _, n := range coverFiles(t, d) {
		if !strings.HasSuffix(n, coverExt) || strings.Contains(n, "spotify") {
			t.Fatalf("unexpected file %q", n)
		}
	}
	// Without a key, or with nothing or too much to keep, nothing is written.
	d.store("spotify:playlist:c", "", raw)
	d.store("spotify:playlist:c", "cccccccccccc", nil)
	d.store("spotify:playlist:c", "cccccccccccc", make([]byte, maxCoverBytes+1))
	if n := len(coverFiles(t, d)); n != 1 {
		t.Fatalf("%d files", n)
	}
}

func TestDiskCoverOldPreparedFileIsDeletedOnAMeet(t *testing.T) {
	d, _ := newDisk(t)
	d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	name := d.name("u", "aaaaaaaaaaaa")
	if err := os.WriteFile(name, make([]byte, art.FileBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if d.load("u", "aaaaaaaaaaaa") != nil {
		t.Fatal("a prepared-size file was used")
	}
	if _, err := os.Stat(name); err == nil {
		t.Fatal("the old file stays")
	}
}

func TestDiskCoverTouchedOnlyWhenADayOld(t *testing.T) {
	d, _ := newDisk(t)
	d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	name := d.name("u", "aaaaaaaaaaaa")
	mtime := func() time.Time {
		fi, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime()
	}
	fresh := time.Now().Add(-time.Hour)
	_ = os.Chtimes(name, fresh, fresh)
	d.load("u", "aaaaaaaaaaaa")
	if !mtime().Equal(fresh) {
		t.Fatal("a recent hit touched the file")
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(name, old, old)
	d.load("u", "aaaaaaaaaaaa")
	if time.Since(mtime()) > time.Minute {
		t.Fatal("an old hit left the file untouched")
	}
}

func TestDiskCoverPruneKeepsTheMostRecentlyUsed(t *testing.T) {
	was, wasBytes := maxDiskCovers, maxDiskBytes
	maxDiskCovers, maxDiskBytes = 5, 1<<40
	t.Cleanup(func() { maxDiskCovers, maxDiskBytes = was, wasBytes })
	d, _ := newDisk(t)
	raw := fakeCover(1)
	base := time.Now().Add(-100 * time.Hour)
	for i := range 5 {
		uri := fmt.Sprint("u", i)
		d.store(uri, "aaaaaaaaaaaa", raw)
		at := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(d.name(uri, "aaaaaaaaaaaa"), at, at)
	}
	d.store("u5", "aaaaaaaaaaaa", raw) // now 6 files: the oldest goes
	if d.load("u0", "aaaaaaaaaaaa") != nil {
		t.Fatal("the least recently used file was kept")
	}
	for _, u := range []string{"u1", "u2", "u3", "u4", "u5"} {
		if d.load(u, "aaaaaaaaaaaa") == nil {
			t.Fatalf("%s was dropped", u)
		}
	}
	// The byte limit counts too.
	maxDiskCovers, maxDiskBytes = 100, int64(2*len(raw))
	d.Prune()
	if n := len(coverFiles(t, d)); n != 2 {
		t.Fatalf("%d files under a two file byte limit", n)
	}
}

func TestDiskCoverPruneClearsInvalidAndTemporaryFiles(t *testing.T) {
	d, _ := newDisk(t)
	d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	junk := map[string][]byte{
		"old" + coverExt:   make([]byte, art.FileBytes),
		"empty" + coverExt: nil,
		"left.tmp":         []byte("half a write"),
	}
	for n, c := range junk {
		_ = os.WriteFile(filepath.Join(d.dir, n), c, 0o600)
	}
	d.Prune()
	if got := coverFiles(t, d); len(got) != 1 {
		t.Fatalf("files after prune: %v", got)
	}
}

func TestDiskCoverUnwritableFolderLogsOnceAndDegrades(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	d := newDiskCovers(filepath.Join(blocker, "covers"), time.Now, func(f string, a ...any) {
		logs = append(logs, fmt.Sprintf(f, a...))
	})
	for range 3 {
		d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	}
	if len(logs) != 1 {
		t.Fatalf("logs: %v", logs)
	}
	if d.load("u", "aaaaaaaaaaaa") != nil {
		t.Fatal("a hit from an unusable folder")
	}
	var none *diskCovers
	none.store("u", "aaaaaaaaaaaa", fakeCover(1))
	none.Prune()
	if none.load("u", "aaaaaaaaaaaa") != nil || newDiskCovers("", time.Now, nil) != nil {
		t.Fatal("no folder must mean no cache")
	}
}

func TestParseLibraryCoverKey(t *testing.T) {
	row := func(extra string) string {
		return `{"items":[{"kind":"playlist","name":"x","uri":"spotify:playlist:1",` + extra + `}]}`
	}
	for _, c := range []struct{ extra, want string }{
		{`"art":true,"ck":"0123456789ab"`, "0123456789ab"},
		{`"art":true,"ck":"0123456789AB"`, ""},
		{`"art":true,"ck":"0123456789a"`, ""},
		{`"art":true,"ck":"../../etc/pass"`, ""},
		{`"art":false,"ck":"0123456789ab"`, ""},
		{`"art":true`, ""},
	} {
		items, err := parseLibrary(row(c.extra))
		if err != nil || items[0].ck != c.want {
			t.Errorf("%s: %q %v", c.extra, items[0].ck, err)
		}
	}
}

// ckRows are n playlists with art and identities.
func ckRows(n int, ckOf func(int) string) []libItem {
	out := rows(n, "spotify:playlist:k")
	for i := range out {
		out[i].art = true
		out[i].ck = ckOf(i)
	}
	return out
}

func sameCK(i int) string { return fmt.Sprintf("%012x", i+1) }

// diskSource is a Source with a cover folder; its spawn counts the goroutines.
func diskSource(t testing.TB, dir string, spawned *atomic.Int32) (*Source, *session) {
	t.Helper()
	src := newSource(time.Now, func(f func()) bool { spawned.Add(1); go f(); return true })
	src.disk = newDiskCovers(dir, time.Now, nil)
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{})
	return src, sess
}

func (s *Source) idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.covers.loading) == 0
}

func TestLibraryLoadsKnownCoversFromDiskAndFetchesTheRest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	warm := newDiskCovers(dir, time.Now, nil)
	var msgRows []map[string]any
	for i := range 20 {
		uri := fmt.Sprint("spotify:playlist:k", i)
		r := artRow("playlist", fmt.Sprint("P", i), uri)
		r["ck"] = sameCK(i)
		msgRows = append(msgRows, r)
		switch i {
		case 3: // not on disk
		case 5: // on disk but not a picture
			warm.store(imageDiskKey, sameCK(i), []byte("not a picture"))
		default:
			warm.store(imageDiskKey, sameCK(i), fakeCover(byte(i+1)))
		}
	}
	ts := startTest(t)
	ts.srv.src.disk = newDiskCovers(dir, time.Now, nil)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(libMsg(msgRows...))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	// Block 1 (rows 16-19) is all on disk: it completes with no fetch.
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 16)).Pending == 0 }, "block 1 loaded")
	if a := p.Covers(coversReq(1, 16)); a.Covers[0] == nil {
		t.Fatalf("block 1: %+v", a)
	}
	// Block 0 lacks rows 3 and 5, which are fetched, and only those.
	p.Covers(coversReq(1, 0))
	got := map[any]bool{}
	for range 2 {
		cmd := recvCmd(t, c, "cover")
		got[cmd["arg"].(map[string]any)["uri"]] = true
		c.sendJSON(coverReply(cmd["id"], jpegB64(t, 99)))
	}
	if !got["spotify:playlist:k3"] || !got["spotify:playlist:k5"] {
		t.Fatalf("fetched %v", got)
	}
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "block 0 complete")
	// The unreadable file was replaced by the fetched picture.
	waitUntil(t, func() bool {
		b := warm.load(imageDiskKey, sameCK(5))
		return b != nil && string(b) != "not a picture"
	}, "the bad file replaced")
}

func TestLibraryWithoutKeysNeverUsesTheDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	var spawned atomic.Int32
	src, sess := diskSource(t, dir, &spawned)
	src.applyLibrary(sess, ckRows(3, func(int) string { return "" }))
	if spawned.Load() != 0 {
		t.Fatal("a load was started for rows without an identity")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the folder was created for rows without an identity")
	}
}

func TestLibraryChangedKeyForgetsTheOldCover(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	disk := newDiskCovers(dir, time.Now, nil)
	items := ckRows(2, sameCK)
	for _, it := range items {
		disk.store(imageDiskKey, it.ck, fakeCover(9))
	}
	var spawned atomic.Int32
	src, sess := diskSource(t, dir, &spawned)
	src.applyLibrary(sess, items)
	waitUntil(t, func() bool {
		src.mu.Lock()
		defer src.mu.Unlock()
		return len(src.covers.entries) == 2
	}, "both loaded")
	changed := ckRows(2, func(i int) string {
		if i == 0 {
			return "ffffffffffff"
		}
		return sameCK(i)
	})
	src.applyLibrary(sess, changed)
	waitUntil(t, src.idle, "load done")
	src.mu.Lock()
	_, kept0 := src.covers.entries[items[0].uri]
	e1, kept1 := src.covers.entries[items[1].uri]
	src.mu.Unlock()
	if kept0 || !kept1 || e1.ck != sameCK(1) {
		t.Fatalf("after a changed key: row 0 kept %v, row 1 kept %v", kept0, kept1)
	}
	if disk.load(imageDiskKey, sameCK(0)) != nil {
		t.Fatal("the replaced file stays")
	}
	if src.State(time.Now()).LibraryRev != 1 {
		t.Fatal("a changed cover bumped the library revision")
	}
}

func TestFetchedCoverIsWrittenToDiskAsReceived(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	ts := startTest(t)
	ts.srv.src.disk = newDiskCovers(dir, time.Now, nil)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	row := artRow("playlist", "Mix", "spotify:playlist:p1")
	row["ck"] = "0123456789ab"
	c.sendJSON(libMsg(row))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	p.Covers(coversReq(1, 0))
	cmd := recvCmd(t, c, "cover")
	b64 := jpegB64(t, 200)
	c.sendJSON(coverReply(cmd["id"], b64))
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "fetched")
	d := newDiskCovers(dir, time.Now, nil)
	waitUntil(t, func() bool { return d.load(imageDiskKey, "0123456789ab") != nil }, "written")
	if got := d.load(imageDiskKey, "0123456789ab"); base64.StdEncoding.EncodeToString(got) != b64 {
		t.Fatal("the file is not the picture as received")
	}
}

func TestCoversRequestFetchesTheWholeBlockFromItsFirstRow(t *testing.T) {
	oneCoverWorker(t)
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(artLibrary(40))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).LibraryRev == 1 }, "library")
	// Rows 20-23 lie in block 1, whose sheet needs rows 16-31.
	p.Covers(coversReq(1, 20))
	for i := 16; i < 20; i++ {
		cmd := recvCmd(t, c, "cover")
		if arg := cmd["arg"].(map[string]any); arg["uri"] != fmt.Sprint("spotify:playlist:a", i) {
			t.Fatalf("fetch %d: %v", i, arg)
		}
		c.sendJSON(coverReply(cmd["id"], jpegB64(t, byte(i))))
	}
}

// warmLibrary builds a library of n rows with identities and a disk folder
// holding every cover, each a textured JPEG like a real cover.
func warmLibrary(t testing.TB, n int) (string, []libItem) {
	dir := filepath.Join(t.TempDir(), "covers")
	warm := newDiskCovers(dir, time.Now, nil)
	items := ckRows(n, sameCK)
	for i, it := range items {
		warm.store(imageDiskKey, it.ck, noisyCover(int64(i)))
	}
	return dir, items
}

// warmToSheet0 runs one library arrival against the folder and returns the time
// until sheet 0 is ready. The source has no extension to ask, so a fetch would
// show as a second goroutine.
func warmToSheet0(t testing.TB, dir string, items []libItem) time.Duration {
	var spawned atomic.Int32
	src, sess := diskSource(t, dir, &spawned)
	start := time.Now()
	src.applyLibrary(sess, items)
	for {
		a := src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: 1, Offset: 0})
		if a.Pending == 0 && len(a.Covers) > 0 && a.Covers[0] != nil {
			took := time.Since(start)
			if spawned.Load() != 1 { // the one load goroutine, nothing else
				t.Fatalf("%d goroutines started: a fetch began with a warm cache", spawned.Load())
			}
			return took
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("sheet 0 not ready: %+v", a)
		}
		time.Sleep(50 * time.Microsecond)
	}
}

// TestWarmCacheSheetIsReadyFromLocalWorkAlone measures the time from a library
// arriving to the first sheet being ready, with every cover on disk and no
// extension to ask: only local work counts, and the rest of the library must
// not delay the first sheet.
func TestWarmCacheSheetIsReadyFromLocalWorkAlone(t *testing.T) {
	for _, n := range []int{48, 300} {
		dir, items := warmLibrary(t, n)
		warmToSheet0(t, dir, items) // warm the file cache
		took := warmToSheet0(t, dir, items)
		t.Logf("library arrives to sheet 0 ready, %d covers on disk: %v", n, took)
		if took > 2*time.Second {
			t.Fatalf("%d covers: took %v, more than local work", n, took)
		}
	}
}

func BenchmarkWarmCacheLibraryToSheet0(b *testing.B) {
	for _, n := range []int{48, 300} {
		b.Run(fmt.Sprint(n, "covers"), func(b *testing.B) {
			dir, items := warmLibrary(b, n)
			for b.Loop() {
				warmToSheet0(b, dir, items)
			}
		})
	}
}

func TestDiskCoverPruneDeletesPicturesNotUsedForAMonth(t *testing.T) {
	d, _ := newDisk(t)
	raw := fakeCover(1)
	d.store("old", "aaaaaaaaaaaa", raw)
	d.store("new", "aaaaaaaaaaaa", raw)
	long := time.Now().Add(-maxDiskAge - time.Hour)
	_ = os.Chtimes(d.name("old", "aaaaaaaaaaaa"), long, long)
	d.Prune() // far under both limits: only the age counts
	if got := coverFiles(t, d); len(got) != 1 {
		t.Fatalf("files after prune: %v", got)
	}
	if d.load("new", "aaaaaaaaaaaa") == nil {
		t.Fatal("a picture used today was deleted")
	}
	if d.count != 1 || d.bytes != int64(len(raw)) {
		t.Fatalf("the folder is counted as %d files, %d bytes", d.count, d.bytes)
	}
}

func TestSourceWithoutAServerKeepsCoversInItsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	s := NewSource(time.Now, nil)
	defer s.Close()
	s.KeepCovers("", nil) // no per-user folder: nothing is kept
	if s.disk != nil {
		t.Fatal("a source without a folder keeps covers")
	}
	s.KeepCovers(dir, nil)
	if s.disk == nil || s.disk.dir != dir {
		t.Fatal("the source does not keep covers in the folder it was given")
	}
	raw := fakeCover(2)
	s.disk.store(imageDiskKey, "bbbbbbbbbbbb", raw)
	again := NewSource(time.Now, nil)
	defer again.Close()
	again.KeepCovers(dir, nil)
	if got := again.disk.load(imageDiskKey, "bbbbbbbbbbbb"); !bytes.Equal(got, raw) {
		t.Fatal("a later run does not find the picture an earlier one kept")
	}
}

func TestDiskCoversTurnedOffNeitherReadNorWrite(t *testing.T) {
	d, _ := newDisk(t)
	on := true
	d.on = func() bool { return on }
	raw := fakeCover(3)
	d.store("u", "aaaaaaaaaaaa", raw)
	on = false
	if d.load("u", "aaaaaaaaaaaa") != nil {
		t.Fatal("a picture was read from disk while keeping pictures is off")
	}
	d.store("v", "aaaaaaaaaaaa", raw)
	d.Prune()
	if _, err := os.Stat(d.name("v", "aaaaaaaaaaaa")); err == nil {
		t.Fatal("a picture was written while keeping pictures is off")
	}
	// Turned on again after the folder was emptied: the count starts over.
	if err := ClearCovers(d.dir); err != nil {
		t.Fatal(err)
	}
	on = true
	d.store("w", "aaaaaaaaaaaa", raw)
	if d.count != 1 || d.bytes != int64(len(raw)) {
		t.Fatalf("the folder is counted as %d files, %d bytes", d.count, d.bytes)
	}
}

func TestClearCoversDeletesOnlyThePicturesAndAnEmptyFolder(t *testing.T) {
	d, _ := newDisk(t)
	d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	_ = os.WriteFile(filepath.Join(d.dir, "left.tmp"), []byte("half"), 0o600)
	other := filepath.Join(d.dir, "notes.txt")
	_ = os.WriteFile(other, []byte("not ours"), 0o600)
	if err := ClearCovers(d.dir); err != nil {
		t.Fatal(err)
	}
	if got := coverFiles(t, d); len(got) != 1 || got[0] != "notes.txt" {
		t.Fatalf("files after clearing: %v", got)
	}
	_ = os.Remove(other)
	if err := ClearCovers(d.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.dir); !os.IsNotExist(err) {
		t.Fatal("the empty folder was left behind")
	}
	if err := ClearCovers(d.dir); err != nil {
		t.Fatalf("clearing a folder that is not there: %v", err)
	}
	if err := ClearCovers(""); err != nil {
		t.Fatalf("clearing no folder: %v", err)
	}
}
