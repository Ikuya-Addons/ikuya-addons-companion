// Package update looks up the latest published release on GitHub and downloads
// it with SHA-256 verification. It is the only code that talks to GitHub (the
// one other network client is lyrics.Client, for lrclib.net): every request
// is a plain GET that carries a fixed User-Agent and Accept header and nothing
// else (no query string, no version, no identifiers).
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/wowify/wowify/companion/internal/addon"
)

// Repo is the "owner/name" of the GitHub repository that publishes releases.
// It is set at build time; empty means updates are not set up.
var Repo = ""

var (
	// ErrNotConfigured means this build has no release repository.
	ErrNotConfigured = errors.New("updates are not set up in this build")
	// ErrNoRelease means GitHub has no published release to offer.
	ErrNoRelease = errors.New("no published release yet")
)

// UserAgent is the User-Agent every request the companion makes carries.
const UserAgent = "WoWify-companion"

const (
	defaultBaseURL   = "https://api.github.com"
	defaultUserAgent = UserAgent
	companionAsset   = "wowify-companion.exe"
	checksumsAsset   = "checksums.txt"

	maxReleaseJSON   = 2 << 20
	maxChecksumsText = 64 << 10
)

var (
	repoPattern     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	versionPattern  = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	addonZipPattern = regexp.MustCompile(`^WoWify-(\d+\.\d+\.\d+)\.zip$`)
)

func validRepo(repo string) bool {
	if !repoPattern.MatchString(repo) {
		return false
	}
	for seg := range strings.SplitSeq(repo, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// allowInsecure lets tests talk to an httptest server over plain HTTP.
var allowInsecure = false

// maxAssetBytes caps one downloaded asset. A variable so tests can lower it.
var maxAssetBytes int64 = 200 << 20

// Release describes one published release.
type Release struct {
	Version string // tag without the leading v, e.g. "0.2.0"
	// AddonVersion is the version of the addon archives, which can be older
	// than Version. It comes from the one asset named WoWify-X.Y.Z.zip and is
	// empty when the release has none or several.
	AddonVersion string
	// SkipAddon asks Fetch not to download the addon archive (the caller
	// already has that addon version). It is set by the caller, never parsed.
	SkipAddon bool
	Notes     string            // release notes as written on GitHub
	PageURL   string            // the release's web page
	Assets    map[string]string // asset name -> download URL
	Sizes     map[string]int64  // asset name -> size in bytes from the release listing
}

// Client fetches releases. The zero value works.
type Client struct {
	HTTP      *http.Client // nil: 30 s timeout for lookups, no overall timeout for downloads
	BaseURL   string       // default https://api.github.com
	UserAgent string       // default WoWify-companion
}

type releaseJSON struct {
	TagName    string `json:"tag_name"`
	Body       string `json:"body"`
	HTMLURL    string `json:"html_url"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (c *Client) userAgent() string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return defaultUserAgent
}

func (c *Client) baseURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return defaultBaseURL
}

// httpClient returns a copy of the configured client (or a default one) whose
// redirects stay on HTTPS. timeout applies only when no client was supplied.
func (c *Client) httpClient(timeout time.Duration) *http.Client {
	var hc http.Client
	if c.HTTP != nil {
		hc = *c.HTTP
	} else {
		hc.Timeout = timeout
	}
	hc.CheckRedirect = checkRedirect
	return &hc
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	if allowInsecure {
		return nil
	}
	if req.URL.Scheme != "https" {
		return errors.New("refusing a redirect to a non-HTTPS address")
	}
	if req.URL.User != nil || req.URL.Port() != "" || !githubHost(req.URL.Hostname()) {
		return errors.New("refusing a redirect to an address outside GitHub")
	}
	return nil
}

// githubHost reports whether host is one GitHub serves releases from.
func githubHost(host string) bool {
	host = strings.ToLower(host)
	return host == "github.com" || host == "api.github.com" ||
		strings.HasSuffix(host, ".githubusercontent.com")
}

func statusError(resp *http.Response) error {
	return fmt.Errorf("GitHub answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
}

// Latest returns the newest published release. Drafts and pre-releases and a
// missing release all read as ErrNoRelease.
func (c *Client) Latest(ctx context.Context) (Release, error) {
	if Repo == "" {
		return Release{}, ErrNotConfigured
	}
	if !validRepo(Repo) {
		return Release{}, fmt.Errorf("update repository %q is not valid", Repo)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL()+"/repos/"+Repo+"/releases/latest", nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.httpClient(30 * time.Second).Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Release{}, fmt.Errorf("%w (GitHub answered 404 Not Found)", ErrNoRelease)
	}
	if resp.StatusCode != http.StatusOK {
		return Release{}, statusError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseJSON+1))
	if err != nil {
		return Release{}, err
	}
	if len(data) > maxReleaseJSON {
		return Release{}, errors.New("the release information is larger than expected")
	}
	var rj releaseJSON
	if err := json.Unmarshal(data, &rj); err != nil {
		return Release{}, fmt.Errorf("could not read the release information: %w", err)
	}
	if rj.Draft || rj.Prerelease {
		return Release{}, ErrNoRelease
	}
	version := strings.TrimPrefix(rj.TagName, "v")
	if !versionPattern.MatchString(version) {
		return Release{}, fmt.Errorf("the release tag %q is not a version", rj.TagName)
	}
	r := Release{Version: version, Notes: rj.Body, PageURL: rj.HTMLURL, Assets: map[string]string{}, Sizes: map[string]int64{}}
	addonVersions := 0
	for _, a := range rj.Assets {
		r.Assets[a.Name] = a.URL
		r.Sizes[a.Name] = a.Size
		if m := addonZipPattern.FindStringSubmatch(a.Name); m != nil {
			r.AddonVersion = m[1]
			addonVersions++
		}
	}
	if addonVersions != 1 {
		r.AddonVersion = ""
	}
	return r, nil
}

// Newer reports whether the release is strictly higher than the given version.
// It is false when the two cannot be compared.
func (r Release) Newer(than string) bool {
	cmp, ok := addon.Compare(r.Version, than)
	return ok && cmp > 0
}

// CompanionAsset returns the download URL of the companion executable.
func (r Release) CompanionAsset() (url string, ok bool) {
	url, ok = r.Assets[companionAsset]
	return url, ok && url != ""
}

// AddonAsset returns the name and download URL of the addon archive.
func (r Release) AddonAsset() (name, url string, ok bool) {
	if r.AddonVersion == "" {
		return "", "", false
	}
	name = "WoWify-" + r.AddonVersion + ".zip"
	url, ok = r.Assets[name]
	return name, url, ok && url != ""
}

// FullPlayerAsset returns the name and download URL of the optional
// WoWify_FullPlayer addon archive.
func (r Release) FullPlayerAsset() (name, url string, ok bool) {
	if r.AddonVersion == "" {
		return "", "", false
	}
	name = "WoWify_FullPlayer-" + r.AddonVersion + ".zip"
	url, ok = r.Assets[name]
	return name, url, ok && url != ""
}

// ParseChecksums reads "<hex sha256>  <name>" lines, ignoring blank ones and
// accepting CRLF. Digests come back lower-case.
func ParseChecksums(text string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		sum, name, found := strings.Cut(line, "  ")
		name = strings.TrimSpace(name)
		if !found || name == "" || !isSHA256Hex(sum) {
			return nil, fmt.Errorf("checksums.txt line %d is not a checksum entry", i+1)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("checksums.txt lists %s more than once", name)
		}
		out[name] = strings.ToLower(sum)
	}
	return out, nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
