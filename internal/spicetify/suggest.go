package spicetify

import (
	"strings"
	"unicode"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// maxSuggestRows is how many rows a suggestion set holds.
const maxSuggestRows = 12

// Match classes of a row's name against the query, best first.
const (
	matchExact = iota
	matchPrefix
	matchWordPrefix
	matchContains
	matchRest
	matchClasses
)

// suggestKindOrder is the order kinds take turns in within one match class:
// artist, song, album, playlist; any other kind after them.
func suggestKindOrder(kind byte) int {
	switch kind {
	case protocol.RowArtist:
		return 0
	case protocol.RowSong:
		return 1
	case protocol.RowAlbum:
		return 2
	case protocol.RowPlaylist:
		return 3
	}
	return 4
}

const suggestKinds = 5

// matchClass says how well name matches the already lowercased, trimmed query q.
func matchClass(name, q string) int {
	n := strings.ToLower(strings.TrimSpace(name))
	switch {
	case n == q:
		return matchExact
	case strings.HasPrefix(n, q):
		return matchPrefix
	}
	// A word starts where a letter or digit follows something else, so a query
	// of several words ("punk fo") matches from the start of any word.
	prev := ' '
	for i, r := range n {
		isWord := unicode.IsLetter(r) || unicode.IsDigit(r)
		if isWord && !unicode.IsLetter(prev) && !unicode.IsDigit(prev) && strings.HasPrefix(n[i:], q) {
			return matchWordPrefix
		}
		prev = r
	}
	if strings.Contains(n, q) {
		return matchContains
	}
	return matchRest
}

// rankSuggestions orders rows that did not arrive in Spotify's order: by how
// well the name matches the query (exact, starts with it, a word starts with
// it, contains it, the rest), and within one class the kinds take turns
// (artist, song, album, playlist), each kind in the order its rows arrived.
// The query is compared case-insensitively after trimming, as plain text. It is
// the only place this ranking lives. It returns a new slice.
func rankSuggestions(items []libItem, query string) []libItem {
	q := strings.ToLower(strings.TrimSpace(query))
	var buckets [matchClasses][suggestKinds][]libItem
	for _, it := range items {
		c, k := matchClass(it.name, q), suggestKindOrder(it.kind)
		buckets[c][k] = append(buckets[c][k], it)
	}
	out := make([]libItem, 0, len(items))
	for c := range buckets {
		for more := true; more; {
			more = false
			for k := range buckets[c] {
				if len(buckets[c][k]) == 0 {
					continue
				}
				out = append(out, buckets[c][k][0])
				buckets[c][k] = buckets[c][k][1:]
				more = true
			}
		}
	}
	return out
}
