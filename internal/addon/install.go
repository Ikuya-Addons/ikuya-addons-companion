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

// ErrStagingInTheWay is returned when a folder next to the addon has the name
// of a staging folder but was not made by WoWify. It is never touched.
var ErrStagingInTheWay = errors.New("a folder next to the addon is in the way")

const (
	archiveRoot   = "WoWify"
	linkdataName  = "linkdata"
	maxEntries    = 5000
	stagingMarker = ".wowify-staging"
)

// maxTotalBytes caps the decompressed size of an archive. A variable so tests
// can lower it.
var maxTotalBytes uint64 = 64 << 20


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
	if err := clearLeftovers(addonDir, newDir, oldDir); err != nil {
		return InstallResult{}, err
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

// isOurs reports whether dir exists and carries the staging marker. A path that
// exists without the marker is not ours and yields ErrStagingInTheWay.
func isOurs(dir string) (present bool, err error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if mi, merr := os.Lstat(filepath.Join(dir, stagingMarker)); !fi.IsDir() || merr != nil || !mi.Mode().IsRegular() {
		return false, fmt.Errorf("%w: %s", ErrStagingInTheWay, dir)
	}
	return true, nil
}

// clearLeftovers removes staging folders that an earlier run made. Nothing is
// changed unless both are ours. Files an earlier failed update left in oldDir
// are put back into addonDir first.
func clearLeftovers(addonDir, newDir, oldDir string) error {
	newOurs, err := isOurs(newDir)
	if err != nil {
		return err
	}
	oldOurs, err := isOurs(oldDir)
	if err != nil {
		return err
	}
	if oldOurs {
		if err := restoreLeftover(addonDir, oldDir); err != nil {
			return err
		}
	}
	if newOurs {
		if err := os.RemoveAll(newDir); err != nil {
			return fmt.Errorf("clearing %s: %w", newDir, err)
		}
	}
	if oldOurs {
		if err := os.RemoveAll(oldDir); err != nil {
			return fmt.Errorf("clearing %s: %w", oldDir, err)
		}
	}
	return nil
}

// restoreLeftover moves what an interrupted update left in oldDir back into
// addonDir, except names addonDir already has. oldDir is left in place.
func restoreLeftover(addonDir, oldDir string) error {
	names, err := topLevel(oldDir, true)
	if err != nil {
		return fmt.Errorf("reading %s: %w", oldDir, err)
	}
	if len(names) == 0 {
		return nil
	}
	if fi, err := os.Lstat(addonDir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(addonDir, 0o755); err != nil {
			return fmt.Errorf("restoring from %s: %w", oldDir, err)
		}
	} else if err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("%q is not a folder", addonDir)
	}
	for _, n := range names {
		dst := filepath.Join(addonDir, n)
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if err := moveEntry(filepath.Join(oldDir, n), dst); err != nil {
			return fmt.Errorf("an earlier update left your previous files in %s and they could not be put back: %w", oldDir, err)
		}
	}
	return nil
}

// markStaging makes dir recognisable as a staging folder this program created.
func markStaging(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, stagingMarker), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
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
			if p == "" || p == "." || p == ".." || badWindowsName(p) {
				return nil, nil, fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
			}
		}
		if parts[0] != archiveRoot {
			return nil, nil, fmt.Errorf("%w: unexpected top-level entry %q", ErrBadArchive, parts[0])
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			return nil, nil, fmt.Errorf("%w: link entry %q", ErrBadArchive, name)
		}
		if len(parts) == 2 && strings.EqualFold(parts[1], stagingMarker) {
			return nil, nil, fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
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

// badWindowsName reports names Windows cannot store as written: reserved
// device names (with or without an extension) and names ending in a dot or space.
func badWindowsName(p string) bool {
	if strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") {
		return true
	}
	stem := strings.ToUpper(strings.TrimRight(strings.SplitN(p, ".", 2)[0], " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9'
}

// unpack writes the planned entries under dir, which must not exist yet. The
// real decompressed size is enforced, not just the declared one.
func unpack(dir string, files []archiveFile, dirs []string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	if err := markStaging(dir); err != nil {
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

// topLevel lists the names directly inside dir, excluding linkdata and, when
// skipMarker is set, the staging marker.
func topLevel(dir string, skipMarker bool) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if strings.EqualFold(e.Name(), linkdataName) || (skipMarker && e.Name() == stagingMarker) {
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
	oldNames, err := topLevel(addonDir, false)
	if err != nil {
		return false, err
	}
	newNames, err := topLevel(newDir, true)
	if err != nil {
		return false, err
	}
	if err := os.Mkdir(oldDir, 0o755); err != nil {
		return false, err
	}
	if err := markStaging(oldDir); err != nil {
		_ = os.RemoveAll(oldDir)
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
			if rerr := moveEntry(filepath.Join(oldDir, movedOld[i]), filepath.Join(addonDir, movedOld[i])); rerr != nil {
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
	names, err := topLevel(newDir, true)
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
