package spicetifycli

import (
	"errors"
	"fmt"
	"os"
)

// ReplaceExe puts the file at newPath in place of exePath. A running exe can
// be renamed on Windows but not deleted, so the old one is kept beside it as
// exePath+".old" (replacing an older ".old"). If putting the new file in
// place fails, the old one is put back and newPath is left where it was.
func ReplaceExe(newPath, exePath string) error {
	old := exePath + ".old"
	if _, err := os.Lstat(exePath); errors.Is(err, os.ErrNotExist) {
		return os.Rename(newPath, exePath)
	} else if err != nil {
		return err
	}
	if _, err := os.Lstat(newPath); err != nil {
		return err
	}
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the previous copy: %w", err)
	}
	if err := os.Rename(exePath, old); err != nil {
		return err
	}
	if err := os.Rename(newPath, exePath); err != nil {
		if rerr := os.Rename(old, exePath); rerr != nil {
			return fmt.Errorf("%w (and the previous copy could not be put back: %w)", err, rerr)
		}
		return err
	}
	return nil
}

// RepairExe puts exePath+".old" back when exePath is missing, which an
// interrupted ReplaceExe can leave. Best effort and silent.
func RepairExe(exePath string) {
	if _, err := os.Lstat(exePath); !errors.Is(err, os.ErrNotExist) {
		return
	}
	old := exePath + ".old"
	if fi, err := os.Lstat(old); err == nil && fi.Mode().IsRegular() {
		_ = os.Rename(old, exePath)
	}
}
