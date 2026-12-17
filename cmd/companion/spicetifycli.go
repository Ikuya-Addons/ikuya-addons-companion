package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/app"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetifycli"
)

// readWait bounds the quick questions put to Spicetify: its version and
// whether it lists the extension.
const readWait = 30 * time.Second

var errNoSpicetify = errors.New("Spicetify is not installed")

// spicetifyCLI is app.SpicetifyCLI over internal/spicetifycli.
type spicetifyCLI struct {
	runner  spicetifycli.Runner
	client  *spicetifycli.Client
	tempDir string // under the companion's own folder; "" when there is none
}

// newSpicetifyCLI makes the adapter. configPath is the config file's path,
// whose folder holds the download's temporary files. A stale download and a
// half-finished replacement of spicetify.exe, left by a run that was cut short,
// are put right here.
func newSpicetifyCLI(configPath string) *spicetifyCLI {
	c := &spicetifyCLI{runner: spicetifycli.NewRunner(), client: &spicetifycli.Client{}}
	if configPath != "" {
		c.tempDir = filepath.Join(filepath.Dir(configPath), "spicetify-download")
		_ = os.RemoveAll(c.tempDir)
	}
	if dir, ok := spicetifycli.OfficialDir(); ok {
		spicetifycli.RepairExe(filepath.Join(dir, "spicetify.exe"))
	}
	return c
}

func (c *spicetifyCLI) options(progress func(string)) spicetifycli.Options {
	o := spicetifycli.Options{
		Runner:          c.runner,
		Client:          c.client,
		LocalAppData:    os.Getenv("LOCALAPPDATA"),
		AppData:         os.Getenv("APPDATA"),
		TempDir:         c.tempDir,
		WriteExtension:  spicetify.Install,
		RemoveExtension: spicetify.Remove,
	}
	if progress != nil {
		o.Progress = func(s spicetifycli.Step) { progress(string(s)) }
	}
	return o
}

func kindName(k spicetifycli.Kind) string {
	switch k {
	case spicetifycli.Managed:
		return "managed"
	case spicetifycli.External:
		return "external"
	}
	return ""
}

func (c *spicetifyCLI) Locate() (string, string) {
	in := spicetifycli.Locate()
	if in.Kind == spicetifycli.None {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), readWait)
	defer cancel()
	v, _ := spicetifycli.Version(ctx, c.runner, in.Exe)
	return kindName(in.Kind), v
}

func (c *spicetifyCLI) SpotifyInstalled() bool { return spicetifycli.SpotifyInstalled() }

func (c *spicetifyCLI) Registered() bool {
	in := spicetifycli.Locate()
	if in.Kind == spicetifycli.None {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), readWait)
	defer cancel()
	return spicetifycli.Registered(ctx, c.runner, in.Exe)
}

// UserDataKept says whether removing the folders would leave the user data
// folder. It reads the environment only and runs no program.
func (c *spicetifyCLI) UserDataKept() bool {
	return spicetifycli.UserDataKept(spicetifycli.Locate(), os.Getenv("APPDATA"), os.Getenv("SPICETIFY_CONFIG"))
}

// Fingerprint looks only at the disk, never runs a program: which Spicetify
// is found, its program's size and time, Spicetify's configuration file, the
// WoWify extension file and whether a Spotify is installed. It changes when
// Spicetify is installed, updated, removed or reconfigured by another tool.
func (c *spicetifyCLI) Fingerprint() string {
	in := spicetifycli.Locate()
	var b strings.Builder
	fmt.Fprintf(&b, "%d|%s|", in.Kind, in.Exe)
	stat := func(p string) {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%d@%d|", fi.Size(), fi.ModTime().UnixNano())
		} else {
			b.WriteString("-|")
		}
	}
	if in.Kind != spicetifycli.None {
		stat(in.Exe)
	}
	root := os.Getenv("SPICETIFY_CONFIG")
	if root == "" {
		root = filepath.Join(os.Getenv("APPDATA"), "spicetify")
	}
	stat(filepath.Join(root, "config-xpui.ini"))
	stat(filepath.Join(root, "Extensions", "wowify.js"))
	fmt.Fprintf(&b, "%v", spicetifycli.SpotifyInstalled())
	return b.String()
}

func (c *spicetifyCLI) Register(ctx context.Context, progress func(string)) error {
	in, err := c.located()
	if err != nil {
		return err
	}
	return spicetifycli.RegisterExtension(ctx, c.options(progress), in)
}

func (c *spicetifyCLI) UnregisterExtension(ctx context.Context, progress func(string)) error {
	in, err := c.located()
	if err != nil {
		return err
	}
	return spicetifycli.UnregisterExtension(ctx, c.options(progress), in)
}

func (c *spicetifyCLI) Latest(ctx context.Context) (string, error) {
	rel, err := c.client.Latest(ctx, spicetifycli.RepoCLI)
	return rel.Version, err
}

func (c *spicetifyCLI) Install(ctx context.Context, marketplace bool, progress func(string)) (string, bool, error) {
	return spicetifycli.InstallCLI(ctx, c.options(progress), marketplace)
}

// located is the Spicetify found right now, or an error.
func (c *spicetifyCLI) located() (spicetifycli.Install, error) {
	in := spicetifycli.Locate()
	if in.Kind == spicetifycli.None {
		return in, errNoSpicetify
	}
	return in, nil
}

func (c *spicetifyCLI) Update(ctx context.Context, progress func(string)) (string, error) {
	in, err := c.located()
	if err != nil {
		return "", err
	}
	return spicetifycli.UpdateCLI(ctx, c.options(progress), in)
}

func (c *spicetifyCLI) Apply(ctx context.Context, progress func(string)) error {
	in, err := c.located()
	if err != nil {
		return err
	}
	return spicetifycli.Apply(ctx, c.options(progress), in)
}

func (c *spicetifyCLI) Marketplace(ctx context.Context, progress func(string)) error {
	in, err := c.located()
	if err != nil {
		return err
	}
	return spicetifycli.InstallMarketplace(ctx, c.options(progress), in, true)
}

func (c *spicetifyCLI) Remove(ctx context.Context, deleteFolders bool, progress func(string)) ([]string, error) {
	in, err := c.located()
	if err != nil {
		return nil, err
	}
	return spicetifycli.Remove(ctx, c.options(progress), in, deleteFolders)
}

var _ app.SpicetifyCLI = (*spicetifyCLI)(nil)

// spotifyAppRunning says the Windows media session belongs to the Spotify app.
func (d *directLink) spotifyAppRunning() bool {
	p := d.session()
	return p != nil && media.IsSpotify(p.AppID())
}

// playingKnown reports whether any music source is playing and whether that is
// positive evidence. Every source the companion has is asked: the direct
// connection, the Spicetify extension and the Windows media session (Spotify's
// own while it has one, otherwise whichever app plays). It is known only when
// the media session could be read; with none readable nothing is certain.
// Called from workers only.
func playingKnown(d *directLink, spot *spotifyLink) func() (playing, known bool) {
	return func() (bool, bool) {
		now := time.Now()
		if d.src.State(now).Playing {
			return true, true
		}
		if srv := spot.server(); srv != nil && srv.Player().State(now).Playing {
			return true, true
		}
		p := d.session()
		if p == nil {
			return false, false
		}
		return p.State(now).Playing, true
	}
}
