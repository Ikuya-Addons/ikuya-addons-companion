// Package ui is the companion's window: a small fixed-size Win32 window that
// hosts a WebView2 page. The page only renders a snapshot and sends named
// actions back; every decision is made on the Go side behind the Model.
//
// Account safety: this package creates and talks to its own window and its own
// WebView only. It never enumerates, opens, messages or sends input to any
// other window or process.
package ui

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Model is what the window shows and drives. app.App satisfies it with a
// small adapter.
type Model interface {
	// Snapshot returns the JSON-ready state the page renders.
	Snapshot() any
	// Do runs a named action. arg is the raw JSON the page sent, possibly empty.
	Do(action string, arg json.RawMessage) error
}

const (
	// maxRequest is the largest bridge request, in bytes. Real requests are a
	// few hundred bytes.
	maxRequest = 64 * 1024
	// maxExternal bounds the length of a link the page may ask to open.
	maxExternal = 2048

	origin       = "https://wowify.local"
	externalHost = "github.com"
	// spotifyHost serves the sign-in page; the one other Spotify page the
	// window may open is the developer dashboard, matched exactly below.
	spotifyHost = "accounts.spotify.com"
	spotifyDev  = "https://developer.spotify.com/dashboard"
	badRequest  = `{"id":0,"ok":false,"error":"bad request"}`
)

type request struct {
	ID     json.RawMessage `json:"id"`
	Action string          `json:"action"`
	Arg    json.RawMessage `json:"arg"`
}

type response struct {
	ID       json.RawMessage `json:"id"`
	OK       bool            `json:"ok"`
	Error    string          `json:"error,omitempty"`
	Snapshot json.RawMessage `json:"snapshot,omitempty"`
}

// Handle answers one bridge message. The reply to a well-formed request always
// carries a fresh snapshot, including after a failed action. A request that
// cannot be understood gets a fixed refusal and never reaches the model.
func Handle(m Model, raw []byte) (out []byte) {
	if len(raw) == 0 || len(raw) > maxRequest {
		return []byte(badRequest)
	}
	var rq request
	if err := json.Unmarshal(raw, &rq); err != nil || rq.Action == "" || !isNumber(rq.ID) {
		return []byte(badRequest)
	}
	resp := response{ID: rq.ID, OK: true}
	defer func() {
		if recover() != nil {
			out = []byte(badRequest)
		}
	}()
	if rq.Action != "snapshot" {
		if err := m.Do(rq.Action, rq.Arg); err != nil {
			resp.OK = false
			resp.Error = err.Error()
		}
	}
	if b, err := json.Marshal(m.Snapshot()); err == nil {
		resp.Snapshot = b
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return []byte(badRequest)
	}
	return b
}

// push is an unsolicited snapshot for the page (id 0 is never a request id the
// page uses).
func push(m Model) []byte {
	resp := response{ID: json.RawMessage("0"), OK: true}
	if b, err := json.Marshal(m.Snapshot()); err == nil {
		resp.Snapshot = b
	}
	b, _ := json.Marshal(resp)
	return b
}

func isNumber(id json.RawMessage) bool {
	if len(id) == 0 || (id[0] != '-' && (id[0] < '0' || id[0] > '9')) {
		return false
	}
	var f float64
	return json.Unmarshal(id, &f) == nil
}

// originOK reports whether a message's source is the page this window serves.
func originOK(source string) bool {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != strings.TrimPrefix(origin, "https://") {
		return false
	}
	return true
}

// externalURL returns the link to open in the default browser, or false when
// the link is not an https page on github.com or accounts.spotify.com, or
// exactly the Spotify developer dashboard.
func externalURL(raw string) (string, bool) {
	u, ok := httpsLink(raw)
	if !ok {
		return "", false
	}
	if u.Host == externalHost || SpotifyPage(raw) {
		return u.String(), true
	}
	return "", false
}

// httpsLink parses raw as a plain https link: not empty, not long, no control
// characters, spaces or backslashes, no user info, not opaque.
func httpsLink(raw string) (*url.URL, bool) {
	if raw == "" || len(raw) > maxExternal {
		return nil, false
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c <= 0x20 || c == 0x7f || c == 0x5c { // backslash
			return nil, false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil {
		return nil, false
	}
	return u, true
}

// SpotifyPage reports whether raw is a Spotify page the program may open for
// the account section: exactly the developer dashboard, or an https page on
// Spotify's sign-in host.
func SpotifyPage(raw string) bool {
	u, ok := httpsLink(raw)
	return ok && (raw == spotifyDev || u.Host == spotifyHost)
}

var errExternalRefused = errors.New("that link cannot be opened from here")

// navigationAllowed reports whether the page may navigate to uri: only to its
// own virtual origin.
func navigationAllowed(uri string) bool {
	return strings.HasPrefix(uri, origin+"/")
}

// hostModel handles the actions that belong to the window itself before
// anything reaches the wrapped model: ready (the page has loaded), openExternal
// (open a release page in the browser) and theme (the page tells the window
// whether night or day is showing, so the title bar can match).
type hostModel struct {
	Model
	open  func(url string) error
	theme func(theme string)
}

func withHost(m Model, open func(url string) error, theme func(theme string)) Model {
	return &hostModel{Model: m, open: open, theme: theme}
}

func (h *hostModel) Do(action string, arg json.RawMessage) error {
	switch action {
	case "ready":
		return nil
	case "theme":
		var s string
		if json.Unmarshal(arg, &s) != nil || (s != "night" && s != "day") {
			return errors.New("unknown theme")
		}
		if h.theme != nil {
			h.theme(s)
		}
		return nil
	case "openExternal":
		var s string
		if json.Unmarshal(arg, &s) != nil {
			return errExternalRefused
		}
		u, ok := externalURL(s)
		if !ok {
			return errExternalRefused
		}
		return h.open(u)
	}
	return h.Model.Do(action, arg)
}
