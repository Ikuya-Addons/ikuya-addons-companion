package lyrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL)
	t.Cleanup(c.Close)
	return c
}

func TestLookupSendsOnlyTheSongAndAnonymousHeaders(t *testing.T) {
	var got *http.Request
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		_, _ = w.Write([]byte(`{"instrumental":false,"plainLyrics":"x","syncedLyrics":"[00:01.00]x"}`))
	})
	_, err := c.Lookup(context.Background(), Query{Artist: "Beyoncé & Co", Title: "Déjà vu?", Album: "LP", DurationSec: 215})
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.Path != "/api/get" {
		t.Fatalf("request %s %s", got.Method, got.URL)
	}
	want := url.Values{"artist_name": {"Beyoncé & Co"}, "track_name": {"Déjà vu?"}, "album_name": {"LP"}, "duration": {"215"}}
	if q := got.URL.Query(); q.Encode() != want.Encode() {
		t.Fatalf("query %v", q)
	}
	if got.Header.Get("User-Agent") != "IkuyaAddonCompanion" {
		t.Fatalf("user agent %q", got.Header.Get("User-Agent"))
	}
	for name := range got.Header {
		switch name {
		case "User-Agent", "Accept", "Accept-Encoding":
		default:
			t.Errorf("unexpected header %s", name)
		}
	}
}

func TestLookupOmitsAnEmptyAlbumAndUnknownLength(t *testing.T) {
	var q url.Values
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query()
		http.NotFound(w, r)
	})
	_, _ = c.Lookup(context.Background(), Query{Artist: "A", Title: "T"})
	if q.Has("album_name") || q.Has("duration") || q.Get("artist_name") != "A" || q.Get("track_name") != "T" {
		t.Fatalf("query %v", q)
	}
}

func TestLookupAnswers(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   []protocol.LyricLine
		none   bool // the error says the song has no lyrics
		fail   bool // some other error
	}{
		{"synced is preferred", 200, `{"plainLyrics":"p1\np2","syncedLyrics":"[ar:x]\n[00:02.00]b\n[00:01.00]a"}`,
			[]protocol.LyricLine{L(1000, "a"), L(2000, "b")}, false, false},
		{"plain when there is no synced text", 200, `{"plainLyrics":"p1\n\np2","syncedLyrics":null}`,
			[]protocol.LyricLine{L(0, "p1"), L(0, ""), L(0, "p2")}, false, false},
		{"plain when the synced text has no lines", 200, `{"plainLyrics":"p1","syncedLyrics":"[ar:x]\n[00:01.00]♪"}`,
			[]protocol.LyricLine{L(0, "p1")}, false, false},
		{"instrumental", 200, `{"instrumental":true,"plainLyrics":"x","syncedLyrics":"[00:01.00]x"}`, nil, true, false},
		{"both empty", 200, `{"plainLyrics":"","syncedLyrics":""}`, nil, true, false},
		{"not found", 404, `{"code":404}`, nil, true, false},
		{"server error", 500, `oops`, nil, false, true},
		{"rate limited", 429, ``, nil, false, true},
		{"not json", 200, `<html>`, nil, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			})
			got, err := cl.Lookup(context.Background(), Query{Artist: "A", Title: "T"})
			switch {
			case c.none && !errors.Is(err, media.ErrNoLyrics):
				t.Fatalf("error %v, want no lyrics", err)
			case c.fail && (err == nil || errors.Is(err, media.ErrNoLyrics)):
				t.Fatalf("error %v, want a failure", err)
			case !c.none && !c.fail && err != nil:
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
		})
	}
}

func TestLookupReadsAtMost256KiB(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"plainLyrics":"`))
		_, _ = w.Write([]byte(strings.Repeat("a", 300<<10)))
		_, _ = w.Write([]byte(`"}`))
	})
	if _, err := c.Lookup(context.Background(), Query{Artist: "A", Title: "T"}); err == nil || errors.Is(err, media.ErrNoLyrics) {
		t.Fatalf("an oversized answer gave %v", err)
	}
}

func TestLookupTimesOutAndCanBeCancelled(t *testing.T) {
	release := make(chan struct{})
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := c.Lookup(ctx, Query{Artist: "A", Title: "T"}); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if c.hc.Timeout != 5*time.Second {
		t.Fatalf("timeout %v", c.hc.Timeout)
	}
}

func TestLookupRedirects(t *testing.T) {
	var other atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other.Add(1)
		_, _ = w.Write([]byte(`{"plainLyrics":"x"}`))
	}))
	t.Cleanup(elsewhere.Close)
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/get":
			http.Redirect(w, r, "/api/moved?"+r.URL.RawQuery, http.StatusFound)
		case "/api/moved":
			_, _ = w.Write([]byte(`{"plainLyrics":"same host"}`))
		}
	})
	if lines, err := c.Lookup(context.Background(), Query{Artist: "A", Title: "T"}); err != nil || len(lines) != 1 {
		t.Fatalf("a redirect within the host: %v %v", lines, err)
	}
	away := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/api/get", http.StatusFound)
	})
	if _, err := away.Lookup(context.Background(), Query{Artist: "A", Title: "T"}); err == nil || errors.Is(err, media.ErrNoLyrics) {
		t.Fatalf("a redirect to another host: %v", err)
	}
	if other.Load() != 0 {
		t.Fatal("the other host was asked")
	}
}

func TestClientSendsNoCookies(t *testing.T) {
	var cookies int
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		cookies += len(r.Cookies())
		http.SetCookie(w, &http.Cookie{Name: "a", Value: "b"})
		_, _ = w.Write([]byte(`{"plainLyrics":"x"}`))
	})
	for range 2 {
		if _, err := c.Lookup(context.Background(), Query{Artist: "A", Title: "T"}); err != nil {
			t.Fatal(err)
		}
	}
	if cookies != 0 {
		t.Fatalf("%d cookies sent back", cookies)
	}
}
