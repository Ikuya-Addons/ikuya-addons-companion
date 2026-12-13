package media

import (
	"testing"
	"time"
)

func TestSelectPrefersConfigured(t *testing.T) {
	s := []SessionInfo{
		{AppID: "Chrome", Playing: true},
		{AppID: "Foo.Music"},
		{AppID: "Other.MUSIC.app"},
	}
	if got := Select(s, "music"); got != 1 {
		t.Fatalf("got %d, want 1 (first case-insensitive match in slice order)", got)
	}
}

func TestSelectDefaultsToSpotify(t *testing.T) {
	s := []SessionInfo{
		{AppID: "Chrome", Playing: true},
		{AppID: "Spotify.exe"},
	}
	if got := Select(s, ""); got != 1 {
		t.Fatalf("got %d, want 1", got)
	}
}

func TestSelectFallsBackToPlaying(t *testing.T) {
	s := []SessionInfo{
		{AppID: "A"},
		{AppID: "B", Playing: true},
		{AppID: "C", Playing: true},
	}
	if got := Select(s, "spotify"); got != 1 {
		t.Fatalf("got %d, want 1", got)
	}
}

func TestSelectMostRecent(t *testing.T) {
	t0 := time.Unix(1000, 0)
	s := []SessionInfo{
		{AppID: "A", LastPlayed: t0},
		{AppID: "B", LastPlayed: t0.Add(time.Minute)},
		{AppID: "C", LastPlayed: t0.Add(time.Minute)},
		{AppID: "D"},
	}
	if got := Select(s, "spotify"); got != 1 {
		t.Fatalf("got %d, want 1 (latest, ties to lowest index)", got)
	}
}

func TestSelectNoSessions(t *testing.T) {
	if got := Select(nil, "spotify"); got != -1 {
		t.Fatalf("got %d, want -1", got)
	}
	if got := Select([]SessionInfo{}, ""); got != -1 {
		t.Fatalf("got %d, want -1", got)
	}
}

func TestSelectPausedOnlySession(t *testing.T) {
	s := []SessionInfo{{AppID: "A"}, {AppID: "B"}}
	if got := Select(s, "spotify"); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestSelectAnySkipsPreference(t *testing.T) {
	for _, pref := range []string{AnyApp, "ANY", "  Any "} {
		s := []SessionInfo{
			{AppID: "Company.Player"},
			{AppID: "Chrome", Playing: true},
		}
		if got := Select(s, pref); got != 1 {
			t.Fatalf("%q: got %d, want 1 (the playing session, not an AppID containing \"any\")", pref, got)
		}
	}
}

func TestSelectAnyStillFallsBackToRecent(t *testing.T) {
	t0 := time.Unix(1000, 0)
	s := []SessionInfo{
		{AppID: "Company.Player", LastPlayed: t0},
		{AppID: "B", LastPlayed: t0.Add(time.Minute)},
	}
	if got := Select(s, AnyApp); got != 1 {
		t.Fatalf("got %d, want 1", got)
	}
}

func TestSelectEmptyStillMeansSpotify(t *testing.T) {
	s := []SessionInfo{
		{AppID: "Company.Player", Playing: true},
		{AppID: "Spotify.exe"},
	}
	if got := Select(s, ""); got != 1 {
		t.Fatalf("got %d, want 1", got)
	}
}
