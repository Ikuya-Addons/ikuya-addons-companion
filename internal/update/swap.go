package update

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// ErrNotWritable means the folder holding the running exe cannot take a new
// file, so a self-update cannot be done there.
var ErrNotWritable = errors.New(brand.Name + " cannot write to its own folder")

// Swapper replaces the running exe with a downloaded one and starts it.
// The zero value works: Exe defaults to the running executable and Start to
// a detached launch of the given path.
type Swapper struct {
	Exe   string                                // path of the running exe; empty means os.Executable
	Start func(exe string, args []string) error // starts the new process detached; nil means the real starter
}

func (s Swapper) exe() (string, error) {
	if s.Exe != "" {
		return s.Exe, nil
	}
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// Writable reports whether a file can be created beside the exe.
func (s Swapper) Writable() error {
	exe, err := s.exe()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotWritable, err)
	}
	f, err := os.CreateTemp(filepath.Dir(exe), "wowify-probe-*")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotWritable, err)
	}
	name := f.Name()
	f.Close()
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("%w: %w", ErrNotWritable, err)
	}
	return nil
}

// Swap renames the exe to exe+".old", moves newExe into its place and starts
// it with args. A running exe on Windows can be renamed but not deleted, so
// the old file is removed later by CleanupOld. If the move or the start
// fails, the old exe is put back and the original error is returned. Swap
// does not exit the process; the caller does.
func (s Swapper) Swap(newExe string, args []string) error {
	exe, err := s.exe()
	if err != nil {
		return err
	}
	fi, err := os.Stat(newExe)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 {
		return fmt.Errorf("%s is not a usable executable", newExe)
	}
	start := s.Start
	if start == nil {
		start = startDetached
	}
	old := exe + ".old"
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale %s: %w", old, err)
	}
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := moveFile(newExe, exe); err != nil {
		return rollback(exe, old, err)
	}
	if err := start(exe, args); err != nil {
		return rollback(exe, old, err)
	}
	return nil
}

// rollback removes whatever sits at exe and puts old back.
func rollback(exe, old string, cause error) error {
	if err := os.Remove(exe); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w (and the new file at %s could not be removed: %w; the previous version is at %s)", cause, exe, err, old)
	}
	if err := os.Rename(old, exe); err != nil {
		return fmt.Errorf("%w (and the previous version could not be put back: %w; it is at %s)", cause, err, old)
	}
	return cause
}

// moveFile renames src to dst, falling back to copy and remove when a rename
// is not possible (for example across volumes).
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	in.Close()
	_ = os.Remove(src)
	return nil
}

// CleanupOld removes exe+".old" left behind by an earlier Swap. Best effort
// and silent; it only ever touches that one regular file.
func CleanupOld(exe string) {
	old := exe + ".old"
	fi, err := os.Lstat(old)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	_ = os.Remove(old)
}
