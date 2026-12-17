package media

import (
	"errors"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// lyricSrc is a fake extension that can read lyrics.
type lyricSrc struct {
	*fakeSrc
	can   bool
	asked []string
}

func (l *lyricSrc) CanLyrics() bool { return l.can }
func (l *lyricSrc) Lyrics(id string) ([]protocol.LyricLine, error) {
	l.asked = append(l.asked, id)
	return []protocol.LyricLine{{Text: "x"}}, nil
}

func TestChooserForwardsLyricsOnlyWhileTheExtensionIsActive(t *testing.T) {
	sys := newSrc()
	ext := &lyricSrc{fakeSrc: newSrc(), can: true}
	connected := true
	p := NewChooser(sys, ext, func() bool { return connected })
	t.Cleanup(func() { _ = p.Close() })
	ls, ok := p.(LyricsSource)
	if !ok {
		t.Fatal("the chooser does not offer lyrics")
	}
	if !ls.CanLyrics() {
		t.Fatal("cannot, with the extension active")
	}
	if lines, err := ls.Lyrics("id"); err != nil || len(lines) != 1 || len(ext.asked) != 1 {
		t.Fatalf("got %v %v asked %v", lines, err, ext.asked)
	}
	ext.can = false
	if ls.CanLyrics() {
		t.Fatal("can when the extension says it cannot")
	}
	ext.can = true
	connected = false
	if ls.CanLyrics() {
		t.Fatal("can with the extension disconnected")
	}
	if _, err := ls.Lyrics("id"); !errors.Is(err, ErrUnsupported) || len(ext.asked) != 1 {
		t.Fatalf("error %v, asked %v", err, ext.asked)
	}
}

func TestChooserWithAnExtensionWithoutLyrics(t *testing.T) {
	p := NewChooser(newSrc(), newSrc(), func() bool { return true })
	t.Cleanup(func() { _ = p.Close() })
	ls := p.(LyricsSource)
	if ls.CanLyrics() {
		t.Fatal("can")
	}
	if _, err := ls.Lyrics("id"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("error %v", err)
	}
}
