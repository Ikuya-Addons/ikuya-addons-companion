package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	exeName = "wowify-companion.exe"
	zipName = "WoWify-0.2.0.zip"
	fpName  = "WoWify_FullPlayer-0.2.0.zip"
)

var (
	exeBody = bytes.Repeat([]byte("exe-bytes-"), 1000)
	zipBody = bytes.Repeat([]byte("zip-bytes-"), 2000)
	fpBody  = bytes.Repeat([]byte("full-player-"), 500)
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// testKey signs the checksums the test server hands out; otherKey is a
// stranger's.
var (
	testKey  = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	otherKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
)

type dlServer struct {
	checksums string
	signature string // served as checksums.txt.sig; empty: testKey's signature of checksums
	mu        sync.Mutex
	requests  []*http.Request
	slow      chan struct{}
	chunked   bool // send the zip without a Content-Length
}

func (d *dlServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests = append(d.requests, r)
	d.mu.Unlock()
	switch r.URL.Path {
	case "/dl/checksums.txt":
		w.Write([]byte(d.checksums))
	case "/dl/checksums.txt.sig":
		sig := d.signature
		if sig == "" {
			sig = Sign(testKey, []byte(d.checksums))
		}
		w.Write([]byte(sig))
	case "/dl/" + exeName:
		w.Header().Set("Content-Length", strconv.Itoa(len(exeBody)))
		w.Write(exeBody)
	case "/dl/" + fpName:
		w.Header().Set("Content-Length", strconv.Itoa(len(fpBody)))
		w.Write(fpBody)
	case "/dl/" + zipName:
		if !d.chunked {
			w.Header().Set("Content-Length", strconv.Itoa(len(zipBody)))
		} else {
			w.(http.Flusher).Flush()
		}
		if d.slow != nil {
			w.(http.Flusher).Flush()
			<-d.slow
		}
		w.Write(zipBody)
	default:
		http.NotFound(w, r)
	}
}

func goodChecksums() string {
	return sum(exeBody) + "  " + exeName + "\n" + sum(zipBody) + "  " + zipName + "\n"
}

func release(c *Client) Release {
	return Release{Version: "0.2.0", AddonVersion: "0.2.0", Assets: map[string]string{
		exeName:             c.BaseURL + "/dl/" + exeName,
		zipName:             c.BaseURL + "/dl/" + zipName,
		fpName:              c.BaseURL + "/dl/" + fpName,
		"checksums.txt":     c.BaseURL + "/dl/checksums.txt",
		"checksums.txt.sig": c.BaseURL + "/dl/checksums.txt.sig",
	}}
}

// sized fills in the asset sizes the way a release listing would.
func sized(r Release) Release {
	r.Sizes = map[string]int64{exeName: int64(len(exeBody)), zipName: int64(len(zipBody))}
	return r
}

func emptyDir(t *testing.T, dir string) {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		t.Errorf("left behind: %s", e.Name())
	}
}

func TestFetchVerifiesBoth(t *testing.T) {
	d := &dlServer{checksums: goodChecksums()}
	c := setup(t, d)
	dir := t.TempDir()
	exe, zip, err := c.Fetch(context.Background(), release(c), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if exe != filepath.Join(dir, exeName) || zip != filepath.Join(dir, zipName) {
		t.Errorf("paths = %q, %q", exe, zip)
	}
	if b, _ := os.ReadFile(exe); !bytes.Equal(b, exeBody) {
		t.Error("exe content differs")
	}
	if b, _ := os.ReadFile(zip); !bytes.Equal(b, zipBody) {
		t.Error("zip content differs")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Errorf("dir has %d entries", len(ents))
	}
	for _, r := range d.requests {
		if r.URL.RawQuery != "" || r.Method != http.MethodGet {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("User-Agent") != "IkuyaAddonCompanion" || r.Header.Get("Accept") != "application/octet-stream" {
			t.Errorf("headers %v", r.Header)
		}
		for k := range r.Header {
			switch k {
			case "User-Agent", "Accept", "Accept-Encoding":
			default:
				t.Errorf("unexpected header %s", k)
			}
		}
	}
}

func TestFetchChecksumMismatchRemovesFiles(t *testing.T) {
	for _, which := range []string{exeName, zipName} {
		bad := sum([]byte("other"))
		cs := sum(exeBody) + "  " + exeName + "\n" + sum(zipBody) + "  " + zipName + "\n"
		old := map[string]string{exeName: sum(exeBody), zipName: sum(zipBody)}[which]
		cs = strings.Replace(cs, old, bad, 1)
		c := setup(t, &dlServer{checksums: cs})
		dir := t.TempDir()
		_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
		want := "the download of " + which + " does not match its checksum"
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v", which, err)
		}
		emptyDir(t, dir)
	}
}

func TestFetchMissingAsset(t *testing.T) {
	for _, drop := range []string{exeName, zipName, "checksums.txt", "checksums.txt.sig"} {
		c := setup(t, &dlServer{checksums: goodChecksums()})
		r := release(c)
		delete(r.Assets, drop)
		dir := t.TempDir()
		_, _, err := c.Fetch(context.Background(), r, dir, nil)
		want := drop
		if drop == exeName {
			want = newExeName // a release with neither name is asked for the new one
		}
		if err == nil || err.Error() != "the release has no "+want {
			t.Errorf("%s: err = %v", drop, err)
		}
		emptyDir(t, dir)
	}
}

func TestFetchMissingChecksumEntry(t *testing.T) {
	c := setup(t, &dlServer{checksums: sum(exeBody) + "  " + exeName + "\n"})
	dir := t.TempDir()
	_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
	if err == nil || !strings.Contains(err.Error(), zipName) {
		t.Errorf("err = %v", err)
	}
	emptyDir(t, dir)
}

func TestFetchHTTPErrorRemovesFiles(t *testing.T) {
	c := setup(t, &dlServer{checksums: goodChecksums()})
	r := release(c)
	r.Assets[zipName] = c.BaseURL + "/dl/missing.zip"
	dir := t.TempDir()
	_, _, err := c.Fetch(context.Background(), r, dir, nil)
	if err == nil || !strings.Contains(err.Error(), "GitHub answered 404 Not Found") {
		t.Errorf("err = %v", err)
	}
	emptyDir(t, dir)
}

func TestFetchRejectsUnsafeAssetName(t *testing.T) {
	for _, v := range []string{"0.2.0/../x", `0.2.0\x`} {
		c := setup(t, &dlServer{checksums: goodChecksums()})
		r := release(c)
		r.AddonVersion = v
		r.Assets["WoWify-"+v+".zip"] = c.BaseURL + "/dl/" + zipName
		dir := t.TempDir()
		if _, _, err := c.Fetch(context.Background(), r, dir, nil); err == nil {
			t.Errorf("version %q: want error", v)
		}
		emptyDir(t, dir)
	}
}

func TestFetchRefusesPlainHTTP(t *testing.T) {
	c := setup(t, &dlServer{checksums: goodChecksums()})
	allowInsecure = false
	dir := t.TempDir()
	_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
	if err == nil {
		t.Fatal("want error for an http asset URL")
	}
	emptyDir(t, dir)
}

func TestCheckRedirectRefusesPlainHTTP(t *testing.T) {
	old := allowInsecure
	defer func() { allowInsecure = old }()
	allowInsecure = false
	req := httptest.NewRequest(http.MethodGet, "http://example.com/x", nil)
	if err := checkRedirect(req, nil); err == nil {
		t.Error("http redirect should be refused")
	}
	req = httptest.NewRequest(http.MethodGet, "https://github.com/x", nil)
	if err := checkRedirect(req, nil); err != nil {
		t.Errorf("https redirect: %v", err)
	}
}

func TestFetchSizeLimit(t *testing.T) {
	old := maxAssetBytes
	maxAssetBytes = int64(len(zipBody) - 1)
	defer func() { maxAssetBytes = old }()
	c := setup(t, &dlServer{checksums: goodChecksums()})
	dir := t.TempDir()
	_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
	if err == nil {
		t.Fatal("want error for an oversized asset")
	}
	emptyDir(t, dir)
}

func TestFetchReportsProgress(t *testing.T) {
	c := setup(t, &dlServer{checksums: goodChecksums()})
	type call struct{ done, total int64 }
	var calls []call
	_, _, err := c.Fetch(context.Background(), sized(release(c)), t.TempDir(), func(done, total int64) {
		calls = append(calls, call{done, total})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) == 0 {
		t.Fatal("no progress calls")
	}
	if calls[0].total != int64(len(exeBody)+len(zipBody)) {
		t.Errorf("first call total = %d", calls[0].total)
	}
	last := calls[len(calls)-1]
	all := int64(len(exeBody) + len(zipBody))
	if last.done != all || last.total != all {
		t.Errorf("last = %+v, want %d/%d", last, all, all)
	}
	for i := 1; i < len(calls); i++ {
		if calls[i].total != all {
			t.Errorf("call %d total = %d, want %d from the first call on", i, calls[i].total, all)
		}
		if calls[i].done < calls[i-1].done {
			t.Error("progress went backwards")
		}
	}
}

func TestFetchRespectsContextCancel(t *testing.T) {
	d := &dlServer{checksums: goodChecksums(), slow: make(chan struct{})}
	c := setup(t, d)
	defer close(d.slow)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	dir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		_, _, err := c.Fetch(ctx, release(c), dir, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want error after cancel")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Fetch did not return after cancel")
	}
	emptyDir(t, dir)
}

func TestFetchProgressTotalUnknownWithoutSizes(t *testing.T) {
	half := sized(Release{})
	half.Sizes[zipName] = 0
	for name, mod := range map[string]func(Release) Release{
		"none":     func(r Release) Release { return r },
		"zip zero": func(r Release) Release { r.Sizes = half.Sizes; return r },
	} {
		c := setup(t, &dlServer{checksums: goodChecksums()})
		var totals []int64
		_, _, err := c.Fetch(context.Background(), mod(release(c)), t.TempDir(), func(_, total int64) {
			totals = append(totals, total)
		})
		if err != nil || len(totals) == 0 {
			t.Fatalf("%s: err = %v, calls = %d", name, err, len(totals))
		}
		for _, tot := range totals {
			if tot != 0 {
				t.Errorf("%s: total = %d, want 0", name, tot)
			}
		}
	}
}

func TestFetchSizeLimitWithoutContentLength(t *testing.T) {
	old := maxAssetBytes
	maxAssetBytes = int64(len(zipBody) - 1)
	defer func() { maxAssetBytes = old }()
	c := setup(t, &dlServer{checksums: goodChecksums(), chunked: true})
	dir := t.TempDir()
	_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "larger than the") {
		t.Fatalf("err = %v", err)
	}
	emptyDir(t, dir)
}

func TestFetchChecksumsSizeCap(t *testing.T) {
	pad := strings.Repeat("\n", maxChecksumsText+1-len(goodChecksums()))
	c := setup(t, &dlServer{checksums: goodChecksums() + pad})
	dir := t.TempDir()
	_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "checksums.txt is larger than expected") {
		t.Fatalf("err = %v", err)
	}
	emptyDir(t, dir)
	// Exactly at the cap is accepted.
	c = setup(t, &dlServer{checksums: goodChecksums() + strings.Repeat("\n", maxChecksumsText-len(goodChecksums()))})
	if _, _, err := c.Fetch(context.Background(), release(c), t.TempDir(), nil); err != nil {
		t.Errorf("at the cap: %v", err)
	}
}

func TestSafeName(t *testing.T) {
	good := []string{"WoWify-0.2.0.zip", "a.b", "console.zip", "COM10", "LPT0", "x y"}
	bad := []string{
		"", ".", "..", "a/b", `a\b`, "a..b", "a\x00b", "a:b", "a<b", "a>b", `a"b`, "a|b", "a?b", "a*b",
		"a\x01b", "a\x1fb", "name.", "name ", "CON", "con", "Nul.txt", "aux.tar.gz", "PRN", "COM1", "com9.zip", "LPT1", "lpt9.x",
	}
	for _, n := range good {
		if err := safeName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range bad {
		if err := safeName(n); err == nil {
			t.Errorf("%q: want error", n)
		}
	}
}

type failTransport struct{ t *testing.T }

func (f failTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("unexpected request to %s", r.URL)
	return nil, http.ErrUseLastResponse
}

func TestFetchRefusesForeignAssetHost(t *testing.T) {
	old := allowInsecure
	defer func() { allowInsecure = old }()
	allowInsecure = false
	for _, bad := range []string{
		"https://example.com/x", "https://github.com.evil.test/x", "https://api.github.com/x",
		"https://user@example.com/x", "http://github.com/x",
	} {
		for _, key := range []string{exeName, zipName, "checksums.txt"} {
			good := "https://github.com/o/r/releases/download/v0.2.0/"
			r := Release{Version: "0.2.0", AddonVersion: "0.2.0", Assets: map[string]string{
				exeName: good + exeName, zipName: good + zipName, "checksums.txt": good + "checksums.txt",
			}}
			r.Assets[key] = bad
			c := &Client{HTTP: &http.Client{Transport: failTransport{t}}}
			dir := t.TempDir()
			if _, _, err := c.Fetch(context.Background(), r, dir, nil); err == nil {
				t.Errorf("%s as %s: want error", bad, key)
			}
			emptyDir(t, dir)
		}
	}
}

func TestFetchRefusesForeignHostFromListing(t *testing.T) {
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v0.2.0","assets":[` +
			`{"name":"wowify-companion.exe","browser_download_url":"https://example.com/x"},` +
			`{"name":"WoWify-0.2.0.zip","browser_download_url":"https://github.com/z"},` +
			`{"name":"checksums.txt","browser_download_url":"https://github.com/c"}]}`))
	}))
	r, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	allowInsecure = false
	c.HTTP = &http.Client{Transport: failTransport{t}}
	dir := t.TempDir()
	if _, _, err := c.Fetch(context.Background(), r, dir, nil); err == nil {
		t.Fatal("want error for an asset on another host")
	}
	emptyDir(t, dir)
}

// Two TLS test servers: the first redirects to a plain-HTTP server (refused)
// or to the second TLS server (followed). The supplied client trusts the test
// certificate but its redirect policy must still be the package's.
func TestSuppliedClientKeepsRedirectPolicy(t *testing.T) {
	old := allowInsecure
	defer func() { allowInsecure = old }()
	allowInsecure = false

	var plainHits int
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { plainHits++ }))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))
	defer secure.Close()
	hop := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := plain.URL
		if r.URL.Path == "/ok" {
			target = secure.URL
		}
		http.Redirect(w, r, target+"/f", http.StatusFound)
	}))
	defer hop.Close()

	hc := hop.Client()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return nil } // would allow anything
	c := &Client{HTTP: hc}

	if resp, err := c.get(context.Background(), hop.URL+"/bad"); err == nil {
		resp.Body.Close()
		t.Error("redirect to http:// should be refused")
	}
	if plainHits != 0 {
		t.Errorf("plain server was contacted %d times", plainHits)
	}
	// The secure server is HTTPS but not a GitHub host: also refused.
	if resp, err := c.get(context.Background(), hop.URL+"/ok"); err == nil {
		resp.Body.Close()
		t.Error("redirect to a non-GitHub https host should be refused")
	}
}

func TestCheckRedirectHosts(t *testing.T) {
	old := allowInsecure
	defer func() { allowInsecure = old }()
	allowInsecure = false
	for _, u := range []string{
		"https://objects.githubusercontent.com/x", "https://release-assets.githubusercontent.com/x",
		"https://github.com/x", "https://api.github.com/x",
	} {
		if err := checkRedirect(httptest.NewRequest(http.MethodGet, u, nil), nil); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{
		"https://example.com/x", "https://githubusercontent.com.evil.test/x", "https://evilgithubusercontent.com/x",
		"https://github.com.evil.test/x", "https://u@github.com/x", "https://github.com:8443/x",
	} {
		if err := checkRedirect(httptest.NewRequest(http.MethodGet, u, nil), nil); err == nil {
			t.Errorf("%s: want refusal", u)
		}
	}
	via := make([]*http.Request, 10)
	if err := checkRedirect(httptest.NewRequest(http.MethodGet, "https://github.com/x", nil), via); err == nil {
		t.Error("the eleventh hop should be refused")
	}
}

func TestCheckAssetURLBindsRepo(t *testing.T) {
	oldI, oldR := allowInsecure, Repo
	defer func() { allowInsecure, Repo = oldI, oldR }()
	allowInsecure, Repo = false, "owner/wowify"
	base := "https://github.com/owner/wowify/releases/download/v1.0.0/"
	if err := (Release{}).checkAssetURL(base + "wowify-companion.exe"); err != nil {
		t.Errorf("own release asset: %v", err)
	}
	for _, bad := range []string{
		"https://github.com/other/wowify/releases/download/v1.0.0/a.exe",
		"https://github.com/owner/wowify2/releases/download/v1.0.0/a.exe",
		"https://github.com/owner/wowify/archive/v1.0.0.zip",
		base + "../../../../evil/x/releases/download/v1/a.exe",
		"https://github.com/owner/wowify/releases/download/../../../evil/a",
		"https://github.com/owner/wowify/releases/download%2Fv1/a.exe",
		"https://github.com/owner%2Fwowify/releases/download/v1/a.exe",
		"https://github.com/owner/wowify/releases/%2e%2e/download/a.exe",
		"https://github.com/owner/wowify/releases/download//a.exe",
		"https://github.com:443" + "/owner/wowify/releases/download/v1/a.exe",
		"https://user@github.com/owner/wowify/releases/download/v1/a.exe",
		base + "a.exe?x=1", base + "a.exe#f", base + "a.exe?",
		"http://github.com/owner/wowify/releases/download/v1/a.exe",
	} {
		if err := (Release{}).checkAssetURL(bad); err == nil {
			t.Errorf("%s: want refusal", bad)
		}
	}
	Repo = ""
	if err := (Release{}).checkAssetURL(base + "a.exe"); err == nil {
		t.Error("empty Repo must refuse every URL")
	}
}

func TestFetchRefusesChecksumsNotSignedByTheKey(t *testing.T) {
	sums := goodChecksums()
	for name, sig := range map[string]string{
		"a stranger's key":      Sign(otherKey, []byte(sums)),
		"other checksums":       Sign(testKey, []byte(sums+"x")),
		"not a signature":       "hello" + "\n",
		"a signature cut short": Sign(testKey, []byte(sums))[:40],
	} {
		d := &dlServer{checksums: sums, signature: sig}
		c := setup(t, d)
		dir := t.TempDir()
		_, _, err := c.Fetch(context.Background(), release(c), dir, nil)
		if !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: err = %v", name, err)
		}
		emptyDir(t, dir)
		for _, r := range d.requests {
			if strings.HasSuffix(r.URL.Path, exeName) || strings.HasSuffix(r.URL.Path, zipName) {
				t.Errorf("%s: %s was downloaded before the signature held", name, r.URL.Path)
			}
		}
	}
}

func TestFetchNeedsASigningKey(t *testing.T) {
	d := &dlServer{checksums: goodChecksums()}
	c := setup(t, d)
	SigningKey = ""
	if _, _, err := c.Fetch(context.Background(), release(c), t.TempDir(), nil); !errors.Is(err, ErrNoSigningKey) {
		t.Fatalf("no key: err = %v", err)
	}
	if len(d.requests) != 0 {
		t.Errorf("%d requests were made without a key", len(d.requests))
	}
	SigningKey = "not a key"
	if _, _, err := c.Fetch(context.Background(), release(c), t.TempDir(), nil); !errors.Is(err, ErrNoSigningKey) {
		t.Fatalf("bad key: err = %v", err)
	}
}

func TestSignAndVerifyRoundTrip(t *testing.T) {
	private, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := ParsePrivateKey(" " + private + "\n")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(goodChecksums())
	if err := Verify(PublicKeyText(priv), data, Sign(priv, data)); err != nil {
		t.Fatalf("own signature: %v", err)
	}
	if err := Verify(PublicKeyText(testKey), data, Sign(priv, data)); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another key: %v", err)
	}
	for _, bad := range []string{"", "abc", strings.Repeat("A", 100)} {
		if _, err := ParsePrivateKey(bad); err == nil {
			t.Errorf("ParsePrivateKey(%q) accepted", bad)
		}
	}
}

func fpChecksums() string {
	return goodChecksums() + sum(fpBody) + "  " + fpName + "\n"
}

func TestFetchAssetDownloadsTheNamedAsset(t *testing.T) {
	d := &dlServer{checksums: fpChecksums()}
	c := setup(t, d)
	dir := t.TempDir()
	got, err := c.FetchAsset(context.Background(), release(c), fpName, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(dir, fpName) {
		t.Errorf("path = %q", got)
	}
	if b, _ := os.ReadFile(got); !bytes.Equal(b, fpBody) {
		t.Error("content differs")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("dir has %d entries", len(ents))
	}
	for _, r := range d.requests {
		if strings.HasSuffix(r.URL.Path, exeName) || strings.HasSuffix(r.URL.Path, zipName) {
			t.Errorf("fetched an asset that was not asked for: %s", r.URL.Path)
		}
	}
}

func TestFetchAssetReportsProgress(t *testing.T) {
	c := setup(t, &dlServer{checksums: fpChecksums()})
	r := release(c)
	r.Sizes = map[string]int64{fpName: int64(len(fpBody))}
	var last [2]int64
	_, err := c.FetchAsset(context.Background(), r, fpName, t.TempDir(), func(done, total int64) {
		last = [2]int64{done, total}
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := int64(len(fpBody)); last != [2]int64{n, n} {
		t.Errorf("last progress = %v", last)
	}
}

func TestFetchAssetChecksumMismatchLeavesFolderEmpty(t *testing.T) {
	cs := goodChecksums() + sum([]byte("other")) + "  " + fpName + "\n"
	c := setup(t, &dlServer{checksums: cs})
	dir := t.TempDir()
	_, err := c.FetchAsset(context.Background(), release(c), fpName, dir, nil)
	if err == nil || err.Error() != "the download of "+fpName+" does not match its checksum" {
		t.Errorf("err = %v", err)
	}
	emptyDir(t, dir)
}

func TestFetchAssetMissingChecksumLine(t *testing.T) {
	c := setup(t, &dlServer{checksums: goodChecksums()})
	dir := t.TempDir()
	_, err := c.FetchAsset(context.Background(), release(c), fpName, dir, nil)
	if err == nil || !strings.Contains(err.Error(), fpName) {
		t.Errorf("err = %v", err)
	}
	emptyDir(t, dir)
}

func TestFetchAssetRefusesChecksumsNotSignedByTheKey(t *testing.T) {
	sums := fpChecksums()
	d := &dlServer{checksums: sums, signature: Sign(otherKey, []byte(sums))}
	c := setup(t, d)
	dir := t.TempDir()
	_, err := c.FetchAsset(context.Background(), release(c), fpName, dir, nil)
	if !errors.Is(err, ErrBadSignature) {
		t.Errorf("err = %v", err)
	}
	emptyDir(t, dir)
	for _, r := range d.requests {
		if strings.HasSuffix(r.URL.Path, fpName) {
			t.Error("the asset was downloaded before the signature held")
		}
	}
}

func TestFetchAssetNeedsASigningKey(t *testing.T) {
	d := &dlServer{checksums: fpChecksums()}
	c := setup(t, d)
	SigningKey = ""
	dir := t.TempDir()
	if _, err := c.FetchAsset(context.Background(), release(c), fpName, dir, nil); !errors.Is(err, ErrNoSigningKey) {
		t.Fatalf("err = %v", err)
	}
	if len(d.requests) != 0 {
		t.Errorf("%d requests were made without a key", len(d.requests))
	}
	emptyDir(t, dir)
}

func TestFetchAssetRefusesOffSiteURLs(t *testing.T) {
	oldRepo, oldInsecure, oldKey := Repo, allowInsecure, SigningKey
	defer func() { Repo, allowInsecure, SigningKey = oldRepo, oldInsecure, oldKey }()
	Repo, allowInsecure, SigningKey = "o/r", false, PublicKeyText(testKey)
	good := "https://github.com/o/r/releases/download/v0.2.0/"
	bad := []string{"https://example.com/x", "http://github.com/o/r/releases/download/v0.2.0/x",
		"https://github.com.example.com/o/r/releases/download/v0.2.0/x",
		"https://github.com/other/repo/releases/download/v0.2.0/x"}
	for _, key := range []string{fpName, "checksums.txt", "checksums.txt.sig"} {
		for _, u := range bad {
			r := Release{Version: "0.2.0", AddonVersion: "0.2.0", Assets: map[string]string{
				fpName: good + fpName, "checksums.txt": good + "checksums.txt", "checksums.txt.sig": good + "checksums.txt.sig",
			}}
			r.Assets[key] = u
			c := &Client{HTTP: &http.Client{Transport: failTransport{t}}}
			dir := t.TempDir()
			_, err := c.FetchAsset(context.Background(), r, fpName, dir, nil)
			if err == nil || errors.Is(err, ErrNoSigningKey) {
				t.Errorf("%s = %s: err = %v, want a refused address", key, u, err)
			}
			emptyDir(t, dir)
		}
	}
	// The same release with every address on site gets past the address check
	// (and then fails on the transport), so the refusals above are that check's.
	r := Release{Version: "0.2.0", AddonVersion: "0.2.0", Assets: map[string]string{
		fpName: good + fpName, "checksums.txt": good + "checksums.txt", "checksums.txt.sig": good + "checksums.txt.sig",
	}}
	reached := false
	c := &Client{HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		reached = true
		return nil, errors.New("no network in tests")
	})}}
	if _, err := c.FetchAsset(context.Background(), r, fpName, t.TempDir(), nil); err == nil || !reached {
		t.Errorf("on-site addresses: err = %v, reached = %v", err, reached)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchAssetRefusesUnknownOrUnsafeNames(t *testing.T) {
	c := setup(t, &dlServer{checksums: fpChecksums()})
	r := release(c)
	r.Assets[`..\evil.zip`] = c.BaseURL + "/dl/" + fpName
	r.Assets["a/b.zip"] = c.BaseURL + "/dl/" + fpName
	for _, name := range []string{"", "Nope-0.2.0.zip", `..\evil.zip`, "a/b.zip", "../x"} {
		dir := t.TempDir()
		if _, err := c.FetchAsset(context.Background(), r, name, dir, nil); err == nil {
			t.Errorf("name %q: want error", name)
		}
		emptyDir(t, dir)
	}
}

func TestFetchAssetMissingSignatureOrChecksumsAsset(t *testing.T) {
	for _, drop := range []string{"checksums.txt", "checksums.txt.sig"} {
		c := setup(t, &dlServer{checksums: fpChecksums()})
		r := release(c)
		delete(r.Assets, drop)
		dir := t.TempDir()
		_, err := c.FetchAsset(context.Background(), r, fpName, dir, nil)
		if err == nil || err.Error() != "the release has no "+drop {
			t.Errorf("%s: err = %v", drop, err)
		}
		emptyDir(t, dir)
	}
}

func TestFetchAssetRespectsContextCancel(t *testing.T) {
	c := setup(t, &dlServer{checksums: fpChecksums()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	if _, err := c.FetchAsset(ctx, release(c), fpName, dir, nil); err == nil {
		t.Fatal("want error from a cancelled context")
	}
	emptyDir(t, dir)
}

func TestFetchSkipAddonTakesOnlyTheVerifiedExe(t *testing.T) {
	d := &dlServer{checksums: goodChecksums()}
	c := setup(t, d)
	dir := t.TempDir()
	r := release(c)
	r.SkipAddon = true
	exe, zip, err := c.Fetch(context.Background(), r, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if exe != filepath.Join(dir, exeName) || zip != "" {
		t.Errorf("paths = %q, %q", exe, zip)
	}
	if b, _ := os.ReadFile(exe); !bytes.Equal(b, exeBody) {
		t.Error("exe content differs")
	}
	for _, req := range d.requests {
		if req.URL.Path == "/dl/"+zipName {
			t.Error("the addon archive was downloaded")
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("dir has %d entries", len(ents))
	}
}

func TestFetchSkipAddonStillChecksTheExe(t *testing.T) {
	d := &dlServer{checksums: sum([]byte("other")) + "  " + exeName + "\n"}
	c := setup(t, d)
	dir := t.TempDir()
	r := release(c)
	r.SkipAddon = true
	if _, _, err := c.Fetch(context.Background(), r, dir, nil); err == nil {
		t.Fatal("a mismatching exe was accepted")
	}
	emptyDir(t, dir)
}
