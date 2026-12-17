package spicetify

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// maxDiskCovers and maxDiskBytes bound the cover folder: over either, the least
// recently used files go. A file is the picture as the page sent it, a few KiB
// for a typical cover. maxDiskAge is how long a picture nothing asked for is
// kept. Variables so a test can shrink them.
var (
	maxDiskCovers = 1500
	maxDiskBytes  = int64(24 << 20)
	maxDiskAge    = 30 * 24 * time.Hour
)

const ( // touchAfter is how stale a file's modification time may get before a hit
	// refreshes it: reads stay cheap, and the order of use stays good to a day.
	touchAfter = 24 * time.Hour

	coverExt = ".cover"
)

// diskCovers keeps covers as the extension sent them (a small JPEG) in a
// folder of the companion's own, one file per (playlist address, cover key),
// so a restart does not fetch every picture again. Every failure to use the
// folder is silent apart from one log line; callers then work as if it were
// not there. A nil *diskCovers does nothing.
type diskCovers struct {
	dir  string
	now  func() time.Time
	on   func() bool // keeping pictures is wanted; nil means always
	logf func(string, ...any)

	warned atomic.Bool
	wasOff atomic.Bool // the folder may have been emptied since it was counted

	mu    sync.Mutex // serialises writes and pruning, which see each other's temporary files
	known bool       // count and bytes describe the folder
	count int
	bytes int64
	scans int // folder scans so far, for tests
}

func newDiskCovers(dir string, now func() time.Time, logf func(string, ...any)) *diskCovers {
	if dir == "" {
		return nil
	}
	return &diskCovers{dir: dir, now: now, logf: logf}
}

// enabled reports whether pictures are kept right now. While they are not, the
// folder is neither read nor written; someone else empties it (ClearCovers).
func (d *diskCovers) enabled() bool {
	if d.on == nil || d.on() {
		return true
	}
	d.wasOff.Store(true)
	return false
}

// ClearCovers deletes the pictures kept in dir, and dir itself when nothing
// else is in it. Files that are not the companion's pictures are left alone.
// A folder that is not there, or "", is no error.
func ClearCovers(dir string) error {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var first error
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || (!strings.HasSuffix(n, coverExt) && !strings.HasSuffix(n, ".tmp")) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	_ = os.Remove(dir) // only an empty folder goes
	return first
}

// name is the file for a cover: a hash of the address and the key, so neither
// leaks into a file name and a changed key is a new file.
func (d *diskCovers) name(uri, ck string) string {
	sum := sha256.Sum256([]byte(uri + "\x00" + ck))
	return filepath.Join(d.dir, hex.EncodeToString(sum[:16])+coverExt)
}

// load returns the picture kept for (uri, ck), or nil. A file that is empty or
// larger than the extension may send (which includes the prepared covers an
// earlier version kept) is deleted. A hit older than a day is touched. The
// caller decodes it and calls remove when it does not decode.
func (d *diskCovers) load(uri, ck string) []byte {
	if d == nil || ck == "" || !d.enabled() {
		return nil
	}
	name := d.name(uri, ck)
	b, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	if len(b) == 0 || len(b) > maxCoverBytes {
		_ = os.Remove(name)
		return nil
	}
	if fi, err := os.Stat(name); err == nil {
		if now := d.now(); now.Sub(fi.ModTime()) > touchAfter {
			_ = os.Chtimes(name, now, now)
		}
	}
	return b
}

// remove forgets the cover kept for (uri, ck).
func (d *diskCovers) remove(uri, ck string) {
	if d == nil || ck == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	name := d.name(uri, ck)
	fi, err := os.Stat(name)
	if err == nil && os.Remove(name) == nil && d.known {
		d.count--
		d.bytes -= fi.Size()
	}
}

// store keeps the picture cover for (uri, ck): a temporary file, then a rename, so a
// reader never sees half a file. It creates the folder on first use and prunes
// when over a limit.
func (d *diskCovers) store(uri, ck string, cover []byte) {
	if d == nil || ck == "" || len(cover) == 0 || len(cover) > maxCoverBytes || !d.enabled() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.wasOff.Swap(false) {
		d.known = false // counted before it was emptied
	}
	if err := d.write(uri, ck, cover); err != nil {
		if d.warned.CompareAndSwap(false, true) && d.logf != nil {
			d.logf("spicetify: the cover folder cannot be written: %v", err)
		}
		return
	}
	if !d.known {
		d.scan()
	} else {
		d.count++
		d.bytes += int64(len(cover))
	}
	if d.count > maxDiskCovers || d.bytes > maxDiskBytes {
		d.prune()
	}
}

func (d *diskCovers) write(uri, ck string, cover []byte) error {
	if err := os.MkdirAll(d.dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(d.dir, "*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(cover)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, d.name(uri, ck))
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

type diskFile struct {
	name string
	size int64
	mod  time.Time
}

// scan reads the folder: it deletes files that are not valid covers, leftover
// temporary files and covers not used for maxDiskAge, and returns the rest.
// Callers hold mu.
func (d *diskCovers) scan() []diskFile {
	d.scans++
	var out []diskFile
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		d.known, d.count, d.bytes = true, 0, 0
		return nil
	}
	var total int64
	now := d.now()
	for _, e := range entries {
		n := e.Name()
		isCover, isTmp := strings.HasSuffix(n, coverExt), strings.HasSuffix(n, ".tmp")
		if e.IsDir() || (!isCover && !isTmp) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if isTmp || fi.Size() == 0 || fi.Size() > maxCoverBytes || now.Sub(fi.ModTime()) > maxDiskAge {
			_ = os.Remove(filepath.Join(d.dir, n))
			continue
		}
		out = append(out, diskFile{filepath.Join(d.dir, n), fi.Size(), fi.ModTime()})
		total += fi.Size()
	}
	d.known, d.count, d.bytes = true, len(out), total
	return out
}

// Prune deletes the least recently used files until the folder is within its
// limits, and any file that is not a valid cover or was not used for
// maxDiskAge.
func (d *diskCovers) Prune() {
	if d == nil || !d.enabled() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prune()
}

// prune is Prune with mu held.
func (d *diskCovers) prune() {
	files := d.scan()
	slices.SortFunc(files, func(a, b diskFile) int { return a.mod.Compare(b.mod) })
	for _, f := range files {
		if d.count <= maxDiskCovers && d.bytes <= maxDiskBytes {
			return
		}
		if os.Remove(f.name) == nil {
			d.count--
			d.bytes -= f.size
		}
	}
}
