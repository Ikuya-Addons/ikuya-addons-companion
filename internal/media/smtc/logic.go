package smtc

import "time"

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
