package update

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// setup points the package at an httptest server for the duration of a test.
func setup(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	oldRepo, oldInsecure, oldKey := Repo, allowInsecure, SigningKey
	Repo, allowInsecure, SigningKey = "example/wowify", true, PublicKeyText(testKey)
	t.Cleanup(func() {
		srv.Close()
		Repo, allowInsecure, SigningKey = oldRepo, oldInsecure, oldKey
	})
	return &Client{BaseURL: srv.URL}
}

func serveFile(t *testing.T, name string) http.Handler {
	body := fixture(t, name)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	})
}

func TestLatestParsesRelease(t *testing.T) {
	c := setup(t, serveFile(t, "release.json"))
	r, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "0.2.0" {
		t.Errorf("Version = %q", r.Version)
	}
	if !strings.HasPrefix(r.Notes, "Fixes the link retry.") {
		t.Errorf("Notes = %q", r.Notes)
	}
	if r.PageURL != "https://github.com/example/wowify/releases/tag/v0.2.0" {
		t.Errorf("PageURL = %q", r.PageURL)
	}
	if _, u, ok := r.CompanionAsset(); !ok || !strings.HasSuffix(u, "/wowify-companion.exe") {
		t.Errorf("CompanionAsset = %q, %v", u, ok)
	}
	if n, u, ok := r.AddonAsset(); !ok || n != "WoWify-0.2.0.zip" || !strings.HasSuffix(u, "/WoWify-0.2.0.zip") {
		t.Errorf("AddonAsset = %q, %q, %v", n, u, ok)
	}
}

func TestLatestNotConfigured(t *testing.T) {
	old := Repo
	Repo = ""
	defer func() { Repo = old }()
	_, err := (&Client{BaseURL: "http://127.0.0.1:1"}).Latest(context.Background())
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v", err)
	}
	if err.Error() != "updates are not set up in this build" {
		t.Errorf("text = %q", err.Error())
	}
}

func TestLatestIgnoresDraftAndPrerelease(t *testing.T) {
	for _, f := range []string{"release_draft.json", "release_prerelease.json"} {
		c := setup(t, serveFile(t, f))
		_, err := c.Latest(context.Background())
		if !errors.Is(err, ErrNoRelease) {
			t.Errorf("%s: err = %v", f, err)
		}
	}
	if ErrNoRelease.Error() != "no published release yet" {
		t.Errorf("text = %q", ErrNoRelease.Error())
	}
}

func TestLatestBadTag(t *testing.T) {
	c := setup(t, serveFile(t, "release_badtag.json"))
	if _, err := c.Latest(context.Background()); err == nil {
		t.Fatal("want error for an unparseable tag")
	}
}

func TestLatestHTTPErrorIsWrapped(t *testing.T) {
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limit", http.StatusForbidden)
	}))
	_, err := c.Latest(context.Background())
	if err == nil || err.Error() != "GitHub answered 403 Forbidden" {
		t.Errorf("403: err = %v", err)
	}
	if errors.Is(err, ErrNoRelease) {
		t.Error("403 must not read as no release")
	}

	c = setup(t, http.NotFoundHandler())
	_, err = c.Latest(context.Background())
	if !errors.Is(err, ErrNoRelease) {
		t.Errorf("404: err = %v", err)
	}
}

func TestLatestRejectsOversizedJSON(t *testing.T) {
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.0.0","body":"`))
		w.Write([]byte(strings.Repeat("a", 3<<20)))
		w.Write([]byte(`"}`))
	}))
	if _, err := c.Latest(context.Background()); err == nil {
		t.Fatal("want error for a body over the limit")
	}
}

func TestRequestCarriesNothingPersonal(t *testing.T) {
	var got *http.Request
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Write(fixture(t, "release.json"))
	}))
	if _, err := c.Latest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet {
		t.Errorf("method = %s", got.Method)
	}
	if got.URL.Path != "/repos/example/wowify/releases/latest" || got.URL.RawQuery != "" {
		t.Errorf("url = %s", got.URL.String())
	}
	want := map[string]string{
		"User-Agent":      "IkuyaAddonCompanion",
		"Accept":          "application/vnd.github+json",
		"Accept-Encoding": "gzip",
	}
	for k := range got.Header {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected header %s: %v", k, got.Header[k])
		}
	}
	for k, v := range want {
		if got.Header.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, got.Header.Get(k), v)
		}
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		release, than string
		want          bool
	}{
		{"0.2.0", "0.1.0", true},
		{"0.2.0", "0.2.0", false},
		{"0.2.0", "0.3.0", false},
		{"1.0.0", "0.9.9", true},
		{"0.2.0", "dev", false},
		{"0.2.0", "", false},
		{"0.2.0", "garbage", false},
	}
	for _, c := range cases {
		if got := (Release{Version: c.release}).Newer(c.than); got != c.want {
			t.Errorf("%s newer than %q = %v, want %v", c.release, c.than, got, c.want)
		}
	}
}

func TestParseChecksums(t *testing.T) {
	a := strings.Repeat("ab", 32)
	b := strings.Repeat("0F", 32)
	got, err := ParseChecksums(a + "  wowify-companion.exe\r\n\r\n" + b + "  WoWify-0.2.0.zip\n")
	if err != nil {
		t.Fatal(err)
	}
	if got["wowify-companion.exe"] != a || got["WoWify-0.2.0.zip"] != strings.ToLower(b) || len(got) != 2 {
		t.Errorf("got %v", got)
	}
	for _, bad := range []string{
		"nothex  file.exe\n",
		a + " file.exe\n",
		a + "  \n",
		a + "\n",
		a[:10] + "  file.exe\n",
	} {
		if _, err := ParseChecksums(bad); err == nil {
			t.Errorf("want error for %q", bad)
		}
	}
}

func serveTag(tag string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"` + tag + `","assets":[]}`))
	})
}

func TestLatestTagMustBePlainVersion(t *testing.T) {
	for tag, ok := range map[string]bool{
		"v1.0.0": true, "1.0.0": true, "v1.0.0-a:b": false, "vv1.0.0": false,
		"1.0": false, "v1.0.0+x": false, "v1.0.0-rc1": false, "v1.0.0.0": false, "": false,
	} {
		c := setup(t, serveTag(tag))
		r, err := c.Latest(context.Background())
		if ok && (err != nil || r.Version != strings.TrimPrefix(tag, "v")) {
			t.Errorf("%q: %v %q", tag, err, r.Version)
		}
		if !ok && err == nil {
			t.Errorf("%q: want error", tag)
		}
	}
}

func TestLatestRepoMustBeOwnerSlashName(t *testing.T) {
	for repo, ok := range map[string]bool{
		"a/b": true, "a.b/c-d_e": true, "a/.github": true,
		"a/": false, "/b": false, "a/.": false, "./b": false, "../b": false, "a/..": false,
		"a/b/c": false, "a%2f/b": false, "a/b?x": false, "a b/c": false, "": false,
	} {
		c := setup(t, serveFile(t, "release.json"))
		Repo = repo
		_, err := c.Latest(context.Background())
		if repo == "" {
			if !errors.Is(err, ErrNotConfigured) {
				t.Errorf("empty repo: %v", err)
			}
			continue
		}
		if ok && err != nil {
			t.Errorf("%q: %v", repo, err)
		}
		if !ok && err == nil {
			t.Errorf("%q: want error", repo)
		}
	}
}

func TestLatestReadsAssetSizes(t *testing.T) {
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.0.0","assets":[{"name":"a.zip","size":42,"browser_download_url":"https://github.com/x"}]}`))
	}))
	r, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Sizes["a.zip"] != 42 {
		t.Errorf("Sizes = %v", r.Sizes)
	}
}

func TestParseChecksumsRejectsDuplicateName(t *testing.T) {
	a := strings.Repeat("ab", 32)
	b := strings.Repeat("cd", 32)
	if _, err := ParseChecksums(a + "  f.exe\n" + b + "  f.exe\n"); err == nil {
		t.Error("want error for a repeated name")
	}
}

func TestFullPlayerAsset(t *testing.T) {
	r := Release{Version: "0.2.0", AddonVersion: "0.2.0", Assets: map[string]string{"WoWify_FullPlayer-0.2.0.zip": "https://x/fp"}}
	name, url, ok := r.FullPlayerAsset()
	if name != "WoWify_FullPlayer-0.2.0.zip" || url != "https://x/fp" || !ok {
		t.Errorf("got %q %q %v", name, url, ok)
	}
	for label, assets := range map[string]map[string]string{
		"absent":        {"WoWify-0.2.0.zip": "https://x/a"},
		"empty URL":     {"WoWify_FullPlayer-0.2.0.zip": ""},
		"other version": {"WoWify_FullPlayer-0.1.0.zip": "https://x/o"},
	} {
		r.Assets = assets
		if name, _, ok := r.FullPlayerAsset(); ok || name != "WoWify_FullPlayer-0.2.0.zip" {
			t.Errorf("%s: name %q ok %v", label, name, ok)
		}
	}
}

func addonListing(names ...string) http.Handler {
	assets := ""
	for i, n := range names {
		if i > 0 {
			assets += ","
		}
		assets += `{"name":"` + n + `","browser_download_url":"https://github.com/x/y/` + n + `"}`
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"tag_name":"v0.5.0","assets":[` + assets + `]}`))
	})
}

func TestLatestAddonVersionCanBeOlderThanTheRelease(t *testing.T) {
	c := setup(t, addonListing("WoWify-0.3.0.zip", "WoWify_FullPlayer-0.3.0.zip"))
	r, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "0.5.0" || r.AddonVersion != "0.3.0" {
		t.Errorf("versions = %q, %q", r.Version, r.AddonVersion)
	}
	if n, _, ok := r.AddonAsset(); !ok || n != "WoWify-0.3.0.zip" {
		t.Errorf("AddonAsset = %q, %v", n, ok)
	}
	if n, _, ok := r.FullPlayerAsset(); !ok || n != "WoWify_FullPlayer-0.3.0.zip" {
		t.Errorf("FullPlayerAsset = %q, %v", n, ok)
	}
}

func TestLatestWithoutOrWithTwoAddonAssets(t *testing.T) {
	for name, names := range map[string][]string{
		"none":       {"wowify-companion.exe", "WoWify_FullPlayer-0.3.0.zip"},
		"two":        {"WoWify-0.3.0.zip", "WoWify-0.4.0.zip"},
		"not semver": {"WoWify-0.3.zip", "WoWify-latest.zip"},
	} {
		c := setup(t, addonListing(names...))
		r, err := c.Latest(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if r.AddonVersion != "" {
			t.Errorf("%s: AddonVersion = %q", name, r.AddonVersion)
		}
		if _, _, ok := r.AddonAsset(); ok {
			t.Errorf("%s: AddonAsset ok", name)
		}
		if _, _, ok := r.FullPlayerAsset(); ok {
			t.Errorf("%s: FullPlayerAsset ok", name)
		}
	}
}
