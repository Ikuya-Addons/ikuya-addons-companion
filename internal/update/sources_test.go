package update

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const newExeName = "IkuyaAddonCompanion.exe"

// withAddonRepo sets AddonRepo for one test.
func withAddonRepo(t *testing.T, repo string) {
	t.Helper()
	old := AddonRepo
	AddonRepo = repo
	t.Cleanup(func() { AddonRepo = old })
}

// pathLog serves the release fixture and remembers every path asked for.
type pathLog struct {
	mu    sync.Mutex
	paths []string
	body  []byte
}

func (p *pathLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.paths = append(p.paths, r.URL.Path)
	p.mu.Unlock()
	w.Write(p.body)
}

func TestLatestAddonAsksTheAddonRepository(t *testing.T) {
	log := &pathLog{body: fixture(t, "release.json")}
	c := setup(t, log)
	withAddonRepo(t, "example/addons")
	rel, err := c.LatestAddon(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(log.paths) != 1 || log.paths[0] != "/repos/example/addons/releases/latest" {
		t.Errorf("requests = %v", log.paths)
	}
	if rel.Repo != "example/addons" || rel.AddonVersion != "0.2.0" {
		t.Errorf("release = %+v", rel)
	}
	own, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if own.Repo != "example/wowify" {
		t.Errorf("companion release came from %q", own.Repo)
	}
}

func TestLatestAddonInTheSamePlaceMakesNoRequest(t *testing.T) {
	for _, addonRepo := range []string{"", "example/wowify"} {
		log := &pathLog{body: fixture(t, "release.json")}
		c := setup(t, log)
		withAddonRepo(t, addonRepo)
		if SeparateAddons() {
			t.Errorf("AddonRepo %q: SeparateAddons = true", addonRepo)
		}
		if _, err := c.LatestAddon(context.Background()); !errors.Is(err, ErrSameSource) {
			t.Errorf("AddonRepo %q: err = %v, want ErrSameSource", addonRepo, err)
		}
		if len(log.paths) != 0 {
			t.Errorf("AddonRepo %q: %d requests, want none", addonRepo, len(log.paths))
		}
	}
}

func TestLatestAddonRepoMustBeOwnerSlashName(t *testing.T) {
	log := &pathLog{body: fixture(t, "release.json")}
	c := setup(t, log)
	for _, bad := range []string{"noslash", "a/b/c", "../x", "a/..", "a b/c"} {
		withAddonRepo(t, bad)
		if _, err := c.LatestAddon(context.Background()); err == nil || errors.Is(err, ErrSameSource) {
			t.Errorf("%q: err = %v, want a refusal", bad, err)
		}
	}
	if len(log.paths) != 0 {
		t.Errorf("requests = %v", log.paths)
	}
}

func TestLatestAddonSendsTheSameFixedHeaders(t *testing.T) {
	var got *http.Request
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Write(fixture(t, "release.json"))
	}))
	withAddonRepo(t, "example/addons")
	if _, err := c.LatestAddon(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.RawQuery != "" {
		t.Errorf("request = %s %s", got.Method, got.URL)
	}
	if got.Header.Get("User-Agent") != UserAgent || got.Header.Get("Accept") != "application/vnd.github+json" {
		t.Errorf("headers = %v", got.Header)
	}
}

func TestCompanionAssetPrefersTheNewName(t *testing.T) {
	cases := []struct {
		name     string
		assets   []string
		wantName string
		wantOK   bool
	}{
		{"new name only", []string{newExeName}, newExeName, true},
		{"old name only", []string{"wowify-companion.exe"}, "wowify-companion.exe", true},
		{"both", []string{"wowify-companion.exe", newExeName}, newExeName, true},
		{"neither", []string{"other.exe"}, "", false},
	}
	for _, tc := range cases {
		r := Release{Assets: map[string]string{}}
		for _, n := range tc.assets {
			r.Assets[n] = "https://github.com/x/y/releases/download/v1.0.0/" + n
		}
		name, url, ok := r.CompanionAsset()
		if name != tc.wantName || ok != tc.wantOK || (ok && !strings.HasSuffix(url, "/"+name)) {
			t.Errorf("%s: got %q %q %v", tc.name, name, url, ok)
		}
	}
	// An asset with an empty URL does not count.
	if _, _, ok := (Release{Assets: map[string]string{newExeName: ""}}).CompanionAsset(); ok {
		t.Error("an asset without a URL was offered")
	}
}

// newNameServer serves the dlServer's files, plus the new exe name.
func newNameServer(d *dlServer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl/"+newExeName {
			d.mu.Lock()
			d.requests = append(d.requests, r)
			d.mu.Unlock()
			w.Write(exeBody)
			return
		}
		d.ServeHTTP(w, r)
	})
}

func companionOnly(c *Client, exe string) Release {
	return Release{Version: "0.3.0", Repo: "example/wowify", SkipAddon: true, Assets: map[string]string{
		exe:                 c.BaseURL + "/dl/" + exe,
		"checksums.txt":     c.BaseURL + "/dl/checksums.txt",
		"checksums.txt.sig": c.BaseURL + "/dl/checksums.txt.sig",
	}}
}

func TestFetchCompanionOnlyReleaseWithTheNewName(t *testing.T) {
	d := &dlServer{checksums: sum(exeBody) + "  " + newExeName + "\n"}
	c := setup(t, newNameServer(d))
	dir := t.TempDir()
	exe, zip, err := c.Fetch(context.Background(), companionOnly(c, newExeName), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if exe != filepath.Join(dir, newExeName) || zip != "" {
		t.Errorf("paths = %q, %q", exe, zip)
	}
	if b, _ := os.ReadFile(exe); !bytes.Equal(b, exeBody) {
		t.Error("exe content differs")
	}
}

func TestFetchCompanionOnlyReleaseWithTheOldName(t *testing.T) {
	d := &dlServer{checksums: sum(exeBody) + "  " + exeName + "\n"}
	c := setup(t, d)
	dir := t.TempDir()
	exe, _, err := c.Fetch(context.Background(), companionOnly(c, exeName), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if exe != filepath.Join(dir, exeName) {
		t.Errorf("exe = %q", exe)
	}
}

func TestFetchLooksUpTheNameItDownloadsInTheChecksums(t *testing.T) {
	// The release lists the new name, but the signed checksums only know the old
	// one: nothing is accepted.
	d := &dlServer{checksums: sum(exeBody) + "  " + exeName + "\n"}
	c := setup(t, newNameServer(d))
	dir := t.TempDir()
	if _, _, err := c.Fetch(context.Background(), companionOnly(c, newExeName), dir, nil); err == nil {
		t.Fatal("an exe without a checksum entry was accepted")
	}
	emptyDir(t, dir)
}

func TestFetchTakesTheExeNameTheSignedChecksumsCarry(t *testing.T) {
	cases := []struct {
		name      string
		checksums string
		want      string // "" means refused
	}{
		{"only the old name", sum(exeBody) + "  " + exeName + "\n", exeName},
		{"only the new name", sum(exeBody) + "  " + newExeName + "\n", newExeName},
		{"both names", sum(exeBody) + "  " + exeName + "\n" + sum(exeBody) + "  " + newExeName + "\n", newExeName},
		{"neither name", sum(zipBody) + "  " + zipName + "\n", ""},
	}
	for _, tc := range cases {
		d := &dlServer{checksums: tc.checksums}
		c := setup(t, newNameServer(d))
		r := companionOnly(c, newExeName)
		r.Assets[exeName] = c.BaseURL + "/dl/" + exeName
		dir := t.TempDir()
		exe, _, err := c.Fetch(context.Background(), r, dir, nil)
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: an exe without a checksum entry was accepted", tc.name)
			}
			emptyDir(t, dir)
			continue
		}
		if err != nil || exe != filepath.Join(dir, tc.want) {
			t.Errorf("%s: exe = %q, err = %v, want %s", tc.name, exe, err, tc.want)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 1 {
			t.Errorf("%s: dir has %d entries", tc.name, len(ents))
		}
	}
}

func TestFetchRefusesAnExeWhenNeitherNameIsListed(t *testing.T) {
	d := &dlServer{checksums: goodChecksums()}
	c := setup(t, d)
	r := companionOnly(c, "other.exe")
	if _, _, err := c.Fetch(context.Background(), r, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), newExeName) {
		t.Errorf("err = %v", err)
	}
}

func TestFetchBadSignatureOnTheCompanionReleaseRefuses(t *testing.T) {
	d := &dlServer{checksums: sum(exeBody) + "  " + newExeName + "\n"}
	d.signature = Sign(otherKey, []byte(d.checksums))
	c := setup(t, newNameServer(d))
	dir := t.TempDir()
	if _, _, err := c.Fetch(context.Background(), companionOnly(c, newExeName), dir, nil); err == nil {
		t.Fatal("checksums signed by a stranger were accepted")
	}
	emptyDir(t, dir)
}

// addonRelease is a release of the addon repository as a lookup would return it.
func addonRelease(c *Client) Release {
	r := release(c)
	r.Repo = "example/addons"
	delete(r.Assets, exeName)
	return r
}

func TestFetchAssetFromTheAddonReleaseUsesItsChecksums(t *testing.T) {
	d := &dlServer{checksums: sum(zipBody) + "  " + zipName + "\n" + sum(fpBody) + "  " + fpName + "\n"}
	c := setup(t, d)
	dir := t.TempDir()
	got, err := c.FetchAsset(context.Background(), addonRelease(c), zipName, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(got); !bytes.Equal(b, zipBody) {
		t.Error("content differs")
	}
}

func TestFetchAssetRefusedAgainstTheOtherReleasesChecksums(t *testing.T) {
	// The release the archive came from carries checksums for something else (as
	// the companion's release would): the archive is not accepted on the strength
	// of a checksum list that belongs to another release.
	d := &dlServer{checksums: sum(exeBody) + "  " + exeName + "\n"}
	c := setup(t, d)
	dir := t.TempDir()
	if _, err := c.FetchAsset(context.Background(), addonRelease(c), zipName, dir, nil); err == nil {
		t.Fatal("an archive without an entry in its own release's checksums was accepted")
	}
	emptyDir(t, dir)
	// And a wrong digest in its own release's checksums refuses too.
	d.checksums = sum([]byte("other")) + "  " + zipName + "\n"
	if _, err := c.FetchAsset(context.Background(), addonRelease(c), zipName, dir, nil); err == nil {
		t.Fatal("an archive that does not match its checksum was accepted")
	}
	emptyDir(t, dir)
}

func TestFetchAssetBadOrMissingSignatureOnTheAddonReleaseRefuses(t *testing.T) {
	d := &dlServer{checksums: sum(zipBody) + "  " + zipName + "\n"}
	d.signature = Sign(otherKey, []byte(d.checksums))
	c := setup(t, d)
	dir := t.TempDir()
	if _, err := c.FetchAsset(context.Background(), addonRelease(c), zipName, dir, nil); err == nil {
		t.Fatal("checksums signed by a stranger were accepted")
	}
	emptyDir(t, dir)
	r := addonRelease(c)
	delete(r.Assets, "checksums.txt.sig")
	if _, err := c.FetchAsset(context.Background(), r, zipName, dir, nil); err == nil {
		t.Fatal("a release without a signature was accepted")
	}
	emptyDir(t, dir)
}

func TestCheckAssetURLFollowsTheReleasesOwnRepository(t *testing.T) {
	oldI, oldR := allowInsecure, Repo
	defer func() { allowInsecure, Repo = oldI, oldR }()
	allowInsecure, Repo = false, "owner/companion"
	const addonURL = "https://github.com/owner/addons/releases/download/v1.0.0/WoWify-1.0.0.zip"
	const ownURL = "https://github.com/owner/companion/releases/download/v1.0.0/IkuyaAddonCompanion.exe"

	if err := (Release{Repo: "owner/addons"}).checkAssetURL(addonURL); err != nil {
		t.Errorf("addon release asset: %v", err)
	}
	if err := (Release{Repo: "owner/companion"}).checkAssetURL(ownURL); err != nil {
		t.Errorf("companion release asset: %v", err)
	}
	// A release never reaches into the other repository.
	if err := (Release{Repo: "owner/addons"}).checkAssetURL(ownURL); err == nil {
		t.Error("an addon release listed a companion URL")
	}
	if err := (Release{Repo: "owner/companion"}).checkAssetURL(addonURL); err == nil {
		t.Error("a companion release listed an addon URL")
	}
	// A hand-made release has no source and keeps the companion's.
	if err := (Release{}).checkAssetURL(ownURL); err != nil {
		t.Errorf("release without a source: %v", err)
	}
	if err := (Release{Repo: "bad repo"}).checkAssetURL(addonURL); err == nil {
		t.Error("an invalid repository was accepted")
	}
}

// GitHub names are not case-sensitive, so the owner and name may be spelled in
// any case; the rest of the address stays as strict as before.
func TestCheckAssetURLComparesTheRepositoryIgnoringCase(t *testing.T) {
	r := Release{Repo: "Owner/Name"}
	for _, ok := range []string{
		"https://github.com/Owner/Name/releases/download/v1/a.zip",
		"https://github.com/owner/name/releases/download/v1/a.zip",
		"https://github.com/OWNER/NAME/releases/download/v1/a.zip",
	} {
		if err := r.checkAssetURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://github.com/other/Name/releases/download/v1/a.zip",
		"https://github.com/Owner/Other/releases/download/v1/a.zip",
		"https://github.com/Owner/NameX/releases/download/v1/a.zip",
		"https://github.com/Owner/Nam/releases/download/v1/a.zip",
		"https://github.com/Owner/Name",
		"https://github.com/Owner/Name/releases/download",
		"https://github.com/owner/name/RELEASES/download/v1/a.zip",
		"http://github.com/owner/name/releases/download/v1/a.zip",
		"https://github.com/owner/name/releases/download/v1/../a.zip",
		"https://github.com/owner/name/releases/download/v1/%61.zip",
	} {
		if err := r.checkAssetURL(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestLatestAddonFailureIsAnError(t *testing.T) {
	c := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	withAddonRepo(t, "example/addons")
	if _, err := c.LatestAddon(context.Background()); err == nil || errors.Is(err, ErrNoRelease) {
		t.Errorf("err = %v", err)
	}
	c2 := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	withAddonRepo(t, "example/addons")
	if _, err := c2.LatestAddon(context.Background()); !errors.Is(err, ErrNoRelease) {
		t.Errorf("err = %v, want ErrNoRelease", err)
	}
}
