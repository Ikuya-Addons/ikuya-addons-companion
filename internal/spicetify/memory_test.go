package spicetify

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// memCovers writes n distinct 300x300 JPEGs, the size of a streaming
// service's thumbnail, into a cover folder and returns the library naming them.
func memCovers(t testing.TB, dir string, n int) []libItem {
	t.Helper()
	d := newDiskCovers(dir, time.Now, nil)
	items := make([]libItem, n)
	for i := range items {
		m := image.NewRGBA(image.Rect(0, 0, 300, 300))
		for p := 0; p < len(m.Pix); p += 4 {
			x, y := (p/4)%300, (p/4)/300
			m.Pix[p], m.Pix[p+1], m.Pix[p+2], m.Pix[p+3] = byte(x+i*7), byte(y+i*3), byte((x*y)>>4+i), 255
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, m, nil); err != nil {
			t.Fatal(err)
		}
		items[i] = libItem{kind: protocol.RowPlaylist, name: fmt.Sprint("P", i), uri: fmt.Sprint("spotify:playlist:", i), art: true, ck: fmt.Sprintf("%012x", i)}
		d.store(imageDiskKey, items[i].ck, b.Bytes())
	}
	return items
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapAlloc)
}

// loadedSource returns a source whose library of n covered playlists has been
// read from the cover folder, with the heap in use before that and the most
// it reached while the covers were being prepared.
func loadedSource(t testing.TB, n int, trim func()) (src *Source, items []libItem, base, peak int64) {
	t.Helper()
	dir := t.TempDir()
	items = memCovers(t, dir, n)
	base = liveHeap()

	src = newSource(time.Now, func(f func()) bool { go f(); return true })
	src.disk = newDiskCovers(dir, time.Now, nil)
	src.trim = trim
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{})

	var top atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			runtime.ReadMemStats(&ms)
			if h := int64(ms.HeapAlloc); h > top.Load() {
				top.Store(h)
			}
		}
	}()
	src.applyLibrary(sess, items)
	deadline := time.Now().Add(30 * time.Second)
	for {
		src.mu.Lock()
		have := len(src.covers.entries)
		src.mu.Unlock()
		if have == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d covers loaded", have)
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	<-done
	return src, items, base, top.Load() - base
}

// A library of 300 playlists with covers: what the cache holds once they are
// loaded and every sheet of it has been asked for. The numbers are logged so
// a change can be compared; the limit only catches a large regression (every
// sheet kept as well as its cells, or a cover kept twice).
func TestCoverCacheMemory(t *testing.T) {
	src, items, base, peak := loadedSource(t, 300, nil)
	loaded := liveHeap() - base
	for off := 0; off < len(items); off += protocol.MaxCoverRows {
		if a := src.Covers(coversReq(1, uint16(off))); a.Pending != 0 {
			t.Fatalf("offset %d: %d pending", off, a.Pending)
		}
	}
	withSheets := liveHeap() - base
	runtime.KeepAlive(src)
	t.Logf("covers loaded: live %d KiB; peak during the load %d KiB; after every sheet was asked for: live %d KiB",
		loaded>>10, peak>>10, withSheets>>10)
	if limit := int64(len(items)*art.CellBytes) + int64(maxBuiltSheets*art.SheetBytes) + 2<<20; withSheets > limit {
		t.Errorf("the cover cache holds %d KiB for %d covers, more than %d KiB", withSheets>>10, len(items), limit>>10)
	}
}

// Sheets are made again from cells on demand: a covers answer that has to
// build every sheet it names stays far under a millisecond, and one the cache
// holds costs only the lookups.
func BenchmarkCoversAnswer(b *testing.B) {
	src, _, _, _ := loadedSource(b, 300, nil)
	for _, c := range []struct {
		name string
		cold bool
	}{{"cached", false}, {"rebuilt", true}} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if c.cold {
					src.mu.Lock()
					src.dropSheets()
					src.mu.Unlock()
				}
				// Rows 15..44 touch three blocks, the most a covers answer can.
				if a := src.Covers(coversReq(1, 15)); a.Pending != 0 {
					b.Fatal("pending")
				}
			}
		})
	}
}

// The memory a burst of cover work used is asked to be returned once the
// whole library has been prepared, not before.
func TestCoverLoadAsksForMemoryToBeReturned(t *testing.T) {
	var asked atomic.Int32
	src, _, _, _ := loadedSource(t, 40, func() { asked.Add(1) })
	deadline := time.Now().Add(5 * time.Second)
	for asked.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times, want once for one library", asked.Load())
	}
	runtime.KeepAlive(src)
}
