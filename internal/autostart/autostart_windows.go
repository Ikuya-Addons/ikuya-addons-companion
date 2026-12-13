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
// Deleting a missing value or key is not an error.
func Set(on bool) error {
	if on {
		exe, err := currentExe()
		if err != nil {
			return fmt.Errorf("autostart: locate executable: %w", err)
		}
		k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("autostart: open run key: %w", err)
		}
		defer k.Close()
		if err := k.SetStringValue(ValueName, CommandLine(exe)); err != nil {
			return fmt.Errorf("autostart: write %s: %w", ValueName, err)
		}
		return nil
	}

	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("autostart: open run key: %w", err)
	}
	defer k.Close()
	if err := k.DeleteValue(ValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("autostart: delete %s: %w", ValueName, err)
	}
	return nil
}
