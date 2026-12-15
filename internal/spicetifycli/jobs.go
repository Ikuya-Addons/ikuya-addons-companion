package spicetifycli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Step names the part of a job that is running or that failed.
type Step string

const (
	StepDownload    Step = "download"
	StepUnpack      Step = "unpack"
	StepSetup       Step = "setup"
	StepMarketplace Step = "marketplace"
	StepApply       Step = "apply"
	StepRestore     Step = "restore"
	StepDelete      Step = "delete"
)

// Options is what every job needs.
type Options struct {
	Runner Runner
	Client *Client // nil: the zero Client
	// LocalAppData and AppData are %LOCALAPPDATA% and %APPDATA%.
	LocalAppData, AppData string
	// TempDir is where the downloaded zip lives while it is used.
	TempDir string
	// WriteExtension puts wowify.js into Spicetify's Extensions folder and
	// RemoveExtension takes it out again.
	WriteExtension, RemoveExtension func() error
	// Progress, if set, is told which step is starting.
	Progress func(Step)
}

// JobError is a failed job: the step that failed, up to three cleaned lines
// the failing command printed (for the window only, never for the log) and
// the underlying error.
type JobError struct {
	Step  Step
	Lines []string
	Err   error
}

// Error names the step only; the command's output and any path stay out of it.
func (e *JobError) Error() string { return "spicetify: the " + string(e.Step) + " step failed" }

// Unwrap returns the underlying error.
func (e *JobError) Unwrap() error { return e.Err }

const (
	cliZipLimit         = 64 << 20
	marketplaceZipLimit = 16 << 20
	colorINILimit       = 64 << 10
	extensionName       = "wowify.js"
	marketplaceAsset    = "marketplace.zip"
	marketplaceTop      = "marketplace-dist"
	errorLines          = 3
)

// Variables so tests can shorten the waits and point the color.ini fetch at
// a test server.
var (
	shortWait    = 2 * time.Minute  // an ordinary command
	longWait     = 5 * time.Minute  // backup, apply and restore
	downloadWait = 10 * time.Minute // all of one download, besides the idle limit
	colorURL     = colorINIURL
)

type job struct {
	o    Options
	last Step
}

func newJob(o Options) *job { return &job{o: o} }

func (j *job) client() *Client {
	if j.o.Client != nil {
		return j.o.Client
	}
	return &Client{}
}

// enter reports a step when it differs from the last one reported.
func (j *job) enter(s Step) {
	if s == j.last {
		return
	}
	j.last = s
	if j.o.Progress != nil {
		j.o.Progress(s)
	}
}

func stepErr(step Step, err error) error { return &JobError{Step: step, Err: err} }

// commandErr judges a finished command: it failed when it could not be
// started, did not finish, or exited non-zero. The lines are what it printed.
func commandErr(step Step, out string, exit int, err error) error {
	if err == nil && exit == 0 {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("exited with code %d", exit)
	}
	return &JobError{Step: step, Lines: LastLines(out, errorLines), Err: err}
}

// run runs an ordinary command: killed if the caller's context ends or after
// two minutes.
func (j *job) run(ctx context.Context, step Step, exe string, args ...string) (string, error) {
	c, cancel := context.WithTimeout(ctx, shortWait)
	defer cancel()
	out, exit, err := j.o.Runner.Run(c, exe, args...)
	return out, commandErr(step, out, exit, err)
}

// runLong runs a command that changes the Spotify app. It is never killed:
// the caller's cancellation is cut off, and after five minutes the job only
// stops waiting.
func (j *job) runLong(ctx context.Context, step Step, exe string, args ...string) (string, error) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), longWait)
	defer cancel()
	out, exit, err := j.o.Runner.RunToEnd(c, exe, args...)
	return out, commandErr(step, out, exit, err)
}

// userData asks for Spicetify's user data folder with an ordinary command's
// wait. The fallback comes from Options.AppData, never from the process
// environment. It returns "" when the answer is not an absolute, cleaned,
// local path.
func (j *job) userData(ctx context.Context, exe string) string {
	c, cancel := context.WithTimeout(ctx, shortWait)
	defer cancel()
	ud := userDataFrom(c, j.o.Runner, exe, j.o.AppData)
	if !localAbs(ud) {
		return ""
	}
	return ud
}

// apply is `backup apply`, and if that fails `restore backup apply` once.
// When both fail the error is the second one's, since that is the state the
// machine is left in. When the first did not finish in its wait it is still
// running, so no second Spicetify is started on top of it.
func (j *job) apply(ctx context.Context, exe string) error {
	j.enter(StepApply)
	// UNVERIFIED: `backup apply` backs up a clean Spotify, applies the
	// configuration and restarts Spotify; its output and run time are not known.
	_, first := j.runLong(ctx, StepApply, exe, "backup", "apply")
	if first == nil {
		return nil
	}
	if errors.Is(first, context.DeadlineExceeded) || errors.Is(first, context.Canceled) {
		return first
	}
	// UNVERIFIED: `restore backup apply` is what Spicetify's own documentation
	// gives for an apply that fails after Spotify updated.
	_, second := j.runLong(ctx, StepApply, exe, "restore", "backup", "apply")
	return second
}

// fetch downloads the asset chosen by pick from repo's latest release into a
// temporary zip and returns the version and the zip's path. The caller
// removes the zip. Latest and the download share one overall deadline.
func (j *job) fetch(ctx context.Context, repo string, limit int64, pick func(Release) string) (string, string, error) {
	j.enter(StepDownload)
	ctx, cancel := context.WithTimeout(ctx, downloadWait)
	defer cancel()
	c := j.client()
	rel, err := c.Latest(ctx, repo)
	if err != nil {
		return "", "", stepErr(StepDownload, err)
	}
	name := pick(rel)
	var asset *Asset
	for i := range rel.Assets {
		if name != "" && rel.Assets[i].Name == name {
			asset = &rel.Assets[i]
		}
	}
	if asset == nil {
		return "", "", stepErr(StepDownload, errors.New("the release has no file for this machine"))
	}
	if err := os.MkdirAll(j.o.TempDir, 0o755); err != nil {
		return "", "", stepErr(StepDownload, err)
	}
	f, err := os.CreateTemp(j.o.TempDir, "spicetify-*.zip")
	if err != nil {
		return "", "", stepErr(StepDownload, err)
	}
	dest := f.Name()
	f.Close()
	if err := c.Download(ctx, *asset, repo, dest, limit, nil); err != nil {
		os.Remove(dest)
		return "", "", stepErr(StepDownload, err)
	}
	return rel.Version, dest, nil
}

// unzip unpacks zipPath into dest, creating it first.
func (j *job) unzip(zipPath, dest, strip string) error {
	j.enter(StepUnpack)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return stepErr(StepUnpack, err)
	}
	if err := Unzip(zipPath, dest, strip); err != nil {
		return stepErr(StepUnpack, err)
	}
	return nil
}

func (j *job) checkRoots() error {
	if !filepath.IsAbs(j.o.LocalAppData) || !filepath.IsAbs(j.o.AppData) {
		return errors.New("the application data folders are not known")
	}
	return nil
}

func (j *job) cliPaths() (dir, exe string) {
	dir = filepath.Join(j.o.LocalAppData, "spicetify")
	return dir, filepath.Join(dir, exeName)
}

// downloadCLI fetches the newest Spicetify zip for this machine.
func (j *job) downloadCLI(ctx context.Context) (version, zipPath string, err error) {
	return j.fetch(ctx, RepoCLI, cliZipLimit, func(r Release) string { return CLIAssetName(r.Version, MachineArch()) })
}

// InstallCLI downloads Spicetify into %LOCALAPPDATA%\spicetify, registers the
// WoWify extension, optionally installs Marketplace and applies. fresh is
// true when that folder held no spicetify.exe before the job started (the
// caller records that it made the install); it is returned with an error
// too.
func InstallCLI(ctx context.Context, o Options, marketplace bool) (version string, fresh bool, err error) {
	j := newJob(o)
	if err := j.checkRoots(); err != nil {
		return "", false, err
	}
	dir, exe := j.cliPaths()
	fresh = !isFile(exe)
	version, zipPath, err := j.downloadCLI(ctx)
	if err != nil {
		return "", fresh, err
	}
	defer os.Remove(zipPath)
	if err := j.unzip(zipPath, dir, ""); err != nil {
		RepairExe(exe)
		return version, fresh, err
	}
	in := Install{Kind: Managed, Exe: exe, Dir: dir}

	j.enter(StepSetup)
	// UNVERIFIED: running spicetify with no arguments is assumed to create its
	// config and user data folders, as its install script relies on.
	if _, err := j.run(ctx, StepSetup, exe); err != nil {
		return version, fresh, err
	}
	if err := j.registerExtension(ctx, exe); err != nil {
		return version, fresh, err
	}
	if marketplace {
		if err := j.installMarketplace(ctx, in); err != nil {
			return version, fresh, err
		}
	}
	return version, fresh, j.apply(ctx, exe)
}

// registerExtension writes the WoWify extension into Spicetify's Extensions
// folder (creating the folder when it is missing) and registers it. A refused
// config key still exits 0, so the setting is read back.
func (j *job) registerExtension(ctx context.Context, exe string) error {
	j.enter(StepSetup)
	if j.o.WriteExtension == nil {
		return stepErr(StepSetup, errors.New("no way to write the extension"))
	}
	ud := j.userData(ctx, exe)
	if ud == "" {
		return stepErr(StepSetup, errors.New("Spicetify's user data folder is not known"))
	}
	if err := os.MkdirAll(filepath.Join(ud, "Extensions"), 0o755); err != nil {
		return stepErr(StepSetup, err)
	}
	if err := j.o.WriteExtension(); err != nil {
		return stepErr(StepSetup, err)
	}
	if _, err := j.run(ctx, StepSetup, exe, "config", "extensions", extensionName); err != nil {
		return err
	}
	out, err := j.run(ctx, StepSetup, exe, "config", "extensions")
	if err != nil {
		return err
	}
	if !listsExtension(out) {
		return &JobError{Step: StepSetup, Lines: LastLines(out, errorLines),
			Err: errors.New("the extension was not registered")}
	}
	return nil
}

// RegisterExtension adds the WoWify extension to a Spicetify that is already
// there, managed or external, and applies.
func RegisterExtension(ctx context.Context, o Options, in Install) error {
	j := newJob(o)
	if in.Kind == None || in.Exe == "" {
		return stepErr(StepSetup, errors.New("Spicetify was not found"))
	}
	if err := j.registerExtension(ctx, in.Exe); err != nil {
		return err
	}
	return j.apply(ctx, in.Exe)
}

// UnregisterExtension takes the WoWify extension out of Spicetify's
// configuration, applies, and then deletes its file; Spicetify stays. Nothing
// being registered or the file being gone is success. When unregistering fails
// nothing else is done; when applying fails the file is left in place.
func UnregisterExtension(ctx context.Context, o Options, in Install) error {
	j := newJob(o)
	if in.Kind == None || in.Exe == "" {
		return stepErr(StepDelete, errors.New("Spicetify was not found"))
	}
	if err := j.unregister(ctx, in.Exe); err != nil {
		return err
	}
	if err := j.apply(ctx, in.Exe); err != nil {
		return err
	}
	return j.removeFile()
}

// unregister is `config extensions wowify.js-`.
func (j *job) unregister(ctx context.Context, exe string) error {
	j.enter(StepDelete)
	// The documented form (Spicetify's extensions page); not run here against a
	// real Spicetify.
	_, err := j.run(ctx, StepDelete, exe, "config", "extensions", extensionName+"-")
	return err
}

// removeFile deletes the extension's file; a missing file is fine.
func (j *job) removeFile() error {
	if j.o.RemoveExtension == nil {
		return nil
	}
	j.enter(StepDelete)
	if err := j.o.RemoveExtension(); err != nil {
		return stepErr(StepDelete, err)
	}
	return nil
}

// UpdateCLI downloads the newest Spicetify over a managed install and
// applies it. A failed unpack is a failed job and nothing is rolled back; the
// next attempt unpacks again over it.
func UpdateCLI(ctx context.Context, o Options, in Install) (version string, err error) {
	j := newJob(o)
	if err := j.checkRoots(); err != nil {
		return "", err
	}
	dir, exe := j.cliPaths()
	if in.Kind != Managed || !strings.EqualFold(filepath.Clean(in.Dir), dir) || !strings.EqualFold(filepath.Clean(in.Exe), exe) {
		return "", errors.New("only the install made by WoWify is updated")
	}
	version, zipPath, err := j.downloadCLI(ctx)
	if err != nil {
		return "", err
	}
	defer os.Remove(zipPath)
	if err := j.unzip(zipPath, dir, ""); err != nil {
		RepairExe(exe)
		return version, err
	}
	return version, j.apply(ctx, exe)
}

// Apply runs `backup apply`, and `restore backup apply` once if that fails.
func Apply(ctx context.Context, o Options, in Install) error {
	return newJob(o).apply(ctx, in.Exe)
}

// InstallMarketplace installs the Marketplace app and, when apply is true,
// applies.
func InstallMarketplace(ctx context.Context, o Options, in Install, apply bool) error {
	j := newJob(o)
	if err := j.installMarketplace(ctx, in); err != nil {
		return err
	}
	if apply {
		return j.apply(ctx, in.Exe)
	}
	return nil
}

func (j *job) installMarketplace(ctx context.Context, in Install) error {
	if !filepath.IsAbs(j.o.AppData) {
		return stepErr(StepMarketplace, errors.New("the application data folder is not known"))
	}
	_, zipPath, err := j.fetch(ctx, RepoMarketplace, marketplaceZipLimit, func(Release) string { return marketplaceAsset })
	if err != nil {
		return err
	}
	defer os.Remove(zipPath)

	ud := j.userData(ctx, in.Exe)
	if ud == "" {
		return stepErr(StepMarketplace, errors.New("Spicetify's user data folder is not known"))
	}
	apps := filepath.Join(ud, "CustomApps")
	if err := os.MkdirAll(apps, 0o755); err != nil {
		return stepErr(StepMarketplace, err)
	}
	// Unpack beside the old copy first; only a good unpack replaces it.
	staged, err := os.MkdirTemp(apps, ".marketplace-new-*")
	if err != nil {
		return stepErr(StepMarketplace, err)
	}
	defer func() { _ = os.RemoveAll(staged) }()
	if err := j.unzip(zipPath, staged, marketplaceTop); err != nil {
		return err
	}
	app := filepath.Join(apps, "marketplace")
	if err := os.RemoveAll(app); err != nil {
		return stepErr(StepMarketplace, err)
	}
	if err := os.Rename(staged, app); err != nil {
		return stepErr(StepMarketplace, err)
	}

	j.enter(StepMarketplace)
	// An older Marketplace was registered under another name; whether that
	// entry exists is not our business.
	// UNVERIFIED: a trailing "-" on a config value removes that item (as for
	// extensions); not run against a real Spicetify.
	_, _ = j.run(ctx, StepMarketplace, in.Exe, "config", "custom_apps", "spicetify-marketplace-")
	// UNVERIFIED: `config` with two key-value pairs in one call is assumed to
	// set both.
	for _, args := range [][]string{
		{"config", "custom_apps", "marketplace"},
		{"config", "inject_css", "1", "replace_colors", "1"},
	} {
		if _, err := j.run(ctx, StepMarketplace, in.Exe, args...); err != nil {
			return err
		}
	}
	// UNVERIFIED: `config current_theme` with no value is assumed to print
	// only the current value.
	out, err := j.run(ctx, StepMarketplace, in.Exe, "config", "current_theme")
	if err != nil {
		return err
	}
	cur := ""
	if l := LastLines(out, 1); len(l) == 1 {
		cur = l[0]
	}
	if cur != "" && cur != "SpicetifyDefault" {
		return nil // the player's own theme stays
	}
	return j.placeholderTheme(ctx, in.Exe, ud)
}

// placeholderTheme gives Marketplace a theme folder to put its colour schemes
// in and selects it. color.ini comes from a branch that can change, with no
// digest, so it is only used when it looks like an ini file; otherwise the
// theme is left alone and nothing fails. The same goes for any failure to
// fetch it.
func (j *job) placeholderTheme(ctx context.Context, exe, ud string) error {
	dctx, cancel := context.WithTimeout(ctx, downloadWait)
	defer cancel()
	data, err := j.client().FetchSmall(dctx, colorURL, colorINILimit)
	if err != nil {
		// The file is optional and comes from a branch that can change: any
		// failure to get it skips the theme. Only the caller giving up fails.
		if cerr := ctx.Err(); cerr != nil {
			return stepErr(StepDownload, cerr)
		}
		return nil
	}
	if !validColorINI(data) {
		return nil
	}
	dir := filepath.Join(ud, "Themes", "marketplace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return stepErr(StepMarketplace, err)
	}
	if err := writeFileAtomic(dir, "color.ini", data); err != nil {
		return stepErr(StepMarketplace, err)
	}
	j.enter(StepMarketplace)
	_, err = j.run(ctx, StepMarketplace, exe, "config", "current_theme", "marketplace")
	return err
}

func writeFileAtomic(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".wowify-*.tmp")
	if err != nil {
		return err
	}
	n := tmp.Name()
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(n, filepath.Join(dir, name))
	}
	if err != nil {
		os.Remove(n)
	}
	return err
}

var iniSection = regexp.MustCompile(`(?m)^[ \t]*\[[^\]\r\n]+\][ \t]*\r?$`)

// validColorINI reports whether data is plausibly a colour ini file: at most
// 64 KiB, valid UTF-8, no NUL byte and at least one [section] line.
func validColorINI(data []byte) bool {
	return len(data) <= colorINILimit && utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 &&
		iniSection.Match(data)
}

// UNVERIFIED: `config extensions` is assumed to print the items separated by
// "|" (or one per line).
//
// listsExtension reports whether `config extensions` output holds wowify.js
// as one of its `|`-separated items.
func listsExtension(out string) bool {
	for _, item := range strings.FieldsFunc(Clean(out), func(r rune) bool { return r == '|' || r == '\n' }) {
		if strings.TrimSpace(item) == extensionName {
			return true
		}
	}
	return false
}

// Registered reports whether Spicetify's `extensions` setting lists wowify.js.
func Registered(ctx context.Context, r Runner, exe string) bool {
	out, exit, err := r.Run(ctx, exe, "config", "extensions")
	return err == nil && exit == 0 && listsExtension(out)
}

// Remove uninstalls Spicetify the way its documentation describes. For a
// managed install with deleteFolders it restores Spotify and deletes the
// official folder, and the user data folder when that is %APPDATA%\spicetify or
// inside the official folder. Otherwise it unregisters and deletes the
// extension, then restores Spotify (the documented uninstall that keeps the
// configuration) and leaves the folders and the program. left names the
// folders it chose not to delete.
func Remove(ctx context.Context, o Options, in Install, deleteFolders bool) (left []string, err error) {
	j := newJob(o)
	ud := j.userData(ctx, in.Exe)
	if in.Kind == Managed && deleteFolders {
		return j.removeAll(ctx, in, ud)
	}
	// Unregister first, so a failure leaves the file in place rather than a
	// registration for a missing file.
	if err := j.unregister(ctx, in.Exe); err != nil {
		return nil, err
	}
	if err := j.removeFile(); err != nil {
		return nil, err
	}
	if err := j.restore(ctx, in.Exe); err != nil {
		return nil, err
	}
	return distinct(in.Dir, ud), nil
}

// restore is `spicetify restore`.
func (j *job) restore(ctx context.Context, exe string) error {
	j.enter(StepRestore)
	// UNVERIFIED: `restore` puts the original Spotify files back and restarts
	// Spotify; its output and run time are not known.
	_, err := j.runLong(ctx, StepRestore, exe, "restore")
	return err
}

// UserDataKept reports whether removing a managed Spicetify with its folders
// would leave the user data folder in place, judged without running Spicetify
// from where its configuration is normally found (SPICETIFY_CONFIG, else
// <appData>\spicetify) by the same rule the removal uses.
func UserDataKept(in Install, appData, configEnv string) bool {
	if in.Kind != Managed {
		return false
	}
	ud := configEnv
	if ud == "" {
		ud = filepath.Join(appData, "spicetify")
	}
	return !ownedUserData(ud, appData, in.Dir)
}

func (j *job) removeAll(ctx context.Context, in Install, ud string) ([]string, error) {
	if err := j.checkRoots(); err != nil {
		return nil, stepErr(StepDelete, err)
	}
	dir, _ := j.cliPaths()
	// A user data folder that is left in place keeps its configuration and the
	// extension file, so both go first: nothing may still name the extension.
	if !ownedUserData(ud, j.o.AppData, dir) {
		if err := j.unregister(ctx, in.Exe); err != nil {
			return nil, err
		}
		if err := j.removeFile(); err != nil {
			return nil, err
		}
	}
	if err := j.restore(ctx, in.Exe); err != nil {
		return nil, err
	}
	j.enter(StepDelete)
	if err := os.RemoveAll(dir); err != nil {
		return nil, stepErr(StepDelete, err)
	}
	if !ownedUserData(ud, j.o.AppData, dir) {
		return distinct(ud), nil
	}
	if err := os.RemoveAll(ud); err != nil {
		return nil, stepErr(StepDelete, err)
	}
	return nil, nil
}

// ownedUserData reports whether ud is a folder this program may delete:
// exactly <appData>\spicetify, or the official folder or inside it.
func ownedUserData(ud, appData, officialDir string) bool {
	if !localAbs(ud) {
		return false
	}
	if strings.EqualFold(filepath.Clean(ud), filepath.Join(appData, "spicetify")) ||
		strings.EqualFold(filepath.Clean(ud), filepath.Clean(officialDir)) {
		return true
	}
	rel, err := filepath.Rel(officialDir, ud)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
}

func distinct(paths ...string) []string {
	var out []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		dup := false
		for _, q := range out {
			if strings.EqualFold(p, q) {
				dup = true
			}
		}
		if !dup {
			out = append(out, p)
		}
	}
	return out
}
