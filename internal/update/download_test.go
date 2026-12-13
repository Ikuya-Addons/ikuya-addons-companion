package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
)

var (
	exeBody = bytes.Repeat([]byte("exe-bytes-"), 1000)
	zipBody = bytes.Repeat([]byte("zip-bytes-"), 2000)
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type dlServer struct {
	checksums string
	mu        sync.Mutex
	requests  []*http.Request
	slow      chan struct{}
}

func (d *dlServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests = append(d.requests, r)
	d.mu.Unlock()
	switch r.URL.Path {
	case "/dl/checksums.txt":
		w.Write([]byte(d.checksums))
	case "/dl/" + exeName:
		w.Header().Set("Content-Length", strconv.Itoa(len(exeBody)))
		w.Write(exeBody)
	case "/dl/" + zipName:
		w.Header().Set("Content-Length", strconv.Itoa(len(zipBody)))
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
	return Release{Version: "0.2.0", Assets: map[string]string{
		exeName:         c.BaseURL + "/dl/" + exeName,
		zipName:         c.BaseURL + "/dl/" + zipName,
		"checksums.txt": c.BaseURL + "/dl/checksums.txt",
	}}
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
		if r.Header.Get("User-Agent") != "WoWify-companion" || r.Header.Get("Accept") != "application/octet-stream" {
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
	for _, drop := range []string{exeName, zipName, "checksums.txt"} {
		c := setup(t, &dlServer{checksums: goodChecksums()})
		r := release(c)
		delete(r.Assets, drop)
		dir := t.TempDir()
		_, _, err := c.Fetch(context.Background(), r, dir, nil)
		if err == nil || err.Error() != "the release has no "+drop {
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
		r.Version = v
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
	req = httptest.NewRequest(http.MethodGet, "https://example.com/x", nil)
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
	_, _, err := c.Fetch(context.Background(), release(c), t.TempDir(), func(done, total int64) {
		calls = append(calls, call{done, total})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) == 0 {
		t.Fatal("no progress calls")
	}
	last := calls[len(calls)-1]
	all := int64(len(exeBody) + len(zipBody))
	if last.done != all || last.total != all {
		t.Errorf("last = %+v, want %d/%d", last, all, all)
	}
	for i := 1; i < len(calls); i++ {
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
