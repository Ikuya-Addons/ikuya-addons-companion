package lyrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

const (
	// DefaultBaseURL is the lrclib.net API the companion looks lyrics up on.
	DefaultBaseURL = "https://lrclib.net"

	webTimeout  = 5 * time.Second
	maxWebBytes = 256 << 10
	maxRedirect = 3
)

// Query names one song for a lookup.
type Query struct {
	Artist, Title, Album string
	DurationSec          int // whole seconds, 0 when not known
}

// Web looks a song's lyrics up on the internet. An answer that says the song
// has none wraps media.ErrNoLyrics; any other error is a failed lookup.
type Web interface {
	Lookup(ctx context.Context, q Query) ([]protocol.LyricLine, error)
}

// Client asks lrclib.net for lyrics. Each request is anonymous (no cookies,
// no credentials, a fixed User-Agent), carries nothing but the song's title,
// artist, album and length, is limited in time and size, and is never
// redirected to another host or away from HTTPS.
type Client struct {
	base string
	hc   *http.Client
}

// NewClient returns a Client for the API at base (DefaultBaseURL in the
// companion; tests give the address of a local server).
func NewClient(base string) *Client {
	c := &Client{base: base}
	tr := &http.Transport{}
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	}
	c.hc = &http.Client{
		Timeout:   webTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			first := via[0].URL
			if len(via) > maxRedirect || req.URL.Host != first.Host || req.URL.Scheme != first.Scheme {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	return c
}

// Close drops the connections kept for reuse.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

type webAnswer struct {
	Instrumental bool   `json:"instrumental"`
	PlainLyrics  string `json:"plainLyrics"`
	SyncedLyrics string `json:"syncedLyrics"`
}

var errWebStatus = errors.New("lyrics: the lyrics site answered with an error")

// Lookup asks for the song's lyrics: the synced ones when there are any,
// otherwise the plain ones with every time 0. The lines are cleaned.
func (c *Client) Lookup(ctx context.Context, q Query) ([]protocol.LyricLine, error) {
	v := url.Values{}
	v.Set("artist_name", q.Artist)
	v.Set("track_name", q.Title)
	if q.Album != "" {
		v.Set("album_name", q.Album)
	}
	if q.DurationSec > 0 {
		v.Set("duration", strconv.Itoa(q.DurationSec))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/get?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", update.UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lyrics: lookup: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("lyrics: not on the lyrics site: %w", media.ErrNoLyrics)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", errWebStatus, resp.StatusCode)
	}
	var a webAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxWebBytes)).Decode(&a); err != nil {
		return nil, fmt.Errorf("lyrics: reading the answer: %w", err)
	}
	if a.Instrumental {
		return nil, fmt.Errorf("lyrics: instrumental: %w", media.ErrNoLyrics)
	}
	if lines := Clean(ParseLRC(a.SyncedLyrics)); lines != nil {
		return lines, nil
	}
	if lines := Clean(ParsePlain(a.PlainLyrics)); lines != nil {
		return lines, nil
	}
	return nil, fmt.Errorf("lyrics: the answer has no lines: %w", media.ErrNoLyrics)
}
