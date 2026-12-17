// Package autostart turns "start with Windows" on and off for the current user
// by writing a single value under the HKCU Run key.
package autostart

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// ValueName is the name of the Run-key value that launches the companion.
const ValueName = brand.Short

// LegacyValueName is the name releases before the rename used. Migrate moves
// it to ValueName, and Set removes a leftover one.
const LegacyValueName = brand.LegacyName

// CommandLine returns the Run-key command for exe: the path in double quotes,
// with no arguments.
func CommandLine(exe string) string {
	return `"` + exe + `"`
}

// runKey is the Run key as the logic here sees it, so tests can use a fake
// and never the real registry. Remove of a missing value is not an error.
type runKey interface {
	Get(name string) (data string, expand, found bool, err error)
	Put(name, data string, expand bool) error
	Remove(name string) error
}

// Outcome says what Migrate did.
type Outcome int

const (
	Unchanged  Outcome = iota // nothing to move
	Renamed                   // the old value's data now sits under the new name
	OldRemoved                // both existed: the new one was kept, the old removed
)

// migrate moves the old value to the new name, then removes the old one. When
// the old value starts the program at exe the same data is carried over; when it
// starts another copy, this program's own command line is written instead (the
// same form Set(true) writes), so autostart stays on for the copy that is
// running. With nothing under the old name it does one read and nothing else.
// The old value is removed only once the new one is in place.
func migrate(k runKey, exe string) (Outcome, error) {
	data, expand, found, err := k.Get(LegacyValueName)
	if err != nil {
		return Unchanged, fmt.Errorf("autostart: read %s: %w", LegacyValueName, err)
	}
	if !found {
		return Unchanged, nil
	}
	_, _, haveNew, err := k.Get(ValueName)
	if err != nil {
		return Unchanged, fmt.Errorf("autostart: read %s: %w", ValueName, err)
	}
	out := OldRemoved
	if !haveNew {
		if expand || !strings.EqualFold(data, CommandLine(exe)) {
			data, expand = CommandLine(exe), false
		}
		if err := k.Put(ValueName, data, expand); err != nil {
			return Unchanged, fmt.Errorf("autostart: write %s: %w", ValueName, err)
		}
		out = Renamed
	}
	if err := k.Remove(LegacyValueName); err != nil {
		return out, fmt.Errorf("autostart: delete %s: %w", LegacyValueName, err)
	}
	return out, nil
}

// setOn writes the value for exe when on is true and removes it when it is
// false. Either way a leftover old value is removed too.
func setOn(k runKey, exe string, on bool) error {
	var first error
	if on {
		if err := k.Put(ValueName, CommandLine(exe), false); err != nil {
			return fmt.Errorf("autostart: write %s: %w", ValueName, err)
		}
	} else if err := k.Remove(ValueName); err != nil {
		// The old value is still removed: it would start the program on its own.
		first = fmt.Errorf("autostart: delete %s: %w", ValueName, err)
	}
	if err := k.Remove(LegacyValueName); err != nil {
		return errors.Join(first, fmt.Errorf("autostart: delete %s: %w", LegacyValueName, err))
	}
	return first
}

// enabledOn reports whether Windows starts the program at exe with the player's
// sign-in: the value under the current name or, when that move has not happened,
// the one under the old name points at it. A value pointing elsewhere is off.
func enabledOn(k runKey, exe string) (bool, error) {
	want := CommandLine(exe)
	for _, name := range []string{ValueName, LegacyValueName} {
		got, _, found, err := k.Get(name)
		if err != nil {
			return false, fmt.Errorf("autostart: read %s: %w", name, err)
		}
		if found && strings.EqualFold(got, want) {
			return true, nil
		}
	}
	return false, nil
}
