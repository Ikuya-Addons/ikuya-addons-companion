package smtc

import (
	"bytes"
	"time"
)

// snapshot is the cached view of the selected session. It holds only plain
// values, so State never touches WinRT.
type snapshot struct {
	present                                       bool
	source, title, artist, album                  string
	playing                                       bool
	pos, end                                      time.Duration // relative to the timeline start
	updatedTicks                                  int64
	startTicks                                    int64 // timeline StartTime, for seek
	shuffle                                       bool
	repeat                                        byte
	canSeek, canNext, canPrev, canShuffle, canRep bool
}

// normalize drops what State cannot show: while paused the report time does
// not affect the position.
func (s snapshot) normalize() snapshot {
	if !s.playing {
		s.updatedTicks = 0
	}
	return s
}

// snapshotsDiffer reports whether b is a real change from a, i.e. whether
// Changes() should tick.
func snapshotsDiffer(a, b snapshot) bool { return a.normalize() != b.normalize() }

type sessionDecision int

const (
	decideKeep   sessionDecision = iota // same app: keep the subscribed session
	decideSwitch                        // different app or none yet: subscribe to the chosen one
	decideDrop                          // nothing chosen: release the current session
)

// decideSession compares the chosen session with the current one by app id.
// The same id is kept unless the manager reported a sessions change (the app
// may have restarted under the same id, or one of two same-id windows closed)
// or reading the current session failed (it is dead).
func decideSession(haveCur bool, curID string, haveChosen bool, chosenID string, sessionsChanged, readFailed bool) sessionDecision {
	switch {
	case !haveChosen:
		return decideDrop
	case haveCur && curID == chosenID && !sessionsChanged && !readFailed:
		return decideKeep
	}
	return decideSwitch
}

// seekTicks converts a seek target in ticks relative to the track start (what
// planCommand returns) to the absolute timeline position WinRT expects, by
// adding the timeline StartTime.
func seekTicks(relTicks, startTicks int64) int64 { return relTicks + startTicks }

// protocolRepeat maps Windows.Media.MediaPlaybackAutoRepeatMode (None 0,
// Track 1, List 2) to the protocol's 0 off, 1 all, 2 one.
func protocolRepeat(v int32) byte {
	switch v {
	case repeatList:
		return 1
	case repeatTrack:
		return 2
	}
	return 0
}

// sessionDead reports whether a session is dead: only an error (an HRESULT
// failure) from the playback-info or timeline getter counts. A nil result
// with a nil error is a live app that reports nothing there.
func sessionDead(playbackErr, timelineErr error) bool {
	return playbackErr != nil || timelineErr != nil
}

// coverRechecks is when the cover is read again after a track change. Apps
// often publish the new picture a moment after the new title, without a
// further event the two could be told apart by.
var coverRechecks = []time.Duration{time.Second, 3 * time.Second}

// coverEventWindow is how long after a track change a media event makes the
// cover be read again, and coverRereadGap the least time between two such
// reads.
const (
	coverEventWindow = 10 * time.Second
	coverRereadGap   = time.Second
)

// coverTimeout bounds each wait of a cover read. Commands queue behind a read,
// so all of them together stay well below the time a command is given.
const coverTimeout = 300 * time.Millisecond

// maxCoverBytes bounds the picture a media app may hand over.
const maxCoverBytes = 4 << 20

// trackKey names a track for the cover reader: the cover is read when it
// changes.
func trackKey(s snapshot) string {
	return s.source + "\x00" + s.title + "\x00" + s.artist + "\x00" + s.album
}

// coverState is the cover last read and the track it was read for. gen grows
// each time the picture's bytes change, so a consumer can tell a new picture
// from a repeat without comparing them.
type coverState struct {
	key  string
	data []byte
	gen  uint64
}

// apply records the result of reading the cover for the track named key. A
// failed read (ok false) keeps the picture when the track is the same and
// drops it when the track changed, so a cover is never carried over to a track
// it was not read for.
func (c *coverState) apply(key string, data []byte, ok bool) {
	if !ok {
		if key == c.key {
			return
		}
		data = nil
	}
	c.key = key
	if !bytes.Equal(c.data, data) {
		c.data = data
		c.gen++
	}
}
