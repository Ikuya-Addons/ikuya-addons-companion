package media

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// ErrUnsupported is wrapped by every refusal that only says the active source
// cannot do what was asked. It is not a failure worth the default log.
var ErrUnsupported = errors.New("media: unsupported by this source")

// ErrQueueChanged is wrapped by a queue edit that was refused because the song
// it names is no longer where the game saw it. Like ErrUnsupported it is not
// worth the default log: the addon is simply shown the fresh queue.
var ErrQueueChanged = errors.New("media: the queue changed")

var errLikeUnsupported = fmt.Errorf("%w: the system session cannot like a track", ErrUnsupported)
var errTrackUnsupported = fmt.Errorf("%w: this needs a Spotify connection to start or queue a track", ErrUnsupported)
var errPlayListUnsupported = fmt.Errorf("%w: the system session cannot start a library list", ErrUnsupported)
var errVolumeUnsupported = fmt.Errorf("%w: this needs a Spotify connection to set the volume", ErrUnsupported)
var errQueueEditUnsupported = fmt.Errorf("%w: this needs a Spotify connection to edit the queue", ErrUnsupported)
var errLyricsUnsupported = fmt.Errorf("%w: this needs a Spotify connection to read lyrics", ErrUnsupported)
var errSearchUnsupported = fmt.Errorf("%w: this needs a Spotify connection to search", ErrUnsupported)

// Sources are what a chooser picks between.
type Sources struct {
	// System is the Windows media session; Close closes it.
	System Player
	// Direct is the extension in the Spotify app the companion started itself,
	// and DirectConnected says whether it is there. Direct may be nil. It is
	// tried before Ext.
	Direct          Player
	DirectConnected func() bool
	// Ext is the Spotify browser extension and ExtConnected says whether it is
	// there. Ext may be nil.
	Ext          Player
	ExtConnected func() bool
	// Web is the Spotify account connection, nil when there is none. WebUsable
	// says it is signed in and healthy; WebFollowsAny says the player follows
	// any app's playback rather than only the Spotify app on this PC.
	Web           Player
	WebUsable     func() bool
	WebFollowsAny func() bool
	// WebCover is the playing track's cover as the connection gives it, used
	// while the connection answers in the follow-any way. A nil func or a nil
	// image means none.
	WebCover func() (image []byte, generation uint64)
	// OnLocalChange, when not nil, is called each time the system session
	// changes, whichever source is answering; it must not block.
	OnLocalChange func()
}

type kind int

const (
	kindSystem kind = iota
	kindExt
	kindWeb
	kindDirect
)

// chooser answers from the direct connection, or else from the extension, while
// one is connected, unless another app is the system session, is playing, and
// Spotify is not. Another app that merely becomes the system session (a
// browser tab, a paused video) does not take over: that used to drop the
// library and the like button for a moment every time Windows changed its
// mind about which session is current.
//
// When neither extension answers, the Spotify account connection does
// while it is usable: in the "this PC" way only while the system session is
// Spotify, merged with it; in the follow-any way while it is playing or while
// nothing local is. Otherwise the system session answers.
type chooser struct {
	s     Sources
	merge Player // system merged with web; nil when there is no web
	now   func() time.Time

	changes chan struct{} // capacity 1
	quit    chan struct{}
	done    chan struct{}
	once    sync.Once

	mu       sync.Mutex // guards the cover bookkeeping below
	counter  uint64     // the generation Cover last returned
	haveKey  bool
	lastImg  []byte
	lastGen  uint64
	lastHeld bool
	lastWeb  bool

	logf    func(string, ...any) // nil: source changes are not logged
	was     kind
	haveWas bool
}

// LogSwitches makes p, if it is a chooser, report each change of the source
// it answers from. Changes are rare, so they belong in the ordinary log.
func LogSwitches(p Player, logf func(string, ...any)) {
	if c, ok := p.(*chooser); ok {
		c.mu.Lock()
		c.logf = logf
		c.mu.Unlock()
	}
}

// NewChooser picks per call between system and ext. The extension is active
// when extConnected reports true, unless another app is the system session
// and is playing while Spotify is not; the cover always comes from system.
// Close closes system only: whoever owns ext closes it.
func NewChooser(system Player, ext Player, extConnected func() bool) Player {
	return NewChooserOf(Sources{System: system, Ext: ext, ExtConnected: extConnected})
}

// NewChooserOf picks per call between the sources of s. Close closes System
// only: whoever owns the others closes them.
func NewChooserOf(s Sources) Player {
	c := &chooser{
		s:       s,
		now:     time.Now,
		changes: make(chan struct{}, 1),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	if s.Web != nil {
		c.merge = NewMerge(s.System, s.Web, s.OnLocalChange)
	}
	go c.forward()
	return c
}

func (c *chooser) forward() {
	defer close(c.done)
	// A player's Changes has one reader. With a connection, the merge reads the
	// system session and the connection and the chooser reads the merge.
	var ext, dir, sys <-chan struct{} // a nil channel never ticks
	if c.s.Direct != nil {
		dir = c.s.Direct.Changes()
	}
	if c.s.Ext != nil {
		ext = c.s.Ext.Changes()
	}
	if c.merge != nil {
		sys = c.merge.Changes()
	} else {
		sys = c.s.System.Changes()
	}
	for {
		select {
		case <-c.quit:
			return
		case <-sys:
		case <-ext:
		case <-dir:
		}
		select {
		case c.changes <- struct{}{}:
		default:
		}
	}
}

// spotifyActive says whether a Spotify source (the direct connection or the
// extension) answers: it is connected, unless another app is the system
// session and is playing while Spotify is not.
func (c *chooser) spotifyActive(p Player, connected func() bool) bool {
	if p == nil || connected == nil || !connected() {
		return false
	}
	id := c.s.System.AppID()
	if id == "" || IsSpotify(id) {
		return true
	}
	now := c.now()
	return p.State(now).Playing || !c.s.System.State(now).Playing
}

func (c *chooser) directActive() bool { return c.spotifyActive(c.s.Direct, c.s.DirectConnected) }
func (c *chooser) extActive() bool    { return c.spotifyActive(c.s.Ext, c.s.ExtConnected) }

// spotifySource is the Spotify source that answers now and its kind, or nil.
func (c *chooser) spotifySource() (Player, kind) {
	switch {
	case c.directActive():
		return c.s.Direct, kindDirect
	case c.extActive():
		return c.s.Ext, kindExt
	}
	return nil, kindSystem
}

// webMode says how the connection answers right now: not at all (webNone),
// merged with the system session (webMerged) or on its own (webAlone).
type webMode int

const (
	webNone webMode = iota
	webMerged
	webAlone
)

func (c *chooser) webMode() webMode {
	if c.s.Web == nil || c.s.WebUsable == nil || !c.s.WebUsable() {
		return webNone
	}
	if c.s.WebFollowsAny != nil && c.s.WebFollowsAny() {
		now := c.now()
		if c.s.Web.State(now).Playing || !c.s.System.State(now).Playing {
			return webAlone
		}
		return webNone
	}
	if IsSpotify(c.s.System.AppID()) {
		return webMerged
	}
	return webNone
}

// pick returns the source that answers now and which of the three it is.
func (c *chooser) pick() (Player, kind, webMode) {
	k, w := kindSystem, webNone
	sp, sk := c.spotifySource()
	if sp != nil {
		k = sk
	} else if w = c.webMode(); w != webNone {
		k = kindWeb
	}
	c.mu.Lock()
	changed := c.haveWas && c.was != k
	c.was, c.haveWas = k, true
	logf := c.logf
	c.mu.Unlock()
	if changed && logf != nil {
		switch k {
		case kindDirect:
			logf("player: answering from the direct Spotify connection")
		case kindExt:
			logf("player: answering from the Spotify extension")
		case kindWeb:
			logf("player: answering from the Spotify account connection")
		default:
			logf("player: answering from the system session of %s", c.s.System.AppID())
		}
	}
	switch {
	case k == kindDirect:
		return c.s.Direct, k, w
	case k == kindExt:
		return c.s.Ext, k, w
	case w == webMerged:
		return c.merge, k, w
	case w == webAlone:
		return c.s.Web, k, w
	}
	return c.s.System, k, w
}

func (c *chooser) active() Player { p, _, _ := c.pick(); return p }

func (c *chooser) State(now time.Time) protocol.State          { return c.active().State(now) }
func (c *chooser) Queue() ([]protocol.QueueTrack, uint8)       { return c.active().Queue() }
func (c *chooser) List(req protocol.ListRequest) protocol.List { return c.active().List(req) }
func (c *chooser) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	return c.active().Covers(req)
}

// SongCovers asks the active player for the album pictures of a list's songs;
// a player without them answers ListNone.
func (c *chooser) SongCovers(req protocol.ListRequest, held func(string) bool) protocol.SongCoverAnswer {
	return AskSongCovers(c.active(), req, held)
}

// RowCovers asks the active player for the pictures of library or search
// rows; a player without them answers ListNone.
func (c *chooser) RowCovers(req protocol.ListRequest, held func(string) bool) protocol.RowCoverAnswer {
	return AskRowCovers(c.active(), req, held)
}

// lyricSource is the Spotify source that answers now when it can read lyrics.
func (c *chooser) lyricSource() (LyricsSource, bool) {
	p, _ := c.spotifySource()
	ls, ok := p.(LyricsSource)
	return ls, ok
}

// CanLyrics reports whether a Spotify source (the direct connection or the
// extension) is the active one and can read lyrics; the system session and the
// account connection cannot.
func (c *chooser) CanLyrics() bool {
	ls, ok := c.lyricSource()
	return ok && ls.CanLyrics()
}

// Lyrics asks the active Spotify source for a song's lyrics.
func (c *chooser) Lyrics(trackID string) ([]protocol.LyricLine, error) {
	ls, ok := c.lyricSource()
	if !ok {
		return nil, errLyricsUnsupported
	}
	return ls.Lyrics(trackID)
}

func (c *chooser) AppID() string            { return c.active().AppID() }
func (c *chooser) Changes() <-chan struct{} { return c.changes }

func (c *chooser) Do(cmd protocol.Command) error {
	p, k, _ := c.pick()
	if k == kindSystem {
		switch cmd.ID {
		case protocol.CmdLike:
			return errLikeUnsupported
		case protocol.CmdVolume:
			return errVolumeUnsupported
		case protocol.CmdQueueEdit:
			return errQueueEditUnsupported
		case protocol.CmdSearch, protocol.CmdSearchPlay:
			return errSearchUnsupported
		case protocol.CmdPlayList:
			return errPlayListUnsupported
		case protocol.CmdPlayTrack, protocol.CmdQueueTrack:
			return errTrackUnsupported
		}
	}
	return p.Do(cmd)
}

// Cover shows the system picture only while it belongs to the track the
// Spotify source reports; a mismatch withholds it. While the connection answers on
// its own it is the connection's picture. The generation only grows.
func (c *chooser) Cover() ([]byte, uint64) {
	p, k, w := c.pick()
	var img []byte
	var gen uint64
	fromWeb := w == webAlone
	if fromWeb {
		if c.s.WebCover != nil {
			img, gen = c.s.WebCover()
		}
	} else {
		img, gen = c.s.System.Cover()
	}
	held := false
	if k == kindExt || k == kindDirect {
		now := c.now()
		a, b := c.s.System.State(now), p.State(now)
		held = !sameTrack(a, b)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held {
		c.lastHeld = true
		return nil, c.counter
	}
	if !c.haveKey || gen != c.lastGen || c.lastHeld || fromWeb != c.lastWeb || !sameBytes(img, c.lastImg) {
		c.counter++
		c.haveKey = true
	}
	c.lastGen, c.lastImg, c.lastHeld, c.lastWeb = gen, img, false, fromWeb
	return img, c.counter
}

// sameTrack reports whether two sources describe the same track. They word
// it differently: one clips long text and ends it with an ellipsis, one may
// name every artist where the other names the first. So titles match when
// equal or when one is the clipped start of the other, and artists match
// when either contains the other.
func sameTrack(a, b protocol.State) bool {
	return sameText(a.Title, b.Title) &&
		(strings.Contains(a.Artist, b.Artist) || strings.Contains(b.Artist, a.Artist))
}

func sameText(a, b string) bool {
	const ellipsis = "\u2026"
	if a == b {
		return true
	}
	if p, ok := strings.CutSuffix(a, ellipsis); ok && p != "" && strings.HasPrefix(b, p) {
		return true
	}
	if p, ok := strings.CutSuffix(b, ellipsis); ok && p != "" && strings.HasPrefix(a, p) {
		return true
	}
	return false
}

// sameBytes compares identity, not content: covers are never modified once
// published, so the same backing array is the same picture.
func sameBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0]
}

// Close stops the forwarder and the merge and closes the system player. Safe
// twice.
func (c *chooser) Close() error {
	c.once.Do(func() { close(c.quit) })
	<-c.done
	if c.merge != nil {
		_ = c.merge.Close()
	}
	return c.s.System.Close()
}
