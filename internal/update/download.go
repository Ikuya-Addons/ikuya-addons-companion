package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Progress receives the cumulative bytes downloaded across both assets and
// their combined size (0 when a size is unknown).
type Progress func(done, total int64)

type progressTracker struct {
	fn    Progress
	done  int64
	total int64 // fixed before the first byte; 0 when unknown
	last  time.Time
}

func (p *progressTracker) add(n int) {
	p.done += int64(n)
	p.report(false)
}

func (p *progressTracker) report(force bool) {
	if p.fn == nil {
		return
	}
	if !force && time.Since(p.last) < 100*time.Millisecond {
		return
	}
	p.last = time.Now()
	p.fn(p.done, p.total)
}

var reservedNames = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true}

func init() {
	for i := '1'; i <= '9'; i++ {
		reservedNames["COM"+string(i)] = true
		reservedNames["LPT"+string(i)] = true
	}
}

// safeName accepts only names that are a single, plain Windows file name.
func safeName(name string) error {
	bad := fmt.Errorf("the release asset name %q is not allowed", name)
	if name == "" || name == "." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\:<>"|?*`) {
		return bad
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 {
			return bad
		}
	}
	if last := name[len(name)-1]; last == '.' || last == ' ' {
		return bad
	}
	stem, _, _ := strings.Cut(name, ".")
	if reservedNames[strings.ToUpper(strings.TrimRight(stem, " "))] {
		return bad
	}
	return nil
}

// checkAssetURL requires an asset to live under the release downloads of the
// repository the release was looked up in (Repo for a release made by hand):
// https://github.com/<repo>/releases/download/. The check is made on the parsed
// URL; userinfo, a port, a query, a fragment, escaped path characters and
// unclean paths are all refused. Tests that set allowInsecure may use their own
// server.
func (r Release) checkAssetURL(raw string) error {
	if allowInsecure {
		return nil
	}
	bad := errors.New("refusing to download from outside this project's GitHub releases")
	repo := r.Repo
	if repo == "" {
		repo = Repo
	}
	if !validRepo(repo) {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != "github.com" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return bad
	}
	// RawPath is only set when the path carries escapes that the default
	// encoding would not produce (such as %2F or %2e), so require it empty.
	if u.RawPath != "" || strings.ContainsAny(u.Path, `\%`) || path.Clean(u.Path) != u.Path {
		return bad
	}
	// The owner and name are compared without regard to case, as GitHub does; the
	// rest of the path must match exactly.
	const downloads = "/releases/download/"
	n := 1 + len(repo)
	if len(u.Path) < n || !strings.EqualFold(u.Path[:n], "/"+repo) || !strings.HasPrefix(u.Path[n:], downloads) {
		return bad
	}
	return nil
}

func (c *Client) get(ctx context.Context, url string) (*http.Response, error) {
	if !strings.HasPrefix(url, "https://") && !allowInsecure {
		return nil, errors.New("refusing to download from a non-HTTPS address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := c.httpClient(0).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, statusError(resp)
	}
	return resp, nil
}

// Fetch downloads checksums.txt and its signature, the companion executable
// (under whichever name the release gives it) and (unless r.SkipAddon, which
// leaves zipPath empty, as a companion-only release needs) the addon archive for
// r into dir (which must exist). The checksums are
// used only once their signature by SigningKey holds; both files' SHA-256
// digests are then checked against them. It returns the final paths. On any
// error every file it created is removed.
func (c *Client) Fetch(ctx context.Context, r Release, dir string, p Progress) (exePath, zipPath string, err error) {
	zipName, zipURL, zipOK := r.AddonAsset()
	exeName, exeURL, exeOK := r.CompanionAsset()
	sumsURL, sigURL := r.Assets[checksumsAsset], r.Assets[signatureAsset]
	switch {
	case SigningKey == "":
		return "", "", ErrNoSigningKey
	case !exeOK:
		return "", "", fmt.Errorf("the release has no %s", companionAssets[0])
	case !zipOK && !r.SkipAddon:
		if zipName == "" {
			zipName = "addon archive"
		}
		return "", "", fmt.Errorf("the release has no %s", zipName)
	case sumsURL == "":
		return "", "", fmt.Errorf("the release has no %s", checksumsAsset)
	case sigURL == "":
		return "", "", fmt.Errorf("the release has no %s", signatureAsset)
	}
	// A release may list the program under both of its names; the one the signed
	// checksums carry is the one downloaded, the preferred name first.
	exe := fetchItem{name: exeName, url: exeURL}
	for _, n := range companionAssets {
		if u := r.Assets[n]; u != "" && n != exeName {
			exe.alts = append(exe.alts, fetchItem{name: n, url: u})
		}
	}
	items := []fetchItem{exe}
	if !r.SkipAddon {
		items = append(items, fetchItem{name: zipName, url: zipURL})
	}
	paths, err := c.fetchVerified(ctx, r, dir, p, sumsURL, sigURL, items)
	if err != nil {
		return "", "", err
	}
	if r.SkipAddon {
		return paths[0], "", nil
	}
	return paths[0], paths[1], nil
}

// FetchAsset downloads the one release asset called name, together with
// checksums.txt and its signature, into dir (which must exist), with the same
// guarantees as Fetch: the checksums are used only once their signature by
// SigningKey holds, the asset must have an entry in them and match it, and on
// any error every file created is removed. name comes from the caller and is
// only accepted when it is a plain file name that the release lists.
func (c *Client) FetchAsset(ctx context.Context, r Release, name, dir string, p Progress) (path string, err error) {
	if SigningKey == "" {
		return "", ErrNoSigningKey
	}
	if err := safeName(name); err != nil {
		return "", err
	}
	url := r.Assets[name]
	sumsURL, sigURL := r.Assets[checksumsAsset], r.Assets[signatureAsset]
	switch {
	case url == "":
		return "", fmt.Errorf("the release has no %s", name)
	case sumsURL == "":
		return "", fmt.Errorf("the release has no %s", checksumsAsset)
	case sigURL == "":
		return "", fmt.Errorf("the release has no %s", signatureAsset)
	}
	paths, err := c.fetchVerified(ctx, r, dir, p, sumsURL, sigURL, []fetchItem{{name: name, url: url}})
	if err != nil {
		return "", err
	}
	return paths[0], nil
}

// fetchItem is one release asset to download: its file name and URL. alts are
// other names the same file may have, taken when the signed checksums have no
// entry for name but have one for an alternative.
type fetchItem struct {
	name, url string
	alts      []fetchItem
}

// choose returns the item to download for the signed checksums: the item itself
// when they carry its name, else the first alternative they carry, else the item
// (whose missing entry is then reported).
func (it fetchItem) choose(sums map[string]string) fetchItem {
	if sums[it.name] != "" {
		return it
	}
	for _, alt := range it.alts {
		if sums[alt.name] != "" {
			return alt
		}
	}
	return it
}

// fetchVerified checks every URL, downloads checksums.txt and verifies its
// signature, then downloads each item to "<name>.download", checks its digest
// against the signed checksums and renames it to its final name in dir. It
// returns the final paths in the order of items. On any error every file it
// created is removed. The caller has already checked SigningKey and that the
// URLs are present.
func (c *Client) fetchVerified(ctx context.Context, r Release, dir string, p Progress, sumsURL, sigURL string, items []fetchItem) (paths []string, err error) {
	urls := []string{sumsURL, sigURL}
	for _, it := range items {
		for _, cand := range append([]fetchItem{it}, it.alts...) {
			if err := safeName(cand.name); err != nil {
				return nil, err
			}
			urls = append(urls, cand.url)
		}
	}
	for _, u := range urls {
		if err := r.checkAssetURL(u); err != nil {
			return nil, err
		}
	}

	var created []string
	defer func() {
		if err != nil {
			for _, f := range created {
				os.Remove(f)
			}
		}
	}()

	sums, err := c.fetchChecksums(ctx, sumsURL, sigURL)
	if err != nil {
		return nil, err
	}
	items = slices.Clone(items)
	for i, it := range items {
		items[i] = it.choose(sums)
		if sums[items[i].name] == "" {
			return nil, fmt.Errorf("checksums.txt has no entry for %s", it.name)
		}
	}

	pt := &progressTracker{fn: p}
	var total int64
	for _, it := range items {
		size := r.Sizes[it.name]
		if size <= 0 {
			total = 0
			break
		}
		total += size
	}
	pt.total = total
	for _, it := range items {
		tmp := filepath.Join(dir, it.name+".download")
		created = append(created, tmp)
		if err = c.download(ctx, it.url, tmp, it.name, sums[it.name], pt); err != nil {
			return nil, err
		}
	}
	for _, it := range items {
		final := filepath.Join(dir, it.name)
		if err = os.Rename(filepath.Join(dir, it.name+".download"), final); err != nil {
			return nil, err
		}
		created = append(created, final)
		paths = append(paths, final)
	}
	pt.report(true)
	return paths, nil
}

// fetchChecksums downloads checksums.txt and its signature and returns the
// checksums, once the signature is found to be SigningKey's.
func (c *Client) fetchChecksums(ctx context.Context, url, sigURL string) (map[string]string, error) {
	data, err := c.fetchSmall(ctx, url, checksumsAsset, maxChecksumsText)
	if err != nil {
		return nil, err
	}
	sig, err := c.fetchSmall(ctx, sigURL, signatureAsset, maxSignatureText)
	if err != nil {
		return nil, err
	}
	if err := Verify(SigningKey, data, string(sig)); err != nil {
		return nil, err
	}
	return ParseChecksums(string(data))
}

// fetchSmall downloads a text asset of at most limit bytes.
func (c *Client) fetchSmall(ctx context.Context, url, name string, limit int) ([]byte, error) {
	resp, err := c.get(ctx, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", name, err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s is larger than expected", name)
	}
	return data, nil
}

// download streams url into path, checking size and digest. The caller removes
// path on error.
func (c *Client) download(ctx context.Context, url, path, name, wantSum string, pt *progressTracker) error {
	resp, err := c.get(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength > maxAssetBytes {
		return fmt.Errorf("%s is larger than the %d MiB limit", name, maxAssetBytes>>20)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	var written int64
	buf := make([]byte, 32<<10)
	body := io.LimitReader(resp.Body, maxAssetBytes+1)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxAssetBytes {
				f.Close()
				return fmt.Errorf("%s is larger than the %d MiB limit", name, maxAssetBytes>>20)
			}
			h.Write(buf[:n])
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return werr
			}
			pt.add(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != wantSum {
		return fmt.Errorf("the download of %s does not match its checksum", name)
	}
	return nil
}
