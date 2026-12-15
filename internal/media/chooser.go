package media

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
)

// ErrUnsupported is wrapped by every refusal that only says the active source
// cannot do what was asked. It is not a failure worth the default log.
var ErrUnsupported = errors.New("media: unsupported by this source")

// ErrQueueChanged is wrapped by a queue edit that was refused because the song
// it names is no longer where the game saw it. Like ErrUnsupported it is not
// worth the default log: the addon is simply shown the fresh queue.
var ErrQueueChanged = errors.New("media: the queue changed")

var errLikeUnsupported = fmt.Errorf("%w: the system session cannot like a track", ErrUnsupported)
var errTrackUnsupported = fmt.Errorf("%w: only the Spotify extension can start or queue a track", ErrUnsupported)
var errPlayListUnsupported = fmt.Errorf("%w: the system session cannot start a library list", ErrUnsupported)
var errVolumeUnsupported = fmt.Errorf("%w: only the Spotify extension can set the volume", ErrUnsupported)
var errQueueEditUnsupported = fmt.Errorf("%w: only the Spotify extension can edit the queue", ErrUnsupported)
var errLyricsUnsupported = fmt.Errorf("%w: only the Spotify extension can read lyrics", ErrUnsupported)
var errSearchUnsupported = fmt.Errorf("%w: only the Spotify extension can search", ErrUnsupported)

// chooser answers from the extension while it is connected, unless another
// app is the system session, is playing, and Spotify is not. Another app that
// merely becomes the system session (a browser tab, a paused video) does not
// take over: that used to drop the library and the like button for a moment
// every time Windows changed its mind about which session is current.
type chooser struct {
	system, ext  Player
	extConnected func() bool
	now          func() time.Time

	changes chan struct{} // capacity 1
	quit    chan struct{}
	done    chan struct{}
	once    sync.Once

	mu       sync.Mutex // guards the cover bookkeeping below
	counter  uint64     // the generation Cover last returned
	haveKey  bool
	lastImg  []byte
	lastSys  uint64
	lastHeld bool

	logf    func(string, ...any) // nil: source changes are not logged
	wasExt  bool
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
// and is playing while Spotify is not; the cover always comes from system. Close closes system only: whoever owns
// ext closes it.
func NewChooser(system Player, ext Player, extConnected func() bool) Player {
	c := &chooser{
		system: system, ext: ext, extConnected: extConnected,
		now:     time.Now,
		changes: make(chan struct{}, 1),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go c.forward()
	return c
}

func (c *chooser) forward() {
	defer close(c.done)
	sys, ext := c.system.Changes(), c.ext.Changes()
	for {
		select {
		case <-c.quit:
			return
		case <-sys:
		case <-ext:
		}
		select {
		case c.changes <- struct{}{}:
		default:
		}
	}
}

func (c *chooser) extActive() bool {
	if !c.extConnected() {
		return false
	}
	id := c.system.AppID()
	if id == "" || IsSpotify(id) {
		return true
	}
	now := c.now()
	return c.ext.State(now).Playing || !c.system.State(now).Playing
}

func (c *chooser) active() Player {
	ext := c.extActive()
	c.mu.Lock()
	changed := c.haveWas && c.wasExt != ext
	c.wasExt, c.haveWas = ext, true
	logf := c.logf
	c.mu.Unlock()
	if changed && logf != nil {
		if ext {
			logf("player: answering from the Spotify extension again")
		} else {
			logf("player: answering from the system session of %s", c.system.AppID())
		}
	}
	if ext {
		return c.ext
	}
	return c.system
}

func (c *chooser) State(now time.Time) protocol.State          { return c.active().State(now) }
func (c *chooser) Queue() ([]protocol.QueueTrack, uint8)       { return c.active().Queue() }
func (c *chooser) List(req protocol.ListRequest) protocol.List { return c.active().List(req) }
func (c *chooser) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	return c.active().Covers(req)
}

// CanLyrics reports whether the extension is the active source and can read
// lyrics; the system session cannot.
func (c *chooser) CanLyrics() bool {
	ls, ok := c.ext.(LyricsSource)
	return ok && c.extActive() && ls.CanLyrics()
}

// Lyrics asks the extension for a song's lyrics while it is the active source.
func (c *chooser) Lyrics(trackID string) ([]protocol.LyricLine, error) {
	ls, ok := c.ext.(LyricsSource)
	if !ok || !c.extActive() {
		return nil, errLyricsUnsupported
	}
	return ls.Lyrics(trackID)
}

func (c *chooser) AppID() string            { return c.active().AppID() }
func (c *chooser) Changes() <-chan struct{} { return c.changes }

func (c *chooser) Do(cmd protocol.Command) error {
	if cmd.ID == protocol.CmdLike && !c.extActive() {
		return errLikeUnsupported
	}
	if cmd.ID == protocol.CmdVolume && !c.extActive() {
		return errVolumeUnsupported
	}
	if cmd.ID == protocol.CmdQueueEdit && !c.extActive() {
		return errQueueEditUnsupported
	}
	if (cmd.ID == protocol.CmdSearch || cmd.ID == protocol.CmdSearchPlay) && !c.extActive() {
		return errSearchUnsupported
	}
	if cmd.ID == protocol.CmdPlayList && !c.extActive() {
		return errPlayListUnsupported
	}
	if (cmd.ID == protocol.CmdPlayTrack || cmd.ID == protocol.CmdQueueTrack) && !c.extActive() {
		return errTrackUnsupported
	}
	return c.active().Do(cmd)
}

// Cover shows the system picture only while it belongs to the track the
// active source reports; a mismatch withholds it. The generation only grows.
func (c *chooser) Cover() ([]byte, uint64) {
	img, sysGen := c.system.Cover()
	held := false
	if c.extActive() {
		now := c.now()
		a, b := c.system.State(now), c.ext.State(now)
		held = !sameTrack(a, b)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held {
		c.lastHeld = true
		return nil, c.counter
	}
	if !c.haveKey || sysGen != c.lastSys || c.lastHeld || !sameBytes(img, c.lastImg) {
		c.counter++
		c.haveKey = true
	}
	c.lastSys, c.lastImg, c.lastHeld = sysGen, img, false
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

// Close stops the forwarder and closes the system player. Safe twice.
func (c *chooser) Close() error {
	c.once.Do(func() { close(c.quit) })
	<-c.done
	return c.system.Close()
}
