//go:build windows

package autostart

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// runKeyPath is the per-user Run key. Tests point it at a throwaway key.
var runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// currentExe reports the path of the running executable. Tests replace it.
var currentExe = os.Executable

// Enabled reports whether the Run value exists and points at this executable.
// A missing key or value is not an error; a value pointing elsewhere is off.
func Enabled() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("autostart: open run key: %w", err)
	}
	defer k.Close()

	got, _, err := k.GetStringValue(ValueName)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("autostart: read %s: %w", ValueName, err)
	}

	exe, err := currentExe()
	if err != nil {
		return false, fmt.Errorf("autostart: locate executable: %w", err)
	}
	return strings.EqualFold(got, CommandLine(exe)), nil
}

// Set writes the Run value when on is true and deletes it when on is false.
// Deleting a missing value or key is not an error. A leftover value under the
// old name is removed either way.
func Set(on bool) error {
	exe := ""
	if on {
		var err error
		if exe, err = currentExe(); err != nil {
			return fmt.Errorf("autostart: locate executable: %w", err)
		}
	}
	return setOn(registryKey{}, exe, on)
}

// Migrate moves a Run value left by an earlier release to the current name,
// with the same data. See migrate.
func Migrate() (Outcome, error) { return migrate(registryKey{}) }

// registryKey is the real Run key. Each call opens and closes it.
type registryKey struct{}

func (registryKey) Get(name string) (data string, expand, found bool, err error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, err
	}
	defer k.Close()
	data, typ, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, err
	}
	return data, typ == registry.EXPAND_SZ, true, nil
}

func (registryKey) Put(name, data string, expand bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if expand {
		return k.SetExpandStringValue(name, data)
	}
	return k.SetStringValue(name, data)
}

func (registryKey) Remove(name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}
