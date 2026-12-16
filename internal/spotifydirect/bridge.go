package spotifydirect

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// bindingName is the page-side function the injected scripts call to send
	// a text message to the companion.
	bindingName = "__wowifySend"
	// maxPayload is the largest page-to-companion message; a larger one is
	// dropped.
	maxPayload = 256 << 10
	// pagePrefix is what the address of the one page we attach to starts with.
	pagePrefix = "https://xpui.app.spotify.com/"
	// writeLimit bounds one companion-to-page message.
	writeLimit = 5 * time.Second
	// setupLimit bounds the calls that prepare one page.
	setupLimit = 30 * time.Second
	// inQueue is how many received messages wait for ReadTextIdle.
	inQueue = 256
	// objectGroup names the remote objects the startup scripts create, so they
	// can be released.
	objectGroup = "wowify"

	defaultPollInterval = 250 * time.Millisecond
	defaultFindLimit    = 30 * time.Second
)

var (
	// ErrNoPage means no Spotify page showed up within the search limit.
	ErrNoPage = errors.New("spotifydirect: no Spotify page found")
	// ErrNotAttached means there is currently no page to talk to.
	ErrNotAttached = errors.New("spotifydirect: not attached to a Spotify page")
)

// connOptions are the timings of the page search; tests shorten them.
type connOptions struct {
	pollInterval time.Duration
	findLimit    time.Duration
}

// Conn is a text-message connection to a script in Spotify's page. It is safe
// for concurrent use. It does not own the Pipe: closing the Conn leaves the
// Pipe to its owner.
type Conn struct {
	p       *Pipe
	scripts []string
	opts    connOptions

	ctx    context.Context // ends the Conn's own work
	cancel context.CancelFunc

	in       chan string   // messages from the page, in order
	pumpDone chan struct{} // closed when the event loop has finished

	// attachMu serialises attaching, so two searches never set up two pages.
	attachMu sync.Mutex

	mu        sync.Mutex // guards the fields below
	seen      bool       // a Spotify page was seen, whether or not setting it up worked
	session   string     // flattened session of the page we attached to; empty when detached
	target    string
	ready     bool // the page is fully prepared: WriteText may use it
	searching bool // a search for a page is running
	again     bool // the page was lost while a search was running
}

// Attach finds the Spotify page, attaches to it, installs the binding and runs
// every script in it now and on each new document. It returns an error if no
// page appears within 30 seconds or ctx ends. Afterwards the Conn follows the
// page: if its target goes away it looks for a page again, and it attaches to
// a page that appears (or navigates to Spotify) later. When no Spotify page
// shows up but the browser has some other page (Spotify asks the player to sign
// in first), Attach returns the Conn without a page; HasPage tells. The caller
// owns p and must close it if Attach fails.
func Attach(ctx context.Context, p *Pipe, scripts []string) (*Conn, error) {
	return attachWith(ctx, p, scripts, connOptions{pollInterval: defaultPollInterval, findLimit: defaultFindLimit})
}

func attachWith(ctx context.Context, p *Pipe, scripts []string, opts connOptions) (*Conn, error) {
	c := &Conn{
		p:        p,
		scripts:  append([]string(nil), scripts...),
		opts:     opts,
		in:       make(chan string, inQueue),
		pumpDone: make(chan struct{}),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	// The pump runs from the start so that the burst of events discovery
	// causes cannot overflow the pipe's event buffer.
	go c.pump()

	// Discovery makes the browser announce targets as they come and go.
	dctx, dcancel := context.WithTimeout(ctx, opts.findLimit)
	_, err := p.Call(dctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true})
	dcancel()
	if err != nil {
		c.cancel()
		return nil, err
	}
	id, err := c.find(ctx, opts.findLimit)
	if errors.Is(err, ErrNoPage) && c.browserHasPage(ctx) {
		// The browser answers and has a page, but not Spotify's: the player has
		// to sign in first, and the page then replaces the one shown. The Conn
		// picks it up when it appears, so it is returned as it is.
		return c, nil
	}
	if err != nil {
		c.cancel()
		return nil, err
	}
	if err := c.attachTo(ctx, id); err != nil {
		c.cancel()
		return nil, err
	}
	return c, nil
}

// SawPage reports whether a Spotify page has been seen, even one whose setup
// failed. False means the browser has shown no Spotify page at all, which is
// what a Spotify waiting for the player to sign in looks like.
func (c *Conn) SawPage() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen
}

// HasPage reports whether the Conn is attached to a Spotify page. It is false
// while the browser has only other pages, such as a sign-in page.
func (c *Conn) HasPage() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session != ""
}

// browserHasPage reports whether the browser answers and has a page target of
// any address.
func (c *Conn) browserHasPage(ctx context.Context) bool {
	qctx, cancel := context.WithTimeout(ctx, setupLimit)
	defer cancel()
	raw, err := c.p.Call(qctx, "", "Target.getTargets", nil)
	if err != nil {
		return false
	}
	var res struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return false
	}
	for _, t := range res.TargetInfos {
		if t.Type == "page" {
			return true
		}
	}
	return false
}

// Close stops the Conn. It does not close the Pipe.
func (c *Conn) Close() error {
	c.cancel()
	return nil
}

// ReadTextIdle returns the next message the page sent. An idle of 0 waits
// without limit; otherwise it fails with an error matching
// os.ErrDeadlineExceeded when nothing arrived within idle. It also ends when
// the Conn or the Pipe ends; messages that arrived before that are still
// delivered first.
func (c *Conn) ReadTextIdle(idle time.Duration) (string, error) {
	select {
	case s := <-c.in:
		return s, nil
	default:
	}
	var expired <-chan time.Time
	if idle > 0 {
		t := time.NewTimer(idle)
		defer t.Stop()
		expired = t.C
	}
	select {
	case s := <-c.in:
		return s, nil
	case <-expired:
		return "", os.ErrDeadlineExceeded
	case <-c.pumpDone:
	case <-c.p.Done():
	}
	select {
	case s := <-c.in:
		return s, nil
	default:
	}
	if c.ctx.Err() == nil {
		if err := c.p.Err(); err != nil {
			return "", err
		}
	}
	return "", ErrClosed
}

// WriteText delivers s to the page's window.__wowifyRecv. The text is passed
// as a JSON string literal, never spliced into the script, and the call
// evaluates to undefined so nothing is kept in the page or sent back.
func (c *Conn) WriteText(s string) error {
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	c.mu.Lock()
	session, ready := c.session, c.ready
	c.mu.Unlock()
	if session == "" || !ready {
		return ErrNotAttached
	}
	lit, err := json.Marshal(s)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	return c.evaluate(ctx, session, "void window.__wowifyRecv("+string(lit)+")", "")
}

// Probe asks the page to evaluate nothing and reports whether it answered:
// nil while the page's script engine runs, ErrNotAttached when there is no
// page, or the failure. Evaluating does not depend on the page's timers, so
// it also works while Spotify's window is hidden.
func (c *Conn) Probe() error {
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	c.mu.Lock()
	session, ready := c.session, c.ready
	c.mu.Unlock()
	if session == "" || !ready {
		return ErrNotAttached
	}
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	return c.evaluate(ctx, session, "void 0", "")
}

type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	URL      string `json:"url"`
}

func (t targetInfo) isSpotifyPage() bool {
	return t.Type == "page" && strings.HasPrefix(t.URL, pagePrefix)
}

// find polls for the Spotify page until one shows up, the limit passes
// (ErrNoPage) or ctx ends.
func (c *Conn) find(ctx context.Context, limit time.Duration) (string, error) {
	lctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	noPage := func() (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrNoPage
	}
	for {
		id, err := c.findOnce(lctx)
		switch {
		case err == nil && id != "":
			return id, nil
		case err != nil && lctx.Err() == nil:
			return "", err // the pipe or the browser failed
		case lctx.Err() != nil:
			return noPage()
		}
		t := time.NewTimer(c.opts.pollInterval)
		select {
		case <-t.C:
		case <-lctx.Done():
			t.Stop()
			return noPage()
		}
	}
}

func (c *Conn) findOnce(ctx context.Context) (string, error) {
	raw, err := c.p.Call(ctx, "", "Target.getTargets", nil)
	if err != nil {
		return "", err
	}
	var res struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	for _, t := range res.TargetInfos {
		if t.isSpotifyPage() {
			return t.TargetID, nil
		}
	}
	return "", nil
}

// attachTo prepares the target unless a page is already attached. Only one
// attach runs at a time.
func (c *Conn) attachTo(ctx context.Context, targetID string) error {
	c.mu.Lock()
	c.seen = true
	c.mu.Unlock()
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	c.mu.Lock()
	attached := c.session != ""
	c.mu.Unlock()
	if attached {
		return nil
	}
	return c.setup(ctx, targetID)
}

// setup attaches to the target and prepares its page. The session is
// recorded as soon as it exists, so that messages the scripts send while they
// start are not lost; WriteText waits for ready.
func (c *Conn) setup(ctx context.Context, targetID string) (err error) {
	raw, err := c.p.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true})
	if err != nil {
		return err
	}
	var att struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &att); err != nil {
		return err
	}
	s := att.SessionID
	if s == "" {
		return errors.New("spotifydirect: attach returned no session")
	}
	c.mu.Lock()
	c.session, c.target, c.ready = s, targetID, false
	c.mu.Unlock()
	defer func() {
		if err == nil {
			return
		}
		// Leave no half-prepared page behind: the next one gets a fresh try.
		c.mu.Lock()
		if c.session == s {
			c.session, c.target, c.ready = "", "", false
		}
		c.mu.Unlock()
	}()

	for _, step := range []struct {
		method string
		params any
	}{
		{"Runtime.enable", nil},
		{"Page.enable", nil},
		{"Runtime.addBinding", map[string]any{"name": bindingName}},
	} {
		if _, err := c.p.Call(ctx, s, step.method, step.params); err != nil {
			return err
		}
	}
	for _, src := range c.scripts {
		if _, err := c.p.Call(ctx, s, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": src}); err != nil {
			return err
		}
		if err := c.evaluate(ctx, s, src, objectGroup); err != nil {
			return err
		}
	}
	if len(c.scripts) > 0 {
		// Best effort: this only frees what the startup scripts returned.
		_, _ = c.p.Call(ctx, s, "Runtime.releaseObjectGroup", map[string]any{"objectGroup": objectGroup})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != s {
		return errors.New("spotifydirect: the page went away during setup")
	}
	c.ready = true
	return nil
}

// evaluate runs an expression in the page and fails if it raised. Nothing is
// returned by value and promises are not awaited; a group, when given, names
// the remote objects so the caller can release them.
func (c *Conn) evaluate(ctx context.Context, session, expression, group string) error {
	params := map[string]any{
		"expression":    expression,
		"silent":        true,
		"returnByValue": false,
		"awaitPromise":  false,
	}
	if group != "" {
		params["objectGroup"] = group
	}
	raw, err := c.p.Call(ctx, session, "Runtime.evaluate", params)
	if err != nil {
		return err
	}
	var res struct {
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if json.Unmarshal(raw, &res) == nil && len(res.ExceptionDetails) > 0 && string(res.ExceptionDetails) != "null" {
		return errors.New("spotifydirect: the page raised an exception")
	}
	return nil
}

// pump handles the events of the pipe until the Conn or the pipe ends. It never
// waits on the browser: attaching and searching run in their own goroutines,
// so events keep being consumed.
func (c *Conn) pump() {
	defer close(c.pumpDone)
	events := c.p.Events()
	for {
		select {
		case <-c.ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			c.handle(ev)
		}
	}
}

func (c *Conn) handle(ev Event) {
	c.mu.Lock()
	session, target := c.session, c.target
	c.mu.Unlock()
	switch ev.Method {
	case "Runtime.bindingCalled":
		if session == "" || ev.SessionID != session {
			return
		}
		var p struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.Name != bindingName || len(p.Payload) > maxPayload {
			return
		}
		c.push(p.Payload)
	case "Target.targetDestroyed":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && target != "" && p.TargetID == target {
			c.lost(session)
		}
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && session != "" && p.SessionID == session {
			c.lost(session)
		}
	case "Target.targetCreated", "Target.targetInfoChanged":
		// A page is usually created blank and navigates to Spotify afterwards,
		// so a change counts like a creation. This is also what retries a
		// setup that failed.
		var p struct {
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if session != "" || json.Unmarshal(ev.Params, &p) != nil || !p.TargetInfo.isSpotifyPage() {
			return
		}
		id := p.TargetInfo.TargetID
		go func() {
			ctx, cancel := context.WithTimeout(c.ctx, setupLimit)
			defer cancel()
			_ = c.attachTo(ctx, id)
		}()
	}
}

// push queues a message for ReadTextIdle, dropping the oldest when full. The
// pump is the only sender, so the loop ends after at most one drop.
func (c *Conn) push(s string) {
	for {
		select {
		case c.in <- s:
			return
		default:
		}
		select {
		case <-c.in:
		default:
		}
	}
}

// lost handles the end of the page we were attached to (the session it had):
// it forgets the page and starts looking for another in the background. Only
// one search runs at a time; a loss during a search makes it look once more.
func (c *Conn) lost(session string) {
	c.mu.Lock()
	if c.session != session {
		c.mu.Unlock()
		return
	}
	c.session, c.target, c.ready = "", "", false
	if c.searching {
		c.again = true
		c.mu.Unlock()
		return
	}
	c.searching = true
	c.mu.Unlock()
	go c.research()
}

// research looks for a page for up to the search limit and attaches to it. If
// none appears, the Conn stays detached and attaches when a page is created or
// navigates to Spotify. Close ends it.
func (c *Conn) research() {
	for {
		if id, err := c.find(c.ctx, c.opts.findLimit); err == nil {
			ctx, cancel := context.WithTimeout(c.ctx, setupLimit)
			_ = c.attachTo(ctx, id)
			cancel()
		}
		c.mu.Lock()
		again := c.again && c.session == "" && c.ctx.Err() == nil
		c.again = false
		if !again {
			c.searching = false
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
	}
}
