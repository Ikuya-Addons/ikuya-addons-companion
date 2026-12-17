package art

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Spotify's size codes in an image address: the 640 and 300 pixel copies are
// one picture for every use here (a cell is smaller than either), while the
// 64 pixel copy is kept apart so it is never used for a larger need.
const (
	sizeLarge  = "0000b273"
	sizeMedium = "00001e02"
	sizeSmall  = "00004851"
)

// ImageKey is the identity of a picture: the same for every spelling of the
// address of one Spotify image and for every size of at least 128 pixels. An
// address it does not know is returned as given.
func ImageKey(address string) string {
	id, ok := imageID(address)
	if !ok {
		return address
	}
	kind, size, tail := id[:8], id[8:16], id[16:]
	class := size
	switch size {
	case sizeLarge, sizeMedium:
		class = "L"
	case sizeSmall:
		class = "S"
	}
	return "scdn:" + kind + ":" + tail + ":" + class
}

// CoverKey is the short, fixed-width form of ImageKey that goes over the
// wire: the first 12 hex digits of its SHA-256.
func CoverKey(address string) string {
	sum := sha256.Sum256([]byte(ImageKey(address)))
	return hex.EncodeToString(sum[:6])
}

// imageID returns the 40 lowercase hex digits of an image address of one of
// the three known forms.
func imageID(address string) (string, bool) {
	var id string
	switch {
	case strings.HasPrefix(address, "spotify:image:"):
		id = address[len("spotify:image:"):]
	case strings.HasPrefix(address, "https://i.scdn.co/image/"):
		id = address[len("https://i.scdn.co/image/"):]
	case strings.HasPrefix(address, "https://image-cdn-"):
		host, path, found := strings.Cut(address[len("https://image-cdn-"):], ".spotifycdn.com/image/")
		if !found || host == "" || strings.ContainsAny(host, "/.:?#") {
			return "", false
		}
		id = path
	default:
		return "", false
	}
	if len(id) != 40 {
		return "", false
	}
	id = strings.ToLower(id)
	for i := range len(id) {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return id, true
}
