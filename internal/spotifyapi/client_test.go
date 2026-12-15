package spotifyapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tid1 = "4uLU6hMCjMI75M1A2tKUQC" // 22 characters
	tid2 = "0VjIjW4GlUZAMYd2vXMi3b"
)

type seen struct {
	Method, Path, Auth, Body string
	Query                    url.Values
}

// fakeAPI answers with whatever reply says and records every request.
type fakeAPI struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []seen
	reply func(n int, r *http.Request) (status int, header map[string]string, body string)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, seen{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b), r.URL.Query()})
		n := len(f.reqs)
		f.mu.Unlock()
		status, hdr, body := f.reply(n, r)
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) requests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.reqs...)
}

func (f *fakeAPI) answer(status int, body string) {
	f.reply = func(int, *http.Request) (int, map[string]string, string) { return status, nil, body }
}

// newTestClient returns a client signed in with the access token "tok-1".
func newTestClient(t *testing.T, api *fakeAPI) (*Client, *fakeAccounts, *clock) {
	t.Helper()
	acc := newFakeAccounts(t)
	ts, _, clk := newSource(t, acc, "stored-refresh")
	if err := ts.Adopt(Tokens{Access: "tok-1", Refresh: "stored-refresh", Expires: clk.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ep := acc.endpoints()
	ep.API = api.srv.URL
	return NewClient(ep, ts, clk.now), acc, clk
}

var bg = context.Background()

func TestBearerGoesOnlyToTheAPIHost(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"id":"u","display_name":"Me"}`)
	img := newFakeAPI(t)
	img.answer(200, "PNGDATA")
	c, _, _ := newTestClient(t, api)
	c.imageOK = func(raw string) bool { return strings.HasPrefix(raw, img.srv.URL) }

	if _, err := c.Me(bg); err != nil {
		t.Fatal(err)
	}
	if got := api.requests()[0].Auth; got != "Bearer tok-1" {
		t.Fatalf("API Authorization = %q", got)
	}
	b, err := c.Image(bg, img.srv.URL+"/image/x")
	if err != nil || string(b) != "PNGDATA" {
		t.Fatalf("Image = %q, %v", b, err)
	}
	if got := img.requests()[0].Auth; got != "" {
		t.Fatalf("the image host received Authorization %q", got)
	}
}

func TestAllowedImageURL(t *testing.T) {
	for _, u := range []string{
		"https://i.scdn.co/image/x",
		"https://mosaic.scdn.co/640/x",
		"https://image-cdn-fa.spotifycdn.com/image/x",
	} {
		if !AllowedImageURL(u) {
			t.Errorf("%s refused", u)
		}
	}
	for _, u := range []string{
		"http://i.scdn.co/x",
		"https://i.scdn.co.evil.example/x",
		"https://evil.example/i.scdn.co",
		"https://image-cdn-fa.spotifycdn.com.evil.example/x",
		"https://image-cdn-abc.spotifycdn.com/x",
		"https://api.spotify.com/v1/me",
		"https://image-cdn-FA.spotifycdn.com/x",
		"https://image-cdn-f1.spotifycdn.com/x",
		"https://user@i.scdn.co/x",
		"https://i.scdn.co:8443/x",
		"https://i.scdn.co@evil.example/",
		"https://i.scdn.co./x",
		"https://I.SCDN.CO/x",
		"https://i.scdn.cо/x",
		"https://x@evil.example\\@i.scdn.co/x",
		"",
	} {
		if AllowedImageURL(u) {
			t.Errorf("%s allowed", u)
		}
	}
}

func TestImageHostMustBeAllowed(t *testing.T) {
	img := newFakeAPI(t)
	img.answer(200, "x")
	api := newFakeAPI(t)
	c, _, _ := newTestClient(t, api)
	if _, err := c.Image(bg, img.srv.URL+"/a.png"); err == nil {
		t.Fatal("an image on another host was fetched")
	}
	if n := len(img.requests()); n != 0 {
		t.Fatalf("%d requests reached the refused host", n)
	}
}

func Test401RefreshesAndRetriesOnce(t *testing.T) {
	api := newFakeAPI(t)
	api.reply = func(_ int, r *http.Request) (int, map[string]string, string) {
		if r.Header.Get("Authorization") == "Bearer tok-2" {
			return 200, nil, `{"id":"u"}`
		}
		return 401, nil, `{"error":{"status":401,"message":"The access token expired"}}`
	}
	c, acc, _ := newTestClient(t, api)
	acc.respond(200, `{"access_token":"tok-2","expires_in":3600}`)
	p, err := c.Me(bg)
	if err != nil || p.ID != "u" {
		t.Fatalf("Me = %+v, %v", p, err)
	}
	if n := len(api.requests()); n != 2 {
		t.Fatalf("%d requests, want 2", n)
	}

	// A second 401 is an error, after exactly two requests.
	api2 := newFakeAPI(t)
	api2.answer(401, `{"error":{"status":401}}`)
	c2, acc2, _ := newTestClient(t, api2)
	acc2.respond(200, `{"access_token":"tok-2","expires_in":3600}`)
	if _, err := c2.Me(bg); err == nil || errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if n := len(api2.requests()); n != 2 {
		t.Fatalf("%d requests, want exactly 2", n)
	}
}

func TestSignInNeededPassesThrough(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{}`)
	acc := newFakeAccounts(t)
	ts, _, clk := newSource(t, acc, "")
	ep := acc.endpoints()
	ep.API = api.srv.URL
	c := NewClient(ep, ts, clk.now)
	if _, err := c.Me(bg); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("err = %v", err)
	}
	if n := len(api.requests()); n != 0 {
		t.Fatalf("%d requests without a login", n)
	}
}

func Test429StopsEveryCallUntilRetryAfter(t *testing.T) {
	api := newFakeAPI(t)
	api.reply = func(n int, _ *http.Request) (int, map[string]string, string) {
		if n == 1 {
			return 429, map[string]string{"Retry-After": "7"}, ``
		}
		return 200, nil, `{"id":"u"}`
	}
	c, _, clk := newTestClient(t, api)
	if _, err := c.Me(bg); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if got, want := c.Blocked(), t0.Add(7*time.Second); !got.Equal(want) {
		t.Fatalf("Blocked = %v, want %v", got, want)
	}
	clk.advance(6 * time.Second)
	for _, call := range []func() error{
		func() error { _, err := c.Me(bg); return err },
		func() error { return c.Pause(bg, "") },
		func() error { _, err := c.Playback(bg); return err },
	} {
		if err := call(); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v while blocked", err)
		}
	}
	if n := len(api.requests()); n != 1 {
		t.Fatalf("%d requests while blocked, want 1", n)
	}
	clk.advance(time.Second)
	if !c.Blocked().IsZero() {
		t.Fatal("still blocked after the window")
	}
	if _, err := c.Me(bg); err != nil {
		t.Fatalf("err = %v after the window", err)
	}
}

func Test429WithoutRetryAfterStillPauses(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(429, ``)
	c, _, _ := newTestClient(t, api)
	_ = c.Pause(bg, "")
	if c.Blocked().IsZero() {
		t.Fatal("no pause recorded")
	}
}

func TestPlaybackNoContentIsNil(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(204, ``)
	c, _, _ := newTestClient(t, api)
	p, err := c.Playback(bg)
	if err != nil || p != nil {
		t.Fatalf("Playback = %+v, %v", p, err)
	}
}

func TestResponseOverTheCapIsRefused(t *testing.T) {
	api := newFakeAPI(t)
	api.answer(200, `{"id":"`+strings.Repeat("a", maxJSONResponse)+`"}`)
	c, _, _ := newTestClient(t, api)
	if _, err := c.Me(bg); err == nil {
		t.Fatal("a response over the limit was accepted")
	}

	img := newFakeAPI(t)
	img.answer(200, strings.Repeat("a", 2<<20+1))
	c.imageOK = func(string) bool { return true }
	if _, err := c.Image(bg, img.srv.URL+"/x"); err == nil {
		t.Fatal("an image over 2 MiB was accepted")
	}
	img.answer(200, strings.Repeat("a", 2<<20))
	if b, err := c.Image(bg, img.srv.URL+"/x"); err != nil || len(b) != 2<<20 {
		t.Fatalf("an image of exactly 2 MiB: %d, %v", len(b), err)
	}
}

func TestRedirectIsRefused(t *testing.T) {
	target := newFakeAPI(t)
	target.answer(200, `{"id":"u"}`)
	api := newFakeAPI(t)
	api.reply = func(int, *http.Request) (int, map[string]string, string) {
		return 302, map[string]string{"Location": target.srv.URL + "/me"}, ``
	}
	c, _, _ := newTestClient(t, api)
	_, err := c.Me(bg)
	if err == nil {
		t.Fatal("a redirect was followed")
	}
	if n := len(target.requests()); n != 0 {
		t.Fatalf("%d requests reached the redirect target", n)
	}
	if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "tok-1") {
		t.Fatalf("error leaks: %v", err)
	}

	c.imageOK = func(string) bool { return true }
	if _, err := c.Image(bg, api.srv.URL+"/x"); err == nil {
		t.Fatal("an image redirect was followed")
	}
	if n := len(target.requests()); n != 0 {
		t.Fatalf("%d requests reached the redirect target", n)
	}
}

func TestRetryAfterIsReadSafely(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"7":                    7 * time.Second,
		" 12 ":                 12 * time.Second,
		"":                     defaultPause,
		"soon":                 defaultPause,
		"-5":                   defaultPause,
		"86401":                maxPause,
		"10000000000":          maxPause,
		"9223372036854775807":  maxPause,
		"99999999999999999999": defaultPause,
	} {
		c := &Client{now: func() time.Time { return base }}
		c.pause(header)
		if got := c.Blocked().Sub(base); got != want {
			t.Errorf("Retry-After %q: paused for %v, want %v", header, got, want)
		}
	}
}
