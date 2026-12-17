package spicetify

import (
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify/contracttest"
)

// TestExtensionFedSourceMeetsTheContract runs the shared cases against a Source
// fed by a paired extension over a real websocket session.
func TestExtensionFedSourceMeetsTheContract(t *testing.T) {
	contracttest.Run(t, func(t *testing.T) (media.Player, func(contracttest.Track)) {
		ts := startTestWith(t, time.Now)
		c, _ := ts.pair()
		p := ts.srv.Player()

		// The extension answers every command with an ack, as it does when
		// Spotify takes the command.
		var stop atomic.Bool
		done := make(chan struct{})
		go func() {
			defer close(done)
			for !stop.Load() {
				b0, payload, err := c.read()
				if errors.Is(err, os.ErrDeadlineExceeded) {
					continue
				}
				if err != nil {
					return
				}
				var m map[string]any
				if b0 != 0x81 || json.Unmarshal(payload, &m) != nil || m["type"] != "cmd" {
					continue
				}
				c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
			}
		}()
		t.Cleanup(func() {
			stop.Store(true)
			_ = c.nc.Close()
			<-done
		})

		play := func(tr contracttest.Track) {
			t.Helper()
			msg := goodState(map[string]any{
				"playing": tr.Playing, "title": tr.Title, "artist": tr.Artist,
				"durationMs": tr.DurationMs, "positionMs": tr.PositionMs,
				"shuffle": false, "repeat": 0, "liked": false,
				"can": map[string]any{"seek": true, "like": true, "shuffle": true, "repeat": true, "queue": true, "playTrack": true},
			})
			delete(msg, "uri")
			if tr.ID != "" {
				msg["track"] = trackURIPrefix + tr.ID
			}
			c.sendJSON(msg)
			for end := time.Now().Add(2 * time.Second); !tr.Reported(p.State(time.Now())); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the source never reported %+v; it shows %+v", tr, p.State(time.Now()))
				}
			}
		}
		return p, play
	})
}
