package spicetify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/art"
	"github.com/wowify/wowify/companion/internal/protocol"
)

func fakeCover(shade byte) []byte {
	b := make([]byte, art.FileBytes)
	for i := range b {
		b[i] = shade
	}
	return b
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

func TestDiskCoverRoundTripAndKeyChange(t *testing.T) {
	d, _ := newDisk(t)
	if _, err := os.Stat(d.dir); err == nil {
		t.Fatal("the folder exists before a write")
	}
	if d.load("spotify:playlist:a", "aaaaaaaaaaaa") != nil {
		t.Fatal("a hit from nothing")
	}
	d.store("spotify:playlist:a", "aaaaaaaaaaaa", fakeCover(7))
	got := d.load("spotify:playlist:a", "aaaaaaaaaaaa")
	if len(got) != art.FileBytes || got[100] != 7 {
		t.Fatalf("round trip: %d bytes", len(got))
	}
	if d.load("spotify:playlist:a", "bbbbbbbbbbbb") != nil || d.load("spotify:playlist:b", "aaaaaaaaaaaa") != nil {
		t.Fatal("another key or address hit")
	}
	for _, n := range coverFiles(t, d) {
		if !strings.HasSuffix(n, coverExt) || strings.Contains(n, "spotify") {
			t.Fatalf("unexpected file %q", n)
		}
	}
	// Without a key, or with the wrong length, nothing is read or written.
	d.store("spotify:playlist:c", "", fakeCover(1))
	d.store("spotify:playlist:c", "cccccccccccc", []byte("short"))
	if n := len(coverFiles(t, d)); n != 1 {
		t.Fatalf("%d files", n)
	}
}

func TestDiskCoverBadSizeIsDeletedOnAMeet(t *testing.T) {
	d, _ := newDisk(t)
	d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	name := d.name("u", "aaaaaaaaaaaa")
	if err := os.WriteFile(name, []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d.load("u", "aaaaaaaaaaaa") != nil {
		t.Fatal("a torn file was used")
	}
	if _, err := os.Stat(name); err == nil {
		t.Fatal("the torn file stays")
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
	base := time.Now().Add(-100 * time.Hour)
	for i := range 5 {
		uri := fmt.Sprint("u", i)
		d.store(uri, "aaaaaaaaaaaa", fakeCover(byte(i)))
		at := base.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(d.name(uri, "aaaaaaaaaaaa"), at, at)
	}
	d.store("u5", "aaaaaaaaaaaa", fakeCover(5)) // now 6 files: the oldest goes
	if d.load("u0", "aaaaaaaaaaaa") != nil {
		t.Fatal("the least recently used file was kept")
	}
	for _, u := range []string{"u1", "u2", "u3", "u4", "u5"} {
		if d.load(u, "aaaaaaaaaaaa") == nil {
			t.Fatalf("%s was dropped", u)
		}
	}
	// The byte limit counts too.
	maxDiskCovers, maxDiskBytes = 100, 2*art.FileBytes
	d.Prune()
	if n := len(coverFiles(t, d)); n != 2 {
		t.Fatalf("%d files under a two file byte limit", n)
	}
}

func TestDiskCoverPruneClearsInvalidAndTemporaryFiles(t *testing.T) {
	d, _ := newDisk(t)
	d.store("u", "aaaaaaaaaaaa", fakeCover(1))
	junk := map[string]string{"x" + coverExt: "short", "left.tmp": "half a write"}
	for n, c := range junk {
		_ = os.WriteFile(filepath.Join(d.dir, n), []byte(c), 0o600)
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

// diskSource is a Source with a cover folder and a spawn that counts fetches.
func diskSource(t *testing.T, dir string) (*Source, *session, *atomic.Int32) {
	t.Helper()
	var spawned atomic.Int32
	src := newSource(time.Now, func(f func()) bool { spawned.Add(1); return true })
	src.disk = newDiskCovers(dir, time.Now, nil)
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{})
	return src, sess, &spawned
}

func TestLibraryLoadsKnownCoversFromDiskWithoutFetching(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	warm := newDiskCovers(dir, time.Now, nil)
	items := ckRows(20, sameCK)
	for i, it := range items {
		if i != 3 { // row 3 is not on disk
			warm.store(it.uri, it.ck, fakeCover(byte(i+1)))
		}
	}
	src, sess, spawned := diskSource(t, dir)
	src.applyLibrary(sess, items)
	src.mu.Lock()
	n := len(src.covers.entries)
	src.mu.Unlock()
	if n != 19 {
		t.Fatalf("%d covers loaded, want 19", n)
	}
	// The game asks for block 1 (rows 16-19): all on disk, nothing to fetch.
	a := src.Covers(coversReq(1, 16))
	if a.Pending != 0 || a.Covers[0] == nil {
		t.Fatalf("block 1: %+v", a)
	}
	// Block 0 lacks row 3: that one cover is fetched, and only that.
	if a = src.Covers(coversReq(1, 0)); a.Pending == 0 {
		t.Fatal("block 0 is complete without row 3")
	}
	waitUntil(t, func() bool { return spawned.Load() == 1 }, "one fetch")
	src.mu.Lock()
	want := src.covers.fetching["spotify:playlist:k3"]
	src.mu.Unlock()
	if !want && spawned.Load() != 1 {
		t.Fatal("the missing row was not the one fetched")
	}
}

func TestLibraryWithoutKeysNeverUsesTheDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	src, sess, _ := diskSource(t, dir)
	items := ckRows(3, func(int) string { return "" })
	src.applyLibrary(sess, items)
	src.mu.Lock()
	src.storeCover(items[0].uri, "", fakeCover(1), false)
	src.mu.Unlock()
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the folder was created for rows without an identity")
	}
}

func TestLibraryChangedKeyForgetsTheOldCover(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "covers")
	disk := newDiskCovers(dir, time.Now, nil)
	items := ckRows(2, sameCK)
	for _, it := range items {
		disk.store(it.uri, it.ck, fakeCover(9))
	}
	src, sess, _ := diskSource(t, dir)
	src.applyLibrary(sess, items)
	changed := ckRows(2, func(i int) string {
		if i == 0 {
			return "ffffffffffff"
		}
		return sameCK(i)
	})
	src.applyLibrary(sess, changed)
	src.mu.Lock()
	_, kept0 := src.covers.entries[items[0].uri]
	e1, kept1 := src.covers.entries[items[1].uri]
	src.mu.Unlock()
	if kept0 || !kept1 || e1.ck != sameCK(1) {
		t.Fatalf("after a changed key: row 0 kept %v, row 1 kept %v", kept0, kept1)
	}
	if disk.load(items[0].uri, sameCK(0)) != nil {
		t.Fatal("the replaced file stays")
	}
	if src.State(time.Now()).LibraryRev != 1 {
		t.Fatal("a changed cover bumped the library revision")
	}
}

func TestFetchedCoverIsWrittenToDisk(t *testing.T) {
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
	c.sendJSON(coverReply(cmd["id"], jpegB64(t, 200)))
	waitUntil(t, func() bool { return p.Covers(coversReq(1, 0)).Pending == 0 }, "fetched")
	d := newDiskCovers(dir, time.Now, nil)
	waitUntil(t, func() bool { return d.load("spotify:playlist:p1", "0123456789ab") != nil }, "written")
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
// holding every cover.
func warmLibrary(t testing.TB, n int) (string, []libItem) {
	dir := filepath.Join(t.TempDir(), "covers")
	warm := newDiskCovers(dir, time.Now, nil)
	items := ckRows(n, sameCK)
	cover := fakeCover(0x40)
	for _, it := range items {
		warm.store(it.uri, it.ck, cover)
	}
	return dir, items
}

func warmSource(t testing.TB, dir string, spawned *atomic.Int32) (*Source, *session) {
	src := newSource(time.Now, func(f func()) bool { spawned.Add(1); return true })
	src.disk = newDiskCovers(dir, time.Now, nil)
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{})
	return src, sess
}

// TestWarmCacheSheetIsReadyFromLocalWorkAlone measures the time from a library
// arriving to the first sheet being ready, with every cover on disk and an
// extension that never answers: no fetch may start, so only local work counts.
func TestWarmCacheSheetIsReadyFromLocalWorkAlone(t *testing.T) {
	dir, items := warmLibrary(t, 48)
	var spawned atomic.Int32
	src, sess := warmSource(t, dir, &spawned)
	start := time.Now()
	src.applyLibrary(sess, items)
	a := src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: 1, Offset: 0})
	took := time.Since(start)
	if a.Pending != 0 || len(a.Covers) == 0 || a.Covers[0] == nil {
		t.Fatalf("sheet 0 is not ready: %+v", a)
	}
	if spawned.Load() != 0 {
		t.Fatalf("%d fetches started with a warm cache", spawned.Load())
	}
	t.Logf("library arrives to sheet 0 ready, 48 covers on disk: %v", took)
	if took > 2*time.Second {
		t.Fatalf("took %v: that is more than local work", took)
	}
}

func BenchmarkWarmCacheLibraryToSheet(b *testing.B) {
	dir, items := warmLibrary(b, 48)
	for b.Loop() {
		var spawned atomic.Int32
		src, sess := warmSource(b, dir, &spawned)
		src.applyLibrary(sess, items)
		a := src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: 1, Offset: 0})
		if a.Pending != 0 || spawned.Load() != 0 {
			b.Fatal("not ready from disk alone")
		}
	}
}
