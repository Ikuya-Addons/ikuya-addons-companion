package main

import (
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/autostart"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// logAutostartMigration writes the one line the migration of the autostart
// entry is worth: nothing when there was nothing to move.
func logAutostartMigration(logf func(string, ...any), out autostart.Outcome, err error) {
	switch {
	case err != nil && out != autostart.Unchanged:
		logf("main: autostart entry written as %s, but the old entry could not be deleted: %v", brand.Short, err)
	case err != nil:
		logf("main: autostart entry could not be renamed: %v", err)
	case out != autostart.Unchanged:
		logf("main: autostart entry renamed to %s", brand.Short)
	}
}
