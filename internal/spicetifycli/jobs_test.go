package spicetifycli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// rig is a scripted Spicetify, a fake GitHub and three temp folders standing
// in for %LOCALAPPDATA%, %APPDATA% and the companion's temp folder.
type rig struct {
	t                *testing.T
	local, app, temp string
	ud               string // what `path userdata` prints
	theme            string // what `config current_theme` prints
	registered       string // what `config extensions` prints
	ini              string // the Marketplace color.ini
	cliZip, mktZip   []byte
	badDigest        bool
	fail             map[string]string // args -> output; those commands exit 1
	startErr         map[string]error  // args -> the program cannot be started
	extErr, rmExtErr error
	events           []string
	exes             []string // the program every command was run with
	progress         []Step
	ctxs             []context.Context
	ctxErrs          []error // each context's Err() when the call was made
	srv              *httptest.Server
	iniMode          string // "", "404" or "drop"
	cliHits          int
	stallDownload    bool
	downloadStopped  chan struct{}
}

func zipBytes(t *testing.T, ents ...zent) []byte {
	t.Helper()
	b, err := os.ReadFile(buildZip(t, ents...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hexSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func newRig(t *testing.T) *rig {
	t.Helper()
	useInsecure(t)
	base := t.TempDir()
	r := &rig{
		t: t, local: filepath.Join(base, "local"), app: filepath.Join(base, "roaming"),
		temp:       filepath.Join(base, "temp"),
		theme:      "marketplace",
		registered: "wowify.js\n",
		ini:        "[Base]\nbg = 000000\n",
		fail:       map[string]string{},
		startErr:   map[string]error{},
		cliZip:     zipBytes(t, zent{name: "spicetify.exe", body: "EXE-NEW"}, zent{name: "Extensions/", body: ""}, zent{name: "Themes/x.ini", body: "x"}),
		mktZip: zipBytes(t, zent{name: "marketplace-dist/", body: ""}, zent{name: "marketplace-dist/index.js", body: "new"},
			zent{name: "marketplace-dist/sub/a.css", body: "css"}),
	}
	for _, d := range []string{r.local, r.app, r.temp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.ud = filepath.Join(r.app, "spicetify")
	if err := os.MkdirAll(r.ud, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPDATA", r.app)
	t.Setenv("LOCALAPPDATA", r.local)
	t.Setenv("SPICETIFY_CONFIG", "")
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	oldColor := colorURL
	colorURL = r.srv.URL + colorINIPath
	t.Cleanup(func() { colorURL = oldColor })
	return r
}

func (r *rig) release(w http.ResponseWriter, repo, tag, name string, body []byte) {
	sum := hexSum(body)
	if r.badDigest {
		sum = strings.Repeat("0", 64)
	}
	fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":%q,"size":%d,"browser_download_url":%q,"digest":"sha256:%s"}]}`,
		tag, name, len(body), r.srv.URL+"/"+repo+"/releases/download/"+tag+"/"+name, sum)
}

func (r *rig) serve(w http.ResponseWriter, req *http.Request) {
	cliName := CLIAssetName("2.0.0", MachineArch())
	switch req.URL.Path {
	case "/repos/spicetify/cli/releases/latest":
		r.release(w, "spicetify/cli", "v2.0.0", cliName, r.cliZip)
	case "/repos/spicetify/marketplace/releases/latest":
		r.release(w, "spicetify/marketplace", "v1.0.0", "marketplace.zip", r.mktZip)
	case "/spicetify/cli/releases/download/v2.0.0/" + cliName:
		r.cliHits++
		if r.stallDownload {
			defer close(r.downloadStopped)
			for {
				if _, err := w.Write([]byte("x")); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-req.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}
		w.Write(r.cliZip)
	case "/spicetify/marketplace/releases/download/v1.0.0/marketplace.zip":
		w.Write(r.mktZip)
	case colorINIPath:
		switch r.iniMode {
		case "404":
			http.NotFound(w, req)
		case "drop":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		default:
			w.Write([]byte(r.ini))
		}
	default:
		http.NotFound(w, req)
	}
}

// scripted is the Runner of a rig.
type scripted struct{ r *rig }

func (s scripted) do(ctx context.Context, exe, method string, args []string) (string, int, error) {
	r := s.r
	r.exes = append(r.exes, exe)
	a := strings.Join(args, " ")
	r.events = append(r.events, method+":"+a)
	r.ctxs = append(r.ctxs, ctx)
	r.ctxErrs = append(r.ctxErrs, ctx.Err())
	if err := r.startErr[a]; err != nil {
		return "", 0, err
	}
	if out, ok := r.fail[a]; ok {
		return out, 1, nil
	}
	switch a {
	case "config extensions":
		return r.registered, 0, nil
	case "config current_theme":
		return r.theme + "\n", 0, nil
	case "path userdata":
		return r.ud + "\r\n", 0, nil
	}
	return "", 0, nil
}

func (s scripted) Run(ctx context.Context, exe string, args ...string) (string, int, error) {
	return s.do(ctx, exe, "Run", args)
}

func (s scripted) RunToEnd(ctx context.Context, exe string, args ...string) (string, int, error) {
	return s.do(ctx, exe, "RunToEnd", args)
}

func (r *rig) opts() Options {
	return Options{
		Runner: scripted{r}, Client: &Client{base: r.srv.URL},
		LocalAppData: r.local, AppData: r.app, TempDir: r.temp,
		WriteExtension: func() error { r.events = append(r.events, "writeext"); return r.extErr },
		RemoveExtension: func() error {
			r.events = append(r.events, "rmext")
			return r.rmExtErr
		},
		Progress: func(s Step) { r.progress = append(r.progress, s) },
	}
}

func (r *rig) dir() string { return filepath.Join(r.local, "spicetify") }
func (r *rig) exe() string { return filepath.Join(r.dir(), "spicetify.exe") }
func (r *rig) managed() Install {
	return Install{Kind: Managed, Exe: r.exe(), Dir: r.dir()}
}

func (r *rig) tempEmpty() {
	r.t.Helper()
	if got := listDir(r.t, r.temp); len(got) != 0 {
		r.t.Fatalf("temp folder not empty: %v", got)
	}
}

func (r *rig) wantEvents(want ...string) {
	r.t.Helper()
	if !reflect.DeepEqual(r.events, want) {
		r.t.Fatalf("events\n got %q\nwant %q", r.events, want)
	}
}

func asJobError(t *testing.T, err error) *JobError {
	t.Helper()
	var je *JobError
	if !errors.As(err, &je) {
		t.Fatalf("err = %v, want a *JobError", err)
	}
	return je
}

func TestInstallCLISequence(t *testing.T) {
	r := newRig(t)
	ver, fresh, err := InstallCLI(context.Background(), r.opts(), false)
	if err != nil {
		t.Fatal(err)
	}
	if ver != "2.0.0" || !fresh {
		t.Fatalf("version %q fresh %v", ver, fresh)
	}
	r.wantEvents("Run:", "Run:path userdata", "writeext", "Run:config extensions wowify.js", "Run:config extensions", "RunToEnd:backup apply")
	if read(t, r.exe()) != "EXE-NEW" {
		t.Fatal("the program was not unpacked")
	}
	if want := []Step{StepDownload, StepUnpack, StepSetup, StepApply}; !reflect.DeepEqual(r.progress, want) {
		t.Fatalf("progress %v", r.progress)
	}
	r.tempEmpty()
}

func TestInstallCLIFresh(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("EXE-OLD"), 0o755)
	_, fresh, err := InstallCLI(context.Background(), r.opts(), false)
	if err != nil || fresh {
		t.Fatalf("fresh %v err %v", fresh, err)
	}
	if read(t, r.exe()) != "EXE-NEW" {
		t.Fatal("not replaced")
	}
}

func TestInstallCLIWithMarketplace(t *testing.T) {
	r := newRig(t)
	r.theme = "SpicetifyDefault"
	stale := filepath.Join(r.ud, "CustomApps", "marketplace", "stale.js")
	os.MkdirAll(filepath.Dir(stale), 0o755)
	os.WriteFile(stale, []byte("old"), 0o644)
	if _, _, err := InstallCLI(context.Background(), r.opts(), true); err != nil {
		t.Fatal(err)
	}
	r.wantEvents("Run:", "Run:path userdata", "writeext", "Run:config extensions wowify.js", "Run:config extensions",
		"Run:path userdata",
		"Run:config custom_apps spicetify-marketplace-",
		"Run:config custom_apps marketplace",
		"Run:config inject_css 1 replace_colors 1",
		"Run:config current_theme",
		"Run:config current_theme marketplace",
		"RunToEnd:backup apply")
	app := filepath.Join(r.ud, "CustomApps", "marketplace")
	if read(t, filepath.Join(app, "index.js")) != "new" || read(t, filepath.Join(app, "sub", "a.css")) != "css" {
		t.Fatal("marketplace not unpacked without its top folder")
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("the old marketplace folder was not cleared")
	}
	if read(t, filepath.Join(r.ud, "Themes", "marketplace", "color.ini")) != r.ini {
		t.Fatal("placeholder theme not written")
	}
	r.tempEmpty()
}

func TestInstallCLIFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *rig)
		step  Step
		lines []string
		runs  int // runner calls made
	}{
		{"bare run exits non-zero", func(r *rig) { r.fail[""] = "first\nboom\n" }, StepSetup, []string{"first", "boom"}, 1},
		{"bare run cannot start", func(r *rig) { r.startErr[""] = errors.New("C:\\secret\\place: not found") }, StepSetup, nil, 1},
		{"extension file", func(r *rig) { r.extErr = errors.New("no folder") }, StepSetup, nil, 2},
		{"config extensions", func(r *rig) { r.fail["config extensions wowify.js"] = "bad\n" }, StepSetup, []string{"bad"}, 3},
		{"not registered afterwards", func(r *rig) { r.registered = "\x1b[33mwarning\x1b[0m refused\n" }, StepSetup, []string{"warning refused"}, 4},
		{"backup apply", func(r *rig) { r.fail["backup apply"] = "no spotify\n"; r.fail["restore backup apply"] = "still no\n" }, StepApply, []string{"still no"}, 6},
		{"download", func(r *rig) { r.badDigest = true }, StepDownload, nil, 0},
		{"unpack", func(r *rig) { r.cliZip = []byte("not a zip") }, StepUnpack, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.setup(r)
			_, _, err := InstallCLI(context.Background(), r.opts(), false)
			je := asJobError(t, err)
			if je.Step != c.step {
				t.Fatalf("step %q, want %q", je.Step, c.step)
			}
			if !reflect.DeepEqual(je.Lines, c.lines) {
				t.Fatalf("lines %q, want %q", je.Lines, c.lines)
			}
			runs := 0
			for _, e := range r.events {
				if strings.HasPrefix(e, "Run") {
					runs++
				}
			}
			if runs != c.runs {
				t.Fatalf("%d runner calls (%q), want %d", runs, r.events, c.runs)
			}
			if strings.Contains(je.Error(), "secret") || strings.Contains(je.Error(), "boom") {
				t.Fatalf("Error() = %q leaks detail", je.Error())
			}
			r.tempEmpty()
		})
	}
}

func TestInstallCLIWithoutAMatchingAsset(t *testing.T) {
	r := newRig(t)
	o := r.opts()
	o.Client = &Client{base: r.srv.URL + "/nowhere"}
	_, _, err := InstallCLI(context.Background(), o, false)
	if je := asJobError(t, err); je.Step != StepDownload {
		t.Fatalf("step %q", je.Step)
	}
}

func TestApplyFallsBackToRestoreOnce(t *testing.T) {
	r := newRig(t)
	r.fail["backup apply"] = "failed\n"
	if err := Apply(context.Background(), r.opts(), r.managed()); err != nil {
		t.Fatal(err)
	}
	r.wantEvents("RunToEnd:backup apply", "RunToEnd:restore backup apply")

	r = newRig(t)
	if err := Apply(context.Background(), r.opts(), r.managed()); err != nil {
		t.Fatal(err)
	}
	r.wantEvents("RunToEnd:backup apply")

	r = newRig(t)
	r.fail["backup apply"] = "first failure\n"
	r.fail["restore backup apply"] = "second failure\n"
	err := Apply(context.Background(), r.opts(), r.managed())
	je := asJobError(t, err)
	if je.Step != StepApply || !reflect.DeepEqual(je.Lines, []string{"second failure"}) {
		t.Fatalf("%+v", je)
	}
	r.wantEvents("RunToEnd:backup apply", "RunToEnd:restore backup apply")
}

func TestLongCommandsAreNeverKilledAndShortOnesAre(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the caller has already given up
	if err := Apply(ctx, r.opts(), r.managed()); err != nil {
		t.Fatalf("a long command must not depend on the caller's context: %v", err)
	}
	long := r.ctxs[0]
	if r.ctxErrs[0] != nil {
		t.Fatal("the context given to a long command is already ended")
	}
	if d, ok := long.Deadline(); !ok || time.Until(d) < 4*time.Minute || time.Until(d) > 5*time.Minute+time.Second {
		t.Fatalf("long deadline %v (%v)", d, ok)
	}

	// The others wait at most 2 minutes and follow the caller's context.
	r = newRig(t)
	if _, _, err := InstallCLI(context.Background(), r.opts(), false); err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, e := range r.events {
		if !strings.HasPrefix(e, "Run") {
			continue
		}
		d, ok := r.ctxs[calls].Deadline()
		calls++
		left := time.Until(d)
		switch {
		case strings.HasPrefix(e, "RunToEnd"):
			if !ok || left < 4*time.Minute || left > 5*time.Minute+time.Second {
				t.Errorf("%s: deadline %v", e, left)
			}
		case strings.HasPrefix(e, "Run:"):
			if !ok || left > 2*time.Minute+time.Second {
				t.Errorf("%s: deadline %v", e, left)
			}
		}
	}
	r = newRig(t)
	if _, _, err := InstallCLI(ctx, r.opts(), false); err == nil {
		t.Fatal("a job whose caller has given up must not go on")
	}
	r.wantEvents()
}

func TestUpdateCLI(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("EXE-OLD"), 0o755)
	ver, err := UpdateCLI(context.Background(), r.opts(), r.managed())
	if err != nil || ver != "2.0.0" {
		t.Fatalf("%q %v", ver, err)
	}
	r.wantEvents("RunToEnd:backup apply")
	if read(t, r.exe()) != "EXE-NEW" || read(t, r.exe()+".old") != "EXE-OLD" {
		t.Fatal("exe not swapped")
	}
	if want := []Step{StepDownload, StepUnpack, StepApply}; !reflect.DeepEqual(r.progress, want) {
		t.Fatalf("progress %v", r.progress)
	}
	r.tempEmpty()
}

func TestUpdateCLIFailures(t *testing.T) {
	r := newRig(t)
	if _, err := UpdateCLI(context.Background(), r.opts(), Install{Kind: External, Exe: r.exe(), Dir: r.dir()}); err == nil {
		t.Fatal("an external install must not be updated")
	}
	if len(r.events) != 0 || r.cliHits != 0 {
		t.Fatalf("something ran: %v", r.events)
	}

	r = newRig(t)
	r.cliZip = []byte("junk")
	_, err := UpdateCLI(context.Background(), r.opts(), r.managed())
	if je := asJobError(t, err); je.Step != StepUnpack {
		t.Fatalf("step %q", je.Step)
	}
	r.wantEvents()
	r.tempEmpty()

	r = newRig(t)
	r.fail["backup apply"] = "x\n"
	r.fail["restore backup apply"] = "y\n"
	_, err = UpdateCLI(context.Background(), r.opts(), r.managed())
	if je := asJobError(t, err); je.Step != StepApply {
		t.Fatalf("step %q", je.Step)
	}
	r.tempEmpty()
}

func TestUpdateCLIPutsBackAnExeAFailedUnpackRemoved(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe()+".old", []byte("EXE-OLD"), 0o755) // an interrupted swap left only this
	r.cliZip = []byte("junk")
	if _, err := UpdateCLI(context.Background(), r.opts(), r.managed()); err == nil {
		t.Fatal("expected a failure")
	}
	if read(t, r.exe()) != "EXE-OLD" {
		t.Fatal("the missing program was not put back")
	}
}

func TestInstallMarketplaceThemeRule(t *testing.T) {
	for _, c := range []struct {
		theme string
		set   bool
	}{{"", true}, {"SpicetifyDefault", true}, {"Sleek", false}, {"marketplace", false}} {
		t.Run("theme "+c.theme, func(t *testing.T) {
			r := newRig(t)
			r.theme = c.theme
			if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), false); err != nil {
				t.Fatal(err)
			}
			want := []string{"Run:path userdata", "Run:config custom_apps spicetify-marketplace-", "Run:config custom_apps marketplace",
				"Run:config inject_css 1 replace_colors 1", "Run:config current_theme"}
			if c.set {
				want = append(want, "Run:config current_theme marketplace")
			}
			r.wantEvents(want...)
			_, err := os.Stat(filepath.Join(r.ud, "Themes", "marketplace", "color.ini"))
			if (err == nil) != c.set {
				t.Fatalf("color.ini present = %v, want %v", err == nil, c.set)
			}
		})
	}
}

func TestInstallMarketplaceApplyFlag(t *testing.T) {
	r := newRig(t)
	if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), true); err != nil {
		t.Fatal(err)
	}
	if got := r.events[len(r.events)-1]; got != "RunToEnd:backup apply" {
		t.Fatalf("last event %q", got)
	}
	if want := []Step{StepDownload, StepUnpack, StepMarketplace, StepApply}; !reflect.DeepEqual(r.progress, want) {
		t.Fatalf("progress %v", r.progress)
	}
}

func TestInstallMarketplaceIgnoresTheOldEntryResult(t *testing.T) {
	r := newRig(t)
	r.fail["config custom_apps spicetify-marketplace-"] = "no such entry\n"
	if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), false); err != nil {
		t.Fatal(err)
	}
}

func TestInstallMarketplaceFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *rig)
		step  Step
		lines []string
	}{
		{"custom_apps", func(r *rig) { r.fail["config custom_apps marketplace"] = "denied\n" }, StepMarketplace, []string{"denied"}},
		{"inject_css", func(r *rig) { r.fail["config inject_css 1 replace_colors 1"] = "denied\n" }, StepMarketplace, []string{"denied"}},
		{"read theme", func(r *rig) { r.fail["config current_theme"] = "denied\n" }, StepMarketplace, []string{"denied"}},
		{"set theme", func(r *rig) { r.theme = ""; r.fail["config current_theme marketplace"] = "denied\n" }, StepMarketplace, []string{"denied"}},
		{"download", func(r *rig) { r.badDigest = true }, StepDownload, nil},
		{"unpack", func(r *rig) { r.mktZip = []byte("junk") }, StepUnpack, nil},
		{"apply", func(r *rig) { r.fail["backup apply"] = "bad\n"; r.fail["restore backup apply"] = "bad\n" }, StepApply, []string{"bad"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.setup(r)
			err := InstallMarketplace(context.Background(), r.opts(), r.managed(), true)
			je := asJobError(t, err)
			if je.Step != c.step || !reflect.DeepEqual(je.Lines, c.lines) {
				t.Fatalf("%+v", je)
			}
			r.tempEmpty()
		})
	}
}

func TestInstallMarketplaceSkipsAnInvalidColorINI(t *testing.T) {
	for name, ini := range map[string]string{
		"no section":  "bg = 000000\nfg = ffffff\n",
		"empty":       "",
		"nul":         "[Base]\nbg = 0\x00\n",
		"bad utf8":    "[Base]\nbg = \xff\xfe\n",
		"too large":   "[Base]\n" + strings.Repeat("a", 64<<10),
		"empty brace": "[]\nx=1\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.theme = ""
			r.ini = ini
			if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), false); err != nil {
				t.Fatalf("an invalid color.ini must not fail the job: %v", err)
			}
			for _, e := range r.events {
				if e == "Run:config current_theme marketplace" {
					t.Fatal("the theme was set")
				}
			}
			if _, err := os.Stat(filepath.Join(r.ud, "Themes", "marketplace", "color.ini")); err == nil {
				t.Fatal("an invalid file was written")
			}
		})
	}
}

func TestValidColorINI(t *testing.T) {
	for in, want := range map[string]bool{
		"[Base]\nbg = 1\n":                    true,
		"; c\r\n  [Base] \r\nbg=1":            true,
		"caf\u00e9\n[S]\n":                    true,
		"[Base\nx=1":                          false,
		"x=[Base]":                            false,
		"":                                    false,
		"[a]\x00":                             false,
		"[a]\n\xc3\x28":                       false,
		"[a]\n" + strings.Repeat("x", 64<<10): false,
	} {
		if got := validColorINI([]byte(in)); got != want {
			t.Errorf("validColorINI(%.20q) = %v, want %v", in, got, want)
		}
	}
	if !validColorINI([]byte("[a]\n" + strings.Repeat("x", 64<<10-5))) {
		t.Error("a file of exactly 64 KiB must be accepted")
	}
}

func TestRemoveManagedDeletesFolders(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("x"), 0o755)
	os.WriteFile(filepath.Join(r.ud, "config-xpui.ini"), []byte("x"), 0o644)
	left, err := Remove(context.Background(), r.opts(), r.managed(), true)
	if err != nil || len(left) != 0 {
		t.Fatalf("left %v err %v", left, err)
	}
	r.wantEvents("Run:path userdata", "RunToEnd:restore")
	for _, p := range []string{r.dir(), r.ud} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s still exists", p)
		}
	}
	if _, err := os.Stat(r.app); err != nil {
		t.Error("the roaming folder itself must stay")
	}
	if want := []Step{StepRestore, StepDelete}; !reflect.DeepEqual(r.progress, want) {
		t.Fatalf("progress %v", r.progress)
	}
}

func TestRemoveLeavesAUserDataFolderElsewhere(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("x"), 0o755)
	elsewhere := t.TempDir()
	os.WriteFile(filepath.Join(elsewhere, "keep.txt"), []byte("x"), 0o644)
	r.ud = elsewhere
	left, err := Remove(context.Background(), r.opts(), r.managed(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(left, []string{elsewhere}) {
		t.Fatalf("left %v", left)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "keep.txt")); err != nil {
		t.Fatal("user data outside the known places was deleted")
	}
	if _, err := os.Stat(r.dir()); err == nil {
		t.Fatal("the official folder was not deleted")
	}
}

func TestRemoveUserDataRules(t *testing.T) {
	for _, c := range []struct {
		name   string
		ud     func(r *rig) string
		delete bool
	}{
		{"roaming spicetify", func(r *rig) string { return filepath.Join(r.app, "spicetify") }, true},
		{"inside the official folder", func(r *rig) string { return filepath.Join(r.local, "spicetify", "data") }, true},
		{"the roaming folder itself", func(r *rig) string { return r.app }, false},
		{"a sibling with the same prefix", func(r *rig) string { return filepath.Join(r.app, "spicetify-other") }, false},
		{"the official folder itself", func(r *rig) string { return filepath.Join(r.local, "spicetify") }, true},
		{"the local folder itself", func(r *rig) string { return r.local }, false},
		{"another spicetify folder", func(r *rig) string { return filepath.Join(r.app, "x", "spicetify") }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			os.MkdirAll(r.dir(), 0o755)
			os.WriteFile(r.exe(), []byte("x"), 0o755)
			r.ud = c.ud(r)
			os.MkdirAll(r.ud, 0o755)
			marker := filepath.Join(r.ud, "marker")
			os.WriteFile(marker, []byte("x"), 0o644)
			left, err := Remove(context.Background(), r.opts(), r.managed(), true)
			if err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(marker)
			if c.delete && (statErr == nil || len(left) != 0) {
				t.Fatalf("expected deleted: stat %v left %v", statErr, left)
			}
			if !c.delete && (statErr != nil || len(left) != 1) {
				t.Fatalf("expected kept: stat %v left %v", statErr, left)
			}
		})
	}
}

func TestRemoveOtherwiseUnregistersTheExtension(t *testing.T) {
	for name, in := range map[string]func(r *rig) (Install, bool){
		"managed, folders kept":   func(r *rig) (Install, bool) { return r.managed(), false },
		"external, folders asked": func(r *rig) (Install, bool) { return Install{Kind: External, Exe: r.exe(), Dir: r.dir()}, true },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			i, del := in(r)
			left, err := Remove(context.Background(), r.opts(), i, del)
			if err != nil {
				t.Fatal(err)
			}
			r.wantEvents("Run:path userdata", "Run:config extensions wowify.js-", "rmext", "RunToEnd:restore")
			if !reflect.DeepEqual(left, []string{r.dir(), r.ud}) {
				t.Fatalf("left %v", left)
			}
			if want := []Step{StepDelete, StepRestore}; !reflect.DeepEqual(r.progress, want) {
				t.Fatalf("progress %v", r.progress)
			}
			for _, e := range r.events {
				if strings.Contains(e, "apply") {
					t.Fatalf("apply ran: %v", r.events)
				}
			}
			for _, x := range r.exes {
				if x != i.Exe {
					t.Fatalf("a program other than spicetify ran: %q", x)
				}
			}
		})
	}
}

func TestRemoveFailures(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(r *rig)
		delete bool
		step   Step
	}{
		{"restore", func(r *rig) { r.fail["restore"] = "nope\n" }, true, StepRestore},
		{"remove extension", func(r *rig) { r.rmExtErr = errors.New("busy") }, false, StepDelete},
		{"unregister", func(r *rig) { r.fail["config extensions wowify.js-"] = "nope\n" }, false, StepDelete},
		{"restore, folders kept", func(r *rig) { r.fail["restore"] = "nope\n" }, false, StepRestore},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			os.MkdirAll(r.dir(), 0o755)
			os.WriteFile(r.exe(), []byte("x"), 0o755)
			c.setup(r)
			_, err := Remove(context.Background(), r.opts(), r.managed(), c.delete)
			if je := asJobError(t, err); je.Step != c.step {
				t.Fatalf("step %q", je.Step)
			}
			if c.name == "unregister" {
				for _, e := range r.events {
					if e == "rmext" {
						t.Fatal("the extension file was removed although unregistering failed")
					}
				}
			}
			if c.step == StepRestore {
				if _, err := os.Stat(r.ud); err != nil {
					t.Fatal("user data was deleted although restore failed")
				}
				if _, err := os.Stat(r.dir()); err != nil {
					t.Fatal("folders were deleted although restore failed")
				}
			}
		})
	}
}

func TestRegistered(t *testing.T) {
	for out, want := range map[string]bool{
		"wowify.js\n":                        true,
		"\x1b[32mwowify.js\x1b[0m\r\n":       true,
		"a.js|wowify.js|b.js\n":              true,
		"a.js | wowify.js\n":                 true,
		"wowify.js|\n":                       true,
		"":                                   false,
		"notwowify.js\n":                     false,
		"wowify.js.bak|x.js\n":               false,
		"warning: key refused\n":             false,
		"wowify.js-\n":                       false,
		"awowify.js|wowify.jsx\n":            false,
		"\x1b[33mwarning\x1b[0m wowify.js\n": false,
	} {
		got := Registered(context.Background(), &fakeRunner{out: out}, "x")
		if got != want {
			t.Errorf("Registered(%q) = %v, want %v", out, got, want)
		}
	}
	if Registered(context.Background(), &fakeRunner{out: "wowify.js", exit: 1}, "x") {
		t.Error("a failing command cannot register anything")
	}
	if Registered(context.Background(), &fakeRunner{out: "wowify.js", err: errors.New("x")}, "x") {
		t.Error("an error cannot register anything")
	}
	fr := &fakeRunner{out: "wowify.js"}
	Registered(context.Background(), fr, "x")
	if !reflect.DeepEqual(fr.args, []string{"config", "extensions"}) {
		t.Errorf("args %q", fr.args)
	}
}

func TestJobErrorLinesAreCleanedClippedAndLimited(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("\u00e9", 300) // 600 bytes
	r.fail["config extensions wowify.js"] = "one\ntwo\n\x1b[31m" + long + "\x1b[0m\r\nfour\nfive \u202e\n"
	_, _, err := InstallCLI(context.Background(), r.opts(), false)
	je := asJobError(t, err)
	if len(je.Lines) != 3 || je.Lines[0] != long[:200] || je.Lines[1] != "four" || je.Lines[2] != "five" {
		t.Fatalf("lines %q", je.Lines)
	}
	for _, l := range je.Lines {
		if len([]rune(l)) > 200 {
			t.Fatalf("line of %d characters", len([]rune(l)))
		}
		if strings.Contains(l, r.local) || strings.Contains(l, r.app) {
			t.Fatalf("a path from this machine in %q", l)
		}
	}
	if !strings.Contains(je.Error(), "setup") {
		t.Fatalf("Error() = %q", je.Error())
	}
	if strings.Contains(je.Error(), "four") || strings.Contains(je.Error(), r.local) {
		t.Fatalf("Error() = %q", je.Error())
	}
}

func TestJobErrorFromAProgramThatCouldNotStart(t *testing.T) {
	r := newRig(t)
	r.startErr["config extensions wowify.js"] = errors.New(`fork/exec ` + r.exe() + `: access denied`)
	_, _, err := InstallCLI(context.Background(), r.opts(), false)
	je := asJobError(t, err)
	if len(je.Lines) != 0 {
		t.Fatalf("lines %q: nothing was printed", je.Lines)
	}
	if strings.Contains(je.Error(), r.local) || !errors.Is(err, je.Err) {
		t.Fatalf("Error() = %q", je.Error())
	}
}

func TestDownloadsHaveAnOverallDeadline(t *testing.T) {
	old := downloadWait
	downloadWait = 1500 * time.Millisecond
	t.Cleanup(func() { downloadWait = old })
	r := newRig(t)
	r.stallDownload = true // a steady trickle that the idle timeout never notices
	r.downloadStopped = make(chan struct{})
	start := time.Now()
	_, _, err := InstallCLI(context.Background(), r.opts(), false)
	if je := asJobError(t, err); je.Step != StepDownload {
		t.Fatalf("step %q", je.Step)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatal("the deadline did not end the download")
	}
	select {
	case <-r.downloadStopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the request was not abandoned")
	}
	r.tempEmpty()
}

func TestApplyThatTimedOutIsNotFollowedByASecondSpicetify(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		r := newRig(t)
		r.startErr["backup apply"] = err
		got := Apply(context.Background(), r.opts(), r.managed())
		if je := asJobError(t, got); je.Step != StepApply || !errors.Is(got, err) {
			t.Fatalf("%v", got)
		}
		r.wantEvents("RunToEnd:backup apply")
	}
}

func TestMarketplaceNeverTouchesARelativePath(t *testing.T) {
	r := newRig(t)
	o := r.opts()
	o.AppData = ""
	err := InstallMarketplace(context.Background(), o, r.managed(), true)
	if je := asJobError(t, err); je.Step != StepMarketplace {
		t.Fatalf("step %q", je.Step)
	}
	r.wantEvents()
	r.tempEmpty()

	// The program names no usable folder and there is no roaming folder to
	// fall back on in the environment: the job still stays inside Options.
	r = newRig(t)
	r.ud = "."
	t.Setenv("APPDATA", "")
	if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.app, "spicetify", "CustomApps", "marketplace", "index.js")); err != nil {
		t.Fatal("the fallback must come from Options.AppData")
	}
}

func TestMarketplaceThemeFileFailuresSkipTheTheme(t *testing.T) {
	for _, mode := range []string{"404", "drop"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t)
			r.theme = ""
			r.iniMode = mode
			if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), true); err != nil {
				t.Fatalf("a missing color.ini must not fail the job: %v", err)
			}
			for _, e := range r.events {
				if e == "Run:config current_theme marketplace" {
					t.Fatal("the theme was set")
				}
			}
			if got := r.events[len(r.events)-1]; got != "RunToEnd:backup apply" {
				t.Fatalf("the job did not go on to apply: %q", got)
			}
		})
	}
}

func TestMarketplaceThemeFileFailsOnlyWhenTheCallerGivesUp(t *testing.T) {
	r := newRig(t)
	j := newJob(r.opts())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := j.placeholderTheme(ctx, r.exe(), r.ud)
	if je := asJobError(t, err); je.Step != StepDownload {
		t.Fatalf("%v", err)
	}
}

func TestMarketplaceFailedUnpackLeavesTheOldCopy(t *testing.T) {
	r := newRig(t)
	old := filepath.Join(r.ud, "CustomApps", "marketplace", "old.js")
	os.MkdirAll(filepath.Dir(old), 0o755)
	os.WriteFile(old, []byte("old"), 0o644)
	r.mktZip = []byte("junk")
	err := InstallMarketplace(context.Background(), r.opts(), r.managed(), false)
	if je := asJobError(t, err); je.Step != StepUnpack {
		t.Fatalf("step %q", je.Step)
	}
	if read(t, old) != "old" {
		t.Fatal("the old copy changed")
	}
	if got := listDir(t, filepath.Join(r.ud, "CustomApps")); !reflect.DeepEqual(got, []string{"marketplace", "marketplace/old.js"}) {
		t.Fatalf("left behind: %v", got)
	}
	r.wantEvents("Run:path userdata")
}

func TestMarketplaceSuccessLeavesNoTemporaryFolder(t *testing.T) {
	r := newRig(t)
	if err := InstallMarketplace(context.Background(), r.opts(), r.managed(), false); err != nil {
		t.Fatal(err)
	}
	for _, p := range listDir(t, filepath.Join(r.ud, "CustomApps")) {
		if strings.HasPrefix(p, ".") {
			t.Fatalf("temporary folder left: %s", p)
		}
	}
}

func TestRemoveUnlinksAJunctionInsteadOfFollowingIt(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("x"), 0o755)
	target := t.TempDir()
	keep := filepath.Join(target, "keep.txt")
	os.WriteFile(keep, []byte("precious"), 0o644)
	link := filepath.Join(r.dir(), "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		if serr := os.Symlink(target, link); serr != nil {
			t.Skipf("cannot create a junction or symlink here: %v %s", err, out)
		}
	}
	// the user data folder holds one too
	link2 := filepath.Join(r.ud, "link2")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link2, target).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction here: %v %s", err, out)
	}
	if _, err := Remove(context.Background(), r.opts(), r.managed(), true); err != nil {
		t.Fatal(err)
	}
	if read(t, keep) != "precious" {
		t.Fatal("a folder behind a junction was deleted")
	}
	for _, p := range []string{r.dir(), r.ud} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s still exists", p)
		}
	}
}

func TestUpdateRefusesAFolderThatIsNotTheOfficialOne(t *testing.T) {
	r := newRig(t)
	other := filepath.Join(r.local, "elsewhere")
	for _, in := range []Install{
		{Kind: Managed, Exe: filepath.Join(other, "spicetify.exe"), Dir: other},
		{Kind: Managed, Exe: filepath.Join(r.dir(), "..", "x", "spicetify.exe"), Dir: r.dir()},
		{Kind: Managed, Exe: r.exe(), Dir: r.local},
		{Kind: Managed},
	} {
		if _, err := UpdateCLI(context.Background(), r.opts(), in); err == nil {
			t.Errorf("accepted %+v", in)
		}
	}
	if len(r.events) != 0 || r.cliHits != 0 {
		t.Fatalf("something ran: %v hits %d", r.events, r.cliHits)
	}
	if _, err := os.Stat(other); err == nil {
		t.Fatal("unpacked into a folder that is not the official one")
	}
}

func TestInstallCLICreatesTheExtensionsFolder(t *testing.T) {
	r := newRig(t)
	ext := filepath.Join(r.ud, "Extensions")
	if _, err := os.Stat(ext); err == nil {
		t.Fatal("setup: the folder is already there")
	}
	o := r.opts()
	seen := false
	o.WriteExtension = func() error {
		fi, err := os.Stat(ext)
		seen = err == nil && fi.IsDir()
		return nil
	}
	if _, _, err := InstallCLI(context.Background(), o, false); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Error("the Extensions folder did not exist when the extension was written")
	}
}

func TestRegisterExtension(t *testing.T) {
	for _, in := range []func(r *rig) Install{
		func(r *rig) Install { return r.managed() },
		func(r *rig) Install {
			return Install{Kind: External, Exe: filepath.Join(r.local, "bin", "spicetify.exe"), Dir: filepath.Join(r.local, "bin")}
		},
	} {
		r := newRig(t)
		if err := RegisterExtension(context.Background(), r.opts(), in(r)); err != nil {
			t.Fatal(err)
		}
		r.wantEvents("Run:path userdata", "writeext", "Run:config extensions wowify.js", "Run:config extensions", "RunToEnd:backup apply")
		if _, err := os.Stat(filepath.Join(r.ud, "Extensions")); err != nil {
			t.Error("the Extensions folder was not created")
		}
	}
}

func TestRegisterExtensionFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *rig)
		step  Step
	}{
		{"extension file", func(r *rig) { r.extErr = errors.New("no") }, StepSetup},
		{"not registered afterwards", func(r *rig) { r.registered = "warning\n" }, StepSetup},
		{"apply", func(r *rig) { r.fail["backup apply"] = "x\n"; r.fail["restore backup apply"] = "y\n" }, StepApply},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.setup(r)
			je := asJobError(t, RegisterExtension(context.Background(), r.opts(), r.managed()))
			if je.Step != c.step {
				t.Fatalf("step %q, want %q", je.Step, c.step)
			}
		})
	}
	if err := RegisterExtension(context.Background(), newRig(t).opts(), Install{}); err == nil {
		t.Error("registered into nothing")
	}
}

func TestUnregisterExtension(t *testing.T) {
	for name, in := range map[string]func(r *rig) Install{
		"managed":  func(r *rig) Install { return r.managed() },
		"external": func(r *rig) Install { return Install{Kind: External, Exe: r.exe(), Dir: r.dir()} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if err := UnregisterExtension(context.Background(), r.opts(), in(r)); err != nil {
				t.Fatal(err)
			}
			r.wantEvents("Run:config extensions wowify.js-", "RunToEnd:backup apply", "rmext")
			if want := []Step{StepDelete, StepApply, StepDelete}; !reflect.DeepEqual(r.progress, want) {
				t.Fatalf("progress %v", r.progress)
			}
		})
	}
}

func TestUnregisterExtensionFailures(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(r *rig)
		step   Step
		events []string
	}{
		{"unregister", func(r *rig) { r.fail["config extensions wowify.js-"] = "nope\n" }, StepDelete,
			[]string{"Run:config extensions wowify.js-"}},
		{"apply", func(r *rig) { r.fail["backup apply"] = "x\n"; r.fail["restore backup apply"] = "y\n" }, StepApply,
			[]string{"Run:config extensions wowify.js-", "RunToEnd:backup apply", "RunToEnd:restore backup apply"}},
		{"file", func(r *rig) { r.rmExtErr = errors.New("busy") }, StepDelete,
			[]string{"Run:config extensions wowify.js-", "RunToEnd:backup apply", "rmext"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.setup(r)
			je := asJobError(t, UnregisterExtension(context.Background(), r.opts(), r.managed()))
			if je.Step != c.step {
				t.Fatalf("step %q, want %q", je.Step, c.step)
			}
			r.wantEvents(c.events...)
		})
	}
	if err := UnregisterExtension(context.Background(), newRig(t).opts(), Install{}); err == nil {
		t.Error("unregistered from nothing")
	}
}

func TestUnregisterExtensionIsIdempotent(t *testing.T) {
	r := newRig(t)
	want := []string{"Run:config extensions wowify.js-", "RunToEnd:backup apply", "rmext"}
	for i := 1; i <= 2; i++ {
		if err := UnregisterExtension(context.Background(), r.opts(), r.managed()); err != nil {
			t.Fatal(err)
		}
		if len(r.events) != 3*i || !reflect.DeepEqual(r.events[3*(i-1):], want) {
			t.Fatalf("run %d: events %q", i, r.events)
		}
	}
	// Positive control: a failing file delete is not success.
	r.rmExtErr = errors.New("busy")
	if err := UnregisterExtension(context.Background(), r.opts(), r.managed()); err == nil {
		t.Fatal("a failed delete passed")
	}
}

// Whatever happens to the folders, after a removal the extension is neither
// registered nor on disk.
func TestRemoveWithFoldersUnregistersAnExtensionInAFolderItKeeps(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("x"), 0o755)
	r.ud = t.TempDir()
	if _, err := Remove(context.Background(), r.opts(), r.managed(), true); err != nil {
		t.Fatal(err)
	}
	r.wantEvents("Run:path userdata", "Run:config extensions wowify.js-", "rmext", "RunToEnd:restore")
	if _, err := os.Stat(r.dir()); err == nil {
		t.Error("the official folder was not deleted")
	}
	if _, err := os.Stat(r.ud); err != nil {
		t.Error("the user data folder was deleted")
	}
	if left := leftOf(t, r); !reflect.DeepEqual(left, []string{r.ud}) {
		t.Errorf("left %v", left)
	}
}

func leftOf(t *testing.T, r *rig) []string {
	t.Helper()
	// A second removal into the same state returns the folders it left.
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("x"), 0o755)
	left, err := Remove(context.Background(), r.opts(), r.managed(), true)
	if err != nil {
		t.Fatal(err)
	}
	return left
}

func TestRemoveWithFoldersKeptStopsWhenUnregisteringFails(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.dir(), 0o755)
	os.WriteFile(r.exe(), []byte("x"), 0o755)
	r.ud = t.TempDir()
	r.fail["config extensions wowify.js-"] = "nope\n"
	je := asJobError(t, func() error { _, err := Remove(context.Background(), r.opts(), r.managed(), true); return err }())
	if je.Step != StepDelete {
		t.Fatalf("step %q", je.Step)
	}
	if _, err := os.Stat(r.dir()); err != nil {
		t.Fatal("folders were deleted although unregistering failed")
	}
}

func TestUserDataKept(t *testing.T) {
	app, local, other := t.TempDir(), t.TempDir(), t.TempDir()
	in := Install{Kind: Managed, Dir: filepath.Join(local, "spicetify")}
	for name, c := range map[string]struct {
		in   Install
		env  string
		want bool
	}{
		"default location":      {in, "", false},
		"inside official":       {in, filepath.Join(in.Dir, "data"), false},
		"elsewhere":             {in, other, true},
		"not a managed install": {Install{Kind: External, Dir: in.Dir}, other, false},
	} {
		if got := UserDataKept(c.in, app, c.env); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
