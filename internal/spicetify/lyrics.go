package spicetify

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// lyricsTimeout is how long the extension may take to answer a lyrics command.
// A variable so tests can shorten it.
var lyricsTimeout = 6 * time.Second

// maxLyricTextBytes bounds one line's text as read from the extension (which
// sends at most 200 characters); the lyrics layer clips further for the game.
const maxLyricTextBytes = 800

// lyricsData is a validated lyrics reply.
type lyricsData struct {
	lines []protocol.LyricLine
}

type lyricsMsg struct {
	ID     *float64          `json:"id"`
	Synced bool              `json:"synced"`
	Lines  []json.RawMessage `json:"lines"`
}

// parseLyrics returns the command id a lyrics reply answers and its lines.
// A line that is not a [milliseconds, text] pair is skipped, text is cleaned
// of control characters, times of unsynced lyrics are 0, and lines beyond
// protocol.MaxLyricLines are cut. Only a reply without a usable id is an error.
func parseLyrics(text string) (uint64, lyricsData, error) {
	var m lyricsMsg
	if !utf8.ValidString(text) {
		return 0, lyricsData{}, errBadMessage
	}
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.ID == nil || !isWhole(*m.ID) || *m.ID < 0 {
		return 0, lyricsData{}, errBadMessage
	}
	var d lyricsData
	for _, raw := range m.Lines {
		if len(d.lines) >= protocol.MaxLyricLines {
			break
		}
		var pair []json.RawMessage
		if json.Unmarshal(raw, &pair) != nil || len(pair) != 2 {
			continue
		}
		var ms float64
		var s string
		if json.Unmarshal(pair[0], &ms) != nil || json.Unmarshal(pair[1], &s) != nil || math.IsNaN(ms) || math.IsInf(ms, 0) {
			continue
		}
		line := protocol.LyricLine{Text: clipText(cleanText(s), maxLyricTextBytes)}
		if m.Synced {
			line.TimeMs = uint32(min(max(ms, 0), float64(maxMs)))
		}
		d.lines = append(d.lines, line)
	}
	return uint64(*m.ID), d, nil
}

// resolveLyrics completes the command id with the lines of a lyrics reply, if
// it is still waiting.
func (s *session) resolveLyrics(id uint64, d lyricsData) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch != nil {
		ch <- ackResult{lyrics: &d}
	}
}

// CanLyrics reports whether the connected extension can read the lyrics of a
// song.
func (s *Source) CanLyrics() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess != nil && s.hasState && s.st.canLyrics
}

// Lyrics asks the extension for the lyrics of the track with the given id and
// waits for them, at most lyricsTimeout. An extension that says the song has
// none yields an error wrapping media.ErrNoLyrics. It blocks, so it belongs on
// a goroutine of its own; it holds no lock while waiting.
func (s *Source) Lyrics(trackID string) ([]protocol.LyricLine, error) {
	if !protocol.ValidTrackID(trackID) {
		return nil, errors.New("spicetify: bad track id")
	}
	s.mu.Lock()
	sess, can := s.sess, s.hasState && s.st.canLyrics
	s.mu.Unlock()
	switch {
	case sess == nil:
		return nil, errNotConnected
	case !can:
		return nil, fmt.Errorf("%w: the extension cannot read lyrics", media.ErrUnsupported)
	}
	r, err := s.exchange(sess, "lyrics", map[string]any{"uri": trackURIPrefix + trackID}, lyricsTimeout)
	if err != nil {
		return nil, err
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.lyrics == nil {
		return nil, errors.New("spicetify: no lyrics in the answer")
	}
	return r.lyrics.lines, nil
}
