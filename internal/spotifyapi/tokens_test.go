package spotifyapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/secret"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newSource(t *testing.T, acc *fakeAccounts, stored string) (*TokenSource, secret.Store, *clock) {
	t.Helper()
	store := secret.NewMemory()
	if stored != "" {
		if err := store.Set(refreshSecret, stored); err != nil {
			t.Fatal(err)
		}
	}
	clk := &clock{t: t0}
	return NewTokenSource(acc.endpoints(), testClientID, store, clk.now), store, clk
}

func storedToken(t *testing.T, store secret.Store) string {
	t.Helper()
	v, err := store.Get(refreshSecret)
	if errors.Is(err, secret.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAdoptStoresTheRefreshToken(t *testing.T) {
	acc := newFakeAccounts(t)
	ts, store, clk := newSource(t, acc, "")
	if ts.SignedIn() {
		t.Fatal("signed in with nothing stored")
	}
	if err := ts.Adopt(Tokens{Access: "a", Refresh: "r", Expires: clk.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := storedToken(t, store); got != "r" {
		t.Fatalf("stored %q", got)
	}
	if !ts.SignedIn() {
		t.Fatal("not signed in after Adopt")
	}
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "a" {
		t.Fatalf("Token = %q, %v", tok, err)
	}
	if n := len(acc.requests()); n != 0 {
		t.Fatalf("%d refreshes for a fresh token", n)
	}
	if err := ts.Adopt(Tokens{Access: "a"}); err == nil {
		t.Fatal("Adopt accepted tokens without a refresh token")
	}
}

func TestTokenRefreshesBeforeExpiry(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusOK, `{"access_token":"fresh","expires_in":3600}`)
	ts, _, clk := newSource(t, acc, "stored-refresh")
	if err := ts.Adopt(Tokens{Access: "old", Refresh: "stored-refresh", Expires: clk.now().Add(61 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if tok, err := ts.Token(context.Background()); err != nil || tok != "old" {
		t.Fatalf("Token = %q, %v; want the cached token", tok, err)
	}
	clk.advance(2 * time.Second) // now inside the 60 second margin
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "fresh" {
		t.Fatalf("Token = %q, %v; want a refreshed token", tok, err)
	}
	reqs := acc.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d refreshes, want 1", len(reqs))
	}
	f := reqs[0]
	if f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != "stored-refresh" ||
		f.Get("client_id") != testClientID || len(f) != 3 {
		t.Fatalf("refresh request = %v", f)
	}
	// The new token is good for an hour: no further request.
	if tok, _ := ts.Token(context.Background()); tok != "fresh" || len(acc.requests()) != 1 {
		t.Fatalf("Token = %q after %d requests", tok, len(acc.requests()))
	}
}

func TestRefreshStoresARotatedToken(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusOK, `{"access_token":"fresh","expires_in":3600,"refresh_token":"rotated"}`)
	ts, store, _ := newSource(t, acc, "old-refresh")
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := storedToken(t, store); got != "rotated" {
		t.Fatalf("stored %q, want the rotated token", got)
	}
}

func TestRefreshKeepsTheOldTokenWhenNoneIsReturned(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusOK, `{"access_token":"fresh","expires_in":3600}`)
	ts, store, _ := newSource(t, acc, "old-refresh")
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := storedToken(t, store); got != "old-refresh" {
		t.Fatalf("stored %q, want the old token kept", got)
	}
}

func TestInvalidateForcesARefresh(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusOK, `{"access_token":"fresh","expires_in":3600}`)
	ts, _, _ := newSource(t, acc, "r")
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	ts.Invalidate()
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(acc.requests()); n != 2 {
		t.Fatalf("%d refreshes, want 2", n)
	}
}

func TestInvalidGrantAsksForSignIn(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Refresh token revoked"}`)
	ts, store, _ := newSource(t, acc, "revoked")
	_, err := ts.Token(context.Background())
	if !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v, want ErrSignInNeeded", err)
	}
	if got := storedToken(t, store); got != "" {
		t.Fatalf("the revoked token is still stored: %q", got)
	}
	if ts.SignedIn() {
		t.Fatal("still signed in")
	}
	if _, err := ts.Token(context.Background()); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("second call: err = %v", err)
	}
	if n := len(acc.requests()); n != 1 {
		t.Fatalf("%d requests; nothing stored must not hit the network", n)
	}
}

func TestNothingStoredAsksForSignIn(t *testing.T) {
	acc := newFakeAccounts(t)
	ts, _, _ := newSource(t, acc, "")
	if _, err := ts.Token(context.Background()); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v, want ErrSignInNeeded", err)
	}
	if n := len(acc.requests()); n != 0 {
		t.Fatalf("%d requests with no login", n)
	}
}

// A refresh that Spotify answers invalid_client means the app the login was
// made with is gone: the player has to sign in again, as for a revoked login.
func TestAClientRefusedOnRefreshAsksForSignIn(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusBadRequest, `{"error":"invalid_client"}`)
	ts, store, _ := newSource(t, acc, "gone")
	if _, err := ts.Token(context.Background()); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v, want ErrSignInNeeded", err)
	}
	if got := storedToken(t, store); got != "" {
		t.Fatalf("the login of a deleted app is still stored: %q", got)
	}
	if ts.SignedIn() {
		t.Fatal("still signed in")
	}
}

func TestAMalformedRefreshKeepsTheToken(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusBadRequest, `{"error":"invalid_request"}`)
	ts, store, _ := newSource(t, acc, "keep")
	if _, err := ts.Token(context.Background()); !errors.Is(err, ErrBadClient) {
		t.Fatalf("err = %v, want ErrBadClient", err)
	}
	if got := storedToken(t, store); got != "keep" {
		t.Fatalf("stored %q", got)
	}
}

func TestNetworkFailureKeepsTheToken(t *testing.T) {
	acc := newFakeAccounts(t)
	ts, store, _ := newSource(t, acc, "keep")
	acc.srv.Close()
	_, err := ts.Token(context.Background())
	if err == nil || errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	if got := storedToken(t, store); got != "keep" {
		t.Fatalf("stored %q", got)
	}

	// A server error is not a refusal either.
	acc2 := newFakeAccounts(t)
	acc2.respond(http.StatusInternalServerError, `oops`)
	ts2, store2, _ := newSource(t, acc2, "keep")
	if _, err := ts2.Token(context.Background()); err == nil || errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	if got := storedToken(t, store2); got != "keep" {
		t.Fatalf("stored %q", got)
	}
}

func TestRedirectsAreRefused(t *testing.T) {
	acc := newFakeAccounts(t)
	target := newFakeAccounts(t)
	acc.srv.Config.Handler = http.RedirectHandler(target.srv.URL+"/api/token", http.StatusTemporaryRedirect)
	ts, store, _ := newSource(t, acc, "keep")
	if _, err := ts.Token(context.Background()); err == nil || errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v", err)
	}
	if n := len(target.requests()); n != 0 {
		t.Fatalf("the redirect was followed (%d requests)", n)
	}
	if got := storedToken(t, store); got != "keep" {
		t.Fatalf("stored %q", got)
	}
}

func TestOversizedResponseIsRefused(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusOK, `{"access_token":"`+strings.Repeat("a", 70<<10)+`","expires_in":3600}`)
	ts, _, _ := newSource(t, acc, "keep")
	if _, err := ts.Token(context.Background()); err == nil {
		t.Fatal("accepted a response over the size limit")
	}
}

func TestConcurrentTokenCallsRefreshOnce(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.mu.Lock()
	acc.delay = 100 * time.Millisecond
	acc.mu.Unlock()
	acc.respond(http.StatusOK, `{"access_token":"fresh","expires_in":3600}`)
	ts, _, _ := newSource(t, acc, "r")

	var wg sync.WaitGroup
	got := make([]string, 20)
	errs := make([]error, 20)
	for i := range got {
		wg.Go(func() {
			got[i], errs[i] = ts.Token(context.Background())
		})
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i] != "fresh" {
			t.Fatalf("call %d: %q, %v", i, got[i], errs[i])
		}
	}
	if n := len(acc.requests()); n != 1 {
		t.Fatalf("%d refresh requests, want 1", n)
	}
}

func TestForgetDeletesTheStoredToken(t *testing.T) {
	acc := newFakeAccounts(t)
	ts, store, clk := newSource(t, acc, "r")
	if err := ts.Adopt(Tokens{Access: "a", Refresh: "r", Expires: clk.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := ts.Forget(); err != nil {
		t.Fatal(err)
	}
	if got := storedToken(t, store); got != "" || ts.SignedIn() {
		t.Fatalf("stored %q, signed in %v", got, ts.SignedIn())
	}
	if _, err := ts.Token(context.Background()); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v, want ErrSignInNeeded (the cached access token must go too)", err)
	}
	if err := ts.Forget(); err != nil {
		t.Fatalf("Forget with nothing stored: %v", err)
	}
}

// TestNoSecretInErrors drives every failure path against a server that echoes
// everything it was sent, and checks no error text carries a secret.
func TestNoSecretInErrors(t *testing.T) {
	const (
		access  = "ACCESS-SECRET-1"
		refresh = "REFRESH-SECRET-1"
		code    = "CODE-SECRET-1"
	)
	check := func(t *testing.T, err error, verifier string) {
		t.Helper()
		if err == nil {
			t.Fatal("expected an error")
		}
		text := err.Error()
		for _, s := range []string{access, refresh, code, verifier} {
			if s != "" && strings.Contains(text, s) {
				t.Fatalf("error text carries a secret (%q): %s", s, text)
			}
		}
	}

	bodies := map[string]struct {
		status int
		body   string
	}{
		"invalid_grant":  {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"` + refresh + " " + code + `"}`},
		"invalid_client": {http.StatusBadRequest, `{"error":"invalid_client","error_description":"` + access + `"}`},
		"server error":   {http.StatusInternalServerError, access + " " + refresh + " " + code},
		"unusable json":  {http.StatusOK, `{"access_token":"` + access + `","expires_in":"` + refresh + `"}`},
		"no lifetime":    {http.StatusOK, `{"access_token":"` + access + `","refresh_token":"` + refresh + `"}`},
		"odd error code": {http.StatusBadRequest, `{"error":"` + code + `"}`},
	}

	for name, b := range bodies {
		t.Run("refresh/"+name, func(t *testing.T) {
			acc := newFakeAccounts(t)
			acc.respond(b.status, b.body)
			ts, _, _ := newSource(t, acc, refresh)
			_, err := ts.Token(context.Background())
			check(t, err, "")
		})
		t.Run("login/"+name, func(t *testing.T) {
			acc := newFakeAccounts(t)
			acc.respond(b.status, b.body)
			run := startLogin(t, context.Background(), acc.endpoints())
			run.get(t, "/callback?code="+code+"&state="+url.QueryEscape(run.state()))
			res := run.wait(t)
			reqs := acc.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d token requests", len(reqs))
			}
			check(t, res.err, reqs[0].Get("code_verifier"))
		})
	}

	t.Run("refresh/network failure", func(t *testing.T) {
		acc := newFakeAccounts(t)
		ts, _, _ := newSource(t, acc, refresh)
		acc.srv.Close()
		_, err := ts.Token(context.Background())
		check(t, err, "")
	})
	t.Run("login/denied and timeout", func(t *testing.T) {
		acc := newFakeAccounts(t)
		run := startLogin(t, context.Background(), acc.endpoints())
		verifier := run.consent.Query().Get("code_challenge")
		run.get(t, "/callback?error=access_denied&state="+url.QueryEscape(run.state()))
		check(t, run.wait(t).err, verifier)
	})
}
