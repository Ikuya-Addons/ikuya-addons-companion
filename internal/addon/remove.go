package addon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrNotOurs is returned by Remove when the folder is not this package's
// install: it is named otherwise, sits outside an AddOns folder, is not a
// folder, or does not hold the package's manifest. It is never touched.
var ErrNotOurs = errors.New("this folder is not an install of this addon")

// Remove deletes the package's folder addonDir, which must be an absolute path
// ending in AddOns\<p.Root>. Nothing is touched unless all of these hold:
//
//   - the path is absolute, the folder's name is p.Root (any ASCII case) and its
//     parent is named AddOns, else ErrNotOurs;
//   - the folder is not a junction or symlink, else ErrDevInstall;
//   - the folder holds p.TOC, else ErrNotOurs.
//
// A folder that does not exist is success; a leftover <addonDir>.old that
// WoWify made is cleaned up then, and one it did not make is left alone. The
// folder is marked as a staging folder, renamed to <addonDir>.old and removed
// from there the way an update removes its leftovers, so an interrupted removal
// is finished by the next Remove or Install and is never restored. The marker
// is written before the rename, so no moment exists in which the renamed folder
// is unmarked. A .old folder that WoWify did not make blocks the removal
// (ErrStagingInTheWay). A folder holding a runtime folder (see runtimeDirs) is
// refused with ErrStagingInTheWay before anything is moved or marked.
func (p Package) Remove(addonDir string) error {
	if !filepath.IsAbs(addonDir) {
		return fmt.Errorf("%w: %q is not an absolute path", ErrNotOurs, addonDir)
	}
	dir := filepath.Clean(addonDir)
	if !p.hasRootName(dir) || !asciiEqualFold(filepath.Base(filepath.Dir(dir)), "AddOns") {
		return fmt.Errorf("%w: %q is not an AddOns\\%s folder", ErrNotOurs, addonDir, p.Root)
	}
	oldDir := dir + ".old"

	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// Nothing to remove; finish what an interrupted removal left behind.
		return clearOldIfOurs(oldDir)
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 || isReparsePoint(dir) {
		return ErrDevInstall
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: %q is not a folder", ErrNotOurs, dir)
	}
	if ti, err := os.Lstat(filepath.Join(dir, p.TOC)); err != nil || !ti.Mode().IsRegular() {
		return fmt.Errorf("%w: %q holds no %s", ErrNotOurs, dir, p.TOC)
	}
	// Runtime folders are never deleted, so a folder that holds one is left whole.
	if err := refuseLinkdata(dir); err != nil {
		return err
	}
	if err := clearOld(oldDir); err != nil {
		return err
	}

	// Marker first: whatever the rename does, the folder is never unmarked after it.
	if err := markStaging(dir); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("removing %s: %w", dir, err)
	}
	if err := moveEntry(dir, oldDir); err != nil {
		_ = os.Remove(filepath.Join(dir, stagingMarker))
		return fmt.Errorf("removing %s: %w", dir, err)
	}
	// The folder may have been swapped for a link after the checks above. A link
	// is never read or deleted through.
	if isReparsePoint(oldDir) {
		return ErrDevInstall
	}
	// The sentinel says the contents are a finished previous version, so a later
	// update drops them instead of restoring them into a new install.
	if err := writeEmpty(oldDir, doneSentinel); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("removing %s: %w", oldDir, err)
	}
	if err := removeStaging(oldDir); err != nil {
		return fmt.Errorf("removing %s: %w", oldDir, err)
	}
	return nil
}

// clearOldIfOurs removes oldDir when WoWify made it. One it did not make is not
// an error here: it is left as it is.
func clearOldIfOurs(oldDir string) error {
	if err := clearOld(oldDir); err != nil && !errors.Is(err, ErrStagingInTheWay) {
		return err
	}
	return nil
}

// clearOld removes oldDir when it is a staging folder WoWify made, and does
// nothing when it is absent.
func clearOld(oldDir string) error {
	ours, err := isOurs(oldDir)
	if err != nil || !ours {
		return err
	}
	if err := refuseLinkdata(oldDir); err != nil {
		return err
	}
	if err := removeStaging(oldDir); err != nil {
		return fmt.Errorf("clearing %s: %w", oldDir, err)
	}
	return nil
}
