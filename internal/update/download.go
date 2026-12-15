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

// checkAssetURL requires an asset to live under this build's own release
// downloads: https://github.com/<Repo>/releases/download/. The check is made
// on the parsed URL; userinfo, a port, a query, a fragment, escaped path
// characters and unclean paths are all refused. Tests that set allowInsecure
// may use their own server.
func checkAssetURL(raw string) error {
	if allowInsecure {
		return nil
	}
	bad := errors.New("refusing to download from outside this project's GitHub releases")
	if !validRepo(Repo) {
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
	if !strings.HasPrefix(u.Path, "/"+Repo+"/releases/download/") {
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
// and the addon archive for r into dir (which must exist). The checksums are
// used only once their signature by SigningKey holds; both files' SHA-256
// digests are then checked against them. It returns the final paths. On any
// error every file it created is removed.
func (c *Client) Fetch(ctx context.Context, r Release, dir string, p Progress) (exePath, zipPath string, err error) {
	zipName, zipURL, zipOK := r.AddonAsset()
	exeURL, exeOK := r.CompanionAsset()
	sumsURL, sigURL := r.Assets[checksumsAsset], r.Assets[signatureAsset]
	switch {
	case SigningKey == "":
		return "", "", ErrNoSigningKey
	case !exeOK:
		return "", "", fmt.Errorf("the release has no %s", companionAsset)
	case !zipOK:
		return "", "", fmt.Errorf("the release has no %s", zipName)
	case sumsURL == "":
		return "", "", fmt.Errorf("the release has no %s", checksumsAsset)
	case sigURL == "":
		return "", "", fmt.Errorf("the release has no %s", signatureAsset)
	}
	if err := safeName(zipName); err != nil {
		return "", "", err
	}
	for _, u := range []string{exeURL, zipURL, sumsURL, sigURL} {
		if err := checkAssetURL(u); err != nil {
			return "", "", err
		}
	}

	exeTmp := filepath.Join(dir, companionAsset+".download")
	zipTmp := filepath.Join(dir, zipName+".download")
	exeFinal := filepath.Join(dir, companionAsset)
	zipFinal := filepath.Join(dir, zipName)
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
		return "", "", err
	}
	for _, name := range []string{companionAsset, zipName} {
		if sums[name] == "" {
			return "", "", fmt.Errorf("checksums.txt has no entry for %s", name)
		}
	}

	pt := &progressTracker{fn: p}
	if exeSize, zipSize := r.Sizes[companionAsset], r.Sizes[zipName]; exeSize > 0 && zipSize > 0 {
		pt.total = exeSize + zipSize
	}
	created = append(created, exeTmp)
	if err = c.download(ctx, exeURL, exeTmp, companionAsset, sums[companionAsset], pt); err != nil {
		return "", "", err
	}
	created = append(created, zipTmp)
	if err = c.download(ctx, zipURL, zipTmp, zipName, sums[zipName], pt); err != nil {
		return "", "", err
	}

	if err = os.Rename(exeTmp, exeFinal); err != nil {
		return "", "", err
	}
	created = append(created, exeFinal)
	if err = os.Rename(zipTmp, zipFinal); err != nil {
		return "", "", err
	}
	pt.report(true)
	return exeFinal, zipFinal, nil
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
