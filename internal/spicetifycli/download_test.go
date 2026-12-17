package spicetifycli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const relPath = "/spicetify/cli/releases/download/v1.0.0/"

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func newDL(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	useInsecure(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{}, srv
}

func TestDownloadHappyPath(t *testing.T) {
	body := bytes.Repeat([]byte("zipdata-"), 5000)
	var seen http.Request
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) { seen = *r; w.Write(body) })
	dest := filepath.Join(t.TempDir(), "cli.zip")
	var lastDone, lastTotal int64
	a := Asset{Name: "cli.zip", URL: srv.URL + relPath + "cli.zip", SHA256: sha(body), Size: int64(len(body))}
	err := c.Download(context.Background(), a, "spicetify/cli", dest, 1<<20, func(d, tot int64) { lastDone, lastTotal = d, tot })
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, body) {
		t.Fatal("content differs")
	}
	if lastDone != int64(len(body)) || lastTotal != int64(len(body)) {
		t.Fatalf("final progress %d/%d", lastDone, lastTotal)
	}
	if seen.Header.Get("User-Agent") != "IkuyaAddonCompanion" || seen.Header.Get("Cookie") != "" || seen.Header.Get("Authorization") != "" {
		t.Fatalf("headers %v", seen.Header)
	}
}

func TestDownloadUpperCaseDigestAccepted(t *testing.T) {
	body := []byte("hello")
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) { w.Write(body) })
	dest := filepath.Join(t.TempDir(), "f")
	a := Asset{URL: srv.URL + relPath + "f", SHA256: strings.ToUpper(sha(body))}
	if err := c.Download(context.Background(), a, "spicetify/cli", dest, 1<<20, nil); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadFailuresLeaveNothing(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 4000)
	var hits atomic.Int32
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/notfound"):
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, "/chunked"):
			w.(http.Flusher).Flush() // no Content-Length
			w.Write(body)
		case strings.HasSuffix(r.URL.Path, "/evil"):
			http.Redirect(w, r, "http://evil.example.invalid/x", http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/loop"):
			http.Redirect(w, r, "/spicetify/cli/releases/download/v1.0.0/loop", http.StatusFound)
		default:
			w.Write(body)
		}
	})
	good := sha(body)
	cases := []struct {
		name  string
		asset Asset
		repo  string
		limit int64
		hits  bool // whether the server may be contacted
	}{
		{"missing digest", Asset{URL: srv.URL + relPath + "a"}, "spicetify/cli", 1 << 20, false},
		{"malformed digest", Asset{URL: srv.URL + relPath + "a", SHA256: "abc"}, "spicetify/cli", 1 << 20, false},
		{"wrong digest", Asset{URL: srv.URL + relPath + "a", SHA256: strings.Repeat("0", 64)}, "spicetify/cli", 1 << 20, true},
		{"over limit (content length)", Asset{URL: srv.URL + relPath + "a", SHA256: good}, "spicetify/cli", 100, true},
		{"over limit (streamed)", Asset{URL: srv.URL + relPath + "chunked", SHA256: good}, "spicetify/cli", 100, true},
		{"url in another repo", Asset{URL: srv.URL + "/evil/cli/releases/download/v1/a", SHA256: good}, "spicetify/cli", 1 << 20, false},
		{"url in the other allowed repo", Asset{URL: srv.URL + "/spicetify/marketplace/releases/download/v1/a", SHA256: good}, "spicetify/cli", 1 << 20, false},
		{"not a release download", Asset{URL: srv.URL + "/spicetify/cli/archive/main.zip", SHA256: good}, "spicetify/cli", 1 << 20, false},
		{"dot dot path", Asset{URL: srv.URL + "/spicetify/cli/releases/download/../../../x", SHA256: good}, "spicetify/cli", 1 << 20, false},
		{"repo not allowed", Asset{URL: srv.URL + "/evil/x/releases/download/v1/a", SHA256: good}, "evil/x", 1 << 20, false},
		{"redirect off GitHub", Asset{URL: srv.URL + relPath + "evil", SHA256: good}, "spicetify/cli", 1 << 20, true},
		{"too many redirects", Asset{URL: srv.URL + relPath + "loop", SHA256: good}, "spicetify/cli", 1 << 20, true},
		{"status", Asset{URL: srv.URL + relPath + "notfound", SHA256: good}, "spicetify/cli", 1 << 20, true},
		{"zero limit", Asset{URL: srv.URL + relPath + "a", SHA256: good}, "spicetify/cli", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits.Store(0)
			dest := filepath.Join(t.TempDir(), "out.zip")
			if err := c.Download(context.Background(), tc.asset, tc.repo, dest, tc.limit, nil); err == nil {
				t.Fatal("expected an error")
			}
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatalf("dest left behind: %v", err)
			}
			if !tc.hits && hits.Load() != 0 {
				t.Fatalf("server contacted %d times for a refused request", hits.Load())
			}
		})
	}
}

func TestDownloadFollowsGitHubStyleRedirect(t *testing.T) {
	body := []byte("payload")
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/asset") {
			http.Redirect(w, r, "/cdn/blob", http.StatusFound)
			return
		}
		w.Write(body)
	})
	dest := filepath.Join(t.TempDir(), "o")
	a := Asset{URL: srv.URL + relPath + "asset", SHA256: sha(body)}
	if err := c.Download(context.Background(), a, "spicetify/cli", dest, 1<<20, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCheckAssetURLStrict(t *testing.T) {
	base := "https://github.com/spicetify/cli/releases/download/v1.0.0/a.zip"
	if err := checkAssetURL(base, "spicetify/cli"); err != nil {
		t.Fatalf("good url refused: %v", err)
	}
	for _, bad := range []string{
		"http://github.com/spicetify/cli/releases/download/v1/a.zip",
		"https://github.com:444/spicetify/cli/releases/download/v1/a.zip",
		"https://user@github.com/spicetify/cli/releases/download/v1/a.zip",
		"https://github.com.evil.com/spicetify/cli/releases/download/v1/a.zip",
		"https://api.github.com/spicetify/cli/releases/download/v1/a.zip",
		"https://github.com/spicetify/cli/releases/download/v1/a.zip?x=1",
		"https://github.com/spicetify/cli/releases/download/v1/a.zip#f",
		"https://github.com/spicetify/cli/releases/download/v1/%2e%2e/a.zip",
		"https://github.com/spicetify/cli/releases/download/v1/../../x",
		"https://github.com/spicetify/cli/releases/download/v1//a.zip",
		"https://github.com/spicetify/cli/releases/download/v1/a%2Fb.zip",
		"https://github.com/spicetify/cli/releases/download/v1/a\\b.zip",
		"https://github.com/spicetify/cli/releases/latest/download/a.zip",
		"https://github.com/spicetify/cli-evil/releases/download/v1/a.zip",
		"https://github.com/spicetify/marketplace/releases/download/v1/a.zip",
		"https://raw.githubusercontent.com/spicetify/cli/releases/download/v1/a.zip",
		"",
	} {
		if err := checkAssetURL(bad, "spicetify/cli"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := checkAssetURL(base, "other/repo"); err == nil {
		t.Error("accepted a repo outside the allowed two")
	}
}

func TestCheckRedirectRules(t *testing.T) {
	mk := func(raw string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, raw, nil)
		return r
	}
	via := func(n int) []*http.Request { return make([]*http.Request, n) }
	for _, ok := range []string{
		"https://github.com/x",
		"https://api.github.com/x",
		"https://objects.githubusercontent.com/x",
		"https://release-assets.githubusercontent.com/x",
		"https://raw.githubusercontent.com/x",
	} {
		if err := checkRedirect(mk(ok), via(1)); err != nil {
			t.Errorf("refused %q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://github.com/x",
		"https://evil.example/x",
		"https://githubusercontent.com/x",
		"https://avatars.githubusercontent.com/x",
		"https://gist.githubusercontent.com/x",
		"https://a.objects.githubusercontent.com/x",
		"https://evilgithubusercontent.com/x",
		"https://github.com.evil.example/x",
		"https://github.com:8443/x",
		"https://u@github.com/x",
		"http://127.0.0.1/x",
	} {
		if err := checkRedirect(mk(bad), via(1)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := checkRedirect(mk("https://github.com/x"), via(maxRedirects+1)); err == nil {
		t.Error("the redirect after the limit was accepted")
	}
	if err := checkRedirect(mk("https://github.com/x"), via(maxRedirects)); err != nil {
		t.Errorf("redirect number %d refused: %v", maxRedirects, err)
	}
}

func TestFetchSmall(t *testing.T) {
	useInsecure(t)
	body := "[ini]\nx=1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != colorINIPath {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &Client{}
	got, err := c.FetchSmall(context.Background(), srv.URL+colorINIPath, 64<<10)
	if err != nil || string(got) != body {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := c.FetchSmall(context.Background(), srv.URL+colorINIPath, 4); err == nil {
		t.Error("over the limit must fail")
	}
	if _, err := c.FetchSmall(context.Background(), srv.URL+"/spicetify/cli/main/resources/color.ini", 64<<10); err == nil {
		t.Error("another path must be refused")
	}
	for _, bad := range []string{
		"https://raw.githubusercontent.com/spicetify/marketplace/main/resources/other.ini",
		"https://raw.githubusercontent.com/spicetify/cli/main/resources/color.ini",
		"https://raw.githubusercontent.com/spicetify/marketplace/main/resources/color.ini?x=1",
		"http://raw.githubusercontent.com/spicetify/marketplace/main/resources/color.ini",
		"https://github.com/spicetify/marketplace/main/resources/color.ini",
	} {
		if _, err := c.FetchSmall(context.Background(), bad, 64<<10); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// stall shortens the idle limit for a test.
func stall(t *testing.T, d time.Duration) {
	t.Helper()
	old := idleTimeout
	idleTimeout = d
	t.Cleanup(func() { idleTimeout = old })
}

func TestDownloadFailsWhenTheBodyStalls(t *testing.T) {
	stall(t, 300*time.Millisecond)
	body := bytes.Repeat([]byte("x"), 1000)
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5000")
		w.Write(body)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	dest := filepath.Join(t.TempDir(), "f")
	a := Asset{URL: srv.URL + relPath + "f", SHA256: sha(body)}
	start := time.Now()
	if err := c.Download(context.Background(), a, "spicetify/cli", dest, 1<<20, nil); err == nil {
		t.Fatal("a stalled download must fail")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("took far longer than the idle limit")
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("dest left behind")
	}
}

func TestDownloadFailsWhenNoHeadersArrive(t *testing.T) {
	stall(t, 300*time.Millisecond)
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	a := Asset{URL: srv.URL + relPath + "f", SHA256: sha(nil)}
	if err := c.Download(context.Background(), a, "spicetify/cli", filepath.Join(t.TempDir(), "f"), 1<<20, nil); err == nil {
		t.Fatal("a server that never answers must fail")
	}
}

func TestDownloadSlowButSteadyIsFine(t *testing.T) {
	stall(t, 400*time.Millisecond)
	body := bytes.Repeat([]byte("y"), 10)
	c, srv := newDL(t, func(w http.ResponseWriter, r *http.Request) {
		for i := range body {
			w.Write(body[i : i+1])
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	})
	a := Asset{URL: srv.URL + relPath + "f", SHA256: sha(body)}
	if err := c.Download(context.Background(), a, "spicetify/cli", filepath.Join(t.TempDir(), "f"), 1<<20, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFetchSmallFailsWhenTheBodyStalls(t *testing.T) {
	useInsecure(t)
	stall(t, 300*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "500")
		w.Write([]byte("[a]\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	if _, err := (&Client{}).FetchSmall(context.Background(), srv.URL+colorINIPath, 64<<10); err == nil {
		t.Fatal("a stalled fetch must fail")
	}
}
