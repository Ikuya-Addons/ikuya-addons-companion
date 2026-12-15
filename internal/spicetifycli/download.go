package spicetifycli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

const (
	colorINIPath = "/spicetify/marketplace/main/resources/color.ini"
	colorINIURL  = "https://raw.githubusercontent.com" + colorINIPath
)

// checkAssetURL requires an asset to live under the release downloads of
// repo: https://github.com/<repo>/releases/download/. The check is made on
// the parsed URL; userinfo, a port, a query, a fragment, escaped characters
// and unclean paths are all refused.
func checkAssetURL(raw, repo string) error {
	bad := errors.New("refusing to download from outside the project's GitHub releases")
	if !allowedRepo(repo) {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return bad
	}
	if allowInsecure && (u.Scheme == "http" || u.Scheme == "https") && loopback(u.Hostname()) {
		// a test server
	} else if u.Scheme != "https" || u.Host != "github.com" {
		return bad
	}
	// RawPath is only set when the path carries escapes the default encoding
	// would not produce (such as %2F or %2e), so require it empty.
	if u.RawPath != "" || strings.ContainsAny(u.Path, `\%`) || path.Clean(u.Path) != u.Path {
		return bad
	}
	if !strings.HasPrefix(u.Path, "/"+repo+"/releases/download/") {
		return bad
	}
	return nil
}

// Download fetches a release asset into dest. The URL must be one of repo's
// release downloads and the asset must carry a SHA-256 digest, which the
// bytes must match. At most limit bytes are accepted. progress, if set, gets
// the bytes done and the total (0 when unknown). On any error dest is removed.
func (c *Client) Download(ctx context.Context, a Asset, repo, dest string, limit int64, progress func(done, total int64)) (err error) {
	if err := checkAssetURL(a.URL, repo); err != nil {
		return err
	}
	if !hexPattern.MatchString(a.SHA256) {
		return fmt.Errorf("%s has no usable SHA-256 digest; refusing to download it", a.Name)
	}
	if limit <= 0 {
		return errors.New("download limit must be positive")
	}
	want := strings.ToLower(a.SHA256)
	resp, err := c.get(ctx, a.URL, "application/octet-stream", 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return fmt.Errorf("%s is larger than the %d MiB limit", a.Name, limit>>20)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = a.Size
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(dest)
		}
	}()
	h := sha256.New()
	var done int64
	var last time.Time
	buf := make([]byte, 32<<10)
	body := io.LimitReader(resp.Body, limit+1)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			done += int64(n)
			if done > limit {
				return fmt.Errorf("%s is larger than the %d MiB limit", a.Name, limit>>20)
			}
			h.Write(buf[:n])
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			if progress != nil && time.Since(last) >= 100*time.Millisecond {
				last = time.Now()
				progress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return fmt.Errorf("the download of %s does not match its checksum", a.Name)
	}
	if progress != nil {
		progress(done, done)
	}
	return nil
}

var errTooLarge = errors.New("the file is larger than expected")

// FetchSmall downloads the one small raw file this program needs (the
// Marketplace placeholder theme's color.ini), at most limit bytes.
func (c *Client) FetchSmall(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	if rawURL != colorINIURL {
		u, err := url.Parse(rawURL)
		if !allowInsecure || err != nil || u.Path != colorINIPath || u.RawQuery != "" || u.Fragment != "" ||
			u.User != nil || !loopback(u.Hostname()) {
			return nil, errors.New("refusing to fetch anything but the Marketplace color.ini")
		}
	}
	resp, err := c.get(ctx, rawURL, "text/plain", 30*time.Second)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}
