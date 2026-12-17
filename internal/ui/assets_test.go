package ui

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/wowify/wowify/companion/internal/app"
)

func readAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(assets, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestIndexReferencesExist(t *testing.T) {
	html := readAsset(t, "index.html")
	refs := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(html, -1)
	if len(refs) < 2 {
		t.Fatalf("expected the stylesheet and the script, found %v", refs)
	}
	for _, m := range refs {
		if strings.HasPrefix(m[1], "data:") {
			continue
		}
		if _, err := fs.Stat(assets, m[1]); err != nil {
			t.Errorf("index.html references %q: %v", m[1], err)
		}
	}
	if _, err := fs.Stat(assets, "NOTICE.txt"); err != nil {
		t.Error(err)
	}
}

func TestKeepPicturesToggleIsWiredEndToEnd(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	for _, want := range []string{
		`<label for="set-pictures">Keep pictures on this PC</label>`,
		`<input class="box" type="checkbox" id="set-pictures">`,
		"never more than 24 MB",
		"Turning this off deletes them all.",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	for _, want := range []string{
		"$('set-pictures').checked = s.settings.keepPictures !== false;",
		"send('setKeepPictures', e.target.checked)",
		"keepPictures: true",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

func TestOnlineLyricsToggleIsWiredEndToEnd(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	for _, want := range []string{
		`<label for="set-lyrics">Online lyrics</label>`,
		`<input class="box" type="checkbox" id="set-lyrics">`,
		"When Spotify has no lyrics for a song, or your Spotify connection gives none, look them up on lrclib.net. " +
			"The song's title, artist, album and length are sent to that site. Off by default.",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	for _, want := range []string{
		"$('set-lyrics').checked = !!s.settings.onlineLyrics;",
		"send('setOnlineLyrics', e.target.checked)",
		"onlineLyrics: false",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

func TestPartRowsAreWiredEndToEnd(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	for _, want := range []string{
		`aria-label="Update the companion by itself"`,
		`aria-label="Update the WoWify addon by itself"`,
		`aria-label="Update the Full Player by itself"`,
		`id="auto-companion"`, `id="auto-addon"`, `id="auto-full"`,
		`id="part-full-remove"`, `id="upd-yes"`, `id="upd-no"`, `id="upd-notice"`,
		`id="upd-all"`, `>Update all</button>`,
		`id="setup-self"`, `>I will install it myself</button>`,
		`Put the WoWify addon in the game's Interface\AddOns folder. Ikuya Addons Companion finds it by itself.`,
	} {
		if !strings.Contains(html, want) && !strings.Contains(js, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, want := range []string{
		"send('updatePart'", "send('setPartAutoUpdate'", "send('removeFullPlayer')",
		"send('updateAll')", "send('installAddonMyself')", "send('confirmUpdate')",
		"parts-all-behind", "parts-addon-only", "parts-full-install", "parts-full-greyed",
		"parts-full-greyed-newer", "parts-working-addon", "parts-failed", "parts-dev",
		"parts-no-game", "parts-no-release", "notice-older", "notice-newer",
		"update-ask-all", "setup-self",
		// A greyed button's reason is announced, a switch keeps the value just
		// clicked until the app agrees, and the release page is linked whenever
		// the snapshot has its address.
		"setAttribute('aria-describedby'", "function switchValue(", "show($('upd-release'), !!u.pageUrl);",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// renderCode is the part of app.js that draws the Updates page: the rows, the
// lead, the question and the buttons. The fixtures before it and the transport
// after it are not part of it.
func renderCode(t *testing.T, js string) string {
	t.Helper()
	from, to := strings.Index(js, "function renderPart("), strings.Index(js, "function renderToast(")
	if from < 0 || to < from {
		t.Fatal("cannot find the render functions of the Updates page in app.js")
	}
	return js[from:to]
}

// Every sentence the app decides is shown as the snapshot carries it: the page
// writes none of them, so it cannot drift from the app.
func TestPageWritesNoSentenceTheAppOwns(t *testing.T) {
	code := renderCode(t, readAsset(t, "app.js"))
	for _, owned := range []string{
		"Update the WoWify addon first", "The WoWify addon is newer than this release", "Another update is running",
		"Choose the game folder first", "This release has no addon", "Development install",
		"restarts when", "Update anyway", "/reload", "Spotify will", "The game is linked",
	} {
		if strings.Contains(code, owned) {
			t.Errorf("the render code writes %q itself", owned)
		}
	}
	// A button is greyed exactly when the snapshot gives a reason, by no rule of the page.
	if !strings.Contains(code, "go.disabled = !!v.disabled;") {
		t.Error("a part's button is not greyed by the reason the snapshot carries alone")
	}
}

func TestRemovedSettingsSwitchesAreGone(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	for _, gone := range []string{"set-autoupdate", "set-fullplayer", "fullplayer-note", "upd-go", "upd-later"} {
		if strings.Contains(html, gone) {
			t.Errorf("index.html still has %q", gone)
		}
	}
	for _, gone := range []string{"send('setAutoUpdate'", "send('setFullPlayer'"} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still has %q", gone)
		}
	}
}

// jsonKeys is every object key, at any depth, of a value as it is sent to the page.
func jsonKeys(t *testing.T, v any) map[string]bool {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(b, &tree); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	var walk func(n any)
	walk = func(n any) {
		switch n := n.(type) {
		case map[string]any:
			for k, c := range n {
				keys[k] = true
				walk(c)
			}
		case []any:
			for _, c := range n {
				walk(c)
			}
		}
	}
	walk(tree)
	return keys
}

func TestPageReadsOnlyKeysTheSnapshotHas(t *testing.T) {
	js := readAsset(t, "app.js")
	have := jsonKeys(t, app.Snapshot{})
	reads := map[string]bool{}
	for _, re := range []string{
		`\b(?:v|u|s)\.([A-Za-z]\w*)`,  // a row, the update view or the snapshot
		`\bparts\.([A-Za-z]\w*)`,      // a row by name
		`\bparts\.\w+\.([A-Za-z]\w*)`, // a key of that row
	} {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(renderCode(t, js), -1) {
			reads[m[1]] = true
		}
	}
	for _, must := range []string{"parts", "allParts", "confirmText", "restartNote", "notice", "autoUpdate", "canRemove", "disabled", "job"} {
		if !reads[must] {
			t.Errorf("the render code never reads %q", must)
		}
	}
	var missing []string
	for k := range reads {
		if !have[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("the render code reads keys the snapshot does not have: %v", missing)
	}

	// The fixtures' rows carry exactly the keys of a row the app sends.
	m := regexp.MustCompile(`(?s)function pv\(id, over\) \{\s*var v = \{(.*?)\};`).FindStringSubmatch(js)
	if m == nil {
		t.Fatal("cannot find the fixture row in app.js")
	}
	fixture := map[string]bool{}
	for _, k := range regexp.MustCompile(`(\w+):`).FindAllStringSubmatch(m[1], -1) {
		fixture[k[1]] = true
	}
	row := jsonKeys(t, app.PartView{})
	for k := range row {
		if !fixture[k] {
			t.Errorf("the fixture row lacks %q", k)
		}
	}
	for k := range fixture {
		if !row[k] {
			t.Errorf("the fixture row has %q, which the app does not send", k)
		}
	}
}

func TestEveryElementTheScriptLooksUpIsInThePage(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(html, -1) {
		ids[m[1]] = true
	}
	var used []string
	for _, m := range regexp.MustCompile(`\$\('([^']+)'\)`).FindAllStringSubmatch(js, -1) {
		used = append(used, m[1])
	}
	for _, id := range []string{"companion", "addon", "full"} {
		for _, pre := range []string{"auto-", "part-"} {
			if pre == "auto-" {
				used = append(used, pre+id)
				continue
			}
			for _, suffix := range []string{"have", "status", "go", "line"} {
				used = append(used, pre+id+"-"+suffix)
			}
		}
	}
	if len(used) < 40 {
		t.Fatalf("found only %d lookups; the pattern is wrong", len(used))
	}
	for _, id := range used {
		if !ids[id] {
			t.Errorf("app.js looks up %q, which index.html does not have", id)
		}
	}
}

func TestAssetsAreSelfContained(t *testing.T) {
	url := regexp.MustCompile(`https?://[^\s'"<>)]*`)
	inlineStyle := regexp.MustCompile(`(?i)\sstyle\s*=`)
	err := fs.WalkDir(assets, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		s := readAsset(t, p)
		for _, u := range url.FindAllString(s, -1) {
			if u == "http://127.0.0.1:47620/callback" {
				continue // the sign-in address the walkthrough shows; a fixture value, never fetched
			}
			if strings.HasPrefix(u, "http://") || (!strings.HasPrefix(u, "https://wowify.local") && !strings.HasPrefix(u, "https://github.com")) {
				t.Errorf("%s: external address %q", p, u)
			}
		}
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "setAttribute('style'", `setAttribute("style"`} {
			if strings.Contains(s, bad) {
				t.Errorf("%s: contains %s", p, bad)
			}
		}
		if strings.HasSuffix(p, ".html") && inlineStyle.MatchString(s) {
			t.Errorf("%s: inline style attribute", p)
		}
		if strings.HasSuffix(p, ".html") && regexp.MustCompile(`(?is)<script(?:\s[^>]*)?>[^<]`).MatchString(s) {
			t.Errorf("%s: inline script", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The notices panel shows a copy of NOTICE.txt (the page may not fetch it), so
// the two must not drift apart.
func TestNoticePanelMatchesFile(t *testing.T) {
	html := readAsset(t, "index.html")
	m := regexp.MustCompile(`(?s)<pre class="notices"[^>]*>(.*?)</pre>`).FindStringSubmatch(html)
	if m == nil {
		t.Fatal("no notices panel")
	}
	if strings.TrimSpace(m[1]) != strings.TrimSpace(readAsset(t, "NOTICE.txt")) {
		t.Error("the notices panel in index.html differs from NOTICE.txt")
	}
	if !strings.Contains(readAsset(t, "NOTICE.txt"), "BAGHERIFarzad") {
		t.Error("the NoiseField credit is missing")
	}
}

func TestServe(t *testing.T) {
	st, _, h, body := serve("https://wowify.local/index.html?fixture=linked")
	if st != 200 || len(body) == 0 || !strings.Contains(h, "text/html") || !strings.Contains(h, "default-src 'self'") {
		t.Fatalf("index: %d %q", st, h)
	}
	if st, _, _, _ := serve("https://wowify.local/"); st != 200 {
		t.Errorf("root: %d", st)
	}
	if _, _, h, _ := serve("https://wowify.local/app.js"); !strings.Contains(h, "text/javascript") {
		t.Errorf("js type: %q", h)
	}
	for _, u := range []string{
		"https://wowify.local/nope.js", "https://wowify.local/../go.mod", "https://wowify.local/%2e%2e/x",
		"https://wowify.local/assets", "https://evil.example/index.html", "http://wowify.local/index.html", "%%",
	} {
		if st, _, _, _ := serve(u); st == 200 {
			t.Errorf("%q must not be served", u)
		}
	}
}

// A row of the Updates list is built the way the Settings rows are: a div in
// the list that holds a term, a description and wrapper divs, and nothing else.
func TestPartRowsHoldOnlyWhatARowMayHold(t *testing.T) {
	html := readAsset(t, "index.html")
	start := strings.Index(html, `<dl class="set" id="upd-parts">`)
	end := strings.Index(html[start:], "</dl>")
	if start < 0 || end < 0 {
		t.Fatal("cannot find the list of parts")
	}
	void := map[string]bool{"input": true, "br": true, "img": true}
	var stack []string // tag names; a row is recorded as "row"
	rows := 0
	for _, m := range regexp.MustCompile(`<(/?)([a-z0-9]+)([^>]*)>`).FindAllStringSubmatch(html[start:start+end+5], -1) {
		closing, tag, attrs := m[1] == "/", m[2], m[3]
		if closing {
			stack = stack[:len(stack)-1]
			continue
		}
		parent := ""
		if n := len(stack); n > 0 {
			parent = stack[n-1]
		}
		if parent == "row" && tag != "dt" && tag != "dd" && tag != "div" {
			t.Errorf("a <%s> sits directly in a row", tag)
		}
		name := tag
		if tag == "div" && parent == "dl" && strings.Contains(attrs, `class="part"`) {
			name = "row"
			rows++
		}
		if !void[tag] {
			stack = append(stack, name)
		}
	}
	if rows != 3 {
		t.Errorf("found %d rows, want 3", rows)
	}
}

// A failed update of the companion is told once, on its own row: the lead
// under the heading has no second copy of the error.
func TestFailedCompanionUpdateIsShownOnceOnItsRow(t *testing.T) {
	code := renderCode(t, readAsset(t, "app.js"))
	if strings.Contains(code, "u.error") {
		t.Error("the render code shows the update error beside the row's own note")
	}
}

// What the page offers follows what the snapshot says: Setup's install button
// is the addon row's action, and Remove is greyed by the reason the snapshot
// gives.
func TestPageFollowsTheRowsForInstallAndRemove(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{
		"show(btn, !!s.parts.addon.action || !done1);",
		"rm.disabled = !!parts.full.removeDisabled;",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !strings.Contains(renderCode(t, js), "removeDisabled") {
		t.Error("the render code never reads removeDisabled")
	}
}

// The window names the program by its new name; the sentences about the
// WoWify addon, the Spotify extension and what WoWify does with Spotify keep
// the old one.
func TestPageNamesTheProgram(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	for _, want := range []string{
		"<title>Ikuya Addons Companion</title>",
		`id="headline">Ikuya Addons Companion</h1>`,
		"Updates and other things Ikuya Addons Companion wants you to know when its window is closed.",
		"The background of the Ikuya Addons Companion window",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	for _, want := range []string{
		"Ikuya Addons Companion could not reach GitHub",
		"Ikuya Addons Companion could not check for updates",
		"Ikuya Addons Companion cannot change its own folder, so it cannot update itself.",
		"Ikuya Addons Companion 0.2.0 is ready to install",
		"Development install. Ikuya Addons Companion will not change it",
		"Development install. Ikuya Addons Companion will not change the Full Player",
		"s.headline || 'Ikuya Addons Companion'",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	for _, kept := range []string{
		"WoWify needs to reopen it.", "choose WoWify and type this code", "Install the WoWify extension to continue.",
	} {
		if !strings.Contains(js, kept) {
			t.Errorf("app.js lost %q", kept)
		}
	}
	if !strings.Contains(html, `id="cp-name" aria-labelledby="cp-name-k">WoWify</code>`) {
		t.Error("the suggested Spotify app name is not WoWify any more")
	}
	if got := readAsset(t, "NOTICE.txt"); !strings.Contains(got, "The background of the Ikuya Addons Companion window") {
		t.Error("NOTICE.txt still names the window WoWify")
	}
}
