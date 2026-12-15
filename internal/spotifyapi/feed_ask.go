package spotifyapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
	"github.com/wowify/wowify/companion/internal/spicetify"
)

var _ spicetify.Backend = (*Feed)(nil)

// defaultAsk bounds a request that came with no time limit.
const defaultAsk = 10 * time.Second

func unsupported(what string) error {
	return fmt.Errorf("%w: %s", media.ErrUnsupported, what)
}

// Ask answers one of the Source's requests with a call to the Web API. A
// refusal is in the reply; an error return means the feed could not try.
func (f *Feed) Ask(name string, arg any, timeout time.Duration) (spicetify.Reply, error) {
	if !f.o.Linked() {
		return spicetify.Reply{}, errNotLinked
	}
	if f.NeedsSignIn() {
		return spicetify.Reply{}, ErrSignInNeeded
	}
	if timeout <= 0 {
		timeout = defaultAsk
	}
	ctx, cancel := context.WithTimeout(f.ctx, timeout)
	defer cancel()
	var r spicetify.Reply
	switch name {
	case "tracks":
		r = f.askTracks(ctx, arg)
	case "cover":
		r = f.askCover(ctx, arg)
	case "search":
		r = f.askSearch(ctx, arg)
	case "like":
		r.Err = f.askLike(ctx, arg)
	case "queueEdit":
		r.Err = unsupported("the queue cannot be edited here")
	case "lyrics":
		r.Err = unsupported("Spotify gives no lyrics here")
	case "artist":
		r.Err = unsupported("artists cannot be browsed here")
	default:
		r.Err = f.askPlayback(ctx, name, arg)
	}
	if r.Err != nil {
		f.markFatal(r.Err)
	}
	return r, nil
}

func argMap(a any) map[string]any {
	m, _ := a.(map[string]any)
	return m
}

func intOf(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

func strOf(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// playbackCall turns a playback command into a call, given the device it is
// for ("" for whichever is active).
func (f *Feed) playbackCall(name string, arg any) (func(context.Context, string) error, error) {
	c := f.o.Client
	badArg := fmt.Errorf("spotify: bad argument to %s", name)
	switch name {
	case "play":
		return func(ctx context.Context, dev string) error { return c.Play(ctx, dev) }, nil
	case "pause":
		return func(ctx context.Context, _ string) error { return c.Pause(ctx) }, nil
	case "next":
		return func(ctx context.Context, _ string) error { return c.Next(ctx) }, nil
	case "prev":
		return func(ctx context.Context, _ string) error { return c.Previous(ctx) }, nil
	case "seek":
		ms, ok := intOf(arg)
		if !ok {
			return nil, badArg
		}
		return func(ctx context.Context, _ string) error { return c.Seek(ctx, ms) }, nil
	case "shuffle":
		on, ok := arg.(bool)
		if !ok {
			return nil, badArg
		}
		return func(ctx context.Context, _ string) error { return c.Shuffle(ctx, on) }, nil
	case "repeat":
		n, ok := intOf(arg)
		if !ok || n < 0 || n > 2 {
			return nil, badArg
		}
		return func(ctx context.Context, _ string) error { return c.Repeat(ctx, byte(n)) }, nil
	case "setVolume":
		n, ok := intOf(argMap(arg)["level"])
		if !ok {
			return nil, badArg
		}
		return func(ctx context.Context, _ string) error { return c.Volume(ctx, n) }, nil
	case "playTrack":
		m := argMap(arg)
		id, ok := strings.CutPrefix(strOf(m, "uri"), trackURIPrefix)
		if !ok {
			return nil, badArg
		}
		pos, _ := intOf(m["positionMs"])
		return func(ctx context.Context, dev string) error { return c.PlayTrack(ctx, dev, id, pos) }, nil
	case "queueTrack":
		uri := strOf(argMap(arg), "uri")
		return func(ctx context.Context, _ string) error { return c.AddToQueue(ctx, uri) }, nil
	case "playList":
		m := argMap(arg)
		uri := strOf(m, "uri")
		idx, _ := intOf(m["index"])
		return func(ctx context.Context, dev string) error { return c.PlayContext(ctx, dev, uri, idx) }, nil
	}
	return nil, unsupported("unknown command " + name)
}

// device names the device a playback command is for: this PC's in FollowPC,
// refusing when it is not among the player's devices.
func (f *Feed) device(ctx context.Context) (string, error) {
	if f.o.Follow() != FollowPC {
		return "", nil
	}
	devs, err := f.o.Client.Devices(ctx)
	if err != nil {
		return "", err
	}
	id, ok := pickDevice(devs, FollowPC, f.o.Hostname)
	if !ok {
		return "", unsupported("Spotify on this PC is not available")
	}
	return id, nil
}

func (f *Feed) askPlayback(ctx context.Context, name string, arg any) error {
	call, err := f.playbackCall(name, arg)
	if err != nil {
		return err
	}
	dev, err := f.device(ctx)
	if err != nil {
		return err
	}
	if err := call(ctx, dev); err != nil {
		return err
	}
	f.afterCommand()
	return nil
}

func (f *Feed) askLike(ctx context.Context, arg any) error {
	on, ok := arg.(bool)
	if !ok {
		return errors.New("spotify: bad argument to like")
	}
	f.mu.Lock()
	id := f.trackID
	f.mu.Unlock()
	if id == "" {
		return unsupported("this item cannot be liked")
	}
	if err := f.o.Client.Save(ctx, id, on); err != nil {
		return err
	}
	f.mu.Lock()
	f.likedStale = true
	f.mu.Unlock()
	f.afterCommand()
	return nil
}

// listID splits "spotify:playlist:ID" or "spotify:album:ID".
func listID(uri string) (kind, id string, ok bool) {
	parts := strings.Split(uri, ":")
	if len(parts) != 3 || parts[0] != "spotify" || (parts[1] != "playlist" && parts[1] != "album") {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func (f *Feed) askTracks(ctx context.Context, arg any) spicetify.Reply {
	m := argMap(arg)
	kind, id, ok := listID(strOf(m, "uri"))
	if !ok {
		return spicetify.Reply{Err: unsupported("this list cannot be read here")}
	}
	off, _ := intOf(m["offset"])
	var pg Page[Track]
	var err error
	if kind == "playlist" {
		pg, err = f.o.Client.PlaylistItems(ctx, id, off)
	} else {
		pg, err = f.o.Client.AlbumTracks(ctx, id, off)
	}
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	out := &spicetify.TrackPage{Total: pg.Total, Offset: off}
	for _, t := range pg.Items[:min(len(pg.Items), protocol.MaxListRows)] {
		out.Rows = append(out.Rows, spicetify.TrackRow{
			Title: t.Name, Artist: firstArtist(t.Artists), DurationMs: int64(t.DurationMs), TrackID: trackIDOf(&t),
		})
	}
	return spicetify.Reply{Tracks: out}
}

func (f *Feed) askCover(ctx context.Context, arg any) spicetify.Reply {
	pic := f.imageOf(strOf(argMap(arg), "uri"))
	if pic == "" {
		return spicetify.Reply{Err: errors.New("spotify: no picture is known for this row")}
	}
	b, err := f.o.Client.Image(ctx, pic)
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	return spicetify.Reply{Image: b}
}

func (f *Feed) askSearch(ctx context.Context, arg any) spicetify.Reply {
	q := strings.TrimSpace(strOf(argMap(arg), "query"))
	res, err := f.o.Client.Search(ctx, q, []string{"track", "album", "playlist"}, 0)
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	rows := f.searchRows(res)
	if rows == nil {
		rows = []spicetify.Row{}
	}
	return spicetify.Reply{Rows: rows}
}
