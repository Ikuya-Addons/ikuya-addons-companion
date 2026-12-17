package spotifyapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

var _ spicetify.Backend = (*Feed)(nil)

// defaultAsk bounds a request that came with no time limit.
const defaultAsk = 10 * time.Second

func unsupported(what string) error {
	return fmt.Errorf("%w: %s", media.ErrUnsupported, what)
}

// Ask answers one of the Source's requests with a call to the Web API. A
// refusal is in the reply; an error return means the feed could not try.
//
// The asks that act on playback return at once: what can be decided without
// the network (a bad argument, an unknown command, no sign-in, this PC not
// being the playing device) is the reply, and the call itself is sent by the
// feed's worker, in the order the commands were given. When it fails, the
// state is read again and the game is told to look. The asks that read (tracks,
// cover, search, artist) wait for the answer.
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
		r.Err = f.askLike(arg, timeout)
	case "queueEdit":
		r.Err = unsupported("the queue cannot be edited here")
	case "lyrics":
		r.Err = unsupported("Spotify gives no lyrics here")
	case "artist":
		r = f.askArtist(ctx, arg)
	default:
		r.Err = f.askPlayback(name, arg, timeout)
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

// controlCommands act on the player that is playing; in FollowPC they are
// sent only while this PC is that player.
var controlCommands = map[string]bool{
	"pause": true, "next": true, "prev": true, "seek": true, "shuffle": true, "repeat": true, "setVolume": true,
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
		return func(ctx context.Context, dev string) error { return c.Pause(ctx, dev) }, nil
	case "next":
		return func(ctx context.Context, dev string) error { return c.Next(ctx, dev) }, nil
	case "prev":
		return func(ctx context.Context, dev string) error { return c.Previous(ctx, dev) }, nil
	case "seek":
		ms, ok := intOf(arg)
		if !ok {
			return nil, badArg
		}
		return func(ctx context.Context, dev string) error { return c.Seek(ctx, dev, ms) }, nil
	case "shuffle":
		on, ok := arg.(bool)
		if !ok {
			return nil, badArg
		}
		return func(ctx context.Context, dev string) error { return c.Shuffle(ctx, dev, on) }, nil
	case "repeat":
		n, ok := intOf(arg)
		if !ok || n < 0 || n > 2 {
			return nil, badArg
		}
		return func(ctx context.Context, dev string) error { return c.Repeat(ctx, dev, byte(n)) }, nil
	case "setVolume":
		n, ok := intOf(argMap(arg)["level"])
		if !ok {
			return nil, badArg
		}
		return func(ctx context.Context, dev string) error { return c.Volume(ctx, dev, n) }, nil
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
		return func(ctx context.Context, dev string) error { return c.AddToQueue(ctx, dev, uri) }, nil
	case "playList":
		m := argMap(arg)
		uri := strOf(m, "uri")
		idx, _ := intOf(m["index"])
		if f.isLikedURI(uri) {
			expect, known := f.likedRowID(idx)
			if known && expect == "" {
				return nil, unsupported("this song cannot be played")
			}
			return func(ctx context.Context, dev string) error { return f.playLiked(ctx, dev, idx, expect) }, nil
		}
		if uri == recentURI {
			if tracks, ok := f.recentShownList(); ok {
				// The list the game was given, not a fresh one: a song that finished
				// since would shift the rows.
				ids, err := idsFrom(tracks, idx)
				if err != nil {
					return nil, err
				}
				return func(ctx context.Context, dev string) error { return c.PlayTracks(ctx, dev, ids, 0) }, nil
			}
			return func(ctx context.Context, dev string) error { return f.playRecentFresh(ctx, dev, idx) }, nil
		}
		return func(ctx context.Context, dev string) error { return c.PlayContext(ctx, dev, uri, idx) }, nil
	}
	return nil, unsupported("unknown command " + name)
}

// playLiked plays the liked songs from the chosen row to the end of the page
// read from there (at most 50 songs). expect is the track the game was shown at
// that row, "" when it was not shown one. The list may have moved since (a song
// was liked or unliked): the song is then looked for in the page read, and
// played alone when it is not there.
func (f *Feed) playLiked(ctx context.Context, dev string, idx int, expect string) error {
	pg, err := f.o.Client.SavedTracks(ctx, idx)
	if err != nil {
		return err
	}
	start := 0
	if expect != "" {
		start = slices.IndexFunc(pg.Items, func(t Track) bool { return trackIDOf(&t) == expect })
		if start < 0 {
			return f.o.Client.PlayTracks(ctx, dev, []string{expect}, 0)
		}
	}
	if len(pg.Items) == 0 || trackIDOf(&pg.Items[start]) == "" {
		return unsupported("this song cannot be played")
	}
	var ids []string
	for i := start; i < len(pg.Items); i++ {
		if id := trackIDOf(&pg.Items[i]); id != "" {
			ids = append(ids, id)
		}
	}
	return f.o.Client.PlayTracks(ctx, dev, ids[:min(len(ids), maxPlayTracks)], 0)
}

// idsFrom is the ids of the playable songs from row idx to the end of tracks (at
// most 50 songs), or the refusal when that row cannot be played.
func idsFrom(tracks []Track, idx int) ([]string, error) {
	if idx < 0 || idx >= len(tracks) || trackIDOf(&tracks[idx]) == "" {
		return nil, unsupported("this song cannot be played")
	}
	var ids []string
	for i := idx; i < len(tracks); i++ {
		if id := trackIDOf(&tracks[i]); id != "" {
			ids = append(ids, id)
		}
	}
	return ids[:min(len(ids), maxPlayTracks)], nil
}

// playRecentFresh plays the recently played songs from the chosen row when the
// game was never given the list: it reads the history.
func (f *Feed) playRecentFresh(ctx context.Context, dev string, idx int) error {
	tracks, err := f.recentList(ctx)
	if err != nil {
		return err
	}
	ids, err := idsFrom(tracks, idx)
	if err != nil {
		return err
	}
	return f.o.Client.PlayTracks(ctx, dev, ids, 0)
}

// recentShownList is the songs of the Recent page the game was given, or else
// those of the last good read of the history; false when there is neither.
func (f *Feed) recentShownList() ([]Track, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.hasShown:
		return f.recentShown, true
	case f.hasRecent:
		return f.recentTracks, true
	}
	return nil, false
}

// likedRowID is the id of the song the game was given at row idx of Liked
// Songs ("" for a row that cannot be played), and whether it was given that row.
func (f *Feed) likedRowID(idx int) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.likedSeen[idx]
	return id, ok
}

// noteLikedPage remembers the songs of a page of Liked Songs given to the game.
// What is kept is bounded: past maxSeenLiked rows only the newest page stays.
func (f *Feed) noteLikedPage(off int, rows []spicetify.TrackRow) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.likedSeen == nil || len(f.likedSeen)+len(rows) > maxSeenLiked {
		f.likedSeen = make(map[int]string, len(rows))
	}
	for i, r := range rows {
		f.likedSeen[off+i] = r.TrackID
	}
}

// maxSeenLiked bounds the Liked Songs rows remembered.
const maxSeenLiked = 400

// device names the device a playback command is for. In FollowPC the control
// commands go to this PC's device, known from the last state read, and are
// refused unless this PC is the playing device; the others go to this PC's
// device when it is among the player's devices and are refused when it is not.
func (f *Feed) device(ctx context.Context, name string) (string, error) {
	if f.o.Follow() != FollowPC {
		return "", nil
	}
	if controlCommands[name] {
		return f.pcControlDevice()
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

// pcControlDevice is this PC's device for a control command, known from the last
// state read; it is an error unless this PC is the playing device.
func (f *Feed) pcControlDevice() (string, error) {
	f.mu.Lock()
	here, id := f.onPC, f.pcID
	f.mu.Unlock()
	if !here || id == "" {
		return "", unsupported("Spotify on this PC is not the player that is playing")
	}
	return id, nil
}

// askPlayback checks a playback command and hands it to the worker.
func (f *Feed) askPlayback(name string, arg any, timeout time.Duration) error {
	call, err := f.playbackCall(name, arg)
	if err != nil {
		return err
	}
	if f.o.Follow() == FollowPC && controlCommands[name] {
		if _, err := f.pcControlDevice(); err != nil {
			return err
		}
	}
	return f.enqueue(name, timeout, func(ctx context.Context) error {
		dev, err := f.device(ctx, name)
		if err != nil {
			return err
		}
		return call(ctx, dev)
	})
}

// askLike checks a like and hands it to the worker; the song is the one playing
// now.
func (f *Feed) askLike(arg any, timeout time.Duration) error {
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
	return f.enqueue("like", timeout, func(ctx context.Context) error {
		if err := f.o.Client.Save(ctx, id, on); err != nil {
			return err
		}
		f.mu.Lock()
		f.likedGen++ // an answer to a question asked before this is out of date
		f.likedFor, f.liked, f.likedStale = id, on, true
		f.mu.Unlock()
		return nil
	})
}

// listID splits "spotify:playlist:ID" or "spotify:album:ID".
func listID(uri string) (kind, id string, ok bool) {
	parts := strings.Split(uri, ":")
	if len(parts) != 3 || parts[0] != "spotify" || (parts[1] != "playlist" && parts[1] != "album") {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// isLikedURI reports whether uri is the address of the Liked Songs row.
func (f *Feed) isLikedURI(uri string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.likedURI != "" && uri == f.likedURI
}

func (f *Feed) askTracks(ctx context.Context, arg any) spicetify.Reply {
	m := argMap(arg)
	uri := strOf(m, "uri")
	off, _ := intOf(m["offset"])
	var pg Page[Track]
	var err error
	if uri == recentURI {
		return f.askRecentTracks(ctx, off)
	}
	if f.isLikedURI(uri) {
		pg, err = f.o.Client.SavedTracks(ctx, off)
	} else {
		kind, id, ok := listID(uri)
		if !ok {
			return spicetify.Reply{Err: unsupported("this list cannot be read here")}
		}
		if kind == "playlist" {
			pg, err = f.o.Client.PlaylistItems(ctx, id, off)
		} else {
			pg, err = f.o.Client.AlbumTracks(ctx, id, off)
		}
	}
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	out := &spicetify.TrackPage{Total: pg.Total, Offset: off}
	var pics []songPic
	for i := range pg.Items[:min(len(pg.Items), protocol.MaxListRows)] {
		t := &pg.Items[i]
		row := songRow(t, &pics)
		if t.Placeholder {
			// A row Spotify counts but has no song for: shown, not playable.
			row.Title = "Unavailable"
		}
		out.Rows = append(out.Rows, row)
	}
	f.rememberSongImages(pics)
	if f.isLikedURI(uri) {
		f.noteLikedPage(off, out.Rows)
	}
	return spicetify.Reply{Tracks: out}
}

// songRow maps a track to the row the game lists. A song of the catalogue whose
// album has a picture gets its identity as CoverKey, and the picture's address
// is added to pics. An album's own track list carries no pictures, so its rows
// have none.
func songRow(t *Track, pics *[]songPic) spicetify.TrackRow {
	row := spicetify.TrackRow{Title: t.Name, Artist: firstArtist(t.Artists), DurationMs: int64(t.DurationMs), TrackID: trackIDOf(t)}
	if row.TrackID == "" {
		return row
	}
	if pic := pickImage(t.Album.Images, art.CellSize); pic != "" {
		// The identity comes from art, the same key the page modes make.
		row.CoverKey = art.CoverKey(pic)
		*pics = append(*pics, songPic{trackURIPrefix + row.TrackID, pic})
	}
	return row
}

// askRecentTracks answers for the Recent row: the list is one page, whose
// total is its length.
func (f *Feed) askRecentTracks(ctx context.Context, off int) spicetify.Reply {
	tracks, err := f.recentList(ctx)
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	f.mu.Lock()
	f.recentShown, f.hasShown = tracks, true
	f.mu.Unlock()
	off = min(max(off, 0), len(tracks))
	out := &spicetify.TrackPage{Total: len(tracks), Offset: off}
	var pics []songPic
	for i := range tracks[off:min(len(tracks), off+protocol.MaxListRows)] {
		out.Rows = append(out.Rows, songRow(&tracks[off+i], &pics))
	}
	f.rememberSongImages(pics)
	return spicetify.Reply{Tracks: out}
}

// artistGroups are the sections of an artist's page, in order: the release
// group asked of Spotify and the row kind its releases are shown under.
var artistGroups = []struct {
	group string
	kind  byte
}{
	{GroupAlbum, protocol.RowAlbum},
	{GroupSingle, protocol.RowSingle},
	{GroupCompilation, protocol.RowCompilation},
	{GroupAppearsOn, protocol.RowAppearsOn},
}

// askArtist answers the Source's "artist" ask with the artist's releases: one
// page of ten for each group, a release listed once. The artist's top songs
// and related artists are not offered: the service refuses those calls for an
// app of this kind. A group other than the albums that cannot be read is left
// out; the page is refused only when the albums are.
func (f *Feed) askArtist(ctx context.Context, arg any) spicetify.Reply {
	id, ok := strings.CutPrefix(strOf(argMap(arg), "uri"), "spotify:artist:")
	if !ok || !validID(id) {
		return spicetify.Reply{Err: errors.New("spotify: bad argument to artist")}
	}
	var rows []spicetify.Row
	seen := map[string]bool{}
	for _, g := range artistGroups {
		pg, err := f.o.Client.ArtistAlbums(ctx, id, g.group, 0)
		if err != nil {
			if g.group == GroupAlbum {
				return spicetify.Reply{Err: err}
			}
			continue
		}
		fresh := make([]Album, 0, len(pg.Items))
		for _, a := range pg.Items {
			if !seen[a.URI] {
				seen[a.URI] = true
				fresh = append(fresh, a)
			}
		}
		rows = append(rows, f.albumRows(fresh, g.kind)...)
	}
	if rows == nil {
		rows = []spicetify.Row{}
	}
	return spicetify.Reply{Rows: rows}
}

func (f *Feed) askCover(ctx context.Context, arg any) spicetify.Reply {
	uri := strOf(argMap(arg), "uri")
	pic := f.songImage(uri)
	if pic == "" {
		pic = f.imageOf(uri)
	}
	if pic == "" {
		if id, ok := strings.CutPrefix(uri, trackURIPrefix); ok && protocol.ValidTrackID(id) {
			// Every song the page named with an identity had a picture, so this
			// one was forgotten (the feed keeps the last few): the companion
			// reads its page again, which teaches it here again.
			return spicetify.Reply{Err: spicetify.ErrUnknownSong}
		}
		return spicetify.Reply{Err: errors.New("spotify: no picture is known for this row")}
	}
	b, err := f.o.Client.Image(ctx, pic)
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	return spicetify.Reply{Image: b}
}

// askSearch answers a search, also one asked with "suggest". It leaves
// Reply.Ordered false on purpose: the Web API has no best-match order, so the
// Source ranks the rows itself.
func (f *Feed) askSearch(ctx context.Context, arg any) spicetify.Reply {
	q := strings.TrimSpace(strOf(argMap(arg), "query"))
	res, err := f.o.Client.Search(ctx, q, []string{"track", "artist", "album", "playlist"}, 0)
	if err != nil {
		return spicetify.Reply{Err: err}
	}
	rows := f.searchRows(res)
	if rows == nil {
		rows = []spicetify.Row{}
	}
	return spicetify.Reply{Rows: rows}
}
