package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/autostart"
)

func TestLogAutostartMigration(t *testing.T) {
	cases := []struct {
		name string
		out  autostart.Outcome
		err  error
		want []string // one log line each; none for an unchanged entry
	}{
		{"nothing to move", autostart.Unchanged, nil, nil},
		{"renamed", autostart.Renamed, nil, []string{"main: autostart entry renamed to IkuyaAddonCompanion"}},
		{"both existed", autostart.OldRemoved, nil, []string{"main: autostart entry renamed to IkuyaAddonCompanion"}},
		{"failed", autostart.Unchanged, errors.New("denied"), []string{"main: autostart entry could not be renamed: denied"}},
		{"written, the old one not deleted", autostart.Renamed, errors.New("denied"), []string{"main: autostart entry written as IkuyaAddonCompanion, but the old entry could not be deleted: denied"}},
		{"already there, the old one not deleted", autostart.OldRemoved, errors.New("denied"), []string{"main: autostart entry written as IkuyaAddonCompanion, but the old entry could not be deleted: denied"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			logAutostartMigration(func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) }, c.out, c.err)
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Errorf("log = %q, want %q", got, c.want)
			}
		})
	}
}
