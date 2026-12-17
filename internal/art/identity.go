package art

import (
	"encoding/hex"
	"hash/fnv"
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
// wire: the first 12 hex digits of its FNV-1a 64-bit hash. The page scripts
// make the same key from the same identity, so a picture has one key in
// every mode; testdata/imagekey.json holds the vectors both sides run.
func CoverKey(address string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(ImageKey(address)))
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// imageID returns the 40 lowercase hex digits of an image address of one of
// the three known forms.
func imageID(address string) (string, bool) {
	var id string
	if rest, ok := strings.CutPrefix(address, "spotify:image:"); ok {
		id = rest
	} else if rest, ok := strings.CutPrefix(address, "https://i.scdn.co/image/"); ok {
		id = rest
	} else if rest, ok := strings.CutPrefix(address, "https://image-cdn-"); ok {
		host, path, found := strings.Cut(rest, ".spotifycdn.com/image/")
		if !found || host == "" || strings.ContainsAny(host, "/.:?#") {
			return "", false
		}
		id = path
	} else {
		return "", false
	}
	if len(id) != 40 {
		return "", false
	}
	id = strings.ToLower(id)
	if _, err := hex.DecodeString(id); err != nil {
		return "", false
	}
	return id, true
}
