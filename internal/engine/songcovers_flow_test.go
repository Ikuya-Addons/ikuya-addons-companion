package engine

// These tests run the whole song-picture path with nothing stubbed on the
// companion side: the engine, a real art.Store over a temporary folder and a
// real spicetify.Source whose only stand-in is the page it talks to. The page
// counts every picture it is asked for, the folder shows every file the store
// wrote, and each test asserts exact numbers, so that one picture costs one
// download and one cell however many routes reach it.

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/art"
	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
	"github.com/wowify/wowify/companion/internal/spicetify"
)

// ---- the page ----

// flowPage stands in for the Spotify page. A song's picture is named by the
// first ten digits of its track id (its album); the picture of any other
// address is set with pics. Every cover ask is counted by address, and a
// picture can be held back until released.
type flowPage struct {
	mu     sync.Mutex
	lists  map[string][]spicetify.TrackRow
	search []spicetify.Row
	pics   map[string]int
	asks   map[string]int
	gates  map[int]chan struct{}
	jpegs  map[int][]byte
}

func newFlowPage() *flowPage {
	return &flowPage{
		lists: map[string][]spicetify.TrackRow{},
		pics:  map[string]int{},
		asks:  map[string]int{},
		gates: map[int]chan struct{}{},
		jpegs: map[int][]byte{},
	}
}

// Ask implements spicetify.Backend.
func (p *flowPage) Ask(name string, arg any, _ time.Duration) (spicetify.Reply, error) {
	m, _ := arg.(map[string]any)
	switch name {
	case "tracks":
		p.mu.Lock()
		defer p.mu.Unlock()
		rows := p.lists[fmt.Sprint(m["uri"])]
		off, _ := m["offset"].(int)
		off = min(off, len(rows))
		return spicetify.Reply{Tracks: &spicetify.TrackPage{Total: len(rows), Offset: off,
			Rows: rows[off:min(len(rows), off+protocol.MaxListRows)]}}, nil
	case "search":
		p.mu.Lock()
		defer p.mu.Unlock()
		return spicetify.Reply{Rows: p.search}, nil
	case "cover":
		uri := fmt.Sprint(m["uri"])
		p.mu.Lock()
		p.asks[uri]++
		n, ok := p.pictureOf(uri)
		gate := p.gates[n]
		p.mu.Unlock()
		if gate != nil {
			<-gate
		}
		if !ok {
			return spicetify.Reply{Err: errors.New("no picture")}, nil
		}
		return spicetify.Reply{Image: p.jpeg(n)}, nil
	}
	return spicetify.Reply{}, nil
}

// pictureOf is the picture number of an address. Callers hold mu.
func (p *flowPage) pictureOf(uri string) (int, bool) {
	if id, ok := strings.CutPrefix(uri, "spotify:track:"); ok && len(id) == 22 {
		n, err := strconv.Atoi(id[:10])
		return n, err == nil
	}
	n, ok := p.pics[uri]
	return n, ok
}

// jpeg is picture n: a flat colour no other picture below 3375 shares.
func (p *flowPage) jpeg(n int) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b, ok := p.jpegs[n]; ok {
		return b
	}
	m := image.NewRGBA(image.Rect(0, 0, 128, 128))
	r, g, b := uint8(16*(n%15)+8), uint8(16*(n/15%15)+8), uint8(16*(n/225%15)+8)
	for i := 0; i < len(m.Pix); i += 4 {
		m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = r, g, b, 255
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, m, nil); err != nil {
		return nil
	}
	p.jpegs[n] = buf.Bytes()
	return p.jpegs[n]
}

// block holds back every ask for picture n until unblock.
func (p *flowPage) block(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gates[n] = make(chan struct{})
}

func (p *flowPage) unblock(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if g, ok := p.gates[n]; ok {
		close(g)
		delete(p.gates, n)
	}
}

func (p *flowPage) unblockAll() {
	p.mu.Lock()
	gates := p.gates
	p.gates = map[int]chan struct{}{}
	p.mu.Unlock()
	for _, g := range gates {
		close(g)
	}
}

// downloads is how many pictures the page was asked for in all.
func (p *flowPage) downloads() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.asks {
		n += c
	}
	return n
}

func (p *flowPage) downloadsOf(uri string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asks[uri]
}

// ---- fixtures ----

// flowKey is the identity the page names for album n.
func flowKey(n int) string { return fmt.Sprintf("%012x", 0xb00000+n) }

// flowSong is song k of album n.
func flowSong(album, k int) spicetify.TrackRow {
	return flowSongKeyed(album, k, flowKey(album))
}

func flowSongKeyed(album, k int, ck string) spicetify.TrackRow {
	return spicetify.TrackRow{Title: fmt.Sprint("Track ", k), Artist: "Band", DurationMs: 1000,
		TrackID: fmt.Sprintf("%010d%012d", album, k), CoverKey: ck}
}

// flowList is one row of the library: its songs, and the cover it shows.
type flowList struct {
	kind  byte
	songs []spicetify.TrackRow
	cover int // the number of the picture of the row's own cover, 0 for none
}

// flowResultURI is the address of the one search result the tests use.
const flowResultURI = "spotify:playlist:0000000000000000009000"

// ---- the rig ----

// flowClock is the one clock of the engine and the Source; a test moves it.
type flowClock struct{ ns atomic.Int64 }

func (c *flowClock) Now() time.Time          { return time.Unix(0, c.ns.Load()).UTC() }
func (c *flowClock) Advance(d time.Duration) { c.ns.Add(int64(d)) }

type flow struct {
	t      *testing.T
	r      *rig
	clk    *flowClock
	page   *flowPage
	src    *spicetify.Source
	store  *art.Store
	artDir string

	nonce  uint32
	seq    byte   // messages sent since the last hello
	slotNo uint32 // last slot asked for

	lib []flowList
	res []flowList // the rows of the last search
}

func newFlow(t *testing.T) *flow {
	t.Helper()
	r := makeRig(t, false)
	f := &flow{t: t, r: r, clk: &flowClock{}, page: newFlowPage(), nonce: nonceA}
	f.clk.ns.Store(r.now.UnixNano())
	f.src = spicetify.NewSource(f.clk.Now, nil)
	t.Cleanup(func() { _ = f.src.Close() })
	t.Cleanup(f.page.unblockAll) // runs first: a fetch held back would stop Close
	f.src.Attach(f.page)
	f.src.PushState(f.page, spicetify.PlayState{Title: "S", Artist: "A", CanSearch: true})

	f.artDir = filepath.Join(filepath.Dir(r.dir), art.DirName)
	f.store = art.Open(f.artDir)
	if _, err := f.store.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	f.store.OnHello(1, true) // a game load that can see the pool
	r.e.d.Now = f.clk.Now
	r.e.d.Player = func() (media.Player, error) { return f.src, nil }
	r.e.d.NewCovers = func(string) Covers { return f.store }
	r.link(nonceA)
	return f
}

// hello is a game load with a new nonce saying hello.
func (f *flow) hello(nonce uint32) {
	f.t.Helper()
	// The slot files keep what the old load was answered; the new load reads
	// by its own nonce, and the tests look for what is newly written.
	for n := uint32(1); n <= testPool; n++ {
		if len(f.r.slotBytes(n)) > 0 {
			f.r.clear(n)
		}
	}
	f.r.see(win1, helloPx(nonce, 0))
	f.nonce, f.seq, f.slotNo = nonce, 0, 0
}

// until runs the engine and checks cond until it holds. Fetches run on
// goroutines of the Source, so this yields instead of sleeping.
func (f *flow) until(cond func() bool, what string) {
	f.t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); runtime.Gosched() {
		if time.Now().After(end) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// pump is until with a tick of the engine before each check.
func (f *flow) pump(cond func() bool, what string) {
	f.t.Helper()
	f.until(func() bool { f.r.e.Tick(); return cond() }, what)
}

// library sets the library, the songs of each list and the cover of the rows
// that have one; list i has the address spotify:playlist:L<i>. The first page
// of each list is read, as the game does when it opens the list.
func (f *flow) library(lists ...flowList) {
	f.t.Helper()
	f.lib = lists
	var rows []spicetify.Row
	f.page.mu.Lock()
	for i, l := range lists {
		uri := fmt.Sprintf("spotify:playlist:L%d", i)
		kind := kindOr(l.kind, protocol.RowPlaylist)
		f.page.lists[uri] = l.songs
		row := spicetify.Row{Kind: kind, Name: fmt.Sprint("List ", i), URI: uri}
		if l.cover != 0 {
			f.page.pics[uri] = l.cover
			row.Art, row.CoverKey = true, flowKey(l.cover)
		}
		rows = append(rows, row)
	}
	f.page.mu.Unlock()
	f.src.PushLibrary(f.page, rows)
	rev := f.libRev()
	for i := range lists {
		req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: rev, Item: uint16(i)}
		f.until(func() bool { return f.src.List(req).Status == protocol.ListOK }, "the page of a list")
	}
}

// kindOr returns v, or def when v is zero.
func kindOr(v, def byte) byte {
	if v == 0 {
		return def
	}
	return v
}

// results runs a search that answers rows, whose songs are lists[uri].
func (f *flow) results(rows []spicetify.Row, lists map[string][]spicetify.TrackRow) {
	f.t.Helper()
	f.page.mu.Lock()
	f.page.search = rows
	for uri, songs := range lists {
		f.page.lists[uri] = songs
	}
	for _, row := range rows {
		if row.Art {
			f.page.pics[row.URI] = flowPicOf(row.CoverKey)
		}
	}
	f.page.mu.Unlock()
	if err := f.src.Do(protocol.Command{ID: protocol.CmdSearch, SearchOp: protocol.SearchOpQuery, Text: "q"}); err != nil {
		f.t.Fatal(err)
	}
	rev := f.searchRev()
	f.until(func() bool {
		return f.src.List(protocol.ListRequest{Kind: protocol.ListSearch, Rev: rev}).Status == protocol.ListOK
	}, "the results")
	f.res = nil
	for i, row := range rows {
		f.res = append(f.res, flowList{kind: row.Kind, songs: lists[row.URI]})
		req := protocol.ListRequest{Kind: protocol.ListSearchTracks, Rev: rev, Item: uint16(i)}
		f.until(func() bool { return f.src.List(req).Status == protocol.ListOK }, "the songs of a result")
	}
}

// flowPicOf is the number of the album whose identity is ck.
func flowPicOf(ck string) int {
	n, _ := strconv.ParseInt(ck, 16, 64)
	return int(n - 0xb00000)
}

func (f *flow) libRev() byte    { return f.src.State(f.clk.Now()).LibraryRev }
func (f *flow) searchRev() byte { return f.src.State(f.clk.Now()).SearchRev }

func (f *flow) rev(kind byte) byte {
	if kind == protocol.ListSearchCovers || kind == protocol.ListSearchSongCovers {
		return f.searchRev()
	}
	return f.libRev()
}

// keys are the identities the Source names for the rows a request asks for.
func (f *flow) keys(kind byte, item, offset int) []string {
	lists := f.lib
	if kind == protocol.ListSearchSongCovers {
		lists = f.res
	}
	l := lists[item]
	if protocol.RowIsAlbum(l.kind) {
		return make([]string, min(protocol.MaxSongCoverRows, len(l.songs)-offset))
	}
	var out []string
	for _, s := range l.songs[offset:min(len(l.songs), offset+protocol.MaxSongCoverRows)] {
		out = append(out, s.CoverKey)
	}
	return out
}

// send shows a request on the strip and runs one tick. A request is always
// given a slot of its own, so an earlier one that was never answered is
// replaced, as when the addon moves on.
func (f *flow) send(kind byte, item, offset uint16) uint32 {
	f.slotNo = max(f.slotNo, f.r.e.highest) + 1
	req := protocol.ListRequest{Kind: kind, Rev: f.rev(kind), Item: item, Offset: offset}
	f.r.see(win1, listRequestPx(f.slotNo, req))
	return f.slotNo
}

// placed is what the store says of each key: its file and cell, or none.
func (f *flow) placed(keys []string) []protocol.SongCover {
	rows := make([]protocol.SongCover, len(keys))
	for i, k := range keys {
		if ref, ok := f.store.Lookup(k); ok && k != "" {
			rows[i] = protocol.SongCover{File: ref.File, Cell: ref.Cell}
		}
	}
	return rows
}

// wantList checks that slot holds exactly the answer l, the next message.
func (f *flow) wantList(slot uint32, l protocol.List) {
	f.t.Helper()
	for k, want := range listFonts(slot, f.nonce, f.seq, l) {
		if !bytes.Equal(f.r.slotBytes(slot+uint32(k)), want) {
			f.t.Fatalf("slot %d does not hold the answer %+v", slot+uint32(k), l)
		}
	}
	f.seq++
}

// songs asks for the pictures of a run of songs and waits for the final
// answer: nothing in it is still wanted. It checks the slot files hold the
// answer that matches the store, and returns the rows.
func (f *flow) songs(kind byte, item, offset uint16) []protocol.SongCover {
	f.t.Helper()
	slot := f.send(kind, item, offset)
	f.pump(func() bool { return f.r.written(slot) }, "the final answer")
	rows := f.placed(f.keys(kind, int(item), int(offset)))
	f.wantList(slot, protocol.List{Kind: kind, Status: protocol.ListOK, Rev: f.rev(kind), Item: item, Offset: offset, SongCovers: rows})
	return rows
}

// songsNow asks and lets ListWait pass, so the answer is sent as it stands,
// with total rows still wanted.
func (f *flow) songsNow(kind byte, item, offset, total uint16) []protocol.SongCover {
	f.t.Helper()
	slot := f.send(kind, item, offset)
	f.clk.Advance(ListWait)
	f.pump(func() bool { return f.r.written(slot) }, "the answer")
	rows := f.placed(f.keys(kind, int(item), int(offset)))
	f.wantList(slot, protocol.List{Kind: kind, Status: protocol.ListOK, Rev: f.rev(kind), Item: item, Offset: offset, Total: total, SongCovers: rows})
	return rows
}

// covers asks for the covers of the list rows (library or search) from
// offset on and waits for the final answer, which must name want as the file
// of each row: a list row's cover is the cell of its own row in the sheet of
// its block, whatever cell the same picture has for a song.
func (f *flow) covers(kind byte, offset uint16, want ...byte) {
	f.t.Helper()
	slot := f.send(kind, 0, offset)
	f.pump(func() bool { return f.r.written(slot) }, "the final cover answer")
	f.wantList(slot, protocol.List{Kind: kind, Status: protocol.ListOK, Rev: f.rev(kind), Offset: offset, Covers: want})
}

// fetched runs the Source's side of a songs request until the pictures are
// in memory, with want of them still being fetched, before the engine asks.
func (f *flow) fetched(kind byte, item, offset uint16, pending uint16) {
	f.t.Helper()
	req := protocol.ListRequest{Kind: kind, Rev: f.rev(kind), Item: item, Offset: offset}
	f.until(func() bool {
		a := f.src.SongCovers(req, f.store.Held)
		if a.Status != protocol.ListOK || a.Pending != pending {
			return false
		}
		for _, row := range a.Rows {
			if row.Key != "" && row.Cell == nil && !f.store.Held(row.Key) {
				return false
			}
		}
		return true
	}, "the pictures")
}

// ---- what the folder shows ----

// usedFiles is how many pool files the running game load has been given.
func (f *flow) usedFiles() int {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.artDir, "index"))
	if err != nil {
		f.t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var nonce uint32
	var next int
	if len(lines) < 2 {
		f.t.Fatalf("index %q", b)
	}
	if n, err := fmt.Sscanf(lines[1], "%x %d", &nonce, &next); err != nil || n != 2 || nonce != f.nonce {
		f.t.Fatalf("index line %q: nonce %x, want %x", lines[1], nonce, f.nonce)
	}
	return next - 1
}

// snapshot is the hash of every pool file that holds a picture, by number.
func (f *flow) snapshot() map[int][sha256.Size]byte {
	f.t.Helper()
	out := map[int][sha256.Size]byte{}
	for n := 1; n <= art.PoolSize; n++ {
		p := filepath.Join(f.artDir, fmt.Sprintf("a%03d.tga", n))
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() < art.FileBytes {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			f.t.Fatal(err)
		}
		out[n] = sha256.Sum256(b)
	}
	return out
}

// wantFiles checks that exactly n pool files hold a picture, numbered 1 to n
// with none spent on a failure, and that none that was in before changed.
func (f *flow) wantFiles(n int, before map[int][sha256.Size]byte) map[int][sha256.Size]byte {
	f.t.Helper()
	now := f.snapshot()
	if len(now) != n || f.usedFiles() != n {
		f.t.Fatalf("%d files hold a picture, the game load was given %d, want %d", len(now), f.usedFiles(), n)
	}
	for i := 1; i <= n; i++ {
		if _, ok := now[i]; !ok {
			f.t.Fatalf("file %d was spent but holds no picture", i)
		}
	}
	for i, h := range before {
		if now[i] != h {
			f.t.Fatalf("file %d changed after it was written", i)
		}
	}
	return now
}

func (f *flow) wantDownloads(n int) {
	f.t.Helper()
	if got := f.page.downloads(); got != n {
		f.t.Fatalf("%d downloads, want %d", got, n)
	}
}

// distinct is how many different (file, cell) pairs the rows name.
func distinct(rows ...[]protocol.SongCover) int {
	seen := map[protocol.SongCover]bool{}
	for _, rs := range rows {
		for _, r := range rs {
			seen[r] = true
		}
	}
	return len(seen)
}

// ---- tests ----

func TestTwoSongsOfOneAlbumUseOneCellAndOneDownload(t *testing.T) {
	f := newFlow(t)
	var songs []spicetify.TrackRow
	for i := range 40 {
		songs = append(songs, flowSong(i%8+1, i))
	}
	f.library(flowList{songs: songs})
	first := f.songs(protocol.ListSongCovers, 0, 0)
	if len(first) != protocol.MaxSongCoverRows {
		t.Fatalf("%d rows answered", len(first))
	}
	files := f.wantFiles(1, nil) // the eight pictures went out in one part-full sheet
	second := f.songs(protocol.ListSongCovers, 0, 30)
	f.wantFiles(1, files)
	all := append(first, second...)
	if len(all) != 40 || distinct(all) != 8 {
		t.Fatalf("%d rows name %d places, want 40 rows and 8 places", len(all), distinct(all))
	}
	for i, row := range all {
		if row.File != 1 || row.Cell >= 8 || row != all[i%8] {
			t.Fatalf("row %d is at %+v, row %d at %+v", i, row, i%8, all[i%8])
		}
	}
	f.wantDownloads(8)
}

func TestTheSameAlbumInAPlaylistAndInSearchIsOneCell(t *testing.T) {
	f := newFlow(t)
	var mine []spicetify.TrackRow
	for a := 1; a <= 6; a++ {
		mine = append(mine, flowSong(a, 2*a), flowSong(a, 2*a+1))
	}
	f.library(flowList{songs: mine})
	inPlaylist := f.songs(protocol.ListSongCovers, 0, 0)
	files := f.wantFiles(1, nil)
	f.wantDownloads(6)

	found := []spicetify.TrackRow{flowSong(3, 30), flowSong(4, 31), flowSong(7, 32), flowSong(3, 33)}
	f.results([]spicetify.Row{{Kind: protocol.RowPlaylist, Name: "Found", URI: flowResultURI}},
		map[string][]spicetify.TrackRow{flowResultURI: found})
	inSearch := f.songs(protocol.ListSearchSongCovers, 0, 0)
	if inSearch[0] != inPlaylist[4] || inSearch[1] != inPlaylist[6] || inSearch[3] != inSearch[0] {
		t.Fatalf("the shared albums moved: search %+v, playlist %+v", inSearch, inPlaylist)
	}
	if inSearch[2] != (protocol.SongCover{File: 2, Cell: 0}) {
		t.Fatalf("the new album is at %+v", inSearch[2])
	}
	f.wantFiles(2, files)
	f.wantDownloads(7)
}

func TestAListCoverAndASongOfTheSameAlbumShareACell(t *testing.T) {
	f := newFlow(t)
	f.library(flowList{songs: []spicetify.TrackRow{flowSong(5, 0), flowSong(5, 1)}, cover: 5})
	f.covers(protocol.ListCovers, 0, 1)
	sheets := f.wantFiles(1, nil)
	f.wantDownloads(1)
	rows := f.songs(protocol.ListSongCovers, 0, 0)
	want := protocol.SongCover{File: 1, Cell: 0}
	if rows[0] != want || rows[1] != want {
		t.Fatalf("the songs are at %+v, want both in the list's sheet at %+v", rows, want)
	}
	f.wantFiles(1, sheets)
	f.wantDownloads(1)
}

func TestASongAndAListCoverOfTheSameAlbumCostOneDownload(t *testing.T) {
	f := newFlow(t)
	f.library(flowList{songs: []spicetify.TrackRow{flowSong(5, 0), flowSong(5, 1)}, cover: 5}, flowList{cover: 6})
	f.songs(protocol.ListSongCovers, 0, 0)
	// The list is read again, as when it is reopened: the store holds the
	// picture now.
	rows := f.songs(protocol.ListSongCovers, 0, 0)
	songSheet := f.wantFiles(1, nil)
	f.wantDownloads(1)
	f.covers(protocol.ListCovers, 0, 2, 2) // the list's own sheet, file 2
	f.wantDownloads(2)                     // album 6's cover only: album 5 came from the song
	after := f.wantFiles(2, songSheet)
	if fi, err := os.Stat(filepath.Join(f.artDir, "a002.tga")); err != nil || fi.Size() != art.SheetBytes {
		t.Fatalf("the list sheet is not a normal sheet: %v", err)
	}
	// The songs keep the cell they have; the cover registered nothing new.
	if again := f.songs(protocol.ListSongCovers, 0, 0); again[0] != rows[0] || again[1] != rows[1] {
		t.Fatalf("the songs moved from %+v to %+v", rows, again)
	}
	f.wantFiles(2, after)
	f.wantDownloads(2)
}

func TestDifferentAddressFormsOfOnePictureAreOneCell(t *testing.T) {
	const tail = "0123456789abcdef01234567"
	large := art.CoverKey("https://i.scdn.co/image/ab67616d0000b273" + tail)
	medium := art.CoverKey("https://i.scdn.co/image/ab67616d00001e02" + tail)
	inline := art.CoverKey("spotify:image:ab67616d0000b273" + tail)
	small := art.CoverKey("https://i.scdn.co/image/ab67616d00004851" + tail)
	if large != medium || large != inline || large == small {
		t.Fatalf("keys: large %s, medium %s, inline %s, small %s", large, medium, inline, small)
	}
	f := newFlow(t)
	f.library(flowList{songs: []spicetify.TrackRow{
		flowSongKeyed(11, 0, large), flowSongKeyed(11, 1, medium), flowSongKeyed(11, 2, inline), flowSongKeyed(12, 3, small),
	}})
	rows := f.songs(protocol.ListSongCovers, 0, 0)
	if rows[0] != rows[1] || rows[0] != rows[2] || rows[3] == rows[0] || distinct(rows) != 2 {
		t.Fatalf("the places are %+v, want the three forms of one picture together and the small copy apart", rows)
	}
	f.wantFiles(1, nil)
	f.wantDownloads(2)
}

func TestTheNowPlayingCoverIsPointedAtNotCopied(t *testing.T) {
	f := newFlow(t)
	f.library(flowList{songs: []spicetify.TrackRow{flowSong(7, 0), flowSong(7, 1), flowSong(8, 2)}})
	if file := f.store.Slot(art.Prepare(f.page.jpeg(7)), 42); file != 1 {
		t.Fatalf("the playing cover is in file %d", file)
	}
	rows := f.songs(protocol.ListSongCovers, 0, 0)
	whole := protocol.SongCover{File: 1, Cell: protocol.CellWhole}
	if rows[0] != whole || rows[1] != whole {
		t.Fatalf("the songs of the playing cover's picture are at %+v, want the whole file", rows[:2])
	}
	// The other album is the first cell of the song sheet: the playing cover's
	// picture took none.
	if rows[2] != (protocol.SongCover{File: 2, Cell: 0}) {
		t.Fatalf("the other album is at %+v", rows[2])
	}
	f.wantFiles(2, nil)
}

func TestAnAskInFlightIsJoined(t *testing.T) {
	f := newFlow(t)
	f.library(flowList{songs: []spicetify.TrackRow{flowSong(9, 0)}}, flowList{songs: []spicetify.TrackRow{flowSong(9, 1)}})
	f.page.block(9)
	f.send(protocol.ListSongCovers, 0, 0)
	f.until(func() bool { return f.page.downloads() == 1 }, "the first ask")
	// The addon moves on to the second list, while the picture is still on its way.
	second := f.send(protocol.ListSongCovers, 1, 0)
	f.r.e.Tick()
	f.page.unblock(9)
	f.pump(func() bool { return f.r.written(second) }, "the second list's answer")
	rows := f.placed(f.keys(protocol.ListSongCovers, 1, 0))
	f.wantList(second, protocol.List{Kind: protocol.ListSongCovers, Status: protocol.ListOK, Rev: f.libRev(), Item: 1, SongCovers: rows})
	again := f.songs(protocol.ListSongCovers, 0, 0)
	if rows[0].File == 0 || again[0] != rows[0] {
		t.Fatalf("the lists share the picture at %+v and %+v", rows[0], again[0])
	}
	f.wantFiles(1, nil)
	f.wantDownloads(1)
}

func TestNoSheetIsStartedWhilePartFullOneHasRoom(t *testing.T) {
	f := newFlow(t)
	// Every list names one picture that is slow to come (album 100), so no
	// request is ever complete and the part-full sheet is not written for it.
	f.page.block(100)
	var lists []flowList
	for i := range 10 {
		lists = append(lists, flowList{songs: []spicetify.TrackRow{flowSong(2*i+1, 0), flowSong(2*i+2, 1), flowSong(100, 2)}})
	}
	f.library(lists...)
	var first map[int][sha256.Size]byte
	for i := range 10 {
		f.fetched(protocol.ListSongCovers, uint16(i), 0, 1)
		// The slow picture and the list's two new ones are still wanted; once
		// the sixteenth went out with the sheet, only the slow one.
		total := uint16(3)
		if i == 7 {
			total = 1
		}
		rows := f.songsNow(protocol.ListSongCovers, uint16(i), 0, total)
		switch {
		case i < 7:
			if f.usedFiles() != 0 {
				t.Fatalf("after request %d a sheet was started or written: %d files", i, f.usedFiles())
			}
		case i == 7:
			// The sixteenth picture filled the sheet and it went out, once.
			first = f.wantFiles(1, nil)
			if rows[0] != (protocol.SongCover{File: 1, Cell: 14}) || rows[1] != (protocol.SongCover{File: 1, Cell: 15}) {
				t.Fatalf("the sixteenth pictures are at %+v", rows)
			}
		default:
			f.wantFiles(1, first) // the next two pictures wait in a new sheet
		}
	}
	// The slow picture arrives; the last list is complete and the second sheet goes out.
	f.page.unblock(100)
	rows := f.songs(protocol.ListSongCovers, 9, 0)
	f.wantFiles(2, first)
	if rows[0].File != 2 || rows[1].File != 2 || rows[2].File != 2 || distinct(rows) != 3 {
		t.Fatalf("the last list is at %+v", rows)
	}
	// 21 pictures need two sheets, and nothing was written twice.
	f.wantDownloads(21)
	for _, item := range []uint16{0, 7, 8} {
		if got := f.songs(protocol.ListSongCovers, item, 0); got[0].File == 0 || got[2] != rows[2] {
			t.Fatalf("list %d is at %+v, the slow picture is at %+v", item, got, rows[2])
		}
	}
	f.wantFiles(2, first)
}

func TestNoSheetIsWrittenTwice(t *testing.T) {
	f := newFlow(t)
	var lists []flowList
	for i := range 10 {
		lists = append(lists, flowList{songs: []spicetify.TrackRow{flowSong(3*i+1, 0), flowSong(3*i+2, 1), flowSong(3*i+3, 2)}})
	}
	f.library(lists...)
	var before map[int][sha256.Size]byte
	for i := range 10 {
		rows := f.songs(protocol.ListSongCovers, uint16(i), 0)
		// Each request is complete, so its three new pictures go out in a
		// part-full sheet of their own, once.
		before = f.wantFiles(i+1, before)
		if rows[0].File != byte(i+1) || distinct(rows) != 3 {
			t.Fatalf("request %d is at %+v", i, rows)
		}
	}
	f.wantDownloads(30)
}

func TestBudgetUsedUpRowsFallBackToPlain(t *testing.T) {
	f := newFlow(t)
	f.library(
		flowList{songs: []spicetify.TrackRow{flowSong(100, 0), flowSong(101, 1), flowSong(102, 2)}},
		flowList{songs: []spicetify.TrackRow{flowSong(100, 3), flowSong(200, 4), flowSong(101, 5), flowSong(201, 6), flowSong(202, 7)}},
		flowList{cover: 300},
	)
	placed := f.songs(protocol.ListSongCovers, 0, 0)
	f.wantFiles(1, nil)
	// The rest of the song sheets' share goes to other pictures.
	for i := range (art.SongSheetBudget - 1) * art.SheetCells {
		cell := make([]byte, art.CellBytes)
		binary.BigEndian.PutUint32(cell, uint32(i+1))
		f.store.QueueCell(fmt.Sprintf("spent%d", i), cell)
	}
	before := f.wantFiles(art.SongSheetBudget, nil)
	downloads := f.page.downloads()

	rows := f.songs(protocol.ListSongCovers, 1, 0)
	if rows[0] != placed[0] || rows[2] != placed[1] {
		t.Fatalf("pictures already placed moved: %+v, were %+v", rows, placed)
	}
	for _, i := range []int{1, 3, 4} {
		if rows[i] != (protocol.SongCover{}) {
			t.Fatalf("row %d got %+v after the share was used up", i, rows[i])
		}
	}
	f.wantFiles(art.SongSheetBudget, before) // nothing evicted, nothing rewritten, nothing new
	if got := f.page.downloads() - downloads; got != 0 {
		t.Fatalf("%d downloads for three new pictures the store has no room for", got)
	}
	// Asked again, the refused pictures are still final and cost nothing.
	if again := f.songs(protocol.ListSongCovers, 1, 0); again[1] != (protocol.SongCover{}) || again[0] != placed[0] {
		t.Fatalf("asked again: %+v", again)
	}
	if got := f.page.downloads() - downloads; got != 0 {
		t.Fatalf("%d downloads after asking again", got)
	}

	// List covers still place, and so does the playing cover.
	f.covers(protocol.ListCovers, 0, 0, 0, art.SongSheetBudget+1)
	if file := f.store.Slot(art.Prepare(f.page.jpeg(777)), 9); file != art.SongSheetBudget+2 {
		t.Fatalf("the playing cover is in file %d, want %d", file, art.SongSheetBudget+2)
	}
	f.wantFiles(art.SongSheetBudget+2, before)
}

func TestAnAlbumIsAnsweredNoPicturesAtOnce(t *testing.T) {
	f := newFlow(t)
	f.library(flowList{kind: protocol.RowAlbum, songs: []spicetify.TrackRow{flowSong(1, 0), flowSong(2, 1), flowSong(3, 2)}})
	rows := f.songs(protocol.ListSongCovers, 0, 0)
	if len(rows) != 3 || distinct(rows) != 1 || rows[0] != (protocol.SongCover{}) {
		t.Fatalf("an album's songs are at %+v", rows)
	}
	f.wantFiles(0, nil)
	f.wantDownloads(0)
}

func TestAReloadStartsFromAnEmptyTable(t *testing.T) {
	f := newFlow(t)
	var songs []spicetify.TrackRow
	for i := range 20 {
		songs = append(songs, flowSong(i+1, i))
	}
	f.library(flowList{songs: songs})
	f.songs(protocol.ListSongCovers, 0, 0)
	f.wantFiles(2, nil) // 16 in a full sheet, 4 part-full
	f.wantDownloads(20)

	f.hello(nonceB)
	for _, s := range songs {
		if f.store.Held(s.CoverKey) {
			t.Fatalf("%s is still held after a new game load", s.CoverKey)
		}
	}
	rows := f.songs(protocol.ListSongCovers, 0, 0)
	if distinct(rows) != 20 {
		t.Fatalf("%d places for 20 pictures", distinct(rows))
	}
	f.wantFiles(2, nil) // placed again, in the new load's own files
	f.wantDownloads(20) // from the Source's memory, not from the page
}

func TestANewLoadInTheMiddleOfAListLeavesNothingOfTheOldOne(t *testing.T) {
	f := newFlow(t)
	var songs []spicetify.TrackRow
	for i := range 40 {
		songs = append(songs, flowSong(i+1, i))
	}
	f.library(flowList{songs: songs})
	f.songs(protocol.ListSongCovers, 0, 0)
	f.wantFiles(2, nil) // 16 in a full sheet, 14 part-full
	f.wantDownloads(30)

	// The second run is being fetched when the game reloads.
	for i := 30; i < 40; i++ {
		f.page.block(i + 1)
	}
	stale := f.send(protocol.ListSongCovers, 0, 30)
	f.until(func() bool { return f.page.downloads() > 30 }, "the first of the new asks")
	f.hello(nonceB)
	for _, s := range songs {
		if f.store.Held(s.CoverKey) {
			t.Fatalf("%s is still held after a new game load", s.CoverKey)
		}
	}
	for i := 30; i < 40; i++ {
		f.page.unblock(i + 1)
	}
	f.fetched(protocol.ListSongCovers, 0, 30, 0)
	for range 5 {
		f.r.e.Tick()
	}
	if f.r.written(stale) {
		t.Fatalf("the request of the old load was answered in the new one")
	}

	first := f.songs(protocol.ListSongCovers, 0, 0)
	second := f.songs(protocol.ListSongCovers, 0, 30)
	if distinct(first, second) != 40 {
		t.Fatalf("%d places for 40 pictures in the new load", distinct(first, second))
	}
	f.wantFiles(3, nil) // 16, then 14 part-full, then 10 part-full
	f.wantDownloads(40) // every picture once; the second load took them from memory
}

func TestAFailedSheetWriteIsRetriedAndNoRowIsMadeFinalByIt(t *testing.T) {
	f := newFlow(t)
	var songs []spicetify.TrackRow
	for i := range 18 {
		songs = append(songs, flowSong(i+1, i))
	}
	f.library(flowList{songs: songs})
	f.fetched(protocol.ListSongCovers, 0, 0, 0)
	// The first file cannot be written.
	first := filepath.Join(f.artDir, "a001.tga")
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(first, 0o755); err != nil {
		t.Fatal(err)
	}

	// The sixteenth picture's write fails, and the two after it find the sheet
	// full: nothing is final.
	rows := f.songsNow(protocol.ListSongCovers, 0, 0, 18)
	if distinct(rows) != 1 || f.usedFiles() != 0 {
		t.Fatalf("rows %+v, %d files spent by a failed write", rows, f.usedFiles())
	}

	// The next request writes the sheet again: the first 16 get their cells,
	// the last two are still wanted.
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	rows = f.songsNow(protocol.ListSongCovers, 0, 0, 2)
	for i := range 16 {
		if rows[i] != (protocol.SongCover{File: 1, Cell: byte(i)}) {
			t.Fatalf("row %d is at %+v", i, rows[i])
		}
	}
	if rows[16] != (protocol.SongCover{}) || rows[17] != (protocol.SongCover{}) {
		t.Fatalf("the rows left over are at %+v", rows[16:])
	}
	written := f.wantFiles(1, nil)

	// The last two go into a sheet of their own, and the first is not written again.
	rows = f.songs(protocol.ListSongCovers, 0, 0)
	if rows[16] != (protocol.SongCover{File: 2, Cell: 0}) || rows[17] != (protocol.SongCover{File: 2, Cell: 1}) {
		t.Fatalf("the last rows are at %+v", rows[16:])
	}
	f.wantFiles(2, written)
	f.wantDownloads(18)
}

func TestTheSameAlbumReachedByThreeRoutesInOneTickIsOneAsk(t *testing.T) {
	f := newFlow(t)
	f.library(flowList{songs: []spicetify.TrackRow{flowSong(5, 0), flowSong(5, 1)}, cover: 5})
	f.results([]spicetify.Row{{Kind: protocol.RowPlaylist, Name: "Found", URI: flowResultURI, Art: true, CoverKey: flowKey(5)}},
		map[string][]spicetify.TrackRow{flowResultURI: {flowSong(5, 2)}})
	f.page.block(5)
	// The library cover, the search cover and the songs are all wanted now.
	f.src.Covers(protocol.ListRequest{Kind: protocol.ListCovers, Rev: f.libRev()})
	f.src.Covers(protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: f.searchRev()})
	f.src.SongCovers(protocol.ListRequest{Kind: protocol.ListSongCovers, Rev: f.libRev()}, f.store.Held)
	f.src.SongCovers(protocol.ListRequest{Kind: protocol.ListSearchSongCovers, Rev: f.searchRev()}, f.store.Held)
	f.until(func() bool { return f.page.downloads() >= 1 }, "the ask")
	f.page.unblock(5)

	// The two list sheets hold the same picture in the same cell, so they are
	// the same bytes and one file.
	f.covers(protocol.ListCovers, 0, 1)
	f.covers(protocol.ListSearchCovers, 0, 1)
	songs := f.songs(protocol.ListSongCovers, 0, 0)
	inSearch := f.songs(protocol.ListSearchSongCovers, 0, 0)
	want := protocol.SongCover{File: 1, Cell: 0}
	if songs[0] != want || songs[1] != want || inSearch[0] != want {
		t.Fatalf("the songs are at %+v and %+v, want the library cover's cell %+v", songs, inSearch, want)
	}
	f.wantDownloads(1)
	f.wantFiles(1, nil)
}
