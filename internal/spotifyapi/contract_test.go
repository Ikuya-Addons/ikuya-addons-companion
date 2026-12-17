package spotifyapi

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify/contracttest"
)

// TestWebFedSourceMeetsTheContract runs the shared cases against a Source fed by
// the poller reading a fake Spotify Web API, in the mode where whatever plays
// anywhere is followed, so the fake API alone decides what is on air.
func TestWebFedSourceMeetsTheContract(t *testing.T) {
	contracttest.Run(t, func(t *testing.T) (media.Player, func(contracttest.Track)) {
		r := newRig(t, rigOpts{follow: FollowAny})
		// The cases read the real clock, so the source the feed fills does too;
		// the feed's own timers stay on the test's fake time.
		_ = r.src.Close()
		r.src = spicetify.NewSource(time.Now, r.logs.logf)

		// The fake API remembers which songs were saved, so a like sent by a
		// command is what the next "is it saved" question answers.
		var mu sync.Mutex
		saved := map[string]bool{}
		inner := r.api.reply
		r.api.reply = func(n int, req *http.Request) (int, map[string]string, string) {
			uri := strings.TrimPrefix(req.URL.Query().Get("uris"), "spotify:track:")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case req.URL.Path == "/me/library" && req.Method == http.MethodPut:
				saved[uri] = true
			case req.URL.Path == "/me/library" && req.Method == http.MethodDelete:
				delete(saved, uri)
			case req.URL.Path == "/me/library/contains":
				return 200, nil, mustJSON([]bool{saved[uri]})
			}
			return inner(n, req)
		}

		put := func(tr contracttest.Track) {
			it := item(tr.ID, tr.Title, tr.Artist)
			it["duration_ms"] = tr.DurationMs
			if tr.ID == "" {
				it["id"], it["uri"] = "", ""
			}
			r.set("GET /me/player", 200, mustJSON(map[string]any{
				"device": pcDeviceJSON(), "shuffle_state": false, "repeat_state": "off",
				"progress_ms": tr.PositionMs, "is_playing": tr.Playing, "currently_playing_type": "track", "item": it,
			}))
		}
		put(contracttest.Track{ID: "0VjIjW4GlUZAMYd2vXMi3b", Title: "Before", Artist: "Nobody", DurationMs: 200000, Playing: true})
		r.start()
		r.healthy()

		play := func(tr contracttest.Track) {
			t.Helper()
			put(tr)
			for end := time.Now().Add(2 * time.Second); ; {
				r.quiet()
				r.fire()
				if tr.Reported(r.src.State(time.Now())) {
					return
				}
				if time.Now().After(end) {
					t.Fatalf("the source never reported %+v; it shows %+v", tr, r.src.State(time.Now()))
				}
			}
		}
		return r.src, play
	})
}

// pcDeviceJSON is the playing device, as the playback carries it.
func pcDeviceJSON() map[string]any {
	return map[string]any{"id": "dev-pc", "is_active": true, "name": "MyPC", "type": "Computer", "volume_percent": 40, "supports_volume": true}
}
