package spotifyapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/secret"
)

// refreshSecret is the name of the refresh token in the secret store.
const refreshSecret = "spotify-refresh"

const (
	// refreshMargin is how long before expiry an access token is replaced.
	refreshMargin = 60 * time.Second
	// maxTokenResponse bounds what is read from the token endpoint.
	maxTokenResponse = 64 << 10
)

// ErrSignInNeeded means there is no usable login: nothing is stored, or
// Spotify refused the stored refresh token.
var ErrSignInNeeded = errors.New("sign in to Spotify again")

// errInvalidGrant is the token endpoint refusing a code or refresh token.
var errInvalidGrant = errors.New("Spotify refused the grant")

// errInvalidClient is the token endpoint refusing the app itself. At sign-in it
// is ErrBadClient; at a refresh the app is gone and the login with it.
var errInvalidClient = errors.New("Spotify refused the client")

// Tokens are the result of a sign-in.
type Tokens struct {
	Access  string
	Refresh string
	Expires time.Time
}

// httpClient talks to the accounts service. It never follows a redirect.
var httpClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("refusing to follow a redirect")
	},
}

type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
}

// requestToken posts form to the token endpoint. Error values never carry a
// response body or anything from the request.
func requestToken(ctx context.Context, ep Endpoints, form url.Values) (tokenReply, error) {
	var reply tokenReply
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.Accounts+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return reply, errors.New("building the token request failed")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // drop the URL; it adds nothing and keeps messages short
		}
		return reply, fmt.Errorf("contacting Spotify: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse+1))
	if err != nil {
		return reply, fmt.Errorf("reading Spotify's answer: %w", err)
	}
	if len(body) > maxTokenResponse {
		return reply, errors.New("Spotify's answer is larger than expected")
	}
	jerr := json.Unmarshal(body, &reply)
	if resp.StatusCode != http.StatusOK {
		if jerr == nil {
			switch reply.Error {
			case "invalid_grant":
				return tokenReply{}, errInvalidGrant
			case "invalid_client":
				return tokenReply{}, errInvalidClient
			case "invalid_request":
				return tokenReply{}, ErrBadClient
			}
		}
		return tokenReply{}, fmt.Errorf("Spotify answered HTTP %d", resp.StatusCode)
	}
	if jerr != nil {
		return tokenReply{}, errors.New("Spotify's answer could not be read")
	}
	if reply.AccessToken == "" || reply.ExpiresIn <= 0 {
		return tokenReply{}, errors.New("Spotify's answer has no access token")
	}
	return reply, nil
}

func exchangeCode(ctx context.Context, ep Endpoints, clientID, code, verifier string) (Tokens, error) {
	reply, err := requestToken(ctx, ep, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {RedirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	if errors.Is(err, errInvalidGrant) {
		return Tokens{}, errors.New("Spotify did not accept the sign-in code")
	}
	if errors.Is(err, errInvalidClient) {
		return Tokens{}, ErrBadClient
	}
	if err != nil {
		return Tokens{}, err
	}
	if reply.RefreshToken == "" {
		return Tokens{}, errors.New("Spotify's answer has no refresh token")
	}
	return Tokens{
		Access:  reply.AccessToken,
		Refresh: reply.RefreshToken,
		Expires: time.Now().Add(time.Duration(reply.ExpiresIn) * time.Second),
	}, nil
}

// TokenSource hands out a valid access token, refreshing it when needed.
type TokenSource struct {
	ep       Endpoints
	clientID string
	store    secret.Store
	now      func() time.Time

	mu      sync.Mutex // held across a refresh, so callers share one request
	access  string
	expires time.Time
}

// NewTokenSource returns a source that keeps the refresh token in store.
func NewTokenSource(ep Endpoints, clientID string, store secret.Store, now func() time.Time) *TokenSource {
	if now == nil {
		now = time.Now
	}
	return &TokenSource{ep: ep, clientID: clientID, store: store, now: now}
}

// Adopt takes over the tokens of a fresh sign-in and stores the refresh token.
func (t *TokenSource) Adopt(tok Tokens) error {
	if tok.Refresh == "" {
		return errors.New("the sign-in gave no refresh token")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.store.Set(refreshSecret, tok.Refresh); err != nil {
		return fmt.Errorf("storing the login: %w", err)
	}
	t.access, t.expires = tok.Access, tok.Expires
	return nil
}

// Token returns an access token that is good for at least another minute,
// refreshing it first when it is not. ErrSignInNeeded means the player has to
// sign in again; any other error is temporary and leaves the login intact.
func (t *TokenSource) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.access != "" && t.now().Add(refreshMargin).Before(t.expires) {
		return t.access, nil
	}
	t.access = ""

	refresh, err := t.store.Get(refreshSecret)
	if errors.Is(err, secret.ErrNotFound) || (err == nil && refresh == "") {
		return "", ErrSignInNeeded
	}
	if err != nil {
		return "", fmt.Errorf("reading the stored login: %w", err)
	}
	reply, err := requestToken(ctx, t.ep, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {t.clientID},
	})
	if errors.Is(err, errInvalidGrant) || errors.Is(err, errInvalidClient) {
		if derr := t.store.Delete(refreshSecret); derr != nil {
			return "", fmt.Errorf("%w (and the stored login could not be removed: %w)", ErrSignInNeeded, derr)
		}
		return "", ErrSignInNeeded
	}
	if err != nil {
		return "", err
	}
	if reply.RefreshToken != "" && reply.RefreshToken != refresh {
		if err := t.store.Set(refreshSecret, reply.RefreshToken); err != nil {
			return "", fmt.Errorf("storing the renewed login: %w", err)
		}
	}
	t.access = reply.AccessToken
	t.expires = t.now().Add(time.Duration(reply.ExpiresIn) * time.Second)
	return t.access, nil
}

// Invalidate drops the cached access token, so the next Token refreshes. Call
// it when Spotify answers 401.
func (t *TokenSource) Invalidate() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.access = ""
}

// Forget signs out: it drops the access token and deletes the stored refresh
// token.
func (t *TokenSource) Forget() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.access = ""
	if err := t.store.Delete(refreshSecret); err != nil {
		return fmt.Errorf("removing the stored login: %w", err)
	}
	return nil
}

// SignedIn reports whether a login is stored.
func (t *TokenSource) SignedIn() bool {
	v, err := t.store.Get(refreshSecret)
	return err == nil && v != ""
}
