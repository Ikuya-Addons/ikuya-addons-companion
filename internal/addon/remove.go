package addon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotOurs is returned by Remove when the folder is not this package's
// install: it is named otherwise, sits outside an AddOns folder, is not a
// folder, or does not hold the package's manifest. It is never touched.
var ErrNotOurs = errors.New("this folder is not an install of this addon")

// Remove deletes the package's folder addonDir, which must be
// <...>\AddOns\<p.Root>. Nothing is deleted unless all of these hold:
//
//   - the folder's name is p.Root (any case) and its parent is named AddOns,
//     else ErrNotOurs;
//   - the folder is not a junction or symlink, else ErrDevInstall;
//   - the folder holds p.TOC, else ErrNotOurs;
//   - the folder holds no runtime folder (see runtimeDirs), else
//     ErrStagingInTheWay, because those are never deleted.
//
// A folder that does not exist is success. The folder is renamed to
// <addonDir>.old, marked as a finished staging folder, and removed from there
// the way an update removes its leftovers, so an interrupted removal is
// finished by the next Remove or Install and is never restored. A .old folder
// that WoWify did not make is never touched (ErrStagingInTheWay).
func (p Package) Remove(addonDir string) error {
	dir := filepath.Clean(addonDir)
	if !strings.EqualFold(filepath.Base(dir), p.Root) ||
		!strings.EqualFold(filepath.Base(filepath.Dir(dir)), "AddOns") {
		return fmt.Errorf("%w: %q is not an AddOns\\%s folder", ErrNotOurs, addonDir, p.Root)
	}
	oldDir := dir + ".old"

	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// Nothing to remove; finish what an interrupted removal left behind.
		return clearOld(oldDir)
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
	if err := refuseLinkdata(dir); err != nil {
		return err
	}
	if err := clearOld(oldDir); err != nil {
		return err
	}

	if err := moveEntry(dir, oldDir); err != nil {
		return fmt.Errorf("removing %s: %w", dir, err)
	}
	// The sentinel says the contents are a finished previous version, so a later
	// update drops them instead of restoring them into a new install.
	err = markStaging(oldDir)
	if err == nil {
		err = writeEmpty(oldDir, doneSentinel)
	}
	if err != nil {
		if rerr := moveEntry(oldDir, dir); rerr != nil {
			return fmt.Errorf("removing %s: %w (putting it back also failed, it is in %s: %w)", dir, err, oldDir, rerr)
		}
		return fmt.Errorf("removing %s: %w", dir, err)
	}
	if err := removeStaging(oldDir); err != nil {
		return fmt.Errorf("removing %s: %w", oldDir, err)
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
