package spotifyapi

// The types below mirror only the fields of Spotify's answers that the
// companion uses. Text fields are returned as received.

// Image is one size of a cover picture. A list of images may be absent.
type Image struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Artist is a track's or album's artist.
type Artist struct {
	Name string `json:"name"`
}

// ArtistHit is an artist found by a search.
type ArtistHit struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	URI    string  `json:"uri"`
	Images []Image `json:"images"`
}

// Album is an album, as an album row or as a track's album.
type Album struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	URI         string   `json:"uri"`
	TotalTracks int      `json:"total_tracks"`
	Artists     []Artist `json:"artists"`
	Images      []Image  `json:"images"`
}

// Track is a track, or an episode or advert where the player is on one: those
// carry no album or artists.
type Track struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	URI        string   `json:"uri"`
	DurationMs int      `json:"duration_ms"`
	IsLocal    bool     `json:"is_local"`
	Artists    []Artist `json:"artists"`
	Album      Album    `json:"album"`
	// Placeholder marks a list row that has no track (removed or unavailable);
	// it is kept so that row numbers match Spotify's positions.
	Placeholder bool `json:"-"`
}

// Playlist is a playlist row. TrackCount is the number of items in it.
type Playlist struct {
	ID         string
	Name       string
	URI        string
	TrackCount int
	Images     []Image
}

// Device is a Spotify Connect device.
type Device struct {
	ID             string `json:"id"`
	IsActive       bool   `json:"is_active"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	VolumePercent  int    `json:"volume_percent"`
	SupportsVolume bool   `json:"supports_volume"`
}

// Context is what the player is playing from: a playlist, album or artist.
type Context struct {
	URI  string `json:"uri"`
	Type string `json:"type"`
}

// Playback is the player's state. RepeatState is "off", "context" or "track";
// CurrentlyPlayingType is "track", "episode", "ad" or "unknown". Context and
// Item are nil when Spotify gives none.
type Playback struct {
	Device               Device   `json:"device"`
	ShuffleState         bool     `json:"shuffle_state"`
	RepeatState          string   `json:"repeat_state"`
	ProgressMs           int      `json:"progress_ms"`
	IsPlaying            bool     `json:"is_playing"`
	CurrentlyPlayingType string   `json:"currently_playing_type"`
	Context              *Context `json:"context"`
	Item                 *Track   `json:"item"`
}

// Queue is what plays now and what follows.
type Queue struct {
	CurrentlyPlaying *Track  `json:"currently_playing"`
	Queue            []Track `json:"queue"`
}

// Profile is the signed-in account.
type Profile struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// Page is one page of a list. Total counts the whole list; HasMore says a
// further page exists at offset + the page size.
type Page[T any] struct {
	Items   []T
	Total   int
	HasMore bool
	// Rows is how many rows Spotify sent for the page, counting the ones left
	// out of Items: the next page starts that many further on.
	Rows int
}

// SearchResults are the matches of one search; each list is empty when its
// kind was not asked for.
type SearchResults struct {
	Tracks    []Track
	Artists   []ArtistHit
	Albums    []Album
	Playlists []Playlist
}
