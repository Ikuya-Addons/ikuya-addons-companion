package spicetify

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

const lyricsTrack = "aaaaaaaaaaaaaaaaaaaaaa"

type lyricsResult struct {
	lines []protocol.LyricLine
	err   error
}

func lyricsUp(t *testing.T) (*testServer, *client, *Source) {
	t.Helper()
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": map[string]any{"seek": true, "lyrics": true}}))
	waitUntil(t, p.CanLyrics, "can lyrics")
	return ts, c, p
}

// askLyrics runs Source.Lyrics on a goroutine and returns the extension's
// command and a channel that gets the result.
func askLyrics(t *testing.T, c *client, p *Source) (map[string]any, <-chan lyricsResult) {
	t.Helper()
	out := make(chan lyricsResult, 1)
	go func() {
		lines, err := p.Lyrics(lyricsTrack)
		out <- lyricsResult{lines, err}
	}()
	return recvCmd(t, c, "lyrics"), out
}

func awaitLyrics(t *testing.T, out <-chan lyricsResult) lyricsResult {
	t.Helper()
	select {
	case r := <-out:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Lyrics did not return")
		return lyricsResult{}
	}
}

func TestLyricsSyncedReply(t *testing.T) {
	_, c, p := lyricsUp(t)
	cmd, out := askLyrics(t, c, p)
	arg, _ := cmd["arg"].(map[string]any)
	if arg["uri"] != "spotify:track:"+lyricsTrack {
		t.Fatalf("arg %v", cmd["arg"])
	}
	c.sendJSON(map[string]any{"type": "lyrics", "id": cmd["id"], "synced": true,
		"lines": []any{[]any{1500, "First"}, []any{4000.9, ""}, []any{9000, "Zażółć ♪"}}})
	r := awaitLyrics(t, out)
	want := []protocol.LyricLine{{TimeMs: 1500, Text: "First"}, {TimeMs: 4000, Text: ""}, {TimeMs: 9000, Text: "Zażółć ♪"}}
	if r.err != nil || fmt.Sprint(r.lines) != fmt.Sprint(want) {
		t.Fatalf("got %v, %v; want %v", r.lines, r.err, want)
	}
}

func TestLyricsUnsyncedReplyHasNoTimes(t *testing.T) {
	_, c, p := lyricsUp(t)
	cmd, out := askLyrics(t, c, p)
	c.sendJSON(map[string]any{"type": "lyrics", "id": cmd["id"], "synced": false,
		"lines": []any{[]any{0, "One"}, []any{777, "Two"}}})
	r := awaitLyrics(t, out)
	if r.err != nil || len(r.lines) != 2 || r.lines[0].TimeMs != 0 || r.lines[1].TimeMs != 0 || r.lines[1].Text != "Two" {
		t.Fatalf("got %v, %v", r.lines, r.err)
	}
}

func TestLyricsReplyIsReadDefensively(t *testing.T) {
	_, c, p := lyricsUp(t)
	cmd, out := askLyrics(t, c, p)
	lines := []any{
		[]any{1, "kept"},
		"not a pair",
		[]any{1, 2},
		[]any{"1", "text"},
		[]any{1},
		[]any{1, "a", "b"},
		nil,
		[]any{-5, "negative"},
		[]any{2, "tab\tand\x01control"},
	}
	for i := range 450 {
		lines = append(lines, []any{10 + i, "more"})
	}
	c.sendJSON(map[string]any{"type": "lyrics", "id": cmd["id"], "synced": true, "lines": lines})
	r := awaitLyrics(t, out)
	if r.err != nil || len(r.lines) != protocol.MaxLyricLines {
		t.Fatalf("%d lines, %v", len(r.lines), r.err)
	}
	if r.lines[0].Text != "kept" || r.lines[1].Text != "negative" || r.lines[1].TimeMs != 0 || r.lines[2].Text != "tabandcontrol" {
		t.Fatalf("lines %v", r.lines[:3])
	}
}

func TestLyricsNoLyricsAckIsFinalAndOthersAreNot(t *testing.T) {
	for _, c := range []struct {
		reason string
		noneIs bool
	}{{"no lyrics", true}, {"unavailable", false}, {"timeout", false}, {"failed", false}, {"bad argument", false}} {
		_, cl, p := lyricsUp(t)
		cmd, out := askLyrics(t, cl, p)
		cl.sendJSON(map[string]any{"type": "ack", "id": cmd["id"], "ok": false, "error": c.reason})
		r := awaitLyrics(t, out)
		if r.err == nil || errors.Is(r.err, media.ErrNoLyrics) != c.noneIs {
			t.Errorf("%q: error %v, no-lyrics %v", c.reason, r.err, c.noneIs)
		}
	}
}

func TestLyricsTimesOut(t *testing.T) {
	old := lyricsTimeout
	lyricsTimeout = 80 * time.Millisecond
	t.Cleanup(func() { lyricsTimeout = old })
	_, c, p := lyricsUp(t)
	_, out := askLyrics(t, c, p) // never answered
	if r := awaitLyrics(t, out); r.err == nil || errors.Is(r.err, media.ErrNoLyrics) {
		t.Fatalf("error %v", r.err)
	}
}

func TestLyricsRefusedWithoutTheCapabilityOrAnId(t *testing.T) {
	ts := startTest(t)
	p := ts.srv.Player()
	if p.CanLyrics() {
		t.Fatal("can lyrics with no extension")
	}
	if _, err := p.Lyrics(lyricsTrack); err == nil {
		t.Fatal("no extension, no error")
	}
	c, _ := ts.pair()
	c.sendJSON(goodState(nil)) // an extension that predates lyrics
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Song" }, "state")
	if p.CanLyrics() {
		t.Fatal("can lyrics without the flag")
	}
	if _, err := p.Lyrics(lyricsTrack); !errors.Is(err, media.ErrUnsupported) {
		t.Fatalf("error %v", err)
	}
	c.sendJSON(goodState(map[string]any{"can": map[string]any{"lyrics": true}}))
	waitUntil(t, p.CanLyrics, "can lyrics")
	if _, err := p.Lyrics("short"); err == nil {
		t.Fatal("a bad id was sent")
	}
}

func TestLyricsReplyWithoutAUsableIdIsIgnored(t *testing.T) {
	for _, text := range []string{`{"type":"lyrics","lines":[]}`, `{"type":"lyrics","id":-1}`, `{"type":"lyrics","id":"x"}`, `not json`} {
		if _, _, err := parseLyrics(text); err == nil {
			t.Errorf("%q parsed", text)
		}
	}
}
