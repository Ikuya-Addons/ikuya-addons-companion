package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/secret"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spotifyapi"
)

const (
	testClientID = "0123456789abcdef0123456789abcdef"
	testAccess   = "access-token-for-the-test"
	testRefresh  = "refresh-token-for-the-test"
)

// acctRig is a spotifyAccount with a fake sign-in, a memory secret store, a
// game that is never linked (so no request can be made) and a recording log.
type acctRig struct {
	a        *spotifyAccount
	store    *config.Store
	secrets  secret.Store
	restarts atomic.Int32
	changes  atomic.Int32

	mu    sync.Mutex
	lines []string
	login func(ctx context.Context) (spotifyapi.Tokens, error)
}

func newAcctRig(t *testing.T, cfg config.Config) *acctRig {
	t.Helper()
	r := &acctRig{
		store:   config.NewStore(filepath.Join(t.TempDir(), "config.json"), cfg),
		secrets: secret.NewMemory(),
		login: func(context.Context) (spotifyapi.Tokens, error) {
			return spotifyapi.Tokens{Access: testAccess, Refresh: testRefresh, Expires: time.Now().Add(time.Hour)}, nil
		},
	}
	r.a = newSpotifyAccount(accountOptions{
		store:   r.store,
		secrets: r.secrets,
		ep:      spotifyapi.Endpoints{Accounts: "http://127.0.0.1:1", API: "http://127.0.0.1:1"},
		logf: func(f string, args ...any) {
			r.mu.Lock()
			r.lines = append(r.lines, fmt.Sprintf(f, args...))
			r.mu.Unlock()
		},
		linked:  func() bool { return false },
		open:    func(string) error { return nil },
		restart: func() { r.restarts.Add(1) },
		login: func(ctx context.Context, _ spotifyapi.Endpoints, _ string, _ func(string) error) (spotifyapi.Tokens, error) {
			return r.login(ctx)
		},
	})
	r.a.SetOnChange(func() { r.changes.Add(1) })
	t.Cleanup(func() {
		r.a.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, l := range r.lines {
			if strings.Contains(l, testAccess) || strings.Contains(l, testRefresh) || strings.Contains(l, testClientID) {
				t.Errorf("the log carries a secret: %q", l)
			}
		}
	})
	return r
}

func (r *acctRig) stored() bool {
	return spotifyapi.NewTokenSource(spotifyapi.Endpoints{}, testClientID, r.secrets, nil).SignedIn()
}

func (r *acctRig) waitState(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r.a.Status().State == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state = %+v, want %s", r.a.Status(), want)
}

func TestNothingExistsUntilAClientIDOrLoginIsThere(t *testing.T) {
	r := newAcctRig(t, config.Config{SpotifyClientID: testClientID}) // an ID alone is not a login
	r.a.Start()
	if r.a.Source() != nil || r.a.Status().State != "off" {
		t.Fatalf("source %v status %+v", r.a.Source(), r.a.Status())
	}
}

func TestStartWithAStoredLoginIsConnected(t *testing.T) {
	r := newAcctRig(t, config.Config{SpotifyClientID: testClientID})
	if err := spotifyapi.NewTokenSource(spotifyapi.Endpoints{}, testClientID, r.secrets, nil).Adopt(spotifyapi.Tokens{Access: testAccess, Refresh: testRefresh}); err != nil {
		t.Fatal(err)
	}
	r.a.Start()
	if r.a.Source() == nil || r.a.Status().State != "connected" {
		t.Fatalf("source %v status %+v", r.a.Source(), r.a.Status())
	}
	if r.restarts.Load() != 0 {
		t.Error("the engine was restarted at start-up")
	}
}

func TestBeginSignsInAndTheEngineLearnsOfTheSource(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if !r.stored() || r.a.Source() == nil || r.restarts.Load() != 1 {
		t.Fatalf("stored %v source %v restarts %d", r.stored(), r.a.Source(), r.restarts.Load())
	}
	if r.changes.Load() == 0 {
		t.Error("the window was never told")
	}
	// A second sign-in with the same ID reuses the connection.
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if r.restarts.Load() != 1 {
		t.Errorf("restarts = %d", r.restarts.Load())
	}
}

func TestBeginFailuresShowAsSentences(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{spotifyapi.ErrDenied, "Spotify's approval page was closed or declined. Nothing was connected."},
		{spotifyapi.ErrTimedOut, "Spotify never sent the sign-in back. Check that the Redirect URI in your Spotify app is exactly the one shown here, then try again."},
		{errors.New("exchange failed: token=" + testRefresh), "Signing in to Spotify did not work. Try again in a moment."},
	} {
		r := newAcctRig(t, config.Config{})
		r.login = func(ctx context.Context) (spotifyapi.Tokens, error) {
			select {
			case <-ctx.Done():
			case <-time.After(beginSettle + 100*time.Millisecond):
			}
			return spotifyapi.Tokens{}, c.err
		}
		if err := r.a.Begin(testClientID); err != nil {
			t.Fatalf("a late failure was reported by Begin: %v", err)
		}
		if r.a.Status().State != "waiting" {
			t.Fatalf("state %+v", r.a.Status())
		}
		r.waitState(t, "failed")
		if st := r.a.Status(); st.Error != c.want || st.Name != "" {
			t.Errorf("%+v, want error %q", st, c.want)
		}
		if r.stored() || r.a.Source() != nil {
			t.Error("a failed sign-in left something behind")
		}
	}
}

func TestBeginReportsAPortBusyAtOnce(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	r.login = func(context.Context) (spotifyapi.Tokens, error) {
		return spotifyapi.Tokens{}, fmt.Errorf("%w: listen tcp 127.0.0.1:47620: bind", spotifyapi.ErrPortBusy)
	}
	err := r.a.Begin(testClientID)
	if !errors.Is(err, spotifyapi.ErrPortBusy) {
		t.Fatalf("err = %v", err)
	}
	if st := r.a.Status(); st.State != "failed" || !strings.Contains(st.Error, "47620") {
		t.Fatalf("%+v", st)
	}
	if err := r.a.Begin("not an id"); !errors.Is(err, spotifyapi.ErrBadClient) {
		t.Fatalf("a bad ID gave %v", err)
	}
}

func TestCancelEndsAWaitingSignInWithoutAFailure(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	r.login = func(ctx context.Context) (spotifyapi.Tokens, error) {
		<-ctx.Done()
		return spotifyapi.Tokens{}, ctx.Err()
	}
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	if r.a.Status().State != "waiting" {
		t.Fatalf("%+v", r.a.Status())
	}
	r.a.Cancel()
	r.a.wg.Wait()
	if st := r.a.Status(); st.State != "off" || st.Error != "" {
		t.Fatalf("%+v", st)
	}
}

func TestDisconnectForgetsTheLoginAndDropsTheConnection(t *testing.T) {
	r := newAcctRig(t, config.Config{SpotifyClientID: testClientID})
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	src := r.a.Source()
	if err := r.a.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if r.stored() || r.a.Status().State != "off" {
		t.Fatalf("stored %v status %+v", r.stored(), r.a.Status())
	}
	if src.Connected() {
		t.Error("the source is still attached")
	}
	if r.store.Get().SpotifyClientID != testClientID {
		t.Error("the Client ID was dropped")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !strings.Contains(strings.Join(r.lines, "\n"), "spotify account: disconnected") {
		t.Errorf("log %q", r.lines)
	}
}

func TestDisconnectWithoutAConnectionStillForgetsAStoredLogin(t *testing.T) {
	r := newAcctRig(t, config.Config{SpotifyClientID: testClientID})
	if err := spotifyapi.NewTokenSource(spotifyapi.Endpoints{}, testClientID, r.secrets, nil).Adopt(spotifyapi.Tokens{Refresh: testRefresh}); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Disconnect(); err != nil || r.stored() {
		t.Fatalf("err %v stored %v", err, r.stored())
	}
}

// storeHook is a secret store that runs a function when a secret is deleted.
type storeHook struct {
	secret.Store
	onDelete func()
}

func (s *storeHook) Delete(name string) error {
	if s.onDelete != nil {
		s.onDelete()
	}
	return s.Store.Delete(name)
}

func TestASignInFinishingDuringDisconnectStoresNothing(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	hook := &storeHook{Store: r.secrets}
	r.secrets = hook
	r.a.o.secrets = hook
	release := make(chan struct{})
	r.login = func(ctx context.Context) (spotifyapi.Tokens, error) {
		<-release
		return spotifyapi.Tokens{Access: testAccess, Refresh: testRefresh}, nil
	}
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	// The sign-in completes while the stored login is being removed.
	hook.onDelete = func() {
		close(release)
		r.a.wg.Wait()
	}
	if err := r.a.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if r.stored() || r.a.Status().State != "off" || r.a.Source() != nil {
		t.Fatalf("stored %v status %+v", r.stored(), r.a.Status())
	}
}

func TestAFailedSignInWithANewIDKeepsTheSavedIDAndConnection(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if r.store.Get().SpotifyClientID != testClientID {
		t.Fatalf("the ID was not saved on success: %q", r.store.Get().SpotifyClientID)
	}
	first := r.a.stk
	other := "fedcba9876543210fedcba9876543210"
	r.login = func(context.Context) (spotifyapi.Tokens, error) {
		return spotifyapi.Tokens{}, spotifyapi.ErrDenied
	}
	if err := r.a.Begin(other); !errors.Is(err, spotifyapi.ErrDenied) {
		t.Fatalf("err = %v", err)
	}
	if r.store.Get().SpotifyClientID != testClientID || r.a.stk != first || !r.stored() {
		t.Fatal("a failed sign-in changed the saved ID or the connection")
	}
	// Success replaces both.
	r.login = func(context.Context) (spotifyapi.Tokens, error) {
		return spotifyapi.Tokens{Access: testAccess, Refresh: testRefresh}, nil
	}
	if err := r.a.Begin(other); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if r.store.Get().SpotifyClientID != other || r.a.stk == first || r.a.stk.clientID != other {
		t.Fatal("a successful sign-in did not replace the ID and the connection")
	}
}

func TestACancelledSignInWithANewIDSavesNothing(t *testing.T) {
	r := newAcctRig(t, config.Config{SpotifyClientID: testClientID})
	r.login = func(ctx context.Context) (spotifyapi.Tokens, error) {
		<-ctx.Done()
		return spotifyapi.Tokens{}, ctx.Err()
	}
	if err := r.a.Begin("fedcba9876543210fedcba9876543210"); err != nil {
		t.Fatal(err)
	}
	r.a.Cancel()
	r.a.wg.Wait()
	if r.store.Get().SpotifyClientID != testClientID {
		t.Fatalf("saved %q", r.store.Get().SpotifyClientID)
	}
}

func TestASecondBeginWithAnotherIDSupersedesTheFirst(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	var mu sync.Mutex
	var ids []string
	r.a.o.login = func(ctx context.Context, _ spotifyapi.Endpoints, id string, _ func(string) error) (spotifyapi.Tokens, error) {
		mu.Lock()
		ids = append(ids, id)
		first := len(ids) == 1
		mu.Unlock()
		if first {
			<-ctx.Done()
			return spotifyapi.Tokens{}, ctx.Err()
		}
		return spotifyapi.Tokens{Access: testAccess, Refresh: testRefresh}, nil
	}
	other := "fedcba9876543210fedcba9876543210"
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Begin(testClientID); err != nil { // the same ID: left alone
		t.Fatal(err)
	}
	mu.Lock()
	if len(ids) != 1 {
		t.Fatalf("the same ID started %d sign-ins", len(ids))
	}
	mu.Unlock()
	if err := r.a.Begin(other); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if r.store.Get().SpotifyClientID != other {
		t.Fatalf("saved %q", r.store.Get().SpotifyClientID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 2 || ids[1] != other {
		t.Fatalf("ids %v", ids)
	}
}

func TestBeginAfterCloseStartsNothing(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	r.a.Close()
	if err := r.a.Begin(testClientID); err == nil {
		t.Fatal("a sign-in started after Close")
	}
}

func TestAnotherClientIDGetsItsOwnConnection(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	first := r.a.stk
	other := strings.ToUpper(testClientID)
	if err := r.a.Begin(other); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	if r.a.stk == first || r.a.stk.clientID != other {
		t.Error("the old connection was kept for a new Client ID")
	}
	if r.restarts.Load() != 1 {
		t.Errorf("restarts = %d; the source is the same one", r.restarts.Load())
	}
}

func TestWrapPlayerAddsTheConnectionOnceItExists(t *testing.T) {
	var sys = stubPlayer{}
	r := newAcctRig(t, config.Config{SpotifyMode: config.ModeAccount})
	l := testLink(t)
	_, _ = l.store.Update(func(c *config.Config) { c.SpotifyMode = config.ModeAccount })
	if got := l.wrapPlayer(sys, r.a); got != sys {
		t.Fatal("wrapped with no connection")
	}
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.waitState(t, "connected")
	got := l.wrapPlayer(sys, r.a)
	if got == sys {
		t.Fatal("not wrapped once connected")
	}
	_ = got.Close()
}

func TestSpotifyPageAllowsOnlyTheDashboardAndTheSignInHost(t *testing.T) {
	for u, want := range map[string]bool{
		"https://developer.spotify.com/dashboard":            true,
		"https://accounts.spotify.com/authorize?client_id=x": true,
		"https://developer.spotify.com/dashboard/":           false,
		"http://accounts.spotify.com/authorize":              false,
		"https://accounts.spotify.com.evil.example/":         false,
		"https://user@accounts.spotify.com/":                 false,
		"https://example.com/":                               false,
		"file:///C:/Windows/System32/calc.exe":               false,
		"":                                                   false,
	} {
		if got := spotifyPage(u); got != want {
			t.Errorf("spotifyPage(%q) = %v, want %v", u, got, want)
		}
	}
}

// slowPort stands in for the sign-in listener: a login holds the port until it
// has seen its context end and been let go by release.
type slowPort struct {
	mu      sync.Mutex
	holding bool
	release chan struct{}
}

func (p *slowPort) login(ctx context.Context) (spotifyapi.Tokens, error) {
	p.mu.Lock()
	if p.holding {
		p.mu.Unlock()
		return spotifyapi.Tokens{}, fmt.Errorf("%w: bind", spotifyapi.ErrPortBusy)
	}
	p.holding = true
	p.mu.Unlock()
	<-ctx.Done()
	<-p.release // closing the listener takes its time
	p.mu.Lock()
	p.holding = false
	p.mu.Unlock()
	return spotifyapi.Tokens{}, ctx.Err()
}

func TestStartAgainWaitsForTheCancelledSignInToLetGoOfThePort(t *testing.T) {
	r := newAcctRig(t, config.Config{})
	p := &slowPort{release: make(chan struct{})}
	r.login = p.login
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.a.Cancel()
	result := make(chan error, 1)
	go func() { result <- r.a.Begin(testClientID) }()
	select {
	case err := <-result:
		t.Fatalf("Begin did not wait for the old listener to close: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// The second attempt must now find the port free: let the old one go, and
	// make the new login wait for a cancel so that it stays under way.
	close(p.release)
	if err := <-result; err != nil {
		t.Fatalf("Begin = %v", err)
	}
	if st := r.a.Status(); st.State != "waiting" {
		t.Fatalf("%+v", st)
	}
}

func TestStartAgainGivesUpOnASignInThatNeverLetsGo(t *testing.T) {
	old := loginCloseWait
	loginCloseWait = 50 * time.Millisecond
	t.Cleanup(func() { loginCloseWait = old })
	r := newAcctRig(t, config.Config{})
	p := &slowPort{release: make(chan struct{})}
	t.Cleanup(func() { close(p.release) }) // runs before the rig closes the account
	r.login = p.login
	if err := r.a.Begin(testClientID); err != nil {
		t.Fatal(err)
	}
	r.a.Cancel()
	if err := r.a.Begin(testClientID); !errors.Is(err, spotifyapi.ErrPortBusy) {
		t.Fatalf("Begin = %v, want the port-busy outcome", err)
	}
}

// TestNoRequestToSpotifyOutsideDevApp runs a real account with a stored login
// against a server that counts every request, with the game linked: in Native
// and in Spicetify mode nothing is asked, token refresh included; in Dev App
// mode the requests start.
func TestNoRequestToSpotifyOutsideDevApp(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"a","expires_in":3600,"token_type":"Bearer"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"), config.Config{SpotifyClientID: testClientID, SpotifyMode: config.ModeNative})
	secrets := secret.NewMemory()
	ep := spotifyapi.Endpoints{Accounts: srv.URL, API: srv.URL}
	// A stored login with no access token: the first read has to refresh it.
	if err := spotifyapi.NewTokenSource(ep, testClientID, secrets, nil).Adopt(spotifyapi.Tokens{Refresh: testRefresh}); err != nil {
		t.Fatal(err)
	}
	a := newSpotifyAccount(accountOptions{
		store: store, secrets: secrets, ep: ep,
		linked:  func() bool { return true },
		open:    func(string) error { return nil },
		restart: func() {},
	})
	t.Cleanup(a.Close)
	a.Start()
	if a.Source() == nil {
		t.Fatal("the stored login was not picked up")
	}
	for _, mode := range []string{config.ModeNative, config.ModeSpicetify} {
		_, _ = store.Update(func(c *config.Config) { c.SpotifyMode = mode })
		a.Nudge() // a player change would wake the feed; it must still ask nothing
		time.Sleep(2500 * time.Millisecond)
		if n := requests.Load(); n != 0 {
			t.Fatalf("mode %s: %d requests reached Spotify's servers", mode, n)
		}
	}
	_, _ = store.Update(func(c *config.Config) { c.SpotifyMode = config.ModeAccount })
	deadline := time.Now().Add(5 * time.Second)
	for requests.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if requests.Load() == 0 {
		t.Fatal("no request after switching to Dev App")
	}
}
