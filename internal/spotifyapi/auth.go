// Package spotifyapi connects the companion to a player's Spotify account:
// sign-in with the OAuth authorization code flow and PKCE, and the tokens that
// keep the login alive. The refresh token lives in the secret store; the
// access token lives in memory only. No token, authorization code or PKCE
// verifier appears in any error text.
package spotifyapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// Endpoints are the base addresses of Spotify's services, without a trailing
// slash. Tests point them at a local server.
type Endpoints struct {
	Accounts string // the accounts service: consent page and token endpoint
	API      string // the Web API
}

// Default returns Spotify's own endpoints.
func Default() Endpoints {
	return Endpoints{
		Accounts: "https://accounts.spotify.com",
		API:      "https://api.spotify.com/v1",
	}
}

// RedirectURI is where Spotify sends the browser after consent. It must match
// the redirect address registered with the player's Spotify app exactly.
const RedirectURI = "http://127.0.0.1:47620/callback"

// Scopes are the permissions the companion asks for.
var Scopes = []string{
	"user-read-playback-state",
	"user-modify-playback-state",
	"user-read-currently-playing",
	"playlist-read-private",
	"playlist-read-collaborative",
	"user-library-read",
	"user-library-modify",
	"user-read-recently-played",
}

var (
	// ErrPortBusy means the sign-in port is held by another program.
	ErrPortBusy = errors.New("the sign-in port is in use by another program")
	// ErrDenied means the player declined on Spotify's consent page.
	ErrDenied = errors.New("sign-in was declined on Spotify's page")
	// ErrTimedOut means no answer came back from Spotify's page in time.
	ErrTimedOut = errors.New("sign-in timed out")
	// ErrBadClient means Spotify does not accept the client ID.
	ErrBadClient = errors.New("Spotify does not accept this client ID")
)

const (
	callbackPath = "/callback"
	// loginWindow is how long a sign-in waits for the player.
	loginWindow = 5 * time.Minute
)

// listenAddr and listening are replaced by tests.
var (
	listenAddr = "127.0.0.1:47620"
	listening  = func(net.Addr) {}
)

// callbackPage is what the browser shows after the redirect. It has no script
// and refers to nothing outside itself.
const callbackPage = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>` + brand.Name + `</title>
<meta name="referrer" content="no-referrer"></head>
<body><p>You can close this tab and go back to ` + brand.Name + `.</p></body></html>
`

// ValidClientID reports whether s looks like a Spotify client ID: 32
// hexadecimal characters.
func ValidClientID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
		if !isHex {
			return false
		}
	}
	return true
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("reading random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Login runs one sign-in. It listens on the loopback callback address, hands
// the consent page address to open, waits for Spotify to send the browser back
// and exchanges the code for tokens. The listener is closed before Login
// returns, whatever the outcome. ctx and a five minute limit both bound the
// wait. open must start the browser and return; it must not wait for it.
func Login(ctx context.Context, ep Endpoints, clientID string, open func(url string) error) (Tokens, error) {
	if !ValidClientID(clientID) {
		return Tokens{}, ErrBadClient
	}
	verifier, err := randomString(64)
	if err != nil {
		return Tokens{}, err
	}
	state, err := randomString(32)
	if err != nil {
		return Tokens{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", listenAddr)
	if err != nil {
		return Tokens{}, fmt.Errorf("%w: %w", ErrPortBusy, err)
	}
	listening(ln.Addr())

	cb := &callback{state: state, result: make(chan callbackResult, 1)}
	srv := &http.Server{
		Handler:           cb,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       10 * time.Second,
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ln)
	}()
	stop := func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(sctx) != nil {
			_ = srv.Close()
		}
		<-served
	}

	ctx, cancel := context.WithTimeout(ctx, loginWindow)
	defer cancel()

	q := url.Values{
		"client_id":             {clientID},
		"response_type":         {"code"},
		"redirect_uri":          {RedirectURI},
		"scope":                 {strings.Join(Scopes, " ")},
		"state":                 {state},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
	}
	if err := open(ep.Accounts + "/authorize?" + q.Encode()); err != nil {
		stop()
		return Tokens{}, fmt.Errorf("opening the sign-in page: %w", err)
	}

	var res callbackResult
	select {
	case res = <-cb.result:
	case <-ctx.Done():
		stop()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Tokens{}, ErrTimedOut
		}
		return Tokens{}, fmt.Errorf("sign-in cancelled: %w", ctx.Err())
	}
	stop()
	if res.err != nil {
		return Tokens{}, res.err
	}
	// The exchange gets its own time: an approval given in the last second of
	// the wait is still an approval.
	ectx, ecancel := context.WithTimeout(context.WithoutCancel(ctx), exchangeWindow)
	defer ecancel()
	return exchangeCode(ectx, ep, clientID, res.code, verifier)
}

// exchangeWindow bounds the code exchange that follows an approval.
const exchangeWindow = 15 * time.Second

type callbackResult struct {
	code string
	err  error
}

// callback serves the one valid redirect from Spotify and 404 for the rest.
type callback struct {
	state  string
	result chan callbackResult // buffered; receives at most one value

	mu   sync.Mutex
	done bool
}

func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != callbackPath || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(c.state)) != 1 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var res callbackResult
	switch {
	case q.Get("error") == "access_denied":
		res.err = ErrDenied
	case q.Get("error") != "":
		res.err = errors.New("Spotify refused the sign-in")
	case q.Get("code") == "":
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	default:
		res.code = q.Get("code")
	}

	c.mu.Lock()
	first := !c.done
	c.done = true
	c.mu.Unlock()
	if !first {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write([]byte(callbackPage))
	c.result <- res
}
