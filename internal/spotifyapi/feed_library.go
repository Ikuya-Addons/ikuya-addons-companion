package spotifyapi

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

// maxLibraryRows is how many rows the Source keeps of the library.
const maxLibraryRows = 300

// recentURI is the address of the Recent row: the songs played last. It stands
// for no Spotify page; the feed answers for it itself.
const recentURI = "spotify:collection:recently-played"

// maxKnownImages bounds the address-to-picture memory of a search.
const maxKnownImages = 200

// maxKnownSongs bounds the song-to-album-picture memory: ten pages of songs.
const maxKnownSongs = 400

// pickImage chooses a picture: the smallest at least minWidth pixels wide when
// sizes are given, else the first. "" when there is none.
func pickImage(imgs []Image, minWidth int) string {
	first, best, bestW := "", "", 0
	for _, im := range imgs {
		if im.URL == "" {
			continue
		}
		if first == "" {
			first = im.URL
		}
		if im.Width >= minWidth && (best == "" || im.Width < bestW) {
			best, bestW = im.URL, im.Width
		}
	}
	if best != "" {
		return best
	}
	return first
}

func firstArtist(as []Artist) string {
	if len(as) == 0 {
		return ""
	}
	return as[0].Name
}

// libraryRows reads the playlists and the saved albums and returns the rows
// the game browses, with the address of each row's picture. When only the
// albums could not be read, the rows read so far come back with the error.
func (f *Feed) libraryRows() ([]spicetify.Row, map[string]string, error) {
	rows := make([]spicetify.Row, 0, 64)
	imgs := map[string]string{}
	add := func(r spicetify.Row, pic string) {
		if pic != "" {
			r.Art, r.CoverKey = true, art.CoverKey(pic)
			imgs[r.URI] = pic
		}
		rows = append(rows, r)
	}
	// Like the extension's list, this one opens with what was played last.
	recent, err := f.recentRow()
	if err != nil {
		return nil, nil, err
	}
	if recent.URI != "" {
		add(recent, "")
	}
	liked, err := f.likedRow()
	if err != nil {
		return nil, nil, err
	}
	if liked.URI != "" {
		rows = append(rows, liked)
	}
	for off := 0; len(rows) < maxLibraryRows; {
		pg, err := f.o.Client.Playlists(f.ctx, off)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range pg.Items {
			add(spicetify.Row{Kind: protocol.RowPlaylist, Name: p.Name, Count: p.TrackCount, URI: p.URI}, pickImage(p.Images, art.CellSize))
		}
		if !pg.HasMore || pg.Rows == 0 {
			break
		}
		off += pg.Rows
	}
	var albums []Album
	var albumsErr error
	for off := 0; len(rows)+len(albums) < maxLibraryRows; {
		pg, err := f.o.Client.Albums(f.ctx, off)
		if err != nil {
			albumsErr = err
			break
		}
		albums = append(albums, pg.Items...)
		if !pg.HasMore || pg.Rows == 0 {
			break
		}
		off += pg.Rows
	}
	// Albums keep an order of their own, by name and then address, so a row
	// does not move when something is played.
	sort.SliceStable(albums, func(i, j int) bool {
		a, b := strings.ToLower(albums[i].Name), strings.ToLower(albums[j].Name)
		if a != b {
			return a < b
		}
		return albums[i].URI < albums[j].URI
	})
	for _, a := range albums {
		add(spicetify.Row{Kind: protocol.RowAlbum, Name: a.Name, Sub: firstArtist(a.Artists), URI: a.URI}, pickImage(a.Images, art.CellSize))
	}
	return rows[:min(len(rows), maxLibraryRows)], imgs, albumsErr
}

// readLibrary reads the library and pushes it.
func (f *Feed) readLibrary(now time.Time) {
	rows, imgs, err := f.libraryRows()
	if err != nil {
		f.markFatal(err)
		if !f.libFailed && f.ctx.Err() == nil {
			f.libFailed = true
			f.logf("Spotify library not read: %v", err)
		}
		// A list already shown stays as it is. With none yet, the rows that were
		// read are shown, so one part failing does not hide the rest.
		if rows == nil || (f.hasLib && !f.libPartial) {
			f.mu.Lock()
			f.libDue = now.Add(libraryRetry)
			f.mu.Unlock()
			return
		}
	} else {
		f.libFailed = false
	}
	f.lib, f.hasLib, f.libPartial = rows, true, err != nil
	defer func() {
		if f.libPartial {
			f.mu.Lock()
			f.libDue = now.Add(libraryRetry)
			f.mu.Unlock()
		}
	}()
	f.mu.Lock()
	f.likedURI = ""
	for _, r := range rows {
		if r.Kind == protocol.RowLiked {
			f.likedURI = r.URI
		}
	}
	f.libImages = imgs
	f.libDue = now.Add(libraryInterval)
	f.mu.Unlock()
	if f.Healthy() {
		f.o.Source.PushLibrary(f, rows)
	}
}

// searchRows maps results to the rows the game shows and remembers their pictures.
func (f *Feed) searchRows(r SearchResults) []spicetify.Row {
	imgs := map[string]string{}
	var rows []spicetify.Row
	var order []string
	add := func(row spicetify.Row, pic string) {
		if _, dup := imgs[row.URI]; pic != "" && !dup && len(imgs) < maxKnownImages {
			row.Art, row.CoverKey = true, art.CoverKey(pic)
			imgs[row.URI] = pic
			order = append(order, row.URI)
		}
		rows = append(rows, row)
	}
	for _, t := range r.Tracks {
		add(spicetify.Row{Kind: protocol.RowSong, Name: t.Name, Sub: firstArtist(t.Artists), URI: t.URI}, pickImage(t.Album.Images, art.CellSize))
	}
	for _, a := range r.Artists {
		add(spicetify.Row{Kind: protocol.RowArtist, Name: a.Name, URI: a.URI}, pickImage(a.Images, art.CellSize))
	}
	for _, a := range r.Albums {
		add(spicetify.Row{Kind: protocol.RowAlbum, Name: a.Name, Sub: firstArtist(a.Artists), URI: a.URI}, pickImage(a.Images, art.CellSize))
	}
	for _, p := range r.Playlists {
		add(spicetify.Row{Kind: protocol.RowPlaylist, Name: p.Name, Count: p.TrackCount, URI: p.URI}, pickImage(p.Images, art.CellSize))
	}
	f.mu.Lock()
	f.findImages, f.findOrder = imgs, order
	f.mu.Unlock()
	return rows
}

// albumRows maps an artist's albums to the rows the game shows and adds their
// pictures to those of the search the artist came from, which stay known. Over
// maxKnownImages the oldest are forgotten.
func (f *Feed) albumRows(albums []Album, kind byte) []spicetify.Row {
	rows := make([]spicetify.Row, 0, len(albums))
	pics := make(map[string]string, len(albums))
	var order []string
	for _, a := range albums {
		row := spicetify.Row{Kind: kind, Name: a.Name, Sub: firstArtist(a.Artists), URI: a.URI}
		if pic := pickImage(a.Images, art.CellSize); pic != "" {
			row.Art, row.CoverKey = true, art.CoverKey(pic)
			if _, dup := pics[row.URI]; !dup {
				order = append(order, row.URI)
			}
			pics[row.URI] = pic
		}
		rows = append(rows, row)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findImages == nil {
		f.findImages = map[string]string{}
	}
	for _, uri := range order {
		if _, known := f.findImages[uri]; !known {
			f.findOrder = append(f.findOrder, uri)
		}
		f.findImages[uri] = pics[uri]
	}
	if over := len(f.findOrder) - maxKnownImages; over > 0 {
		for _, uri := range f.findOrder[:over] {
			delete(f.findImages, uri)
		}
		f.findOrder = f.findOrder[over:]
	}
	return rows
}

// imageOf is the picture address remembered for a row's address.
func (f *Feed) imageOf(uri string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u := f.libImages[uri]; u != "" {
		return u
	}
	return f.findImages[uri]
}

// songPic is a song's address and the address of its album's picture.
type songPic struct{ uri, pic string }

// rememberSongImages keeps the picture addresses of songs just listed, so that
// a later ask for a song's cover can be answered. At most maxKnownSongs are
// kept; a song met again counts as new, and the oldest are forgotten first.
func (f *Feed) rememberSongImages(pics []songPic) {
	if len(pics) == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.songImages == nil {
		f.songImages = make(map[string]string, len(pics))
	}
	for _, p := range pics {
		if _, known := f.songImages[p.uri]; known {
			f.songOrder = slices.DeleteFunc(f.songOrder, func(u string) bool { return u == p.uri })
		}
		f.songImages[p.uri] = p.pic
		f.songOrder = append(f.songOrder, p.uri)
		if over := len(f.songOrder) - maxKnownSongs; over > 0 {
			for _, u := range f.songOrder[:over] {
				delete(f.songImages, u)
			}
			f.songOrder = f.songOrder[over:]
		}
	}
}

// songImage is the album picture remembered for a song's address.
func (f *Feed) songImage(uri string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.songImages[uri]
}

// recentRow is the Recent row. It has no picture of its own, and its count is
// the number of songs read, which stays put once the history holds 50, so the
// row does not make the library look changed as the player listens. Its URI is
// empty when nothing was played, when the list has never been read, and when
// Spotify refuses it, as it does for a sign-in made before the permission was
// asked for: the rest of the library is still offered then. A read that fails
// for a passing reason keeps the row as it was.
func (f *Feed) recentRow() (spicetify.Row, error) {
	tracks, err := f.recentList(f.ctx)
	if err != nil {
		if f.ctx.Err() != nil || errors.Is(err, ErrRateLimited) || errors.Is(err, ErrSignInNeeded) || errors.Is(err, ErrPremium) {
			return spicetify.Row{}, err
		}
		return spicetify.Row{}, nil
	}
	if len(tracks) == 0 {
		return spicetify.Row{}, nil
	}
	return spicetify.Row{Kind: protocol.RowRecent, Name: "Recently played", Count: len(tracks), URI: recentURI}, nil
}

// recentList reads the recently played songs and keeps them. When the read
// fails for a passing reason (the network, a 5xx, a pause) the songs of the
// last good read are given instead; with none, or after Spotify refused the
// list (HTTP 403), the error is returned.
func (f *Feed) recentList(ctx context.Context) ([]Track, error) {
	tracks, err := f.o.Client.RecentlyPlayed(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case err == nil:
		f.recentTracks, f.hasRecent = tracks, true
		return tracks, nil
	case isForbidden(err):
		f.recentTracks, f.hasRecent = nil, false
	case f.hasRecent && !errors.Is(err, ErrSignInNeeded) && !errors.Is(err, ErrPremium) && ctx.Err() == nil:
		return f.recentTracks, nil
	}
	return nil, err
}

// likedRow is the Liked Songs row, in the extension's address form
// spotify:user:<id>:collection, with the count of saved songs. Its URI is empty
// when the account's id is not known.
func (f *Feed) likedRow() (spicetify.Row, error) {
	if f.profileID == "" {
		p, err := f.o.Client.Me(f.ctx)
		if err != nil {
			return spicetify.Row{}, err
		}
		f.profileID = p.ID
	}
	if !validUserID(f.profileID) {
		return spicetify.Row{}, nil
	}
	pg, err := f.o.Client.SavedTracks(f.ctx, 0)
	if err != nil {
		return spicetify.Row{}, err
	}
	return spicetify.Row{
		Kind: protocol.RowLiked, Name: "Liked Songs", Count: pg.Total,
		URI: "spotify:user:" + f.profileID + ":collection",
	}, nil
}

func validUserID(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}
