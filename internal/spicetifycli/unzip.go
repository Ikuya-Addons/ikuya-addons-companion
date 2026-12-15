package spicetifycli

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Limits on what Unzip accepts. Variables so tests can lower them.
var (
	maxEntries  = 5000
	maxUnpacked = int64(256 << 20)
)

const exeFile = "spicetify.exe"

type unzipEntry struct {
	zf   *zip.File
	rel  string // slash-separated, relative to the destination, strip removed
	dir  bool
	root bool // the spicetify.exe at the root
}

// Unzip unpacks zipPath into dest (which must exist). strip is a top folder
// removed from every entry ("" for none); an entry outside it is refused. The
// whole archive is checked before anything is written: absolute paths, "..",
// backslashes, drive letters and streams, names that clash, links and other
// non-regular entries, more than 5000 entries and more than 256 MiB all
// refuse the archive and leave nothing on disk. Files are written under a
// temporary name and renamed; a spicetify.exe at the root goes through
// ReplaceExe. If writing fails part way, what this call created is removed
// again (a file it replaced stays replaced).
func Unzip(zipPath, dest, strip string) error {
	return unzipChecked(zipPath, dest, strip, true)
}

// unzipChecked is Unzip; precheckSizes false skips the check of the declared
// sizes so a test can show the check on the bytes actually written.
func unzipChecked(zipPath, dest, strip string, precheckSizes bool) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return err
	}
	if zr == nil {
		return err
	}
	defer zr.Close()
	entries, err := planUnzip(zr.File, strip, precheckSizes)
	if err != nil {
		return err
	}
	return extract(entries, dest)
}

func badEntry(name, why string) error {
	return fmt.Errorf("the archive entry %q %s", name, why)
}

func planUnzip(files []*zip.File, strip string, precheckSizes bool) ([]unzipEntry, error) {
	if len(files) > maxEntries {
		return nil, fmt.Errorf("the archive has more than %d entries", maxEntries)
	}
	var (
		out   []unzipEntry
		total uint64
		seen  = map[string]bool{} // lower-case path -> is a directory
	)
	for _, f := range files {
		name := f.Name
		mode := f.Mode()
		isDir := mode.IsDir() || strings.HasSuffix(name, "/")
		if !isDir && !mode.IsRegular() {
			return nil, badEntry(name, "is not a plain file or folder")
		}
		parts, err := splitName(name)
		if err != nil {
			return nil, err
		}
		if strip != "" {
			if parts[0] != strip {
				return nil, badEntry(name, "is outside the expected folder")
			}
			parts = parts[1:]
			if len(parts) == 0 {
				if !isDir {
					return nil, badEntry(name, "is a file where a folder is expected")
				}
				continue
			}
		}
		total += f.UncompressedSize64
		if precheckSizes && (f.UncompressedSize64 > uint64(maxUnpacked) || total > uint64(maxUnpacked)) {
			return nil, errors.New("the archive unpacks to more than the allowed size")
		}
		rel := strings.Join(parts, "/")
		if err := claim(seen, rel, isDir); err != nil {
			return nil, badEntry(name, err.Error())
		}
		out = append(out, unzipEntry{zf: f, rel: rel, dir: isDir, root: !isDir && len(parts) == 1 && strings.EqualFold(parts[0], exeFile)})
	}
	return out, nil
}

// splitName checks an entry name and returns its path elements.
func splitName(name string) ([]string, error) {
	if name == "" || strings.ContainsAny(name, `\`) || strings.HasPrefix(name, "/") {
		return nil, badEntry(name, "has a path that is not allowed")
	}
	parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
	for _, p := range parts {
		switch {
		case p == "", p == ".", p == "..":
			return nil, badEntry(name, "has a path that is not allowed")
		case strings.ContainsAny(p, `:<>"|?*`):
			return nil, badEntry(name, "has characters Windows does not allow")
		case p[len(p)-1] == '.' || p[len(p)-1] == ' ':
			return nil, badEntry(name, "has a name Windows would change")
		case reservedName(p):
			return nil, badEntry(name, "uses a name Windows reserves for a device")
		}
		for i := 0; i < len(p); i++ {
			if p[i] < 0x20 {
				return nil, badEntry(name, "has a control character")
			}
		}
	}
	return parts, nil
}

// reservedName reports whether a path element is a Windows device name: CON,
// PRN, AUX, NUL, COM1-COM9 or LPT1-LPT9 in any case, with or without an
// extension.
func reservedName(p string) bool {
	base, _, _ := strings.Cut(p, ".")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// claim records rel and refuses a second claim on the same name, or a file
// and a folder of the same path (Windows names are case-insensitive).
func claim(seen map[string]bool, rel string, isDir bool) error {
	key := strings.ToLower(rel)
	parts := strings.Split(key, "/")
	for i := 1; i < len(parts); i++ {
		parent := strings.Join(parts[:i], "/")
		isDirParent, ok := seen[parent]
		if ok && !isDirParent {
			return errors.New("sits inside a path that is also a file")
		}
		if !ok {
			seen[parent] = true
		}
	}
	if prev, ok := seen[key]; ok {
		if isDir && prev {
			return nil // a folder listed twice, or after its contents
		}
		return errors.New("clashes with another entry of the same name")
	}
	seen[key] = isDir
	return nil
}

// tracker remembers what an extraction created so it can be undone.
type tracker struct {
	files []string
	dirs  []string
}

func (t *tracker) undo() {
	for _, f := range t.files {
		os.Remove(f)
	}
	for _, d := range slices.Backward(t.dirs) {
		os.Remove(d) // only succeeds when empty
	}
}

// mkdirAll creates dir and its missing parents, noting the new ones.
func (t *tracker) mkdirAll(dir string) error {
	if fi, err := os.Stat(dir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s is a file", dir)
		}
		return nil
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := t.mkdirAll(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	t.dirs = append(t.dirs, dir)
	return nil
}

func extract(entries []unzipEntry, dest string) (err error) {
	var tr tracker
	defer func() {
		if err != nil {
			tr.undo()
		}
	}()
	remaining := maxUnpacked
	for _, e := range entries {
		target := filepath.Join(dest, filepath.FromSlash(e.rel))
		if e.dir {
			if err = tr.mkdirAll(target); err != nil {
				return err
			}
			continue
		}
		if err = tr.mkdirAll(filepath.Dir(target)); err != nil {
			return err
		}
		var n int64
		if n, err = writeEntry(&tr, e, target, remaining); err != nil {
			return err
		}
		remaining -= n
	}
	return nil
}

// writeEntry writes one file through a temporary name in its own folder and
// renames it into place.
func writeEntry(tr *tracker, e unzipEntry, target string, remaining int64) (int64, error) {
	rc, err := e.zf.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".wowify-*.tmp")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	tr.files = append(tr.files, tmpName)
	n, err := io.Copy(tmp, io.LimitReader(rc, remaining+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > remaining {
		err = errors.New("the archive unpacks to more than the allowed size")
	}
	if err != nil {
		return 0, err
	}
	_, statErr := os.Lstat(target)
	created := statErr != nil
	if e.root {
		err = ReplaceExe(tmpName, target)
	} else {
		err = os.Rename(tmpName, target)
	}
	if err != nil {
		return 0, err
	}
	// The temp name is gone; what is at target is now this call's, unless it
	// replaced something that was there before.
	tr.files = tr.files[:len(tr.files)-1]
	if created {
		tr.files = append(tr.files, target)
	}
	return n, nil
}
