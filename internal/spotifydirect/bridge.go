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
	// inQueue is how many received messages wait for ReadTextIdle.
	inQueue = 256
)

var (
	// pollInterval and findLimit govern the search for the page (variables so
	// that tests can shorten them).
	pollInterval = 250 * time.Millisecond
	findLimit    = 30 * time.Second
)

var (
	// ErrNoPage means no Spotify page showed up within the search limit.
	ErrNoPage = errors.New("spotifydirect: no Spotify page found")
	// ErrNotAttached means there is currently no page to talk to.
	ErrNotAttached = errors.New("spotifydirect: not attached to a Spotify page")
)

// Conn is a text-message connection to a script in Spotify's page. It is safe
// for concurrent use. It does not own the Pipe: closing the Conn leaves the
// Pipe to its owner.
type Conn struct {
	p       *Pipe
	scripts []string

	ctx    context.Context // ends the Conn's own work
	cancel context.CancelFunc

	in       chan string   // messages from the page, in order
	pumpDone chan struct{} // closed when the event loop has finished

	mu      sync.Mutex // guards session and target
	session string     // flattened session of the attached page; empty when detached
	target  string
}

// Attach finds the Spotify page, attaches to it, installs the binding and runs
// every script in it now and on each new document. It returns an error if no
// page appears within 30 seconds or ctx ends. Afterwards the Conn follows the
// page: if its target goes away it looks for a page again.
func Attach(ctx context.Context, p *Pipe, scripts []string) (*Conn, error) {
	c := &Conn{
		p:        p,
		scripts:  append([]string(nil), scripts...),
		in:       make(chan string, inQueue),
		pumpDone: make(chan struct{}),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())

	// Discovery makes the browser announce targets as they come and go.
	if _, err := p.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}); err != nil {
		c.cancel()
		return nil, err
	}
	id, err := c.find(ctx, findLimit)
	if err != nil {
		c.cancel()
		return nil, err
	}
	if err := c.setup(ctx, id); err != nil {
		c.cancel()
		return nil, err
	}
	go c.pump()
	return c, nil
}

// Close stops the Conn. It does not close the Pipe.
func (c *Conn) Close() error {
	c.cancel()
	return nil
}

// ReadTextIdle returns the next message the page sent. An idle of 0 waits
// without limit; otherwise it fails with an error matching
// os.ErrDeadlineExceeded when nothing arrived within idle. Messages that
// arrived before the Conn or the Pipe ended are still delivered first.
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
}

// WriteText delivers s to the page's window.__wowifyRecv. The text is passed
// as a JSON string literal, never spliced into the script.
func (c *Conn) WriteText(s string) error {
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	if session == "" {
		return ErrNotAttached
	}
	lit, err := json.Marshal(s)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	return c.evaluate(ctx, session, "window.__wowifyRecv("+string(lit)+")")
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
	limitTimer := time.NewTimer(limit)
	defer limitTimer.Stop()
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-limitTimer.C:
			cancel()
		case <-lctx.Done():
		}
	}()
	for {
		id, err := c.findOnce(lctx)
		switch {
		case err == nil && id != "":
			return id, nil
		case err != nil && ctx.Err() != nil:
			return "", ctx.Err()
		case err != nil && lctx.Err() == nil:
			return "", err // the pipe or the browser failed
		case lctx.Err() != nil:
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", ErrNoPage
		}
		select {
		case <-time.After(pollInterval):
		case <-lctx.Done():
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", ErrNoPage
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

// setup attaches to the target and prepares its page.
func (c *Conn) setup(ctx context.Context, targetID string) error {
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
	if att.SessionID == "" {
		return errors.New("spotifydirect: attach returned no session")
	}
	s := att.SessionID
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
		if err := c.evaluate(ctx, s, src); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.session, c.target = s, targetID
	c.mu.Unlock()
	return nil
}

// evaluate runs an expression in the page and fails if it raised.
func (c *Conn) evaluate(ctx context.Context, session, expression string) error {
	raw, err := c.p.Call(ctx, session, "Runtime.evaluate", map[string]any{"expression": expression})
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

// pump handles the events of the pipe until the Conn or the pipe ends. It is
// the only place that changes which page the Conn is attached to once Attach
// has returned.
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
	switch ev.Method {
	case "Runtime.bindingCalled":
		c.mu.Lock()
		session := c.session
		c.mu.Unlock()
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
		c.mu.Lock()
		target := c.target
		c.mu.Unlock()
		if json.Unmarshal(ev.Params, &p) == nil && target != "" && p.TargetID == target {
			c.lost()
		}
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		c.mu.Lock()
		session := c.session
		c.mu.Unlock()
		if json.Unmarshal(ev.Params, &p) == nil && session != "" && p.SessionID == session {
			c.lost()
		}
	case "Target.targetCreated":
		var p struct {
			TargetInfo targetInfo `json:"targetInfo"`
		}
		c.mu.Lock()
		attached := c.session != ""
		c.mu.Unlock()
		if attached || json.Unmarshal(ev.Params, &p) != nil || !p.TargetInfo.isSpotifyPage() {
			return
		}
		_ = c.setup(c.ctx, p.TargetInfo.TargetID)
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

// lost handles the end of the page we were attached to: it looks for a page
// again. If none appears within the limit, the Conn stays detached and picks
// up the next page that is created.
func (c *Conn) lost() {
	c.mu.Lock()
	c.session, c.target = "", ""
	c.mu.Unlock()
	id, err := c.find(c.ctx, findLimit)
	if err != nil {
		return
	}
	_ = c.setup(c.ctx, id)
}
