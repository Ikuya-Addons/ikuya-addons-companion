package spotifyapi

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

// readState reads the playback and pushes it.
func (f *Feed) readState(now time.Time) {
	// While the read runs a command or a nudge may ask for an earlier one; the
	// due time starts far off so that what they set can be told from it.
	f.mu.Lock()
	f.stateDue = now.Add(24 * time.Hour)
	f.confirms = slices.DeleteFunc(f.confirms, func(c time.Time) bool { return !c.After(now) })
	f.mu.Unlock()
	pb, err := f.o.Client.Playback(f.ctx)
	if err != nil {
		f.failedRead(err, now)
		return
	}
	f.notePlayer(pb)
	st, item := f.stateOf(pb)
	f.hasContent = item != nil
	f.track(item, st.CanLike)
	// Liked and the cover cost requests of their own; they do not count as
	// reads of the state.
	if item != nil && st.TrackID != "" {
		st.Liked = f.likedOf(st.TrackID, now, extrasInterval(st.Playing))
	}
	if f.ctx.Err() != nil || f.NeedsSignIn() {
		return
	}
	f.lastState, f.hasState = st, true
	if f.Healthy() {
		f.o.Source.PushState(f, st)
	}
	f.readOK(now)
	next := f.stateInterval(st.Playing)
	f.mu.Lock()
	if f.recheck {
		f.recheck = false
		if f.recheckKey == f.trackKey {
			next = min(next, nudgeRecheck)
		}
	}
	f.mu.Unlock()
	f.scheduleState(now, next)
}

// notePlayer remembers whether this PC is the playing device, and its id.
func (f *Feed) notePlayer(pb *Playback) {
	here := pb != nil && isThisPC(pb.Device, f.o.Hostname)
	f.mu.Lock()
	f.onPC, f.pcID = here, ""
	if here {
		f.pcID = pb.Device.ID
	}
	f.mu.Unlock()
}

// failedRead counts a failed state read and plans the retry.
func (f *Feed) failedRead(err error, now time.Time) {
	if f.ctx.Err() != nil {
		return
	}
	if f.markFatal(err) {
		f.applyFatal()
		return
	}
	if errors.Is(err, ErrRateLimited) {
		if until := f.o.Client.Blocked(); !until.IsZero() {
			f.blockCounted = until
			f.logf("Spotify asked for a pause; no requests until it passes")
		}
	}
	f.readFailed(now)
	f.scheduleState(now, f.retryDelay())
}

// stateOf turns a playback into what the Source is told. Nothing playing, or
// playing elsewhere in FollowPC, is a state without a track.
func (f *Feed) stateOf(pb *Playback) (spicetify.PlayState, *Track) {
	st := spicetify.PlayState{CanSearch: true, CanPlayTrack: true}
	if pb == nil || pb.Item == nil {
		return st, nil
	}
	if f.o.Follow() == FollowPC && !isThisPC(pb.Device, f.o.Hostname) {
		return st, nil
	}
	it := pb.Item
	st.Playing = pb.IsPlaying
	st.Title = it.Name
	st.Album = it.Album.Name
	if len(it.Artists) > 0 {
		st.Artist = it.Artists[0].Name
		names := make([]string, 0, len(it.Artists)-1)
		for _, a := range it.Artists[1:] {
			names = append(names, a.Name)
		}
		st.CoArtists = strings.Join(names, ", ")
	}
	st.DurationMs, st.PositionMs = int64(it.DurationMs), int64(pb.ProgressMs)
	st.Shuffle = pb.ShuffleState
	switch pb.RepeatState {
	case "context":
		st.Repeat = 1
	case "track":
		st.Repeat = 2
	}
	if pb.CurrentlyPlayingType == "track" {
		st.TrackID = trackIDOf(it)
	}
	st.CanSeek, st.CanShuffle, st.CanRepeat, st.CanQueue = true, true, true, true
	st.CanLike = st.TrackID != ""
	if pb.Device.SupportsVolume {
		st.CanVolume, st.HasVolume = true, true
		st.Volume = byte(min(max(pb.Device.VolumePercent, 0), protocol.MaxVolume))
	}
	return st, it
}

const trackURIPrefix = "spotify:track:"

// trackIDOf is the id of a track that is a song of Spotify's catalogue, "" for
// a local file, an episode or an advert.
func trackIDOf(t *Track) string {
	id, ok := strings.CutPrefix(t.URI, trackURIPrefix)
	if t.IsLocal || !ok || !protocol.ValidTrackID(id) {
		return ""
	}
	return id
}

// track keeps what the poller needs to know of the playing item and fetches
// the cover when the item changed.
func (f *Feed) track(it *Track, canLike bool) {
	key, id := "", ""
	if it != nil {
		key = it.URI
		if key == "" {
			key = it.Name
		}
		if canLike {
			id = trackIDOf(it)
		}
	}
	f.mu.Lock()
	if key != f.trackKey {
		f.likedGen++
	}
	f.trackKey, f.trackID = key, id
	changed := f.coverForKey != key
	f.mu.Unlock()
	if changed && f.o.Follow() == FollowAny {
		f.fetchCover(it, key)
	}
}

// fetchCover reads the picture of a newly playing item, once.
func (f *Feed) fetchCover(it *Track, key string) {
	var cover []byte
	if it != nil {
		if u := pickImage(it.Album.Images, 300); u != "" {
			if raw, err := f.o.Client.Image(f.ctx, u); err == nil {
				cover = art.Prepare(raw)
			} else {
				f.markFatal(err)
			}
		}
	}
	f.mu.Lock()
	f.cover, f.coverForKey = cover, key
	f.coverGen++
	f.mu.Unlock()
}

// likedOf says whether track id is saved, asking Spotify when the track is new,
// after a like command, and again when the last answer is older than every (the
// pace of the extras), so a like made in the Spotify app shows in the game.
func (f *Feed) likedOf(id string, now time.Time, every time.Duration) bool {
	f.mu.Lock()
	if f.likedFor == id && !f.likedStale && now.Sub(f.likedAt) < every {
		v := f.liked
		f.mu.Unlock()
		return v
	}
	gen := f.likedGen
	f.mu.Unlock()
	v, err := f.o.Client.Saved(f.ctx, id)
	if err != nil {
		f.markFatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil {
		return f.likedFor == id && f.liked
	}
	if gen != f.likedGen {
		// The answer predates a like command or a track change: not kept. A
		// like command has stored the new value; it is asked for again.
		return f.likedFor == id && f.liked
	}
	f.likedFor, f.liked, f.likedStale, f.likedAt = id, v, false, now
	return v
}

// readExtras reads the queue.
func (f *Feed) readExtras(now time.Time) {
	playing := f.hasState && f.lastState.Playing
	var rows []spicetify.QueueRow
	if f.hasContent {
		q, err := f.o.Client.Queue(f.ctx)
		if err != nil {
			f.markFatal(err)
			f.mu.Lock()
			f.extrasDue = now.Add(extrasInterval(playing))
			f.mu.Unlock()
			return
		}
		for _, t := range q.Queue {
			r := spicetify.QueueRow{Title: t.Name, DurationMs: int64(t.DurationMs), URI: t.URI}
			if len(t.Artists) > 0 {
				r.Artist = t.Artists[0].Name
			}
			rows = append(rows, r)
		}
	}
	f.lastQueue, f.hasQueue = rows, true
	if f.Healthy() {
		f.o.Source.PushQueue(f, rows)
	}
	f.mu.Lock()
	f.extrasDue = now.Add(extrasInterval(playing))
	f.mu.Unlock()
}

// afterCommand schedules two state reads for a command: one just after it,
// and one a second later, because Spotify can still show the old state at the
// first. Each command keeps both reads whatever other commands are pending.
func (f *Feed) afterCommand() {
	now := f.o.Now()
	f.mu.Lock()
	f.stateDue = minTime(f.stateDue, now.Add(afterCommand))
	f.confirms = append(f.confirms, now.Add(afterCommand), now.Add(confirmCommand))
	if n := len(f.confirms) - maxConfirms; n > 0 {
		f.confirms = f.confirms[n:]
	}
	f.mu.Unlock()
	f.poke()
}
