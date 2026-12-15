package spotifyapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
	"github.com/wowify/wowify/companion/internal/spicetify"
)

// maxLibraryRows is how many rows the Source keeps of the library.
const maxLibraryRows = 300

// recentURI is the address of the Recent row: the songs played last. It stands
// for no Spotify page; the feed answers for it itself.
const recentURI = "spotify:collection:recently-played"

// maxKnownImages bounds the address-to-picture memory of a search.
const maxKnownImages = 200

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

// coverKey is the identity of a picture: the first 12 hex digits of the
// SHA-256 of its address.
func coverKey(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return hex.EncodeToString(sum[:6])
}

func firstArtist(as []Artist) string {
	if len(as) == 0 {
		return ""
	}
	return as[0].Name
}

// libraryRows reads the playlists and the saved albums and returns the rows
// the game browses, with the address of each row's picture.
func (f *Feed) libraryRows() ([]spicetify.Row, map[string]string, error) {
	rows := make([]spicetify.Row, 0, 64)
	imgs := map[string]string{}
	add := func(r spicetify.Row, pic string) {
		if pic != "" {
			r.Art, r.CoverKey = true, coverKey(pic)
			imgs[r.URI] = pic
		}
		rows = append(rows, r)
	}
	// Like the extension's list, this one opens with what was played last.
	recent, recentPic, err := f.recentRow()
	if err != nil {
		return nil, nil, err
	}
	if recent.URI != "" {
		add(recent, recentPic)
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
			add(spicetify.Row{Kind: protocol.RowPlaylist, Name: p.Name, Count: p.TrackCount, URI: p.URI}, pickImage(p.Images, 64))
		}
		if !pg.HasMore || len(pg.Items) == 0 {
			break
		}
		off += len(pg.Items)
	}
	var albums []Album
	for off := 0; len(rows)+len(albums) < maxLibraryRows; {
		pg, err := f.o.Client.Albums(f.ctx, off)
		if err != nil {
			return nil, nil, err
		}
		albums = append(albums, pg.Items...)
		if !pg.HasMore || len(pg.Items) == 0 {
			break
		}
		off += len(pg.Items)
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
		add(spicetify.Row{Kind: protocol.RowAlbum, Name: a.Name, Sub: firstArtist(a.Artists), URI: a.URI}, pickImage(a.Images, 64))
	}
	return rows[:min(len(rows), maxLibraryRows)], imgs, nil
}

// readLibrary reads the library and pushes it.
func (f *Feed) readLibrary(now time.Time) {
	rows, imgs, err := f.libraryRows()
	if err != nil {
		f.markFatal(err)
		f.mu.Lock()
		f.libDue = now.Add(libraryRetry)
		f.mu.Unlock()
		return
	}
	f.lib, f.hasLib = rows, true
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
	add := func(row spicetify.Row, pic string) {
		if pic != "" && len(imgs) < maxKnownImages {
			row.Art, row.CoverKey = true, coverKey(pic)
			imgs[row.URI] = pic
		}
		rows = append(rows, row)
	}
	for _, t := range r.Tracks {
		add(spicetify.Row{Kind: protocol.RowSong, Name: t.Name, Sub: firstArtist(t.Artists), URI: t.URI}, pickImage(t.Album.Images, 64))
	}
	for _, a := range r.Artists {
		add(spicetify.Row{Kind: protocol.RowArtist, Name: a.Name, URI: a.URI}, pickImage(a.Images, 64))
	}
	for _, a := range r.Albums {
		add(spicetify.Row{Kind: protocol.RowAlbum, Name: a.Name, Sub: firstArtist(a.Artists), URI: a.URI}, pickImage(a.Images, 64))
	}
	for _, p := range r.Playlists {
		add(spicetify.Row{Kind: protocol.RowPlaylist, Name: p.Name, Count: p.TrackCount, URI: p.URI}, pickImage(p.Images, 64))
	}
	f.mu.Lock()
	f.findImages = imgs
	f.mu.Unlock()
	return rows
}

// albumRows maps an artist's albums to the rows the game shows and remembers
// their pictures, as searchRows does for a search.
func (f *Feed) albumRows(albums []Album) []spicetify.Row {
	imgs := map[string]string{}
	rows := make([]spicetify.Row, 0, len(albums))
	for _, a := range albums {
		row := spicetify.Row{Kind: protocol.RowAlbum, Name: a.Name, Sub: firstArtist(a.Artists), URI: a.URI}
		if pic := pickImage(a.Images, 64); pic != "" && len(imgs) < maxKnownImages {
			row.Art, row.CoverKey = true, coverKey(pic)
			imgs[row.URI] = pic
		}
		rows = append(rows, row)
	}
	f.mu.Lock()
	f.findImages = imgs
	f.mu.Unlock()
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

// recentRow is the Recent row, with the picture of the song played last. Its
// URI is empty when nothing was played, and also when Spotify refuses the
// list, as it does for a sign-in made before the permission was asked for:
// the rest of the library is still offered then.
func (f *Feed) recentRow() (spicetify.Row, string, error) {
	tracks, err := f.o.Client.RecentlyPlayed(f.ctx)
	if err != nil {
		if f.ctx.Err() != nil || errors.Is(err, ErrRateLimited) || errors.Is(err, ErrSignInNeeded) || errors.Is(err, ErrPremium) {
			return spicetify.Row{}, "", err
		}
		return spicetify.Row{}, "", nil
	}
	if len(tracks) == 0 {
		return spicetify.Row{}, "", nil
	}
	return spicetify.Row{Kind: protocol.RowRecent, Name: "Recently played", Count: len(tracks), URI: recentURI},
		pickImage(tracks[0].Album.Images, 64), nil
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
