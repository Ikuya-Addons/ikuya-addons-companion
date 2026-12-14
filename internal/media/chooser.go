package media

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wowify/wowify/companion/internal/protocol"
)

var errLikeUnsupported = errors.New("media: the system session cannot like a track")
var errPlayListUnsupported = errors.New("media: the system session cannot start a library list")

// chooser answers from the extension while it is connected and the system
// session is Spotify or absent, and from the system session otherwise.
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
}

// NewChooser picks per call between system and ext. The extension is active
// when extConnected reports true and the system session is Spotify or absent;
// the cover always comes from system. Close closes system only: whoever owns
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
	return id == "" || IsSpotify(id)
}

func (c *chooser) active() Player {
	if c.extActive() {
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
func (c *chooser) AppID() string            { return c.active().AppID() }
func (c *chooser) Changes() <-chan struct{} { return c.changes }

func (c *chooser) Do(cmd protocol.Command) error {
	if cmd.ID == protocol.CmdLike && !c.extActive() {
		return errLikeUnsupported
	}
	if cmd.ID == protocol.CmdPlayList && !c.extActive() {
		return errPlayListUnsupported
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
