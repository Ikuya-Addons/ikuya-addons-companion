package media

import (
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

type directRig struct {
	s                  Sources
	sys, ext, web, dir *fakeSrc
	dirOn, extOn       *bool
}

func newDirectRig(app string, dirOn, extOn, webUsable bool) directRig {
	r := directRig{sys: newSrc(), ext: newSrc(), web: newSrc(), dir: newSrc(), dirOn: &dirOn, extOn: &extOn}
	r.sys.appID, r.ext.appID, r.web.appID, r.dir.appID = app, "ext", "web", "direct"
	r.sys.state.Title, r.ext.state.Title, r.web.state.Title, r.dir.state.Title = "sys", "ext", "web", "direct"
	r.sys.state.Album, r.ext.state.Album, r.web.state.Album, r.dir.state.Album = "sys", "ext", "web", "direct"
	r.web.state.Playing = true
	r.s = Sources{
		System: r.sys, Ext: r.ext, ExtConnected: func() bool { return *r.extOn },
		Direct: r.dir, DirectConnected: func() bool { return *r.dirOn },
		Web: r.web, WebUsable: func() bool { return webUsable }, WebFollowsAny: func() bool { return true },
	}
	return r
}

func TestChooserDirectIsTriedBeforeTheExtension(t *testing.T) {
	for _, tc := range []struct {
		name            string
		dir, ext, web   bool
		app             string
		dirPlays, sysPl bool
		want            string
	}{
		{"all four, direct first", true, true, true, "Spotify.exe", true, true, "direct"},
		{"direct gone, extension next", false, true, true, "Spotify.exe", true, true, "ext"},
		{"both gone, account next", false, false, true, "Spotify.exe", true, true, "web"},
		{"all gone, system", false, false, false, "Spotify.exe", true, true, "system"},
		{"direct, other app idle, Spotify paused", true, true, true, "vlc.exe", false, false, "direct"},
		{"direct, other app playing, Spotify paused: system answers", true, false, false, "vlc.exe", false, true, "system"},
		{"direct, other app playing, Spotify playing", true, false, false, "vlc.exe", true, true, "direct"},
		{"direct, no session", true, true, true, "", false, false, "direct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDirectRig(tc.app, tc.dir, tc.ext, tc.web)
			r.dir.state.Playing, r.sys.state.Playing = tc.dirPlays, tc.sysPl
			c := NewChooserOf(r.s)
			defer c.Close()
			if got := answerWithDirect(c.State(time.Time{})); got != tc.want {
				t.Fatalf("answered from %s, want %s", got, tc.want)
			}
		})
	}
}

func TestChooserDirectReceivesCommandsAndLogsTheSwitch(t *testing.T) {
	r := newDirectRig("Spotify.exe", true, true, false)
	c := NewChooserOf(r.s)
	defer c.Close()
	var lines []string
	LogSwitches(c, func(f string, a ...any) { lines = append(lines, f) })
	if err := c.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}); err != nil {
		t.Fatal(err)
	}
	if len(r.dir.cmds) != 1 || len(r.ext.cmds) != 0 {
		t.Fatalf("direct=%d ext=%d", len(r.dir.cmds), len(r.ext.cmds))
	}
	*r.dirOn = false
	c.State(time.Time{})
	*r.dirOn = true
	c.State(time.Time{})
	got := strings.Join(lines, "|")
	want := "player: answering from the Spotify extension|player: answering from the direct Spotify connection"
	if got != want {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestChooserForwardsDirectChanges(t *testing.T) {
	r := newDirectRig("Spotify.exe", true, false, false)
	c := NewChooserOf(r.s)
	defer c.Close()
	r.dir.tick()
	select {
	case <-c.Changes():
	case <-time.After(2 * time.Second):
		t.Fatal("a change of the direct source was not forwarded")
	}
}

func TestChooserLyricsComeFromTheDirectSourceWhenItAnswers(t *testing.T) {
	r := newDirectRig("Spotify.exe", true, true, false)
	dir := &lyricSrc{fakeSrc: r.dir, can: true}
	ext := &lyricSrc{fakeSrc: r.ext, can: true}
	r.s.Direct, r.s.Ext = dir, ext
	c := NewChooserOf(r.s)
	defer c.Close()
	ls := c.(LyricsSource)
	if !ls.CanLyrics() {
		t.Fatal("no lyrics from the direct source")
	}
	if _, err := ls.Lyrics("id"); err != nil || len(dir.asked) != 1 || len(ext.asked) != 0 {
		t.Fatalf("direct=%v ext=%v err=%v", dir.asked, ext.asked, err)
	}
	*r.dirOn = false
	if _, err := ls.Lyrics("id"); err != nil || len(ext.asked) != 1 {
		t.Fatalf("after the direct source left: ext=%v err=%v", ext.asked, err)
	}
}

func TestChooserCoverIsHeldOnMismatchForTheDirectSource(t *testing.T) {
	r := newDirectRig("Spotify.exe", true, false, false)
	r.sys.state.Title, r.sys.state.Artist = "Other", "A"
	r.dir.state.Title, r.dir.state.Artist = "Song", "B"
	r.sys.cover, r.sys.coverGen = []byte{1}, 1
	c := NewChooserOf(r.s)
	defer c.Close()
	if img, _ := c.Cover(); img != nil {
		t.Fatal("a cover of another track was shown")
	}
}

func answerWithDirect(st protocol.State) string {
	if st.Album == "direct" {
		return "direct"
	}
	return answerOf(st)
}
