package ui

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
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

func TestFullPlayerSwitchIsWiredEndToEnd(t *testing.T) {
	html, js := readAsset(t, "index.html"), readAsset(t, "app.js")
	for _, want := range []string{
		`<label for="set-fullplayer">Install Full Player</label>`,
		`<input class="box" type="checkbox" id="set-fullplayer" aria-describedby="fullplayer-note">`,
		"A large Spotify-style window inside the game. Optional.",
		`<small id="fullplayer-note" class="line" role="status" hidden></small>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	for _, want := range []string{
		"$('set-fullplayer').checked = !!s.settings.fullPlayer;",
		"send('setFullPlayer', e.target.checked)",
		"fullPlayer: false",
		"fullPlayer: { state: 'off', version: '', hint: '' }",
		"action === 'setFullPlayer'",
		"$('fullplayer-note')",
		"    renderFullPlayer(s);",
		"setAttribute('aria-disabled', 'true')",
		"removeAttribute('aria-disabled')",
		"note.classList.toggle('bad', f.state === 'error')",
		"'Working...'",
		"'Installed, version '",
		"case 'fullplayer-busy':",
		"case 'fullplayer-error':",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	css := readAsset(t, "app.css")
	for _, want := range []string{`.box[aria-disabled="true"]`, "small.line.bad"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
	if strings.Contains(html, `class="hint" id="fullplayer-note"`) {
		t.Error("the note is a hint paragraph, not the settings list's small line")
	}
	if strings.Index(html, `id="set-fullplayer"`) < strings.Index(html, `id="set-autoupdate"`) ||
		strings.Index(html, `id="set-fullplayer"`) > strings.Index(html, `id="set-lyrics"`) {
		t.Error("the Full Player row is not directly after Update by itself")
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
