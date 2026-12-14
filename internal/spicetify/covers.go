package spicetify

import (
	"slices"
	"time"

	"github.com/wowify/wowify/companion/internal/art"
	"github.com/wowify/wowify/companion/internal/protocol"
)

const (
	// maxCoverEntries is how many playlist addresses keep a cover, or a
	// failure, at once. The oldest go first.
	maxCoverEntries = 150
	// coverRetry is how long a failed cover is left alone before it is asked
	// for again.
	coverRetry = 60 * time.Second
)

// coverTimeout is how long a cover may take. The extension allows the image
// host 8 s, so this is a little longer.
var coverTimeout = 9 * time.Second

// coverEntry is what is known about one playlist address: the cover turned
// into the game's file bytes, or that fetching it failed at time at.
type coverEntry struct {
	cover  []byte
	failed bool
	at     time.Time
}

// coverCache keeps covers by address for the life of the program, not per
// library revision: a playlist keeps its picture when another row changes.
// Source.mu guards every field.
type coverCache struct {
	entries  map[string]coverEntry
	order    []string // addresses, oldest first
	fetching bool     // one fetch at a time
}

// storeCover records the result for uri, evicting the oldest address when the
// cache is full. Callers hold mu.
func (s *Source) storeCover(uri string, cover []byte, failed bool) {
	c := &s.covers
	if c.entries == nil {
		c.entries = map[string]coverEntry{}
	}
	if _, had := c.entries[uri]; had {
		c.order = slices.DeleteFunc(c.order, func(u string) bool { return u == uri })
	}
	for len(c.order) >= maxCoverEntries {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, uri)
	c.entries[uri] = coverEntry{cover: cover, failed: failed, at: s.now()}
}

// Covers answers a covers request from what is kept; it never waits for the
// extension. For each library row from req.Offset on (at most
// protocol.MaxCoverRows) it returns the prepared cover or nil, and counts the
// rows with art whose cover is not known yet. If any is missing, one fetch is
// started when none is under way; the game asks again while rows are pending.
func (s *Source) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := protocol.CoverAnswer{Offset: req.Offset}
	if s.sess == nil || !s.lib.has {
		out.Status = protocol.ListNone
		return out
	}
	out.Rev = s.lib.rev
	if req.Rev != s.lib.rev {
		out.Status = protocol.ListStale
		return out
	}
	items := s.lib.items
	if int(req.Offset) > len(items) {
		out.Status = protocol.ListFailed
		return out
	}
	now := s.now()
	var want string
	for _, it := range items[req.Offset:min(len(items), int(req.Offset)+protocol.MaxCoverRows)] {
		var cover []byte
		if it.art {
			e, ok := s.covers.entries[it.uri]
			if ok && e.failed && now.Sub(e.at) >= coverRetry {
				ok = false
			}
			switch {
			case !ok:
				out.Pending++
				if want == "" {
					want = it.uri
				}
			case !e.failed:
				cover = e.cover
			}
		}
		out.Covers = append(out.Covers, cover)
	}
	if want != "" && !s.covers.fetching {
		sess := s.sess
		if s.spawn(func() { s.fetchCover(sess, want) }) {
			s.covers.fetching = true
		}
	}
	return out
}

// fetchCover asks the extension for one playlist's picture and keeps the
// answer. It holds no lock while it waits.
func (s *Source) fetchCover(sess *session, uri string) {
	var cover []byte
	r, err := s.exchange(sess, "cover", map[string]any{"uri": uri}, coverTimeout)
	if err == nil && r.err == nil {
		cover = art.Prepare(r.image)
	}
	s.mu.Lock()
	s.covers.fetching = false
	// A connection that ended is not the picture's fault: leave no entry, so
	// the next connection asks again.
	if s.sess == sess {
		s.storeCover(uri, cover, cover == nil)
	}
	s.mu.Unlock()
}
