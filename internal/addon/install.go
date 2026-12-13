package addon

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrDevInstall is returned when the addon folder is a junction or symlink (a
// developer's checkout). Such a folder is never written to.
var ErrDevInstall = errors.New("this is a development install; WoWify will not change it")

// ErrBadArchive is returned when the release archive is not shaped like a
// WoWify release, or tries to write outside its own folder.
var ErrBadArchive = errors.New("the addon archive is not in the expected layout")

const (
	archiveRoot   = "WoWify"
	linkdataName  = "linkdata"
	maxEntries    = 5000
	maxTotalBytes = 64 << 20
)

// InstallResult describes a finished install.
type InstallResult struct {
	// Version is the "## Version:" value of the installed WoWify.toc.
	Version string
	// NewFiles is true when at least one file did not exist before, so the game
	// needs a restart rather than /reload to index it. A fresh install is always
	// true.
	NewFiles bool
}

// moveEntry renames one entry. It is a variable so tests can inject failures.
var moveEntry = os.Rename

type archiveFile struct {
	zf  *zip.File
	rel string // slash separated, relative to the WoWify folder
}

// Install unpacks the release archive at zipPath into addonDir. The linkdata
// folder inside addonDir belongs to the link channel: it is never read, moved or
// deleted, and the archive's own linkdata entries are skipped. If anything fails
// after the first move, the previous files are put back.
func Install(zipPath, addonDir string) (InstallResult, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return InstallResult{}, fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	defer zr.Close()

	files, dirs, err := planArchive(zr.File)
	if err != nil {
		return InstallResult{}, err
	}

	parent := filepath.Dir(addonDir)
	if fi, err := os.Stat(parent); err != nil || !fi.IsDir() {
		return InstallResult{}, fmt.Errorf("the AddOns folder %q does not exist", parent)
	}
	if Inspect(addonDir).Dev {
		return InstallResult{}, ErrDevInstall
	}

	newDir, oldDir := addonDir+".new", addonDir+".old"
	if err := os.RemoveAll(newDir); err != nil {
		return InstallResult{}, fmt.Errorf("clearing %s: %w", newDir, err)
	}
	if err := os.RemoveAll(oldDir); err != nil {
		return InstallResult{}, fmt.Errorf("clearing %s: %w", oldDir, err)
	}

	existing := false
	if fi, err := os.Lstat(addonDir); err == nil {
		if !fi.IsDir() {
			return InstallResult{}, fmt.Errorf("%q is not a folder", addonDir)
		}
		existing = true
	}

	if err := unpack(newDir, files, dirs); err != nil {
		_ = os.RemoveAll(newDir)
		return InstallResult{}, err
	}

	newFiles := true
	if existing {
		newFiles = hasNewFiles(addonDir, files)
	}

	keepOld := false
	defer func() {
		_ = os.RemoveAll(newDir)
		if !keepOld {
			_ = os.RemoveAll(oldDir)
		}
	}()

	if existing {
		keepOld, err = swapExisting(addonDir, newDir, oldDir)
	} else {
		err = installFresh(addonDir, newDir)
	}
	if err != nil {
		return InstallResult{}, err
	}
	return InstallResult{Version: Inspect(addonDir).Version, NewFiles: newFiles}, nil
}

// planArchive validates every entry and returns the files and directories to
// unpack, with paths relative to the WoWify folder.
func planArchive(entries []*zip.File) (files []archiveFile, dirs []string, err error) {
	if len(entries) > maxEntries {
		return nil, nil, fmt.Errorf("%w: too many entries", ErrBadArchive)
	}
	var total uint64
	hasTOC := false
	for _, f := range entries {
		name := f.Name
		if name == "" || strings.ContainsAny(name, "\\:") || strings.HasPrefix(name, "/") {
			return nil, nil, fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
		}
		isDir := strings.HasSuffix(name, "/")
		parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
		for _, p := range parts {
			if p == "" || p == "." || p == ".." {
				return nil, nil, fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
			}
		}
		if parts[0] != archiveRoot {
			return nil, nil, fmt.Errorf("%w: unexpected top-level entry %q", ErrBadArchive, parts[0])
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			return nil, nil, fmt.Errorf("%w: link entry %q", ErrBadArchive, name)
		}
		if len(parts) == 1 {
			if !isDir {
				return nil, nil, fmt.Errorf("%w: %q is not a folder", ErrBadArchive, name)
			}
			continue
		}
		if strings.EqualFold(parts[1], linkdataName) {
			continue
		}
		rel := strings.Join(parts[1:], "/")
		if isDir {
			dirs = append(dirs, rel)
			continue
		}
		total += f.UncompressedSize64
		if total > maxTotalBytes {
			return nil, nil, fmt.Errorf("%w: too large", ErrBadArchive)
		}
		if rel == tocName {
			hasTOC = true
		}
		files = append(files, archiveFile{zf: f, rel: rel})
	}
	if !hasTOC {
		return nil, nil, fmt.Errorf("%w: no %s", ErrBadArchive, tocName)
	}
	return files, dirs, nil
}

// unpack writes the planned entries under dir, which must not exist yet. The
// real decompressed size is enforced, not just the declared one.
func unpack(dir string, files []archiveFile, dirs []string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(d)), 0o755); err != nil {
			return err
		}
	}
	budget := int64(maxTotalBytes)
	for _, f := range files {
		dst := filepath.Join(dir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		n, err := extract(f.zf, dst, budget)
		if err != nil {
			return err
		}
		budget -= n
	}
	return nil
}

func extract(zf *zip.File, dst string, budget int64) (int64, error) {
	rc, err := zf.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(rc, budget+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	if n > budget {
		return 0, fmt.Errorf("%w: too large", ErrBadArchive)
	}
	return n, nil
}

// hasNewFiles reports whether any planned file is absent from the installed
// folder (compared case-insensitively, linkdata excluded).
func hasNewFiles(addonDir string, files []archiveFile) bool {
	old := map[string]bool{}
	_ = filepath.WalkDir(addonDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(addonDir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if strings.EqualFold(strings.SplitN(filepath.ToSlash(rel), "/", 2)[0], linkdataName) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			old[strings.ToLower(filepath.ToSlash(rel))] = true
		}
		return nil
	})
	for _, f := range files {
		if !old[strings.ToLower(f.rel)] {
			return true
		}
	}
	return false
}

// topLevel lists the names directly inside dir, excluding linkdata.
func topLevel(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if strings.EqualFold(e.Name(), linkdataName) {
			continue
		}
		names = append(names, e.Name())
	}
	return names, nil
}

// swapExisting moves the current entries (except linkdata) into oldDir and the
// new ones into addonDir. On failure it restores the old entries; keepOld is
// true when that restore itself failed and oldDir must be left for the user.
func swapExisting(addonDir, newDir, oldDir string) (keepOld bool, err error) {
	oldNames, err := topLevel(addonDir)
	if err != nil {
		return false, err
	}
	newNames, err := topLevel(newDir)
	if err != nil {
		return false, err
	}
	if err := os.Mkdir(oldDir, 0o755); err != nil {
		return false, err
	}
	var movedOld, movedNew []string
	rollback := func(cause error) (bool, error) {
		var errs []error
		for i := len(movedNew) - 1; i >= 0; i-- {
			if rerr := os.RemoveAll(filepath.Join(addonDir, movedNew[i])); rerr != nil {
				errs = append(errs, rerr)
			}
		}
		for i := len(movedOld) - 1; i >= 0; i-- {
			if rerr := os.Rename(filepath.Join(oldDir, movedOld[i]), filepath.Join(addonDir, movedOld[i])); rerr != nil {
				errs = append(errs, rerr)
			}
		}
		if len(errs) > 0 {
			return true, fmt.Errorf("%w (restoring the previous files also failed, they are kept in %s: %v)",
				cause, oldDir, errors.Join(errs...))
		}
		return false, cause
	}
	for _, n := range oldNames {
		if err := moveEntry(filepath.Join(addonDir, n), filepath.Join(oldDir, n)); err != nil {
			return rollback(err)
		}
		movedOld = append(movedOld, n)
	}
	for _, n := range newNames {
		if err := moveEntry(filepath.Join(newDir, n), filepath.Join(addonDir, n)); err != nil {
			return rollback(err)
		}
		movedNew = append(movedNew, n)
	}
	return false, nil
}

// installFresh creates addonDir and moves the unpacked entries in. On failure
// everything added, including the folder, is removed.
func installFresh(addonDir, newDir string) error {
	names, err := topLevel(newDir)
	if err != nil {
		return err
	}
	if err := os.Mkdir(addonDir, 0o755); err != nil {
		return err
	}
	for _, n := range names {
		if err := moveEntry(filepath.Join(newDir, n), filepath.Join(addonDir, n)); err != nil {
			_ = os.RemoveAll(addonDir)
			return err
		}
	}
	return nil
}
