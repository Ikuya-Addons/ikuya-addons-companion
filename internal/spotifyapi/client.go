package spotifyapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

var (
	// ErrRateLimited means Spotify asked for a pause and it has not passed yet;
	// no request is made until it has. Blocked says until when.
	ErrRateLimited = errors.New("Spotify asked for a pause")
	// ErrNoDevice means no Spotify player is available to take the command.
	ErrNoDevice = errors.New("no Spotify player is active")
	// ErrPremium means the command needs a Spotify Premium account.
	ErrPremium = errors.New("Spotify Premium is needed for this")
)

const (
	maxJSONResponse  = 2 << 20
	maxImageResponse = 2 << 20
	// pageSize is the number of rows asked for in one list call.
	pageSize = 50
	// albumPageSize is smaller: a saved album comes with its whole track list.
	albumPageSize = 20
	// searchLimit is the most the search call accepts.
	searchLimit = 10
	// defaultPause is used when Spotify's 429 carries no usable Retry-After.
	defaultPause = 30 * time.Second
	// maxPause bounds a pause Spotify asks for.
	maxPause = 24 * time.Hour
)

// Client calls the Spotify Web API. It is safe for concurrent use.
type Client struct {
	ep  Endpoints
	ts  *TokenSource
	now func() time.Time

	api *http.Client // carries the bearer token; talks to ep.API only
	img *http.Client // never carries Authorization

	// imageOK decides whether an image address may be fetched. Tests replace
	// it to allow their own server.
	imageOK func(string) bool

	mu      sync.Mutex
	blocked time.Time
}

func noRedirect(*http.Request, []*http.Request) error {
	return errors.New("refusing to follow a redirect")
}

// NewClient returns a client that takes its tokens from ts. now may be nil.
func NewClient(ep Endpoints, ts *TokenSource, now func() time.Time) *Client {
	if now == nil {
		now = time.Now
	}
	return &Client{
		ep:      ep,
		ts:      ts,
		now:     now,
		api:     &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirect},
		img:     &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect},
		imageOK: AllowedImageURL,
	}
}

// AllowedImageURL reports whether raw is an address cover pictures may be
// fetched from: HTTPS, on i.scdn.co, mosaic.scdn.co or image-cdn-XX.spotifycdn.com
// with XX two lowercase letters.
func AllowedImageURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	h := u.Hostname()
	switch h {
	case "i.scdn.co", "mosaic.scdn.co":
		return true
	}
	const pre, suf = "image-cdn-", ".spotifycdn.com"
	if len(h) != len(pre)+2+len(suf) || !strings.HasPrefix(h, pre) || !strings.HasSuffix(h, suf) {
		return false
	}
	mid := h[len(pre) : len(pre)+2]
	return mid[0] >= 'a' && mid[0] <= 'z' && mid[1] >= 'a' && mid[1] <= 'z'
}

// Blocked returns the time until which Spotify has asked for a pause, or the
// zero time when calls may go out.
func (c *Client) Blocked() (until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now().Before(c.blocked) {
		return c.blocked
	}
	return time.Time{}
}

func dropURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

type apiError struct {
	Error struct {
		Reason string `json:"reason"`
	} `json:"error"`
}

// do sends one call and decodes a JSON answer into out when out is not nil.
// It returns the status of the answer. what names the call for error text.
func (c *Client) do(ctx context.Context, what, method, path string, q url.Values, body []byte, out any) (int, error) {
	if !c.Blocked().IsZero() {
		return 0, ErrRateLimited
	}
	target := c.ep.API + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	for attempt := 0; ; attempt++ {
		tok, err := c.ts.Token(ctx)
		if err != nil {
			return 0, err
		}
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, rd)
		if err != nil {
			return 0, fmt.Errorf("%s: building the request failed", what)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.api.Do(req)
		if err != nil {
			return 0, fmt.Errorf("%s: contacting Spotify: %w", what, dropURL(err))
		}
		data, rerr := readCapped(resp.Body, maxJSONResponse)
		_ = resp.Body.Close()

		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			if attempt == 0 {
				c.ts.Invalidate()
				continue
			}
			return resp.StatusCode, fmt.Errorf("%s: Spotify did not accept the login (HTTP 401)", what)
		case resp.StatusCode == http.StatusTooManyRequests:
			c.pause(resp.Header.Get("Retry-After"))
			return resp.StatusCode, ErrRateLimited
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if out == nil {
				return resp.StatusCode, nil // a command succeeded whatever came back
			}
			if rerr != nil {
				return resp.StatusCode, fmt.Errorf("%s: %w", what, rerr)
			}
			if resp.StatusCode == http.StatusNoContent || len(bytes.TrimSpace(data)) == 0 {
				return resp.StatusCode, nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return resp.StatusCode, fmt.Errorf("%s: Spotify's answer could not be read", what)
			}
			return resp.StatusCode, nil
		}
		var ae apiError
		if rerr == nil {
			_ = json.Unmarshal(data, &ae)
		}
		switch ae.Error.Reason {
		case "NO_ACTIVE_DEVICE":
			return resp.StatusCode, ErrNoDevice
		case "PREMIUM_REQUIRED":
			return resp.StatusCode, ErrPremium
		}
		return resp.StatusCode, &statusError{what: what, code: resp.StatusCode}
	}
}

// statusError is a call Spotify answered with an error status of no other
// meaning to the client.
type statusError struct {
	what string
	code int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s: Spotify answered HTTP %d", e.what, e.code)
}

// isForbidden reports whether err is Spotify refusing the call (HTTP 403).
func isForbidden(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusForbidden
}

func readCapped(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("reading Spotify's answer: %w", err)
	}
	if len(b) > limit {
		return nil, errors.New("Spotify's answer is larger than expected")
	}
	return b, nil
}

// pause records a 429's Retry-After (whole seconds).
func (c *Client) pause(retryAfter string) {
	d := defaultPause
	if n, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && n >= 0 {
		// Capped as a count first: a huge count would overflow a Duration.
		d = time.Duration(min(n, int(maxPause/time.Second))) * time.Second
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if until := c.now().Add(d); until.After(c.blocked) {
		c.blocked = until
	}
}

// Image fetches a cover picture. The address must be on the image allow-list;
// no credential is sent and no redirect is followed.
func (c *Client) Image(ctx context.Context, rawURL string) ([]byte, error) {
	if !c.imageOK(rawURL) {
		return nil, errors.New("fetching a cover: the address is not an allowed image host")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("fetching a cover: building the request failed")
	}
	resp, err := c.img.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching a cover: %w", dropURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching a cover: the image host answered HTTP %d", resp.StatusCode)
	}
	b, err := readCapped(resp.Body, maxImageResponse)
	if err != nil {
		return nil, fmt.Errorf("fetching a cover: %w", err)
	}
	return b, nil
}

// --- validation -------------------------------------------------------------

func validID(s string) bool { return protocol.ValidTrackID(s) } // 22 letters or digits

func validDeviceID(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validURI(kinds []string, s string) bool {
	for _, k := range kinds {
		if id, ok := strings.CutPrefix(s, "spotify:"+k+":"); ok && validID(id) {
			return true
		}
	}
	return false
}

func clampOffset(n int) int { return max(n, 0) }

func deviceQuery(deviceID string) (url.Values, error) {
	if !validDeviceID(deviceID) {
		return nil, errors.New("the device id is not valid")
	}
	q := url.Values{}
	if deviceID != "" {
		q.Set("device_id", deviceID)
	}
	return q, nil
}

func pageQuery(offset int) url.Values {
	return url.Values{
		"limit":  {strconv.Itoa(pageSize)},
		"offset": {strconv.Itoa(clampOffset(offset))},
	}
}

// --- reads ------------------------------------------------------------------

// Me reads the signed-in account.
func (c *Client) Me(ctx context.Context) (Profile, error) {
	var p Profile
	_, err := c.do(ctx, "reading the account", http.MethodGet, "/me", nil, nil, &p)
	return p, err
}

// Playback reads the player's state. It returns nil when nothing is playing
// (Spotify answers 204).
func (c *Client) Playback(ctx context.Context) (*Playback, error) {
	var p Playback
	status, err := c.do(ctx, "reading the playback state", http.MethodGet, "/me/player", nil, nil, &p)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent || (p.Item == nil && p.Device.ID == "") {
		return nil, nil // nothing is playing anywhere
	}
	return &p, nil
}

// Queue reads what plays now and what is queued.
func (c *Client) Queue(ctx context.Context) (Queue, error) {
	var q Queue
	_, err := c.do(ctx, "reading the queue", http.MethodGet, "/me/player/queue", nil, nil, &q)
	return q, err
}

// Devices lists the player's Spotify Connect devices.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var r struct {
		Devices []Device `json:"devices"`
	}
	if _, err := c.do(ctx, "listing the devices", http.MethodGet, "/me/player/devices", nil, nil, &r); err != nil {
		return nil, err
	}
	return r.Devices, nil
}

type rawPaging struct {
	Total int             `json:"total"`
	Next  *string         `json:"next"`
	Items json.RawMessage `json:"items"`
}

func (p rawPaging) more() bool { return p.Next != nil && *p.Next != "" }

type rawPlaylist struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	URI    string  `json:"uri"`
	Images []Image `json:"images"`
	Items  struct {
		Total int `json:"total"`
	} `json:"items"` // the track count is items.total, not tracks.total
}

func (r *rawPlaylist) playlist() Playlist {
	return Playlist{ID: r.ID, Name: r.Name, URI: r.URI, TrackCount: r.Items.Total, Images: r.Images}
}

// decodePlaylists reads playlist entries, skipping null ones.
func decodePlaylists(raw json.RawMessage) ([]Playlist, int, error) {
	var rows []*rawPlaylist
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, 0, err
	}
	out := make([]Playlist, 0, len(rows))
	for _, r := range rows {
		if r != nil {
			out = append(out, r.playlist())
		}
	}
	return out, len(rows), nil
}

// Playlists lists the player's playlists, one page from offset.
func (c *Client) Playlists(ctx context.Context, offset int) (Page[Playlist], error) {
	var pg rawPaging
	if _, err := c.do(ctx, "listing the playlists", http.MethodGet, "/me/playlists", pageQuery(offset), nil, &pg); err != nil {
		return Page[Playlist]{}, err
	}
	items, n, err := decodePlaylists(pg.Items)
	if err != nil {
		return Page[Playlist]{}, errors.New("listing the playlists: Spotify's answer could not be read")
	}
	return Page[Playlist]{Items: items, Total: pg.Total, HasMore: pg.more(), Rows: n}, nil
}

// PlaylistItems lists the tracks of a playlist, one page from offset. Rows
// without a track are skipped.
func (c *Client) PlaylistItems(ctx context.Context, id string, offset int) (Page[Track], error) {
	if !validID(id) {
		return Page[Track]{}, errors.New("the playlist id is not valid")
	}
	var pg rawPaging
	if _, err := c.do(ctx, "listing a playlist", http.MethodGet, "/playlists/"+id+"/items", pageQuery(offset), nil, &pg); err != nil {
		return Page[Track]{}, err
	}
	var rows []struct {
		Item *Track `json:"item"` // a playlist row's track is under item
	}
	if err := json.Unmarshal(pg.Items, &rows); err != nil {
		return Page[Track]{}, errors.New("listing a playlist: Spotify's answer could not be read")
	}
	items := make([]Track, 0, len(rows))
	for _, r := range rows {
		if r.Item != nil {
			items = append(items, *r.Item)
		} else {
			items = append(items, Track{Placeholder: true}) // keeps the positions Spotify counts
		}
	}
	return Page[Track]{Items: items, Total: pg.Total, HasMore: pg.more()}, nil
}

// SavedTracks lists the player's saved (liked) tracks, newest first, one page
// from offset. A row without a track stays as a placeholder so positions hold.
func (c *Client) SavedTracks(ctx context.Context, offset int) (Page[Track], error) {
	var pg rawPaging
	if _, err := c.do(ctx, "listing the saved tracks", http.MethodGet, "/me/tracks", pageQuery(offset), nil, &pg); err != nil {
		return Page[Track]{}, err
	}
	var rows []struct {
		Track *Track `json:"track"`
	}
	if err := json.Unmarshal(pg.Items, &rows); err != nil {
		return Page[Track]{}, errors.New("listing the saved tracks: Spotify's answer could not be read")
	}
	items := make([]Track, 0, len(rows))
	for _, r := range rows {
		if r.Track != nil {
			items = append(items, *r.Track)
		} else {
			items = append(items, Track{Placeholder: true})
		}
	}
	return Page[Track]{Items: items, Total: pg.Total, HasMore: pg.more()}, nil
}

// Albums lists the player's saved albums, one page from offset.
func (c *Client) Albums(ctx context.Context, offset int) (Page[Album], error) {
	var pg rawPaging
	// With a market named, Spotify leaves the long country lists out of every
	// album and track, which is most of the answer's size.
	q := url.Values{
		"limit":  {strconv.Itoa(albumPageSize)},
		"offset": {strconv.Itoa(clampOffset(offset))},
		"market": {"from_token"},
	}
	if _, err := c.do(ctx, "listing the albums", http.MethodGet, "/me/albums", q, nil, &pg); err != nil {
		return Page[Album]{}, err
	}
	var rows []struct {
		Album *Album `json:"album"`
	}
	if err := json.Unmarshal(pg.Items, &rows); err != nil {
		return Page[Album]{}, errors.New("listing the albums: Spotify's answer could not be read")
	}
	items := make([]Album, 0, len(rows))
	for _, r := range rows {
		if r.Album != nil {
			items = append(items, *r.Album)
		}
	}
	return Page[Album]{Items: items, Total: pg.Total, HasMore: pg.more(), Rows: len(rows)}, nil
}

// AlbumTracks lists the tracks of an album, one page from offset. The tracks
// carry no album or images.
func (c *Client) AlbumTracks(ctx context.Context, id string, offset int) (Page[Track], error) {
	if !validID(id) {
		return Page[Track]{}, errors.New("the album id is not valid")
	}
	var pg rawPaging
	if _, err := c.do(ctx, "listing an album", http.MethodGet, "/albums/"+id+"/tracks", pageQuery(offset), nil, &pg); err != nil {
		return Page[Track]{}, err
	}
	var items []Track
	if err := json.Unmarshal(pg.Items, &items); err != nil {
		return Page[Track]{}, errors.New("listing an album: Spotify's answer could not be read")
	}
	return Page[Track]{Items: items, Total: pg.Total, HasMore: pg.more()}, nil
}

// recentLimit is the most the recently-played call accepts.
const recentLimit = 50

// RecentlyPlayed lists the tracks the player played last, the latest first. A
// track played more than once is listed once, where it was played last.
func (c *Client) RecentlyPlayed(ctx context.Context) ([]Track, error) {
	var r struct {
		Items []struct {
			Track *Track `json:"track"`
		} `json:"items"`
	}
	q := url.Values{"limit": {strconv.Itoa(recentLimit)}}
	if _, err := c.do(ctx, "reading the recently played songs", http.MethodGet, "/me/player/recently-played", q, nil, &r); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(r.Items))
	out := make([]Track, 0, len(r.Items))
	for _, it := range r.Items {
		t := it.Track
		if t == nil {
			continue
		}
		key := t.URI
		if key == "" {
			key = t.ID
		}
		if key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, *t)
	}
	return out, nil
}

// artistAlbumsLimit is how many albums one call for an artist's albums asks for.
const artistAlbumsLimit = 10

// The release groups an artist's albums can be asked by.
const (
	GroupAlbum       = "album"
	GroupSingle      = "single"
	GroupCompilation = "compilation"
	GroupAppearsOn   = "appears_on"
)

// ArtistAlbums lists an artist's releases of one group (a Group constant), one
// page of ten from offset.
func (c *Client) ArtistAlbums(ctx context.Context, artistID, group string, offset int) (Page[Album], error) {
	if !validID(artistID) {
		return Page[Album]{}, errors.New("the artist id is not valid")
	}
	switch group {
	case GroupAlbum, GroupSingle, GroupCompilation, GroupAppearsOn:
	default:
		return Page[Album]{}, errors.New("the release group is not valid")
	}
	q := url.Values{
		"include_groups": {group},
		"limit":          {strconv.Itoa(artistAlbumsLimit)},
		"offset":         {strconv.Itoa(clampOffset(offset))},
	}
	var pg rawPaging
	if _, err := c.do(ctx, "listing an artist's albums", http.MethodGet, "/artists/"+artistID+"/albums", q, nil, &pg); err != nil {
		return Page[Album]{}, err
	}
	var rows []*Album
	if len(pg.Items) > 0 {
		if err := json.Unmarshal(pg.Items, &rows); err != nil {
			return Page[Album]{}, errors.New("listing an artist's albums: Spotify's answer could not be read")
		}
	}
	items := make([]Album, 0, len(rows))
	for _, a := range rows {
		if a != nil {
			items = append(items, *a)
		}
	}
	return Page[Album]{Items: items, Total: pg.Total, HasMore: pg.more()}, nil
}

// Search looks up q. kinds are "track", "artist", "album" and "playlist". The call asks
// for ten results of each kind: Spotify refuses more.
func (c *Client) Search(ctx context.Context, q string, kinds []string, offset int) (SearchResults, error) {
	if strings.TrimSpace(q) == "" {
		return SearchResults{}, errors.New("searching: nothing to search for")
	}
	if len(kinds) == 0 {
		return SearchResults{}, errors.New("searching: no kind of result asked for")
	}
	for _, k := range kinds {
		if k != "track" && k != "artist" && k != "album" && k != "playlist" {
			return SearchResults{}, errors.New("searching: unknown kind of result")
		}
	}
	v := url.Values{
		"q":      {q},
		"type":   {strings.Join(kinds, ",")},
		"limit":  {strconv.Itoa(searchLimit)},
		"offset": {strconv.Itoa(clampOffset(offset))},
	}
	var r struct {
		Tracks *struct {
			Items []*Track `json:"items"`
		} `json:"tracks"`
		Artists *struct {
			Items []*ArtistHit `json:"items"`
		} `json:"artists"`
		Albums *struct {
			Items []*Album `json:"items"`
		} `json:"albums"`
		Playlists *struct {
			Items json.RawMessage `json:"items"`
		} `json:"playlists"`
	}
	if _, err := c.do(ctx, "searching", http.MethodGet, "/search", v, nil, &r); err != nil {
		return SearchResults{}, err
	}
	var out SearchResults
	if r.Tracks != nil {
		for _, t := range r.Tracks.Items {
			if t != nil {
				out.Tracks = append(out.Tracks, *t)
			}
		}
	}
	if r.Artists != nil {
		for _, a := range r.Artists.Items {
			if a != nil {
				out.Artists = append(out.Artists, *a)
			}
		}
	}
	if r.Albums != nil {
		for _, a := range r.Albums.Items {
			if a != nil {
				out.Albums = append(out.Albums, *a)
			}
		}
	}
	if r.Playlists != nil && len(r.Playlists.Items) > 0 {
		pls, _, err := decodePlaylists(r.Playlists.Items)
		if err != nil {
			return SearchResults{}, errors.New("searching: Spotify's answer could not be read")
		}
		out.Playlists = pls
	}
	return out, nil
}

// Saved reports whether a track is in the player's saved tracks.
func (c *Client) Saved(ctx context.Context, trackID string) (bool, error) {
	if !validID(trackID) {
		return false, errors.New("the track id is not valid")
	}
	var r []bool
	q := url.Values{"uris": {"spotify:track:" + trackID}}
	if _, err := c.do(ctx, "checking a saved track", http.MethodGet, "/me/library/contains", q, nil, &r); err != nil {
		return false, err
	}
	if len(r) != 1 {
		return false, errors.New("checking a saved track: Spotify's answer could not be read")
	}
	return r[0], nil
}

// --- commands ---------------------------------------------------------------

func (c *Client) command(ctx context.Context, what, method, path string, q url.Values, body []byte) error {
	_, err := c.do(ctx, what, method, path, q, body, nil)
	return err
}

// Play resumes playback, on deviceID when it is not empty.
func (c *Client) Play(ctx context.Context, deviceID string) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	return c.command(ctx, "resuming playback", http.MethodPut, "/me/player/play", q, nil)
}

// PlayTrack plays one track from positionMs.
func (c *Client) PlayTrack(ctx context.Context, deviceID, trackID string, positionMs int) error {
	if !validID(trackID) {
		return errors.New("the track id is not valid")
	}
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"uris":        []string{"spotify:track:" + trackID},
		"position_ms": max(positionMs, 0),
	})
	return c.command(ctx, "playing a track", http.MethodPut, "/me/player/play", q, body)
}

// maxPlayTracks is the most tracks one play call may carry.
const maxPlayTracks = 50

// PlayTracks plays a list of tracks, starting at the one numbered offset.
func (c *Client) PlayTracks(ctx context.Context, deviceID string, trackIDs []string, offset int) error {
	if len(trackIDs) == 0 || len(trackIDs) > maxPlayTracks {
		return errors.New("the list of tracks to play is empty or too long")
	}
	uris := make([]string, len(trackIDs))
	for i, id := range trackIDs {
		if !validID(id) {
			return errors.New("the track id is not valid")
		}
		uris[i] = "spotify:track:" + id
	}
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"uris":   uris,
		"offset": map[string]int{"position": min(clampOffset(offset), len(uris)-1)},
	})
	return c.command(ctx, "playing tracks", http.MethodPut, "/me/player/play", q, body)
}

// PlayContext plays a playlist or album, starting at the item numbered offset.
func (c *Client) PlayContext(ctx context.Context, deviceID, contextURI string, offset int) error {
	if !validURI([]string{"playlist", "album"}, contextURI) {
		return errors.New("the playlist or album address is not valid")
	}
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"context_uri": contextURI,
		"offset":      map[string]int{"position": clampOffset(offset)},
	})
	return c.command(ctx, "playing a playlist or album", http.MethodPut, "/me/player/play", q, body)
}

// Pause pauses playback.
func (c *Client) Pause(ctx context.Context, deviceID string) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	return c.command(ctx, "pausing", http.MethodPut, "/me/player/pause", q, nil)
}

// Next skips to the next track.
func (c *Client) Next(ctx context.Context, deviceID string) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	return c.command(ctx, "skipping forward", http.MethodPost, "/me/player/next", q, nil)
}

// Previous goes back to the previous track.
func (c *Client) Previous(ctx context.Context, deviceID string) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	return c.command(ctx, "skipping back", http.MethodPost, "/me/player/previous", q, nil)
}

// Seek moves to ms from the start of the track.
func (c *Client) Seek(ctx context.Context, deviceID string, ms int) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	q.Set("position_ms", strconv.Itoa(max(ms, 0)))
	return c.command(ctx, "seeking", http.MethodPut, "/me/player/seek", q, nil)
}

// Shuffle turns shuffle on or off.
func (c *Client) Shuffle(ctx context.Context, deviceID string, on bool) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	q.Set("state", strconv.FormatBool(on))
	return c.command(ctx, "setting shuffle", http.MethodPut, "/me/player/shuffle", q, nil)
}

// Repeat sets the repeat mode: 0 off, 1 context, 2 track.
func (c *Client) Repeat(ctx context.Context, deviceID string, mode byte) error {
	var s string
	switch mode {
	case 0:
		s = "off"
	case 1:
		s = "context"
	case 2:
		s = "track"
	default:
		return errors.New("the repeat mode is not valid")
	}
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	q.Set("state", s)
	return c.command(ctx, "setting repeat", http.MethodPut, "/me/player/repeat", q, nil)
}

// Volume sets the volume, 0 to 100; values outside that are clamped.
func (c *Client) Volume(ctx context.Context, deviceID string, percent int) error {
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	q.Set("volume_percent", strconv.Itoa(min(max(percent, 0), 100)))
	return c.command(ctx, "setting the volume", http.MethodPut, "/me/player/volume", q, nil)
}

// AddToQueue adds a track, given as spotify:track:ID, to the queue.
func (c *Client) AddToQueue(ctx context.Context, deviceID, trackURI string) error {
	if !validURI([]string{"track"}, trackURI) {
		return errors.New("the track address is not valid")
	}
	q, err := deviceQuery(deviceID)
	if err != nil {
		return err
	}
	q.Set("uri", trackURI)
	return c.command(ctx, "queueing a track", http.MethodPost, "/me/player/queue", q, nil)
}

// Save adds a track to the saved tracks, or removes it.
func (c *Client) Save(ctx context.Context, trackID string, on bool) error {
	if !validID(trackID) {
		return errors.New("the track id is not valid")
	}
	q := url.Values{"uris": {"spotify:track:" + trackID}}
	method := http.MethodPut
	if !on {
		method = http.MethodDelete
	}
	return c.command(ctx, "saving a track", method, "/me/library", q, nil)
}
