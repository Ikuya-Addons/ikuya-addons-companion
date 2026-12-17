package spicetifycli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// UserAgent is the User-Agent every request carries.
const UserAgent = brand.Short

const (
	defaultBaseURL = "https://api.github.com"
	maxReleaseJSON = 2 << 20
	maxRedirects   = 5

	// RepoCLI and RepoMarketplace are the only repositories this package talks to.
	RepoCLI         = "spicetify/cli"
	RepoMarketplace = "spicetify/marketplace"
)

var (
	tagPattern    = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	digestPattern = regexp.MustCompile(`^sha256:([0-9a-fA-F]{64})$`)
	hexPattern    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	runtimeArch   = runtime.GOARCH
)

// allowInsecure lets tests talk to an httptest server on the loopback over
// plain HTTP. Hosts other than the loopback stay refused.
var allowInsecure = false

func allowedRepo(repo string) bool { return repo == RepoCLI || repo == RepoMarketplace }

// Asset is one downloadable file of a release.
type Asset struct {
	Name   string
	URL    string
	SHA256 string // lower-case hex from the release's digest; empty when GitHub gave none
	Size   int64
}

// Release is a published, non-draft, non-prerelease release.
type Release struct {
	Version string // tag without the leading v
	Assets  []Asset
}

// Client fetches releases and their files. The zero value works.
type Client struct {
	HTTP *http.Client // nil: a plain client; lookups get a 30 s timeout, downloads none
	base string       // the API address; empty means https://api.github.com (tests set it)
}

func (c *Client) apiBase() string {
	if c.base != "" {
		return strings.TrimRight(c.base, "/")
	}
	return defaultBaseURL
}

// httpClient returns a copy of the configured client whose redirects are
// checked and which keeps no cookies.
func (c *Client) httpClient(timeout time.Duration) *http.Client {
	var hc http.Client
	if c.HTTP != nil {
		hc = *c.HTTP
	} else {
		hc.Timeout = timeout
		if t, ok := http.DefaultTransport.(*http.Transport); ok {
			tr := t.Clone()
			tr.ResponseHeaderTimeout = idleTimeout
			hc.Transport = tr
		}
	}
	hc.Jar = nil
	hc.CheckRedirect = checkRedirect
	return &hc
}

func loopback(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// githubHost reports whether host is one GitHub serves releases from.
func githubHost(host string) bool {
	host = strings.ToLower(host)
	switch host {
	case "github.com", "api.github.com", "objects.githubusercontent.com",
		"release-assets.githubusercontent.com", "raw.githubusercontent.com":
		return true
	}
	return false
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return errors.New("too many redirects")
	}
	u := req.URL
	if allowInsecure && loopback(u.Hostname()) {
		return nil
	}
	if u.Scheme != "https" {
		return errors.New("refusing a redirect to a non-HTTPS address")
	}
	if u.User != nil || u.Port() != "" || !githubHost(u.Hostname()) {
		return errors.New("refusing a redirect to an address outside GitHub")
	}
	return nil
}

// idleTimeout is how long a request may go without a byte arriving, from the
// request itself until its response headers and then between reads of the
// body. A variable so tests can shorten it.
var idleTimeout = 30 * time.Second

// stallBody ends a response body that stops delivering bytes: a timer, reset
// by every read that returns data, cancels the request.
type stallBody struct {
	io.ReadCloser
	timer   *time.Timer
	cancel  context.CancelFunc
	stalled *atomic.Bool
}

func (b *stallBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(idleTimeout)
	}
	if err != nil && err != io.EOF && b.stalled.Load() {
		err = errStalled
	}
	return n, err
}

func (b *stallBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

var errStalled = errors.New("the download stalled: no data arrived for too long")

func (c *Client) get(ctx context.Context, rawURL, accept string, timeout time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	var stalled atomic.Bool
	timer := time.AfterFunc(idleTimeout, func() { stalled.Store(true); cancel() })
	fail := func(err error) (*http.Response, error) {
		timer.Stop()
		cancel()
		if stalled.Load() {
			err = errStalled
		}
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", accept)
	resp, err := c.httpClient(timeout).Do(req)
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return fail(fmt.Errorf("GitHub answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode)))
	}
	timer.Reset(idleTimeout)
	resp.Body = &stallBody{ReadCloser: resp.Body, timer: timer, cancel: cancel, stalled: &stalled}
	return resp, nil
}

type releaseJSON struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

// Latest returns the newest published release of repo, which must be
// spicetify/cli or spicetify/marketplace.
func (c *Client) Latest(ctx context.Context, repo string) (Release, error) {
	if !allowedRepo(repo) {
		return Release{}, fmt.Errorf("repository %q is not one this program uses", repo)
	}
	base := c.apiBase()
	if u, err := url.Parse(base); err != nil || (u.Scheme != "https" && (!allowInsecure || !loopback(u.Hostname()))) {
		return Release{}, errors.New("refusing a non-HTTPS release address")
	}
	resp, err := c.get(ctx, base+"/repos/"+repo+"/releases/latest", "application/vnd.github+json", 30*time.Second)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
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
		return Release{}, errors.New("the latest release is not a published release")
	}
	if !tagPattern.MatchString(rj.TagName) {
		return Release{}, fmt.Errorf("the release tag %q is not a version", rj.TagName)
	}
	rel := Release{Version: strings.TrimPrefix(rj.TagName, "v")}
	for _, a := range rj.Assets {
		as := Asset{Name: a.Name, URL: a.URL, Size: a.Size}
		if m := digestPattern.FindStringSubmatch(a.Digest); m != nil {
			as.SHA256 = strings.ToLower(m[1])
		}
		rel.Assets = append(rel.Assets, as)
	}
	return rel, nil
}

// CLIAssetName is the name of the Windows command-line zip of a release.
// goarch is amd64, arm64 or 386; anything else gives "".
func CLIAssetName(version, goarch string) string {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "x32"}[goarch]
	if arch == "" {
		return ""
	}
	return "spicetify-" + version + "-windows-" + arch + ".zip"
}

// MachineArch is the machine's architecture as a GOARCH value, which can
// differ from this program's own when it runs under emulation.
func MachineArch() string { return machineArch(os.Getenv) }

func machineArch(getenv func(string) string) string {
	for _, k := range []string{"PROCESSOR_ARCHITEW6432", "PROCESSOR_ARCHITECTURE"} {
		switch strings.ToUpper(getenv(k)) {
		case "AMD64":
			return "amd64"
		case "ARM64":
			return "arm64"
		case "X86":
			return "386"
		}
	}
	return runtimeArch
}

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p == "" || p[0] == '+' || p[0] == '-' {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Newer reports whether latest is strictly higher than have, comparing
// X.Y.Z numerically. It is false when either cannot be read.
func Newer(latest, have string) bool {
	l, ok1 := parseVersion(latest)
	h, ok2 := parseVersion(have)
	if !ok1 || !ok2 {
		return false
	}
	for i := range l {
		if l[i] != h[i] {
			return l[i] > h[i]
		}
	}
	return false
}
