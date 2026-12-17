package spotifyapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const testClientID = "0123456789abcdef0123456789abcdef"

// fakeAccounts stands in for Spotify's accounts service. It records every
// token request and answers each with the configured status and body, or with
// a normal token response when the body is empty.
type fakeAccounts struct {
	srv *httptest.Server

	mu     sync.Mutex
	forms  []url.Values
	status int
	body   string
	delay  time.Duration
}

func newFakeAccounts(t *testing.T) *fakeAccounts {
	t.Helper()
	f := &fakeAccounts{status: http.StatusOK}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/token" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.forms = append(f.forms, r.PostForm)
		status, body, delay := f.status, f.body, f.delay
		f.mu.Unlock()
		time.Sleep(delay)
		if body == "" {
			body = `{"access_token":"access-1","token_type":"Bearer","expires_in":3600,"refresh_token":"refresh-1","scope":"x"}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAccounts) endpoints() Endpoints {
	return Endpoints{Accounts: f.srv.URL, API: f.srv.URL}
}

func (f *fakeAccounts) respond(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *fakeAccounts) requests() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.forms...)
}

// testListener makes Login listen on an ephemeral loopback port and returns a
// channel that receives the address it chose.
func testListener(t *testing.T) <-chan string {
	t.Helper()
	oldAddr, oldHook := listenAddr, listening
	addrs := make(chan string, 1)
	listenAddr = "127.0.0.1:0"
	listening = func(a net.Addr) { addrs <- a.String() }
	t.Cleanup(func() { listenAddr, listening = oldAddr, oldHook })
	return addrs
}

type loginResult struct {
	tok Tokens
	err error
}

// loginRun is one Login in flight: the consent URL it handed to open, the
// address it listens on and, once finished, its result.
type loginRun struct {
	consent *url.URL
	addr    string
	done    chan loginResult
}

func startLogin(t *testing.T, ctx context.Context, ep Endpoints) *loginRun {
	t.Helper()
	addrs := testListener(t)
	urls := make(chan string, 1)
	run := &loginRun{done: make(chan loginResult, 1)}
	go func() {
		tok, err := Login(ctx, ep, testClientID, func(u string) error { urls <- u; return nil })
		run.done <- loginResult{tok, err}
	}()
	select {
	case run.addr = <-addrs:
	case <-time.After(5 * time.Second):
		t.Fatal("Login never listened")
	}
	select {
	case raw := <-urls:
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("consent URL: %v", err)
		}
		run.consent = u
	case <-time.After(5 * time.Second):
		t.Fatal("Login never opened the consent page")
	}
	return run
}

func (r *loginRun) state() string { return r.consent.Query().Get("state") }

func (r *loginRun) wait(t *testing.T) loginResult {
	t.Helper()
	select {
	case res := <-r.done:
		return res
	case <-time.After(5 * time.Second):
		t.Fatal("Login did not return")
		return loginResult{}
	}
}

func (r *loginRun) get(t *testing.T, pathAndQuery string) int {
	t.Helper()
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + r.addr + pathAndQuery)
	if err != nil {
		t.Fatalf("GET %s: %v", pathAndQuery, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestLoginExchangesTheCode(t *testing.T) {
	acc := newFakeAccounts(t)
	run := startLogin(t, context.Background(), acc.endpoints())

	if run.consent.Path != "/authorize" || !strings.HasPrefix(run.consent.String(), acc.srv.URL) {
		t.Fatalf("consent URL = %s", run.consent)
	}
	q := run.consent.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != RedirectURI || q.Get("client_id") != testClientID {
		t.Fatalf("consent query = %v", q)
	}
	if got, want := q.Get("scope"), strings.Join(Scopes, " "); got != want {
		t.Fatalf("scope = %q, want %q", got, want)
	}
	if len(run.state()) < 32 {
		t.Fatalf("state %q is shorter than 32 characters", run.state())
	}

	if code := run.get(t, "/callback?code=the-code&state="+url.QueryEscape(run.state())); code != http.StatusOK {
		t.Fatalf("callback status = %d", code)
	}
	res := run.wait(t)
	if res.err != nil {
		t.Fatalf("Login: %v", res.err)
	}
	if res.tok.Access != "access-1" || res.tok.Refresh != "refresh-1" {
		t.Fatalf("tokens = %+v", res.tok)
	}
	if d := time.Until(res.tok.Expires); d < 3500*time.Second || d > 3601*time.Second {
		t.Fatalf("expires in %v", d)
	}

	reqs := acc.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d token requests, want 1", len(reqs))
	}
	form := reqs[0]
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != "the-code" ||
		form.Get("redirect_uri") != RedirectURI || form.Get("client_id") != testClientID {
		t.Fatalf("token request = %v", form)
	}
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	if got := base64.RawURLEncoding.EncodeToString(sum[:]); got != q.Get("code_challenge") {
		t.Fatalf("challenge %q does not match the verifier (%q)", q.Get("code_challenge"), got)
	}
	if len(form.Get("code_verifier")) < 43 {
		t.Fatalf("verifier is too short: %d", len(form.Get("code_verifier")))
	}
}

func TestCallbackWithWrongStateIsRefused(t *testing.T) {
	acc := newFakeAccounts(t)
	run := startLogin(t, context.Background(), acc.endpoints())

	if code := run.get(t, "/callback?code=x&state=wrong"); code != http.StatusBadRequest {
		t.Fatalf("wrong state: status %d, want 400", code)
	}
	if code := run.get(t, "/callback?code=x"); code != http.StatusBadRequest {
		t.Fatalf("no state: status %d, want 400", code)
	}
	if n := len(acc.requests()); n != 0 {
		t.Fatalf("the token endpoint was called %d times for a bad state", n)
	}
	if code := run.get(t, "/callback?code=x&state="+url.QueryEscape(run.state())); code != http.StatusOK {
		t.Fatalf("correct callback: status %d", code)
	}
	if res := run.wait(t); res.err != nil {
		t.Fatalf("Login: %v", res.err)
	}
}

func TestCallbackOtherPathsAre404(t *testing.T) {
	acc := newFakeAccounts(t)
	run := startLogin(t, context.Background(), acc.endpoints())
	for _, p := range []string{"/", "/callback/", "/favicon.ico", "/admin?code=x&state=" + run.state()} {
		if code := run.get(t, p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
	run.get(t, "/callback?code=x&state="+url.QueryEscape(run.state()))
	run.wait(t)
}

func TestCallbackServesOnlyOnce(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.mu.Lock()
	acc.delay = 300 * time.Millisecond
	acc.mu.Unlock()
	run := startLogin(t, context.Background(), acc.endpoints())
	cb := "/callback?code=x&state=" + url.QueryEscape(run.state())
	if code := run.get(t, cb); code != http.StatusOK {
		t.Fatalf("first callback: %d", code)
	}
	c := &http.Client{Timeout: time.Second}
	if resp, err := c.Get("http://" + run.addr + cb); err == nil {
		resp.Body.Close()
		t.Fatal("the listener still answers after the callback")
	}
	if res := run.wait(t); res.err != nil {
		t.Fatalf("Login: %v", res.err)
	}
	if n := len(acc.requests()); n != 1 {
		t.Fatalf("%d token requests, want 1", n)
	}
}

func TestLoginDenied(t *testing.T) {
	acc := newFakeAccounts(t)
	run := startLogin(t, context.Background(), acc.endpoints())
	run.get(t, "/callback?error=access_denied&state="+url.QueryEscape(run.state()))
	res := run.wait(t)
	if !errors.Is(res.err, ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", res.err)
	}
	if n := len(acc.requests()); n != 0 {
		t.Fatalf("%d token requests after a denial", n)
	}
}

func TestLoginTimesOut(t *testing.T) {
	acc := newFakeAccounts(t)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	run := startLogin(t, ctx, acc.endpoints())
	res := run.wait(t)
	if !errors.Is(res.err, ErrTimedOut) {
		t.Fatalf("err = %v, want ErrTimedOut", res.err)
	}
	if conn, err := net.DialTimeout("tcp", run.addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("the listener is still open after Login returned")
	}
}

func TestLoginCancelledIsNotATimeout(t *testing.T) {
	acc := newFakeAccounts(t)
	ctx, cancel := context.WithCancel(context.Background())
	run := startLogin(t, ctx, acc.endpoints())
	cancel()
	res := run.wait(t)
	if !errors.Is(res.err, context.Canceled) || errors.Is(res.err, ErrTimedOut) {
		t.Fatalf("err = %v, want context.Canceled", res.err)
	}
}

func TestLoginOpenFailureClosesTheListener(t *testing.T) {
	acc := newFakeAccounts(t)
	addrs := testListener(t)
	_, err := Login(context.Background(), acc.endpoints(), testClientID, func(string) error { return errors.New("no browser") })
	if err == nil || !strings.Contains(err.Error(), "no browser") {
		t.Fatalf("err = %v", err)
	}
	if conn, derr := net.DialTimeout("tcp", <-addrs, time.Second); derr == nil {
		conn.Close()
		t.Fatal("the listener is still open")
	}
}

func TestLoginRejectsAMalformedClientID(t *testing.T) {
	acc := newFakeAccounts(t)
	called := false
	_, err := Login(context.Background(), acc.endpoints(), "short", func(string) error { called = true; return nil })
	if !errors.Is(err, ErrBadClient) || called {
		t.Fatalf("err = %v, open called = %v", err, called)
	}
}

func TestLoginBadClientFromTokenEndpoint(t *testing.T) {
	acc := newFakeAccounts(t)
	acc.respond(http.StatusBadRequest, `{"error":"invalid_client","error_description":"Invalid client"}`)
	run := startLogin(t, context.Background(), acc.endpoints())
	run.get(t, "/callback?code=x&state="+url.QueryEscape(run.state()))
	if res := run.wait(t); !errors.Is(res.err, ErrBadClient) {
		t.Fatalf("err = %v, want ErrBadClient", res.err)
	}
}

func TestLoginPortBusy(t *testing.T) {
	hold, err := net.Listen("tcp", listenAddr)
	if err != nil {
		t.Skipf("port is held by another process: %v", err)
	}
	defer hold.Close()
	acc := newFakeAccounts(t)
	_, err = Login(context.Background(), acc.endpoints(), testClientID, func(string) error { return nil })
	if !errors.Is(err, ErrPortBusy) {
		t.Fatalf("err = %v, want ErrPortBusy", err)
	}
}

func TestListenerIsLoopbackOnly(t *testing.T) {
	probe, err := net.Listen("tcp", listenAddr)
	if err != nil {
		t.Skipf("port is held by another process: %v", err)
	}
	probe.Close()

	oldHook := listening
	addrs := make(chan string, 1)
	listening = func(a net.Addr) { addrs <- a.String() }
	t.Cleanup(func() { listening = oldHook })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _ = Login(ctx, Endpoints{Accounts: "http://127.0.0.1:1"}, testClientID, func(string) error { return nil })
	select {
	case got := <-addrs:
		if got != "127.0.0.1:47620" {
			t.Fatalf("listener address = %s, want 127.0.0.1:47620", got)
		}
	default:
		t.Skip("the port was taken between the check and the login")
	}
}

func TestValidClientID(t *testing.T) {
	for s, want := range map[string]bool{
		testClientID:                  true,
		strings.ToUpper(testClientID): true,
		"":                            false,
		testClientID[:31]:             false,
		testClientID + "0":            false,
		strings.Repeat("g", 32):       false,
		testClientID[:31] + " ":       false,
		strings.Repeat("a", 31) + "é": false,
	} {
		if got := ValidClientID(s); got != want {
			t.Errorf("ValidClientID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestCallbackPageNamesTheProgram(t *testing.T) {
	if !strings.Contains(callbackPage, "<title>Ikuya Addons Companion</title>") ||
		!strings.Contains(callbackPage, "go back to Ikuya Addons Companion.") {
		t.Errorf("page = %q", callbackPage)
	}
}
