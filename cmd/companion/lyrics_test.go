package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

type titledPlayer struct{ stubPlayer }

func (titledPlayer) State(time.Time) protocol.State {
	return protocol.State{Title: "Song", Artist: "Band"}
}

func TestOpenLyricsPlayerFollowsTheOnlineLyricsSettingWithoutARestart(t *testing.T) {
	old := newSystemPlayer
	newSystemPlayer = func(string) (media.Player, error) { return titledPlayer{}, nil }
	t.Cleanup(func() { newSystemPlayer = old })

	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"), config.Config{})
	l := testLink(t)
	p, err := openLyricsPlayer(store, l, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	if rev := p.State(time.Now()).LyricsRev; rev != 0 {
		t.Fatalf("revision %d with online lyrics off", rev)
	}
	if _, err := store.Update(func(c *config.Config) { c.OnlineLyrics = true }); err != nil {
		t.Fatal(err)
	}
	if rev := p.State(time.Now()).LyricsRev; rev == 0 {
		t.Fatal("no revision after turning online lyrics on")
	}
	if _, err := store.Update(func(c *config.Config) { c.OnlineLyrics = false }); err != nil {
		t.Fatal(err)
	}
	if rev := p.State(time.Now()).LyricsRev; rev != 0 {
		t.Fatalf("revision %d after turning it off", rev)
	}
}
