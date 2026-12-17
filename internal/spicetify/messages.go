package spicetify

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/wowify/wowify/companion/internal/protocol"
)

// protoVersion is the wire protocol number carried in hello and welcome.
const protoVersion = 1

const (
	// maxMs bounds every duration and position: nothing real is longer than a
	// day, and a bound keeps the extrapolation arithmetic far from overflow.
	maxMs = int64(24 * 60 * 60 * 1000)
	// maxQueueTracks is how many upcoming tracks are kept; the game shows
	// fewer (protocol.MaxQueueTracks).
	maxQueueTracks = 20
	// maxVersionBytes bounds the version strings shown in the window.
	maxVersionBytes = 64
	maxReasonBytes  = 120
)

var errBadMessage = errors.New("spicetify: malformed message")

// Messages the companion sends.
type welcomeMsg struct {
	Type  string `json:"type"`
	Proto int    `json:"proto"`
	Token string `json:"token,omitempty"`
}

type errorMsg struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

type cmdMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	Name string `json:"name"`
	Arg  any    `json:"arg,omitempty"`
}

// Messages the extension sends. Numbers are decoded as float64 and checked by
// hand: JSON has no NaN, but an exponent can still overflow, and a "number"
// the extension computed may be anything.
type helloMsg struct {
	Proto          *float64 `json:"proto"`
	Code           string   `json:"code"`
	Token          string   `json:"token"`
	ExtVersion     string   `json:"extVersion"`
	SpotifyVersion string   `json:"spotifyVersion"`
}

type stateMsg struct {
	Playing    bool     `json:"playing"`
	Title      string   `json:"title"`
	Artist     string   `json:"artist"`
	CoArtists  string   `json:"coArtists"`
	Album      string   `json:"album"`
	DurationMs *float64 `json:"durationMs"`
	PositionMs *float64 `json:"positionMs"`
	Shuffle    bool     `json:"shuffle"`
	Repeat     *float64 `json:"repeat"`
	Liked      bool     `json:"liked"`
	// Volume is Spotify's level, 0..100; absent from an older extension.
	Volume *float64 `json:"volume"`
	Track  string   `json:"track"`
	Can    struct {
		Seek    bool `json:"seek"`
		Like    bool `json:"like"`
		Shuffle bool `json:"shuffle"`
		Repeat  bool `json:"repeat"`
		Queue   bool `json:"queue"`
		// PlayTrack is absent from an extension that predates Listen Along.
		PlayTrack bool `json:"playTrack"`
		// Volume and QueueEdit are absent from an extension that predates them.
		Volume    bool `json:"volume"`
		QueueEdit bool `json:"queueEdit"`
		// Search is absent from an extension that predates searching.
		Search bool `json:"search"`
		// Lyrics is absent from an extension that predates lyrics.
		Lyrics bool `json:"lyrics"`
	} `json:"can"`
}

type queueMsg struct {
	Tracks []struct {
		Title      string   `json:"title"`
		Artist     string   `json:"artist"`
		DurationMs *float64 `json:"durationMs"`
		// URI is the song's Spotify address, absent from an older extension.
		URI string `json:"uri"`
	} `json:"tracks"`
}

type ackMsg struct {
	ID    *float64 `json:"id"`
	OK    bool     `json:"ok"`
	Error string   `json:"error"`
}

// hello is a validated hello message.
type hello struct {
	proto          int // 0 when missing or not a whole number
	code, token    string
	extVersion     string
	spotifyVersion string
}

// stateData is a validated state message.
type stateData struct {
	playing                      bool
	title, artist, album         string
	coArtists                    string // the other artists, "" when there are none
	durationMs, positionMs       int64
	shuffle                      bool
	repeat                       byte
	liked                        bool
	canSeek, canLike, canShuffle bool
	canRepeat, canQueue          bool
	canPlayTrack                 bool
	canVolume, canQueueEdit      bool
	canSearch, canLyrics         bool
	hasVolume                    bool   // the message carried a level
	volume                       byte   // Spotify's level, 0..100; 0 when not reported
	trackID                      string // the playing track's 22-character id, "" when it has none
}

const trackURIPrefix = "spotify:track:"

// trackIDOf returns the id in a "spotify:track:<id>" address, or "".
func trackIDOf(uri string) string {
	id, ok := strings.CutPrefix(uri, trackURIPrefix)
	if !ok || !protocol.ValidTrackID(id) {
		return ""
	}
	return id
}

// messageType returns the "type" of a JSON object message.
func messageType(text string) (string, error) {
	var k struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(text), &k); err != nil {
		return "", errBadMessage
	}
	return k.Type, nil
}

func parseHello(text string) (hello, error) {
	var m helloMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return hello{}, errBadMessage
	}
	h := hello{
		code:           clipText(cleanText(m.Code), 32),
		token:          clipText(cleanText(m.Token), 128),
		extVersion:     clipText(cleanText(m.ExtVersion), maxVersionBytes),
		spotifyVersion: clipText(cleanText(m.SpotifyVersion), maxVersionBytes),
	}
	if m.Proto != nil && isWhole(*m.Proto) {
		h.proto = int(*m.Proto)
	}
	return h, nil
}

func parseState(text string) (stateData, error) {
	var m stateMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return stateData{}, errBadMessage
	}
	d := stateData{
		playing:    m.Playing,
		title:      clipText(cleanText(m.Title), protocol.MaxTextBytes),
		artist:     clipText(cleanText(m.Artist), protocol.MaxTextBytes),
		album:      clipText(cleanText(m.Album), protocol.MaxTextBytes),
		coArtists:  clipText(cleanText(m.CoArtists), protocol.MaxCoArtistBytes),
		shuffle:    m.Shuffle,
		liked:      m.Liked,
		canSeek:    m.Can.Seek,
		canLike:    m.Can.Like,
		canShuffle: m.Can.Shuffle,
		canRepeat:  m.Can.Repeat,
		canQueue:   m.Can.Queue,

		canPlayTrack: m.Can.PlayTrack,
		trackID:      trackIDOf(m.Track),
		canVolume:    m.Can.Volume,
		canQueueEdit: m.Can.QueueEdit,
		canSearch:    m.Can.Search,
		canLyrics:    m.Can.Lyrics,
	}
	if m.Volume != nil && !math.IsNaN(*m.Volume) {
		d.hasVolume = true
		d.volume = byte(min(max(math.Round(*m.Volume), 0), protocol.MaxVolume))
	}
	var ok bool
	if d.durationMs, ok = optMs(m.DurationMs); !ok {
		return stateData{}, errBadMessage
	}
	if d.positionMs, ok = optMs(m.PositionMs); !ok {
		return stateData{}, errBadMessage
	}
	if m.Repeat != nil {
		switch *m.Repeat {
		case 1:
			d.repeat = 1
		case 2:
			d.repeat = 2
		}
	}
	return d, nil
}

// maxQueueURIBytes bounds a queue row's address; it is only ever echoed back
// to the extension to name the row.
const maxQueueURIBytes = 300

// queueURI returns u when it is a plausible Spotify address, else "".
func queueURI(u string) string {
	if len(u) > maxQueueURIBytes || !strings.HasPrefix(u, "spotify:") || !utf8.ValidString(u) {
		return ""
	}
	for _, r := range u {
		if r <= ' ' || r == 0x7f {
			return ""
		}
	}
	return u
}

// parseQueue returns the rows and, parallel to them, each row's address ("" when
// it sent none).
func parseQueue(text string) ([]protocol.QueueTrack, []string, error) {
	var m queueMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return nil, nil, errBadMessage
	}
	var out []protocol.QueueTrack
	var uris []string
	for _, t := range m.Tracks[:min(len(m.Tracks), maxQueueTracks)] {
		ms, ok := optMs(t.DurationMs)
		if !ok {
			return nil, nil, errBadMessage
		}
		uris = append(uris, queueURI(t.URI))
		out = append(out, protocol.QueueTrack{
			Title:      clipText(cleanText(t.Title), protocol.MaxTextBytes),
			Artist:     clipText(cleanText(t.Artist), protocol.MaxTextBytes),
			DurationMs: uint32(ms),
		})
	}
	return out, uris, nil
}

// parseAck returns the command id, whether it succeeded and why not.
func parseAck(text string) (id uint64, ok bool, reason string, err error) {
	var m ackMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.ID == nil || !isWhole(*m.ID) || *m.ID < 0 {
		return 0, false, "", errBadMessage
	}
	return uint64(*m.ID), m.OK, clipText(cleanText(m.Error), maxReasonBytes), nil
}

func isWhole(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && math.Abs(f) < 1<<31
}

// optMs turns an optional millisecond count into 0..maxMs. A missing value is
// 0; a number that is not finite makes the whole message unusable.
func optMs(f *float64) (int64, bool) {
	if f == nil {
		return 0, true
	}
	if math.IsNaN(*f) || math.IsInf(*f, 0) {
		return 0, false
	}
	switch {
	case *f <= 0:
		return 0, true
	case *f >= float64(maxMs):
		return maxMs, true
	}
	return int64(*f), true
}

// cleanText drops control characters (below 0x20 and 0x7F): text from the
// extension ends up on screen in game and in a log.
func cleanText(s string) string {
	if !strings.ContainsFunc(s, isControl) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return -1
		}
		return r
	}, s)
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// clipText cuts s to at most limit bytes on a UTF-8 boundary, ending in an
// ellipsis when it was cut, like the protocol's own clip.
func clipText(s string, limit int) string {
	const ellipsis = "…"
	if len(s) <= limit {
		return s
	}
	n := limit - len(ellipsis)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + ellipsis
}

// maxLibraryItems is how many library rows are kept.
const maxLibraryItems = 300

// libItem is one validated library row. uri never leaves the companion.
type libItem struct {
	kind      byte // protocol.Row*
	name, sub string
	count     uint16
	uri       string
	art       bool   // a cover can be fetched for it
	ck        string // the cover's identity, 12 lowercase hex digits; "" when not sent
}

type libraryMsg struct {
	Items *[]struct {
		Kind  string   `json:"kind"`
		Name  string   `json:"name"`
		Sub   string   `json:"sub"`
		Count *float64 `json:"count"`
		URI   string   `json:"uri"`
		Art   bool     `json:"art"`
		CK    string   `json:"ck"`
	} `json:"items"`
}

// parseLibrary validates a library message: known kinds, at most 300 items,
// valid UTF-8 and an address on every row. Anything else makes the whole
// message unusable.
func parseLibrary(text string) ([]libItem, error) {
	if !utf8.ValidString(text) {
		return nil, errBadMessage
	}
	var m libraryMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.Items == nil || len(*m.Items) > maxLibraryItems {
		return nil, errBadMessage
	}
	out := make([]libItem, 0, len(*m.Items))
	for _, it := range *m.Items {
		var kind byte
		switch it.Kind {
		case "recent":
			kind = protocol.RowRecent
		case "liked":
			kind = protocol.RowLiked
		case "playlist":
			kind = protocol.RowPlaylist
		case "album":
			kind = protocol.RowAlbum
		default:
			return nil, errBadMessage
		}
		n, ok := optMs(it.Count)
		if !ok {
			return nil, errBadMessage
		}
		item, ok := newLibItem(kind, it.Name, it.Sub, n, it.URI, it.Art, it.CK)
		if !ok {
			return nil, errBadMessage
		}
		out = append(out, item)
	}
	return out, nil
}

// newLibItem builds a library row from raw fields: the address must be
// present, bounded and a Spotify one; the texts are cleaned and clipped.
func newLibItem(kind byte, name, sub string, count int64, uri string, art bool, ck string) (libItem, bool) {
	if uri == "" || len(uri) > maxURIBytes || !strings.HasPrefix(uri, "spotify:") || !utf8.ValidString(uri) {
		return libItem{}, false
	}
	return libItem{
		kind:  kind,
		name:  cleanClip(name, protocol.ListNameBytes),
		sub:   cleanClip(sub, protocol.ListSubBytes),
		count: protocol.ClampU16(int(count)),
		uri:   uri,
		art:   art,
		ck:    coverKeyOf(art, ck),
	}, true
}

// coverKeyOf returns ck when it is a cover identity (12 lowercase hex digits)
// of a row with art, and "" otherwise.
func coverKeyOf(hasArt bool, ck string) string {
	if !hasArt || len(ck) != 12 {
		return ""
	}
	for i := range len(ck) {
		if c := ck[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return ck
}

// maxURIBytes bounds a Spotify address.
const maxURIBytes = 200

type tracksMsg struct {
	ID     *float64 `json:"id"`
	Total  *float64 `json:"total"`
	Tracks []struct {
		Title      string   `json:"title"`
		Artist     string   `json:"artist"`
		DurationMs *float64 `json:"durationMs"`
		URI        string   `json:"uri"`
		CK         string   `json:"ck"`
	} `json:"tracks"`
}

// tracksData is a validated page of songs from the extension. ids holds each
// row's track id, "" for a row with none (a local file, an episode), and cks
// the identity of its album picture, "" for a row with none.
type tracksData struct {
	total  int
	tracks []protocol.QueueTrack
	ids    []string
	cks    []string
}

// songCoverKey returns ck when it is a picture identity and the song has a
// track id to ask the picture by, and "" otherwise.
func songCoverKey(id, ck string) string {
	if id == "" {
		return ""
	}
	return coverKeyOf(true, ck)
}

// parseTracks returns the command id a tracks reply answers and its page.
func parseTracks(text string) (uint64, tracksData, error) {
	var m tracksMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.ID == nil || !isWhole(*m.ID) || *m.ID < 0 {
		return 0, tracksData{}, errBadMessage
	}
	total, ok := optMs(m.Total)
	if !ok {
		return 0, tracksData{}, errBadMessage
	}
	d := tracksData{total: int(total)}
	for _, t := range m.Tracks[:min(len(m.Tracks), protocol.MaxListRows)] {
		ms, ok := optMs(t.DurationMs)
		if !ok {
			return 0, tracksData{}, errBadMessage
		}
		d.tracks = append(d.tracks, protocol.QueueTrack{
			Title:      clipText(cleanText(t.Title), protocol.MaxTextBytes),
			Artist:     clipText(cleanText(t.Artist), protocol.MaxTextBytes),
			DurationMs: uint32(ms),
		})
		id := trackIDOf(t.URI)
		d.ids = append(d.ids, id)
		d.cks = append(d.cks, songCoverKey(id, t.CK))
	}
	return uint64(*m.ID), d, nil
}

// maxCoverBytes bounds a playlist picture from the extension once decoded; the
// base64 text is checked first, so an oversize one is never decoded. Its base64
// text plus the message around it stays under MaxMessage.
const maxCoverBytes = 40 << 10

type coverMsg struct {
	ID    *float64 `json:"id"`
	Image string   `json:"image"`
}

// parseCover returns the command id a cover reply answers and its image. An
// image that is too large or not base64 comes back as nil with no error, so
// the waiting command still ends at once; only a reply without a usable id is
// an error.
func parseCover(text string) (uint64, []byte, error) {
	var m coverMsg
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.ID == nil || !isWhole(*m.ID) || *m.ID < 0 {
		return 0, nil, errBadMessage
	}
	if len(m.Image) > base64.StdEncoding.EncodedLen(maxCoverBytes) {
		return uint64(*m.ID), nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(m.Image)
	if err != nil {
		return uint64(*m.ID), nil, nil
	}
	return uint64(*m.ID), raw, nil
}

// maxSearchItems is how many rows of a result set are kept: the extension sends
// at most 25 (an artist's page 20).
const maxSearchItems = 60

type searchMsg struct {
	ID    *float64 `json:"id"`
	Error string   `json:"error"`
	// Ordered: the rows are in Spotify's best-match order (optional, default false).
	Ordered bool `json:"ordered"`
	Items   []struct {
		Kind  string   `json:"kind"`
		Name  string   `json:"name"`
		Sub   string   `json:"sub"`
		Count *float64 `json:"count"`
		URI   string   `json:"uri"`
		Art   bool     `json:"art"`
		CK    string   `json:"ck"`
	} `json:"items"`
}

// searchURIKinds maps a result kind to the row kind and the address type it
// must have.
var searchURIKinds = map[string]struct {
	kind byte
	typ  string
}{
	"song":     {protocol.RowSong, "track"},
	"artist":   {protocol.RowArtist, "artist"},
	"album":    {protocol.RowAlbum, "album"},
	"playlist": {protocol.RowPlaylist, "playlist"},
	// An artist's page only: releases under headings of their own.
	"single":      {protocol.RowSingle, "album"},
	"compilation": {protocol.RowCompilation, "album"},
	"appears":     {protocol.RowAppearsOn, "album"},
}

// searchURI reports whether u is "spotify:<typ>:" and 22 ASCII letters or
// digits.
func searchURI(typ, u string) bool {
	id, ok := strings.CutPrefix(u, "spotify:"+typ+":")
	if !ok || len(id) != 22 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// newSearchItem builds a search result row from raw fields. A row without a
// name, or with an address that does not fit its kind (typ), is refused.
func newSearchItem(kind byte, typ, name, sub string, count int64, uri string, art bool, ck string) (libItem, bool) {
	name = cleanClip(name, protocol.ListNameBytes)
	if name == "" || !searchURI(typ, uri) {
		return libItem{}, false
	}
	return libItem{
		kind:  kind,
		name:  name,
		sub:   cleanClip(sub, protocol.ListSubBytes),
		count: protocol.ClampU16(int(count)),
		uri:   uri,
		art:   art,
		ck:    coverKeyOf(art, ck),
	}, true
}

// parseSearch returns the command id a search reply answers and either its
// rows or the reason the extension gave for having none. A row of an unknown
// kind, without a name, or with an address that does not fit its kind is
// skipped: rows are only ever addressed by their position in what is kept.
func parseSearch(text string) (id uint64, items []libItem, reason string, err error) {
	id, r, err := parseSearchMsg(text)
	return id, r.items, r.reason, err
}

// parsedSearch is a parsed reply of the extension to a search or artist command.
type parsedSearch struct {
	items  []libItem
	reason string
	// ordered says the rows are already in Spotify's own best-match order. A
	// reply that leaves it out (an older extension) is not.
	ordered bool
}

// parseSearchMsg is parseSearch with the whole reply.
func parseSearchMsg(text string) (id uint64, r parsedSearch, err error) {
	var m searchMsg
	if !utf8.ValidString(text) {
		return 0, parsedSearch{}, errBadMessage
	}
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.ID == nil || !isWhole(*m.ID) || *m.ID < 0 {
		return 0, parsedSearch{}, errBadMessage
	}
	id = uint64(*m.ID)
	if m.Error != "" {
		return id, parsedSearch{reason: clipText(cleanText(m.Error), maxReasonBytes)}, nil
	}
	items := []libItem{}
	for _, it := range m.Items[:min(len(m.Items), maxSearchItems)] {
		k, known := searchURIKinds[it.Kind]
		n, ok := optMs(it.Count)
		if !known || !ok {
			continue
		}
		if item, ok := newSearchItem(k.kind, k.typ, it.Name, it.Sub, n, it.URI, it.Art, it.CK); ok {
			items = append(items, item)
		}
	}
	return id, parsedSearch{items: items, ordered: m.Ordered}, nil
}
