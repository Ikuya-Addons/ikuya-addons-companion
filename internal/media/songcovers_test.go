package media

import (
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// coverSrc is a fake source that names song pictures.
type coverSrc struct {
	*fakeSrc
	asked []protocol.ListRequest
	held  []bool
}

func (c *coverSrc) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	c.asked = append(c.asked, req)
	c.held = append(c.held, held("k"))
	return protocol.SongCoverAnswer{Status: protocol.ListOK, Rev: 3, Item: req.Item, Offset: req.Offset,
		Rows: []protocol.SongPicture{{Key: "k"}}}
}

var songReq = protocol.ListRequest{Kind: protocol.ListSongCovers, Rev: 3, Item: 4, Offset: 12}

func isNone(a protocol.SongCoverAnswer) bool {
	return a.Status == protocol.ListNone && a.Item == songReq.Item && a.Offset == songReq.Offset && len(a.Rows) == 0
}

func TestChooserForwardsSongCoversToTheActivePlayer(t *testing.T) {
	sys := newSrc()
	ext := &coverSrc{fakeSrc: newSrc()}
	p := NewChooser(sys, ext, func() bool { return true })
	t.Cleanup(func() { _ = p.Close() })
	s, ok := p.(SongCoverSource)
	if !ok {
		t.Fatal("the chooser does not offer song covers")
	}
	a := s.SongCovers(songReq, func(string) bool { return true })
	if a.Status != protocol.ListOK || len(a.Rows) != 1 || len(ext.asked) != 1 || ext.asked[0] != songReq || !ext.held[0] {
		t.Fatalf("answer %+v, asked %+v held %v", a, ext.asked, ext.held)
	}
}

func TestChooserAnswersNoneForAPlayerWithoutSongCovers(t *testing.T) {
	p := NewChooser(newSrc(), newSrc(), func() bool { return true })
	t.Cleanup(func() { _ = p.Close() })
	if a := p.(SongCoverSource).SongCovers(songReq, func(string) bool { return false }); !isNone(a) {
		t.Fatalf("answer %+v", a)
	}
}

func TestMergeForwardsSongCoversToTheConnection(t *testing.T) {
	sys, _ := sysAndWeb()
	web := &coverSrc{fakeSrc: newSrc()}
	m := NewMerge(sys, web, nil)
	t.Cleanup(func() { _ = m.Close() })
	a := m.(SongCoverSource).SongCovers(songReq, func(string) bool { return false })
	if a.Status != protocol.ListOK || len(web.asked) != 1 || web.asked[0] != songReq {
		t.Fatalf("answer %+v, asked %+v", a, web.asked)
	}
}

func TestMergeAnswersNoneWhenTheConnectionHasNoSongCovers(t *testing.T) {
	sys, web := sysAndWeb()
	m := NewMerge(sys, web, nil)
	t.Cleanup(func() { _ = m.Close() })
	if a := m.(SongCoverSource).SongCovers(songReq, func(string) bool { return false }); !isNone(a) {
		t.Fatalf("answer %+v", a)
	}
}
