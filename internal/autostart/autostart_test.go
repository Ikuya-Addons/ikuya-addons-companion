package autostart

import "testing"

func TestCommandLineQuotes(t *testing.T) {
	const exe = `C:\Program Files\WoWify\wowify-companion.exe`
	want := `"` + exe + `"`
	if got := CommandLine(exe); got != want {
		t.Fatalf("CommandLine(%q) = %q, want %q", exe, got, want)
	}
}
