package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/app"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/secret"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spotifyapi"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/ui"
)

// loginCloseWait bounds how long Begin waits for an earlier sign-in to let go
// of the callback port.
var loginCloseWait = 5 * time.Second

// beginSettle is how long Begin waits for a sign-in to fail at once (the port
// is taken, the Client ID is not one) before it reports that the sign-in is
// under way.
const beginSettle = 300 * time.Millisecond

// nameWait bounds the one read of the account's display name.
const nameWait = 15 * time.Second

// accountOptions are what a spotifyAccount needs from the program around it.
type accountOptions struct {
	store    *config.Store
	secrets  secret.Store
	ep       spotifyapi.Endpoints
	logf     func(string, ...any)
	linked   func() bool // the game is linked; false means no request at all
	hostname string
	now      func() time.Time
	// coverDir is the folder fetched pictures are kept in between runs; ""
	// keeps none.
	coverDir string
	// open starts the browser on the sign-in page and returns at once.
	open func(url string) error
	// restart rebuilds the engine, so its player gains the connection the
	// first time one exists.
	restart func()
	// login is spotifyapi.Login; a test replaces it.
	login func(ctx context.Context, ep spotifyapi.Endpoints, clientID string, open func(string) error) (spotifyapi.Tokens, error)
}

// stack is the parts that belong to one Client ID: its token source, its
// client and the feed that polls with them.
type stack struct {
	clientID string
	ts       *spotifyapi.TokenSource
	client   *spotifyapi.Client
	feed     *spotifyapi.Feed // nil until the first login is adopted
	quit     chan struct{}    // closed when the stack is dropped
	watching sync.WaitGroup
}

// spotifyAccount owns the Spotify account connection for app.SpotifyAccount:
// the sign-in, the stored login and the feed. Nothing exists until a login is
// stored or made, so a player who never connects costs no request and no
// listener.
type spotifyAccount struct {
	o accountOptions

	onChange atomic.Pointer[func()]

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup // login, name reads

	mu        sync.Mutex // guards everything below; never held across I/O
	source    *spicetify.Source
	stk       *stack
	signedIn  bool
	name      string
	nameBusy  bool
	lastErr   string
	waiting   bool
	waitID    string             // the Client ID of the sign-in that is waiting
	loginEnd  context.CancelFunc // ends the sign-in that is waiting
	loginDone chan struct{}      // closed when that sign-in's goroutine has returned
	gen       uint64             // grows with each sign-in and each cancel
	closed    bool
}

func newSpotifyAccount(o accountOptions) *spotifyAccount {
	if o.now == nil {
		o.now = time.Now
	}
	if o.logf == nil {
		o.logf = func(string, ...any) {}
	}
	if o.linked == nil {
		o.linked = func() bool { return true }
	}
	if o.restart == nil {
		o.restart = func() {}
	}
	if o.login == nil {
		o.login = spotifyapi.Login
	}
	a := &spotifyAccount{o: o}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	return a
}

// SetOnChange sets what is called when the sign-in state changes.
func (a *spotifyAccount) SetOnChange(f func()) { a.onChange.Store(&f) }

func (a *spotifyAccount) changed() {
	if f := a.onChange.Load(); f != nil && *f != nil {
		(*f)()
	}
}

// reachable says whether the account may ask Spotify's servers anything: only
// while the game is linked and Spotify Dev App is the picked mode. In any other
// mode the feed stops, so there is no state read, no token refresh and no cover
// or library request; it reads again within a second of the mode coming back.
func (a *spotifyAccount) reachable() bool {
	return a.o.store.Get().AccountOn() && a.o.linked()
}

// Start brings the connection up when a login is already stored. It makes no
// request: the feed waits for the game to be linked.
func (a *spotifyAccount) Start() {
	id := a.o.store.Get().SpotifyClientID
	probe := spotifyapi.NewTokenSource(a.o.ep, id, a.o.secrets, a.o.now)
	if id == "" || !probe.SignedIn() {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.signedIn = true
	a.startFeedLocked(a.newStackLocked(id))
	a.mu.Unlock()
}

// newStackLocked makes the source if there is none and a stack for id without
// a feed. The caller holds mu and installs it with install.
func (a *spotifyAccount) newStackLocked(id string) *stack {
	if a.source == nil {
		a.source = spicetify.NewSource(a.o.now, a.o.logf)
		a.source.KeepCovers(a.o.coverDir, func() bool { return !a.o.store.Get().NoPictureCache })
	}
	st := &stack{clientID: id, quit: make(chan struct{})}
	st.ts = spotifyapi.NewTokenSource(a.o.ep, id, a.o.secrets, a.o.now)
	st.client = spotifyapi.NewClient(a.o.ep, st.ts, a.o.now)
	a.stk = st
	return st
}

// startFeedLocked starts the feed of st and the goroutine that passes its
// changes on. The caller holds mu.
func (a *spotifyAccount) startFeedLocked(st *stack) {
	st.feed = spotifyapi.StartFeed(spotifyapi.FeedOptions{
		Client:   st.client,
		Source:   a.source,
		Follow:   a.follow,
		Linked:   a.reachable,
		Hostname: a.o.hostname,
		Now:      a.o.now,
		Logf:     a.feedLog,
	})
	st.watching.Go(func() { a.watch(st) })
}

// feedLog says the feed's rare events in the program's log under one prefix.
func (a *spotifyAccount) feedLog(format string, args ...any) {
	a.o.logf("spotify account: "+strings.TrimPrefix(format, "Spotify "), args...)
}

func (a *spotifyAccount) follow() spotifyapi.Follow {
	if config.NormalFollow(a.o.store.Get().SpotifyFollow) == "any" {
		return spotifyapi.FollowAny
	}
	return spotifyapi.FollowPC
}

// watch turns the feed's changes into a refresh of the window's state, until
// the stack is dropped. Changes has room for one, so this never spins.
func (a *spotifyAccount) watch(st *stack) {
	for {
		select {
		case <-st.quit:
			return
		case <-st.feed.Changes():
			a.changed()
			a.readName(st)
		}
	}
}

// readName reads the account's display name once, when the connection is
// healthy and so the game is linked, and keeps it in memory only.
func (a *spotifyAccount) readName(st *stack) {
	if st.feed == nil || !st.feed.Healthy() || !a.reachable() {
		return
	}
	a.mu.Lock()
	if a.closed || a.stk != st || a.name != "" || a.nameBusy {
		a.mu.Unlock()
		return
	}
	a.nameBusy = true
	a.wg.Go(func() {
		ctx, cancel := context.WithTimeout(a.ctx, nameWait)
		defer cancel()
		p, err := st.client.Me(ctx)
		a.mu.Lock()
		a.nameBusy = false
		if err == nil && a.stk == st {
			a.name = strings.TrimSpace(p.DisplayName)
		}
		a.mu.Unlock()
		a.changed()
	})
	a.mu.Unlock()
}

// Begin starts a sign-in. A sign-in that cannot even start (the port is taken)
// is reported at once; anything later shows in Status. A sign-in that is
// already waiting for the same Client ID is left alone; one for another ID is
// cancelled and replaced.
func (a *spotifyAccount) Begin(clientID string) error {
	if !spotifyapi.ValidClientID(clientID) {
		return spotifyapi.ErrBadClient
	}
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return errors.New("shutting down")
		}
		var end context.CancelFunc
		if a.waiting {
			if a.waitID == clientID {
				a.mu.Unlock()
				return nil // its page is already open
			}
			// Another Client ID: end that attempt.
			end = a.loginEnd
			a.gen++
			a.waiting, a.loginEnd = false, nil
		}
		done := a.loginDone
		if end == nil && !loginPending(done) {
			break // still locked
		}
		a.mu.Unlock()
		if end != nil {
			end()
		}
		// An earlier sign-in, ended by Cancel or just now, may still be closing
		// its listener on the callback port; wait for it, but not for ever.
		if !waitLoginDone(done) {
			return a.portStuck()
		}
	}
	ctx, end := context.WithCancel(a.ctx)
	a.gen++
	gen := a.gen
	done := make(chan struct{})
	a.waiting, a.waitID, a.lastErr, a.loginEnd, a.loginDone = true, clientID, "", end, done
	early := make(chan error, 1)
	// Started before mu is released, so a Close that sets closed and then
	// waits cannot miss it.
	a.wg.Go(func() {
		defer close(done)
		defer end()
		tok, err := a.o.login(ctx, a.o.ep, clientID, a.o.open)
		early <- a.finish(gen, clientID, tok, err)
	})
	a.mu.Unlock()
	a.changed()

	select {
	case err := <-early:
		return err
	case <-time.After(beginSettle):
		return nil
	}
}

// loginPending reports that a sign-in's goroutine has not returned yet.
func loginPending(done chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// waitLoginDone waits for done to close, for at most loginCloseWait. It reports
// whether it did.
func waitLoginDone(done chan struct{}) bool {
	if done == nil {
		return true
	}
	t := time.NewTimer(loginCloseWait)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// portStuck is the outcome of an earlier sign-in that did not let go of the
// callback port in time: the port is busy.
func (a *spotifyAccount) portStuck() error {
	err := fmt.Errorf("%w: the previous sign-in is still closing", spotifyapi.ErrPortBusy)
	a.mu.Lock()
	if !a.waiting && !a.closed {
		a.lastErr = app.AccountError(err)
	}
	a.mu.Unlock()
	a.changed()
	return err
}

// finish records how a sign-in ended. It returns the error to show, nil for a
// success or a sign-in someone cancelled.
func (a *spotifyAccount) finish(gen uint64, id string, tok spotifyapi.Tokens, err error) error {
	a.mu.Lock()
	if a.gen != gen || a.closed {
		a.mu.Unlock()
		return nil // cancelled, replaced, disconnected or shutting down
	}
	a.waiting, a.loginEnd = false, nil
	if err != nil {
		a.lastErr = app.AccountError(err)
		a.mu.Unlock()
		a.changed()
		return err
	}
	st, fresh, old, aerr := a.adoptLocked(id, tok)
	if aerr != nil {
		a.lastErr = app.AccountError(aerr)
		a.mu.Unlock()
		a.changed()
		return aerr
	}
	a.signedIn, a.lastErr, a.name = true, "", ""
	a.mu.Unlock()
	if old != nil {
		old.close()
	}
	a.o.logf("spotify account: connected")
	if !fresh {
		st.feed.Resume()
	}
	a.changed()
	if fresh {
		a.o.restart() // the engine's player gains the connection
	}
	a.readName(st)
	return nil
}

// adoptLocked saves id as the Client ID and hands the new tokens to the token
// source of id, making a stack (and starting its feed) when there is none for
// id. Both happen only now, once the sign-in has worked; if either fails the
// earlier Client ID and connection are as they were. fresh says the Source
// was made now, so the engine has to learn of it. old is a stack for another
// Client ID that must be closed after mu is released.
func (a *spotifyAccount) adoptLocked(id string, tok spotifyapi.Tokens) (st *stack, fresh bool, old *stack, err error) {
	prev := a.o.store.Get().SpotifyClientID
	if prev != id {
		if _, err := a.o.store.Update(func(c *config.Config) { c.SpotifyClientID = id }); err != nil {
			return nil, false, nil, err
		}
	}
	if a.stk != nil && a.stk.clientID == id {
		if err := a.stk.ts.Adopt(tok); err != nil {
			a.restoreID(prev)
			return nil, false, nil, err
		}
		return a.stk, false, nil, nil
	}
	old = a.stk
	hadSource := a.source != nil
	st = a.newStackLocked(id)
	if err := st.ts.Adopt(tok); err != nil {
		a.stk = old
		a.restoreID(prev)
		return nil, false, nil, err
	}
	a.startFeedLocked(st)
	return st, !hadSource, old, nil
}

func (a *spotifyAccount) restoreID(prev string) {
	_, _ = a.o.store.Update(func(c *config.Config) { c.SpotifyClientID = prev })
}

// close stops the stack's watcher and feed.
func (s *stack) close() {
	close(s.quit)
	if s.feed != nil {
		s.feed.Close()
	}
	s.watching.Wait()
}

// Cancel ends a sign-in that is waiting.
func (a *spotifyAccount) Cancel() {
	a.mu.Lock()
	end := a.loginEnd
	if a.waiting {
		a.gen++ // the login's own ending is ignored
	}
	a.waiting, a.loginEnd, a.lastErr = false, nil, ""
	a.mu.Unlock()
	if end != nil {
		end()
	}
	a.changed()
}

// Disconnect forgets the stored login and drops the connection at once; the
// Client ID stays in the settings. The state changes first, under the lock, so
// a sign-in that finishes while the login is being removed is ignored instead
// of storing a new one. When the login cannot be removed the connection is
// kept, but a sign-in that was waiting is gone.
func (a *spotifyAccount) Disconnect() error {
	a.mu.Lock()
	end := a.loginEnd
	a.gen++
	a.waiting, a.loginEnd, a.lastErr = false, nil, ""
	st := a.stk
	a.mu.Unlock()
	if end != nil {
		end()
	}
	var ts *spotifyapi.TokenSource
	if st != nil {
		ts = st.ts
	} else {
		ts = spotifyapi.NewTokenSource(a.o.ep, a.o.store.Get().SpotifyClientID, a.o.secrets, a.o.now)
	}
	if err := ts.Forget(); err != nil {
		a.changed()
		return err
	}
	a.mu.Lock()
	st = a.stk
	a.stk, a.signedIn, a.name = nil, false, ""
	a.mu.Unlock()
	if st != nil {
		st.close() // detaches the source
	}
	a.o.logf("spotify account: disconnected")
	a.changed()
	return nil
}

// Status is cheap and reads memory only.
func (a *spotifyAccount) Status() app.AccountStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.waiting:
		return app.AccountStatus{State: "waiting"}
	case a.lastErr != "":
		return app.AccountStatus{State: "failed", Error: a.lastErr}
	case a.stk == nil || !a.signedIn:
		return app.AccountStatus{State: "off"}
	case a.stk.feed != nil && a.stk.feed.Premium():
		return app.AccountStatus{State: "premium", Name: a.name, Error: app.AccountError(spotifyapi.ErrPremium)}
	case a.stk.feed != nil && a.stk.feed.NeedsSignIn():
		return app.AccountStatus{State: "signIn", Name: a.name}
	}
	return app.AccountStatus{State: "connected", Name: a.name}
}

// SetFollow tells the feed to read again; the setting itself is in the store.
func (a *spotifyAccount) SetFollow(bool) {
	a.mu.Lock()
	st := a.stk
	a.mu.Unlock()
	if st != nil && st.feed != nil {
		st.feed.Nudge()
	}
}

// Source is the connection as a player, nil until there is one.
func (a *spotifyAccount) Source() *spicetify.Source {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.source
}

// Cover is the playing track's cover as the connection gives it.
func (a *spotifyAccount) Cover() ([]byte, uint64) {
	a.mu.Lock()
	st := a.stk
	a.mu.Unlock()
	if st == nil || st.feed == nil {
		return nil, 0
	}
	return st.feed.Cover()
}

// Nudge tells the feed that the system session changed.
func (a *spotifyAccount) Nudge() {
	a.mu.Lock()
	st := a.stk
	a.mu.Unlock()
	if st != nil && st.feed != nil {
		st.feed.Nudge()
	}
}

// Close ends a sign-in, stops the feed and the source, and waits for them.
func (a *spotifyAccount) Close() {
	a.mu.Lock()
	a.closed = true
	st, src := a.stk, a.source
	a.stk = nil
	a.mu.Unlock()
	a.cancel()
	if st != nil {
		st.close()
	}
	a.wg.Wait()
	if src != nil {
		_ = src.Close()
	}
}

// spotifyPage reports whether u is a page the program may open for the
// account section: the developer dashboard, or a page on Spotify's sign-in
// host.
func spotifyPage(u string) bool { return ui.SpotifyPage(u) }
